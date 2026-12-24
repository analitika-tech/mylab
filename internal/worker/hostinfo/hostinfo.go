// Package hostinfo collects what a worker tells the master of its host when
// it registers: the host's name, the OS and the architecture that the worker
// was built for, the host's SSH public host keys, and the Docker engine's ID,
// if Docker answers; and the hash of the host's machine ID, which the worker
// sends in its facts (WRK-08).
package hostinfo

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"
)

// Defaults of Options.
const (
	DefaultSSHDir       = "/etc/ssh"
	DefaultDockerSocket = "/var/run/docker.sock"
	// DefaultMachineIDFile is the host's machine ID, machine-id(5)'s.
	DefaultMachineIDFile = "/etc/machine-id"
	// DockerTimeout is how long the engine has to answer.
	DockerTimeout = 5 * time.Second
	// MaxHostKeys is how many host keys the master takes.
	MaxHostKeys = 16
	// maxKeyFile bounds a host key file, which is one line.
	maxKeyFile = 16 << 10
)

// Options says where the host's facts are. The zero value is the host's
// usual places.
type Options struct {
	// SSHDir holds the ssh_host_*_key.pub files; DefaultSSHDir if empty.
	SSHDir string
	// DockerSocket is the engine's Unix socket; DefaultDockerSocket if
	// empty.
	DockerSocket string
	// Hostname returns the host's name; os.Hostname if nil.
	Hostname func() (string, error)
}

// Info is the host's facts.
type Info struct {
	Hostname string
	// OS and Arch are those that the worker was built for, as Go names
	// them: linux, amd64, arm64.
	OS, Arch string
	// HostKeys are the lines of the host's public host keys, in the order
	// of their files' names.
	HostKeys []string
	// EngineID is the Docker engine's ID, or "" if Docker didn't answer.
	EngineID string
	// EngineErr is why EngineID is "", for the logs.
	EngineErr error
}

// Collect returns the host's facts. It fails when there's no host name or
// no host key: the master needs both. Docker's silence isn't an error.
func Collect(ctx context.Context, opts Options) (Info, error) {
	if opts.SSHDir == "" {
		opts.SSHDir = DefaultSSHDir
	}
	if opts.DockerSocket == "" {
		opts.DockerSocket = DefaultDockerSocket
	}
	if opts.Hostname == nil {
		opts.Hostname = os.Hostname
	}
	info := Info{OS: runtime.GOOS, Arch: runtime.GOARCH}
	var err error
	if info.Hostname, err = opts.Hostname(); err != nil {
		return Info{}, fmt.Errorf("host name: %w", err)
	}
	if info.HostKeys, err = HostKeys(opts.SSHDir); err != nil {
		return Info{}, err
	}
	info.EngineID, info.EngineErr = EngineID(ctx, opts.DockerSocket)
	return info, nil
}

// HostKeys returns the first line of each of dir's ssh_host_*_key.pub
// files, in the order of their names, up to MaxHostKeys. It fails when
// there's none.
func HostKeys(dir string) ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "ssh_host_*_key.pub"))
	if err != nil {
		return nil, err
	}
	slices.Sort(paths)
	var keys []string
	for _, p := range paths {
		if len(keys) == MaxHostKeys {
			break
		}
		line, err := firstLine(p)
		if err != nil {
			return nil, fmt.Errorf("host key %s: %w", p, err)
		}
		if line != "" {
			keys = append(keys, line)
		}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("no SSH host key in %s/ssh_host_*_key.pub: the master checks one against the server's", dir)
	}
	return keys, nil
}

// firstLine returns the file's first line, without its line ending.
func firstLine(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // G304: a host key file that HostKeys globbed.
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	s := bufio.NewScanner(io.LimitReader(f, maxKeyFile))
	s.Buffer(make([]byte, 0, 4096), maxKeyFile)
	if s.Scan() {
		return string(bytes.TrimSpace(s.Bytes())), nil
	}
	return "", s.Err()
}

// EngineID returns the ID of the Docker engine at the Unix socket, from
// GET /info, or an error if it doesn't answer within DockerTimeout.
func EngineID(ctx context.Context, socket string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, DockerTimeout)
	defer cancel()
	c := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}
	defer c.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/info", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", fmt.Errorf("docker: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("docker: GET /info answered %s", resp.Status)
	}
	var info struct {
		ID string `json:"ID"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return "", fmt.Errorf("docker: GET /info: %w", err)
	}
	if info.ID == "" {
		return "", errors.New("docker: GET /info has no ID")
	}
	return info.ID, nil
}

// maxMachineIDFile bounds the machine ID's file, which is one line of 32
// hex digits.
const maxMachineIDFile = 1 << 10

// MachineID returns the SHA-256 of the host's machine ID, the content of the
// file without the white space around it, in lower-case hex (WRK-08). The
// raw ID isn't sent: it identifies the host to other software too. It fails
// when the file is missing or empty, as in an image that hasn't booted yet.
func MachineID(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the machine ID's file, which the worker's options name.
	if err != nil {
		return "", fmt.Errorf("machine ID: %w", err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxMachineIDFile))
	if err != nil {
		return "", fmt.Errorf("machine ID: %w", err)
	}
	id := bytes.TrimSpace(b)
	if len(id) == 0 {
		return "", fmt.Errorf("machine ID: %s is empty", path)
	}
	sum := sha256.Sum256(id)
	return hex.EncodeToString(sum[:]), nil
}
