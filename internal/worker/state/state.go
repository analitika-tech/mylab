// Package state is the worker's identity on its host (DESIGN §6.1, §6.8):
// state.json, in the state directory, which register writes and every
// other subcommand loads. It holds the worker's credential, so the file is
// the worker user's alone: it's written 0600 from its creation, atomically
// and durably, and refused at load if its group or others have any
// permission on it.
package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// FileName is the state file's name, in the state directory, and
// RevokedName what it's renamed to once the master revokes the worker.
const (
	FileName    = "state.json"
	RevokedName = FileName + ".revoked"
)

// CredentialPrefix starts every worker credential.
const CredentialPrefix = "mlw_"

// maxSize bounds the state file, which is a few hundred bytes.
const maxSize = 64 << 10

// ErrNotFound is the error of Load when the state directory holds no state
// file: the worker isn't registered.
var ErrNotFound = errors.New("state: not registered: no state file")

// State is the worker's identity: whom it registered with and as whom.
type State struct {
	// MasterURL is the master's base URL, such as https://mylab.example.com.
	MasterURL string
	// AllowInsecure is set when the worker registered with
	// --allow-insecure, which lets MasterURL be http://.
	AllowInsecure bool
	WorkerID      string
	ProjectID     string
	// ServerID is the worker's server's, or "" for a worker InCluster.
	ServerID string
	// InCluster is set for a worker inside a connected Kubernetes cluster
	// (K8S-11), whose state is a Secret's, and which has no server.
	InCluster bool
	// Credential is the worker's mlw_ credential, which never prints, logs
	// or serializes its content.
	Credential   secret.Value
	RegisteredAt time.Time
}

// file is the state file's content.
type file struct {
	MasterURL     string    `json:"master_url"`
	AllowInsecure bool      `json:"allow_insecure"`
	WorkerID      string    `json:"worker_id"`
	ProjectID     string    `json:"project_id"`
	ServerID      string    `json:"server_id"`
	InCluster     bool      `json:"in_cluster,omitempty"`
	Credential    string    `json:"credential"`
	RegisteredAt  time.Time `json:"registered_at"`
}

// Path returns the state file's path in dir.
func Path(dir string) string {
	return filepath.Join(dir, FileName)
}

// CheckDir returns an error unless dir is a directory with mode 0700, owned
// by the current user: register writes the credential only there.
// systemd's StateDirectory= with StateDirectoryMode=0700 makes it so.
func CheckDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("state directory %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("state directory %s: not a directory", dir)
	}
	if perm := fi.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("state directory %s: mode %04o, want 0700", dir, perm)
	}
	if uid, ok := owner(fi); ok && uid != os.Getuid() {
		return fmt.Errorf("state directory %s: owned by uid %d, not by the current user, uid %d", dir, uid, os.Getuid())
	}
	return nil
}

// owner returns the uid that owns the file, if the platform says.
func owner(fi fs.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}

// Load reads the state in dir. It returns ErrNotFound when there's no state
// file, and an error that names the file when it's not a regular file, its
// group or others have any permission on it, or it's not a valid state.
func Load(dir string) (State, error) {
	path := Path(dir)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0) //nolint:gosec // G304: the state file, in the state directory.
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, ErrNotFound
	}
	if err != nil {
		return State{}, fmt.Errorf("state file %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return State{}, fmt.Errorf("state file %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return State{}, fmt.Errorf("state file %s: not a regular file", path)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return State{}, fmt.Errorf("state file %s: mode %04o lets others read or change the credential; "+
			"want 0600: register again, since the credential may have leaked", path, perm)
	}
	s, err := decode(&limitedReader{f, maxSize})
	if err != nil {
		return State{}, fmt.Errorf("state file %s: invalid: %w", path, err)
	}
	return s, nil
}

// Decode returns the state that b holds, as Encode wrote it, such as in a
// connected cluster's Secret (K8S-11).
func Decode(b []byte) (State, error) {
	if len(b) > maxSize {
		return State{}, errors.New("state: too large")
	}
	return decode(bytes.NewReader(b))
}

// decode reads a state, as a state file holds it, and validates it.
func decode(r io.Reader) (State, error) {
	var raw file
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return State{}, err
	}
	cred := secret.FromString(raw.Credential)
	raw.Credential = ""
	s := State{
		MasterURL: raw.MasterURL, AllowInsecure: raw.AllowInsecure,
		WorkerID: raw.WorkerID, ProjectID: raw.ProjectID, ServerID: raw.ServerID, InCluster: raw.InCluster,
		Credential: cred, RegisteredAt: raw.RegisteredAt,
	}
	if err := s.validate(); err != nil {
		return State{}, err
	}
	return s, nil
}

// Encode returns s as a state file holds it, for a connected cluster's
// Secret (K8S-11). The caller wipes it once it's stored.
func Encode(s State) ([]byte, error) {
	if err := s.validate(); err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	b, err := json.MarshalIndent(file{
		MasterURL: s.MasterURL, AllowInsecure: s.AllowInsecure,
		WorkerID: s.WorkerID, ProjectID: s.ProjectID, ServerID: s.ServerID, InCluster: s.InCluster,
		Credential: string(s.Credential.Reveal()), RegisteredAt: s.RegisteredAt.UTC(),
	}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	return b, nil
}

// validate returns an error unless every field is set, and the master's URL
// is one that the worker may use.
func (s State) validate() error {
	var errs []error
	if err := CheckMasterURL(s.MasterURL, s.AllowInsecure); err != nil {
		errs = append(errs, err)
	}
	for name, v := range map[string]string{"worker_id": s.WorkerID, "project_id": s.ProjectID, "server_id": s.ServerID} {
		if v == "" && (name != "server_id" || !s.InCluster) {
			errs = append(errs, fmt.Errorf("%s is missing", name))
		}
	}
	if s.InCluster && s.ServerID != "" {
		errs = append(errs, errors.New("server_id is set for a worker in a cluster, which has no server"))
	}
	if !strings.HasPrefix(string(s.Credential.Reveal()), CredentialPrefix) {
		errs = append(errs, errors.New("credential isn't a worker credential"))
	}
	if s.RegisteredAt.IsZero() {
		errs = append(errs, errors.New("registered_at is missing"))
	}
	return errors.Join(errs...)
}

// CheckMasterURL returns an error unless raw is an absolute https:// URL,
// or an http:// one with allowInsecure, without credentials, a query or a
// fragment (DESIGN §6.4).
func CheckMasterURL(raw string, allowInsecure bool) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("master URL %q: %w", raw, err)
	}
	switch {
	case u.Host == "":
		return fmt.Errorf("master URL %q: not an absolute URL, such as https://mylab.example.com", raw)
	case u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return fmt.Errorf("master URL %q: has credentials, a query or a fragment", raw)
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && allowInsecure:
		return nil
	case u.Scheme == "http":
		return fmt.Errorf("master URL %q: http:// sends the credential in the clear: use https://, "+
			"or --allow-insecure in development", raw)
	default:
		return fmt.Errorf("master URL %q: scheme %q, want https", raw, u.Scheme)
	}
}

// Save writes s to dir's state file, atomically and durably: it writes a
// temporary file, created 0600, syncs it, renames it over the state file and
// syncs the directory, so that a crash leaves the old state or the new one,
// never a part of either, and no one else can read it at any moment. It
// replaces any state file; the caller decides whether it may.
func Save(dir string, s State) error {
	b, err := Encode(s)
	if err != nil {
		return err
	}
	defer wipe(b)
	// os.CreateTemp creates the file 0600, which the umask can only narrow.
	tmp, err := os.CreateTemp(dir, ".state-*.json")
	if err != nil {
		return fmt.Errorf("state: %w", err)
	}
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("state: write %s: %w", tmp.Name(), err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("state: sync %s: %w", tmp.Name(), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("state: close %s: %w", tmp.Name(), err)
	}
	if err := os.Rename(tmp.Name(), Path(dir)); err != nil {
		return fmt.Errorf("state: %w", err)
	}
	done = true
	return syncDir(dir)
}

// MarkRevoked renames dir's state file to state.json.revoked, so that the
// worker doesn't start again with a revoked credential, but only while it
// still holds the worker with the ID: a newer registration's state stays.
// It reports whether it renamed the file.
func MarkRevoked(dir, workerID string) (bool, error) {
	path := Path(dir)
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0) //nolint:gosec // G304: the state file, in the state directory.
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("state file %s: %w", path, err)
	}
	var raw struct {
		WorkerID string `json:"worker_id"`
	}
	err = json.NewDecoder(&limitedReader{f, maxSize}).Decode(&raw)
	_ = f.Close()
	if err != nil || raw.WorkerID != workerID {
		// Another worker's, or not a state at all: not ours to move.
		return false, nil
	}
	if err := os.Rename(path, filepath.Join(dir, RevokedName)); err != nil {
		return false, fmt.Errorf("state: %w", err)
	}
	return true, syncDir(dir)
}

// syncDir syncs the directory, so that a rename in it survives a crash.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // G304: the state directory.
	if err != nil {
		return fmt.Errorf("state: %w", err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("state: sync %s: %w", dir, err)
	}
	return nil
}

// wipe zeroes b, which held the credential.
func wipe(b []byte) {
	clear(b)
}

// limitedReader reads at most n bytes, then fails, so that a huge file is
// an error rather than truncated JSON.
type limitedReader struct {
	f interface{ Read([]byte) (int, error) }
	n int64
}

func (r *limitedReader) Read(p []byte) (int, error) {
	if r.n <= 0 {
		return 0, errors.New("larger than 64 KiB")
	}
	if int64(len(p)) > r.n {
		p = p[:r.n]
	}
	n, err := r.f.Read(p)
	r.n -= int64(n)
	return n, err
}
