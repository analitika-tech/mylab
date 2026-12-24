package state_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/platform/secret"
	"github.com/analitika-tech/myLab/internal/worker/state"
)

const credential = "mlw_credentialcredentialcredentialcredentialcredent12" //nolint:gosec // G101: made up.

// dir returns a state directory, 0700, as systemd makes it.
func dir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.Chmod(d, 0o700); err != nil { //nolint:gosec // G302: a directory needs its x bit.
		t.Fatal(err)
	}
	return d
}

func sample(id string) state.State {
	return state.State{
		MasterURL: "https://mylab.example.com", WorkerID: id, ProjectID: "p", ServerID: "s",
		Credential: secret.FromString(credential), RegisteredAt: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC),
	}
}

func TestSaveLoad(t *testing.T) {
	d := dir(t)
	if _, err := state.Load(d); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("Load of an empty directory = %v, want ErrNotFound", err)
	}
	if err := state.Save(d, sample("w1")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(state.Path(d))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state.json is %v, %v; want 0600", fi.Mode(), err)
	}
	got, err := state.Load(d)
	if err != nil || got.WorkerID != "w1" || string(got.Credential.Reveal()) != credential ||
		!got.RegisteredAt.Equal(sample("w1").RegisteredAt) {
		t.Fatalf("Load = %+v, %v", got, err)
	}
	// The credential never prints, logs or serializes.
	for _, s := range []string{fmt.Sprint(got), fmt.Sprintf("%+v", got), fmt.Sprintf("%#v", got)} {
		if strings.Contains(s, credential) {
			t.Errorf("the state prints its credential: %s", s)
		}
	}
	// Saving again replaces the file, and leaves no temporary file.
	if err := state.Save(d, sample("w2")); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(d); len(entries) != 1 {
		t.Errorf("the directory holds %d files, want 1", len(entries))
	}
	if got, _ := state.Load(d); got.WorkerID != "w2" {
		t.Errorf("the state is %s's, want w2's", got.WorkerID)
	}
}

// Load refuses a file that others may read, naming it, as well as a
// symbolic link and an invalid state.
func TestLoadRefuses(t *testing.T) {
	// chmod returns a setup that gives the state file the mode.
	chmod := func(mode os.FileMode) func(string) {
		return func(d string) { _ = os.Chmod(state.Path(d), mode) }
	}
	for name, setup := range map[string]func(d string){
		"mode 0644": chmod(0o644),
		"mode 0640": chmod(0o640),
		"mode 0601": chmod(0o601),
		"a symbolic link": func(d string) {
			_ = os.Rename(state.Path(d), filepath.Join(d, "real.json"))
			_ = os.Symlink(filepath.Join(d, "real.json"), state.Path(d))
		},
		"not JSON":       func(d string) { _ = os.WriteFile(state.Path(d), []byte("{"), 0o600) },
		"unknown fields": func(d string) { _ = os.WriteFile(state.Path(d), []byte(`{"token":"x"}`), 0o600) },
		"no credential": func(d string) {
			_ = os.WriteFile(state.Path(d), []byte(`{"master_url":"https://m","worker_id":"w","project_id":"p",`+
				`"server_id":"s","credential":"","registered_at":"2026-12-08T10:00:00Z"}`), 0o600)
		},
		"http without allow_insecure": func(d string) {
			_ = os.WriteFile(state.Path(d), []byte(`{"master_url":"http://m","worker_id":"w","project_id":"p",`+
				`"server_id":"s","credential":"`+credential+`","registered_at":"2026-12-08T10:00:00Z"}`), 0o600)
		},
	} {
		d := dir(t)
		if err := state.Save(d, sample("w1")); err != nil {
			t.Fatal(err)
		}
		setup(d)
		_, err := state.Load(d)
		if err == nil || errors.Is(err, state.ErrNotFound) {
			t.Errorf("%s: Load = %v, want an error", name, err)
			continue
		}
		if !strings.Contains(err.Error(), state.Path(d)) {
			t.Errorf("%s: the error doesn't name the file: %v", name, err)
		}
		if strings.Contains(err.Error(), credential) {
			t.Errorf("%s: the error holds the credential: %v", name, err)
		}
	}
}

func TestCheckDir(t *testing.T) {
	d := dir(t)
	if err := state.CheckDir(d); err != nil {
		t.Errorf("CheckDir(0700) = %v", err)
	}
	_ = os.Chmod(d, 0o750) //nolint:gosec // G302: the test needs a lax directory.
	if err := state.CheckDir(d); err == nil || !strings.Contains(err.Error(), "0750") {
		t.Errorf("CheckDir(0750) = %v", err)
	}
	if err := state.CheckDir(filepath.Join(d, "missing")); err == nil {
		t.Error("CheckDir of a missing directory succeeded")
	}
	f := filepath.Join(d, "file")
	_ = os.WriteFile(f, nil, 0o600)
	if err := state.CheckDir(f); err == nil {
		t.Error("CheckDir of a file succeeded")
	}
}

func TestCheckMasterURL(t *testing.T) {
	for raw, insecure := range map[string]bool{"https://m": false, "https://m:8443/base": false, "http://master:8080": true} {
		if err := state.CheckMasterURL(raw, insecure); err != nil {
			t.Errorf("CheckMasterURL(%q, %v) = %v", raw, insecure, err)
		}
	}
	for _, raw := range []string{"http://m", "ws://m", "m", "/api", "https://u:p@m", "https://m?x=1", "https://m#f", "ftp://m"} {
		if err := state.CheckMasterURL(raw, false); err == nil {
			t.Errorf("CheckMasterURL(%q) succeeded", raw)
		}
	}
}

// MarkRevoked moves only the state of the revoked worker.
func TestMarkRevoked(t *testing.T) {
	d := dir(t)
	if moved, err := state.MarkRevoked(d, "w1"); moved || err != nil {
		t.Errorf("MarkRevoked without a state = %v, %v", moved, err)
	}
	if err := state.Save(d, sample("w2")); err != nil {
		t.Fatal(err)
	}
	if moved, err := state.MarkRevoked(d, "w1"); moved || err != nil {
		t.Errorf("MarkRevoked of w1, with w2's state = %v, %v", moved, err)
	}
	if moved, err := state.MarkRevoked(d, "w2"); !moved || err != nil {
		t.Errorf("MarkRevoked of w2 = %v, %v", moved, err)
	}
	if _, err := state.Load(d); !errors.Is(err, state.ErrNotFound) {
		t.Errorf("after MarkRevoked, Load = %v, want ErrNotFound", err)
	}
	if fi, err := os.Stat(filepath.Join(d, state.RevokedName)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("state.json.revoked is %v, %v", fi, err)
	}
}
