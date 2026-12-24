package sshkeys_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The tests in this file check the master against OpenSSH's own
// ssh-keygen, when it's installed, as it is in CI: the keys that it writes
// import, as the keys that it says they are, and it reads each stored
// private key as the key that was imported or generated, with the comment
// mylab:<ID>.

// sshKeygen returns the path of ssh-keygen, or skips the test when it isn't
// installed.
func sshKeygen(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen isn't installed")
	}
	return path
}

// runKeygen runs the ssh-keygen at path with the arguments, and returns what
// it prints, or an error with what it complained of.
func runKeygen(t *testing.T, path string, args ...string) (string, error) {
	t.Helper()
	var stderr bytes.Buffer
	// The test runs only ssh-keygen, with the arguments that it builds
	// itself.
	cmd := exec.CommandContext(t.Context(), path, args...) //nolint:gosec // G204: see above
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("ssh-keygen %s: %w: %s", strings.Join(args, " "), err, bytes.TrimSpace(stderr.Bytes()))
	}
	return string(out), nil
}

// keygen runs ssh-keygen as runKeygen does, and fails the test when it
// fails.
func keygen(t *testing.T, path string, args ...string) string {
	t.Helper()
	out, err := runKeygen(t, path, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// newKeyFile has ssh-keygen write a new private key with the comment
// laptop, of the type and in the format that args choose, such as
// "-t rsa -b 2048 -m PEM", protected by the passphrase unless it's "". It
// returns the name of the key's file, beside which ssh-keygen writes the
// public key's, with .pub after it.
func newKeyFile(t *testing.T, path, args, passphrase string) (string, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "id")
	_, err := runKeygen(t, path, append(strings.Fields(args), "-q", "-N", passphrase, "-C", "laptop", "-f", file)...)
	return file, err
}

// readFile returns the content of a file that the test had ssh-keygen
// write.
func readFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(name) //nolint:gosec // G304: a file in the test's own directory.
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// checkStored fails the test unless ssh-keygen reads the stored private key
// of k as the key whose public key, with its comment, is k.PublicKey, and
// whose fingerprint is k.Fingerprint.
func checkStored(t *testing.T, path string, s *sshkeys.Service, k sshkeys.Key) {
	t.Helper()
	pk, err := s.PrivateKey(t.Context(), k.ProjectID, k.ID)
	if err != nil {
		t.Errorf("the private key of %s: %v", k.Name, err)
		return
	}
	defer pk.Wipe()
	// ssh-keygen refuses a private key that others may read.
	file := filepath.Join(t.TempDir(), "id")
	if err := os.WriteFile(file, pk.Reveal(), 0o600); err != nil {
		t.Fatal(err)
	}
	// It prints the comment after the public key.
	if got := strings.TrimSpace(keygen(t, path, "-y", "-f", file)); got != k.PublicKey {
		t.Errorf("ssh-keygen -y reads the stored private key of %s as %q, want %q", k.Name, got, k.PublicKey)
	}
	if got := strings.Fields(keygen(t, path, "-l", "-E", "sha256", "-f", file)); len(got) < 2 ||
		got[1] != k.Fingerprint {
		t.Errorf("ssh-keygen -l reads the stored private key of %s as %q, want the fingerprint %s", k.Name, got,
			k.Fingerprint)
	}
}

// The keys that ssh-keygen writes import, in each format that it writes;
// and it reads the stored private keys, imported and generated, as the
// same keys, with the comment mylab:<ID>.
func TestSSHKeygenKeys(t *testing.T) {
	path := sshKeygen(t)
	s, w, _ := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)

	// Ed25519 keys are in OpenSSH's format alone: ssh-keygen writes them
	// so, whatever -m asks, or fails, as with LibreSSL.
	tests := []struct {
		// args choose the key's type and format, as ssh-keygen takes them.
		args    string
		keyType string
	}{
		{"-t ed25519", sshkeys.TypeEd25519},
		{"-t ecdsa -b 256", sshkeys.TypeECDSAP256},
		{"-t ecdsa -b 256 -m PEM", sshkeys.TypeECDSAP256},
		{"-t ecdsa -b 256 -m PKCS8", sshkeys.TypeECDSAP256},
		{"-t ecdsa -b 384", sshkeys.TypeECDSAP384},
		{"-t ecdsa -b 384 -m PEM", sshkeys.TypeECDSAP384},
		{"-t ecdsa -b 384 -m PKCS8", sshkeys.TypeECDSAP384},
		{"-t ecdsa -b 521", sshkeys.TypeECDSAP521},
		{"-t ecdsa -b 521 -m PEM", sshkeys.TypeECDSAP521},
		{"-t ecdsa -b 521 -m PKCS8", sshkeys.TypeECDSAP521},
		{"-t rsa -b 2048", sshkeys.TypeRSA},
		{"-t rsa -b 2048 -m PEM", sshkeys.TypeRSA},
		{"-t rsa -b 2048 -m PKCS8", sshkeys.TypeRSA},
		{"-t rsa -b 3072", sshkeys.TypeRSA},
		{"-t rsa -b 3072 -m PEM", sshkeys.TypeRSA},
		{"-t rsa -b 3072 -m PKCS8", sshkeys.TypeRSA},
	}
	for _, tt := range tests {
		t.Run(tt.args, func(t *testing.T) {
			file, err := newKeyFile(t, path, tt.args, "")
			if err != nil {
				t.Fatal(err)
			}
			k, err := s.Create(ctx, p, sshkeys.NewKey{Name: tt.args, PrivateKey: secret.New(readFile(t, file))})
			if err != nil {
				t.Fatal(err)
			}
			// The public key, as ssh-keygen wrote it, is the type, the key,
			// and the comment laptop, which the master replaces.
			pub := strings.Fields(string(readFile(t, file+".pub")))
			if len(pub) != 3 {
				t.Fatalf("ssh-keygen wrote the public key %q", pub)
			}
			fingerprint := strings.Fields(keygen(t, path, "-l", "-E", "sha256", "-f", file+".pub"))
			if len(fingerprint) < 2 {
				t.Fatalf("ssh-keygen -l printed %q", fingerprint)
			}
			want := pub[0] + " " + pub[1] + " mylab:" + k.ID
			if k.Type != tt.keyType || k.PublicKey != want || k.Fingerprint != fingerprint[1] {
				t.Errorf("the key's type, public key and fingerprint are %s, %q and %s; want %s, %q and %s",
					k.Type, k.PublicKey, k.Fingerprint, tt.keyType, want, fingerprint[1])
			}
			checkStored(t, path, s, k)
		})
	}
	checkStored(t, path, s, generate(t, s, owner, p, "generated"))
}

// The keys that ssh-keygen writes that the master doesn't accept are
// refused, with the reason.
func TestSSHKeygenRefusals(t *testing.T) {
	path := sshKeygen(t)
	s, w, _ := newService(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	const (
		unsupported = "ssh_key_unsupported"
		protected   = "ssh_key_passphrase_protected"
		passphrase  = "secret-pass"
	)

	tests := []struct {
		args, passphrase string
		code             string
		// message is what the error says of body.private_key.
		message string
		// optional is a type that ssh-keygen may not write: OpenSSH 10
		// dropped DSA. The case is skipped when it doesn't.
		optional bool
	}{
		{"-t ed25519", passphrase, protected, "is protected by a passphrase", false},
		{"-t ecdsa -b 256", passphrase, protected, "is protected by a passphrase", false},
		{"-t ecdsa -b 384 -m PEM", passphrase, protected, "is protected by a passphrase", false},
		{"-t ecdsa -b 521 -m PKCS8", passphrase, protected, "is protected by a passphrase", false},
		{"-t rsa -b 2048", passphrase, protected, "is protected by a passphrase", false},
		{"-t rsa -b 2048 -m PEM", passphrase, protected, "is protected by a passphrase", false},
		{"-t rsa -b 2048 -m PKCS8", passphrase, protected, "is protected by a passphrase", false},
		{"-t rsa -b 1024", "", unsupported, "is of the unsupported type 1024-bit RSA", false},
		{"-t rsa -b 1024 -m PEM", "", unsupported, "is of the unsupported type 1024-bit RSA", false},
		{"-t rsa -b 1024 -m PKCS8", "", unsupported, "is of the unsupported type 1024-bit RSA", false},
		// OpenSSH's format leaves the public key in the clear, and so the
		// key's type; PEM encrypts it with the rest.
		{"-t rsa -b 1024", passphrase, unsupported, "is of the unsupported type 1024-bit RSA", false},
		{"-t rsa -b 1024 -m PEM", passphrase, protected, "is protected by a passphrase", false},
		{"-t dsa", "", unsupported, "is of the unsupported type DSA (ssh-dss)", true},
		{"-t dsa -m PEM", "", unsupported, "is of the unsupported type DSA", true},
		{"-t dsa -m PKCS8", "", unsupported, "is of the unsupported type DSA", true},
		{"-t dsa", passphrase, unsupported, "is of the unsupported type DSA (ssh-dss)", true},
	}
	for _, tt := range tests {
		name := tt.args
		if tt.passphrase != "" {
			name += " -N " + tt.passphrase
		}
		t.Run(name, func(t *testing.T) {
			file, err := newKeyFile(t, path, tt.args, tt.passphrase)
			if err != nil && tt.optional {
				t.Skipf("ssh-keygen doesn't write the key: %v", err)
			}
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Create(ctx, p, sshkeys.NewKey{Name: "refused", PrivateKey: secret.New(readFile(t, file))})
			checkError(t, name, err, apperr.Validation, tt.code, "body.private_key: "+tt.message)
		})
	}

	// The public key's file, imported by mistake.
	file, err := newKeyFile(t, path, "-t ed25519", "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Create(ctx, p, sshkeys.NewKey{Name: "refused", PrivateKey: secret.New(readFile(t, file+".pub"))})
	checkError(t, "the .pub file", err, apperr.Validation, "ssh_key_invalid",
		"body.private_key: is a public key: import the private key, such as ~/.ssh/id_ed25519 rather than "+
			"~/.ssh/id_ed25519.pub")

	if list, err := s.List(ctx, p, "", 10); err != nil || len(list) != 0 {
		t.Errorf("the refused imports left the keys %+v, %v", list, err)
	}
	checkEvents(t, w, p)
}
