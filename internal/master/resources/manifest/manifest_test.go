package manifest_test

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/resources/manifest"
	"github.com/analitika-tech/mylab/protocol"
)

// opts are the options of a project with the namespaces shop and blog, the
// variables GREETING and DB_PASSWORD, which is secret, and a resource
// legacy that has the Service shop/old.
func opts() manifest.Options {
	return manifest.Options{
		Namespaces: func() ([]string, error) { return []string{"blog", "shop"}, nil },
		Owners: func(keys []manifest.Key) (map[manifest.Key]string, error) {
			out := map[manifest.Key]string{}
			for _, k := range keys {
				if k == (manifest.Key{Kind: "Service", Namespace: "shop", Name: "old"}) {
					out[k] = "legacy"
				}
			}
			return out, nil
		},
		Kinds: func(names []string) (map[string]bool, error) {
			out := map[string]bool{}
			for _, n := range names {
				switch n {
				case "GREETING":
					out[n] = false
				case "DB_PASSWORD":
					out[n] = true
				}
			}
			return out, nil
		},
	}
}

// problems returns the problems as "code location line:column".
func problems(ps []manifest.Problem) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Code + " " + p.Location + " " + strconv.Itoa(p.Line) + ":" + strconv.Itoa(p.Column)
	}
	return out
}

// whoami is valid: three objects, in their order, with their groups.
func TestWhoami(t *testing.T) {
	b, err := os.ReadFile("testdata/whoami.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r, err := manifest.Validate(string(b), opts())
	if err != nil {
		t.Fatal(err)
	}
	if !r.Valid || len(r.Errors) != 0 || len(r.Warnings) != 0 {
		t.Fatalf("whoami: valid %v, errors %v, warnings %v", r.Valid, problems(r.Errors), problems(r.Warnings))
	}
	want := []manifest.Object{
		{Group: "apps", Version: "v1", Kind: "Deployment", Namespace: "shop", Name: "whoami", Document: 0},
		{Version: "v1", Kind: "Service", Namespace: "shop", Name: "whoami", Document: 1},
		{Group: "networking.k8s.io", Version: "v1", Kind: "Ingress", Namespace: "shop", Name: "whoami", Document: 2},
	}
	if !slices.Equal(r.Objects, want) {
		t.Errorf("the objects are %+v, want %+v", r.Objects, want)
	}
}

// Each refusal at its place, with its code.
func TestRefusals(t *testing.T) {
	for _, tt := range []struct {
		name, content, defaultNamespace string
		want                            []string
	}{
		{"a cluster-scoped kind", "apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: x\n", "",
			[]string{"cluster_scoped_kind documents[0].kind 2:7"}},
		{"a namespace that the project hasn't",
			"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n  namespace: default\n", "",
			[]string{"namespace_unknown documents[0].metadata.namespace 5:14"}},
		{"no namespace, and no default", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n", "",
			[]string{"namespace_unknown documents[0].metadata.namespace 4:3"}},
		{"the same object twice",
			"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n", "shop",
			[]string{"object_duplicate documents[1].metadata.name 9:9"}},
		{"another resource's object", "apiVersion: v1\nkind: Service\nmetadata:\n  name: old\n", "shop",
			[]string{"object_owned documents[0].metadata.name 4:9"}},
		{"a label of myLab's", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n  labels:\n    mylab.resource_id: y\n", "shop",
			[]string{"label_reserved documents[0].metadata.labels.mylab.resource_id 6:5"}},
		{"a secret variable in a Deployment's env",
			"apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: x\nspec:\n  template:\n    spec:\n      containers:\n" +
				"        - name: c\n          image: a:1\n          resources: {requests: {cpu: 1m}}\n" +
				"          env:\n            - name: P\n              value: ${DB_PASSWORD}\n", "shop",
			[]string{"secret_variable_not_allowed documents[0].spec.template.spec.containers[0].env[0].value 14:22"}},
		{"a reserved variable", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\ndata:\n  a: ${MYLAB_TOKEN}\n", "shop",
			[]string{"variable_reserved documents[0].data.a 6:6"}},
		{"no apiVersion, kind or name", "metadata: {}\n", "shop",
			[]string{"object_invalid documents[0].apiVersion 1:1", "object_invalid documents[0].kind 1:1",
				"object_invalid documents[0].metadata.name 1:11"}},
		{"a document that isn't an object", "- a\n- b\n", "shop", []string{"object_invalid documents[0] 1:1"}},
		{"no object", "---\n---\n", "shop", []string{"no_objects  0:0"}},
		{"YAML that doesn't parse", "a: [1\n", "shop", []string{"yaml_invalid  0:0"}},
	} {
		o := opts()
		o.DefaultNamespace = tt.defaultNamespace
		r, err := manifest.Validate(tt.content, o)
		if err != nil {
			t.Fatal(err)
		}
		got := problems(r.Errors)
		if tt.name == "YAML that doesn't parse" && len(got) == 1 && strings.HasPrefix(got[0], "yaml_invalid") {
			got = []string{"yaml_invalid  0:0"}
		}
		if r.Valid || !slices.Equal(got, tt.want) {
			t.Errorf("%s: valid %v, errors %q, want %q", tt.name, r.Valid, got, tt.want)
		}
		for _, p := range r.Errors {
			if !strings.HasPrefix(p.Message, p.Code+": ") {
				t.Errorf("%s: the message %q doesn't start with its code", tt.name, p.Message)
			}
		}
	}
}

// A secret variable in a Secret's stringData is accepted, and its
// references list it; a missing one is a warning.
func TestVariables(t *testing.T) {
	content := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\nstringData:\n  password: ${DB_PASSWORD}\n" +
		"---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\ndata:\n  greeting: ${GREETING}\n" +
		"  other: ${NOPE}\n  fallback: ${LATER:-x}\n  escaped: $${NOT_ONE}\n"
	o := opts()
	o.DefaultNamespace = "shop"
	r, err := manifest.Validate(content, o)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Valid {
		t.Fatalf("errors: %q", problems(r.Errors))
	}
	want := []manifest.Reference{{Name: "DB_PASSWORD", InSecret: true, Required: true}, {Name: "GREETING", Required: true},
		{Name: "LATER"}, {Name: "NOPE", Required: true}}
	if !slices.Equal(r.References, want) {
		t.Errorf("the references are %+v, want %+v", r.References, want)
	}
	if !slices.Equal(r.Missing, []string{"NOPE"}) || !slices.Equal(problems(r.Warnings), []string{"variable_missing documents[1].data.other 14:10"}) {
		t.Errorf("missing %q, warnings %q", r.Missing, problems(r.Warnings))
	}
}

// The warnings: an image without a tag or with latest, a container without
// requests, and a Service whose selector matches no pod template.
func TestWarnings(t *testing.T) {
	content := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\nspec:\n  template:\n" +
		"    metadata:\n      labels: {app: web}\n    spec:\n      containers:\n        - name: a\n          image: nginx\n" +
		"        - name: b\n          image: nginx:latest\n          resources: {requests: {cpu: 1m}}\n" +
		"        - name: c\n          image: nginx@sha256:aaaa\n          resources: {requests: {cpu: 1m}}\n" +
		"---\napiVersion: v1\nkind: Service\nmetadata:\n  name: api\nspec:\n  selector: {app: api}\n"
	o := opts()
	o.DefaultNamespace = "shop"
	r, err := manifest.Validate(content, o)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"image_unpinned documents[0].spec.template.spec.containers[0].image 12:18",
		"requests_missing documents[0].spec.template.spec.containers[0].resources 11:17",
		"image_unpinned documents[0].spec.template.spec.containers[1].image 14:18",
		"service_unmatched documents[1].spec.selector 25:13",
	}
	if !r.Valid || !slices.Equal(problems(r.Warnings), want) {
		t.Errorf("valid %v, warnings %q, want %q", r.Valid, problems(r.Warnings), want)
	}
}

// crdFile is a CRD of the namespaced kind Widget, a Widget, a CRD of the
// cluster-scoped kind Gadget and a Gadget, whose namespace is ignored.
const crdFile = `apiVersion: example.com/v1
kind: Widget
metadata:
  name: w
spec: {size: 1}
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.com
spec:
  group: example.com
  scope: Namespaced
  names: {kind: Widget, plural: widgets}
---
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: gadgets.example.com
spec:
  group: example.com
  scope: Cluster
  names: {kind: Gadget, plural: gadgets}
---
apiVersion: example.com/v1
kind: Gadget
metadata:
  name: g
  namespace: shop
`

// A cluster-scoped kind is refused unless the project allows it: then it
// has no namespace, and neither has a custom resource whose CRD, in the
// file, says it's cluster-scoped; a CRD's namespaced kind is in the
// project's namespaces. A Namespace is never allowed (K8S-14).
func TestClusterKinds(t *testing.T) {
	o := opts()
	o.DefaultNamespace = "shop"
	r, err := manifest.Validate(crdFile, o)
	if err != nil {
		t.Fatal(err)
	}
	if got := problems(r.Errors); r.Valid || !slices.Equal(got, []string{"cluster_scoped_kind documents[1].kind 8:7",
		"cluster_scoped_kind documents[2].kind 17:7", "cluster_scoped_kind documents[3].kind 26:7"}) {
		t.Errorf("without the kinds: valid %v, errors %q", r.Valid, got)
	}
	if !strings.Contains(r.Errors[0].Message, "--cluster-kinds apiextensions.k8s.io/CustomResourceDefinition") {
		t.Errorf("the refusal says %q", r.Errors[0].Message)
	}

	o.ClusterKinds = []protocol.KubeGroupKind{{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"},
		{Group: "example.com", Kind: "*"}}
	r, err = manifest.Validate(crdFile, o)
	if err != nil {
		t.Fatal(err)
	}
	want := []manifest.Object{
		{Group: "example.com", Version: "v1", Kind: "Widget", Namespace: "shop", Name: "w", Document: 0},
		{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition", Name: "widgets.example.com", Document: 1},
		{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition", Name: "gadgets.example.com", Document: 2},
		{Group: "example.com", Version: "v1", Kind: "Gadget", Name: "g", Document: 3},
	}
	if !r.Valid || !slices.Equal(r.Objects, want) {
		t.Errorf("with the kinds: valid %v, errors %q, objects %+v", r.Valid, problems(r.Errors), r.Objects)
	}

	o.ClusterKinds = []protocol.KubeGroupKind{{Group: "*", Kind: "*"}}
	r, err = manifest.Validate("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: extra\n", o)
	if err != nil || r.Valid || len(r.Errors) != 1 || r.Errors[0].Code != manifest.CodeClusterScopedKind {
		t.Errorf("a Namespace, with every kind allowed: %+v, %v", r.Errors, err)
	}
}
