package kubernetes

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stypes "k8s.io/apimachinery/pkg/types"

	"github.com/analitika-tech/myLab/internal/platform/redact"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// workloadObjects are a Deployment shop/web, its ReplicaSet, two running
// pods of two containers each, and a pending one, whose containers haven't
// started.
func workloadObjects() []runtime.Object {
	ctrl := true
	owner := func(kind, name, uid string) []metav1.OwnerReference {
		return []metav1.OwnerReference{{Kind: kind, Name: name, UID: k8stypes.UID(uid), Controller: &ctrl}}
	}
	pod := func(name string, running bool) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", UID: k8stypes.UID("u-" + name),
			OwnerReferences: owner("ReplicaSet", "web-1", "rs1")},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "web"}, {Name: "side"}}}}
		for _, c := range []string{"web", "side"} {
			st := corev1.ContainerStatus{Name: c}
			if running {
				st.State.Running = &corev1.ContainerStateRunning{}
			} else {
				st.State.Waiting = &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}
			}
			p.Status.ContainerStatuses = append(p.Status.ContainerStatuses, st)
		}
		return p
	}
	return []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "shop"}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", UID: "d1"}},
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: "shop", UID: "rs1",
			OwnerReferences: owner("Deployment", "web", "d1")}},
		pod("web-1-a", true), pod("web-1-b", true), pod("web-1-c", false),
	}
}

// readWorkloadLogs reads a workload's logs to their end, and returns each
// line's pod/container: text.
func readWorkloadLogs(t *testing.T, m *mux.Mux, req protocol.KubeWorkloadLogsRequest) ([]string, error) {
	t.Helper()
	c, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	st, err := mux.Open(c, m, protocol.K8sWorkloadLogs, req)
	if err != nil {
		return nil, err
	}
	var out []string
	for {
		b, err := st.Recv()
		if errors.Is(err, io.EOF) {
			_, err := st.End()
			slices.Sort(out)
			return out, err
		}
		if err != nil {
			return nil, err
		}
		for _, l := range b.Lines {
			out = append(out, l.Pod+"/"+l.Container+": "+l.Text)
		}
	}
}

// A workload's logs are every started container's of every pod of it,
// each line with its pod and container, or the one container named; an
// unknown workload is not_found.
func TestWorkloadLogs(t *testing.T) {
	l := newLab(t, workloadObjects()...)
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	synced(t, d)
	m := connect(t, d)
	got, err := readWorkloadLogs(t, m, protocol.KubeWorkloadLogsRequest{Namespace: "shop", Kind: "deployment", Name: "web"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"web-1-a/side: fake logs", "web-1-a/web: fake logs", "web-1-b/side: fake logs", "web-1-b/web: fake logs"}
	if !slices.Equal(got, want) {
		t.Errorf("the lines are %q, want %q", got, want)
	}
	got, err = readWorkloadLogs(t, m, protocol.KubeWorkloadLogsRequest{Namespace: "shop", Kind: "Deployment", Name: "web",
		Container: "web"})
	if err != nil || !slices.Equal(got, []string{"web-1-a/web: fake logs", "web-1-b/web: fake logs"}) {
		t.Errorf("web's lines are %q, %v", got, err)
	}
	if _, err := readWorkloadLogs(t, m, protocol.KubeWorkloadLogsRequest{Namespace: "shop", Kind: "Deployment", Name: "nope"}); code(err) != protocol.CodeNotFound {
		t.Errorf("an unknown Deployment = %v", err)
	}
	if _, err := readWorkloadLogs(t, m, protocol.KubeWorkloadLogsRequest{Namespace: "shop", Kind: "Pod", Name: "web-1-a"}); code(err) != protocol.CodeBadRequest {
		t.Errorf("a Pod as a workload = %v", err)
	}
}

// Following, a workload's logs pick up a pod that starts, through the pod
// cache.
func TestWorkloadLogsFollow(t *testing.T) {
	defer func(d time.Duration) { workloadLogsEvery = d }(workloadLogsEvery)
	workloadLogsEvery = 20 * time.Millisecond
	l := newLab(t, workloadObjects()...)
	creds := withCreds()
	d := l.driver(t, &creds)
	d.Active(t.Context())
	synced(t, d)
	m := connect(t, d)
	c, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	st, err := mux.Open(c, m, protocol.K8sWorkloadLogs, protocol.KubeWorkloadLogsRequest{Namespace: "shop", Kind: "Deployment",
		Name: "web", Container: "web", Follow: true})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	added := false
	for !seen["web-1-d"] {
		b, err := st.Recv()
		if err != nil {
			t.Fatalf("the stream ended before web-1-d's lines: %v, after %v", err, seen)
		}
		for _, line := range b.Lines {
			seen[line.Pod] = true
		}
		if !added && seen["web-1-a"] && seen["web-1-b"] {
			added = true
			p := workloadObjects()[3].(*corev1.Pod).DeepCopy()
			p.Name, p.UID = "web-1-d", "u-web-1-d"
			if _, err := l.typed.CoreV1().Pods("shop").Create(t.Context(), p, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if seen["web-1-c"] {
		t.Error("the pending pod's log was read")
	}
}

// An exec that the container's runtime can't start is bad_request, with
// its message; another internal error is cluster_unavailable (K8S-08).
func TestExecError(t *testing.T) {
	notFound := k8serrors.NewInternalError(errors.New(`error executing command in container: failed to exec in container: ` +
		`OCI runtime exec failed: exec: "true": executable file not found in $PATH`))
	err := execError(notFound, redact.NewSet())
	if code(err) != protocol.CodeBadRequest || !strings.Contains(err.Error(), "executable file not found") {
		t.Errorf("a command that can't start = %v", err)
	}
	// As the WebSocket stream's decoder passes it on: the message alone.
	if err := execError(errors.New(notFound.Error()), redact.NewSet()); code(err) != protocol.CodeBadRequest {
		t.Errorf("a command that can't start, as a plain error = %v", err)
	}
	if err := execError(k8serrors.NewInternalError(errors.New("etcd is down")), redact.NewSet()); code(err) != protocol.CodeClusterUnavailable {
		t.Errorf("another internal error = %v", err)
	}
}
