// Package plan is the planner of a resource's deploys (K8S-06, DESIGN §10,
// P35): it turns a resource's revision into the objects of k8s.apply. It
// validates the file again, since variables may have become secret since
// it was saved, fills in the variables that it references, the secret ones
// only in Secrets' stringData, labels every object and pod template with
// its project and resource, adds the pull secrets of the registries that
// the pod templates' images name, and annotates each pod template with the
// hash of the file's ConfigMaps and Secrets that it uses, so that a change
// to one rolls its pods out.
//
// The values exist only in memory, until the request is encoded to be
// sent; Wipe zeroes what it can. They're never stored: a revision keeps
// the file with its references.
package plan

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/distribution/reference"
	"go.yaml.in/yaml/v4"
	k8syaml "sigs.k8s.io/yaml"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/resources"
	"github.com/analitika-tech/myLab/internal/master/resources/manifest"
	"github.com/analitika-tech/myLab/internal/master/stacks/compose"
	stackplan "github.com/analitika-tech/myLab/internal/master/stacks/plan"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/platform/secret"
	"github.com/analitika-tech/myLab/protocol"
)

// Files validates a resource's file as a save does, without a permission
// check: resources.Service.
type Files interface {
	// Check validates the file for the project's resource, whose default
	// namespace is namespace.
	Check(ctx context.Context, projectID, resourceID, namespace, content string) (manifest.Report, error)
	// Namespaces returns the names of the project's namespaces.
	Namespaces(ctx context.Context, projectID string) ([]string, error)
	// ClusterKinds returns the cluster-scoped kinds that the project's
	// resources may hold (K8S-14).
	ClusterKinds(ctx context.Context, projectID string) ([]protocol.KubeGroupKind, error)
}

// Variables resolves the variables that a project can use, its own and the
// platform's.
type Variables interface {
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
// message.
var ErrPayloadTooLarge = apperr.New(apperr.Validation, "deploy_payload_too_large",
	"the deploy's request is larger than the protocol's largest message: split the resource in two")

// PullSecretPrefix starts the names of the pull secrets that a deploy adds.
const PullSecretPrefix = "mylab-pull-"

// hashLength is the length of the hashes in names and annotations.
const hashLength = 16

// Planner plans a resource's deploys.
type Planner struct {
	files Files
	vars  Variables
	regs  Registries
	// maxMessageBytes is the protocol's largest message, encoded.
	maxMessageBytes int
}

// New returns a planner whose requests fit messages of at most
// maxMessageBytes, protocol.DefaultLimits' when it's 0.
func New(files Files, vars Variables, regs Registries, maxMessageBytes int) *Planner {
	return &Planner{files: files, vars: vars, regs: regs,
		maxMessageBytes: cmp.Or(maxMessageBytes, protocol.DefaultLimits.MaxMessageBytes)}
}

// Target is the resource that a plan deploys.
type Target struct {
	ProjectID  string
	ResourceID string
	Name       string
	// Namespace is the resource's default namespace, or "".
	Namespace string
}

// Object is an object of the plan, as JSON, which holds the values of the
// secret variables in a Secret's stringData.
type Object struct {
	ID   protocol.KubeObjectID
	JSON secret.Value
}

// Plan is what a deploy applies.
type Plan struct {
	Target
	// RevisionNumber is the revision's, or 0 for a file that isn't saved.
	RevisionNumber int64
	ContentHash    string
	// Namespaces are the project's: those where the resource's objects may
	// be, which pruning looks in.
	Namespaces []string
	// ClusterKinds are the cluster-scoped kinds that the project allows
	// (K8S-14), which the worker checks too.
	ClusterKinds []protocol.KubeGroupKind
	// Adopt takes over the cluster-scoped objects that the cluster has
	// without myLab's labels (K8S-14): the caller sets it.
	Adopt bool
	// Objects are the file's objects, in its order, then the pull secrets.
	Objects []Object
	// Kinds are the kinds of the objects, sorted.
	Kinds []protocol.KubeGroupKind
	// VariablesUsed are the variables that it used, with their versions,
	// sorted by name.
	VariablesUsed []stackplan.Used
	// Hosts are the registries of the pod templates' images, and PullSecrets
	// those of them that the project has credentials for.
	Hosts       []string
	PullSecrets []string
	Warnings    []manifest.Problem
}

// Wipe zeroes the objects, which hold the secret values.
func (p *Plan) Wipe() {
	for _, o := range p.Objects {
		o.JSON.Wipe()
	}
}

// Request returns the request of k8s.apply, or k8s.dry_run, with the kinds
// that pruning lists, encoded. It holds the secret values: the caller
// clears it once it's sent.
func (p *Plan) Request(kinds []protocol.KubeGroupKind) (json.RawMessage, error) {
	objs := make([]json.RawMessage, len(p.Objects))
	for i, o := range p.Objects {
		objs[i] = o.JSON.Reveal()
	}
	b, err := json.Marshal(protocol.KubeApplyRequest{
		ProjectID: p.ProjectID, ResourceID: p.ResourceID, RevisionNumber: p.RevisionNumber, Namespaces: p.Namespaces,
		Kinds: append([]protocol.KubeGroupKind{}, kinds...), ClusterKinds: p.ClusterKinds, Adopt: p.Adopt, Objects: objs,
	})
	if err != nil {
		return nil, fmt.Errorf("plan: encode the deploy's request: %w", err)
	}
	return b, nil
}

// Plan plans a deploy of the content, the revision with the number and
// the hash, 0 and "" for a file that isn't saved, of the target. The file
// must pass the validation again: else resources.ErrInvalid. Required
// variables that neither the project nor the platform has are
// variables_missing, listing them all; optional ones take their defaults.
// A request over the protocol's largest message is ErrPayloadTooLarge. The
// caller wipes the plan.
func (pl *Planner) Plan(ctx context.Context, t Target, number int64, hash, content string) (*Plan, error) {
	report, err := pl.files.Check(ctx, t.ProjectID, t.ResourceID, t.Namespace, content)
	if err != nil {
		return nil, err
	}
	if !report.Valid {
		return nil, resources.InvalidError(report)
	}
	namespaces, err := pl.files.Namespaces(ctx, t.ProjectID)
	if err != nil {
		return nil, err
	}
	clusterKinds, err := pl.files.ClusterKinds(ctx, t.ProjectID)
	if err != nil {
		return nil, err
	}
	var required, optional []string
	for _, r := range report.References {
		if r.Required {
			required = append(required, r.Name)
		} else {
			optional = append(optional, r.Name)
		}
	}
	resolved, err := pl.vars.Resolve(ctx, t.ProjectID, required, optional)
	if err != nil {
		return nil, err
	}
	defer func() {
		for _, r := range resolved {
			r.Value.Wipe()
		}
	}()
	p := &Plan{Target: t, RevisionNumber: number, ContentHash: hash, Namespaces: namespaces, ClusterKinds: clusterKinds,
		Warnings: report.Warnings}
	ok := false
	defer func() {
		if !ok {
			p.Wipe()
		}
	}()
	byName := make(map[string]variables.Resolved, len(resolved))
	for _, r := range resolved {
		byName[r.Name] = r
		p.VariablesUsed = append(p.VariablesUsed, stackplan.Used{Name: r.Name, Version: r.Version, Secret: r.Secret, Scope: r.Scope})
	}
	slices.SortFunc(p.VariablesUsed, func(a, b stackplan.Used) int { return cmp.Compare(a.Name, b.Name) })

	docs, err := pl.objects(t, content, report, byName)
	if err != nil {
		return nil, err
	}
	pulls, err := pl.registries(ctx, p, docs)
	if err != nil {
		return nil, err
	}
	docs = append(docs, pulls...)
	configHashes(docs)
	kinds := map[protocol.KubeGroupKind]bool{}
	for _, d := range docs {
		b, err := json.Marshal(d.obj)
		if err != nil {
			return nil, fmt.Errorf("plan: encode the %s: %w", d.id, err)
		}
		p.Objects = append(p.Objects, Object{ID: d.id, JSON: secret.New(b)})
		kinds[protocol.KubeGroupKind{Group: d.id.Group, Kind: d.id.Kind}] = true
	}
	for k := range kinds {
		p.Kinds = append(p.Kinds, k)
	}
	SortKinds(p.Kinds)
	if err := pl.checkSize(p); err != nil {
		return nil, err
	}
	ok = true
	return p, nil
}

// IDs returns the IDs of the plan's objects, in its order.
func (p *Plan) IDs() []protocol.KubeObjectID {
	out := make([]protocol.KubeObjectID, len(p.Objects))
	for i, o := range p.Objects {
		out[i] = o.ID
	}
	return out
}

// SortKinds sorts kinds by their groups, then their names.
func SortKinds(kinds []protocol.KubeGroupKind) {
	slices.SortFunc(kinds, func(a, b protocol.KubeGroupKind) int {
		return cmp.Or(cmp.Compare(a.Group, b.Group), cmp.Compare(a.Kind, b.Kind))
	})
}

// doc is an object of the plan as it's built.
type doc struct {
	id  protocol.KubeObjectID
	obj map[string]any
	// keys are a Secret's keys' hashes of their sources, never of their
	// values: its AnnotationSecretKeys.
	keys map[string]string
	// pullHosts are the registries of its pod template's images.
	pullHosts []string
}

// objects interpolates the file's objects, and returns them, as JSON
// values, in their namespaces, labelled. A plain variable fills in any
// value, and a secret one a Secret's stringData only, which the validation
// made sure of.
func (pl *Planner) objects(t Target, content string, report manifest.Report, byName map[string]variables.Resolved) ([]*doc, error) {
	byDoc := map[int]manifest.Object{}
	for _, o := range report.Objects {
		byDoc[o.Document] = o
	}
	dec := yaml.NewDecoder(strings.NewReader(content))
	var out []*doc
	for i := 0; ; i++ {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("plan: the file, which the validation passed, doesn't decode: %w", err)
		}
		o, found := byDoc[i]
		if !found {
			// An empty document.
			continue
		}
		d := &doc{id: protocol.KubeObjectID{Group: o.Group, Kind: o.Kind, Namespace: o.Namespace, Name: o.Name}}
		isSecret := o.Group == "" && o.Kind == "Secret"
		if isSecret {
			d.keys = map[string]string{}
		}
		loc := fmt.Sprintf("documents[%d]", i)
		if err := interpolate(loc, &n, false, isSecret, byName, d.keys); err != nil {
			return nil, err
		}
		if d.obj, err = toJSON(&n); err != nil {
			return nil, resources.ErrInvalid.WithDetails(apperr.Detail{Location: loc, Message: err.Error()})
		}
		meta := mapAt(d.obj, "metadata")
		if o.Namespace == "" {
			// A cluster-scoped object of a kind that the project allows
			// (K8S-14).
			delete(meta, "namespace")
		} else {
			meta["namespace"] = o.Namespace
		}
		addLabels(meta, t)
		if isSecret {
			for k, v := range mapAt(d.obj, "data") {
				s, _ := v.(string)
				d.keys[k] = hashOf("data", s)
			}
			setAnnotation(meta, protocol.AnnotationSecretKeys, encodeKeys(d.keys))
		}
		if specPath, metaPath, ok := manifest.PodTemplate(o.Group, o.Kind); ok {
			addLabels(nestedMap(d.obj, metaPath), t)
			d.pullHosts = images(nestedMap(d.obj, specPath))
		}
		out = append(out, d)
	}
	return out, nil
}

// interpolate fills in the variables' references of every scalar value
// under n, but keys: a plain variable's anywhere, a secret one's in a
// Secret's stringData only. A value that wasn't quoted is typed again, so
// that replicas: ${REPLICAS} is a number. keys, for a Secret, gets each of
// its stringData's keys' hash of its template and the versions of the
// variables that it references.
func interpolate(loc string, n *yaml.Node, inSecret, isSecret bool, byName map[string]variables.Resolved,
	keys map[string]string) error {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n == nil {
		return nil
	}
	switch n.Kind {
	case yaml.DocumentNode:
		// The object, whose mapping is the Secret's.
		for _, c := range n.Content {
			if err := interpolate(loc, c, false, isSecret, byName, keys); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for i, c := range n.Content {
			if err := interpolate(fmt.Sprintf("%s[%d]", loc, i), c, false, false, byName, nil); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			l := loc + "." + k.Value
			if isSecret && k.Value == "stringData" && v.Kind == yaml.MappingNode {
				for j := 0; j+1 < len(v.Content); j += 2 {
					key, val := v.Content[j], v.Content[j+1]
					keys[key.Value] = secretKeyHash(val.Value, byName)
					if err := interpolate(l+"."+key.Value, val, true, false, byName, nil); err != nil {
						return err
					}
				}
				continue
			}
			if err := interpolate(l, v, false, false, byName, nil); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		if !strings.Contains(n.Value, "$") {
			return nil
		}
		lookup := func(name string) (string, bool) {
			r, found := byName[name]
			if !found || (r.Secret && !inSecret) {
				return "", false
			}
			return string(r.Value.Reveal()), true
		}
		v, err := compose.Interpolate(n.Value, lookup)
		if err != nil {
			return resources.ErrInvalid.WithDetails(apperr.Detail{Location: loc, Message: err.Error(), Line: n.Line, Column: n.Column})
		}
		if v != n.Value {
			n.Value = v
			if n.Style == 0 {
				n.Tag = ""
			}
		}
	}
	return nil
}

// secretKeyHash is a Secret's key's hash of its template and of the IDs
// and versions of the variables that it references, never of their
// values, which a hash of a short value would let be guessed, while the
// annotation is visible to anyone who reads the Secret's metadata.
func secretKeyHash(template string, byName map[string]variables.Resolved) string {
	parts := []string{"stringData", template}
	for _, name := range manifest.ReferenceNames(template) {
		if r, ok := byName[name]; ok {
			parts = append(parts, name+"="+r.ID+":"+strconv.FormatInt(r.Version, 10))
		} else {
			parts = append(parts, name+"=")
		}
	}
	return hashOf(parts...)
}

// hashOf is the hash of the parts, hashLength hexadecimal digits.
func hashOf(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s;", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))[:hashLength]
}

// encodeKeys encodes a Secret's keys' hashes, sorted, as JSON.
func encodeKeys(keys map[string]string) string {
	b, _ := json.Marshal(keys)
	return string(b)
}

// toJSON returns the document as a JSON value, converted as kubectl
// converts a manifest.
func toJSON(n *yaml.Node) (map[string]any, error) {
	y, err := yaml.Marshal(n)
	if err != nil {
		return nil, err
	}
	j, err := k8syaml.YAMLToJSON(y)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(j))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// mapAt returns the mapping at the key of m, which it adds when it's
// missing.
func mapAt(m map[string]any, key string) map[string]any {
	if c, ok := m[key].(map[string]any); ok {
		return c
	}
	c := map[string]any{}
	m[key] = c
	return c
}

// nestedMap returns the mapping at the path from m, adding those missing.
func nestedMap(m map[string]any, path []string) map[string]any {
	for _, k := range path {
		m = mapAt(m, k)
	}
	return m
}

// addLabels adds myLab's labels to the metadata.
func addLabels(meta map[string]any, t Target) {
	labels := mapAt(meta, "labels")
	labels[protocol.LabelManagedBy] = protocol.ManagedByMyLab
	labels[protocol.LabelProjectID] = t.ProjectID
	labels[protocol.LabelResourceID] = t.ResourceID
}

// setAnnotation sets an annotation of the metadata.
func setAnnotation(meta map[string]any, key, value string) {
	mapAt(meta, "annotations")[key] = value
}

// images returns the registries of the pod spec's containers' images, by
// Docker's rules for image references: an image that doesn't parse has
// none.
func images(spec map[string]any) []string {
	var hosts []string
	for _, field := range []string{"initContainers", "containers"} {
		list, _ := spec[field].([]any)
		for _, c := range list {
			cm, _ := c.(map[string]any)
			image, _ := cm["image"].(string)
			named, err := reference.ParseNormalizedNamed(image)
			if err != nil {
				continue
			}
			hosts = append(hosts, reference.Domain(named))
		}
	}
	slices.Sort(hosts)
	return slices.Compact(hosts)
}

// registries finds the credentials of the pod templates' images'
// registries that the project has, names a pull secret of each in the
// templates' imagePullSecrets, after the user's own, and returns those
// secrets, one per registry and namespace whose pod templates use it.
func (pl *Planner) registries(ctx context.Context, p *Plan, docs []*doc) ([]*doc, error) {
	for _, d := range docs {
		p.Hosts = append(p.Hosts, d.pullHosts...)
	}
	slices.Sort(p.Hosts)
	p.Hosts = slices.Compact(p.Hosts)
	if len(p.Hosts) == 0 {
		return nil, nil
	}
	creds, err := pl.regs.Credentials(ctx, p.ProjectID, p.Hosts)
	if err != nil {
		return nil, err
	}
	defer func() {
		for _, c := range creds {
			c.Password.Wipe()
		}
	}()
	type key struct{ host, namespace string }
	added := map[key]bool{}
	var pulls []*doc
	for _, d := range docs {
		specPath, _, ok := manifest.PodTemplate(d.id.Group, d.id.Kind)
		if !ok {
			continue
		}
		spec := nestedMap(d.obj, specPath)
		for _, host := range d.pullHosts {
			c, found := creds[host]
			if !found {
				continue
			}
			name := PullSecretName(p.ResourceID, host)
			addPullSecret(spec, name)
			k := key{host, d.id.Namespace}
			if added[k] {
				continue
			}
			added[k] = true
			if !slices.Contains(p.PullSecrets, host) {
				p.PullSecrets = append(p.PullSecrets, host)
			}
			pulls = append(pulls, pullSecret(p.Target, d.id.Namespace, name, host, c))
		}
	}
	slices.Sort(p.PullSecrets)
	slices.SortFunc(pulls, func(a, b *doc) int {
		return cmp.Or(cmp.Compare(a.id.Namespace, b.id.Namespace), cmp.Compare(a.id.Name, b.id.Name))
	})
	return pulls, nil
}

// configHashes annotates each pod template that uses a ConfigMap or a
// Secret of the file, in its namespace, by env, envFrom or volumes, with
// mylab.config_hash, the hash of their contents: a ConfigMap's data, and a
// Secret's keys' hashes of their sources. A change to one changes the
// template, which rolls its pods out. The pull secrets, which
// imagePullSecrets names, don't count.
func configHashes(docs []*doc) {
	content := map[protocol.KubeObjectID]string{}
	for _, d := range docs {
		switch {
		case d.id.Group == "" && d.id.Kind == "ConfigMap":
			b, _ := json.Marshal([]any{d.obj["data"], d.obj["binaryData"]})
			content[d.id] = hashOf("ConfigMap", string(b))
		case d.id.Group == "" && d.id.Kind == "Secret":
			content[d.id] = hashOf("Secret", encodeKeys(d.keys))
		}
	}
	for _, d := range docs {
		specPath, metaPath, ok := manifest.PodTemplate(d.id.Group, d.id.Kind)
		if !ok {
			continue
		}
		var parts []string
		for _, u := range uses(nestedMap(d.obj, specPath)) {
			id := protocol.KubeObjectID{Kind: u[0], Namespace: d.id.Namespace, Name: u[1]}
			if h, found := content[id]; found {
				parts = append(parts, u[0]+"/"+u[1]+"="+h)
			}
		}
		if len(parts) == 0 {
			continue
		}
		slices.Sort(parts)
		setAnnotation(nestedMap(d.obj, metaPath), protocol.AnnotationConfigHash, hashOf(slices.Compact(parts)...))
	}
}

// uses returns the ConfigMaps and Secrets that a pod spec uses, as their
// kinds and names: its containers' env and envFrom, and its volumes,
// projected ones included.
func uses(spec map[string]any) [][2]string {
	var out [][2]string
	name := func(m any, key string) string {
		mm, _ := m.(map[string]any)
		s, _ := mm[key].(string)
		return s
	}
	add := func(kind, n string) {
		if n != "" {
			out = append(out, [2]string{kind, n})
		}
	}
	for _, field := range []string{"initContainers", "containers"} {
		list, _ := spec[field].([]any)
		for _, c := range list {
			cm, _ := c.(map[string]any)
			env, _ := cm["env"].([]any)
			for _, e := range env {
				em, _ := e.(map[string]any)
				from, _ := em["valueFrom"].(map[string]any)
				add("ConfigMap", name(from["configMapKeyRef"], "name"))
				add("Secret", name(from["secretKeyRef"], "name"))
			}
			envFrom, _ := cm["envFrom"].([]any)
			for _, e := range envFrom {
				em, _ := e.(map[string]any)
				add("ConfigMap", name(em["configMapRef"], "name"))
				add("Secret", name(em["secretRef"], "name"))
			}
		}
	}
	vols, _ := spec["volumes"].([]any)
	for _, v := range vols {
		vm, _ := v.(map[string]any)
		add("ConfigMap", name(vm["configMap"], "name"))
		add("Secret", name(vm["secret"], "secretName"))
		projected, _ := vm["projected"].(map[string]any)
		sources, _ := projected["sources"].([]any)
		for _, src := range sources {
			sm, _ := src.(map[string]any)
			add("ConfigMap", name(sm["configMap"], "name"))
			add("Secret", name(sm["secret"], "name"))
		}
	}
	return out
}

// PullSecretName is the name of the resource's pull secret of the
// registry: mylab-pull- and the hash of the resource's ID and the host, so
// that each resource has its own, which pruning removes with it, and a
// name says nothing of the credentials.
func PullSecretName(resourceID, host string) string {
	return PullSecretPrefix + hashOf("pull", resourceID, host)
}

// addPullSecret names the secret in the pod spec's imagePullSecrets, once,
// after the user's own.
func addPullSecret(spec map[string]any, name string) {
	list, _ := spec["imagePullSecrets"].([]any)
	for _, e := range list {
		if em, ok := e.(map[string]any); ok && em["name"] == name {
			return
		}
	}
	spec["imagePullSecrets"] = append(list, map[string]any{"name": name})
}

// pullSecret returns the pull secret of the registry in the namespace: a
// kubernetes.io/dockerconfigjson Secret with the credential. Docker Hub's
// is under both of its names, as kubelets look it up.
func pullSecret(t Target, namespace, name, host string, c registries.Credential) *doc {
	user, password := c.Username, string(c.Password.Reveal())
	entry := map[string]string{"username": user, "password": password,
		"auth": base64.StdEncoding.EncodeToString([]byte(user + ":" + password))}
	auths := map[string]any{host: entry}
	if host == "docker.io" {
		auths["https://index.docker.io/v1/"] = entry
	}
	config, _ := json.Marshal(map[string]any{"auths": auths})
	meta := map[string]any{"name": name, "namespace": namespace}
	addLabels(meta, t)
	keys := map[string]string{".dockerconfigjson": hashOf("pull", host, user)}
	setAnnotation(meta, protocol.AnnotationSecretKeys, encodeKeys(keys))
	return &doc{
		id:   protocol.KubeObjectID{Kind: "Secret", Namespace: namespace, Name: name},
		keys: keys,
		obj: map[string]any{"apiVersion": "v1", "kind": "Secret", "type": "kubernetes.io/dockerconfigjson",
			"metadata": meta, "stringData": map[string]any{".dockerconfigjson": string(config)}},
	}
}

// checkSize returns ErrPayloadTooLarge, naming the largest objects, when
// the request, in its frame, is larger than the protocol's largest message.
func (pl *Planner) checkSize(p *Plan) error {
	payload, err := p.Request(p.Kinds)
	if err != nil {
		return err
	}
	defer clear(payload)
	frame, err := protocol.Encode(protocol.Frame{
		V: protocol.Version, Type: protocol.TypeRequest, ID: protocol.NewID(), Cmd: protocol.CmdK8sApply,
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
		return cmp.Compare(len(b.JSON.Reveal()), len(a.JSON.Reveal()))
	})
	details := []apperr.Detail{{
		Location: "request", Message: fmt.Sprintf("%d bytes, more than the protocol's %d", len(frame), pl.maxMessageBytes),
	}}
	for _, o := range largest[:min(3, len(largest))] {
		details = append(details, apperr.Detail{Location: "objects", Message: fmt.Sprintf("the %s: %d bytes", o.ID,
			len(o.JSON.Reveal()))})
	}
	return ErrPayloadTooLarge.WithDetails(details...)
}
