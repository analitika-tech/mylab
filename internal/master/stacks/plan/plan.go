// Package plan is the deploy planner (DEP-04, DESIGN §10, P14, P15): it
// turns a stack's revision into the request of swarm.deploy_stack. It
// validates the file again, resolves the variables that it references,
// names the configs with content and the secrets with environment after
// their content, and their variable's ID and version, and rewrites the
// file to use them as they are, and finds the credentials of the
// registries of its images.
//
// The values exist only in memory, as secret values, which never print,
// log or serialize their content, until the request is encoded to be
// sent; Wipe zeroes them.
package plan

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/distribution/reference"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/stacks/compose"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/protocol"
)

// Variables is what the planner needs of the variables that a project can
// use, its own and the platform's.
type Variables interface {
	// Kinds tells, of the named variables that the project or the platform
	// has, whether each is secret.
	Kinds(ctx context.Context, projectID string, names []string) (map[string]bool, error)
	// Resolve returns the variables with the names, with their values, or
	// variables_missing listing the required ones that neither the project
	// nor the platform has.
	Resolve(ctx context.Context, projectID string, required, optional []string) ([]variables.Resolved, error)
}

// Registries is what the planner needs of the project's registries.
type Registries interface {
	// Credentials returns the credentials of the registries with the
	// hosts, by the hosts as given.
	Credentials(ctx context.Context, projectID string, hosts []string) (map[string]registries.Credential, error)
}

// ErrPayloadTooLarge is a request that doesn't fit the protocol's largest
// message: its details name the largest configs and secrets.
var ErrPayloadTooLarge = apperr.New(apperr.Validation, "deploy_payload_too_large",
	"the deploy's request is larger than the protocol's largest message: make the largest configs or secrets smaller")

// hashLength is the length of the suffix of a config's or a secret's name.
const hashLength = 12

// Planner plans deploys.
type Planner struct {
	vars Variables
	regs Registries
	// maxMessageBytes is the protocol's largest message, encoded.
	maxMessageBytes int
}

// New returns a planner whose requests fit messages of at most
// maxMessageBytes, protocol.DefaultLimits' when it's 0.
func New(vars Variables, regs Registries, maxMessageBytes int) *Planner {
	return &Planner{vars: vars, regs: regs, maxMessageBytes: cmp.Or(maxMessageBytes, protocol.DefaultLimits.MaxMessageBytes)}
}

// Var is a variable of a deploy's environment.
type Var struct {
	Name  string
	Value secret.Value
}

// Object is a config or a secret that a deploy creates.
type Object struct {
	Kind string
	Key  string
	// Name is the object's name in the Swarm.
	Name string
	// Label is the variable whose value a secret is.
	Label string
	Data  secret.Value
}

// Auth is the credential of a registry of the images.
type Auth struct {
	Host string
	// Insecure says that the registry's URL is http:// (K8S-09).
	Insecure bool
	Username string
	Password secret.Value
}

// Used is a variable that a deploy used, as its record keeps it: never its
// value (DESIGN §10).
type Used struct {
	Name    string          `json:"name"`
	Version int64           `json:"version"`
	Secret  bool            `json:"secret"`
	Scope   variables.Scope `json:"scope"`
}

// Plan is a deploy's request, before it's encoded.
type Plan struct {
	Stack          string
	RevisionNumber int64
	ContentHash    string
	// Compose is the rewritten file.
	Compose string
	// Env are the values of the variables that the file interpolates, in
	// the order of their names.
	Env []Var
	// Objects are the configs, then the secrets, in the order of the file.
	Objects []Object
	// Hosts are the registries of the images, sorted, and Auth the
	// credentials of those that the project has.
	Hosts []string
	Auth  []Auth
	// VariablesUsed are the variables that the file references, and that
	// the project or the platform has, in the order of their names.
	VariablesUsed []Used
	// Warnings are the validation's.
	Warnings []compose.Problem
}

// Wipe zeroes the plan's values.
func (p *Plan) Wipe() {
	for _, v := range p.Env {
		v.Value.Wipe()
	}
	for _, o := range p.Objects {
		o.Data.Wipe()
	}
	for _, a := range p.Auth {
		a.Password.Wipe()
	}
}

// Payload returns the request of swarm.deploy_stack, encoded. It holds the
// values: the caller sends it, and then clears it.
func (p *Plan) Payload() (json.RawMessage, error) {
	req := protocol.DeployStackRequest{
		Stack: p.Stack, RevisionNumber: p.RevisionNumber, ContentHash: p.ContentHash, Compose: p.Compose,
		Env: make(map[string]string, len(p.Env)),
	}
	for _, v := range p.Env {
		req.Env[v.Name] = string(v.Value.Reveal())
	}
	for _, o := range p.Objects {
		req.Objects = append(req.Objects, protocol.DeployObject{
			Kind: o.Kind, Key: o.Key, Name: o.Name, Label: o.Label, Data: o.Data.Reveal(),
		})
	}
	for _, a := range p.Auth {
		req.RegistryAuth = append(req.RegistryAuth, protocol.RegistryAuth{
			Host: a.Host, Username: a.Username, Password: string(a.Password.Reveal()),
		})
	}
	b, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("plan: encode the request: %w", err)
	}
	return b, nil
}

// Plan plans the deploy of the revision of the stack with the name, in the
// project with the ID. It checks no permission: the caller has checked its
// own.
//
// The file must pass the validation again, since variables may have
// become secret since it was saved: else stacks.ErrInvalid. Required
// variables that neither the project nor the platform has are
// variables_missing, listing them
// all; optional ones stay out of the environment, so that their default
// applies. A request over the protocol's largest message is
// ErrPayloadTooLarge. The caller wipes the plan.
func (pl *Planner) Plan(ctx context.Context, projectID, stack string, rev stacks.Revision) (*Plan, error) {
	report, err := compose.Validate(rev.Content, compose.Options{
		StackName: stack,
		Kinds: func(names []string) (map[string]bool, error) {
			return pl.vars.Kinds(ctx, projectID, names)
		},
	})
	if err != nil {
		return nil, err
	}
	if !report.Valid {
		return nil, stacks.InvalidError(report)
	}
	resolved, err := pl.resolve(ctx, projectID, report.References)
	if err != nil {
		return nil, err
	}
	p := &Plan{Stack: stack, RevisionNumber: rev.Number, ContentHash: rev.ContentHash, Warnings: report.Warnings}
	ok := false
	defer func() {
		if !ok {
			p.Wipe()
		}
	}()
	byName := make(map[string]variables.Resolved, len(resolved))
	for _, r := range resolved {
		byName[r.Name] = r
		p.VariablesUsed = append(p.VariablesUsed, Used{Name: r.Name, Version: r.Version, Secret: r.Secret, Scope: r.Scope})
	}
	defer func() {
		for _, r := range resolved {
			r.Value.Wipe()
		}
	}()
	// lookup interpolates with the values of the variables that aren't
	// secret: the validation rejects interpolating the others.
	lookup := func(name string) (string, bool) {
		r, found := byName[name]
		if !found || r.Secret {
			return "", false
		}
		return string(r.Value.Reveal()), true
	}

	interpolated := map[string]bool{}
	for _, ref := range report.References {
		if ref.Usage == compose.UsageInterpolation {
			interpolated[ref.Name] = true
		}
	}
	for _, r := range resolved {
		if interpolated[r.Name] && !r.Secret {
			p.Env = append(p.Env, Var{Name: r.Name, Value: secret.New(slices.Clone(r.Value.Reveal()))})
		}
	}

	if err := pl.objects(p, rev.Content, byName, lookup); err != nil {
		return nil, err
	}
	names := make(map[compose.ObjectID]string, len(p.Objects))
	for _, o := range p.Objects {
		names[compose.ObjectID{Kind: o.Kind, Key: o.Key}] = o.Name
	}
	if p.Compose, err = compose.Rewrite(rev.Content, names); err != nil {
		return nil, fmt.Errorf("plan: rewrite the file: %w", err)
	}
	if err := pl.registries(ctx, projectID, p, report.Images, lookup); err != nil {
		return nil, err
	}
	if err := pl.checkSize(p); err != nil {
		return nil, err
	}
	ok = true
	return p, nil
}

// resolve resolves the referenced variables: those of the references
// without a default are required, the others optional.
func (pl *Planner) resolve(ctx context.Context, projectID string, refs []compose.Reference) ([]variables.Resolved, error) {
	var required, optional []string
	for _, r := range refs {
		if r.Required {
			required = append(required, r.Name)
		} else {
			optional = append(optional, r.Name)
		}
	}
	slices.Sort(required)
	slices.Sort(optional)
	return pl.vars.Resolve(ctx, projectID, slices.Compact(required), slices.Compact(optional))
}

// objects adds the configs with content, interpolated, named after their
// content's hash, and the secrets with environment, named after their
// variable's ID and version.
func (pl *Planner) objects(p *Plan, content string, byName map[string]variables.Resolved,
	lookup func(string) (string, bool)) error {
	objs, err := compose.Objects(content)
	if err != nil {
		return fmt.Errorf("plan: the file's objects: %w", err)
	}
	for _, o := range objs {
		switch o.Kind {
		case compose.KindConfig:
			data, err := compose.Interpolate(o.Content, lookup)
			if err != nil {
				return stacks.ErrInvalid.WithDetails(apperr.Detail{
					Location: "configs." + o.Key + ".content", Message: err.Error(),
				})
			}
			sum := sha256.Sum256([]byte(data))
			p.Objects = append(p.Objects, Object{
				Kind: protocol.ObjectConfig, Key: o.Key, Data: secret.FromString(data),
				Name: objectName(p.Stack, o.Key, hex.EncodeToString(sum[:])),
			})
		case compose.KindSecret:
			r := byName[o.Variable]
			p.Objects = append(p.Objects, Object{
				Kind: protocol.ObjectSecret, Key: o.Key, Label: o.Variable,
				Data: secret.New(slices.Clone(r.Value.Reveal())),
				Name: objectName(p.Stack, o.Key, secretID(r.ID, r.Version)),
			})
		}
	}
	return nil
}

// objectName is a config's or a secret's name: <stack>_<key>_<hash12>.
func objectName(stack, key, hash string) string {
	return stack + "_" + key + "_" + hash[:hashLength]
}

// secretID is the hash that names a secret: of its variable's ID and
// version, never of its value, which a hash of a short value would let be
// guessed, while the names are visible to monitoring.read.
func secretID(variableID string, version int64) string {
	sum := sha256.Sum256([]byte(variableID + ":" + strconv.FormatInt(version, 10)))
	return hex.EncodeToString(sum[:])
}

// registries finds the registries of the images, interpolated, with
// Docker's rules for image references, and the credentials of those that
// the project has. An image that doesn't parse has none.
func (pl *Planner) registries(ctx context.Context, projectID string, p *Plan, images []string,
	lookup func(string) (string, bool)) error {
	for _, image := range images {
		s, err := compose.Interpolate(image, lookup)
		if err != nil {
			continue
		}
		named, err := reference.ParseNormalizedNamed(s)
		if err != nil {
			continue
		}
		p.Hosts = append(p.Hosts, reference.Domain(named))
	}
	slices.Sort(p.Hosts)
	p.Hosts = slices.Compact(p.Hosts)
	if len(p.Hosts) == 0 {
		return nil
	}
	creds, err := pl.regs.Credentials(ctx, projectID, p.Hosts)
	if err != nil {
		return err
	}
	for _, host := range p.Hosts {
		if c, found := creds[host]; found {
			p.Auth = append(p.Auth, Auth{Host: host, Insecure: strings.HasPrefix(c.URL, "http://"), Username: c.Username,
				Password: c.Password})
		}
	}
	// The credentials of the hosts that aren't the images' aren't used.
	for host, c := range creds {
		if !slices.Contains(p.Hosts, host) {
			c.Password.Wipe()
		}
	}
	return nil
}

// ImagesAuth returns the credentials of the registries of the images that
// the project has, as RegistryAuth does for one (K8S-09). The caller wipes
// the passwords.
func (pl *Planner) ImagesAuth(ctx context.Context, projectID string, images []string) ([]Auth, error) {
	p := &Plan{}
	if err := pl.registries(ctx, projectID, p, images, func(string) (string, bool) { return "", false }); err != nil {
		return nil, err
	}
	return p.Auth, nil
}

// RegistryAuth returns the credentials of the registry of the image, as a
// deploy's plan has them, when the project has that registry: a refresh
// (DEP-07) hands them to the Swarm as a deploy does. It checks no
// permission. The caller wipes the passwords.
func (pl *Planner) RegistryAuth(ctx context.Context, projectID, image string) ([]Auth, error) {
	p := &Plan{}
	if err := pl.registries(ctx, projectID, p, []string{image}, func(string) (string, bool) { return "", false }); err != nil {
		return nil, err
	}
	return p.Auth, nil
}

// checkSize returns ErrPayloadTooLarge, naming the largest objects, when
// the request, in its frame, is larger than the protocol's largest message.
func (pl *Planner) checkSize(p *Plan) error {
	payload, err := p.Payload()
	if err != nil {
		return err
	}
	defer clear(payload)
	frame, err := protocol.Encode(protocol.Frame{
		V: protocol.Version, Type: protocol.TypeRequest, ID: protocol.NewID(), Cmd: protocol.CmdSwarmDeployStack,
		TimeoutMS: 1 << 40, Payload: payload,
	})
	if err != nil {
		return fmt.Errorf("plan: encode the request's frame: %w", err)
	}
	defer clear(frame)
	if len(frame) <= pl.maxMessageBytes {
		return nil
	}
	largest := slices.Clone(p.Objects)
	slices.SortStableFunc(largest, func(a, b Object) int {
		return cmp.Compare(len(b.Data.Reveal()), len(a.Data.Reveal()))
	})
	details := []apperr.Detail{{
		Location: "request", Message: fmt.Sprintf("%d bytes, more than the protocol's %d", len(frame), pl.maxMessageBytes),
	}}
	for _, o := range largest[:min(3, len(largest))] {
		details = append(details, apperr.Detail{
			Location: o.Kind + "s." + o.Key, Message: fmt.Sprintf("%d bytes", len(o.Data.Reveal())),
		})
	}
	return ErrPayloadTooLarge.WithDetails(details...)
}
