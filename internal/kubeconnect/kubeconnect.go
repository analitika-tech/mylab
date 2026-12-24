// Package kubeconnect builds and applies what labctl cluster connect puts
// in a connected Kubernetes cluster (K8S-11, DESIGN P39), with the admin's
// own kubeconfig, which never leaves their machine: the namespace
// mylab-system, the worker's ServiceAccount and roles, as k3s-cluster
// gives them (K8S-02), its state Secrets, its join token's Secret, and the
// StatefulSet of its image. It removes them again for labctl cluster
// disconnect.
package kubeconnect

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"

	"github.com/analitika-tech/myLab/protocol"
)

// The names that connect gives, which the worker inside the cluster finds
// (package internal/worker/incluster).
const (
	// Namespace is the worker's namespace, and StatefulSet its StatefulSet,
	// whose pods are StatefulSet-<ordinal>.
	Namespace   = "mylab-system"
	StatefulSet = "mylab-worker"
	// StateSecretPrefix starts the name of each pod's state Secret, which
	// ends with its ordinal: connect creates them empty.
	StateSecretPrefix = "mylab-worker-state-" //nolint:gosec // G101: a name, not a credential.
	// JoinSecret holds the join token, in JoinTokenKey, and the token's ID
	// in its annotation JoinTokenIDAnnotation.
	JoinSecret            = "mylab-worker-join"
	JoinTokenKey          = "token"
	JoinTokenIDAnnotation = "mylab.join_token_id"
	// JoinDir is where the worker's pod mounts JoinSecret's token.
	JoinDir = "/var/run/secrets/mylab/join"
)

// The names of what connect applies, besides the worker's.
const (
	ServiceAccount = "mylab-worker"
	// ReadRole reads everything but Secrets, ManageRole writes everything
	// where a RoleBinding of K8S-04 binds it, and NamespacesRole creates and
	// deletes the namespaces that myLab manages, and binds ManageRole in
	// them, as k3s-cluster's are (P36). ClusterRole writes the cluster-scoped
	// objects, of the kinds that a project allows (K8S-14, P41).
	ReadRole       = "mylab-worker-read"
	ManageRole     = "mylab-worker-manage"
	NamespacesRole = "mylab-worker-namespaces"
	ClusterRole    = "mylab-worker-cluster"
	// StateRole lets each pod get and update its own state Secret.
	StateRole = "mylab-worker-state"
	// CAConfigMap holds the CA of the master's certificate, when a private
	// CA issued it.
	CAConfigMap = "mylab-worker-ca"
	// RoleBinding is the name of K8S-04's RoleBinding in each managed
	// namespace.
	RoleBinding = "mylab-worker"
	// FieldManager is connect's server-side apply's.
	FieldManager = "mylab-connect"
)

// The paths in the worker's pod.
const (
	caDir = "/etc/mylab/ca"
	// certDirs keeps the image's roots, and adds the master's CA: Go reads
	// every file of each directory of SSL_CERT_DIR.
	certDirs = "/etc/ssl/certs:" + caDir
)

// MaxReplicas bounds --replicas.
const MaxReplicas = 10

// Options are what the objects hold.
type Options struct {
	// Image is the worker's image, and WorkerURL the master's URL for the
	// workers, which AllowInsecure lets be http://.
	Image, WorkerURL string
	AllowInsecure    bool
	// JoinToken and JoinTokenID are the join token that the master
	// minted for connect.
	JoinToken, JoinTokenID string
	// Replicas is how many workers run, from 1 to MaxReplicas.
	Replicas int
	// CA is the PEM of the CA that issued the master's certificate, or nil
	// when the image's roots trust it.
	CA []byte
	// ReadRules are the read role's, from the cluster's discovery.
	ReadRules []rbacv1.PolicyRule
	// ClusterScoped gives the worker the cluster role, whose rules are
	// ClusterRules, from the cluster's discovery: only when the cluster's
	// admin opts in, with --cluster-scoped (K8S-14).
	ClusterScoped bool
	ClusterRules  []rbacv1.PolicyRule
}

// HealthRule is the read role's rule of the API server's health checks,
// /readyz and its sub-paths, such as /readyz/etcd, which no default role
// grants beyond /readyz itself, and no other non-resource URL: no /metrics,
// /debug or /logs (K8S-12).
var HealthRule = rbacv1.PolicyRule{NonResourceURLs: []string{"/readyz", "/readyz/*"}, Verbs: []string{"get"}}

// ReadRules returns the read role's rules from the cluster's discovery, as
// k3s-cluster builds them (K8S-02): the core group's resources that can be
// listed, one by one, but secrets, which RBAC can't deny once a role names
// "*", and pods/log; every other group by name, those that discovery
// couldn't reach included, and metrics.k8s.io.
func ReadRules(d discovery.DiscoveryInterface) ([]rbacv1.PolicyRule, error) {
	lists, err := discovery.ServerPreferredResources(d)
	var failed *discovery.ErrGroupDiscoveryFailed
	if err != nil && !errors.As(err, &failed) {
		return nil, fmt.Errorf("can't read the cluster's API resources: %w", err)
	}
	core := []string{"pods/log"}
	groups := []string{"metrics.k8s.io"}
	for _, l := range lists {
		gv, err := schema.ParseGroupVersion(l.GroupVersion)
		if err != nil {
			continue
		}
		for _, r := range l.APIResources {
			if strings.Contains(r.Name, "/") || !slices.Contains(r.Verbs, "list") {
				continue
			}
			switch {
			case gv.Group == "" && r.Name != "secrets":
				core = append(core, r.Name)
			case gv.Group != "":
				groups = append(groups, gv.Group)
			}
		}
	}
	if failed != nil {
		for gv := range failed.Groups {
			if gv.Group != "" {
				groups = append(groups, gv.Group)
			}
		}
	}
	slices.Sort(core)
	slices.Sort(groups)
	read := []string{"get", "list", "watch"}
	return []rbacv1.PolicyRule{
		{APIGroups: []string{""}, Resources: slices.Compact(core), Verbs: read},
		{APIGroups: slices.Compact(groups), Resources: []string{"*"}, Verbs: read},
		HealthRule,
	}, nil
}

// ClusterRules returns the cluster role's rules from the cluster's
// discovery, as k3s-cluster builds them (K8S-14, P41): every cluster-scoped
// resource that can be patched, but namespaces, which the namespaces' role
// creates and deletes, each in its group, with the verbs of a deploy, and
// bind and escalate on ClusterRoles, which a ClusterRole or a
// ClusterRoleBinding that a project deploys may need. Which of them a
// deploy changes, the project's allowed kinds decide, on the master, as an
// Argo CD AppProject decides for its controller.
func ClusterRules(d discovery.DiscoveryInterface) ([]rbacv1.PolicyRule, error) {
	lists, err := discovery.ServerPreferredResources(d)
	var failed *discovery.ErrGroupDiscoveryFailed
	if err != nil && !errors.As(err, &failed) {
		return nil, fmt.Errorf("can't read the cluster's API resources: %w", err)
	}
	byGroup := map[string][]string{}
	for _, l := range lists {
		gv, err := schema.ParseGroupVersion(l.GroupVersion)
		if err != nil {
			continue
		}
		for _, r := range l.APIResources {
			if r.Namespaced || strings.Contains(r.Name, "/") || !slices.Contains(r.Verbs, "patch") ||
				(gv.Group == "" && r.Name == "namespaces") {
				continue
			}
			byGroup[gv.Group] = append(byGroup[gv.Group], r.Name)
		}
	}
	rules := []rbacv1.PolicyRule{{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"clusterroles"},
		Verbs: []string{"bind", "escalate"}}}
	write := []string{"get", "list", "watch", "create", "update", "patch", "delete"}
	for _, g := range slices.Sorted(maps.Keys(byGroup)) {
		names := byGroup[g]
		slices.Sort(names)
		rules = append(rules, rbacv1.PolicyRule{APIGroups: []string{g}, Resources: slices.Compact(names), Verbs: write})
	}
	return rules, nil
}

// labels are what connect's objects carry.
func labels() map[string]string {
	return map[string]string{protocol.LabelManagedBy: protocol.ManagedByMyLab, "app.kubernetes.io/name": StatefulSet}
}

// meta is the metadata of an object of connect's, in ns, or cluster-scoped
// for "".
func meta(name, ns string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels()}
}

// StateSecrets returns the names of the pods' state Secrets.
func StateSecrets(replicas int) []string {
	out := make([]string, replicas)
	for i := range out {
		out[i] = StateSecretPrefix + strconv.Itoa(i)
	}
	return out
}

// Objects returns what connect applies, in the order that it applies them.
// The pods' state Secrets come last, and are created only where they're
// missing: their content is the workers'.
func Objects(o Options) ([]runtime.Object, error) {
	if o.Replicas < 1 || o.Replicas > MaxReplicas {
		return nil, fmt.Errorf("--replicas must be from 1 to %d", MaxReplicas)
	}
	ns := Namespace
	nsMeta := meta(ns, "")
	// Pod Security's restricted profile, which the worker meets.
	nsMeta.Labels["pod-security.kubernetes.io/enforce"] = "restricted"
	nsMeta.Labels["pod-security.kubernetes.io/warn"] = "restricted"
	subject := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: ServiceAccount, Namespace: ns}}
	roleRef := func(name string) rbacv1.RoleRef {
		return rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name}
	}
	joinMeta := meta(JoinSecret, ns)
	joinMeta.Annotations = map[string]string{JoinTokenIDAnnotation: o.JoinTokenID}
	objs := []runtime.Object{
		&corev1.Namespace{ObjectMeta: nsMeta},
		&corev1.ServiceAccount{ObjectMeta: meta(ServiceAccount, ns)},
		&rbacv1.ClusterRole{ObjectMeta: meta(ReadRole, ""), Rules: o.ReadRules},
		&rbacv1.ClusterRole{ObjectMeta: meta(ManageRole, ""), Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{"*"}, Resources: []string{"*"}, Verbs: []string{"*"}}}},
		&rbacv1.ClusterRole{ObjectMeta: meta(NamespacesRole, ""), Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"namespaces"}, Verbs: []string{"create", "get", "list", "delete"}},
			{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"rolebindings"}, Verbs: []string{"create", "get", "list", "delete"}},
			{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"clusterroles"}, Verbs: []string{"bind"},
				ResourceNames: []string{ManageRole}},
		}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: meta(ReadRole, ""), RoleRef: roleRef(ReadRole), Subjects: subject},
		&rbacv1.ClusterRoleBinding{ObjectMeta: meta(NamespacesRole, ""), RoleRef: roleRef(NamespacesRole), Subjects: subject},
		&rbacv1.Role{ObjectMeta: meta(StateRole, ns), Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get", "update"},
				ResourceNames: StateSecrets(o.Replicas)}}},
		&rbacv1.RoleBinding{ObjectMeta: meta(StateRole, ns),
			RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: StateRole}, Subjects: subject},
		&corev1.Secret{ObjectMeta: joinMeta, Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{JoinTokenKey: []byte(o.JoinToken)}},
	}
	if o.ClusterScoped {
		objs = append(objs, &rbacv1.ClusterRole{ObjectMeta: meta(ClusterRole, ""), Rules: o.ClusterRules},
			&rbacv1.ClusterRoleBinding{ObjectMeta: meta(ClusterRole, ""), RoleRef: roleRef(ClusterRole), Subjects: subject})
	}
	if len(o.CA) > 0 {
		objs = append(objs, &corev1.ConfigMap{ObjectMeta: meta(CAConfigMap, ns), Data: map[string]string{"ca.crt": string(o.CA)}})
	}
	objs = append(objs, statefulSet(o))
	for _, name := range StateSecrets(o.Replicas) {
		objs = append(objs, &corev1.Secret{ObjectMeta: meta(name, ns), Type: corev1.SecretTypeOpaque})
	}
	return objs, nil
}

// statefulSet returns the workers' StatefulSet, whose pods meet Pod
// Security's restricted profile: non-root, without privilege escalation or
// capabilities, with the runtime's seccomp profile and a read-only root
// filesystem.
func statefulSet(o Options) *appsv1.StatefulSet {
	ns := Namespace
	args := []string{"run", "--in-cluster", "--master-url", o.WorkerURL}
	if o.AllowInsecure {
		args = append(args, "--allow-insecure")
	}
	env := []corev1.EnvVar{
		{Name: "POD_NAME", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}},
		{Name: "POD_NAMESPACE", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"}}},
	}
	mounts := []corev1.VolumeMount{
		{Name: "join", MountPath: JoinDir, ReadOnly: true},
		{Name: "tmp", MountPath: "/tmp"},
	}
	volumes := []corev1.Volume{
		{Name: "join", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName: JoinSecret, Items: []corev1.KeyToPath{{Key: JoinTokenKey, Path: JoinTokenKey}}}}},
		{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
			SizeLimit: new(resource.MustParse("16Mi"))}}},
	}
	if len(o.CA) > 0 {
		env = append(env, corev1.EnvVar{Name: "SSL_CERT_DIR", Value: certDirs})
		mounts = append(mounts, corev1.VolumeMount{Name: "ca", MountPath: caDir, ReadOnly: true})
		volumes = append(volumes, corev1.Volume{Name: "ca", VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: CAConfigMap}}}})
	}
	selector := map[string]string{"app.kubernetes.io/name": StatefulSet}
	uid := int64(65532)
	return &appsv1.StatefulSet{
		ObjectMeta: meta(StatefulSet, ns),
		Spec: appsv1.StatefulSetSpec{
			Replicas:            new(int32(o.Replicas)), //nolint:gosec // G115: from 1 to MaxReplicas.
			ServiceName:         StatefulSet,
			PodManagementPolicy: appsv1.ParallelPodManagement,
			Selector:            &metav1.LabelSelector{MatchLabels: selector},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels()},
				Spec: corev1.PodSpec{
					ServiceAccountName: ServiceAccount,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: new(true), RunAsUser: &uid, RunAsGroup: &uid,
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{{
						Name: "worker", Image: o.Image, ImagePullPolicy: corev1.PullIfNotPresent, Args: args, Env: env,
						VolumeMounts: mounts,
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: new(false), ReadOnlyRootFilesystem: new(true), RunAsNonRoot: new(true),
							Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"),
								corev1.ResourceMemory: resource.MustParse("64Mi")},
							Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("256Mi")},
						},
					}},
					Volumes: volumes,
				},
			},
		},
	}
}

// gvrs are the resources of connect's kinds.
var gvrs = map[string]schema.GroupVersionResource{
	"Namespace":          {Version: "v1", Resource: "namespaces"},
	"ServiceAccount":     {Version: "v1", Resource: "serviceaccounts"},
	"Secret":             {Version: "v1", Resource: "secrets"},
	"ConfigMap":          {Version: "v1", Resource: "configmaps"},
	"ClusterRole":        {Group: rbacv1.GroupName, Version: "v1", Resource: "clusterroles"},
	"ClusterRoleBinding": {Group: rbacv1.GroupName, Version: "v1", Resource: "clusterrolebindings"},
	"Role":               {Group: rbacv1.GroupName, Version: "v1", Resource: "roles"},
	"RoleBinding":        {Group: rbacv1.GroupName, Version: "v1", Resource: "rolebindings"},
	"StatefulSet":        {Group: appsv1.GroupName, Version: "v1", Resource: "statefulsets"},
}

// kinds are the API versions and kinds of connect's objects, which typed
// objects leave empty.
var kinds = map[string]schema.GroupVersionKind{}

func init() {
	for kind, r := range gvrs {
		kinds[kind] = schema.GroupVersionKind{Group: r.Group, Version: r.Version, Kind: kind}
	}
}

// kindOf returns the kind of a typed object of connect's.
func kindOf(obj runtime.Object) string {
	switch obj.(type) {
	case *corev1.Namespace:
		return "Namespace"
	case *corev1.ServiceAccount:
		return "ServiceAccount"
	case *corev1.Secret:
		return "Secret"
	case *corev1.ConfigMap:
		return "ConfigMap"
	case *rbacv1.ClusterRole:
		return "ClusterRole"
	case *rbacv1.ClusterRoleBinding:
		return "ClusterRoleBinding"
	case *rbacv1.Role:
		return "Role"
	case *rbacv1.RoleBinding:
		return "RoleBinding"
	case *appsv1.StatefulSet:
		return "StatefulSet"
	}
	return ""
}

// Unstructured returns the objects as unstructured ones, with their API
// versions and kinds.
func Unstructured(objs []runtime.Object) ([]*unstructured.Unstructured, error) {
	out := make([]*unstructured.Unstructured, 0, len(objs))
	for _, obj := range objs {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			return nil, err
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(kinds[kindOf(obj)])
		unstructured.RemoveNestedField(u.Object, "metadata", "creationTimestamp")
		unstructured.RemoveNestedField(u.Object, "status")
		unstructured.RemoveNestedField(u.Object, "spec", "template", "metadata", "creationTimestamp")
		out = append(out, u)
	}
	return out, nil
}

// YAML returns the objects as YAML documents, for --output yaml.
func YAML(objs []runtime.Object) ([]byte, error) {
	us, err := Unstructured(objs)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	for i, u := range us {
		y, err := yaml.Marshal(u.Object)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			b.WriteString("---\n")
		}
		b.Write(y)
	}
	return []byte(b.String()), nil
}

// Applied is what Apply did to an object: applied, or created; or, for a
// state Secret that exists, kept.
type Applied struct {
	Kind, Namespace, Name string
	Action                string
}

// Apply applies the objects in their order, with server-side apply as
// FieldManager, forcing: they're connect's. A state Secret is created when
// it's missing, and kept otherwise, since its content is its worker's.
func Apply(ctx context.Context, dyn dynamic.Interface, objs []runtime.Object) ([]Applied, error) {
	us, err := Unstructured(objs)
	if err != nil {
		return nil, err
	}
	if err := waitNamespaces(ctx, dyn, us); err != nil {
		return nil, err
	}
	var out []Applied
	for _, u := range us {
		r := dyn.Resource(gvrs[u.GetKind()])
		var ri dynamic.ResourceInterface = r
		if u.GetNamespace() != "" {
			ri = r.Namespace(u.GetNamespace())
		}
		a := Applied{Kind: u.GetKind(), Namespace: u.GetNamespace(), Name: u.GetName(), Action: "applied"}
		if u.GetKind() == "Secret" && strings.HasPrefix(u.GetName(), StateSecretPrefix) {
			_, err := ri.Create(ctx, u, metav1.CreateOptions{FieldManager: FieldManager})
			switch {
			case err == nil:
				a.Action = "created"
			case apierrors.IsAlreadyExists(err):
				a.Action = "kept"
			default:
				return out, fmt.Errorf("the Secret %s/%s: %w", u.GetNamespace(), u.GetName(), err)
			}
			out = append(out, a)
			continue
		}
		if _, err := ri.Apply(ctx, u.GetName(), u, metav1.ApplyOptions{FieldManager: FieldManager, Force: true}); err != nil {
			return out, fmt.Errorf("the %s %s: %w", u.GetKind(), strings.TrimPrefix(u.GetNamespace()+"/"+u.GetName(), "/"), err)
		}
		out = append(out, a)
	}
	return out, nil
}

// TerminatingWait bounds how long Apply waits for a namespace of its
// objects that's being deleted, as mylab-system is for a while after
// labctl cluster disconnect: Kubernetes refuses new objects in it until
// it's gone. terminatingPoll is how often Apply looks.
var (
	TerminatingWait = 2 * time.Minute
	terminatingPoll = 2 * time.Second
)

// waitNamespaces waits until none of the objects' Namespaces is being
// deleted: until each one is either gone, or there without a deletion
// timestamp.
func waitNamespaces(ctx context.Context, dyn dynamic.Interface, us []*unstructured.Unstructured) error {
	for _, u := range us {
		if u.GetKind() != "Namespace" {
			continue
		}
		deadline := time.Now().Add(TerminatingWait)
		for {
			ns, err := dyn.Resource(gvrs["Namespace"]).Get(ctx, u.GetName(), metav1.GetOptions{})
			switch {
			case apierrors.IsNotFound(err):
			case err != nil:
				return fmt.Errorf("the Namespace %s: %w", u.GetName(), err)
			case ns.GetDeletionTimestamp() != nil && time.Now().Before(deadline):
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(terminatingPoll):
				}
				continue
			case ns.GetDeletionTimestamp() != nil:
				return fmt.Errorf("the Namespace %s is still being deleted after %s: run the command again once it's gone",
					u.GetName(), TerminatingWait)
			}
			break
		}
	}
	return nil
}

// RemoveClusterRole deletes the cluster role and its binding, which a
// connect without --cluster-scoped doesn't give the worker (K8S-14), and
// reports whether the cluster had them: the opt-out of an earlier opt-in.
func RemoveClusterRole(ctx context.Context, c kubernetes.Interface) (bool, error) {
	had := false
	err := c.RbacV1().ClusterRoleBindings().Delete(ctx, ClusterRole, metav1.DeleteOptions{})
	switch {
	case err == nil:
		had = true
	case !apierrors.IsNotFound(err):
		return false, fmt.Errorf("the ClusterRoleBinding %s: %w", ClusterRole, err)
	}
	err = c.RbacV1().ClusterRoles().Delete(ctx, ClusterRole, metav1.DeleteOptions{})
	switch {
	case err == nil:
		had = true
	case !apierrors.IsNotFound(err):
		return had, fmt.Errorf("the ClusterRole %s: %w", ClusterRole, err)
	}
	return had, nil
}

// JoinTokenID returns the ID of the join token that the cluster holds, from
// its Secret's annotation, or "" without one.
func JoinTokenID(ctx context.Context, c kubernetes.Interface) (string, error) {
	s, err := c.CoreV1().Secrets(Namespace).Get(ctx, JoinSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return s.Annotations[JoinTokenIDAnnotation], nil
}

// Removed is what Remove deleted.
type Removed struct {
	// RoleBindings are the namespaces whose RoleBinding of the worker it
	// deleted, and Namespaces the managed namespaces that it deleted.
	RoleBindings, Namespaces []string
}

// Remove deletes from the cluster what connect applied: the RoleBindings
// of the worker in the project's managed namespaces, its cluster roles and
// their bindings, and mylab-system, with everything in it. With
// deleteNamespaces, it deletes the project's managed namespaces too, with
// everything that runs in them. What's gone already is fine.
func Remove(ctx context.Context, c kubernetes.Interface, projectID string, deleteNamespaces bool) (Removed, error) {
	var out Removed
	ignore := func(err error) error {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	l, err := c.CoreV1().Namespaces().List(ctx, metav1.ListOptions{
		LabelSelector: protocol.LabelManagedBy + "=" + protocol.ManagedByMyLab + "," + protocol.LabelProjectID + "=" + projectID})
	if err != nil {
		return out, fmt.Errorf("can't list the project's namespaces: %w", err)
	}
	for _, ns := range l.Items {
		if deleteNamespaces {
			if err := ignore(c.CoreV1().Namespaces().Delete(ctx, ns.Name, metav1.DeleteOptions{})); err != nil {
				return out, fmt.Errorf("the namespace %s: %w", ns.Name, err)
			}
			out.Namespaces = append(out.Namespaces, ns.Name)
			continue
		}
		err := c.RbacV1().RoleBindings(ns.Name).Delete(ctx, RoleBinding, metav1.DeleteOptions{})
		if err == nil {
			out.RoleBindings = append(out.RoleBindings, ns.Name)
		} else if err := ignore(err); err != nil {
			return out, fmt.Errorf("the RoleBinding %s/%s: %w", ns.Name, RoleBinding, err)
		}
	}
	for _, name := range []string{ReadRole, NamespacesRole, ClusterRole} {
		if err := ignore(c.RbacV1().ClusterRoleBindings().Delete(ctx, name, metav1.DeleteOptions{})); err != nil {
			return out, fmt.Errorf("the ClusterRoleBinding %s: %w", name, err)
		}
	}
	for _, name := range []string{ReadRole, ManageRole, NamespacesRole, ClusterRole} {
		if err := ignore(c.RbacV1().ClusterRoles().Delete(ctx, name, metav1.DeleteOptions{})); err != nil {
			return out, fmt.Errorf("the ClusterRole %s: %w", name, err)
		}
	}
	if err := ignore(c.CoreV1().Namespaces().Delete(ctx, Namespace, metav1.DeleteOptions{})); err != nil {
		return out, fmt.Errorf("the namespace %s: %w", Namespace, err)
	}
	return out, nil
}

// Clients are the admin's clients of the cluster, from their own
// kubeconfig.
type Clients struct {
	Typed     kubernetes.Interface
	Dynamic   dynamic.Interface
	Discovery discovery.DiscoveryInterface
	// Server is the API server's URL, which labctl names.
	Server string
}

// Load returns the clients of the kubeconfig's context, kubeconfig's
// current one for "": the file kubeconfig, or, for "", $KUBECONFIG's files,
// else ~/.kube/config, as kubectl reads them. Its credentials stay on the
// admin's machine: an exec plugin's, such as VKS's vSphere login or a
// cloud's CLI, run there.
func Load(kubeconfig, kubeContext, userAgent string) (Clients, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = kubeconfig
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules,
		&clientcmd.ConfigOverrides{CurrentContext: kubeContext}).ClientConfig()
	if err != nil {
		return Clients{}, fmt.Errorf("can't load the kubeconfig: %w", err)
	}
	cfg.UserAgent = userAgent
	typed, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return Clients{}, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return Clients{}, err
	}
	return Clients{Typed: typed, Dynamic: dyn, Discovery: typed.Discovery(), Server: cfg.Host}, nil
}

// Bind binds the worker's manage role in each of the project's managed
// namespaces, as K8S-04 bound it when it created them: a cluster connected
// again, after a disconnect deleted the RoleBindings, gets them back. It
// returns the namespaces.
func Bind(ctx context.Context, c kubernetes.Interface, projectID string) ([]string, error) {
	l, err := c.CoreV1().Namespaces().List(ctx, metav1.ListOptions{
		LabelSelector: protocol.LabelManagedBy + "=" + protocol.ManagedByMyLab + "," + protocol.LabelProjectID + "=" + projectID})
	if err != nil {
		return nil, fmt.Errorf("can't list the project's namespaces: %w", err)
	}
	var out []string
	for _, ns := range l.Items {
		rb := &rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: RoleBinding, Namespace: ns.Name,
				Labels: map[string]string{protocol.LabelManagedBy: protocol.ManagedByMyLab}},
			RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: ManageRole},
			Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: ServiceAccount, Namespace: Namespace}},
		}
		_, err := c.RbacV1().RoleBindings(ns.Name).Create(ctx, rb, metav1.CreateOptions{FieldManager: FieldManager})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return out, fmt.Errorf("the RoleBinding %s/%s: %w", ns.Name, RoleBinding, err)
		}
		out = append(out, ns.Name)
	}
	return out, nil
}
