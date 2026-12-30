// Package kubernetes is the worker's Kubernetes driver (K8S-03, DESIGN §11):
// it's active while the worker has credentials whose API server answers
// /readyz, reads Kubernetes' part of the host's facts, and serves the k8s.*
// commands: the cluster's health, its nodes, namespaces and objects, pods,
// their logs, and exec.
//
// Every call goes through client-go: its typed, dynamic, discovery, metrics
// and remotecommand clients. It runs no binary, kubectl or other. The reads
// answer from watch-based caches, shared informers, which it starts while
// it's active, and stops when it isn't. It never reads a Secret: the
// worker's role doesn't allow it, and it leaves Secrets out of what it
// lists.
package kubernetes

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/version"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	k8s "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"

	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/protocol"
)

// ClientMinor is the Kubernetes minor version of the client-go that go.mod
// pins, v0.37: the supported clusters are 1.37, and the two minors before
// it. Moving client-go to another minor is a ticket of its own, which
// changes this, DESIGN §11 and the docs.
const ClientMinor = 37

// inClusterKey starts the key of the pod's ServiceAccount's credentials.
const inClusterKey = "in-cluster:"

// KubeconfigName is the kubeconfig's name in the worker's state
// directory, which k3s-cluster writes (K8S-02).
const KubeconfigName = "kubeconfig"

// The labels that the driver reads.
const (
	// ServerLabel is a node's label that names its server (K8S-02).
	ServerLabel = "mylab.server_id"
	// ResourceLabel is an object's label that names its resource
	// (K8S-06), and ManagedByLabel the tool that manages it.
	ResourceLabel  = protocol.LabelResourceID
	ManagedByLabel = "app.kubernetes.io/managed-by"
	// roleLabel prefixes a node's role labels, such as
	// node-role.kubernetes.io/control-plane.
	roleLabel = "node-role.kubernetes.io/"
)

// The driver's limits.
const (
	// DefaultTimeout bounds each request to the API server, but the
	// streams.
	DefaultTimeout = 10 * time.Second
	// readyTimeout bounds /readyz, which Active asks.
	readyTimeout = 5 * time.Second
	// readyRetry is how long a ready driver waits before it asks /readyz
	// again when it failed: one failure, such as k3s's etcd check that a
	// busy host misses once, isn't an outage, which would stop the caches
	// and make the worker reconnect without its k8s.* commands.
	readyRetry = 3 * time.Second
	// MaxSessions is how many execs the driver runs at once, as the Swarm
	// driver's container sessions (SES-01).
	MaxSessions = 16
)

// Clients are a cluster's clients, which the driver builds from its
// credentials; tests give fakes.
type Clients struct {
	Typed   k8s.Interface
	Dynamic dynamic.Interface
	// Listing lists a namespace tree's other objects (K8S-13), with a
	// rate limiter of its own, so that deploys, logs and exec never wait
	// behind it: Dynamic when nil, as for fakes.
	Listing   dynamic.Interface
	Discovery discovery.DiscoveryInterface
	Metrics   metricsclient.Interface
	// Meta lists and gets objects' metadata alone: a Secret's without its
	// data (K8S-06).
	Meta metadata.Interface
	// Get gets a path of the API server, such as /readyz, and returns its
	// status code and its body.
	Get func(ctx context.Context, path string) (int, []byte, error)
	// Config is what exec dials with: nil when the clients are fakes.
	Config *rest.Config
}

// Options configure a Driver.
type Options struct {
	// StateDir is the worker's state directory, which holds the
	// kubeconfig, KubeconfigName.
	StateDir string
	// ServerID is the worker's server's ID, whose node the facts name.
	ServerID string
	// InCluster is set for a worker inside a connected cluster (K8S-11),
	// whose credentials are its pod's ServiceAccount's alone: it reads no
	// kubeconfig.
	InCluster bool
	// UserAgent is the worker's, such as mylab-worker/1.4.0.
	UserAgent string
	// Log gets what the driver does, never a credential, a log line or an
	// exec's data. Nil logs nothing.
	Log *slog.Logger
	// Timeout bounds each request: DefaultTimeout when 0.
	Timeout time.Duration
	// MaxMessageBytes is the protocol's largest message, which the
	// answers fit in: protocol.DefaultLimits' when 0.
	MaxMessageBytes int
	// Credentials returns the cluster's credentials, a key that changes
	// with them, or a nil config without any. Nil reads the kubeconfig,
	// else the pod's ServiceAccount when the worker runs in a cluster.
	Credentials func() (*rest.Config, string, error)
	// NewClients builds the clients of the credentials: nil builds
	// client-go's.
	NewClients func(*rest.Config) (*Clients, error)
	// OthersFor is how long the other objects of a namespace's tree are
	// kept: 30 s when 0.
	OthersFor time.Duration
	// ReadyRetry is how long a ready driver waits to ask /readyz again
	// when it failed, before it's unreachable: 3 s when 0.
	ReadyRetry time.Duration
}

// Driver is the Kubernetes driver.
type Driver struct {
	opts Options

	// mu serializes refresh, and guards what it sets.
	mu      sync.Mutex
	key     string
	clients *Clients
	mask    *redact.Set
	state   string
	version string
	cache   *cache
	others  *othersCache

	logStreams, sessions atomic.Int32
}

var _ driver.Driver = (*Driver)(nil)

// New returns the Kubernetes driver. It doesn't connect: credentials whose
// API server doesn't answer are a fact, not an error.
func New(opts Options) *Driver {
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	opts.Timeout = cmp.Or(opts.Timeout, DefaultTimeout)
	opts.MaxMessageBytes = cmp.Or(opts.MaxMessageBytes, protocol.DefaultLimits.MaxMessageBytes)
	opts.OthersFor = cmp.Or(opts.OthersFor, othersFor)
	opts.ReadyRetry = cmp.Or(opts.ReadyRetry, readyRetry)
	d := &Driver{opts: opts, state: protocol.KubernetesAbsent, mask: redact.NewSet()}
	if d.opts.Credentials == nil {
		d.opts.Credentials = d.credentials
	}
	if d.opts.NewClients == nil {
		d.opts.NewClients = d.newClients
	}
	return d
}

// Name names the driver in the worker's logs.
func (d *Driver) Name() string { return "kubernetes" }

// Active reports whether the worker has credentials whose API server
// answers /readyz, which it asks, within 5 s: the worker asks every 30 s
// (WRK-08). A ready driver that /readyz fails asks again after 3 s, and
// stays ready if it answers then. It starts the caches when the driver
// becomes active, and stops them when it doesn't stay.
func (d *Driver) Active(ctx context.Context) bool {
	return d.refresh(ctx) == protocol.KubernetesReady
}

// Close stops the caches.
func (d *Driver) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopCache()
}

// Facts fills in Kubernetes' part of the host's facts: the state, and once
// it's ready, the server's version, whether it's supported, and the node
// of the worker's server.
func (d *Driver) Facts(ctx context.Context, f *protocol.Facts) {
	f.Kubernetes = protocol.KubernetesFacts{State: d.refresh(ctx)}
	if f.Kubernetes.State != protocol.KubernetesReady {
		return
	}
	d.mu.Lock()
	v, c := d.version, d.cache
	d.mu.Unlock()
	f.Kubernetes.ServerVersion = v
	f.Kubernetes.VersionSupported = Supported(v)
	if node := d.ownNode(ctx, c); node != nil {
		f.Kubernetes.NodeName = node.Name
		f.Kubernetes.ControlPlane = isControlPlane(node.Labels)
	}
	f.Kubernetes.InCluster = d.inCluster()
}

// inCluster reports whether the clients are the pod's ServiceAccount's, as
// in a connected cluster (K8S-11).
func (d *Driver) inCluster() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return strings.HasPrefix(d.key, inClusterKey)
}

// Supported reports whether a server's version, such as v1.37.3+k3s1, is
// client-go's minor, ClientMinor, or one of the two before.
func Supported(gitVersion string) bool {
	v, err := version.ParseGeneric(gitVersion)
	if err != nil {
		return false
	}
	minor := int(v.Minor())
	return v.Major() == 1 && minor <= ClientMinor && minor >= ClientMinor-2
}

// refresh reads the credentials, rebuilds the clients when they changed,
// asks /readyz, and starts or stops the caches. It returns the state.
func (d *Driver) refresh(ctx context.Context) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	cfg, key, err := d.opts.Credentials()
	if err != nil {
		d.opts.Log.Warn("can't read the Kubernetes credentials", "error", err.Error())
	}
	if cfg == nil {
		d.setState(protocol.KubernetesAbsent)
		d.stopCache()
		d.clients, d.key, d.version = nil, "", ""
		return d.state
	}
	if key != d.key || d.clients == nil {
		d.stopCache()
		clients, err := d.opts.NewClients(cfg)
		if err != nil {
			d.opts.Log.Warn("can't build the Kubernetes clients", "error", err.Error())
			d.setState(protocol.KubernetesUnreachable)
			d.clients, d.key = nil, ""
			return d.state
		}
		d.clients, d.key, d.version = clients, key, ""
		d.mask = maskOf(cfg)
	}
	status, body, err := d.readyz(ctx)
	if (err != nil || status != http.StatusOK) && d.state == protocol.KubernetesReady {
		// A ready driver asks once more before it's unreachable.
		t := time.NewTimer(d.opts.ReadyRetry)
		select {
		case <-ctx.Done():
		case <-t.C:
			status, body, err = d.readyz(ctx)
		}
		t.Stop()
	}
	if err != nil || status != http.StatusOK {
		if d.state != protocol.KubernetesUnreachable {
			why := strings.TrimSpace(string(body))
			if err != nil {
				why = err.Error()
			}
			d.opts.Log.Warn("the Kubernetes API server isn't ready", "status", status, "error", d.mask.MaskString(why))
		}
		d.setState(protocol.KubernetesUnreachable)
		d.stopCache()
		return d.state
	}
	if d.version == "" {
		vctx, cancel := context.WithTimeout(ctx, readyTimeout)
		if v, err := serverVersion(vctx, d.clients); err == nil {
			d.version = v
		}
		cancel()
	}
	d.setState(protocol.KubernetesReady)
	if d.cache == nil {
		d.cache = startCache(d.clients.Typed, d.opts.Log)
		d.others = newOthersCache()
	}
	return d.state
}

// readyz asks the API server's /readyz, within readyTimeout. The caller
// holds mu.
func (d *Driver) readyz(ctx context.Context) (int, []byte, error) {
	rctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	return d.clients.Get(rctx, "/readyz")
}

// setState sets the state, and logs a change.
func (d *Driver) setState(state string) {
	if state != d.state {
		d.opts.Log.Info("the Kubernetes driver's state changed", "from", d.state, "to", state)
	}
	d.state = state
}

// stopCache stops the caches, when they run. The caller holds mu.
func (d *Driver) stopCache() {
	if d.cache != nil {
		d.cache.close()
		d.cache, d.others = nil, nil
	}
}

// serverVersion returns the API server's version, its gitVersion.
func serverVersion(ctx context.Context, c *Clients) (string, error) {
	if dc, ok := c.Discovery.(discovery.ServerVersionInterfaceWithContext); ok {
		v, err := dc.ServerVersionWithContext(ctx)
		if err != nil {
			return "", err
		}
		return v.GitVersion, nil
	}
	v, err := c.Discovery.ServerVersion()
	if err != nil {
		return "", err
	}
	return v.GitVersion, nil
}

// credentials reads the kubeconfig in the state directory, or, without
// one, the pod's ServiceAccount when the worker runs in a cluster (K8S-11).
// The key is the kubeconfig's SHA-256, so that a rewritten one, such as
// after k3s-cluster rotated the worker's credentials, rebuilds the
// clients.
func (d *Driver) credentials() (*rest.Config, string, error) {
	path := filepath.Join(d.opts.StateDir, KubeconfigName)
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the worker's own state directory.
	if d.opts.InCluster {
		raw, err = nil, os.ErrNotExist
	}
	switch {
	case err == nil:
		cfg, err := clientcmd.RESTConfigFromKubeConfig(raw)
		if err != nil {
			return nil, "", fmt.Errorf("%s doesn't parse: %w", path, err)
		}
		sum := sha256.Sum256(raw)
		return cfg, fmt.Sprintf("kubeconfig:%x", sum), nil
	case !errors.Is(err, os.ErrNotExist):
		return nil, "", fmt.Errorf("can't read %s: %w", path, err)
	}
	cfg, err := rest.InClusterConfig()
	if errors.Is(err, rest.ErrNotInCluster) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	// The ServiceAccount's token is rotated in place: the file's path
	// stays, and client-go reads it again.
	return cfg, inClusterKey + cfg.Host, nil
}

// newClients builds client-go's clients of the credentials, with the
// worker's user agent. Their requests carry no client timeout, which would
// end the watches, the log streams and the execs: each request has its
// context's.
func (d *Driver) newClients(cfg *rest.Config) (*Clients, error) {
	cfg = rest.CopyConfig(cfg)
	cfg.UserAgent = cmp.Or(d.opts.UserAgent, rest.DefaultKubernetesUserAgent())
	cfg.QPS, cfg.Burst = 20, 40
	// A dry run collects the API server's warnings of each object (K8S-11).
	cfg.WarningHandler, cfg.WarningHandlerWithContext = nil, warningHandler{}
	typed, err := k8s.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	// Each client made from a config without a RateLimiter has its own,
	// of QPS and Burst: the listing's doesn't take the others' share.
	listing, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	metrics, err := metricsclient.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	meta, err := metadata.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	disco := typed.Discovery()
	get := func(ctx context.Context, path string) (int, []byte, error) {
		var status int
		body, err := disco.RESTClient().Get().AbsPath(path).Do(ctx).StatusCode(&status).Raw()
		if err != nil && status == 0 {
			return 0, nil, err
		}
		return status, body, nil
	}
	return &Clients{Typed: typed, Dynamic: dyn, Listing: listing, Discovery: disco, Metrics: metrics, Meta: meta, Get: get,
		Config: cfg}, nil
}

// maskOf returns the set that masks the credentials' token in messages.
func maskOf(cfg *rest.Config) *redact.Set {
	var secrets []redact.Secret
	if cfg.BearerToken != "" {
		secrets = append(secrets, redact.Secret{Label: "kubernetes_token", Value: secret.FromString(cfg.BearerToken)})
	}
	return redact.NewSet(secrets...)
}

// isControlPlane reports whether a node's labels make it a control-plane
// node.
func isControlPlane(labels map[string]string) bool {
	_, cp := labels[roleLabel+"control-plane"]
	_, master := labels[roleLabel+"master"]
	return cp || master
}

// rolesOf returns a node's roles, from its role labels, sorted.
func rolesOf(labels map[string]string) []string {
	var roles []string
	for k := range labels {
		if r, ok := strings.CutPrefix(k, roleLabel); ok && r != "" {
			roles = append(roles, r)
		}
	}
	slices.Sort(roles)
	return roles
}

// current returns the clients, the caches, and the mask, or
// cluster_unavailable while the driver isn't ready.
func (d *Driver) current() (*Clients, *cache, *othersCache, *redact.Set, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state != protocol.KubernetesReady || d.clients == nil {
		return nil, nil, nil, d.mask, protocol.Errorf(protocol.CodeClusterUnavailable,
			"the worker can't reach the Kubernetes API server")
	}
	return d.clients, d.cache, d.others, d.mask, nil
}

// apiError returns the protocol error of a Kubernetes API call: a missing
// object is not_found, with what's missing; a forbidden request
// cluster_forbidden, with the verb and the resource that the API server
// names, which re-running k3s-cluster allows; an API server that doesn't
// answer, or fails, cluster_unavailable. Its messages are masked.
func apiError(err error, mask *redact.Set, what string) error {
	if err == nil {
		return nil
	}
	if pe, ok := errors.AsType[*protocol.Error](err); ok {
		return pe
	}
	msg := mask.MaskString(err.Error())
	switch {
	case errors.Is(err, context.Canceled):
		return err
	case apierrors.IsNotFound(err):
		if what != "" {
			return protocol.Errorf(protocol.CodeNotFound, "the cluster has no %s", what)
		}
		return protocol.Errorf(protocol.CodeNotFound, "%s", msg)
	case apierrors.IsForbidden(err):
		return protocol.Errorf(protocol.CodeClusterForbidden,
			"the worker's credentials don't allow this: %s. Re-run k3s-cluster, or labctl cluster connect "+
				"in a connected cluster, which gives the worker the roles that it needs", msg)
	case apierrors.IsUnauthorized(err):
		return protocol.Errorf(protocol.CodeClusterForbidden,
			"the Kubernetes API server refused the worker's credentials: %s. Re-run k3s-cluster with "+
				"rotate_worker_credentials, or labctl cluster connect in a connected cluster, which gives the worker new "+
				"ones", msg)
	case apierrors.IsBadRequest(err), apierrors.IsInvalid(err):
		return protocol.Errorf(protocol.CodeBadRequest, "%s", msg)
	case errors.Is(err, context.DeadlineExceeded), apierrors.IsTimeout(err), apierrors.IsServerTimeout(err):
		return protocol.Errorf(protocol.CodeClusterUnavailable, "the Kubernetes API server didn't answer in time: %s", msg)
	default:
		return protocol.Errorf(protocol.CodeClusterUnavailable, "the Kubernetes API server: %s", msg)
	}
}

// fit returns as many of the items as an answer of at most limit bytes,
// encoded, less listMargin for the envelope, holds, and whether it left
// some out.
func fit[T any](items []T, limit int) ([]T, bool) {
	budget := limit - listMargin
	size := len(`{"items":[],"truncated":false,"metrics_error":""}`)
	for i, item := range items {
		b, err := json.Marshal(item)
		if err != nil {
			return items[:i], true
		}
		size += len(b) + 1
		if size > budget {
			return items[:i], true
		}
	}
	return items, false
}

// listMargin is room for a response's envelope.
const listMargin = 4 << 10
