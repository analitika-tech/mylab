package runner

import (
	"bytes"
	"crypto/ed25519"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The IDs of the tests' jobs.
const (
	testRunID     = "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8d"
	testProjectID = "019ae182-3c00-7a1b-8c2d-000000000001"
	testKeyID     = "019ae182-3c00-7a1b-8c2d-0000000000a1"
	testKeyID2    = "019ae182-3c00-7a1b-8c2d-0000000000a2"
)

// testHostKey returns a host key in known_hosts form, made from seed, so
// that the same seed makes the same key.
func testHostKey(t *testing.T, seed byte) string {
	t.Helper()
	pub, err := ssh.NewPublicKey(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seed}, ed25519.SeedSize)).Public())
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(string(ssh.MarshalAuthorizedKey(pub)), "\n")
}

// testTarget returns a valid server, a manager, named name, which signs in
// with the SSH key keyID.
func testTarget(t *testing.T, id, name, address, keyID string, seed byte) servers.Target {
	t.Helper()
	return servers.Target{
		ID:          id,
		Name:        name,
		ClusterRole: servers.ClusterRoleManager,
		Connection:  servers.Connection{Address: address, Port: 22, SSHUser: "deploy", SSHKeyID: keyID},
		HostKey:     servers.HostKey{Type: "ssh-ed25519", PublicKey: testHostKey(t, seed)},
	}
}

// testJob returns a valid job of testRunID with one server, whose playbook
// is playbook.
func testJob(t *testing.T, playbook string) Job {
	t.Helper()
	return Job{
		RunID:     testRunID,
		ProjectID: testProjectID,
		Mode:      ModeRun,
		Playbook:  playbook,
		Targets:   []servers.Target{testTarget(t, "019ae182-3c00-7a1b-8c2d-0000000000b1", "web-1", "192.0.2.10", testKeyID, 1)},
		Keys:      map[string]secret.Value{testKeyID: secret.FromString("private key 1\n")},
	}
}
