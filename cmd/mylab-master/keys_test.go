package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// newKEK returns a random KEK, and its base64.
func newKEK(t *testing.T) (secret.Value, string) {
	t.Helper()
	b := make([]byte, encryption.KeyLen)
	_, _ = rand.Read(b)
	return secret.New(b), base64.StdEncoding.EncodeToString(b)
}

// runCommand runs mylab-master with args and the variables in vars, and an
// empty stdin, and returns its exit code and output.
func runCommand(t *testing.T, vars map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return runCommandWithInput(t, vars, "", args...)
}

// runCommandWithInput is runCommand with input on stdin.
func runCommandWithInput(t *testing.T, vars map[string]string, input string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	env := environment{stdin: strings.NewReader(input), stdout: &out, stderr: &errOut, lookup: func(name string) (string, bool) {
		v, ok := vars[name]
		return v, ok
	}}
	code = run(t.Context(), args, env)
	return code, out.String(), errOut.String()
}

func TestKeysRotate(t *testing.T) {
	dir := t.TempDir()
	kek1, kek1Base64 := newKEK(t)
	_, kek2Base64 := newKEK(t)
	_, kek3Base64 := newKEK(t)
	kek1File := filepath.Join(t.TempDir(), "kek1")
	if err := os.WriteFile(kek1File, []byte(kek1Base64+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The database, whose platform DEK KEK1 wraps.
	db, err := store.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	keyring, err := encryption.New(db, slog.New(slog.DiscardHandler), kek1, nil)
	if err == nil {
		err = keyring.Init(t.Context())
	}
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}

	vars := map[string]string{
		"MYLAB_ENV":                "development",
		"MYLAB_DATA_DIR":           dir,
		"MYLAB_KEK":                kek2Base64,
		"MYLAB_KEK_PREVIOUS_FILES": kek1File,
	}
	code, stdout, stderr := runCommand(t, vars, "keys", "rotate")
	if code != exitOK || stdout != "DEKs re-wrapped under the current KEK: 1\nDEKs it already wrapped: 0\n" {
		t.Fatalf("keys rotate = %d, %q; stderr: %s", code, stdout, stderr)
	}
	// Running it twice is a no-op.
	code, stdout, stderr = runCommand(t, vars, "keys", "rotate")
	if code != exitOK || stdout != "DEKs re-wrapped under the current KEK: 0\nDEKs it already wrapped: 1\n" {
		t.Fatalf("keys rotate again = %d, %q; stderr: %s", code, stdout, stderr)
	}

	// Without the KEK that wraps the DEKs, it fails, naming that KEK.
	vars["MYLAB_KEK"] = kek3Base64
	delete(vars, "MYLAB_KEK_PREVIOUS_FILES")
	code, _, stderr = runCommand(t, vars, "keys", "rotate")
	if code != exitError || !strings.Contains(stderr, "KEKs that aren't loaded") {
		t.Fatalf("keys rotate without the KEK = %d; stderr: %s", code, stderr)
	}

	// A KEK of the wrong length is a configuration error.
	vars["MYLAB_KEK"] = base64.StdEncoding.EncodeToString(make([]byte, 16))
	code, _, stderr = runCommand(t, vars, "keys", "rotate")
	if code != exitUsage || !strings.Contains(stderr, "MYLAB_KEK: the value is the base64 of 16 bytes, not 32") {
		t.Fatalf("keys rotate with a short KEK = %d; stderr: %s", code, stderr)
	}
}

// serve exits with 2 for a KEK of the wrong length, or a world-readable KEK
// file in production.
func TestServeKEK(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: a directory needs its x bit.
		t.Fatal(err)
	}
	_, kek := newKEK(t)
	laxFile := filepath.Join(t.TempDir(), "kek")
	if err := os.WriteFile(laxFile, []byte(kek), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(laxFile, 0o644); err != nil { //nolint:gosec // G302: the test needs a world-readable file.
		t.Fatal(err)
	}
	vars := map[string]string{
		"MYLAB_PUBLIC_URL":       "https://mylab.example.com",
		"MYLAB_TLS_BEHIND_PROXY": "true",
		"MYLAB_DATA_DIR":         dir,
	}
	for _, tt := range []struct {
		name, value, want string
	}{
		{"MYLAB_KEK", base64.StdEncoding.EncodeToString(make([]byte, 31)), "MYLAB_KEK: the value is the base64 of 31 bytes, not 32"},
		{"MYLAB_KEK_FILE", laxFile, "MYLAB_KEK_FILE: " + laxFile + " has mode 0644"},
	} {
		vars[tt.name] = tt.value
		code, _, stderr := runCommand(t, vars, "serve")
		if code != exitUsage || !strings.Contains(stderr, tt.want) {
			t.Errorf("serve with %s = %d, want %d; stderr: %s", tt.name, code, exitUsage, stderr)
		}
		delete(vars, tt.name)
	}
}
