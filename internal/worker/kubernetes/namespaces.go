package kubernetes

import (
	"context"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// The worker's own identity in the cluster, and its roles, which
// k3s-cluster creates (K8S-02).
const (
	workerNamespace = "mylab-system"
	workerAccount   = "mylab-worker"
	// manageRole is the ClusterRole that the worker may bind, and only in
	// the namespaces that mylab manages, through the RoleBinding
	// roleBinding.
	manageRole  = "mylab-worker-manage"
	roleBinding = "mylab-worker"
)

// The pace of a deletion.
const (
	// deletePoll is how often a deletion looks whether its namespace is
	// gone.
	deletePoll = time.Second
	// deadlineMargin is how long before its deadline a deletion stops
	// waiting, to answer with its own deadline_exceeded.
	deadlineMargin = 2 * time.Second
)

// namespaceCommands are k8s.create_namespace and k8s.delete_namespace
// (K8S-04): they act on the API server at once, not through the caches.
func (d *Driver) namespaceCommands() []driver.Command {
	return []driver.Command{
		write(d, protocol.K8sCreateNamespace, d.createNamespace),
		write(d, protocol.K8sDeleteNamespace, d.deleteNamespace),
	}
}

// write is the command c, which changes the cluster: h gets the clients,
// and its errors are mapped as the reads' are. It logs the command's name,
// its namespace and its duration.
func write[Resp any](d *Driver, c protocol.Unary[protocol.KubeNamespaceSpec, Resp],
	h func(context.Context, protocol.KubeNamespaceSpec, *Clients) (Resp, error)) driver.Command {
	return driver.Command{Name: c.Name, Register: func(m *mux.Mux) {
		mux.Handle(m, c, func(ctx context.Context, req protocol.KubeNamespaceSpec) (Resp, error) {
			start := time.Now()
			var zero Resp
			clients, _, _, mask, err := d.current()
			if err != nil {
				return zero, err
			}
			if err := checkManaged(req); err != nil {
				return zero, err
			}
			resp, err := h(ctx, req, clients)
			d.opts.Log.Info("served a change to the cluster", "cmd", c.Name, "namespace", req.Name,
				"duration", time.Since(start).String(), "ok", err == nil)
			if err != nil {
				return zero, apiError(err, mask, "namespace "+req.Name)
			}
			return resp, nil
		})
	}}
}

// checkManaged checks a namespace that mylab manages: a namespace's name,
// none that's reserved, and the IDs of its labels.
func checkManaged(req protocol.KubeNamespaceSpec) error {
	if err := checkNames(req.Name, "", ""); err != nil {
		return err
	}
	if req.Name == "default" || req.Name == workerNamespace || strings.HasPrefix(req.Name, "kube-") {
		return protocol.Errorf(protocol.CodeBadRequest, "the namespace %s is reserved", req.Name)
	}
	if req.ProjectID == "" || req.NamespaceID == "" {
		return protocol.Errorf(protocol.CodeBadRequest, "a namespace of mylab's needs its project's ID and its own")
	}
	return nil
}

// ours reports whether a namespace of the cluster is the one that mylab
// manages as req: its labels name mylab and req's namespace.
func ours(ns *corev1.Namespace, req protocol.KubeNamespaceSpec) bool {
	return ns.Labels[protocol.LabelManagedBy] == protocol.ManagedByMyLab &&
		ns.Labels[protocol.LabelNamespaceID] == req.NamespaceID
}

// createNamespace creates the namespace, labelled with mylab's labels, and
// binds the worker's manage role in it, through the RoleBinding
// mylab-worker. A namespace that's there with the same labels, as after a
// retry, only gets its RoleBinding; one without them is refused with
// conflict, since mylab doesn't take one over.
func (d *Driver) createNamespace(ctx context.Context, req protocol.KubeNamespaceSpec, c *Clients) (protocol.KubeNamespaceCreated, error) {
	ctx, cancel := context.WithTimeout(ctx, d.opts.Timeout)
	defer cancel()
	namespaces := c.Typed.CoreV1().Namespaces()
	created := false
	ns, err := namespaces.Get(ctx, req.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		ns, err = namespaces.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: req.Name, Labels: map[string]string{
			protocol.LabelManagedBy: protocol.ManagedByMyLab, protocol.LabelProjectID: req.ProjectID,
			protocol.LabelNamespaceID: req.NamespaceID,
		}}}, metav1.CreateOptions{})
		created = err == nil
		if apierrors.IsAlreadyExists(err) {
			ns, err = namespaces.Get(ctx, req.Name, metav1.GetOptions{})
		}
	}
	if err != nil {
		return protocol.KubeNamespaceCreated{}, err
	}
	if !ours(ns, req) {
		if ns.Labels[protocol.LabelManagedBy] == protocol.ManagedByMyLab {
			return protocol.KubeNamespaceCreated{}, protocol.Errorf(protocol.CodeConflict,
				"the namespace %s exists in the cluster, and is another namespace of mylab's", req.Name)
		}
		return protocol.KubeNamespaceCreated{}, protocol.Errorf(protocol.CodeConflict,
			"the namespace %s exists in the cluster, and mylab doesn't manage it", req.Name)
	}
	_, err = c.Typed.RbacV1().RoleBindings(req.Name).Create(ctx, &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: roleBinding, Namespace: req.Name,
			Labels: map[string]string{protocol.LabelManagedBy: protocol.ManagedByMyLab}},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: manageRole},
		Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: workerAccount, Namespace: workerNamespace}},
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return protocol.KubeNamespaceCreated{}, err
	}
	return protocol.KubeNamespaceCreated{Created: created}, nil
}

// deleteNamespace deletes the namespace, which deletes everything in it,
// PVCs and their data included, and waits until it's gone, looking every
// second, until 2 s before its deadline, when it answers its own
// deadline_exceeded, with the namespace's conditions. A namespace that
// isn't in the cluster, or isn't this one, by its labels, is left alone:
// existed is false.
func (d *Driver) deleteNamespace(ctx context.Context, req protocol.KubeNamespaceSpec, c *Clients) (protocol.KubeNamespaceDeleted, error) {
	namespaces := c.Typed.CoreV1().Namespaces()
	get := func() (*corev1.Namespace, error) {
		gctx, cancel := context.WithTimeout(ctx, d.opts.Timeout)
		defer cancel()
		return namespaces.Get(gctx, req.Name, metav1.GetOptions{})
	}
	ns, err := get()
	if apierrors.IsNotFound(err) {
		return protocol.KubeNamespaceDeleted{}, nil
	}
	if err != nil {
		return protocol.KubeNamespaceDeleted{}, err
	}
	if !ours(ns, req) {
		return protocol.KubeNamespaceDeleted{}, nil
	}
	if ns.DeletionTimestamp == nil {
		dctx, cancel := context.WithTimeout(ctx, d.opts.Timeout)
		err := namespaces.Delete(dctx, req.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &ns.UID}})
		cancel()
		if err != nil && !apierrors.IsNotFound(err) {
			return protocol.KubeNamespaceDeleted{}, err
		}
	}
	stop := time.Time{}
	if deadline, ok := ctx.Deadline(); ok {
		stop = deadline.Add(-deadlineMargin)
	}
	for {
		ns, err = get()
		if apierrors.IsNotFound(err) || err == nil && ns.UID != "" && !ours(ns, req) {
			return protocol.KubeNamespaceDeleted{Existed: true}, nil
		}
		if err != nil && ctx.Err() == nil {
			return protocol.KubeNamespaceDeleted{}, err
		}
		if !stop.IsZero() && time.Now().Add(deletePoll).After(stop) {
			return protocol.KubeNamespaceDeleted{}, protocol.Errorf(protocol.CodeDeadlineExceeded,
				"the namespace %s is still being deleted%s: delete it again later, which waits for it again", req.Name,
				remaining(ns))
		}
		select {
		case <-ctx.Done():
			return protocol.KubeNamespaceDeleted{}, ctx.Err()
		case <-time.After(deletePoll):
		}
	}
}

// remaining says what a namespace that's being deleted still waits for,
// from its conditions, such as its content or its finalizers.
func remaining(ns *corev1.Namespace) string {
	if ns == nil {
		return ""
	}
	var why []string
	for _, c := range ns.Status.Conditions {
		if c.Status == corev1.ConditionTrue && c.Message != "" {
			why = append(why, c.Message)
		}
	}
	if len(why) == 0 {
		return ""
	}
	return " (" + strings.Join(why, "; ") + ")"
}
