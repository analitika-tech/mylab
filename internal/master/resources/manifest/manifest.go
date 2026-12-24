// Package manifest validates the content of a Kubernetes project's resource
// revisions (K8S-05, DESIGN §10, P35): a YAML file of one or more Kubernetes
// objects, each problem at its line and column, with a code, such as
// documents[1].spec.template.spec.containers[0].image. It never changes the
// content, and asks no cluster: what only the cluster can tell, such as
// whether an unknown kind is cluster-scoped, K8S-06's dry run does. A
// cluster-scoped kind that the project allows, by its allowlist, is an
// object without a namespace (K8S-14), and so is a custom resource whose
// CustomResourceDefinition, in the same file, says it's cluster-scoped.
package manifest

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/analitika-tech/mylab/protocol"
)

// ContentType is the content type of a resource's revisions.
const ContentType = "application/vnd.mylab.kubernetes+yaml"

// The codes of the problems.
const (
	CodeYAMLInvalid              = "yaml_invalid"
	CodeObjectInvalid            = "object_invalid"
	CodeNamespaceUnknown         = "namespace_unknown"
	CodeClusterScopedKind        = "cluster_scoped_kind"
	CodeObjectDuplicate          = "object_duplicate"
	CodeObjectOwned              = "object_owned"
	CodeLabelReserved            = "label_reserved"
	CodeSecretVariableNotAllowed = "secret_variable_not_allowed"
	CodeVariableReserved         = "variable_reserved"
	CodeNoObjects                = "no_objects"
	// The warnings'.
	CodeVariableMissing  = "variable_missing"
	CodeImageUnpinned    = "image_unpinned"
	CodeServiceUnmatched = "service_unmatched"
	CodeRequestsMissing  = "requests_missing"
)

// Problem is an error or a warning, at its position: Line and Column count
// from 1, and are 0 without one. Message starts with the code.
type Problem struct {
	Code     string
	Location string
	Message  string
	Line     int
	Column   int
}

// Object is an object of the file: its group, "" for the core group, its
// version, its kind, its namespace, "" for a cluster-scoped object
// (K8S-14), and its name, in its document, which counts from 0.
type Object struct {
	Group, Version, Kind, Namespace, Name string
	Document                              int
}

// Key is what makes an object one: its group, kind, namespace and name.
type Key struct {
	Group, Kind, Namespace, Name string
}

// Key returns the object's key.
func (o Object) Key() Key {
	return Key{Group: o.Group, Kind: o.Kind, Namespace: o.Namespace, Name: o.Name}
}

// Reference is a variable that the file references: whether only in a
// Secret's stringData, where a secret variable may be, and whether it's
// required, without a default.
type Reference struct {
	Name     string
	InSecret bool
	Required bool
}

// Report is what the validation found.
type Report struct {
	Valid    bool
	Errors   []Problem
	Warnings []Problem
	// Objects are the file's objects, in its order.
	Objects []Object
	// References are the variables that the file references, by name,
	// and Missing the required ones that neither the project nor the
	// platform has, sorted.
	References []Reference
	Missing    []string
}

// Options say what the validation knows besides the content.
type Options struct {
	// DefaultNamespace is the resource's, for the objects that name none.
	DefaultNamespace string
	// Namespaces returns the names of the project's namespaces (K8S-04).
	Namespaces func() ([]string, error)
	// Owners returns, of the keys, those that another resource of the
	// project has, with its name.
	Owners func(keys []Key) (map[Key]string, error)
	// Kinds returns, of the names, those of the project's and the
	// platform's variables, each with whether it's secret.
	Kinds func(names []string) (map[string]bool, error)
	// ClusterKinds are the cluster-scoped kinds that the project may
	// deploy, its allowlist, which an admin sets (K8S-14): empty, none.
	ClusterKinds []protocol.KubeGroupKind
}

var (
	// reference is Compose's interpolation pattern (DEP-02): $$ is an
	// escape, $NAME and ${NAME} are references, with :-, -, :? or ? and
	// what follows.
	reference = regexp.MustCompile(`\$(?i:(?P<escaped>\$)|(?P<named>[_a-z][_a-z0-9]*(?::?[-?][^}]*)?)|{(?P<braced>[_a-z][_a-z0-9]*(?::?[-?][^}]*)?)}|(?P<invalid>))`)
	// apiVersionForm is an object's apiVersion: a version, or a group and
	// a version.
	apiVersionForm = regexp.MustCompile(`^(?:([a-z0-9]([-a-z0-9.]*[a-z0-9])?)/)?(v[0-9][a-z0-9]*)$`)
)

// clusterScoped are the cluster-scoped kinds that myLab knows, by group and
// kind, which a resource holds only when the project allows them (K8S-14):
// otherwise myLab deploys into the project's namespaces only. A Namespace
// is never a resource's: myLab creates the project's (K8S-04).
var clusterScoped = map[[2]string]bool{
	{"", "Namespace"}: true, {"", "Node"}: true, {"", "PersistentVolume"}: true,
	{"rbac.authorization.k8s.io", "ClusterRole"}: true, {"rbac.authorization.k8s.io", "ClusterRoleBinding"}: true,
	{"apiextensions.k8s.io", "CustomResourceDefinition"}: true, {"storage.k8s.io", "StorageClass"}: true,
	{"scheduling.k8s.io", "PriorityClass"}: true, {"networking.k8s.io", "IngressClass"}: true,
	{"node.k8s.io", "RuntimeClass"}:                                    true,
	{"admissionregistration.k8s.io", "MutatingWebhookConfiguration"}:   true,
	{"admissionregistration.k8s.io", "ValidatingWebhookConfiguration"}: true,
	{"apiregistration.k8s.io", "APIService"}:                           true,
	{"storage.k8s.io", "CSIDriver"}:                                    true, {"storage.k8s.io", "VolumeAttachment"}: true,
}

// podSpecs are where the kinds of workloads keep their pod template: the
// path of its spec, and of its labels, from the object.
var podSpecs = map[[2]string][2][]string{
	{"", "Pod"}:                   {{"spec"}, {"metadata", "labels"}},
	{"apps", "Deployment"}:        {{"spec", "template", "spec"}, {"spec", "template", "metadata", "labels"}},
	{"apps", "ReplicaSet"}:        {{"spec", "template", "spec"}, {"spec", "template", "metadata", "labels"}},
	{"apps", "StatefulSet"}:       {{"spec", "template", "spec"}, {"spec", "template", "metadata", "labels"}},
	{"apps", "DaemonSet"}:         {{"spec", "template", "spec"}, {"spec", "template", "metadata", "labels"}},
	{"batch", "Job"}:              {{"spec", "template", "spec"}, {"spec", "template", "metadata", "labels"}},
	{"batch", "CronJob"}:          {{"spec", "jobTemplate", "spec", "template", "spec"}, {"spec", "jobTemplate", "spec", "template", "metadata", "labels"}},
	{"", "ReplicationController"}: {{"spec", "template", "spec"}, {"spec", "template", "metadata", "labels"}},
}

// reservedVariable reports whether a variable's name is reserved (DESIGN
// §10).
func reservedVariable(name string) bool {
	switch name {
	case "PATH", "HOME", "USER", "SHELL":
		return true
	}
	return strings.HasPrefix(name, "MYLAB_") || strings.HasPrefix(name, "DOCKER_")
}

// IsClusterScoped reports whether myLab knows the kind of the group as a
// cluster-scoped one.
func IsClusterScoped(group, kind string) bool { return clusterScoped[[2]string{group, kind}] }

// validation is the state of one validation.
type validation struct {
	opts   Options
	report Report
	refs   []foundRef
	// crdScopes are the scopes, Namespaced or Cluster, of the kinds that
	// the file's CustomResourceDefinitions define, by group and kind.
	crdScopes map[[2]string]string
	// templates are the labels of the pod templates, by namespace, for the
	// Services' selectors.
	templates map[string][]map[string]string
	services  []service
	// names are the objects' metadata.name, in the order of the report's
	// objects.
	names []*yaml.Node
}

type foundRef struct {
	Reference
	location string
	node     *yaml.Node
}

type service struct {
	namespace, location string
	node                *yaml.Node
	selector            map[string]string
}

func (v *validation) fail(code, location string, n *yaml.Node, format string, args ...any) {
	v.report.Errors = append(v.report.Errors, at(code, location, n, fmt.Sprintf(format, args...)))
}

func (v *validation) warn(code, location string, n *yaml.Node, format string, args ...any) {
	v.report.Warnings = append(v.report.Warnings, at(code, location, n, fmt.Sprintf(format, args...)))
}

func at(code, location string, n *yaml.Node, message string) Problem {
	p := Problem{Code: code, Location: location, Message: code + ": " + message}
	if n != nil {
		p.Line, p.Column = n.Line, n.Column
	}
	return p
}

// Validate validates the content of a revision.
func Validate(content string, opts Options) (Report, error) {
	v := &validation{opts: opts, templates: map[string][]map[string]string{}}
	var namespaces []string
	if opts.Namespaces != nil {
		var err error
		if namespaces, err = opts.Namespaces(); err != nil {
			return Report{}, err
		}
	}
	dec := yaml.NewDecoder(strings.NewReader(content))
	var (
		docs    []*yaml.Node
		yamlErr *Problem
	)
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			yamlErr = &Problem{Code: CodeYAMLInvalid,
				Message: CodeYAMLInvalid + ": the file isn't valid YAML: " + err.Error(), Line: yamlLine(err)}
			break
		}
		docs = append(docs, &doc)
	}
	// The file's CustomResourceDefinitions say which of their kinds are
	// cluster-scoped, wherever their objects are in the file.
	v.crdScopes = crdScopes(docs)
	for i, doc := range docs {
		v.document(i, doc, namespaces)
	}
	if yamlErr != nil {
		v.report.Errors = append(v.report.Errors, *yamlErr)
	}
	if len(v.report.Errors) == 0 && len(v.report.Objects) == 0 {
		v.report.Errors = append(v.report.Errors, Problem{Code: CodeNoObjects,
			Message: CodeNoObjects + ": the file has no object: a resource holds one or more"})
	}
	v.checkServices()
	if err := v.checkOwners(); err != nil {
		return Report{}, err
	}
	if err := v.checkReferences(); err != nil {
		return Report{}, err
	}
	v.report.Valid = len(v.report.Errors) == 0
	if v.report.Errors == nil {
		v.report.Errors = []Problem{}
	}
	if v.report.Warnings == nil {
		v.report.Warnings = []Problem{}
	}
	if v.report.Objects == nil {
		v.report.Objects = []Object{}
	}
	if v.report.References == nil {
		v.report.References = []Reference{}
	}
	if v.report.Missing == nil {
		v.report.Missing = []string{}
	}
	return v.report, nil
}

// crdScopes returns the scopes of the kinds that the documents'
// CustomResourceDefinitions define, Namespaced or Cluster, by their groups
// and kinds.
func crdScopes(docs []*yaml.Node) map[[2]string]string {
	out := map[[2]string]string{}
	for _, doc := range docs {
		if len(doc.Content) == 0 {
			continue
		}
		root := resolve(doc.Content[0])
		group, _, _ := strings.Cut(scalar(child(root, "apiVersion")), "/")
		if !protocol.IsCRD(group, scalar(child(root, "kind"))) {
			continue
		}
		spec := child(root, "spec")
		g, k := scalar(child(spec, "group")), scalar(child(child(spec, "names"), "kind"))
		if g != "" && k != "" {
			out[[2]string{g, k}] = scalar(child(spec, "scope"))
		}
	}
	return out
}

// kindName names a kind with its group, as an allowlist's entry does:
// apiextensions.k8s.io/CustomResourceDefinition, or PersistentVolume for
// the core group.
func kindName(group, kind string) string {
	if group == "" {
		return kind
	}
	return group + "/" + kind
}

// lineOf is where a YAML error names its line.
var lineOf = regexp.MustCompile(`line (\d+)`)

// yamlLine returns the line that a YAML error names, or 0.
func yamlLine(err error) int {
	m := lineOf.FindStringSubmatch(err.Error())
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// document checks the i-th document, an object.
func (v *validation) document(i int, doc *yaml.Node, namespaces []string) {
	loc := fmt.Sprintf("documents[%d]", i)
	if len(doc.Content) == 0 {
		return
	}
	root := resolve(doc.Content[0])
	if root.Kind == yaml.ScalarNode && (root.Tag == "!!null" || root.Value == "") {
		// An empty document.
		return
	}
	if root.Kind != yaml.MappingNode {
		v.fail(CodeObjectInvalid, loc, root, "the document isn't an object: a mapping with apiVersion, kind and metadata.name")
		return
	}
	apiVersion := scalar(child(root, "apiVersion"))
	kind := scalar(child(root, "kind"))
	meta := child(root, "metadata")
	name := scalar(child(meta, "name"))
	ok := true
	m := apiVersionForm.FindStringSubmatch(apiVersion)
	switch {
	case apiVersion == "":
		v.fail(CodeObjectInvalid, loc+".apiVersion", root, "the object has no apiVersion")
		ok = false
	case m == nil:
		v.fail(CodeObjectInvalid, loc+".apiVersion", child(root, "apiVersion"), "%q isn't an apiVersion, such as v1 or apps/v1", apiVersion)
		ok = false
	}
	if kind == "" {
		v.fail(CodeObjectInvalid, loc+".kind", root, "the object has no kind")
		ok = false
	}
	if name == "" {
		v.fail(CodeObjectInvalid, loc+".metadata.name", cmp.Or(meta, root), "the object has no metadata.name")
		ok = false
	}
	v.walk(loc, root, false)
	if !ok {
		return
	}
	group, version := m[1], m[3]
	obj := Object{Group: group, Version: version, Kind: kind, Name: name, Document: i}
	v.checkLabels(loc+".metadata.labels", child(meta, "labels"))
	cluster := clusterScoped[[2]string{group, kind}] || v.crdScopes[[2]string{group, kind}] == "Cluster"
	switch {
	case group == "" && kind == "Namespace":
		v.fail(CodeClusterScopedKind, loc+".kind", child(root, "kind"),
			"a Namespace is never a resource's object: myLab creates the project's namespaces, with labctl namespace create")
		return
	case cluster && !protocol.Allowed(v.opts.ClusterKinds, group, kind):
		v.fail(CodeClusterScopedKind, loc+".kind", child(root, "kind"),
			"a %s is cluster-scoped, and the project doesn't allow the kind: a resource holds objects of the project's "+
				"namespaces only, and the cluster-scoped kinds that an admin allows, with labctl project update "+
				"--cluster-kinds %s", kind, kindName(group, kind))
		return
	}
	nsNode := child(meta, "namespace")
	if !cluster {
		obj.Namespace = cmp.Or(scalar(nsNode), v.opts.DefaultNamespace)
	}
	switch {
	case cluster:
		// The object has no namespace: one that it names is ignored, as
		// kubectl ignores it.
	case obj.Namespace == "":
		v.fail(CodeNamespaceUnknown, loc+".metadata.namespace", cmp.Or(meta, root),
			"the object names no namespace, and the resource has no default namespace: name one of the project's")
	case !slices.Contains(namespaces, obj.Namespace):
		v.fail(CodeNamespaceUnknown, loc+".metadata.namespace", cmp.Or(nsNode, meta, root),
			"the project has no namespace %s: create it first, with labctl namespace create %s", obj.Namespace, obj.Namespace)
	}
	for _, o := range v.report.Objects {
		if o.Key() == obj.Key() {
			v.fail(CodeObjectDuplicate, loc+".metadata.name", child(meta, "name"),
				"the %s is in documents[%d] already", protocol.KubeObjectID{Kind: kind, Namespace: obj.Namespace, Name: name},
				o.Document)
			return
		}
	}
	v.report.Objects = append(v.report.Objects, obj)
	v.names = append(v.names, child(meta, "name"))
	v.workload(loc, root, obj)
	if group == "" && kind == "Service" {
		if sel := child(child(root, "spec"), "selector"); sel != nil && len(entries(sel)) > 0 {
			labels := map[string]string{}
			for _, e := range entries(sel) {
				labels[e[0].Value] = scalar(e[1])
			}
			v.services = append(v.services, service{namespace: obj.Namespace, location: loc + ".spec.selector", node: sel,
				selector: labels})
		}
	}
}

// checkLabels refuses the labels that myLab sets.
func (v *validation) checkLabels(loc string, labels *yaml.Node) {
	for _, e := range entries(labels) {
		k := e[0].Value
		if k == "app.kubernetes.io/managed-by" || strings.HasPrefix(k, "mylab.") {
			v.fail(CodeLabelReserved, loc+"."+k, e[0], "myLab sets the label %s on the objects that it deploys: take it out", k)
		}
	}
}

// workload warns about a workload's containers: an image that isn't
// pinned to a tag other than latest, or a digest, and no resource
// requests. It keeps its pod template's labels, for the Services.
func (v *validation) workload(loc string, root *yaml.Node, obj Object) {
	paths, ok := podSpecs[[2]string{obj.Group, obj.Kind}]
	if !ok {
		return
	}
	spec := path(root, paths[0])
	labels := map[string]string{}
	for _, e := range entries(path(root, paths[1])) {
		labels[e[0].Value] = scalar(e[1])
	}
	v.templates[obj.Namespace] = append(v.templates[obj.Namespace], labels)
	specLoc := loc + "." + strings.Join(paths[0], ".")
	for _, field := range []string{"initContainers", "containers"} {
		list := child(spec, field)
		if list == nil || list.Kind != yaml.SequenceNode {
			continue
		}
		for j, c := range list.Content {
			c = resolve(c)
			cLoc := fmt.Sprintf("%s.%s[%d]", specLoc, field, j)
			if img := child(c, "image"); img != nil && unpinned(scalar(img)) {
				v.warn(CodeImageUnpinned, cLoc+".image", img,
					"the image %s has no tag, or latest: pin a tag or a digest, so that a deploy runs what was reviewed", scalar(img))
			}
			if field == "containers" && child(child(c, "resources"), "requests") == nil {
				v.warn(CodeRequestsMissing, cLoc+".resources", cmp.Or(child(c, "name"), c),
					"the container %s has no resource requests: the scheduler places it as if it needed nothing", scalar(child(c, "name")))
			}
		}
	}
}

// unpinned reports whether an image has no tag, or latest, and no digest.
// One with a variable in it isn't judged.
func unpinned(image string) bool {
	if image == "" || strings.Contains(image, "$") || strings.Contains(image, "@") {
		return false
	}
	last := image[strings.LastIndex(image, "/")+1:]
	_, tag, ok := strings.Cut(last, ":")
	return !ok || tag == "latest"
}

// checkServices warns about a Service whose selector matches no pod
// template of the file in its namespace.
func (v *validation) checkServices() {
	for _, s := range v.services {
		matched := false
		for _, labels := range v.templates[s.namespace] {
			all := true
			for k, val := range s.selector {
				if labels[k] != val {
					all = false
				}
			}
			matched = matched || all
		}
		if !matched {
			v.warn(CodeServiceUnmatched, s.location, s.node,
				"the selector matches no pod template of the file: the Service may select no pod")
		}
	}
}

// checkOwners refuses the objects that another resource has.
func (v *validation) checkOwners() error {
	if v.opts.Owners == nil || len(v.report.Objects) == 0 {
		return nil
	}
	keys := make([]Key, len(v.report.Objects))
	for i, o := range v.report.Objects {
		keys[i] = o.Key()
	}
	owners, err := v.opts.Owners(keys)
	if err != nil {
		return err
	}
	for i, o := range v.report.Objects {
		if owner, ok := owners[o.Key()]; ok {
			v.fail(CodeObjectOwned, fmt.Sprintf("documents[%d].metadata.name", o.Document), v.names[i],
				"the %s is the resource %s's: an object belongs to one resource",
				protocol.KubeObjectID{Kind: o.Kind, Namespace: o.Namespace, Name: o.Name}, owner)
		}
	}
	return nil
}

// walk collects the references of every scalar value under n: keys aren't
// interpolated. inSecret says that n is a value of a Secret's stringData.
func (v *validation) walk(loc string, n *yaml.Node, inSecret bool) {
	n = resolve(n)
	if n == nil {
		return
	}
	switch n.Kind {
	case yaml.ScalarNode:
		for _, m := range reference.FindAllStringSubmatch(n.Value, -1) {
			if m[1] != "" || m[2] == "" && m[3] == "" {
				// An escape, or a $ that isn't a reference.
				continue
			}
			expr := cmp.Or(m[2], m[3])
			name, required := expr, true
			if i := strings.IndexAny(expr, ":-?"); i >= 0 {
				name = expr[:i]
				op := expr[i:]
				required = strings.HasPrefix(op, "?") || strings.HasPrefix(op, ":?")
			}
			v.refs = append(v.refs, foundRef{Reference: Reference{Name: name, InSecret: inSecret, Required: required},
				location: loc, node: n})
		}
	case yaml.MappingNode:
		secret := isSecret(n)
		for _, e := range entries(n) {
			child := loc + "." + e[0].Value
			if secret && e[0].Value == "stringData" {
				for _, d := range entries(resolve(e[1])) {
					v.walk(child+"."+d[0].Value, d[1], true)
				}
				continue
			}
			v.walk(child, e[1], false)
		}
	case yaml.SequenceNode:
		for i, item := range n.Content {
			v.walk(fmt.Sprintf("%s[%d]", loc, i), item, false)
		}
	}
}

// isSecret reports whether a mapping is a core Secret.
func isSecret(n *yaml.Node) bool {
	return scalar(child(n, "apiVersion")) == "v1" && scalar(child(n, "kind")) == "Secret"
}

// checkReferences reports the references: reserved names and secret
// variables outside a Secret's stringData are errors, and the required
// references to variables that neither the project nor the platform has
// warnings.
func (v *validation) checkReferences() error {
	var names []string
	for _, r := range v.refs {
		names = append(names, r.Name)
	}
	kinds := map[string]bool{}
	if v.opts.Kinds != nil && len(names) > 0 {
		var err error
		if kinds, err = v.opts.Kinds(names); err != nil {
			return err
		}
	}
	seen := map[string]int{}
	missing := map[string]bool{}
	for _, r := range v.refs {
		secret, exists := kinds[r.Name]
		switch {
		case reservedVariable(r.Name):
			v.fail(CodeVariableReserved, r.location, r.node, "%s is a reserved name, which no variable has (DESIGN §10)", r.Name)
		case secret && !r.InSecret:
			v.fail(CodeSecretVariableNotAllowed, r.location, r.node,
				"%s is a secret variable, which a resource may reference only in a Secret's stringData: put it in a "+
					"Secret, and have the workload read it from there (P35)", r.Name)
		case !exists && r.Required:
			if !missing[r.Name] {
				v.warn(CodeVariableMissing, r.location, r.node,
					"neither the project nor the platform has the variable %s: deploying fails until one does", r.Name)
			}
			missing[r.Name] = true
		}
		if i, ok := seen[r.Name]; ok {
			v.report.References[i].Required = v.report.References[i].Required || r.Required
			v.report.References[i].InSecret = v.report.References[i].InSecret && r.InSecret
			continue
		}
		seen[r.Name] = len(v.report.References)
		v.report.References = append(v.report.References, r.Reference)
	}
	for name := range missing {
		v.report.Missing = append(v.report.Missing, name)
	}
	slices.Sort(v.report.Missing)
	slices.SortFunc(v.report.References, func(a, b Reference) int { return cmp.Compare(a.Name, b.Name) })
	return nil
}

// resolve follows an alias.
func resolve(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// entries returns a mapping's key and value pairs.
func entries(n *yaml.Node) [][2]*yaml.Node {
	n = resolve(n)
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	out := make([][2]*yaml.Node, 0, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		out = append(out, [2]*yaml.Node{n.Content[i], n.Content[i+1]})
	}
	return out
}

// child returns a mapping's value of the key, or nil.
func child(n *yaml.Node, key string) *yaml.Node {
	for _, e := range entries(n) {
		if e[0].Value == key {
			return resolve(e[1])
		}
	}
	return nil
}

// path returns the value at the keys, or nil.
func path(n *yaml.Node, keys []string) *yaml.Node {
	for _, k := range keys {
		n = child(n, k)
	}
	return n
}

// scalar returns a scalar's value, or "".
func scalar(n *yaml.Node) string {
	n = resolve(n)
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

// PodTemplate returns where an object of the group and kind keeps its pod
// template: the path of the pod's spec, and of the template's metadata,
// from the object, or false for a kind that has none. A Pod's metadata is
// its own.
func PodTemplate(group, kind string) (spec, metadata []string, ok bool) {
	paths, ok := podSpecs[[2]string{group, kind}]
	if !ok {
		return nil, nil, false
	}
	return paths[0], paths[1][:len(paths[1])-1], true
}

// ReferenceNames returns the names of the variables that s references, in
// its order, each once: an escape, $$, isn't one.
func ReferenceNames(s string) []string {
	var out []string
	for _, m := range reference.FindAllStringSubmatch(s, -1) {
		if m[1] != "" || m[2] == "" && m[3] == "" {
			continue
		}
		expr := cmp.Or(m[2], m[3])
		if i := strings.IndexAny(expr, ":-?"); i >= 0 {
			expr = expr[:i]
		}
		if !slices.Contains(out, expr) {
			out = append(out, expr)
		}
	}
	return out
}
