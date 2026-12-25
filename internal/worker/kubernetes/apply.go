package kubernetes

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/restmapper"

	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// The pace of a deploy.
const (
	// rolloutPoll is how often a deploy looks at its workloads.
	rolloutPoll = 2 * time.Second
	// unschedulableFor is how long a pod may be unschedulable before the
	// deploy fails.
	unschedulableFor = 30 * time.Second
)

// The reasons of a waiting container whose pod won't come up by itself
// (K8S-06): at once, or seen on two looks in a row, since they may pass.
// ErrImagePull isn't one: it turns into ImagePullBackOff, which is, once
// the kubelet has failed to pull, and CrashLoopBackOff is once the
// container has restarted crashLoopRestarts times.
var (
	failedAtOnce = []string{"ImagePullBackOff", "InvalidImageName", "ErrImageNeverPull"}
	failedTwice  = []string{"CreateContainerConfigError", "CreateContainerError", "RunContainerError"}
)

// crashLoopRestarts is how many restarts a crash-looping container may
// have before the deploy fails: one that waits for another to come up may
// crash once or twice.
const crashLoopRestarts = 2

// deployCommands are k8s.apply, k8s.dry_run and k8s.remove (K8S-06), and
// k8s.object_owners (K8S-14).
func (d *Driver) deployCommands() []driver.Command {
	return []driver.Command{
		{Name: protocol.CmdK8sApply, Register: func(m *mux.Mux) { mux.HandleStream(m, protocol.K8sApply, d.apply) }},
		{Name: protocol.CmdK8sDryRun, Register: func(m *mux.Mux) { mux.Handle(m, protocol.K8sDryRun, d.dryRun) }},
		{Name: protocol.CmdK8sRemove, Register: func(m *mux.Mux) { mux.HandleStream(m, protocol.K8sRemove, d.remove) }},
		{Name: protocol.CmdK8sObjectOwners, Register: func(m *mux.Mux) { mux.Handle(m, protocol.K8sObjectOwners, d.objectOwners) }},
	}
}

// crdEstablishedPoll is how often a deploy looks at a CRD that it applied,
// until it's Established (K8S-14).
const crdEstablishedPoll = time.Second

// crdGVR is the CustomResourceDefinitions' resource.
var crdGVR = schema.GroupVersionResource{Group: protocol.CRDGroup, Version: "v1", Resource: "customresourcedefinitions"}

// object is an object of a deploy: as the plan made it, its resource, and
// its place in the order of the apply.
type object struct {
	u     *unstructured.Unstructured
	gvr   schema.GroupVersionResource
	id    protocol.KubeObjectID
	order int
	// cluster is a cluster-scoped object, of a kind that the project
	// allows (K8S-14): its ID has no namespace.
	cluster bool
	// pending is a custom resource whose CustomResourceDefinition the
	// deploy applies first: the cluster doesn't serve its kind yet, so it
	// has none, and isn't dry-run (K8S-14).
	pending bool
	// unusable says why the cluster can't take it: a kind that it doesn't
	// serve, or a cluster-scoped one that the project doesn't allow. A
	// deploy fails before it applies anything; a preview reports it with
	// the object.
	unusable string
}

// applyOrder is a kind's place in the order of an apply: Namespaces and
// CustomResourceDefinitions first, as Argo CD's sync applies them (K8S-14),
// then what the others use, then the Services, then the workloads, then
// the rest.
func applyOrder(group, kind string) int {
	switch group + "/" + kind {
	case "/Namespace":
		return -2
	case protocol.CRDGroup + "/" + protocol.CRDKind:
		return -1
	case "/ServiceAccount":
		return 0
	case "rbac.authorization.k8s.io/Role", "rbac.authorization.k8s.io/ClusterRole":
		return 1
	case "rbac.authorization.k8s.io/RoleBinding", "rbac.authorization.k8s.io/ClusterRoleBinding":
		return 2
	case "/ConfigMap":
		return 3
	case "/Secret":
		return 4
	case "/PersistentVolumeClaim":
		return 5
	case "/Service":
		return 6
	case "apps/Deployment", "apps/StatefulSet", "apps/DaemonSet", "apps/ReplicaSet", "batch/Job", "batch/CronJob",
		"/Pod", "/ReplicationController":
		return 7
	}
	return 8
}

// mapper returns a mapper of kinds to resources, from discovery.
func mapper(c *Clients) meta.RESTMapper {
	return restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(c.Discovery))
}

// definedKind is a kind that a CustomResourceDefinition of the request
// defines: its plural, and whether it's cluster-scoped.
type definedKind struct {
	plural  string
	cluster bool
}

// definedKinds returns the kinds that the request's
// CustomResourceDefinitions define, by their groups and kinds (K8S-14).
func definedKinds(objs []*unstructured.Unstructured) map[schema.GroupKind]definedKind {
	out := map[schema.GroupKind]definedKind{}
	for _, u := range objs {
		gvk := u.GroupVersionKind()
		if !protocol.IsCRD(gvk.Group, gvk.Kind) {
			continue
		}
		group, _, _ := unstructured.NestedString(u.Object, "spec", "group")
		kind, _, _ := unstructured.NestedString(u.Object, "spec", "names", "kind")
		plural, _, _ := unstructured.NestedString(u.Object, "spec", "names", "plural")
		scope, _, _ := unstructured.NestedString(u.Object, "spec", "scope")
		if kind != "" && plural != "" {
			out[schema.GroupKind{Group: group, Kind: kind}] = definedKind{plural: plural, cluster: scope == "Cluster"}
		}
	}
	return out
}

// decode decodes a request's objects, in the order of their apply: each
// the resource's, by its label; of a namespaced kind, in one of the
// project's namespaces, or of a cluster-scoped kind that the project
// allows, without a namespace (K8S-14). A custom resource whose kind the
// cluster doesn't serve yet, but a CustomResourceDefinition of the request
// defines, is pending: its resource and scope are the definition's.
func decode(c *Clients, req protocol.KubeApplyRequest) ([]object, error) {
	if req.ResourceID == "" {
		return nil, protocol.Errorf(protocol.CodeBadRequest, "a deploy names its resource")
	}
	m := mapper(c)
	us := make([]*unstructured.Unstructured, len(req.Objects))
	for i, raw := range req.Objects {
		u := &unstructured.Unstructured{}
		if err := json.Unmarshal(raw, &u.Object); err != nil {
			return nil, protocol.Errorf(protocol.CodeBadRequest, "the object %d doesn't decode: %v", i, err)
		}
		us[i] = u
	}
	defined := definedKinds(us)
	out := make([]object, 0, len(req.Objects))
	for _, u := range us {
		gvk := u.GroupVersionKind()
		id := protocol.KubeObjectID{Group: gvk.Group, Kind: gvk.Kind, Namespace: u.GetNamespace(), Name: u.GetName()}
		if u.GetLabels()[protocol.LabelResourceID] != req.ResourceID {
			return nil, protocol.Errorf(protocol.CodeBadRequest, "the %s isn't labelled with its resource", id)
		}
		o := object{u: u, id: id, order: applyOrder(gvk.Group, gvk.Kind)}
		mapping, err := m.RESTMapping(gvk.GroupKind(), gvk.Version)
		def, isDefined := defined[gvk.GroupKind()]
		switch {
		case meta.IsNoMatchError(err) && isDefined:
			o.pending, o.cluster = true, def.cluster
			o.gvr = gvk.GroupVersion().WithResource(def.plural)
		case meta.IsNoMatchError(err):
			o.unusable = fmt.Sprintf("the cluster serves no kind %s in %s: install what serves it first", gvk.Kind,
				cmp.Or(gvk.GroupVersion().String(), "v1"))
		case err != nil:
			return nil, err
		default:
			o.cluster = mapping.Scope.Name() != meta.RESTScopeNameNamespace
			o.gvr = mapping.Resource
		}
		switch {
		case o.unusable != "":
		case gvk.Group == "" && gvk.Kind == "Namespace":
			o.unusable = "a Namespace is never a resource's object: mylab creates the project's namespaces"
		case o.cluster && !protocol.Allowed(req.ClusterKinds, gvk.Group, gvk.Kind):
			o.unusable = fmt.Sprintf("the cluster says that a %s is cluster-scoped, and the project doesn't allow the "+
				"kind: a resource holds objects of the project's namespaces only, and the cluster-scoped kinds that an "+
				"admin allows", gvk.Kind)
		case o.cluster:
			// The plan names no namespace for a kind that mylab knows as
			// cluster-scoped; one that only discovery knows loses the
			// resource's default.
			u.SetNamespace("")
			o.id.Namespace = ""
		case !slices.Contains(req.Namespaces, id.Namespace):
			return nil, protocol.Errorf(protocol.CodeBadRequest, "the %s isn't in a namespace of the project's", id)
		}
		out = append(out, o)
	}
	slices.SortStableFunc(out, func(a, b object) int { return cmp.Compare(a.order, b.order) })
	return out, nil
}

// owner is a cluster-scoped object's owner in the cluster, by its labels
// (K8S-14): ownerNone when the cluster hasn't it, ownerProject the
// request's project's, ownerUnmanaged without mylab's labels, and
// ownerOther another project's, or mylab's own, such as the worker's
// roles.
type owner int

const (
	ownerNone owner = iota
	ownerProject
	ownerUnmanaged
	ownerOther
)

// ownerOf returns whose the labels say an object is, for the project: its
// label mylab.project_id names the project's, another project's, or none,
// when the label app.kubernetes.io/managed-by: mylab still makes it
// mylab's own.
func ownerOf(labels map[string]string, projectID string) owner {
	project := labels[protocol.LabelProjectID]
	switch {
	case project != "" && project == projectID:
		return ownerProject
	case project != "", labels[protocol.LabelManagedBy] == protocol.ManagedByMyLab:
		return ownerOther
	}
	return ownerUnmanaged
}

// ownerOfObject returns the owner of the cluster-scoped object o in the
// cluster: ownerNone for a namespaced one, a pending one, or one that the
// cluster hasn't.
func ownerOfObject(ctx context.Context, c *Clients, o object, projectID string) (owner, error) {
	if !o.cluster || o.pending || o.unusable != "" {
		return ownerNone, nil
	}
	m, err := c.Meta.Resource(o.gvr).Get(ctx, o.id.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return ownerNone, nil
	}
	if err != nil {
		return ownerNone, err
	}
	return ownerOf(m.Labels, projectID), nil
}

// permits answers, and remembers for one command, whether the worker's
// credentials may create and patch a cluster-scoped resource, cluster-wide,
// by SelfSubjectAccessReviews (K8S-14): a connected cluster's worker may
// only once its admin ran labctl cluster connect --cluster-scoped, and a
// formed cluster's for the kinds that the cluster served when k3s-cluster
// last ran.
type permits struct {
	c    *Clients
	seen map[schema.GroupResource]bool
}

func newPermits(c *Clients) *permits {
	return &permits{c: c, seen: map[schema.GroupResource]bool{}}
}

// may reports whether the worker may create and patch the resource.
func (p *permits) may(ctx context.Context, gr schema.GroupResource) (bool, error) {
	if ok, found := p.seen[gr]; found {
		return ok, nil
	}
	ok := true
	for _, verb := range []string{"create", "patch"} {
		r, err := p.c.Typed.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{
			Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{
				Verb: verb, Group: gr.Group, Resource: gr.Resource}},
		}, metav1.CreateOptions{})
		if err != nil {
			return false, err
		}
		ok = ok && r.Status.Allowed
	}
	p.seen[gr] = ok
	return ok, nil
}

// notPermitted says why the worker may not change a cluster-scoped object
// of the kind, with what grants it.
func notPermitted(id protocol.KubeObjectID) string {
	return fmt.Sprintf("the worker's credentials may not create or patch a %s cluster-wide: a connected cluster's admin "+
		"gives them with labctl cluster connect --cluster-scoped, and k3s-cluster, run again, gives a formed cluster's "+
		"the kinds that it serves now (%s)", id.Kind, protocol.CodeClusterScopedNotPermitted)
}

// checkPermitted refuses a deploy whose cluster-scoped objects the worker
// may not change, before anything is applied (K8S-14).
func checkPermitted(ctx context.Context, p *permits, objs []object) error {
	for _, o := range objs {
		if !o.cluster || o.unusable != "" {
			continue
		}
		ok, err := p.may(ctx, o.gvr.GroupResource())
		if err != nil {
			return err
		}
		if !ok {
			return protocol.Errorf(protocol.CodeClusterForbidden, "the %s can't be deployed: %s", o.id, notPermitted(o.id))
		}
	}
	return nil
}

// checkOwners refuses a deploy whose cluster-scoped objects the cluster
// has as another project's, or without mylab's labels unless the request
// adopts them, before anything is applied (K8S-14): the master checks the
// same through k8s.object_owners, and this is the worker's own check, as
// they may have changed since.
func checkOwners(ctx context.Context, c *Clients, objs []object, req protocol.KubeApplyRequest) error {
	for _, o := range objs {
		own, err := ownerOfObject(ctx, c, o, req.ProjectID)
		if err != nil {
			return err
		}
		switch {
		case own == ownerOther:
			return protocol.Errorf(protocol.CodeConflict, "the %s is another project's, by its labels, or mylab's own: "+
				"a deploy never changes it (owned_by_another_project)", o.id)
		case own == ownerUnmanaged && !req.Adopt:
			return protocol.Errorf(protocol.CodeConflict, "the %s is in the cluster without mylab's labels: deploy "+
				"with --adopt to take it over (object_not_managed)", o.id)
		}
	}
	return nil
}

// objectOwners serves k8s.object_owners (K8S-14): of the request's objects,
// those that discovery says are cluster-scoped and that the cluster has,
// with their labels, from their metadata alone. A kind that the cluster
// doesn't serve has none.
func (d *Driver) objectOwners(ctx context.Context, req protocol.KubeObjectOwnersRequest) (protocol.KubeObjectOwners, error) {
	clients, _, _, mask, err := d.current()
	if err != nil {
		return protocol.KubeObjectOwners{}, err
	}
	m := mapper(clients)
	p := newPermits(clients)
	out := protocol.KubeObjectOwners{Objects: []protocol.KubeObjectOwner{}, NotPermitted: []protocol.KubeGroupKind{}}
	denied := map[protocol.KubeGroupKind]bool{}
	for _, id := range req.Objects {
		mapping, err := m.RESTMapping(schema.GroupKind{Group: id.Group, Kind: id.Kind})
		if meta.IsNoMatchError(err) {
			continue
		}
		if err != nil {
			return protocol.KubeObjectOwners{}, apiError(err, mask, "")
		}
		if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
			continue
		}
		gk := protocol.KubeGroupKind{Group: id.Group, Kind: id.Kind}
		ok, err := p.may(ctx, mapping.Resource.GroupResource())
		if err != nil {
			return protocol.KubeObjectOwners{}, apiError(err, mask, "")
		}
		if !ok && !denied[gk] {
			denied[gk] = true
			out.NotPermitted = append(out.NotPermitted, gk)
		}
		obj, err := clients.Meta.Resource(mapping.Resource).Get(ctx, id.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return protocol.KubeObjectOwners{}, apiError(err, mask, "")
		}
		out.Objects = append(out.Objects, protocol.KubeObjectOwner{
			KubeObjectID: protocol.KubeObjectID{Group: id.Group, Kind: id.Kind, Name: id.Name},
			Managed:      obj.Labels[protocol.LabelManagedBy] == protocol.ManagedByMyLab,
			ProjectID:    obj.Labels[protocol.LabelProjectID], ResourceID: obj.Labels[protocol.LabelResourceID],
		})
	}
	return out, nil
}

// waitEstablished waits until the CustomResourceDefinition with the name is
// Established, looking every second, until 2 s before ctx's deadline, when
// it answers deadline_exceeded (K8S-14): only then does the API server
// serve its kind. One whose names the API server doesn't accept fails at
// once.
func waitEstablished(ctx context.Context, c *Clients, name string) error {
	stop := time.Time{}
	if deadline, ok := ctx.Deadline(); ok {
		stop = deadline.Add(-deadlineMargin)
	}
	for {
		crd, err := c.Dynamic.Resource(crdGVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		conds, _, _ := unstructured.NestedSlice(crd.Object, "status", "conditions")
		state := map[string][2]string{}
		for _, raw := range conds {
			cond, _ := raw.(map[string]any)
			t, _ := cond["type"].(string)
			st, _ := cond["status"].(string)
			msg, _ := cond["message"].(string)
			state[t] = [2]string{st, msg}
		}
		if state["Established"][0] == string(metav1.ConditionTrue) {
			return nil
		}
		if na := state["NamesAccepted"]; na[0] == string(metav1.ConditionFalse) {
			return protocol.Errorf(protocol.CodeBadRequest, "the CustomResourceDefinition %s's names aren't accepted: %s",
				name, na[1])
		}
		if !stop.IsZero() && time.Now().Add(crdEstablishedPoll).After(stop) {
			return protocol.Errorf(protocol.CodeDeadlineExceeded, "the CustomResourceDefinition %s isn't Established at "+
				"the deadline", name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(crdEstablishedPoll):
		}
	}
}

// isSecret reports whether an object is a core Secret.
func isSecretID(id protocol.KubeObjectID) bool { return id.Group == "" && id.Kind == "Secret" }

// strip drops a Secret's data and stringData, so that no value of it
// leaves the worker: an apply's, or a dry run's, answer has them.
func strip(u *unstructured.Unstructured) {
	if u == nil {
		return
	}
	if gvk := u.GroupVersionKind(); gvk.Group == "" && gvk.Kind == "Secret" {
		unstructured.RemoveNestedField(u.Object, "data")
		unstructured.RemoveNestedField(u.Object, "stringData")
	}
}

// secretsMask returns the set that masks the objects' Secrets' values, and
// the token of the worker's credentials, in a deploy's output and errors.
func secretsMask(objs []object, base *redact.Set) *redact.Set {
	var secrets []redact.Secret
	for _, o := range objs {
		if !isSecretID(o.id) {
			continue
		}
		data, _, _ := unstructured.NestedStringMap(o.u.Object, "stringData")
		for k, v := range data {
			secrets = append(secrets, redact.Secret{Label: o.id.Name + "." + k, Value: secret.FromString(v)})
		}
		enc, _, _ := unstructured.NestedStringMap(o.u.Object, "data")
		for k, v := range enc {
			if b, err := base64.StdEncoding.DecodeString(v); err == nil {
				secrets = append(secrets, redact.Secret{Label: o.id.Name + "." + k, Value: secret.New(b)})
			}
		}
	}
	return redact.Merge(base, redact.NewSet(secrets...))
}

// client returns the dynamic client of the object's resource in its
// namespace, or cluster-wide for a cluster-scoped one.
func (o object) client(c *Clients) interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions, subresources ...string) (*unstructured.Unstructured, error)
	Apply(ctx context.Context, name string, obj *unstructured.Unstructured, opts metav1.ApplyOptions, subresources ...string) (*unstructured.Unstructured, error)
	Delete(ctx context.Context, name string, opts metav1.DeleteOptions, subresources ...string) error
} {
	return c.Dynamic.Resource(o.gvr).Namespace(o.id.Namespace)
}

// applyOne applies the object with server-side apply, as the field manager
// mylab, or dry-runs it, and returns what the API server answered, without
// a Secret's values. A conflict with another field manager is a conflict
// that names the fields and the manager: a deploy never forces, but over
// the images that a refresh pinned (K8S-09), whose manager is
// FieldManagerRefresh: a conflict whose every field is that manager's
// applies again, forcing, so that the deploy's revision takes them back.
func applyOne(ctx context.Context, c *Clients, o object, dryRun bool) (*unstructured.Unstructured, error) {
	opts := metav1.ApplyOptions{FieldManager: protocol.FieldManager}
	if dryRun {
		opts.DryRun = []string{metav1.DryRunAll}
	}
	res, err := o.client(c).Apply(ctx, o.id.Name, o.u, opts)
	if apierrors.IsConflict(err) && refreshConflict(err) {
		opts.Force = true
		res, err = o.client(c).Apply(ctx, o.id.Name, o.u, opts)
	}
	strip(res)
	if apierrors.IsConflict(err) {
		return nil, protocol.Errorf(protocol.CodeConflict, "the %s has fields that another field manager owns: %s. "+
			"Take them out of the file, or out of the other manager's", o.id, conflictCauses(err))
	}
	return res, err
}

// refreshConflict reports whether every field of an apply's conflict is
// a refresh's (K8S-09).
func refreshConflict(err error) bool {
	var status apierrors.APIStatus
	if !errors.As(err, &status) || status.Status().Details == nil || len(status.Status().Details.Causes) == 0 {
		return false
	}
	for _, c := range status.Status().Details.Causes {
		if !strings.Contains(c.Message, `"`+protocol.FieldManagerRefresh+`"`) {
			return false
		}
	}
	return true
}

// conflictCauses names the fields and the managers of an apply's
// conflict.
func conflictCauses(err error) string {
	var status apierrors.APIStatus
	if !errors.As(err, &status) || status.Status().Details == nil || len(status.Status().Details.Causes) == 0 {
		return err.Error()
	}
	var out []string
	for _, c := range status.Status().Details.Causes {
		out = append(out, strings.TrimSpace(c.Message+" "+c.Field))
	}
	return strings.Join(out, "; ")
}

// exists returns the object's resourceVersion, or "" when the cluster
// hasn't it, from its metadata alone, which a Secret's is without its data.
func exists(ctx context.Context, c *Clients, o object) (string, error) {
	m, err := c.Meta.Resource(o.gvr).Namespace(o.id.Namespace).Get(ctx, o.id.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return m.ResourceVersion, nil
}

// apply serves k8s.apply: it applies the objects in their order, prunes
// those of the resource that the revision hasn't, but PVCs, and waits for
// the workloads' rollouts until 2 s before its deadline, saying what it
// does as it goes. A pod that won't come up fails it, with its reason. It
// neither stores nor logs an object.
func (d *Driver) apply(ctx context.Context, req protocol.KubeApplyRequest, items mux.Items[protocol.DeployOutput]) (protocol.KubeApplyEnd, error) {
	clients, _, _, mask, err := d.current()
	if err != nil {
		return protocol.KubeApplyEnd{}, err
	}
	objs, err := decode(clients, req)
	if err != nil {
		return protocol.KubeApplyEnd{}, apiError(err, mask, "")
	}
	set := secretsMask(objs, mask)
	for _, o := range objs {
		if o.unusable != "" {
			return protocol.KubeApplyEnd{}, protocol.Errorf(protocol.CodeBadRequest, "the %s can't be deployed: %s", o.id, o.unusable)
		}
	}
	for _, check := range []func() error{
		func() error { return checkPermitted(ctx, newPermits(clients), objs) },
		func() error { return checkOwners(ctx, clients, objs, req) },
	} {
		if err := check(); err != nil {
			if _, ok := errors.AsType[*protocol.Error](err); ok {
				return protocol.KubeApplyEnd{}, err
			}
			return protocol.KubeApplyEnd{}, apiError(err, set, "")
		}
	}
	out := func(format string, args ...any) error {
		return items.Send(protocol.DeployOutput{Text: set.MaskString(fmt.Sprintf(format, args...)) + "\n"})
	}
	fail := func(err error) (protocol.KubeApplyEnd, error) {
		if ctx.Err() != nil {
			return protocol.KubeApplyEnd{}, ctx.Err()
		}
		if pe, ok := errors.AsType[*protocol.Error](err); ok {
			return protocol.KubeApplyEnd{}, protocol.Errorf(pe.Code, "%s", set.MaskString(pe.Message))
		}
		return protocol.KubeApplyEnd{}, apiError(err, set, "")
	}
	start := time.Now()
	d.opts.Log.Info("deploying a resource", "resource_id", req.ResourceID, "revision", req.RevisionNumber, "objects", len(objs))
	var end protocol.KubeApplyEnd
	for _, o := range objs {
		before, err := exists(ctx, clients, o)
		if err != nil {
			return fail(err)
		}
		res, err := applyOne(ctx, clients, o, false)
		if err != nil {
			return fail(err)
		}
		verb := "created"
		switch {
		case before != "" && res.GetResourceVersion() == before:
			verb = "unchanged"
		case before != "":
			verb = "configured"
		}
		if err := out("%s %s", o.id, verb); err != nil {
			return fail(err)
		}
		end.Applied = append(end.Applied, o.id)
		if protocol.IsCRD(o.id.Group, o.id.Kind) {
			if err := waitEstablished(ctx, clients, o.id.Name); err != nil {
				return fail(err)
			}
			if err := out("%s: established", o.id); err != nil {
				return fail(err)
			}
		}
	}
	keep := map[protocol.KubeObjectID]bool{}
	for _, o := range objs {
		keep[o.id] = true
	}
	if end.Pruned, end.Kept, err = d.prune(ctx, clients, req, keep, false); err != nil {
		return fail(err)
	}
	for _, p := range end.Pruned {
		if err := out("%s pruned: the revision hasn't it", p); err != nil {
			return fail(err)
		}
	}
	for _, k := range end.Kept {
		why := "a PVC goes only with an undeploy that deletes the volumes"
		if protocol.IsCRD(k.Group, k.Kind) {
			why = "a deploy never deletes a CustomResourceDefinition, which would delete every object of its kind: " +
				"the resource lists it as missing"
		}
		if err := out("%s kept: the revision hasn't it, and %s", k, why); err != nil {
			return fail(err)
		}
	}
	if err := d.wait(ctx, clients, objs, out); err != nil {
		return fail(err)
	}
	if end.Pruned == nil {
		end.Pruned = []protocol.KubeObjectID{}
	}
	if end.Kept == nil {
		end.Kept = []protocol.KubeObjectID{}
	}
	d.opts.Log.Info("deployed a resource", "resource_id", req.ResourceID, "revision", req.RevisionNumber,
		"duration", time.Since(start).Round(time.Millisecond).String())
	return end, nil
}

// found is an object that labelled finds.
type found struct {
	id  protocol.KubeObjectID
	gvr schema.GroupVersionResource
}

// labelled returns the resource's objects of the kinds in the namespaces,
// and cluster-wide for a cluster-scoped kind (K8S-14), by their label, from
// their metadata alone, but those that a controller owns, as pods and
// ReplicaSets, which inherit their templates' labels. A kind that the
// cluster no longer serves has none.
func labelled(ctx context.Context, c *Clients, namespaces []string, resourceID string, kinds []protocol.KubeGroupKind) ([]found, error) {
	m := mapper(c)
	sel := labels.SelectorFromSet(labels.Set{protocol.LabelResourceID: resourceID}).String()
	var out []found
	seen := map[schema.GroupVersionResource]bool{}
	for _, gk := range kinds {
		mapping, err := m.RESTMapping(schema.GroupKind{Group: gk.Group, Kind: gk.Kind})
		if meta.IsNoMatchError(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if seen[mapping.Resource] {
			continue
		}
		seen[mapping.Resource] = true
		scopes := namespaces
		if mapping.Scope.Name() != meta.RESTScopeNameNamespace {
			scopes = []string{""}
		}
		for _, ns := range scopes {
			list, err := c.Meta.Resource(mapping.Resource).Namespace(ns).List(ctx, metav1.ListOptions{LabelSelector: sel})
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			for _, item := range list.Items {
				if metav1.GetControllerOf(&item) != nil {
					continue
				}
				out = append(out, found{gvr: mapping.Resource, id: protocol.KubeObjectID{Group: gk.Group, Kind: gk.Kind,
					Namespace: item.Namespace, Name: item.Name}})
			}
		}
	}
	slices.SortFunc(out, func(a, b found) int {
		return cmp.Or(cmp.Compare(a.id.Namespace, b.id.Namespace), cmp.Compare(a.id.Kind, b.id.Kind), cmp.Compare(a.id.Name, b.id.Name))
	})
	return out, nil
}

// isPVC reports whether an object is a PVC.
func isPVC(id protocol.KubeObjectID) bool {
	return id.Group == "" && id.Kind == "PersistentVolumeClaim"
}

// prune deletes the resource's objects that keep hasn't, but PVCs and
// CustomResourceDefinitions (K8S-14), or only says which with dryRun, and
// returns those that it pruned and the PVCs and CRDs that it kept.
func (d *Driver) prune(ctx context.Context, c *Clients, req protocol.KubeApplyRequest, keep map[protocol.KubeObjectID]bool,
	dryRun bool) (pruned, kept []protocol.KubeObjectID, _ error) {
	all, err := labelled(ctx, c, req.Namespaces, req.ResourceID, req.Kinds)
	if err != nil {
		return nil, nil, err
	}
	for _, f := range all {
		if keep[f.id] {
			continue
		}
		if isPVC(f.id) || protocol.IsCRD(f.id.Group, f.id.Kind) {
			kept = append(kept, f.id)
			continue
		}
		if !dryRun {
			policy := metav1.DeletePropagationBackground
			err := c.Dynamic.Resource(f.gvr).Namespace(f.id.Namespace).Delete(ctx, f.id.Name, metav1.DeleteOptions{PropagationPolicy: &policy})
			if err != nil && !apierrors.IsNotFound(err) {
				return nil, nil, err
			}
		}
		pruned = append(pruned, f.id)
	}
	return pruned, kept, nil
}

// workload is a workload whose rollout a deploy waits for.
type workload struct {
	id        protocol.KubeObjectID
	last      string
	done      bool
	selector  labels.Selector
	reasons   map[string]int
	scheduled map[string]time.Time
}

// wait waits for the Deployments', StatefulSets' and DaemonSets' rollouts,
// saying their progress as it changes, and the Jobs' states, which don't
// hold it up. A pod that won't come up fails it with rollout_failed and its
// reason; the deadline, 2 s before ctx's, with deadline_exceeded, naming
// those still rolling out.
func (d *Driver) wait(ctx context.Context, c *Clients, objs []object, out func(string, ...any) error) error {
	var ws []*workload
	for _, o := range objs {
		switch {
		case o.id.Group == "apps" && (o.id.Kind == "Deployment" || o.id.Kind == "StatefulSet" || o.id.Kind == "DaemonSet"):
			ws = append(ws, &workload{id: o.id, reasons: map[string]int{}, scheduled: map[string]time.Time{}})
		case o.id.Group == "batch" && o.id.Kind == "Job":
			if j, err := c.Typed.BatchV1().Jobs(o.id.Namespace).Get(ctx, o.id.Name, metav1.GetOptions{}); err == nil {
				if err := out("%s: %d active, %d succeeded, %d failed: a Job doesn't hold the deploy up", o.id, j.Status.Active,
					j.Status.Succeeded, j.Status.Failed); err != nil {
					return err
				}
			}
		}
	}
	stop := time.Time{}
	if deadline, ok := ctx.Deadline(); ok {
		stop = deadline.Add(-deadlineMargin)
	}
	for {
		pending := 0
		for _, w := range ws {
			if w.done {
				continue
			}
			ready, progress, sel, err := status(ctx, c, w.id)
			if err != nil {
				return err
			}
			w.selector = sel
			if progress != w.last {
				if err := out("%s: %s", w.id, progress); err != nil {
					return err
				}
				w.last = progress
			}
			if ready {
				w.done = true
				continue
			}
			pending++
			if err := d.checkPods(ctx, c, w); err != nil {
				return err
			}
		}
		if pending == 0 {
			return nil
		}
		if !stop.IsZero() && time.Now().Add(rolloutPoll).After(stop) {
			var names []string
			for _, w := range ws {
				if !w.done {
					names = append(names, w.id.String()+" ("+w.last+")")
				}
			}
			return protocol.Errorf(protocol.CodeDeadlineExceeded, "still rolling out at the deadline: %s", strings.Join(names, ", "))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rolloutPoll):
		}
	}
}

// status returns whether a workload's rollout is done, its progress in
// words, and the selector of its pods of the current template: nil while
// its controller hasn't observed its spec, whose revision annotation, or
// update revision, still names the previous template, as kubectl rollout
// status waits for the observed generation (#165).
func status(ctx context.Context, c *Clients, id protocol.KubeObjectID) (bool, string, labels.Selector, error) {
	ready, progress, sel, observed, err := statusOf(ctx, c, id)
	if !observed {
		sel = nil
	}
	return ready, progress, sel, err
}

// statusOf is status, with whether the controller has observed the spec.
func statusOf(ctx context.Context, c *Clients, id protocol.KubeObjectID) (bool, string, labels.Selector, bool, error) {
	apps := c.Typed.AppsV1()
	switch id.Kind {
	case "Deployment":
		w, err := apps.Deployments(id.Namespace).Get(ctx, id.Name, metav1.GetOptions{})
		if err != nil {
			return false, "", nil, false, err
		}
		want := replicas(w.Spec.Replicas)
		s := w.Status
		sel, err := currentPods(w.Spec.Selector, func(sel labels.Selector) (labels.Selector, error) {
			return newestReplicaSet(ctx, c, w, sel)
		})
		if err != nil {
			return false, "", nil, false, err
		}
		ready := s.ObservedGeneration >= w.Generation && s.UpdatedReplicas == want && s.AvailableReplicas == want &&
			s.Replicas == want
		return ready, progressOf(s.UpdatedReplicas, want, s.AvailableReplicas, "available", s.Replicas-s.UpdatedReplicas), sel,
			s.ObservedGeneration >= w.Generation, nil
	case "StatefulSet":
		w, err := apps.StatefulSets(id.Namespace).Get(ctx, id.Name, metav1.GetOptions{})
		if err != nil {
			return false, "", nil, false, err
		}
		want := replicas(w.Spec.Replicas)
		s := w.Status
		sel, err := currentPods(w.Spec.Selector, func(sel labels.Selector) (labels.Selector, error) {
			return withLabel(sel, appsv1.ControllerRevisionHashLabelKey, s.UpdateRevision)
		})
		if err != nil {
			return false, "", nil, false, err
		}
		ready := s.ObservedGeneration >= w.Generation && s.UpdatedReplicas == want && s.ReadyReplicas == want &&
			(s.UpdateRevision == "" || s.CurrentRevision == s.UpdateRevision)
		return ready, progressOf(s.UpdatedReplicas, want, s.ReadyReplicas, "ready", s.Replicas-s.UpdatedReplicas), sel,
			s.ObservedGeneration >= w.Generation, nil
	default:
		w, err := apps.DaemonSets(id.Namespace).Get(ctx, id.Name, metav1.GetOptions{})
		if err != nil {
			return false, "", nil, false, err
		}
		s := w.Status
		sel, err := currentPods(w.Spec.Selector, func(sel labels.Selector) (labels.Selector, error) {
			return withLabel(sel, appsv1.DeprecatedTemplateGeneration, strconv.FormatInt(w.Generation, 10))
		})
		if err != nil {
			return false, "", nil, false, err
		}
		ready := s.ObservedGeneration >= w.Generation && s.UpdatedNumberScheduled == s.DesiredNumberScheduled &&
			s.NumberAvailable == s.DesiredNumberScheduled
		return ready, progressOf(s.UpdatedNumberScheduled, s.DesiredNumberScheduled, s.NumberAvailable, "available", 0), sel,
			s.ObservedGeneration >= w.Generation, nil
	}
}

// currentPods returns the selector of a workload's pods of its current
// template, which current narrows the workload's selector to, or nil
// while there's none yet, as before its controller has made them.
func currentPods(ls *metav1.LabelSelector, current func(labels.Selector) (labels.Selector, error)) (labels.Selector, error) {
	sel, err := metav1.LabelSelectorAsSelector(ls)
	if err != nil || sel.Empty() {
		return nil, nil
	}
	return current(sel)
}

// withLabel returns sel and the label key=value, or nil without a value.
func withLabel(sel labels.Selector, key, value string) (labels.Selector, error) {
	if value == "" {
		return nil, nil
	}
	r, err := labels.NewRequirement(key, selection.Equals, []string{value})
	if err != nil {
		return nil, err
	}
	return sel.Add(*r), nil
}

// newestReplicaSet returns the selector of the Deployment's pods of its
// current template: those of its ReplicaSet of its revision, by their
// pod-template-hash, or nil before the Deployment's controller has made
// it.
func newestReplicaSet(ctx context.Context, c *Clients, d *appsv1.Deployment, sel labels.Selector) (labels.Selector, error) {
	const revision = "deployment.kubernetes.io/revision"
	want := d.Annotations[revision]
	if want == "" {
		return nil, nil
	}
	rss, err := c.Typed.AppsV1().ReplicaSets(d.Namespace).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return nil, err
	}
	for _, rs := range rss.Items {
		if metav1.IsControlledBy(&rs, d) && rs.Annotations[revision] == want {
			return withLabel(sel, appsv1.DefaultDeploymentUniqueLabelKey, rs.Labels[appsv1.DefaultDeploymentUniqueLabelKey])
		}
	}
	return nil, nil
}

// progressOf says a rollout's progress: how many of the wanted pods are of
// the new template, how many are available, or ready, of either template,
// and how many old ones are still to go, whose availability the count
// includes: 1 of 1 updated, 1 available, 1 old still running.
func progressOf(updated, want, available int32, what string, old int32) string {
	out := fmt.Sprintf("%d of %d updated, %d %s", updated, want, available, what)
	if old > 0 {
		out += fmt.Sprintf(", %d old still running", old)
	}
	return out
}

// checkPods fails a rollout whose pods of the current template won't come
// up, whenever they were made, so that a revision deployed again whose pods
// already fail fails at once, and an older template's failing pods, which
// the rollout replaces, never do: a container waiting for one of the
// reasons above, or a pod that stays unschedulable for unschedulableFor.
// Its error names the pod, its reason, and its latest warning's message.
func (d *Driver) checkPods(ctx context.Context, c *Clients, w *workload) error {
	if w.selector == nil || w.selector.Empty() {
		return nil
	}
	pods, err := c.Typed.CoreV1().Pods(w.id.Namespace).List(ctx, metav1.ListOptions{LabelSelector: w.selector.String()})
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, p := range pods.Items {
		for _, cs := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
			wt := cs.State.Waiting
			if wt == nil {
				continue
			}
			key := p.Name + "/" + cs.Name + "/" + wt.Reason
			seen[key] = true
			w.reasons[key]++
			crashed := wt.Reason == "CrashLoopBackOff" && cs.RestartCount >= crashLoopRestarts
			if crashed || slices.Contains(failedAtOnce, wt.Reason) || (slices.Contains(failedTwice, wt.Reason) && w.reasons[key] >= 2) {
				return protocol.Errorf(protocol.CodeRolloutFailed, "the pod %s/%s of %s doesn't come up: its container %s is %s: %s%s",
					p.Namespace, p.Name, w.id, cs.Name, wt.Reason, wt.Message, d.lastWarning(ctx, c, &p))
			}
		}
		for _, cond := range p.Status.Conditions {
			if cond.Type != corev1.PodScheduled || cond.Status != corev1.ConditionFalse || cond.Reason != corev1.PodReasonUnschedulable {
				continue
			}
			since, ok := w.scheduled[p.Name]
			if !ok {
				w.scheduled[p.Name] = time.Now()
				continue
			}
			if time.Since(since) >= unschedulableFor {
				return protocol.Errorf(protocol.CodeRolloutFailed, "the pod %s/%s of %s can't be scheduled: FailedScheduling: %s",
					p.Namespace, p.Name, w.id, cond.Message)
			}
		}
	}
	for k := range w.reasons {
		if !seen[k] {
			delete(w.reasons, k)
		}
	}
	return nil
}

// lastWarning returns the pod's latest warning event's message, as "; the
// event says: …", or "".
func (d *Driver) lastWarning(ctx context.Context, c *Clients, p *corev1.Pod) string {
	evs, err := c.Typed.CoreV1().Events(p.Namespace).List(ctx, metav1.ListOptions{
		FieldSelector: "involvedObject.name=" + p.Name + ",type=Warning",
	})
	if err != nil || len(evs.Items) == 0 {
		return ""
	}
	latest := evs.Items[0]
	for _, e := range evs.Items[1:] {
		if eventTime(&e).After(eventTime(&latest)) {
			latest = e
		}
	}
	return "; the event says: " + latest.Reason + ": " + latest.Message
}

// dryRun serves k8s.dry_run: a server-side dry run of each object, and
// what a deploy would prune, without changing anything. Each object is
// created, changed, with the fields that change, or a Secret's keys whose
// sources change, unchanged, or failed, with the API server's message.
func (d *Driver) dryRun(ctx context.Context, req protocol.KubeApplyRequest) (protocol.KubePreview, error) {
	clients, _, _, mask, err := d.current()
	if err != nil {
		return protocol.KubePreview{}, err
	}
	objs, err := decode(clients, req)
	if err != nil {
		return protocol.KubePreview{}, apiError(err, mask, "")
	}
	set := secretsMask(objs, mask)
	out := protocol.KubePreview{Objects: []protocol.KubePreviewObject{}}
	keep := map[protocol.KubeObjectID]bool{}
	p := newPermits(clients)
	for _, o := range objs {
		keep[o.id] = true
		po := protocol.KubePreviewObject{KubeObjectID: o.id}
		if o.unusable != "" {
			po.Action, po.Error = protocol.KubeFailed, o.unusable
			out.Objects = append(out.Objects, po)
			continue
		}
		if o.cluster {
			ok, err := p.may(ctx, o.gvr.GroupResource())
			if err != nil {
				return protocol.KubePreview{}, apiError(err, set, "")
			}
			if !ok {
				po.Action, po.Error = protocol.KubeFailed, notPermitted(o.id)
				out.Objects = append(out.Objects, po)
				continue
			}
		}
		if o.pending {
			// Argo CD's SkipDryRunOnMissingResource: the cluster can't
			// dry-run a kind that it doesn't serve yet (K8S-14).
			po.Action = protocol.KubeCreated
			po.Warnings = []string{"not dry-run: its CustomResourceDefinition is in the same deploy, which creates it " +
				"first, and the cluster doesn't serve the kind yet"}
			out.Objects = append(out.Objects, po)
			continue
		}
		own, err := ownerOfObject(ctx, clients, o, req.ProjectID)
		if err != nil {
			return protocol.KubePreview{}, apiError(err, set, "")
		}
		switch {
		case own == ownerOther:
			po.Action, po.Error = protocol.KubeFailed, "it's another project's, by its labels, or mylab's own: a deploy "+
				"never changes it (owned_by_another_project)"
			out.Objects = append(out.Objects, po)
			continue
		case own == ownerUnmanaged && !req.Adopt:
			po.Warnings = append(po.Warnings, "it's in the cluster without mylab's labels: a deploy takes it over only "+
				"with --adopt (object_not_managed)")
		}
		var live *unstructured.Unstructured
		if isSecretID(o.id) {
			m, err := clients.Meta.Resource(o.gvr).Namespace(o.id.Namespace).Get(ctx, o.id.Name, metav1.GetOptions{})
			if err == nil {
				live = &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"annotations": toAny(m.Annotations)}}}
			} else if !apierrors.IsNotFound(err) {
				return protocol.KubePreview{}, apiError(err, set, "")
			}
		} else {
			l, err := o.client(clients).Get(ctx, o.id.Name, metav1.GetOptions{})
			switch {
			case err == nil:
				live = l
			case !apierrors.IsNotFound(err):
				return protocol.KubePreview{}, apiError(err, set, "")
			}
		}
		wctx, warned := collectWarnings(ctx)
		res, err := applyOne(wctx, clients, o, true)
		for _, w := range warned.take() {
			po.Warnings = append(po.Warnings, set.MaskString(w))
		}
		switch {
		case err != nil:
			po.Action = protocol.KubeFailed
			msg := err.Error()
			if pe, ok := errors.AsType[*protocol.Error](err); ok {
				msg = pe.Message
			}
			po.Error = set.MaskString(msg)
		case live == nil:
			po.Action = protocol.KubeCreated
		case isSecretID(o.id):
			po.Keys = changedKeys(live.GetAnnotations()[protocol.AnnotationSecretKeys], o.u.GetAnnotations()[protocol.AnnotationSecretKeys])
			po.Action = protocol.KubeUnchanged
			if len(po.Keys) > 0 {
				po.Action = protocol.KubeChanged
			}
		default:
			po.Changes = diff(live.Object, res.Object)
			po.Action = protocol.KubeUnchanged
			if len(po.Changes) > 0 {
				po.Action = protocol.KubeChanged
			}
		}
		out.Objects = append(out.Objects, po)
	}
	out.Pruned, out.Kept, err = d.prune(ctx, clients, req, keep, true)
	if err != nil {
		return protocol.KubePreview{}, apiError(err, set, "")
	}
	if out.Pruned == nil {
		out.Pruned = []protocol.KubeObjectID{}
	}
	if out.Kept == nil {
		out.Kept = []protocol.KubeObjectID{}
	}
	return out, nil
}

func toAny(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// changedKeys returns the keys whose hashes differ between two Secrets'
// AnnotationSecretKeys, those added and removed included, sorted.
func changedKeys(before, after string) []string {
	var b, a map[string]string
	_ = json.Unmarshal([]byte(before), &b)
	_ = json.Unmarshal([]byte(after), &a)
	var out []string
	for k, v := range a {
		if b[k] != v {
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// noise are the fields that a diff leaves out: what the API server keeps
// for itself.
var noise = [][]string{
	{"metadata", "managedFields"}, {"metadata", "resourceVersion"}, {"metadata", "uid"}, {"metadata", "generation"},
	{"metadata", "creationTimestamp"}, {"metadata", "selfLink"}, {"status"},
	{"metadata", "annotations", "deployment.kubernetes.io/revision"},
	{"metadata", "annotations", "kubectl.kubernetes.io/last-applied-configuration"},
}

// diff returns the fields that differ between the live object and the dry
// run's, without the API server's own, by their paths.
func diff(live, after map[string]any) []protocol.KubeChange {
	clean := func(o map[string]any) map[string]string {
		c := runtimeCopy(o)
		for _, path := range noise {
			unstructured.RemoveNestedField(c, path...)
		}
		flat := map[string]string{}
		flatten("", c, flat)
		return flat
	}
	b, a := clean(live), clean(after)
	var out []protocol.KubeChange
	for k, v := range a {
		if b[k] != v {
			out = append(out, protocol.KubeChange{Path: k, Before: b[k], After: v})
		}
	}
	for k, v := range b {
		if _, ok := a[k]; !ok {
			out = append(out, protocol.KubeChange{Path: k, Before: v})
		}
	}
	slices.SortFunc(out, func(x, y protocol.KubeChange) int { return cmp.Compare(x.Path, y.Path) })
	return out
}

// runtimeCopy deep-copies an object.
func runtimeCopy(o map[string]any) map[string]any {
	return (&unstructured.Unstructured{Object: o}).DeepCopy().Object
}

// flatten writes each leaf of v under its path, as JSON.
func flatten(prefix string, v any, out map[string]string) {
	switch t := v.(type) {
	case map[string]any:
		if len(t) == 0 {
			out[prefix] = "{}"
		}
		for k, c := range t {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			flatten(p, c, out)
		}
	case []any:
		if len(t) == 0 {
			out[prefix] = "[]"
		}
		for i, c := range t {
			flatten(fmt.Sprintf("%s[%d]", prefix, i), c, out)
		}
	default:
		b, _ := json.Marshal(t)
		out[prefix] = string(b)
	}
}

// remove serves k8s.remove: it deletes the resource's objects in the
// namespaces, but its PVCs unless DeleteVolumes, and waits until they're
// gone, until 2 s before its deadline.
func (d *Driver) remove(ctx context.Context, req protocol.KubeRemoveRequest, items mux.Items[protocol.DeployOutput]) (protocol.KubeRemoveEnd, error) {
	clients, _, _, mask, err := d.current()
	if err != nil {
		return protocol.KubeRemoveEnd{}, err
	}
	if req.ResourceID == "" {
		return protocol.KubeRemoveEnd{}, protocol.Errorf(protocol.CodeBadRequest, "an undeploy names its resource")
	}
	out := func(format string, args ...any) error {
		return items.Send(protocol.DeployOutput{Text: fmt.Sprintf(format, args...) + "\n"})
	}
	all, err := labelled(ctx, clients, req.Namespaces, req.ResourceID, req.Kinds)
	if err != nil {
		return protocol.KubeRemoveEnd{}, apiError(err, mask, "")
	}
	end := protocol.KubeRemoveEnd{Removed: []protocol.KubeObjectID{}, Kept: []protocol.KubeObjectID{}}
	// The CustomResourceDefinitions go last, after their objects (K8S-14).
	slices.SortStableFunc(all, func(a, b found) int {
		return cmp.Compare(boolInt(protocol.IsCRD(a.id.Group, a.id.Kind)), boolInt(protocol.IsCRD(b.id.Group, b.id.Kind)))
	})
	var gone []found
	for _, f := range all {
		if isPVC(f.id) && !req.DeleteVolumes {
			end.Kept = append(end.Kept, f.id)
			if err := out("%s kept, with its data: delete the volumes to remove it", f.id); err != nil {
				return protocol.KubeRemoveEnd{}, err
			}
			continue
		}
		if protocol.IsCRD(f.id.Group, f.id.Kind) && !req.DeleteCRDs {
			end.Kept = append(end.Kept, f.id)
			if err := out("%s kept, with every object of its kind: only an admin's undeploy that deletes the CRDs "+
				"removes it", f.id); err != nil {
				return protocol.KubeRemoveEnd{}, err
			}
			continue
		}
		policy := metav1.DeletePropagationBackground
		err := clients.Dynamic.Resource(f.gvr).Namespace(f.id.Namespace).Delete(ctx, f.id.Name, metav1.DeleteOptions{PropagationPolicy: &policy})
		if err != nil && !apierrors.IsNotFound(err) {
			return protocol.KubeRemoveEnd{}, apiError(err, mask, "")
		}
		if err := out("%s deleted", f.id); err != nil {
			return protocol.KubeRemoveEnd{}, err
		}
		gone = append(gone, f)
		end.Removed = append(end.Removed, f.id)
	}
	stop := time.Time{}
	if deadline, ok := ctx.Deadline(); ok {
		stop = deadline.Add(-deadlineMargin)
	}
	for {
		var left []string
		for _, f := range gone {
			_, err := clients.Meta.Resource(f.gvr).Namespace(f.id.Namespace).Get(ctx, f.id.Name, metav1.GetOptions{})
			if err == nil {
				left = append(left, f.id.String())
			}
		}
		if len(left) == 0 {
			return end, nil
		}
		if !stop.IsZero() && time.Now().Add(rolloutPoll).After(stop) {
			return protocol.KubeRemoveEnd{}, protocol.Errorf(protocol.CodeDeadlineExceeded, "still being deleted at the deadline: %s",
				strings.Join(left, ", "))
		}
		select {
		case <-ctx.Done():
			return protocol.KubeRemoveEnd{}, ctx.Err()
		case <-time.After(rolloutPoll):
		}
	}
}

// boolInt is 1 for true, and 0 for false.
func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
