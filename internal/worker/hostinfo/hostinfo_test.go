package hostinfo_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/worker/hostinfo"
)

func TestHostKeys(t *testing.T) {
	d := t.TempDir()
	if _, err := hostinfo.HostKeys(d); err == nil {
		t.Error("HostKeys of a directory without keys succeeded")
	}
	var want []string
	for i := range 20 {
		line := fmt.Sprintf("ssh-ed25519 AAAA%02d root@host", i)
		name := fmt.Sprintf("ssh_host_k%02d_key.pub", i)
		if err := os.WriteFile(filepath.Join(d, name), []byte(line+"\r\nsecond line\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if i < hostinfo.MaxHostKeys {
			want = append(want, line)
		}
	}
	// Neither private keys nor other files.
	_ = os.WriteFile(filepath.Join(d, "ssh_host_k00_key"), []byte("PRIVATE"), 0o600)
	_ = os.WriteFile(filepath.Join(d, "sshd_config"), []byte("Port 22"), 0o600)
	got, err := hostinfo.HostKeys(d)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("HostKeys = %q, %v; want %q", got, err, want)
	}
}

// The engine ID comes from Docker's GET /info, and Docker's silence is no
// error of Collect's.
func TestEngineID(t *testing.T) {
	// A Unix socket's path is short: a temporary directory of its own.
	d, err := os.MkdirTemp("", "dk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	sock := filepath.Join(d, "docker.sock")
	if len(sock) > 100 {
		t.Skipf("the socket's path is too long: %s", sock)
	}
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/info" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"ID":"671d8e56-31e9-4896-a728-0d0a04672a55","Name":"vm-1"}`))
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })

	keys := t.TempDir()
	_ = os.WriteFile(filepath.Join(keys, "ssh_host_ed25519_key.pub"), []byte("ssh-ed25519 AAAA root@vm-1\n"), 0o600)
	info, err := hostinfo.Collect(t.Context(), hostinfo.Options{
		SSHDir: keys, DockerSocket: sock, Hostname: func() (string, error) { return "vm-1", nil },
	})
	if err != nil || info.EngineID != "671d8e56-31e9-4896-a728-0d0a04672a55" || info.EngineErr != nil ||
		info.Hostname != "vm-1" || info.OS != runtime.GOOS || info.Arch != runtime.GOARCH || len(info.HostKeys) != 1 {
		t.Errorf("Collect = %+v, %v", info, err)
	}

	info, err = hostinfo.Collect(t.Context(), hostinfo.Options{
		SSHDir: keys, DockerSocket: filepath.Join(d, "none.sock"), Hostname: func() (string, error) { return "vm-1", nil },
	})
	if err != nil || info.EngineID != "" || info.EngineErr == nil {
		t.Errorf("Collect without Docker = %+v, %v", info, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := hostinfo.EngineID(ctx, sock); err == nil {
		t.Error("EngineID with a cancelled context succeeded")
	}
}

// The machine ID is hashed, without its line ending; a missing or empty
// file is an error.
func TestMachineID(t *testing.T) {
	d := t.TempDir()
	path := filepath.Join(d, "machine-id")
	if err := os.WriteFile(path, []byte("0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := hostinfo.MachineID(path)
	// printf 0123456789abcdef0123456789abcdef | sha256sum
	if want := "3eb1bd439947eb762998e566ccc2e099c791118b2f40579cc4f7da2b5061b7f9"; err != nil || got != want {
		t.Fatalf("MachineID = %q, %v; want %q", got, err, want)
	}
	if err := os.WriteFile(path, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if id, err := hostinfo.MachineID(path); err == nil {
		t.Errorf("MachineID of an empty file = %q, want an error", id)
	}
	if id, err := hostinfo.MachineID(filepath.Join(d, "none")); err == nil {
		t.Errorf("MachineID of a missing file = %q, want an error", id)
	}
}
