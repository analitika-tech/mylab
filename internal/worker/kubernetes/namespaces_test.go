package kubernetes

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

var shop = protocol.KubeNamespaceSpec{Name: "shop", ProjectID: "p1", NamespaceID: "n1"}

// k8s.create_namespace creates the namespace with myLab's labels and the
// worker's RoleBinding; again, it changes nothing; a namespace that myLab
// doesn't manage, or that's another of its own, is a conflict; reserved
// names are refused.
func TestCreateNamespace(t *testing.T) {
	l := newLab(t, objects()...)
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	m := connect(t, d)

	got, err := mux.Call(ctx(t), m, protocol.K8sCreateNamespace, shop)
	if err != nil || !got.Created {
		t.Fatalf("create_namespace = %+v, %v", got, err)
	}
	ns, err := l.typed.CoreV1().Namespaces().Get(t.Context(), "shop", metav1.GetOptions{})
	if err != nil || ns.Labels[protocol.LabelManagedBy] != "mylab" || ns.Labels[protocol.LabelProjectID] != "p1" ||
		ns.Labels[protocol.LabelNamespaceID] != "n1" {
		t.Errorf("the namespace is %+v, %v", ns, err)
	}
	rb, err := l.typed.RbacV1().RoleBindings("shop").Get(t.Context(), "mylab-worker", metav1.GetOptions{})
	if err != nil || rb.RoleRef.Name != "mylab-worker-manage" || rb.RoleRef.Kind != "ClusterRole" || len(rb.Subjects) != 1 ||
		rb.Subjects[0].Name != "mylab-worker" || rb.Subjects[0].Namespace != "mylab-system" {
		t.Errorf("the RoleBinding is %+v, %v", rb, err)
	}
	if got, err := mux.Call(ctx(t), m, protocol.K8sCreateNamespace, shop); err != nil || got.Created {
		t.Errorf("create_namespace again = %+v, %v; want it there, not created", got, err)
	}

	other := shop
	other.NamespaceID = "n2"
	if _, err := mux.Call(ctx(t), m, protocol.K8sCreateNamespace, other); code(err) != protocol.CodeConflict ||
		!strings.Contains(err.Error(), "another namespace of myLab's") {
		t.Errorf("create_namespace of another of myLab's = %v", err)
	}
	web := protocol.KubeNamespaceSpec{Name: "web", ProjectID: "p1", NamespaceID: "n3"}
	if _, err := mux.Call(ctx(t), m, protocol.K8sCreateNamespace, web); code(err) != protocol.CodeConflict ||
		!strings.Contains(err.Error(), "myLab doesn't manage it") {
		t.Errorf("create_namespace of a namespace that myLab doesn't manage = %v", err)
	}
	for _, name := range []string{"default", "kube-public", "mylab-system", "Bad_Name"} {
		req := protocol.KubeNamespaceSpec{Name: name, ProjectID: "p1", NamespaceID: "n4"}
		if _, err := mux.Call(ctx(t), m, protocol.K8sCreateNamespace, req); code(err) != protocol.CodeBadRequest {
			t.Errorf("create_namespace of %s = %v", name, err)
		}
	}
}

// k8s.delete_namespace deletes the namespace, and waits until it's gone;
// one that isn't in the cluster, or isn't this one, is left alone.
func TestDeleteNamespace(t *testing.T) {
	l := newLab(t, objects()...)
	// The namespace's content takes a moment to go, as Kubernetes deletes
	// it: the deletion marks it, and the namespace controller removes it.
	// Reactors go in before the informers start, which read them.
	l.typed.PrependReactor("delete", "namespaces", func(a k8stesting.Action) (bool, runtime.Object, error) {
		ns, err := l.typed.Tracker().Get(corev1.SchemeGroupVersion.WithResource("namespaces"), "", "shop")
		if err != nil {
			return false, nil, nil
		}
		n := ns.(*corev1.Namespace).DeepCopy()
		n.DeletionTimestamp = new(metav1.Now())
		n.Status.Conditions = []corev1.NamespaceCondition{{Type: corev1.NamespaceContentRemaining, Status: corev1.ConditionTrue,
			Message: "Some resources are remaining: persistentvolumeclaims. has 1 resource instances"}}
		if err := l.typed.Tracker().Update(corev1.SchemeGroupVersion.WithResource("namespaces"), n, ""); err != nil {
			return true, nil, err
		}
		go func() {
			time.Sleep(1500 * time.Millisecond)
			_ = l.typed.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("namespaces"), "", "shop")
		}()
		return true, nil, nil
	})
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	m := connect(t, d)
	if _, err := mux.Call(ctx(t), m, protocol.K8sCreateNamespace, shop); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	got, err := mux.Call(ctx(t), m, protocol.K8sDeleteNamespace, shop)
	if err != nil || !got.Existed || time.Since(start) < time.Second {
		t.Fatalf("delete_namespace = %+v, %v, after %s; want it to wait until the namespace is gone", got, err, time.Since(start))
	}
	if _, err := l.typed.CoreV1().Namespaces().Get(t.Context(), "shop", metav1.GetOptions{}); err == nil {
		t.Error("the namespace is still there")
	}
	if got, err := mux.Call(ctx(t), m, protocol.K8sDeleteNamespace, shop); err != nil || got.Existed {
		t.Errorf("delete_namespace of one that's gone = %+v, %v", got, err)
	}
	web := protocol.KubeNamespaceSpec{Name: "web", ProjectID: "p1", NamespaceID: "n3"}
	if got, err := mux.Call(ctx(t), m, protocol.K8sDeleteNamespace, web); err != nil || got.Existed {
		t.Errorf("delete_namespace of one that myLab doesn't manage = %+v, %v", got, err)
	}
	if _, err := l.typed.CoreV1().Namespaces().Get(t.Context(), "web", metav1.GetOptions{}); err != nil {
		t.Errorf("the namespace that myLab doesn't manage is gone: %v", err)
	}
}

// A namespace that isn't gone by the deadline is the worker's own
// deadline_exceeded, with what it waits for.
func TestDeleteNamespaceDeadline(t *testing.T) {
	l := newLab(t, objects()...)
	l.typed.PrependReactor("delete", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
		ns, _ := l.typed.Tracker().Get(corev1.SchemeGroupVersion.WithResource("namespaces"), "", "shop")
		n := ns.(*corev1.Namespace).DeepCopy()
		n.DeletionTimestamp = new(metav1.Now())
		n.Status.Conditions = []corev1.NamespaceCondition{{Type: corev1.NamespaceFinalizersRemaining, Status: corev1.ConditionTrue,
			Message: "Some content in the namespace has finalizers remaining: example.com/hold in 1 resource instances"}}
		return true, nil, l.typed.Tracker().Update(corev1.SchemeGroupVersion.WithResource("namespaces"), n, "")
	})
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	m := connect(t, d)
	if _, err := mux.Call(ctx(t), m, protocol.K8sCreateNamespace, shop); err != nil {
		t.Fatal(err)
	}
	c, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	_, err := mux.Call(c, m, protocol.K8sDeleteNamespace, shop)
	if code(err) != protocol.CodeDeadlineExceeded || !strings.Contains(err.Error(), "still being deleted") ||
		!strings.Contains(err.Error(), "finalizers remaining") {
		t.Errorf("delete_namespace past its deadline = %v", err)
	}
}
