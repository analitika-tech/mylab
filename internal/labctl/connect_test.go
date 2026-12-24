package labctl

import (
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/analitika-tech/mylab/internal/kubeconnect"
)

const (
	connectOp    = "POST /projects/" + projectID + "/cluster/connect"
	disconnectOp = "POST /projects/" + projectID + "/cluster/disconnect"
)

// fakeCluster gives labctl a fake cluster in place of the kubeconfig's, and
// returns its clientset.
func fakeCluster(u *user, objs ...runtime.Object) *fake.Clientset {
	c := fake.NewClientset(objs...)
	d := c.Discovery().(*fakediscovery.FakeDiscovery)
	d.Resources = []*metav1.APIResourceList{{GroupVersion: "v1", APIResources: []metav1.APIResource{
		{Name: "pods", Verbs: []string{"list"}}, {Name: "secrets", Verbs: []string{"list"}}}}}
	u.env.Kube = func(kubeconfig, kubeContext string) (kubeconnect.Clients, error) {
		if kubeconfig != "ext-admin.yaml" || kubeContext != "" {
			u.t.Errorf("the kubeconfig is %q, its context %q", kubeconfig, kubeContext)
		}
		return kubeconnect.Clients{Typed: c, Discovery: d, Server: "https://ext-k8s:6443"}, nil
	}
	return c
}

// cluster connect --output yaml asks the master for a join token, and
// prints the manifests, the token among them, and says so; it applies
// nothing, and the cluster's token stays until they're applied (K8S-11).
func TestClusterConnectYAML(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	fakeCluster(u, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "mylab-worker-join", Namespace: "mylab-system",
		Annotations: map[string]string{"mylab.join_token_id": "jt-old"}}})
	m.json(connectOp, `{"join_token":{"id":"jt-new","token":"mlj_secret"},"worker_url":"https://mylab.example.com",
"worker_image":"registry.example.com/mylab/worker:1.4.0","worker_version":"1.4.0","allow_insecure":false}`)
	u.check(0, []string{"cluster", "connect", "--kubeconfig", "ext-admin.yaml", "--replicas", "1", "-o", "yaml"},
		"kind: StatefulSet", "image: registry.example.com/mylab/worker:1.4.0", "mylab.join_token_id: jt-new",
		"resourceNames:\n  - mylab-worker-state-0\n", "pods/log")
	if !strings.Contains(u.err.String(), "hold the worker's join token") {
		t.Errorf("labctl doesn't say that the YAML holds a token: %s", u.err.String())
	}
	// The cluster role only with --cluster-scoped (K8S-14).
	if strings.Contains(u.out.String(), "mylab-worker-cluster") {
		t.Errorf("a connect without --cluster-scoped has the cluster role:\n%s", u.out.String())
	}
	u.check(0, []string{"cluster", "connect", "--kubeconfig", "ext-admin.yaml", "--cluster-scoped", "-o", "yaml"},
		"name: mylab-worker-cluster", "- escalate")
	if calls := m.callsTo(connectOp); len(calls) != 2 || strings.Contains(calls[0].body, "jt-old") {
		t.Errorf("the connect calls are %+v", calls)
	}
	u.check(3, []string{"cluster", "connect", "--kubeconfig", "ext-admin.yaml", "--replicas", "0"}, "--replicas must be")
	u.check(3, []string{"cluster", "connect", "--kubeconfig", "ext-admin.yaml", "-o", "json"}, "--output yaml")
}

// cluster disconnect revokes the cluster's workers and its join token,
// deletes mylab-system and the worker's cluster roles, and leaves the
// namespaces; --delete-namespaces needs the project's name.
func TestClusterDisconnect(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	shop := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop", Labels: map[string]string{
		"app.kubernetes.io/managed-by": "mylab", "mylab.project_id": projectID}}}
	c := fakeCluster(u, shop,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "mylab-system"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "mylab-worker-join", Namespace: "mylab-system",
			Annotations: map[string]string{"mylab.join_token_id": "jt-1"}}},
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "mylab-worker-read"}},
		&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "mylab-worker", Namespace: "shop"}})
	m.json(disconnectOp, `{"revoked_worker_ids":["w1","w2"]}`)
	m.handle("DELETE /projects/"+projectID+"/join-tokens/jt-1", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	u.check(3, []string{"cluster", "disconnect", "--kubeconfig", "ext-admin.yaml", "--delete-namespaces"}, "--confirm takes the project's name, genomics")
	u.check(3, []string{"cluster", "disconnect", "--kubeconfig", "ext-admin.yaml", "--confirm", "genomics"}, "--confirm is --delete-namespaces'")
	if len(m.callsTo(disconnectOp)) != 0 {
		t.Fatal("a refused disconnect called the master")
	}
	u.check(0, []string{"cluster", "disconnect", "--kubeconfig", "ext-admin.yaml"}, "Revoked 2 workers", "The namespace shop stays, with what runs in it.")
	if len(m.callsTo("DELETE /projects/"+projectID+"/join-tokens/jt-1")) != 1 {
		t.Error("the join token isn't revoked")
	}
	if _, err := c.CoreV1().Namespaces().Get(t.Context(), "mylab-system", metav1.GetOptions{}); err == nil {
		t.Error("mylab-system stays")
	}
	if _, err := c.CoreV1().Namespaces().Get(t.Context(), "shop", metav1.GetOptions{}); err != nil {
		t.Errorf("shop is gone: %v", err)
	}
	u.check(0, []string{"cluster", "disconnect", "--kubeconfig", "ext-admin.yaml", "--delete-namespaces", "--confirm", "genomics"},
		"Deleted the namespaces shop")
}
