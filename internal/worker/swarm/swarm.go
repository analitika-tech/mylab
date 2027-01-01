// Package swarm is the worker's Swarm driver (DESIGN §11): it's active while
// the host has Docker (WRK-08), reads Docker's part of the host's facts from
// the local engine, with the moby client, and serves the swarm.* commands
// (MON-01, DEP-03, DEP-06, LOG-01, SES-01).
//
// It runs nothing that it wasn't built for: only the docker binary, with
// arguments that it builds itself, never through a shell.
package swarm

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moby/moby/client"

	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/internal/worker/vitals"
	"github.com/analitika-tech/mylab/protocol"
)

// timeout bounds each question to the engine, and to the docker CLI.
const timeout = 5 * time.Second

// DefaultSocket is the Docker engine's socket when DOCKER_HOST doesn't name
// another.
const DefaultSocket = "/var/run/docker.sock"

// Options configure a Driver. The zero value is the host's: the engine of
// DOCKER_HOST, or the local socket, and the docker CLI on the PATH.
type Options struct {
	// Host overrides DOCKER_HOST, such as tcp://127.0.0.1:2375 for a
	// test's fake engine.
	Host string
	// DockerCLI is the path of the docker binary, "docker" on the PATH
	// when empty.
	DockerCLI string
	// Log gets the deploys' stack, revision, exit code and duration:
	// never their Compose file, their variables or their output. Nil logs
	// nothing.
	Log *slog.Logger
	// TempDir holds the deploys' directories: os.TempDir when empty.
	TempDir string
	// KillAfter is how long a stopped deploy has after SIGTERM, before
	// SIGKILL: DefaultKillAfter when 0.
	KillAfter time.Duration
	// ChunkBytes and ChunkEvery cut a deploy's output into items:
	// DefaultChunkBytes and DefaultChunkEvery when 0.
	ChunkBytes int
	ChunkEvery time.Duration
	// UpdatePoll is how often a deploy and a refresh read their services
	// while their updates roll (DEP-08): every second when 0.
	UpdatePoll time.Duration
	// MaxMessageBytes is the protocol's largest message, which the
	// queries' lists fit in: protocol.DefaultLimits' when 0.
	MaxMessageBytes int
	// LogPartTimeout is how long a log stream that doesn't follow waits
	// for Docker's next message, and LogProbeTimeout how long a probe of a
	// node's logs waits (LOG-03): protocol.LogPartTimeout and 5 s when 0.
	LogPartTimeout, LogProbeTimeout time.Duration
	// LogTailBytes is how much of the lines a stream's tail with until
	// holds, at most (#257): protocol.LogTailBytes when 0.
	LogTailBytes int
	// TaskStableAfter is how long a deploy's task runs before its slot's
	// failed tasks are forgotten (DEP-10): 5 s when 0. TaskRejectionGrace
	// is how long a slot's rejected tasks don't count, from its first
	// (#188): 30 s when 0.
	TaskStableAfter, TaskRejectionGrace time.Duration
	// RegistryTransport reads images' configs from their registries, for a
	// preview's warnings (DEP-13): http.DefaultTransport when nil. Tests
	// route it to a fake registry.
	RegistryTransport http.RoundTripper
}

// DefaultKillAfter is how long a stopped deploy has after SIGTERM.
const DefaultKillAfter = 10 * time.Second

// Driver is the Swarm driver.
type Driver struct {
	docker *client.Client
	opts   Options

	mu sync.Mutex
	// operations are the stacks' deploys, removals, refreshes and restarts
	// that run, or are stopping, by the stack's name: one each (lockStack).
	operations map[string]*operation
	// logStreams counts the log streams that run (LOG-01); sessions the
	// container sessions (SES-01).
	logStreams, sessions atomic.Int32
}

var _ driver.Driver = (*Driver)(nil)

// New returns the Swarm driver of the engine that the options name. It
// doesn't connect: a Docker engine that doesn't answer is a fact, not an
// error.
func New(opts Options) (*Driver, error) {
	// The client negotiates the API version with the engine, by default.
	clientOpts := []client.Opt{client.FromEnv}
	if opts.Host != "" {
		clientOpts = append(clientOpts, client.WithHost(opts.Host))
	}
	c, err := client.New(clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("swarm: the Docker client: %w", err)
	}
	opts.DockerCLI = cmp.Or(opts.DockerCLI, "docker")
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	opts.KillAfter = cmp.Or(opts.KillAfter, DefaultKillAfter)
	opts.ChunkBytes = cmp.Or(opts.ChunkBytes, DefaultChunkBytes)
	opts.ChunkEvery = cmp.Or(opts.ChunkEvery, DefaultChunkEvery)
	opts.MaxMessageBytes = cmp.Or(opts.MaxMessageBytes, protocol.DefaultLimits.MaxMessageBytes)
	return &Driver{docker: c, opts: opts, operations: map[string]*operation{}}, nil
}

// Close closes the client's connections.
func (d *Driver) Close() error {
	return d.docker.Close()
}

// Commands returns the commands that the driver serves: the queries of the
// swarm (MON-01), swarm.deploy_stack (DEP-03), swarm.remove_stack (DEP-06),
// swarm.refresh_service (DEP-07) and swarm.restart_service (DEP-12), and
// the other swarm.* commands with their tickets; and the docker.* ones, of
// a server's containers without a swarm. A project has the ones or the
// others, by its type (protocol.ServesProject).
func (d *Driver) Commands() []driver.Command {
	cmds := append(append(d.queryCommands(), d.deployCommand(), d.removeCommand(), d.refreshCommand(),
		d.restartCommand()), d.logsCommands()...)
	cmds = append(append(cmds, d.previewCommand()), d.sessionCommands()...)
	return append(cmds, d.containerCommands()...)
}

// Name names the driver in the worker's logs.
func (d *Driver) Name() string { return "swarm" }

// Active reports whether the host has Docker (WRK-08): the engine's socket,
// DOCKER_HOST's or DefaultSocket, exists, and the docker CLI is on the PATH.
// A DOCKER_HOST that isn't a Unix socket, such as tcp://, counts as there:
// it's set on purpose. Nothing runs, and the engine isn't asked: one that
// doesn't answer is unreachable, which Facts says.
func (d *Driver) Active(context.Context) bool {
	return d.socketExists() && d.cliExists()
}

// socketExists reports whether the engine's socket exists, or the engine's
// address isn't a Unix socket's.
func (d *Driver) socketExists() bool {
	path, ok := d.socketPath()
	if !ok {
		return true
	}
	_, err := os.Stat(path)
	return err == nil
}

// socketPath returns the path of the engine's Unix socket, or false when
// the engine's address isn't one's.
func (d *Driver) socketPath() (string, bool) {
	return strings.CutPrefix(cmp.Or(d.dockerHost(), "unix://"+DefaultSocket), "unix://")
}

// accessDenied reports whether the engine's socket refuses the worker's
// user, which then isn't in the socket's group, docker: the client's own
// error doesn't keep the cause.
func (d *Driver) accessDenied() bool {
	path, ok := d.socketPath()
	if !ok {
		return false
	}
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(context.Background(), "unix", path)
	if err != nil {
		return errors.Is(err, fs.ErrPermission)
	}
	_ = conn.Close()
	return false
}

// cliExists reports whether the docker CLI is there: on the PATH, or at
// its path.
func (d *Driver) cliExists() bool {
	_, err := exec.LookPath(d.opts.DockerCLI)
	return err == nil
}

// Facts fills in Docker's part of the host's facts: its state, and, when
// it's ready, the engine's ID and version and its swarm, from the engine's
// /info, and the CLI's version. The engine's host name, OS and architecture
// replace the worker's own then. Without Docker, nothing runs, and the
// Docker fields but the state stay empty.
func (d *Driver) Facts(ctx context.Context, f *protocol.Facts) {
	f.Docker = protocol.DockerFacts{State: protocol.DockerAbsent}
	f.EngineID, f.EngineVersion, f.DockerCLIVersion, f.Swarm = "", "", "", protocol.SwarmFacts{}
	if !d.Active(ctx) {
		return
	}
	f.Docker.State = protocol.DockerUnreachable
	f.DockerCLIVersion = d.cliVersion(ctx)
	ictx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.docker.Info(ictx, client.InfoOptions{})
	if err != nil {
		f.Docker.AccessDenied = d.accessDenied()
		return
	}
	info := res.Info
	f.Docker.State = protocol.DockerReady
	f.Hostname = cmp.Or(info.Name, f.Hostname)
	f.OS = cmp.Or(strings.ToLower(info.OSType), f.OS)
	f.Arch = cmp.Or(goArch(info.Architecture), f.Arch)
	f.EngineID = info.ID
	f.EngineVersion = info.ServerVersion
	f.Swarm = protocol.SwarmFacts{
		State:            string(info.Swarm.LocalNodeState),
		NodeID:           info.Swarm.NodeID,
		IsManager:        info.Swarm.ControlAvailable || info.Swarm.Cluster != nil,
		ControlAvailable: info.Swarm.ControlAvailable,
	}
	if info.Swarm.Cluster != nil {
		f.Swarm.ClusterID = info.Swarm.Cluster.ID
	}
}

// Present reports whether the host has Docker, as Active does: the vitals
// report Docker's part only then.
func (d *Driver) Present(ctx context.Context) bool {
	return d.Active(ctx)
}

// Engine returns the engine's containers and its data root, for the
// vitals, or an error when the engine doesn't answer.
func (d *Driver) Engine(ctx context.Context) (protocol.Containers, string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.docker.Info(ctx, client.InfoOptions{})
	if err != nil {
		return protocol.Containers{}, "", fmt.Errorf("docker: %w", err)
	}
	return protocol.Containers{Running: res.Info.ContainersRunning, Total: res.Info.Containers}, res.Info.DockerRootDir, nil
}

// BindVolumes returns the host's volumes that a stack's deploy created,
// with its namespace's label, of the local driver's bind kind, whose
// options are type none and o bind, with the directory as their device
// (#204): the vitals check that each directory still exists.
func (d *Driver) BindVolumes(ctx context.Context) ([]vitals.BindVolume, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.docker.VolumeList(ctx, client.VolumeListOptions{Filters: client.Filters{}.Add("label", labelNamespace)})
	if err != nil {
		return nil, fmt.Errorf("docker: %w", err)
	}
	var out []vitals.BindVolume
	for _, v := range res.Items {
		stack, device := v.Labels[labelNamespace], v.Options["device"]
		if v.Driver != "local" || stack == "" || device == "" || !slices.Contains(strings.Split(v.Options["o"], ","), "bind") {
			continue
		}
		out = append(out, vitals.BindVolume{Name: v.Name, Stack: stack, Device: device})
	}
	return out, nil
}

// cliVersion returns the docker CLI's version, from docker version, or ""
// when the CLI is missing or doesn't say.
func (d *Driver) cliVersion(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// The CLI prints its own version even when the engine doesn't answer,
	// and then fails: the output counts.
	out, _ := exec.CommandContext(ctx, d.opts.DockerCLI, "version", "--format", "{{.Client.Version}}").Output() //nolint:gosec // G204: the docker binary, with fixed arguments.
	v, _, _ := bytes.Cut(out, []byte("\n"))
	return strings.TrimSpace(string(v))
}

// goArch returns the architecture, as uname -m names it, as Go does.
func goArch(machine string) string {
	switch m := strings.ToLower(machine); m {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	case "armv7l", "armv6l", "arm":
		return "arm"
	case "i386", "i686", "386":
		return "386"
	default:
		return m
	}
}
