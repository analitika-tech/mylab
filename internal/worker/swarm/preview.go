package swarm

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/docker/cli/cli/compose/convert"
	"github.com/docker/cli/cli/compose/loader"
	"github.com/docker/cli/cli/compose/schema"
	composetypes "github.com/docker/cli/cli/compose/types"
	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/api/types/system"
	"github.com/moby/moby/client"

	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/protocol"
)

// dockerCLIModule is the module whose compose packages convert a preview's
// file, which go.mod pins.
const dockerCLIModule = "github.com/docker/cli"

// previewCommand is swarm.preview_stack (DEP-09), a query.
func (d *Driver) previewCommand() driver.Command {
	return query(d, protocol.PreviewStack, d.preview)
}

// deployRequestOf returns the deploy's request that a preview stands for,
// without its objects' data, which its checks and its mask set take.
func deployRequestOf(req protocol.PreviewStackRequest) protocol.DeployStackRequest {
	out := protocol.DeployStackRequest{Stack: req.Stack, Compose: req.Compose, Env: req.Env, RegistryAuth: req.RegistryAuth}
	for _, o := range req.Objects {
		out.Objects = append(out.Objects, protocol.DeployObject{Kind: o.Kind, Key: o.Key, Name: o.Name})
	}
	return out
}

// preview serves swarm.preview_stack: it checks the request as a deploy's,
// loads the file as docker stack deploy does, converts its services with
// docker/cli's compose packages into the specs that the deploy would send,
// resolves their images' tags as the deploy's QueryRegistry would, and
// compares them with what runs. It only reads: the engine's services,
// tasks, nodes, networks, configs and secrets, and the registries'
// distribution inspects, and the configs of the images of the services
// that a bad version would hurt, whose warnings it adds (DEP-13). It logs
// the stack and the duration, never the file, the variables or the
// answer.
func (d *Driver) preview(ctx context.Context, req protocol.PreviewStackRequest, info system.Info) (protocol.StackPreview, error) {
	dreq := deployRequestOf(req)
	if err := checkDeploy(dreq); err != nil {
		return protocol.StackPreview{}, err
	}
	start := time.Now()
	set := maskSet(dreq)
	cfg, err := loadStack(req)
	if err != nil {
		return protocol.StackPreview{}, protocol.Errorf(protocol.CodeBadRequest,
			"the file doesn't load as docker stack deploy would load it: %s", set.MaskString(err.Error()))
	}
	ns := convert.NewNamespace(req.Stack)
	specs, err := convertStack(ns, cfg)
	if err != nil {
		return protocol.StackPreview{}, protocol.Errorf(protocol.CodeBadRequest,
			"the file doesn't convert as docker stack deploy would convert it: %s", set.MaskString(err.Error()))
	}
	cur, err := d.readCurrent(ctx, req.Stack)
	if err != nil {
		return protocol.StackPreview{}, dockerError(err)
	}
	p := protocol.StackPreview{Services: []protocol.ServicePreview{}, Networks: []protocol.ObjectPreview{},
		Configs: []protocol.ObjectPreview{}, Secrets: []protocol.ObjectPreview{}, Warnings: []string{}}
	p.Networks, p.Warnings = previewNetworks(ns, cfg, cur)
	p.Warnings = append(p.Warnings, missingExternals(cfg, cur, req)...)
	n := namer{networks: cur.networkNames}
	// The images' configs, for their healthchecks, share a deadline: a
	// registry that the worker can't reach costs the preview that much.
	configCtx, cancel := context.WithTimeout(ctx, 3*timeout)
	defer cancel()
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		img := d.resolveImage(ctx, specs[name].TaskTemplate.ContainerSpec.Image, req.RegistryAuth, set)
		p.Services = append(p.Services, n.previewService(name, specs[name], img, cur))
		p.Warnings = append(p.Warnings, updateWarnings(name, specs[name], func() (bool, bool) {
			if img.digest == nil {
				return false, false
			}
			return d.imageHealthcheck(configCtx, img.image, req.RegistryAuth, info)
		})...)
	}
	for _, name := range slices.Sorted(maps.Keys(cur.services)) {
		if _, kept := specs[name]; !kept {
			p.Services = append(p.Services, protocol.ServicePreview{Name: name, Action: protocol.PreviewRemove,
				Restart: protocol.RestartNo, Reasons: []string{}, Changes: []protocol.FieldChange{}})
		}
	}
	p.Configs, p.Secrets = previewObjects(req, cur, specs)
	if w := d.cliWarning(ctx); w != "" {
		p.Warnings = append(p.Warnings, w)
	}
	d.opts.Log.Info("previewed a deploy", "stack", req.Stack, "duration", time.Since(start).String())
	return p, nil
}

// loadStack loads the request's file as docker stack deploy --compose-file -
// loads it (cli/command/stack/loader.go): with docker/cli's loader, the
// request's variables as its environment, which a deploy's command has
// besides a PATH, a HOME and a DOCKER_CONFIG of its own, and each
// service's image a valid reference.
func loadStack(req protocol.PreviewStackRequest) (*composetypes.Config, error) {
	dict, err := loader.ParseYAML([]byte(req.Compose))
	if err != nil {
		return nil, err
	}
	env := map[string]string{"PATH": cleanPath, "HOME": os.TempDir(), "DOCKER_CONFIG": os.TempDir()}
	maps.Copy(env, req.Env)
	cfg, err := loader.Load(composetypes.ConfigDetails{
		Version:     schema.Version(dict),
		WorkingDir:  os.TempDir(),
		ConfigFiles: []composetypes.ConfigFile{{Filename: "-", Config: dict}},
		Environment: env,
	})
	if err != nil {
		return nil, err
	}
	for _, svc := range cfg.Services {
		if svc.Image == "" {
			return nil, fmt.Errorf("invalid image reference for service %s: no image specified", svc.Name)
		}
		if _, err := reference.ParseAnyReference(svc.Image); err != nil {
			return nil, fmt.Errorf("invalid image reference for service %s: %w", svc.Name, err)
		}
	}
	return cfg, nil
}

// convertStack converts the file's services into the specs that docker
// stack deploy would send, by their names in the Swarm, with
// convert.Service. Their configs' and secrets' references are by name,
// built as convert.Services builds them, which also looks up their IDs, and
// refuses those that don't exist yet: the deploy creates them first.
func convertStack(ns convert.Namespace, cfg *composetypes.Config) (map[string]swarm.ServiceSpec, error) {
	out := map[string]swarm.ServiceSpec{}
	for _, svc := range cfg.Services {
		secrets, err := secretRefs(ns, svc.Secrets, cfg.Secrets)
		if err != nil {
			return nil, fmt.Errorf("service %s: %w", svc.Name, err)
		}
		configs, err := configRefs(ns, svc, cfg.Configs)
		if err != nil {
			return nil, fmt.Errorf("service %s: %w", svc.Name, err)
		}
		spec, err := convert.Service(ns, svc, cfg.Networks, cfg.Volumes, secrets, configs)
		if err != nil {
			return nil, fmt.Errorf("service %s: %w", svc.Name, err)
		}
		out[spec.Name] = spec
	}
	return out, nil
}

// fileTarget is a config's or a secret's file, as convertFileObject makes
// it in docker/cli 29.10.1: its name the target, or the source; uid and gid
// 0, and mode 0444, unless the file says otherwise.
func fileTarget(ref composetypes.FileReferenceConfig, defaultName string) swarm.ConfigReferenceFileTarget {
	mode := uint32(0o444)
	if ref.Mode != nil {
		mode = *ref.Mode
	}
	return swarm.ConfigReferenceFileTarget{Name: cmp.Or(ref.Target, defaultName), UID: cmp.Or(ref.UID, "0"),
		GID: cmp.Or(ref.GID, "0"), Mode: os.FileMode(mode)}
}

// objectName is the name of a config or a secret that the file references:
// its name, or its key in the stack's namespace.
func objectName(ns convert.Namespace, key, name string) string {
	return cmp.Or(name, ns.Scope(key))
}

// secretRefs returns a service's secrets' references, sorted by name, as
// convertServiceSecrets does.
func secretRefs(ns convert.Namespace, refs []composetypes.ServiceSecretConfig,
	specs map[string]composetypes.SecretConfig) ([]*swarm.SecretReference, error) {
	out := make([]*swarm.SecretReference, 0, len(refs))
	for _, r := range refs {
		spec, ok := specs[r.Source]
		if !ok {
			return nil, fmt.Errorf("undefined secret %q", r.Source)
		}
		f := swarm.SecretReferenceFileTarget(fileTarget(composetypes.FileReferenceConfig(r), r.Source))
		out = append(out, &swarm.SecretReference{File: &f, SecretName: objectName(ns, r.Source, spec.Name)})
	}
	slices.SortStableFunc(out, func(a, b *swarm.SecretReference) int { return cmp.Compare(a.SecretName, b.SecretName) })
	return out, nil
}

// configRefs returns a service's configs' references, sorted by name, as
// convertServiceConfigObjs does, with a credential spec's config as a
// runtime one.
func configRefs(ns convert.Namespace, svc composetypes.ServiceConfig,
	specs map[string]composetypes.ConfigObjConfig) ([]*swarm.ConfigReference, error) {
	out := []*swarm.ConfigReference{}
	for _, r := range svc.Configs {
		spec, ok := specs[r.Source]
		if !ok {
			return nil, fmt.Errorf("undefined config %q", r.Source)
		}
		f := fileTarget(composetypes.FileReferenceConfig(r), r.Source)
		out = append(out, &swarm.ConfigReference{File: &f, ConfigName: objectName(ns, r.Source, spec.Name)})
	}
	if c := svc.CredentialSpec.Config; c != "" {
		spec, ok := specs[c]
		if !ok {
			return nil, fmt.Errorf("undefined config %q", c)
		}
		out = append(out, &swarm.ConfigReference{ConfigName: objectName(ns, c, spec.Name),
			Runtime: &swarm.ConfigReferenceRuntimeTarget{}})
	}
	slices.SortStableFunc(out, func(a, b *swarm.ConfigReference) int { return cmp.Compare(a.ConfigName, b.ConfigName) })
	return out, nil
}

// current is what runs, as a preview reads it.
type current struct {
	// services are the stack's, by name; all are every service.
	services map[string]swarm.Service
	all      []swarm.Service
	// tasks are those that run, or are to, by service ID.
	tasks map[string][]swarm.Task
	nodes map[string]swarm.Node
	// networkNames are the networks' names by their IDs, stackNetworks the
	// names of the stack's, and networks every network's name, with its
	// scope.
	networkNames  map[string]string
	stackNetworks map[string]bool
	networks      map[string]string
	// configs and secrets are the names of those that exist; managed the
	// stack's that deploys created (DEP-04).
	configs, secrets map[string]bool
	managed          []managedObject
}

// readCurrent reads what the stack has, and what it refers to, through the
// engine's API: it only lists.
func (d *Driver) readCurrent(ctx context.Context, stack string) (current, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*timeout)
	defer cancel()
	cur := current{services: map[string]swarm.Service{}, tasks: map[string][]swarm.Task{}, nodes: map[string]swarm.Node{},
		networkNames: map[string]string{}, stackNetworks: map[string]bool{}, networks: map[string]string{},
		configs: map[string]bool{}, secrets: map[string]bool{}}
	services, err := d.docker.ServiceList(ctx, client.ServiceListOptions{})
	if err != nil {
		return cur, err
	}
	cur.all = services.Items
	for _, s := range services.Items {
		if s.Spec.Labels[labelNamespace] == stack {
			cur.services[s.Spec.Name] = s
		}
	}
	for _, s := range cur.services {
		tasks, err := d.docker.TaskList(ctx, client.TaskListOptions{
			Filters: client.Filters{}.Add("service", s.ID).Add("desired-state", "running"),
		})
		if err != nil {
			return cur, err
		}
		for _, t := range tasks.Items {
			if t.ServiceID == s.ID {
				cur.tasks[s.ID] = append(cur.tasks[s.ID], t)
			}
		}
	}
	nodes, err := d.docker.NodeList(ctx, client.NodeListOptions{})
	if err != nil {
		return cur, err
	}
	for _, n := range nodes.Items {
		cur.nodes[n.ID] = n
	}
	networks, err := d.docker.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return cur, err
	}
	for _, nw := range networks.Items {
		cur.networkNames[nw.ID] = nw.Name
		cur.networks[nw.Name] = nw.Scope
		if nw.Labels[labelNamespace] == stack {
			cur.stackNetworks[nw.Name] = true
		}
	}
	configs, err := d.docker.ConfigList(ctx, client.ConfigListOptions{})
	if err != nil {
		return cur, err
	}
	for _, c := range configs.Items {
		cur.configs[c.Spec.Name] = true
	}
	secrets, err := d.docker.SecretList(ctx, client.SecretListOptions{})
	if err != nil {
		return cur, err
	}
	for _, s := range secrets.Items {
		cur.secrets[s.Spec.Name] = true
	}
	cur.managed, err = d.managedObjects(ctx, stack)
	return cur, err
}

// previewNetworks returns the stack's networks that a deploy would create,
// those that its services use and that the stack doesn't have, as
// createNetworks decides it, and a warning for each external network that
// doesn't exist, which fails the deploy. A deploy never removes a network.
func previewNetworks(ns convert.Namespace, cfg *composetypes.Config, cur current) ([]protocol.ObjectPreview, []string) {
	used := map[string]struct{}{}
	for _, svc := range cfg.Services {
		if len(svc.Networks) == 0 {
			used["default"] = struct{}{}
		}
		for name := range svc.Networks {
			used[name] = struct{}{}
		}
	}
	create, externals := convert.Networks(ns, cfg.Networks, used)
	out, warnings := []protocol.ObjectPreview{}, []string{}
	for _, name := range slices.Sorted(maps.Keys(create)) {
		if !cur.stackNetworks[name] {
			out = append(out, protocol.ObjectPreview{Name: name, Action: protocol.PreviewCreate})
		}
	}
	for _, name := range slices.Sorted(slices.Values(externals)) {
		scope, ok := cur.networks[name]
		switch {
		case !ok:
			warnings = append(warnings, fmt.Sprintf("the external network %s doesn't exist: the deploy would fail", name))
		case scope != "swarm" && name != "host" && name != "ingress":
			warnings = append(warnings, fmt.Sprintf("the external network %s isn't a swarm's, but %s: the deploy would fail", name,
				cmp.Or(scope, "local")))
		}
	}
	return out, warnings
}

// missingExternals warns of the configs and secrets that the file names as
// external, that the request doesn't create, and that don't exist: the
// deploy would fail.
func missingExternals(cfg *composetypes.Config, cur current, req protocol.PreviewStackRequest) []string {
	created := map[string]bool{}
	for _, o := range req.Objects {
		created[o.Kind+" "+o.Name] = true
	}
	var out []string
	ns := convert.NewNamespace(req.Stack)
	for _, key := range slices.Sorted(maps.Keys(cfg.Configs)) {
		c := cfg.Configs[key]
		name := objectName(ns, key, c.Name)
		if c.External.External && !created[protocol.ObjectConfig+" "+name] && !cur.configs[name] {
			out = append(out, fmt.Sprintf("the external config %s doesn't exist: the deploy would fail", name))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(cfg.Secrets)) {
		s := cfg.Secrets[key]
		name := objectName(ns, key, s.Name)
		if s.External.External && !created[protocol.ObjectSecret+" "+name] && !cur.secrets[name] {
			out = append(out, fmt.Sprintf("the external secret %s doesn't exist: the deploy would fail", name))
		}
	}
	return out
}

// resolved is an image, as a deploy would pin it.
type resolved struct {
	// image is the spec's image after the deploy: pinned by its digest, or
	// the file's as it is, when the digest is unknown.
	image string
	// digest is the digest that it pins, nil when unknown, and err why.
	digest *string
	err    string
	// platforms are those of the image's manifest, which the deploy places
	// the service on (#242), when platformsKnown: the registry answered.
	platforms      []swarm.Platform
	platformsKnown bool
}

// resolveImage returns the image as the deploy's QueryRegistry would pin
// it (moby's imageDigestAndPlatforms): a reference with a digest as it is,
// and a tag, or latest, resolved to the digest that the registry has for
// it now, with the credentials of its registry; in their familiar form.
// The deploy asks the registry for the image's platforms too, a pinned
// image's included, and so does it. A registry that can't be reached
// leaves the digest of a tag unknown, and says why, masked, and the
// platforms unknown.
func (d *Driver) resolveImage(ctx context.Context, image string, auths []protocol.RegistryAuth, set *redact.Set) resolved {
	ref, err := reference.ParseAnyReference(image)
	if err != nil {
		return resolved{image: image, err: "the image reference doesn't parse: " + err.Error()}
	}
	named, ok := ref.(reference.Named)
	if !ok {
		if dg, ok := ref.(reference.Digested); ok {
			return resolved{image: image, digest: new(dg.Digest().String())}
		}
		return resolved{image: image, err: "the image reference has no name"}
	}
	if c, ok := named.(reference.Canonical); ok {
		out := resolved{image: reference.FamiliarString(c), digest: new(c.Digest().String())}
		if res, err := d.inspectDistribution(ctx, out.image, auths); err == nil {
			out.platforms, out.platformsKnown = imagePlatforms(res), true
		}
		return out
	}
	tagged, ok := reference.TagNameOnly(named).(reference.NamedTagged)
	if !ok {
		return resolved{image: image, err: "the image reference has no tag"}
	}
	res, err := d.inspectDistribution(ctx, reference.FamiliarString(tagged), auths)
	if err != nil {
		return resolved{image: image, err: set.MaskString(err.Error())}
	}
	pinned, err := reference.WithDigest(tagged, res.Descriptor.Digest)
	if err != nil {
		return resolved{image: image, err: err.Error()}
	}
	return resolved{image: reference.FamiliarString(pinned), digest: new(res.Descriptor.Digest.String()),
		platforms: imagePlatforms(res), platformsKnown: true}
}

// inspectDistribution asks the image's registry, through the engine, for
// what it has of the image, with the credentials of its registry.
func (d *Driver) inspectDistribution(ctx context.Context, image string, auths []protocol.RegistryAuth) (
	client.DistributionInspectResult, error) {
	auth, err := registryAuth(auths, image)
	if err != nil {
		return client.DistributionInspectResult{}, errors.New("the registry's credentials: " + err.Error())
	}
	ctx, cancel := context.WithTimeout(ctx, 2*timeout)
	defer cancel()
	res, err := d.docker.DistributionInspect(ctx, image, client.DistributionInspectOptions{EncodedRegistryAuth: auth})
	if err != nil {
		return res, errors.New(dockerMessage(err))
	}
	return res, nil
}

// imagePlatforms returns the platforms of a distribution inspect as moby's
// imageDigestAndPlatforms sets them in a service's placement: without
// attestations, whose platform is unknown, an arm architecture as none,
// since a node reports armv7l, and each os and architecture once.
func imagePlatforms(res client.DistributionInspectResult) []swarm.Platform {
	var out []swarm.Platform
	for _, p := range res.Platforms {
		if p.OS == "unknown" || p.Architecture == "unknown" {
			continue
		}
		pl := swarm.Platform{OS: p.OS, Architecture: p.Architecture}
		if strings.EqualFold(pl.Architecture, "arm") {
			pl.Architecture = ""
		}
		if !slices.Contains(out, pl) {
			out = append(out, pl)
		}
	}
	return out
}

// withPlatforms returns the placement with the platforms that the deploy
// would set, as moby's resolveContainerSpecImage does when the image has
// any. When the registry couldn't say, they're those of the running
// service, the zero one for a new service: the preview lists none as
// removed, since it can't tell.
func withPlatforms(p *swarm.Placement, img resolved, running swarm.Service) *swarm.Placement {
	platforms := img.platforms
	if !img.platformsKnown {
		platforms = nil
		if rp := running.Spec.TaskTemplate.Placement; rp != nil {
			platforms = rp.Platforms
		}
	}
	if len(platforms) == 0 {
		return p
	}
	out := swarm.Placement{}
	if p != nil {
		out = *p
	}
	out.Platforms = slices.Clone(platforms)
	return &out
}

// previewService returns what a deploy would do to the service with the
// name, whose converted spec is spec, and whose image img is.
func (n namer) previewService(name string, spec swarm.ServiceSpec, img resolved, cur current) protocol.ServicePreview {
	file := spec.TaskTemplate.ContainerSpec.Image
	spec.TaskTemplate.ContainerSpec.Image = img.image
	ip := &protocol.ImagePreview{Image: file, Digest: img.digest, Error: img.err}
	out := protocol.ServicePreview{Name: name, Reasons: []string{}, Changes: []protocol.FieldChange{}, Image: ip}
	running, exists := cur.services[name]
	spec.TaskTemplate.Placement = withPlatforms(spec.TaskTemplate.Placement, img, running)
	if !exists {
		out.Action, out.Restart = protocol.PreviewCreate, protocol.RestartNo
		// Its fields, which nothing has before.
		for f, items := range n.fieldItems(spec) {
			if f != "environment_values" && len(items) > 0 && items[0] != "" {
				out.Changes = append(out.Changes, protocol.FieldChange{Field: f, Before: []string{}, After: items})
			}
		}
		slices.SortStableFunc(out.Changes, func(a, b protocol.FieldChange) int {
			return slices.Index(fieldOrder, a.Field) - slices.Index(fieldOrder, b.Field)
		})
		if img.digest == nil && img.err != "" {
			out.Changes = withImage(out.Changes, nil, imageUnknown(file, img.err))
		}
		return out
	}
	// As deployServices does: a stack deploy has no --force.
	spec.TaskTemplate.ForceUpdate = running.Spec.TaskTemplate.ForceUpdate
	runningImage := ""
	if cs := running.Spec.TaskTemplate.ContainerSpec; cs != nil {
		runningImage = cs.Image
	}
	name0, digest0 := imageParts(runningImage)
	ip.Running, ip.RunningDigest = new(name0), digest0
	fileName, _ := imageParts(file)
	sameTag := familiar(fileName) == familiar(name0)
	ip.TagMoved = sameTag && digest0 != nil && img.digest != nil && *digest0 != *img.digest
	unknown := img.digest == nil && img.err != "" && sameTag
	before, after := running.Spec, spec
	if unknown {
		// The digest that the deploy would pin is the one thing it can't
		// tell: the rest decides, and the restart is maybe at least.
		before.TaskTemplate = withoutImage(before.TaskTemplate)
		after.TaskTemplate = withoutImage(after.TaskTemplate)
	}
	same := reflect.DeepEqual(n.taskForm(before.TaskTemplate), n.taskForm(after.TaskTemplate)) &&
		reflect.DeepEqual(endpointForm(before.EndpointSpec), endpointForm(after.EndpointSpec)) &&
		reflect.DeepEqual(specForm(before), specForm(after))
	out.Changes = n.changes(running.Spec, spec)
	if unknown {
		out.Changes = withImage(slices.DeleteFunc(out.Changes, func(c protocol.FieldChange) bool { return c.Field == "image" }),
			[]string{runningImage}, imageUnknown(file, img.err))
	}
	switch {
	case same && !unknown:
		out.Action = protocol.PreviewUnchanged
		out.Changes = []protocol.FieldChange{}
	default:
		out.Action = protocol.PreviewUpdate
		if len(out.Changes) == 0 {
			out.Changes = []protocol.FieldChange{n.otherChange(running.Spec, spec)}
		}
	}
	if same && !unknown && !jobMode(spec.Mode) {
		out.Restart = protocol.RestartNo
		return out
	}
	out.Restart, out.Reasons = n.restartOf(running, spec, cur.tasks[running.ID], cur.nodes, unknown)
	if ip.TagMoved && out.Restart == protocol.RestartYes {
		out.Reasons = append([]string{"its image's tag names another digest now"}, out.Reasons...)
	}
	return out
}

// imageUnknown is the image's line when its digest is unknown.
func imageUnknown(image, why string) []string {
	return []string{image + " (the digest that the deploy pins is unknown: " + why + ")"}
}

// withImage returns the changes with the image's change first.
func withImage(cs []protocol.FieldChange, before, after []string) []protocol.FieldChange {
	cs = slices.DeleteFunc(cs, func(c protocol.FieldChange) bool { return c.Field == "image" })
	return append([]protocol.FieldChange{{Field: "image", Before: orNone(before), After: after}}, cs...)
}

// withoutImage returns the task template without its image.
func withoutImage(t swarm.TaskSpec) swarm.TaskSpec {
	if t.ContainerSpec != nil {
		c := *t.ContainerSpec
		c.Image = ""
		t.ContainerSpec = &c
	}
	return t
}

// familiar returns an image reference in its familiar form, such as
// whoami:latest for docker.io/library/whoami, or as it is when it doesn't
// parse.
func familiar(image string) string {
	ref, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return image
	}
	return reference.FamiliarString(reference.TagNameOnly(ref))
}

// previewObjects returns the configs and the secrets that a deploy would
// create, those of the request that don't exist, and those of the stack's
// managed ones of older revisions that its cleanup would remove, or keep
// (DEP-08): after the deploy, the previous spec of each of the stack's
// services that stays is the spec that it runs now, and the services of
// other stacks keep theirs.
func previewObjects(req protocol.PreviewStackRequest, cur current, specs map[string]swarm.ServiceSpec) (
	configs, secrets []protocol.ObjectPreview) {
	configs, secrets = []protocol.ObjectPreview{}, []protocol.ObjectPreview{}
	add := func(kind string, o protocol.ObjectPreview) {
		if kind == protocol.ObjectConfig {
			configs = append(configs, o)
		} else {
			secrets = append(secrets, o)
		}
	}
	keep := map[string]bool{}
	for _, o := range req.Objects {
		keep[o.Kind+" "+o.Name] = true
		exists := cur.configs[o.Name]
		if o.Kind == protocol.ObjectSecret {
			exists = cur.secrets[o.Name]
		}
		if !exists {
			add(o.Kind, protocol.ObjectPreview{Name: o.Name, Action: protocol.PreviewCreate})
		}
	}
	usedBy := map[string]string{}
	use := func(spec *swarm.ServiceSpec, service string) {
		if spec == nil || spec.TaskTemplate.ContainerSpec == nil {
			return
		}
		for _, c := range spec.TaskTemplate.ContainerSpec.Configs {
			usedBy[protocol.ObjectConfig+" "+c.ConfigName] = cmp.Or(usedBy[protocol.ObjectConfig+" "+c.ConfigName], service)
		}
		for _, s := range spec.TaskTemplate.ContainerSpec.Secrets {
			usedBy[protocol.ObjectSecret+" "+s.SecretName] = cmp.Or(usedBy[protocol.ObjectSecret+" "+s.SecretName], service)
		}
	}
	for _, s := range cur.all {
		if _, ours := cur.services[s.Spec.Name]; ours {
			if _, stays := specs[s.Spec.Name]; stays {
				use(&s.Spec, s.Spec.Name)
			}
			continue
		}
		use(&s.Spec, s.Spec.Name)
		use(s.PreviousSpec, s.Spec.Name)
	}
	for _, o := range cur.managed {
		if keep[o.Kind+" "+o.Name] {
			continue
		}
		if service := usedBy[o.Kind+" "+o.Name]; service != "" {
			add(o.Kind, protocol.ObjectPreview{Name: o.Name, Action: protocol.PreviewKeep,
				Reason: "the service " + service + " uses it, or will through its previous spec, which a rollback goes back to"})
			continue
		}
		add(o.Kind, protocol.ObjectPreview{Name: o.Name, Action: protocol.PreviewRemove,
			Reason: "an older revision's, which the deploy's cleanup removes once it succeeds"})
	}
	return configs, secrets
}

// cliWarning returns a warning when the host's docker CLI, which a deploy
// runs, isn't of the major and minor version of the docker/cli packages
// that converted the file, or is missing; or "".
func (d *Driver) cliWarning(ctx context.Context) string {
	host := d.cliVersion(ctx)
	if host == "" {
		return "the host has no docker CLI: a deploy would fail with docker_unavailable"
	}
	pinned := ""
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, m := range bi.Deps {
			if m.Path == dockerCLIModule {
				pinned = strings.TrimSuffix(strings.TrimPrefix(m.Version, "v"), "+incompatible")
			}
		}
	}
	if pinned == "" || majorMinor(host) == majorMinor(pinned) {
		return ""
	}
	return fmt.Sprintf("the host's docker CLI is %s, and the preview converts the file as docker/cli %s does: where they "+
		"convert it differently, the deploy may do otherwise", host, pinned)
}

// majorMinor returns a version's major and minor numbers.
func majorMinor(v string) string {
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return v
	}
	return parts[0] + "." + parts[1]
}
