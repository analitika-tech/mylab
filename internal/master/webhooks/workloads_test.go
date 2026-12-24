package webhooks_test

import (
	"context"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/stacks"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/master/webhooks"
	"github.com/analitika-tech/myLab/internal/platform/secret"
	"github.com/analitika-tech/myLab/protocol"
)

// fakeKube is a Kubernetes cluster's objects, by group/kind/namespace/name,
// as YAML, and the namespaces' trees.
type fakeKube struct {
	mu      sync.Mutex
	objects map[string]string
}

func (f *fakeKube) KubeObject(_ context.Context, _ string, req protocol.KubeObjectRequest) (protocol.KubeObject, orchestrator.Target, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	y, ok := f.objects[req.Kind+" "+req.Namespace+"/"+req.Name]
	if !ok {
		return protocol.KubeObject{}, orchestrator.Target{}, apperr.New(apperr.NotFound, "not_found", "the cluster has no such object")
	}
	return protocol.KubeObject{YAML: y}, orchestrator.Target{}, nil
}

func (f *fakeKube) KubeNamespaceTree(_ context.Context, _, namespace string) (protocol.KubeNamespaceTree, orchestrator.Target, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var tree protocol.KubeNamespaceTree
	for k := range f.objects {
		kind, rest, _ := strings.Cut(k, " ")
		if ns, name, _ := strings.Cut(rest, "/"); ns == namespace {
			tree.Workloads = append(tree.Workloads, protocol.KubeWorkload{Kind: kind, KubeMeta: protocol.KubeMeta{Name: name}})
		}
	}
	return tree, orchestrator.Target{}, nil
}

func (f *fakeKube) remove(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, key)
}

type resourceNames map[string]string

func (r resourceNames) Names(context.Context, string) (map[string]string, error) { return r, nil }

// workloadYAML is a Deployment's YAML, with its resource's label when
// resourceID is set, and its image.
func workloadYAML(resourceID, image string) string {
	labels := "{}"
	if resourceID != "" {
		labels = "{mylab.resource_id: " + resourceID + "}"
	}
	return "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  labels: " + labels + "\nspec:\n  template:\n    spec:\n" +
		"      containers:\n        - name: web\n          image: " + image + "\n"
}

// A workload's webhook (K8S-09): created for a resource's workload, with
// its URL by namespace, kind and name; refused for one that no resource
// deployed, or that the cluster hasn't; a trigger of a workload whose
// image is pinned, of a push of another image, or of a workload that has
// gone, is ignored; listed with whether the cluster has it.
func TestWorkloadWebhooks(t *testing.T) {
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, keys)
	st := stacks.New(w.DB, w.RBAC, prj, vars, w.Audit, log, stacks.Config{Retention: time.Hour})
	kube := &fakeKube{objects: map[string]string{
		"Deployment shop/web":            workloadYAML("r1", "registry:5000/web:1"),
		"Deployment shop/pinned":         workloadYAML("r1", "registry:5000/web@sha256:"+strings.Repeat("a", 64)),
		"Deployment kube-system/coredns": workloadYAML("", "rancher/mirrored-coredns-coredns:1.12.0"),
	}}
	s := webhooks.New(webhooks.Deps{DB: w.DB, RBAC: w.RBAC, Projects: prj, Stacks: st,
		Orchestrators: orchestrator.New(newCluster()), Kubernetes: kube, Resources: resourceNames{"r1": "web"},
		Audit: w.Audit, PublicURL: &url.URL{Scheme: "https", Host: "mylab.example.com"}, Log: log})
	owner := w.User(t)
	project := w.ProjectOf(t, owner, "kubernetes")
	ctx := testworld.As(t.Context(), owner)
	web := webhooks.Target{Namespace: "shop", Kind: "deployment", Name: "web"}

	c, err := s.Create(ctx, project, web)
	if err != nil {
		t.Fatal(err)
	}
	u := string(c.URL.Reveal())
	prefix := "https://mylab.example.com/api/v1/projects/" + project + "/cluster/namespaces/shop/workloads/deployment/web/webhook/"
	if !strings.HasPrefix(u, prefix) || c.Target != web || c.Rotated {
		t.Fatalf("the webhook is %+v, at %s", c.Token, u)
	}
	tok := u[len(prefix):]
	if got, err := s.Get(ctx, project, web); err != nil || got == nil || got.ID != c.ID {
		t.Errorf("Get = %+v, %v", got, err)
	}
	if _, err := s.Create(ctx, project, webhooks.Target{Namespace: "kube-system", Kind: "deployment", Name: "coredns"}); code(err) != "workload_not_managed" {
		t.Errorf("CoreDNS's webhook = %v", err)
	}
	if _, err := s.Create(ctx, project, webhooks.Target{Namespace: "shop", Kind: "deployment", Name: "nope"}); code(err) != "workload_not_found" {
		t.Errorf("a missing workload's webhook = %v", err)
	}
	if _, err := s.Refresh(ctx, project, webhooks.Target{Namespace: "kube-system", Kind: "deployment", Name: "coredns"}, "api"); code(err) != "workload_not_managed" {
		t.Errorf("CoreDNS's refresh = %v", err)
	}
	// A restart (DEP-12) refuses the same, and a workload scaled to 0.
	if _, err := s.Restart(ctx, project, webhooks.Target{Namespace: "kube-system", Kind: "deployment", Name: "coredns"}, "api"); code(err) != "workload_not_managed" {
		t.Errorf("CoreDNS's restart = %v", err)
	}
	kube.mu.Lock()
	kube.objects["Deployment shop/idle"] = strings.Replace(workloadYAML("r1", "registry:5000/web:1"), "spec:\n", "spec:\n  replicas: 0\n", 1)
	kube.mu.Unlock()
	if _, err := s.Restart(ctx, project, webhooks.Target{Namespace: "shop", Kind: "deployment", Name: "idle"}, "api"); code(err) != "nothing_to_restart" {
		t.Errorf("a restart of a workload scaled to 0 = %v", err)
	}
	kube.remove("Deployment shop/idle")

	trigger := func(t webhooks.Target, tok string, body string) (webhooks.TriggerResult, error) {
		return s.Trigger(testworld.Anonymous(context.Background()), project, t, webhooks.Trigger{Token: secret.FromString(tok), Body: []byte(body)})
	}
	push := `{"type":"PUSH_ARTIFACT","occur_at":1680501893,"event_data":{"resources":[{"resource_url":"registry:5000/other:1"}]}}`
	if r, err := trigger(web, tok, push); err != nil || r.Outcome != webhooks.OutcomeIgnored ||
		!strings.Contains(r.Reason, "registry:5000/other:1") || !strings.Contains(r.Reason, "registry:5000/web:1") {
		t.Errorf("a push of another image = %+v, %v", r, err)
	}
	if _, err := trigger(webhooks.Target{Namespace: "shop", Kind: "deployment", Name: "pinned"}, tok, ""); code(err) != "webhook_not_found" {
		t.Errorf("another workload's token = %v", err)
	}
	pinned := webhooks.Target{Namespace: "shop", Kind: "deployment", Name: "pinned"}
	pc, err := s.Create(ctx, project, pinned)
	if err != nil {
		t.Fatal(err)
	}
	pu := string(pc.URL.Reveal())
	if r, err := trigger(pinned, pu[strings.LastIndexByte(pu, '/')+1:], ""); err != nil || r.Outcome != webhooks.OutcomeIgnored || r.Reason != webhooks.ReasonPinned {
		t.Errorf("a pinned workload's trigger = %+v, %v", r, err)
	}
	kube.remove("Deployment shop/web")
	if r, err := trigger(web, tok, ""); err != nil || r.Outcome != webhooks.OutcomeIgnored || r.Reason != webhooks.ReasonWorkloadNotFound {
		t.Errorf("a gone workload's trigger = %+v, %v", r, err)
	}
	got, err := s.Get(ctx, project, web)
	if err != nil || got.LastOutcome == nil || got.LastOutcome.Reason != webhooks.ReasonWorkloadNotFound {
		t.Errorf("the token's last outcome is %+v, %v", got, err)
	}

	list, err := s.List(ctx, project)
	if err != nil || len(list) != 2 {
		t.Fatalf("List = %+v, %v", list, err)
	}
	for _, l := range list {
		want := l.Target == pinned
		if l.InCluster == nil || *l.InCluster != want {
			t.Errorf("%s is listed in the cluster: %v", l.Target, l.InCluster)
		}
	}
	if err := s.Revoke(ctx, project, web); err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, project, web); code(err) != "webhook_not_found" {
		t.Errorf("a second revoke = %v", err)
	}
	if _, err := trigger(web, tok, ""); code(err) != "webhook_not_found" {
		t.Errorf("a revoked token = %v", err)
	}
}
