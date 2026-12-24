package incluster_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/internal/worker/incluster"
	"github.com/analitika-tech/mylab/internal/worker/state"
)

// The ordinal of a StatefulSet's pod is the end of its name.
func TestOrdinal(t *testing.T) {
	for name, want := range map[string]int{"mylab-worker-0": 0, "mylab-worker-12": 12} {
		if got, err := incluster.Ordinal(name); err != nil || got != want {
			t.Errorf("Ordinal(%q) = %d, %v; want %d", name, got, err, want)
		}
	}
	for _, name := range []string{"mylab-worker", "mylab-worker-", "mylab-worker-x", "mylab-worker-01", "mylab-worker-+1"} {
		if _, err := incluster.Ordinal(name); err == nil {
			t.Errorf("Ordinal(%q) has no error", name)
		}
	}
}

// The machine ID is the cluster's and the ordinal's: the same for a pod
// that's replaced, and another for another ordinal or cluster.
func TestMachineID(t *testing.T) {
	c := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: "6f1e2d3c"}})
	a, err := incluster.MachineID(t.Context(), c, 0)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := incluster.MachineID(t.Context(), c, 0)
	other, _ := incluster.MachineID(t.Context(), c, 1)
	if len(a) != 64 || strings.Trim(a, "0123456789abcdef") != "" || a != again || a == other {
		t.Errorf("the machine IDs are %s, %s and %s", a, again, other)
	}
	if _, err := incluster.MachineID(t.Context(), fake.NewClientset(), 0); err == nil {
		t.Error("a cluster without kube-system has a machine ID")
	}
}

// A pod's state Secret: empty until the worker registers, its state then,
// and only the hash of its join token once the master revoked it.
func TestStore(t *testing.T) {
	c := fake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "mylab-worker-state-1",
		Namespace: incluster.Namespace}})
	s := incluster.NewStore(c, incluster.Namespace, 1)
	if _, revoked, err := s.Load(t.Context()); !errors.Is(err, state.ErrNotFound) || revoked != "" {
		t.Fatalf("Load of an empty Secret = %q, %v", revoked, err)
	}
	st := state.State{MasterURL: "https://mylab.example.com", WorkerID: "w1", ProjectID: "p1", InCluster: true,
		Credential: secret.FromString("mlw_" + strings.Repeat("a", 43)), RegisteredAt: time.Unix(1700000000, 0).UTC()}
	hash := incluster.TokenHash([]byte("mlj_token"))
	if err := s.Save(t.Context(), st, hash); err != nil {
		t.Fatal(err)
	}
	got, revoked, err := s.Load(t.Context())
	if err != nil || got.WorkerID != "w1" || !got.InCluster || got.ServerID != "" || revoked != "" ||
		string(got.Credential.Reveal()) != string(st.Credential.Reveal()) {
		t.Errorf("Load = %+v, %q, %v", got, revoked, err)
	}

	if moved, err := s.MarkRevoked(t.Context(), "another"); err != nil || moved {
		t.Errorf("MarkRevoked of another worker = %v, %v", moved, err)
	}
	if moved, err := s.MarkRevoked(t.Context(), "w1"); err != nil || !moved {
		t.Errorf("MarkRevoked = %v, %v", moved, err)
	}
	if _, revoked, err := s.Load(t.Context()); !errors.Is(err, state.ErrNotFound) || revoked != hash {
		t.Errorf("Load once revoked = %q, %v; want the token's hash", revoked, err)
	}
	sec, _ := c.CoreV1().Secrets(incluster.Namespace).Get(t.Context(), s.Name, metav1.GetOptions{})
	if _, ok := sec.Data[incluster.StateKey]; ok || len(sec.Data) != 1 {
		t.Errorf("the revoked worker's Secret holds %v", sec.Data)
	}
}
