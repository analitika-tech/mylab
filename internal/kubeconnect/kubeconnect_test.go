package kubeconnect_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/analitika-tech/myLab/internal/kubeconnect"
)

// options are a connect's, with a private CA.
func options() kubeconnect.Options {
	return kubeconnect.Options{
		Image: "registry.example.com/mylab/worker:1.4.0", WorkerURL: "https://mylab.example.com",
		JoinToken: "mlj_secret", JoinTokenID: "01a00000-0000-7000-8000-000000000001", Replicas: 2,
		CA:        []byte("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"),
		ReadRules: []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get"}}},
	}
}

// The objects: the worker's namespace, which enforces Pod Security's
// restricted profile, its roles, as k3s-cluster's, its state Secrets,
// which only it gets and updates, by name, and its StatefulSet, whose pods
// meet the profile.
func TestObjects(t *testing.T) {
	objs, err := kubeconnect.Objects(options())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var sts *appsv1.StatefulSet
	for _, o := range objs {
		m := o.(metav1.Object)
		names = append(names, strings.TrimPrefix(m.GetNamespace()+"/"+m.GetName(), "/"))
		switch v := o.(type) {
		case *corev1.Namespace:
			if v.Labels["pod-security.kubernetes.io/enforce"] != "restricted" {
				t.Errorf("the namespace's labels are %v", v.Labels)
			}
		case *rbacv1.Role:
			if !slices.Equal(v.Rules[0].ResourceNames, []string{"mylab-worker-state-0", "mylab-worker-state-1"}) ||
				!slices.Equal(v.Rules[0].Verbs, []string{"get", "update"}) {
				t.Errorf("the state role's rules are %+v", v.Rules)
			}
		case *appsv1.StatefulSet:
			sts = v
		}
	}
	want := []string{"mylab-system", "mylab-system/mylab-worker", "mylab-worker-read", "mylab-worker-manage",
		"mylab-worker-namespaces", "mylab-worker-read", "mylab-worker-namespaces", "mylab-system/mylab-worker-state",
		"mylab-system/mylab-worker-state", "mylab-system/mylab-worker-join", "mylab-system/mylab-worker-ca",
		"mylab-system/mylab-worker", "mylab-system/mylab-worker-state-0", "mylab-system/mylab-worker-state-1"}
	if !slices.Equal(names, want) {
		t.Errorf("the objects are\n%v\nwant\n%v", names, want)
	}
	if sts == nil {
		t.Fatal("no StatefulSet")
	}
	pod := sts.Spec.Template.Spec
	c := pod.Containers[0]
	if *sts.Spec.Replicas != 2 || pod.ServiceAccountName != "mylab-worker" || !*pod.SecurityContext.RunAsNonRoot ||
		pod.SecurityContext.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault ||
		*c.SecurityContext.AllowPrivilegeEscalation || !*c.SecurityContext.ReadOnlyRootFilesystem ||
		!slices.Equal(c.SecurityContext.Capabilities.Drop, []corev1.Capability{"ALL"}) {
		t.Errorf("the pod isn't restricted: %+v", pod)
	}
	if c.Image != "registry.example.com/mylab/worker:1.4.0" ||
		!slices.Equal(c.Args, []string{"run", "--in-cluster", "--master-url", "https://mylab.example.com"}) {
		t.Errorf("the container runs %s %v", c.Image, c.Args)
	}
	if !slices.ContainsFunc(c.Env, func(e corev1.EnvVar) bool { return e.Name == "SSL_CERT_DIR" }) {
		t.Errorf("the container's environment is %+v, without the CA", c.Env)
	}

	o := options()
	o.CA, o.AllowInsecure, o.WorkerURL = nil, true, "http://master:8080"
	objs, _ = kubeconnect.Objects(o)
	for _, obj := range objs {
		if cm, ok := obj.(*corev1.ConfigMap); ok {
			t.Errorf("a ConfigMap %s without a CA", cm.Name)
		}
		if s, ok := obj.(*appsv1.StatefulSet); ok && !slices.Contains(s.Spec.Template.Spec.Containers[0].Args, "--allow-insecure") {
			t.Errorf("an http:// master without --allow-insecure: %v", s.Spec.Template.Spec.Containers[0].Args)
		}
	}
	for _, n := range []int{0, kubeconnect.MaxReplicas + 1} {
		o.Replicas = n
		if _, err := kubeconnect.Objects(o); err == nil {
			t.Errorf("%d replicas have no error", n)
		}
	}
}

// --output yaml prints every object, with its API version and kind, the
// join token included.
func TestYAML(t *testing.T) {
	objs, _ := kubeconnect.Objects(options())
	b, err := kubeconnect.YAML(objs)
	if err != nil {
		t.Fatal(err)
	}
	y := string(b)
	for _, s := range []string{"apiVersion: apps/v1\nkind: StatefulSet", "kind: ClusterRole\n", "bWxqX3NlY3JldA==",
		"mylab.join_token_id: 01a00000-0000-7000-8000-000000000001"} {
		if !strings.Contains(y, s) {
			t.Errorf("the YAML lacks %q:\n%s", s, y)
		}
	}
	if strings.Contains(y, "creationTimestamp") || strings.Count(y, "\n---\n") != 13 {
		t.Errorf("the YAML is\n%s", y)
	}
}

// Apply applies every object, and creates each state Secret only when it's
// missing: a worker's state stays.
func TestApply(t *testing.T) {
	kept := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "mylab-worker-state-0", Namespace: "mylab-system"},
		Data: map[string][]byte{"state.json": []byte("{}")}}
	sch := runtime.NewScheme()
	_ = scheme.AddToScheme(sch)
	dyn := dynamicfake.NewSimpleDynamicClient(sch, kept)
	objs, _ := kubeconnect.Objects(options())
	applied, err := kubeconnect.Apply(t.Context(), dyn, objs)
	// The fake dynamic client doesn't serve server-side apply: Apply's
	// first apply fails, before any state Secret.
	if err == nil {
		t.Logf("applied %v", applied)
	}
	// The state Secrets alone, as a re-run creates them.
	var secrets []runtime.Object
	for _, o := range objs {
		if s, ok := o.(*corev1.Secret); ok && strings.HasPrefix(s.Name, "mylab-worker-state-") {
			secrets = append(secrets, o)
		}
	}
	applied, err = kubeconnect.Apply(t.Context(), dyn, secrets)
	if err != nil || len(applied) != 2 || applied[0].Action != "kept" || applied[1].Action != "created" {
		t.Errorf("Apply of the state Secrets = %+v, %v", applied, err)
	}
	u, err := dyn.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).Namespace("mylab-system").
		Get(t.Context(), "mylab-worker-state-0", metav1.GetOptions{})
	if err != nil || u.Object["data"] == nil {
		t.Errorf("the kept state Secret is %v, %v", u, err)
	}
}

// The read role names the core group's resources that can be listed, but
// secrets, and pods/log, and every other group by name, metrics.k8s.io
// included.
func TestReadRules(t *testing.T) {
	c := fake.NewClientset()
	d := c.Discovery().(*fakediscovery.FakeDiscovery)
	d.Resources = []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "pods", Verbs: []string{"get", "list", "watch"}}, {Name: "pods/exec", Verbs: []string{"create"}},
			{Name: "secrets", Verbs: []string{"get", "list"}}, {Name: "bindings", Verbs: []string{"create"}},
			{Name: "configmaps", Verbs: []string{"list"}}}},
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{{Name: "deployments", Verbs: []string{"list"}}}},
		{GroupVersion: "traefik.io/v1alpha1", APIResources: []metav1.APIResource{{Name: "ingressroutes", Verbs: []string{"list"}}}},
	}
	rules, err := kubeconnect.ReadRules(d)
	if err != nil {
		t.Fatal(err)
	}
	// The API server's health checks, and no other non-resource URL
	// (K8S-12).
	if len(rules) != 3 || !slices.Equal(rules[2].NonResourceURLs, []string{"/readyz", "/readyz/*"}) ||
		!slices.Equal(rules[2].Verbs, []string{"get"}) || len(rules[2].Resources) != 0 ||
		len(rules[0].NonResourceURLs)+len(rules[1].NonResourceURLs) != 0 {
		t.Errorf("the rules are %+v", rules)
	}
	if !slices.Equal(rules[0].Resources, []string{"configmaps", "pods", "pods/log"}) ||
		!slices.Equal(rules[1].APIGroups, []string{"apps", "metrics.k8s.io", "traefik.io"}) ||
		!slices.Equal(rules[1].Resources, []string{"*"}) {
		t.Errorf("the rules are %+v", rules)
	}
}

// The cluster role and its binding are the objects' only with
// --cluster-scoped, before the CA and the StatefulSet; a connect without it
// removes them, should an earlier one have given them (K8S-14).
func TestClusterScopedOptIn(t *testing.T) {
	o := options()
	o.ClusterScoped = true
	o.ClusterRules = []rbacv1.PolicyRule{{APIGroups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"},
		Verbs: []string{"patch"}}}
	objs, err := kubeconnect.Objects(o)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, obj := range objs {
		switch v := obj.(type) {
		case *rbacv1.ClusterRole:
			names = append(names, "ClusterRole "+v.Name)
		case *rbacv1.ClusterRoleBinding:
			names = append(names, "ClusterRoleBinding "+v.Name+" of "+v.RoleRef.Name)
		}
	}
	want := []string{"ClusterRole mylab-worker-read", "ClusterRole mylab-worker-manage", "ClusterRole mylab-worker-namespaces",
		"ClusterRoleBinding mylab-worker-read of mylab-worker-read",
		"ClusterRoleBinding mylab-worker-namespaces of mylab-worker-namespaces", "ClusterRole mylab-worker-cluster",
		"ClusterRoleBinding mylab-worker-cluster of mylab-worker-cluster"}
	if !slices.Equal(names, want) {
		t.Errorf("the roles are\n%v\nwant\n%v", names, want)
	}

	c := fake.NewClientset(&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "mylab-worker-cluster"}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "mylab-worker-cluster"}})
	if had, err := kubeconnect.RemoveClusterRole(t.Context(), c); err != nil || !had {
		t.Errorf("RemoveClusterRole = %v, %v", had, err)
	}
	if had, err := kubeconnect.RemoveClusterRole(t.Context(), c); err != nil || had {
		t.Errorf("RemoveClusterRole again = %v, %v", had, err)
	}
}

// The cluster role names every cluster-scoped resource that can be
// patched, in its group, but namespaces, with the verbs of a deploy, and
// lets the worker bind and escalate ClusterRoles (K8S-14).
func TestClusterRules(t *testing.T) {
	c := fake.NewClientset()
	d := c.Discovery().(*fakediscovery.FakeDiscovery)
	patch := []string{"get", "list", "patch"}
	d.Resources = []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "namespaces", Verbs: patch}, {Name: "nodes", Verbs: patch}, {Name: "nodes/status", Verbs: patch},
			{Name: "pods", Namespaced: true, Verbs: patch}, {Name: "componentstatuses", Verbs: []string{"get", "list"}}}},
		{GroupVersion: "apiextensions.k8s.io/v1", APIResources: []metav1.APIResource{{Name: "customresourcedefinitions", Verbs: patch}}},
		{GroupVersion: "rbac.authorization.k8s.io/v1", APIResources: []metav1.APIResource{
			{Name: "clusterroles", Verbs: patch}, {Name: "roles", Namespaced: true, Verbs: patch}}},
	}
	rules, err := kubeconnect.ClusterRules(d)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rules {
		got = append(got, strings.Join(r.APIGroups, ",")+":"+strings.Join(r.Resources, ",")+":"+strings.Join(r.Verbs, ","))
	}
	write := "get,list,watch,create,update,patch,delete"
	want := []string{"rbac.authorization.k8s.io:clusterroles:bind,escalate", ":nodes:" + write,
		"apiextensions.k8s.io:customresourcedefinitions:" + write, "rbac.authorization.k8s.io:clusterroles:" + write}
	if !slices.Equal(got, want) {
		t.Errorf("the rules are\n%v\nwant\n%v", got, want)
	}
}

// Remove deletes the worker's RoleBindings in the project's namespaces, its
// cluster roles and bindings and mylab-system, and leaves the namespaces,
// unless asked to delete them.
func TestRemove(t *testing.T) {
	managed := func(name, project string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{
			"app.kubernetes.io/managed-by": "mylab", "mylab.project_id": project}}}
	}
	binding := func(ns string) *rbacv1.RoleBinding {
		return &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "mylab-worker", Namespace: ns}}
	}
	objs := []runtime.Object{managed("shop", "p1"), managed("other", "p2"), binding("shop"), binding("other"),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "mylab-system"}},
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "mylab-worker-read"}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "mylab-worker-read"}}}
	c := fake.NewClientset(objs...)
	r, err := kubeconnect.Remove(t.Context(), c, "p1", false)
	if err != nil || !slices.Equal(r.RoleBindings, []string{"shop"}) || len(r.Namespaces) != 0 {
		t.Errorf("Remove = %+v, %v", r, err)
	}
	if _, err := c.CoreV1().Namespaces().Get(t.Context(), "shop", metav1.GetOptions{}); err != nil {
		t.Errorf("shop is gone: %v", err)
	}
	if _, err := c.CoreV1().Namespaces().Get(t.Context(), "mylab-system", metav1.GetOptions{}); err == nil {
		t.Error("mylab-system stays")
	}
	if _, err := c.RbacV1().RoleBindings("other").Get(t.Context(), "mylab-worker", metav1.GetOptions{}); err != nil {
		t.Errorf("another project's RoleBinding is gone: %v", err)
	}
	if r, err := kubeconnect.Remove(t.Context(), c, "p1", true); err != nil || !slices.Equal(r.Namespaces, []string{"shop"}) {
		t.Errorf("Remove with the namespaces = %+v, %v", r, err)
	}
}

// Bind gives the worker its manage role back in the project's namespaces,
// and only there; a binding that exists stays.
func TestBind(t *testing.T) {
	managed := func(name, project string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{
			"app.kubernetes.io/managed-by": "mylab", "mylab.project_id": project}}}
	}
	c := fake.NewClientset(managed("shop", "p1"), managed("blog", "p1"), managed("other", "p2"),
		&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "mylab-worker", Namespace: "blog"}})
	got, err := kubeconnect.Bind(t.Context(), c, "p1")
	slices.Sort(got)
	if err != nil || !slices.Equal(got, []string{"blog", "shop"}) {
		t.Fatalf("Bind = %v, %v", got, err)
	}
	rb, err := c.RbacV1().RoleBindings("shop").Get(t.Context(), "mylab-worker", metav1.GetOptions{})
	if err != nil || rb.RoleRef.Name != "mylab-worker-manage" || rb.Subjects[0].Namespace != "mylab-system" {
		t.Errorf("shop's RoleBinding is %+v, %v", rb, err)
	}
	if _, err := c.RbacV1().RoleBindings("other").Get(t.Context(), "mylab-worker", metav1.GetOptions{}); err == nil {
		t.Error("another project's namespace is bound")
	}
}

// Apply waits for a namespace of its objects that's being deleted, as
// mylab-system is right after labctl cluster disconnect, and gives up after
// TerminatingWait.
func TestApplyWaitsForATerminatingNamespace(t *testing.T) {
	defer kubeconnect.SetTerminatingPoll(10 * time.Millisecond)()
	sch := runtime.NewScheme()
	_ = scheme.AddToScheme(sch)
	now := metav1.Now()
	terminating := func() *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "mylab-system", DeletionTimestamp: &now,
			Finalizers: []string{"kubernetes"}}}
	}
	ns := []runtime.Object{&corev1.Namespace{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
		ObjectMeta: metav1.ObjectMeta{Name: "mylab-system"}}}
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}

	dyn := dynamicfake.NewSimpleDynamicClient(sch, terminating())
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = dyn.Resource(gvr).Delete(context.Background(), "mylab-system", metav1.DeleteOptions{})
	}()
	start := time.Now()
	_, err := kubeconnect.Apply(t.Context(), dyn, ns)
	// The fake doesn't serve server-side apply, so the apply itself fails,
	// once the namespace is gone.
	if time.Since(start) < 100*time.Millisecond || err == nil || strings.Contains(err.Error(), "still being deleted") {
		t.Errorf("Apply = %v after %s, want it to wait for the namespace's deletion", err, time.Since(start))
	}

	old := kubeconnect.TerminatingWait
	kubeconnect.TerminatingWait = 50 * time.Millisecond
	defer func() { kubeconnect.TerminatingWait = old }()
	_, err = kubeconnect.Apply(t.Context(), dynamicfake.NewSimpleDynamicClient(sch, terminating()), ns)
	if err == nil || !strings.Contains(err.Error(), "still being deleted") {
		t.Errorf("Apply = %v, want the namespace still being deleted", err)
	}
}
