package plan_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/resources/manifest"
	"github.com/analitika-tech/myLab/internal/master/resources/plan"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/platform/secret"
	"github.com/analitika-tech/myLab/protocol"
)

// variable is a fake project variable.
type variable struct {
	id      string
	version int64
	secret  bool
	value   string
}

// fakeVars are a project's variables.
type fakeVars map[string]variable

func (f fakeVars) Kinds(_ context.Context, _ string, names []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, n := range names {
		if v, ok := f[n]; ok {
			out[n] = v.secret
		}
	}
	return out, nil
}

var errMissing = apperr.New(apperr.Validation, "variables_missing", "missing")

func (f fakeVars) Resolve(_ context.Context, _ string, required, optional []string) ([]variables.Resolved, error) {
	var out []variables.Resolved
	for _, n := range slices.Compact(slices.Sorted(slices.Values(slices.Concat(required, optional)))) {
		v, ok := f[n]
		if !ok {
			if slices.Contains(required, n) {
				return nil, errMissing
			}
			continue
		}
		out = append(out, variables.Resolved{ID: v.id, Name: n, Version: v.version, Secret: v.secret,
			Value: secret.FromString(v.value), Scope: variables.ScopeProject})
	}
	return out, nil
}

// fakeRegs are a project's registries' credentials, by host.
type fakeRegs map[string][2]string

func (f fakeRegs) Credentials(_ context.Context, _ string, hosts []string) (map[string]registries.Credential, error) {
	out := map[string]registries.Credential{}
	for _, h := range hosts {
		if c, ok := f[h]; ok {
			out[h] = registries.Credential{Host: h, Username: c[0], Password: secret.FromString(c[1])}
		}
	}
	return out, nil
}

// fakeFiles validates as the resources do, with the namespaces shop and
// db, and the allowed cluster-scoped kinds.
type fakeFiles struct {
	vars  fakeVars
	kinds []protocol.KubeGroupKind
}

func (f fakeFiles) Check(ctx context.Context, projectID, _, namespace, content string) (manifest.Report, error) {
	return manifest.Validate(content, manifest.Options{
		DefaultNamespace: namespace,
		Namespaces:       func() ([]string, error) { return []string{"db", "shop"}, nil },
		Kinds:            func(names []string) (map[string]bool, error) { return f.vars.Kinds(ctx, projectID, names) },
		ClusterKinds:     f.kinds,
	})
}

func (fakeFiles) Namespaces(context.Context, string) ([]string, error) {
	return []string{"db", "shop"}, nil
}

func (f fakeFiles) ClusterKinds(context.Context, string) ([]protocol.KubeGroupKind, error) {
	return f.kinds, nil
}

const file = `apiVersion: v1
kind: ConfigMap
metadata:
  name: settings
data:
  greeting: "${GREETING}"
  escaped: "$$HOME"
---
apiVersion: v1
kind: Secret
metadata:
  name: creds
stringData:
  api_key: "key=${API_KEY}"
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  labels:
    app: web
spec:
  replicas: ${REPLICAS}
  selector:
    matchLabels:
      app: web
  template:
    metadata:
      labels:
        app: web
    spec:
      imagePullSecrets:
        - name: own
      containers:
        - name: web
          image: registry.example.com/team/web:1.2
          env:
            - name: GREETING
              valueFrom:
                configMapKeyRef:
                  name: settings
                  key: greeting
          envFrom:
            - secretRef:
                name: creds
          resources:
            requests:
              cpu: 10m
---
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: db
spec:
  selector:
    app: web
  ports:
    - port: 80
`

const apiKey = "s3cr3t-api-key-value" //nolint:gosec // G101: a test's value.

func vars() fakeVars {
	return fakeVars{
		"GREETING": {id: "v1", version: 1, value: "hello"},
		"API_KEY":  {id: "v2", version: 3, secret: true, value: apiKey},
		"REPLICAS": {id: "v3", version: 1, value: "2"},
	}
}

func planner(v fakeVars) *plan.Planner {
	return plan.New(fakeFiles{vars: v}, v, fakeRegs{"registry.example.com": {"robot", "registry-password"}}, 0)
}

var target = plan.Target{ProjectID: "proj1", ResourceID: "res1", Name: "web", Namespace: "shop"}

// objects decodes the plan's objects, by kind and name.
func objects(t *testing.T, p *plan.Plan) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, o := range p.Objects {
		var m map[string]any
		if err := json.Unmarshal(o.JSON.Reveal(), &m); err != nil {
			t.Fatal(err)
		}
		out[o.ID.Kind+"/"+o.ID.Name] = m
	}
	return out
}

func get(m map[string]any, path ...string) any {
	var v any = m
	for _, k := range path {
		mm, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = mm[k]
	}
	return v
}

func TestPlan(t *testing.T) {
	p, err := planner(vars()).Plan(t.Context(), target, 4, "hash", file)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Wipe()
	objs := objects(t, p)
	if len(objs) != 5 {
		t.Fatalf("the objects are %v, want the file's four and a pull secret", slices.Sorted(func(yield func(string) bool) {
			for k := range objs {
				if !yield(k) {
					return
				}
			}
		}))
	}

	cm := objs["ConfigMap/settings"]
	if get(cm, "data", "greeting") != "hello" || get(cm, "data", "escaped") != "$HOME" {
		t.Errorf("the ConfigMap's data is %v", get(cm, "data"))
	}
	if get(cm, "metadata", "namespace") != "shop" {
		t.Errorf("the ConfigMap's namespace is %v, want the default", get(cm, "metadata", "namespace"))
	}
	for name, o := range objs {
		labels, _ := get(o, "metadata", "labels").(map[string]any)
		if labels[protocol.LabelManagedBy] != "mylab" || labels[protocol.LabelProjectID] != "proj1" ||
			labels[protocol.LabelResourceID] != "res1" {
			t.Errorf("the %s's labels are %v", name, labels)
		}
	}

	sec := objs["Secret/creds"]
	if get(sec, "stringData", "api_key") != "key="+apiKey {
		t.Errorf("the Secret's stringData is %v", get(sec, "stringData"))
	}
	keys, _ := get(sec, "metadata", "annotations", protocol.AnnotationSecretKeys).(string)
	if !strings.Contains(keys, `"api_key"`) || strings.Contains(keys, apiKey) {
		t.Errorf("the Secret's keys annotation is %q", keys)
	}

	dep := objs["Deployment/web"]
	if r, _ := get(dep, "spec", "replicas").(float64); r != 2 {
		t.Errorf("replicas is %#v, want the number 2", get(dep, "spec", "replicas"))
	}
	tmplLabels, _ := get(dep, "spec", "template", "metadata", "labels").(map[string]any)
	if tmplLabels["app"] != "web" || tmplLabels[protocol.LabelResourceID] != "res1" {
		t.Errorf("the pod template's labels are %v", tmplLabels)
	}
	hash, _ := get(dep, "spec", "template", "metadata", "annotations", protocol.AnnotationConfigHash).(string)
	if len(hash) != 16 {
		t.Errorf("the pod template's config hash is %q", hash)
	}
	pullName := plan.PullSecretName("res1", "registry.example.com")
	pulls, _ := get(dep, "spec", "template", "spec", "imagePullSecrets").([]any)
	if len(pulls) != 2 || get(pulls[0].(map[string]any), "name") != "own" || get(pulls[1].(map[string]any), "name") != pullName {
		t.Errorf("imagePullSecrets is %v, want own, then %s", pulls, pullName)
	}

	pull := objs["Secret/"+pullName]
	if get(pull, "type") != "kubernetes.io/dockerconfigjson" || get(pull, "metadata", "namespace") != "shop" {
		t.Errorf("the pull secret is %v", pull)
	}
	config, _ := get(pull, "stringData", ".dockerconfigjson").(string)
	if !strings.Contains(config, `"registry.example.com"`) || !strings.Contains(config, "registry-password") {
		t.Errorf("the pull secret's config is %q", config)
	}
	if p.PullSecrets[0] != "registry.example.com" || len(p.PullSecrets) != 1 {
		t.Errorf("the plan's pull secrets are %v", p.PullSecrets)
	}

	if objs["Service/web"]["metadata"].(map[string]any)["namespace"] != "db" {
		t.Errorf("the Service's own namespace isn't kept")
	}
	want := []protocol.KubeGroupKind{{Kind: "ConfigMap"}, {Kind: "Secret"}, {Kind: "Service"}, {Group: "apps", Kind: "Deployment"}}
	if !slices.Equal(p.Kinds, want) {
		t.Errorf("the kinds are %v, want %v", p.Kinds, want)
	}
	if len(p.VariablesUsed) != 3 || p.VariablesUsed[0].Name != "API_KEY" || !p.VariablesUsed[0].Secret {
		t.Errorf("the variables used are %v", p.VariablesUsed)
	}

	// The request holds the secret value, in the Secret only.
	req, err := p.Request(p.Kinds)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(req), apiKey) != 1 {
		t.Errorf("the request has the secret value %d times, want once, in the Secret", strings.Count(string(req), apiKey))
	}
	p.Wipe()
	for _, o := range p.Objects {
		if strings.Contains(string(o.JSON.Reveal()), apiKey) {
			t.Errorf("the %s still has the secret value after Wipe", o.ID)
		}
	}
}

// TestConfigHash checks that a change of a ConfigMap's value, or of a
// secret variable's version, changes the hash, and so rolls the pods out,
// and that nothing else does.
func TestConfigHash(t *testing.T) {
	hashOf := func(v fakeVars, content string) string {
		t.Helper()
		p, err := planner(v).Plan(t.Context(), target, 1, "", content)
		if err != nil {
			t.Fatal(err)
		}
		defer p.Wipe()
		h, _ := get(objects(t, p)["Deployment/web"], "spec", "template", "metadata", "annotations",
			protocol.AnnotationConfigHash).(string)
		return h
	}
	base := hashOf(vars(), file)
	changed := vars()
	changed["GREETING"] = variable{id: "v1", version: 2, value: "hi"}
	if hashOf(changed, file) == base {
		t.Error("a changed ConfigMap's value leaves the hash")
	}
	rotated := vars()
	rotated["API_KEY"] = variable{id: "v2", version: 4, secret: true, value: "another"}
	if hashOf(rotated, file) == base {
		t.Error("a secret variable's new version leaves the hash")
	}
	scaled := vars()
	scaled["REPLICAS"] = variable{id: "v3", version: 2, value: "3"}
	if hashOf(scaled, file) != base {
		t.Error("the replicas, which no ConfigMap holds, change the hash")
	}
	unused := strings.Replace(file, "name: settings\n                  key", "name: other\n                  key", 1)
	unused = strings.Replace(unused, "name: creds\n          resources", "name: other\n          resources", 1)
	if h := hashOf(vars(), unused); h != "" {
		t.Errorf("a template that uses none of the file's ConfigMaps and Secrets has the hash %q", h)
	}
}

func TestPlanRefuses(t *testing.T) {
	// A variable that became secret since the file was saved.
	v := vars()
	v["GREETING"] = variable{id: "v1", version: 2, secret: true, value: "hello"}
	_, err := planner(v).Plan(t.Context(), target, 1, "", file)
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.Code != "resource_invalid" ||
		!strings.Contains(ae.Details[0].Message, manifest.CodeSecretVariableNotAllowed) {
		t.Errorf("a secret variable in a ConfigMap = %v", err)
	}
	// A required variable that's missing.
	v = vars()
	delete(v, "REPLICAS")
	if _, err := planner(v).Plan(t.Context(), target, 1, "", file); !errors.Is(err, errMissing) {
		t.Errorf("a missing variable = %v", err)
	}
	// A request over the largest message.
	small := plan.New(fakeFiles{vars: vars()}, vars(), fakeRegs{}, 1024)
	_, err = small.Plan(t.Context(), target, 1, "", file)
	if !errors.As(err, &ae) || ae.Code != "deploy_payload_too_large" {
		t.Errorf("a request over 1 KiB = %v", err)
	}
}

// TestPullSecretsPerNamespace checks that each namespace whose pod
// templates use a registry gets its pull secret, once, and that a registry
// without credentials gets none.
func TestPullSecretsPerNamespace(t *testing.T) {
	content := `apiVersion: apps/v1
kind: Deployment
metadata: {name: a, namespace: shop}
spec:
  selector: {matchLabels: {app: a}}
  template:
    metadata: {labels: {app: a}}
    spec:
      containers: [{name: a, image: "registry.example.com/a:1"}, {name: b, image: "docker.io/library/busybox:1"}]
---
apiVersion: batch/v1
kind: CronJob
metadata: {name: b, namespace: db}
spec:
  schedule: "* * * * *"
  jobTemplate:
    spec:
      template:
        spec:
          restartPolicy: Never
          containers: [{name: b, image: "registry.example.com/b:1"}]
---
apiVersion: v1
kind: Pod
metadata: {name: c, namespace: shop}
spec:
  containers: [{name: c, image: "registry.example.com/c:1"}]
`
	p, err := planner(vars()).Plan(t.Context(), target, 1, "", content)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Wipe()
	var pulls []string
	for _, o := range p.Objects {
		if strings.HasPrefix(o.ID.Name, plan.PullSecretPrefix) {
			pulls = append(pulls, o.ID.Namespace)
		}
	}
	if !slices.Equal(pulls, []string{"db", "shop"}) {
		t.Errorf("the pull secrets are in %v, want db and shop, once each", pulls)
	}
	objs := objects(t, p)
	if l := get(objs["CronJob/b"], "spec", "jobTemplate", "spec", "template", "metadata", "labels", protocol.LabelResourceID); l != "res1" {
		t.Errorf("the CronJob's pod template's resource label is %v", l)
	}
	if ps := get(objs["Pod/c"], "spec", "imagePullSecrets"); ps == nil {
		t.Error("the Pod has no imagePullSecrets")
	}
}

// A CRD that the project allows is planned without a namespace, labelled;
// the request carries the project's kinds, and adopt (K8S-14).
func TestPlanClusterScoped(t *testing.T) {
	kinds := []protocol.KubeGroupKind{{Group: protocol.CRDGroup, Kind: protocol.CRDKind}}
	v := vars()
	pl := plan.New(fakeFiles{vars: v, kinds: kinds}, v, fakeRegs{}, 0)
	const crd = "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: widgets.example.com\n" +
		"  namespace: shop\nspec: {group: example.com, scope: Namespaced, names: {kind: Widget, plural: widgets}}\n"
	p, err := pl.Plan(t.Context(), target, 1, "", crd)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Wipe()
	obj := objects(t, p)["CustomResourceDefinition/widgets.example.com"]
	meta, _ := obj["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	if _, ok := meta["namespace"]; ok || labels[protocol.LabelResourceID] != "res1" || labels[protocol.LabelProjectID] != "proj1" {
		t.Errorf("the CRD's metadata is %v", meta)
	}
	if ids := p.IDs(); len(ids) != 1 || ids[0].Namespace != "" {
		t.Errorf("the plan's IDs are %+v", ids)
	}
	p.Adopt = true
	b, err := p.Request(p.Kinds)
	if err != nil {
		t.Fatal(err)
	}
	var req protocol.KubeApplyRequest
	if err := json.Unmarshal(b, &req); err != nil || !req.Adopt || !slices.Equal(req.ClusterKinds, kinds) {
		t.Errorf("the request is %s, %v", b, err)
	}
}
