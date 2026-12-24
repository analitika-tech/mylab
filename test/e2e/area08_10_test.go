//go:build e2e

package e2e

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// areaSSHKeys: SSH keys, generated and imported, whose private keys never
// show.
func areaSSHKeys(t *testing.T, s *suite) {
	maintainer := s.user(t, "maintainer")
	maintainerB := s.user(t, "maintainer-b")
	viewer := s.user(t, "viewer")

	k := s.labObj(t, maintainer, "ssh-key", "create", "e2e", "--generate", "--description", "The key of e2e's servers")
	mustEqual(t, "ssh-key create --generate: the type", k.str("key_type"), "ssh-ed25519")
	s.setID("ssh-key", "e2e", k.str("id"))
	k = s.labObj(t, maintainerB, "ssh-key", "create", "e2e-b", "--generate", "--description", "The key of e2e-b's server")
	s.setID("ssh-key", "e2e-b", k.str("id"))

	// A key that the suite made, imported from stdin.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "imported by the end-to-end suite")
	if err != nil {
		t.Fatal(err)
	}
	privPEM := pem.EncodeToMemory(block)
	s.secret("the imported SSH key's private key", strings.TrimSpace(string(privPEM)))
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	k = s.run(t, call{user: maintainer, args: []string{"ssh-key", "create", "imported", "--private-key-file", "-", "-o", "json"}, stdin: privPEM}).obj(t)
	mustEqual(t, "the imported key's fingerprint", k.str("fingerprint"), ssh.FingerprintSHA256(sshPub))

	// list and get show the public key and the fingerprint, never the
	// private key.
	list := s.labObj(t, maintainer, "ssh-key", "list").items()
	mustEqual(t, "ssh-key list", strings.Join(names(list, "name"), " "), "e2e imported")
	for _, it := range list {
		if it.get("private_key") != nil || it.str("fingerprint") == "" {
			t.Fatalf("ssh-key list: %v", it)
		}
	}
	got := s.labObj(t, maintainer, "ssh-key", "get", "imported")
	mustEqual(t, "ssh-key get: the public key", strings.Fields(got.str("public_key"))[1], strings.Fields(string(ssh.MarshalAuthorizedKey(sshPub)))[1])
	if got.get("private_key") != nil {
		t.Fatal("ssh-key get shows a private key")
	}
	table := s.lab(t, maintainer, "ssh-key", "get", "imported")
	mustContain(t, "ssh-key get's table", table, ssh.FingerprintSHA256(sshPub))

	got = s.labObj(t, maintainer, "ssh-key", "update", "imported", "--name", "imported-renamed")
	mustEqual(t, "ssh-key update", got.str("name"), "imported-renamed")

	// The refusal: the viewer reads keys, and can't make one.
	s.labRefused(t, viewer, "permission_denied", "ssh-key", "create", "the-viewers", "--generate")

	// The unused key goes: area 9 refuses the one that servers use.
	mustEqual(t, "ssh-key delete", s.lab(t, maintainer, "ssh-key", "delete", "imported-renamed"), "SSH key deleted.\n")
	s.labRefused(t, maintainer, "ssh_key_not_found", "ssh-key", "get", got.str("id"))
}

// hostKeyFingerprint returns the SHA-256 fingerprint of vm-N's Ed25519
// host key, as ssh-keyscan sees it from vm-1.
func (s *suite) hostKeyFingerprint(t *testing.T, n int) string {
	t.Helper()
	out := s.vm(t, 1, "sh", "-c", fmt.Sprintf("ssh-keyscan -t ed25519 %s 2>/dev/null | ssh-keygen -lf -", s.vmAddress(t, n)))
	f := strings.Fields(out)
	if len(f) < 2 || !strings.HasPrefix(f[1], "SHA256:") {
		t.Fatalf("ssh-keyscan of vm-%d: %q", n, out)
	}
	return f[1]
}

// authorize adds a project's public key to root's authorized keys on vm-N.
func (s *suite) authorize(t *testing.T, n int, publicKey string) {
	t.Helper()
	s.shIn(t, fmt.Sprintf("vm-%d", n), []byte(publicKey+"\n"), "sh", "-c", "cat >> /root/.ssh/authorized_keys")
}

// areaServers: the VMs as servers, their host keys, and a host key that
// changes.
func areaServers(t *testing.T, s *suite) {
	maintainer := s.user(t, "maintainer")
	maintainerB := s.user(t, "maintainer-b")
	viewer := s.user(t, "viewer")

	// As alab's add-server.sh does on a real VM: the project's key for root,
	// and the suite's CA in the trust store, which the worker's connection
	// to https://mylab.test needs.
	keyE2E := s.labObj(t, maintainer, "ssh-key", "get", "e2e").str("public_key")
	keyB := s.labObj(t, maintainerB, "ssh-key", "get", "e2e-b").str("public_key")
	ca, err := os.ReadFile(filepath.Join(s.cfg.work, "secrets", "ca.crt"))
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 4; n++ {
		key := keyE2E
		if n == 4 {
			key = keyB
		}
		s.authorize(t, n, key)
		s.shIn(t, fmt.Sprintf("vm-%d", n), ca, "sh", "-c",
			"cat > /usr/local/share/ca-certificates/mylab-e2e.crt && update-ca-certificates >/dev/null")
	}

	// Each probe sees the host key that ssh-keyscan does.
	for n := 1; n <= 4; n++ {
		u, key := maintainer, "e2e"
		if n == 4 {
			u, key = maintainerB, "e2e-b"
		}
		p := s.labObj(t, u, "server", "probe", s.vmAddress(t, n), "--ssh-user", "root", "--ssh-key", key)
		mustEqual(t, fmt.Sprintf("server probe of vm-%d", n), p.str("ok"), "true")
		mustEqual(t, fmt.Sprintf("vm-%d's hostname", n), p.str("hostname"), fmt.Sprintf("vm-%d", n))
		mustEqual(t, fmt.Sprintf("vm-%d's host key", n), p.str("host_key.fingerprint"), s.hostKeyFingerprint(t, n))
	}

	for n := 1; n <= 3; n++ {
		args := []string{"server", "create", fmt.Sprintf("vm-%d", n), "--address", s.vmAddress(t, n), "--ssh-user", "root", "--ssh-key", "e2e"}
		if n == 1 {
			args = append(args, "--cluster-role", "manager")
		} else {
			args = append(args, "--expected-host-key-fingerprint", s.hostKeyFingerprint(t, n))
		}
		srv := s.labObj(t, maintainer, args...)
		mustEqual(t, fmt.Sprintf("vm-%d's pinned host key", n), srv.str("host_key.fingerprint"), s.hostKeyFingerprint(t, n))
		s.setID("server", fmt.Sprintf("vm-%d", n), srv.str("id"))
	}
	srv := s.labObj(t, maintainerB, "server", "create", "vm-4", "--address", s.vmAddress(t, 4), "--ssh-user", "root", "--ssh-key", "e2e-b")
	s.setID("server", "vm-4", srv.str("id"))

	list := s.labObj(t, maintainer, "server", "list").items()
	mustEqual(t, "server list", strings.Join(names(list, "name"), " "), "vm-1 vm-2 vm-3")
	mustEqual(t, "vm-1's role", find(list, "name", "vm-1").str("cluster_role"), "manager")
	mustEqual(t, "vm-2's role", find(list, "name", "vm-2").str("cluster_role"), "worker")
	got := s.labObj(t, maintainer, "server", "get", "vm-2")
	mustEqual(t, "server get", got.str("address"), s.vmAddress(t, 2))
	got = s.labObj(t, maintainer, "server", "update", "vm-1", "--description", "The manager")
	mustEqual(t, "server update", got.str("description"), "The manager")
	p := s.labObj(t, maintainer, "server", "ping", "vm-1")
	mustEqual(t, "server ping", p.str("ok"), "true")

	// The key that servers use stays.
	s.labRefused(t, maintainer, "ssh_key_in_use", "ssh-key", "delete", "e2e")

	// vm-4 gets new host keys: a ping reports the pending one, which
	// accepting pins.
	old := s.hostKeyFingerprint(t, 4)
	s.vm(t, 4, "sh", "-c", "rm -f /etc/ssh/ssh_host_* && ssh-keygen -A >/dev/null && systemctl restart ssh")
	next := s.hostKeyFingerprint(t, 4)
	if next == old {
		t.Fatal("vm-4's host key didn't change")
	}
	p = s.labObj(t, maintainerB, "server", "ping", "vm-4")
	mustEqual(t, "the ping of a changed host key", p.str("ok"), "false")
	mustEqual(t, "the ping's error", p.str("error.code"), "host_key_changed")
	got = s.labObj(t, maintainerB, "server", "get", "vm-4")
	mustEqual(t, "vm-4's pending host key", got.str("pending_host_key.fingerprint"), next)
	s.labRefused(t, maintainerB, "fingerprint_mismatch", "server", "accept-host-key", "vm-4", "--fingerprint", old)
	got = s.labObj(t, maintainerB, "server", "accept-host-key", "vm-4", "--fingerprint", next)
	mustEqual(t, "vm-4's pinned host key", got.str("host_key.fingerprint"), next)
	mustEqual(t, "the ping after accepting", s.labObj(t, maintainerB, "server", "ping", "vm-4").str("ok"), "true")

	// vm-4 is e2e-b's: e2e may not have it too, even with a key that it
	// accepts.
	s.authorize(t, 4, keyE2E)
	s.labRefused(t, maintainer, "host_already_registered", "server", "create", "vm-4", "--address", s.vmAddress(t, 4),
		"--ssh-user", "root", "--ssh-key", "e2e")

	// The refusal: the viewer reads servers, and can't add one.
	s.labRefused(t, viewer, "permission_denied", "server", "create", "vm-5", "--address", s.vmAddress(t, 4), "--ssh-user", "root", "--ssh-key", "e2e")
}

// areaRegistries: the project's registries, whose passwords never show.
func areaRegistries(t *testing.T, s *suite) {
	maintainer := s.user(t, "maintainer")
	viewer := s.user(t, "viewer")
	password, err := os.ReadFile(filepath.Join(s.cfg.work, "secrets", "registry-password"))
	if err != nil {
		t.Fatal(err)
	}
	pw := strings.TrimSpace(string(password))
	s.secret("the registry's password", pw)
	const url = "http://registry:5000"

	bad := s.run(t, call{user: maintainer, args: []string{"registry", "test-credentials", url, "--username", "lab", "--password-file", "-", "-o", "json"},
		stdin: []byte("not " + pw + "\n")}).obj(t)
	mustEqual(t, "a test with the wrong password", bad.str("ok"), "false")
	mustEqual(t, "its code", bad.str("code"), "auth_failed")
	good := s.run(t, call{user: maintainer, args: []string{"registry", "test-credentials", url, "--username", "lab", "--password-file", "-", "-o", "json"},
		stdin: []byte(pw + "\n")}).obj(t)
	mustEqual(t, "a test with the right password", good.str("ok"), "true")

	r := s.run(t, call{user: maintainer, args: []string{"registry", "create", "lab", "--url", url, "--username", "lab", "--password-file", "-",
		"--description", "The lab's registry", "-o", "json"}, stdin: []byte(pw + "\n")}).obj(t)
	s.setID("registry", "lab", r.str("id"))
	mustEqual(t, "registry create: a password", r.str("has_password"), "true")
	list := s.labObj(t, maintainer, "registry", "list").items()
	mustEqual(t, "registry list", strings.Join(names(list, "name"), " "), "lab")
	got := s.labObj(t, maintainer, "registry", "get", "lab")
	if got.get("password") != nil {
		t.Fatal("registry get shows a password")
	}
	got = s.labObj(t, maintainer, "registry", "update", "lab", "--description", "The suite's registry")
	mustEqual(t, "registry update", got.str("description"), "The suite's registry")
	test := s.labObj(t, maintainer, "registry", "test", "lab")
	mustEqual(t, "registry test", test.str("ok"), "true")

	// A second registry, for another host.
	other := s.run(t, call{user: maintainer, args: []string{"registry", "create", "other", "--url", "https://other.example.test",
		"--username", "nobody", "--password-file", "-", "-o", "json"}, stdin: []byte("not a secret: nothing answers there\n")}).obj(t)
	s.run(t, call{user: maintainer, args: []string{"registry", "create", "lab-again", "--url", url, "--username", "lab", "--password-file", "-"},
		stdin: []byte(pw + "\n"), want: 3, code: "registry_host_taken"})
	mustEqual(t, "registry delete", s.lab(t, maintainer, "registry", "delete", "other"), "Registry deleted.\n")
	s.labRefused(t, maintainer, "registry_not_found", "registry", "get", other.str("id"))

	// The refusal: the viewer reads registries, and can't add one.
	s.run(t, call{user: viewer, args: []string{"registry", "create", "viewers", "--url", "https://viewers.example.test", "--username", "v",
		"--password-file", "-"}, stdin: []byte("not a secret\n"), want: 3, code: "permission_denied"})
}
