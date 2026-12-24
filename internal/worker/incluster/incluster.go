// Package incluster runs the worker inside a connected Kubernetes cluster
// (K8S-11, DESIGN P39), as labctl cluster connect deploys it: a pod of the
// StatefulSet mylab-worker, in mylab-system. Its identity is the cluster's
// and its ordinal's, and its state a Secret of its own, which only its
// ServiceAccount may get and update, by name.
package incluster

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/analitika-tech/myLab/internal/kubeconnect"
	"github.com/analitika-tech/myLab/internal/worker/state"
)

// The names that labctl cluster connect gives (package kubeconnect).
const (
	Namespace             = kubeconnect.Namespace
	StatefulSet           = kubeconnect.StatefulSet
	StateSecretPrefix     = kubeconnect.StateSecretPrefix
	JoinSecret            = kubeconnect.JoinSecret
	JoinTokenKey          = kubeconnect.JoinTokenKey
	JoinTokenIDAnnotation = kubeconnect.JoinTokenIDAnnotation
)

// The keys of a state Secret.
const (
	// StateKey holds the state, as a state file does.
	StateKey = "state.json"
	// TokenHashKey holds the SHA-256 of the join token that registered the
	// worker, and RevokedKey that of the join token whose worker the master
	// revoked: the pod registers again only with another token.
	TokenHashKey = "join_token_sha256" //nolint:gosec // G101: a key's name, not a credential.
	RevokedKey   = "revoked_join_token_sha256"
)

// Ordinal returns the ordinal of a StatefulSet's pod, from its name,
// mylab-worker-<ordinal>.
func Ordinal(podName string) (int, error) {
	i := strings.LastIndexByte(podName, '-')
	if i < 0 {
		return 0, fmt.Errorf("the pod %q isn't a StatefulSet's: its name doesn't end with -<ordinal>", podName)
	}
	n, err := strconv.Atoi(podName[i+1:])
	if err != nil || n < 0 || strconv.Itoa(n) != podName[i+1:] {
		return 0, fmt.Errorf("the pod %q isn't a StatefulSet's: its name doesn't end with -<ordinal>", podName)
	}
	return n, nil
}

// MachineID returns the worker's machine ID: the SHA-256, in lower-case
// hex, of the cluster's kube-system namespace's UID and the pod's ordinal,
// as "<uid>/<ordinal>". A pod that's replaced keeps it, and the pods of two
// clusters never share it, so that a cluster's pod is one active worker's,
// of one project.
func MachineID(ctx context.Context, c kubernetes.Interface, ordinal int) (string, error) {
	ns, err := c.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("can't read the kube-system namespace, whose UID names the cluster: %w", err)
	}
	if ns.UID == "" {
		return "", errors.New("the kube-system namespace has no UID")
	}
	sum := sha256.Sum256([]byte(string(ns.UID) + "/" + strconv.Itoa(ordinal)))
	return hex.EncodeToString(sum[:]), nil
}

// TokenHash returns the SHA-256 of a join token, in lower-case hex, which
// a state Secret keeps in its place.
func TokenHash(tok []byte) string {
	sum := sha256.Sum256(tok)
	return hex.EncodeToString(sum[:])
}

// Store is a pod's state Secret.
type Store struct {
	secrets corev1client.SecretInterface
	// Name is the Secret's.
	Name string
}

// NewStore returns the store of the pod with the ordinal, in the
// namespace.
func NewStore(c kubernetes.Interface, namespace string, ordinal int) *Store {
	return &Store{secrets: c.CoreV1().Secrets(namespace), Name: StateSecretPrefix + strconv.Itoa(ordinal)}
}

// Load returns the pod's state, or state.ErrNotFound without one, and the
// hash of the join token whose worker the master revoked, or "".
func (s *Store) Load(ctx context.Context) (state.State, string, error) {
	sec, err := s.secrets.Get(ctx, s.Name, metav1.GetOptions{})
	if err != nil {
		return state.State{}, "", fmt.Errorf("can't read the state Secret %s: %w", s.Name, err)
	}
	revoked := string(sec.Data[RevokedKey])
	raw, ok := sec.Data[StateKey]
	if !ok || len(raw) == 0 {
		return state.State{}, revoked, state.ErrNotFound
	}
	defer clear(raw)
	st, err := state.Decode(raw)
	if err != nil {
		return state.State{}, revoked, fmt.Errorf("the state Secret %s: %w", s.Name, err)
	}
	if !st.InCluster {
		return state.State{}, revoked, fmt.Errorf("the state Secret %s holds a host's worker", s.Name)
	}
	return st, revoked, nil
}

// Save stores the state of the worker that the join token with the hash
// registered, and forgets any revocation.
func (s *Store) Save(ctx context.Context, st state.State, tokenHash string) error {
	b, err := state.Encode(st)
	if err != nil {
		return err
	}
	defer clear(b)
	sec, err := s.secrets.Get(ctx, s.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("can't read the state Secret %s: %w", s.Name, err)
	}
	sec.Data = map[string][]byte{StateKey: b, TokenHashKey: []byte(tokenHash)}
	if _, err := s.secrets.Update(ctx, sec, metav1.UpdateOptions{FieldManager: "mylab-worker"}); err != nil {
		return fmt.Errorf("can't write the state Secret %s: %w", s.Name, err)
	}
	return nil
}

// MarkRevoked forgets the state of the worker with the ID, which the master
// revoked, and keeps the hash of the join token that registered it: the
// pod registers again only with another one, as the next labctl cluster
// connect mints. A Secret that holds another worker's state stays. It
// reports whether it forgot the state.
func (s *Store) MarkRevoked(ctx context.Context, workerID string) (bool, error) {
	sec, err := s.secrets.Get(ctx, s.Name, metav1.GetOptions{})
	if err != nil {
		return false, fmt.Errorf("can't read the state Secret %s: %w", s.Name, err)
	}
	raw := sec.Data[StateKey]
	defer clear(raw)
	st, err := state.Decode(raw)
	if err != nil || st.WorkerID != workerID {
		return false, nil //nolint:nilerr // Not the revoked worker's state: not ours to forget.
	}
	st.Credential.Wipe()
	sec.Data = map[string][]byte{RevokedKey: sec.Data[TokenHashKey]}
	if _, err := s.secrets.Update(ctx, sec, metav1.UpdateOptions{FieldManager: "mylab-worker"}); err != nil {
		return false, fmt.Errorf("can't write the state Secret %s: %w", s.Name, err)
	}
	return true, nil
}
