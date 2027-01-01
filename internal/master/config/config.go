// Package config loads the master's configuration from the MYLAB_*
// environment variables, and validates it (DESIGN §4).
//
// Every variable X can instead be given as X_FILE: the path of a file that
// holds the value, which is the preferred way to pass secrets (Docker
// secrets, systemd credentials). That includes variables whose names already
// end in _FILE, so MYLAB_TLS_CERT_FILE_FILE names a file that holds the
// certificate's path. Setting both X and X_FILE is an error.
//
// Load reports every problem at once, and each message names its variables.
// Messages quote an invalid value to help fix it. The readers that later
// tickets add for variables that hold secrets must never do that.
//
// Later tickets add their own variables to Config and Load.
package config

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/platform/logging"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The values of MYLAB_ENV.
const (
	// Production is the default. It requires HTTPS, and a data directory
	// that only its owner can access.
	Production = "production"
	// Development allows plain HTTP and a missing data directory, and only
	// warns about the data directory's mode.
	Development = "development"
)

// The values of MYLAB_SMTP_TLS.
const (
	// SMTPStartTLS is the default. The master connects in plain text and
	// switches to TLS with STARTTLS before it sends anything else, and a
	// server that doesn't offer STARTTLS fails the send.
	SMTPStartTLS = "starttls"
	// SMTPTLS connects over TLS from the start (implicit TLS).
	SMTPTLS = "tls"
	// SMTPNoTLS never uses TLS, which only development allows.
	SMTPNoTLS = "none"
)

// The defaults of variables that have one.
const (
	defaultListenAddr         = ":8080"
	defaultDataDir            = "/var/lib/mylab"
	defaultSessionIdleTimeout = 7 * 24 * time.Hour
	defaultSessionMaxAge      = 30 * 24 * time.Hour
	defaultAuditRetention     = 365 * 24 * time.Hour
	defaultRunRetention       = 90 * 24 * time.Hour
	defaultRunsDir            = "/var/lib/mylab-runs"
	defaultWorkerBinariesDir  = "/usr/share/mylab/worker"
	defaultCLIBinariesDir     = "/usr/share/mylab/cli"
	defaultDocsDir            = "/usr/share/mylab/docs"
	// DefaultWorkerImage is the repository of the worker's image, which the
	// release publishes beside the platform's (K8S-11).
	DefaultWorkerImage    = "ghcr.io/analitika-tech/mylab/worker"
	defaultRunnerUIDs     = "20001-20004"
	defaultRunMaxDuration = 2 * time.Hour
	// defaultDeployTimeout is a deployment's timeout when it sets none
	// (DEP-10).
	defaultDeployTimeout  = 5 * time.Minute
	defaultLogDownloadMax = 256 << 20
	defaultSessionIdle    = 15 * time.Minute
	// defaultAlertsInterval is how often the alerts evaluate every
	// project's attention items (ALR-01).
	defaultAlertsInterval = 30 * time.Second
	defaultSessionMax     = 4 * time.Hour
	// DefaultServerExecTimeout is how long a command on a server may run
	// when it sets no timeout (MYLAB_SERVER_EXEC_TIMEOUT, RUN-07).
	DefaultServerExecTimeout = 5 * time.Minute
	// MaxServerExecTimeout is the longest timeout of a command on a server,
	// and of MYLAB_SERVER_EXEC_TIMEOUT.
	MaxServerExecTimeout = time.Hour
)

// The limits of the runner's variables (DESIGN §6.7).
const (
	// MaxRunnerUIDs is the most uids that MYLAB_RUNNER_UIDS may list.
	MaxRunnerUIDs = 64
	// MaxRunsDirLen is the longest MYLAB_RUNS_DIR. A run's SSH control
	// sockets are at <runs dir>/<run ID>/cp/<10 hex digits>.<16 characters>,
	// 68 bytes more than the runs dir, and a socket's path has room for 107.
	MaxRunsDirLen = 39
	// minRunMaxDuration is the shortest MYLAB_RUN_MAX_DURATION: a run's
	// timeout is at least a minute (RUN-02).
	minRunMaxDuration = time.Minute
	// minDeployTimeout and maxDeployTimeout bound
	// MYLAB_DEPLOY_DEFAULT_TIMEOUT, as they bound a deployment's own
	// timeout (DEP-10).
	minDeployTimeout = time.Minute
	maxDeployTimeout = time.Hour
)

// runsDirPath is what MYLAB_RUNS_DIR may hold: the path goes into the runs'
// Ansible configuration and SSH options, unquoted.
var runsDirPath = regexp.MustCompile(`^/[A-Za-z0-9._/-]*$`)

// defaultSMTPPorts are the default ports of the MYLAB_SMTP_TLS modes.
var defaultSMTPPorts = map[string]int{SMTPStartTLS: 587, SMTPTLS: 465, SMTPNoTLS: 25}

// Config is the master's validated configuration.
type Config struct {
	// Env is Production or Development (MYLAB_ENV).
	Env string
	// ListenAddr is the host:port that the HTTP server listens on
	// (MYLAB_LISTEN_ADDR).
	ListenAddr string
	// PublicURL is the master's external base URL, used by workers and in
	// emails (MYLAB_PUBLIC_URL). FrontendURL is where email links point
	// (MYLAB_FRONTEND_URL), and WorkerURL is the base URL that workers use
	// to reach the master (MYLAB_WORKER_URL). Both default to PublicURL.
	// None of them ends in a slash.
	PublicURL, FrontendURL, WorkerURL *url.URL
	// TLSCertFile and TLSKeyFile are the PEM files of the certificate chain
	// and its private key (MYLAB_TLS_CERT_FILE, MYLAB_TLS_KEY_FILE). Either
	// both are set, and the master terminates TLS itself, or neither is.
	TLSCertFile, TLSKeyFile string
	// TLSBehindProxy reports that a reverse proxy terminates TLS
	// (MYLAB_TLS_BEHIND_PROXY).
	TLSBehindProxy bool
	// TrustedProxies are the networks allowed to set X-Forwarded-For
	// (MYLAB_TRUSTED_PROXIES).
	TrustedProxies []netip.Prefix
	// DataDir is the directory that holds the database (MYLAB_DATA_DIR).
	DataDir string
	// RunsDir is the directory of the runs' workspaces (MYLAB_RUNS_DIR).
	RunsDir string
	// WorkerBinariesDir is the directory of the worker binaries that the
	// master serves (MYLAB_WORKER_BINARIES_DIR, WRK-05).
	WorkerBinariesDir string
	// CLIBinariesDir is the directory of the labctl binaries that the master
	// serves (MYLAB_CLI_BINARIES_DIR, REL-03).
	CLIBinariesDir string
	// WorkerImage is the repository of the worker's image, without a tag,
	// which labctl cluster connect runs in a connected Kubernetes cluster,
	// tagged with the worker's version (MYLAB_WORKER_IMAGE, K8S-11): a
	// mirror of the release's, for a cluster that can't reach it.
	WorkerImage string
	// SourceURL is where the master's users get the source of the master
	// that they use, which AGPL-3.0 asks it to offer them
	// (MYLAB_SOURCE_URL, REL-09), or "" for the build's own in myLab's
	// repository (buildinfo.Info.Source). Whoever runs a modified master
	// sets it to their source.
	SourceURL string
	// DocsDir is the directory of the docs of the earlier releases that the
	// master serves beside its own, one directory for each minor line,
	// X.Y, as make docs-versions lays them out (MYLAB_DOCS_DIR, REL-04).
	DocsDir string
	// DocsFixtures serves the docs' test fixtures in place of the docs,
	// so that the docs' pages can be built and checked before there are
	// docs (MYLAB_DOCS_FIXTURES, DOC-01). Development only.
	DocsFixtures bool
	// KEK is the key-encryption key, KEKLen bytes (MYLAB_KEK).
	// PreviousKEKs are the keys that it replaced, which open the data
	// keys that keys rotate hasn't re-wrapped yet
	// (MYLAB_KEK_PREVIOUS_FILES).
	KEK          secret.Value
	PreviousKEKs []secret.Value
	// SetupToken is the setup token that creates the first admin
	// (MYLAB_SETUP_TOKEN). It's the zero Value when the variable is unset:
	// then the master generates one while setup is open (DESIGN §6.3).
	SetupToken secret.Value
	// SMTP is the mail server that sends the master's emails, zero when
	// email isn't set up (EmailConfigured), and MailFrom
	// is the address that they come from, with or without a display name
	// (MYLAB_MAIL_FROM).
	SMTP     SMTP
	MailFrom string
	// SessionIdleTimeout ends a session that no request used for that long
	// (MYLAB_SESSION_IDLE_TIMEOUT), and SessionMaxAge ends one that long
	// after it was created, however active it is (MYLAB_SESSION_MAX_AGE).
	SessionIdleTimeout, SessionMaxAge time.Duration
	// MFARequired requires every user to have MFA on (MYLAB_MFA_REQUIRED,
	// LATER-05): a user without it may only enroll, read their account and
	// sign out until they do.
	MFARequired bool
	// AllowedOrigins are the browser origins allowed on the WebSocket and
	// SSE endpoints besides the master's own (MYLAB_ALLOWED_ORIGINS), such
	// as https://ops.example.com, as browsers send them in Origin: the
	// scheme and the host in lowercase, and the port unless it's the
	// scheme's default. Origins adds the master's own.
	AllowedOrigins []string
	// RunnerUIDs are the uids that playbook runs run as, one run per uid
	// at a time, in the order given (MYLAB_RUNNER_UIDS). RunMaxDuration is
	// the longest that a run may last (MYLAB_RUN_MAX_DURATION).
	RunnerUIDs     []int
	RunMaxDuration time.Duration
	// DeployDefaultTimeout is the timeout of a deployment that sets none
	// (MYLAB_DEPLOY_DEFAULT_TIMEOUT, DEP-10).
	DeployDefaultTimeout time.Duration
	// RunRetention is how long the master keeps a finished playbook run,
	// with its output (MYLAB_RUN_RETENTION).
	RunRetention time.Duration
	// AuditRetention is how long the audit log keeps an event
	// (MYLAB_AUDIT_RETENTION).
	AuditRetention time.Duration
	// AlertsInterval is how often the alerts evaluate every project's
	// attention items (MYLAB_ALERTS_INTERVAL, ALR-01), and
	// AlertsRetention how long a resolved alert is kept, with its history
	// (MYLAB_ALERTS_RETENTION), the audit log's when it's unset.
	AlertsInterval, AlertsRetention time.Duration
	// AlertsDurationScale multiplies the rules' durations, and the minute
	// that a user's alert emails wait (ALR-03), more than 0 and at most 1,
	// so that tests needn't wait them out (MYLAB_ALERTS_DURATION_SCALE): 1
	// when it's unset.
	AlertsDurationScale float64
	// LogDownloadMaxBytes caps a download of a service's logs
	// (MYLAB_LOG_DOWNLOAD_MAX_BYTES, LOG-02).
	LogDownloadMaxBytes int64
	// ContainerSessionIdleTimeout ends a container session without input
	// from its client for that long, and ContainerSessionMaxDuration one
	// that lasted that long (MYLAB_CONTAINER_SESSION_IDLE_TIMEOUT,
	// MYLAB_CONTAINER_SESSION_MAX_DURATION, SES-02).
	ContainerSessionIdleTimeout time.Duration
	ContainerSessionMaxDuration time.Duration
	// ServerExecTimeout is how long a command on a project's servers may
	// run on each, unless it sets its own (MYLAB_SERVER_EXEC_TIMEOUT,
	// RUN-07): from a second to MaxServerExecTimeout.
	ServerExecTimeout time.Duration
	// LogLevel and LogFormat configure the logger (MYLAB_LOG_LEVEL,
	// MYLAB_LOG_FORMAT).
	LogLevel  slog.Level
	LogFormat logging.Format
}

// SMTP is the configuration of the mail server.
type SMTP struct {
	// Host is the server's host name or IP address (MYLAB_SMTP_HOST).
	Host string
	// Port is the server's port (MYLAB_SMTP_PORT). It defaults to the usual
	// port of the TLS mode: 587 for starttls, 465 for tls and 25 for none.
	Port int
	// Username and Password are what the master signs in with
	// (MYLAB_SMTP_USERNAME, MYLAB_SMTP_PASSWORD). Either both are set, or
	// neither is and the master doesn't sign in.
	Username string
	Password secret.Value
	// TLS is SMTPStartTLS, SMTPTLS or SMTPNoTLS (MYLAB_SMTP_TLS).
	TLS string
}

// Development reports whether the master runs in development mode.
func (c *Config) Development() bool {
	return c.Env == Development
}

// ServesTLS reports whether the master terminates TLS itself.
func (c *Config) ServesTLS() bool {
	return c.TLSCertFile != ""
}

// Origins returns the browser origins allowed on the WebSocket and SSE
// endpoints, without duplicates: the master's own, which are those of the
// public URL and of the frontend URL, where the web UI is, then
// AllowedOrigins.
func (c *Config) Origins() []string {
	var origins []string
	add := func(o string) {
		if !slices.Contains(origins, o) {
			origins = append(origins, o)
		}
	}
	for _, u := range []*url.URL{c.PublicURL, c.FrontendURL} {
		if u != nil {
			add(origin(u))
		}
	}
	for _, o := range c.AllowedOrigins {
		add(o)
	}
	return origins
}

// Load reads the configuration through lookup and validates it. It returns
// the configuration, and warnings about problems that development mode
// tolerates. When anything is wrong, it returns an *Error that lists every
// problem instead.
func Load(lookup Lookup) (*Config, []string, error) {
	// The variables are read and checked in the order of DESIGN §4's
	// table, which is the order the problems are listed in.
	r := NewReader(lookup)
	c := &Config{}

	c.Env = readEnv(r)
	dev := c.Development()

	c.ListenAddr = r.String("MYLAB_LISTEN_ADDR", defaultListenAddr)
	if _, port, err := net.SplitHostPort(c.ListenAddr); err != nil || !validPort(port) {
		r.Problemf("MYLAB_LISTEN_ADDR", "invalid address %q: want host:port, such as :8080 or 127.0.0.1:8080", c.ListenAddr)
	}

	c.PublicURL = r.URL("MYLAB_PUBLIC_URL", nil)
	if !r.IsSet("MYLAB_PUBLIC_URL") {
		r.Problemf("MYLAB_PUBLIC_URL", "required: the master's external base URL, such as https://mylab.example.com")
	}
	c.FrontendURL = r.URL("MYLAB_FRONTEND_URL", cloneURL(c.PublicURL))
	c.WorkerURL = r.URL("MYLAB_WORKER_URL", cloneURL(c.PublicURL))
	if !dev {
		checkHTTPS(r, c)
	}

	c.TLSCertFile = r.String("MYLAB_TLS_CERT_FILE", "")
	c.TLSKeyFile = r.String("MYLAB_TLS_KEY_FILE", "")
	c.TLSBehindProxy = r.Bool("MYLAB_TLS_BEHIND_PROXY", false)
	checkTLS(r, c, dev)

	c.TrustedProxies = r.Prefixes("MYLAB_TRUSTED_PROXIES")

	c.DataDir = readDataDir(r, dev)
	c.RunsDir = readRunsDir(r, dev, c.DataDir)

	c.KEK, c.PreviousKEKs = readKEKs(r, dev)

	c.SetupToken = readSetupToken(r)

	c.SMTP, c.MailFrom = readEmail(r, dev)

	c.SessionIdleTimeout = r.Duration("MYLAB_SESSION_IDLE_TIMEOUT", defaultSessionIdleTimeout)
	c.SessionMaxAge = r.Duration("MYLAB_SESSION_MAX_AGE", defaultSessionMaxAge)
	c.MFARequired = r.Bool("MYLAB_MFA_REQUIRED", false)

	c.AllowedOrigins = Parse(r, "MYLAB_ALLOWED_ORIGINS", nil, parseOrigins)

	c.RunnerUIDs = readRunnerUIDs(r)
	c.RunMaxDuration = r.Duration("MYLAB_RUN_MAX_DURATION", defaultRunMaxDuration)
	if c.RunMaxDuration < minRunMaxDuration {
		r.Problemf("MYLAB_RUN_MAX_DURATION", "%s is too short: want at least %s, the shortest timeout of a run",
			c.RunMaxDuration, minRunMaxDuration)
	}

	c.DeployDefaultTimeout = r.Duration("MYLAB_DEPLOY_DEFAULT_TIMEOUT", defaultDeployTimeout)
	if t := c.DeployDefaultTimeout; t < minDeployTimeout || t > maxDeployTimeout || t%time.Second != 0 {
		r.Problemf("MYLAB_DEPLOY_DEFAULT_TIMEOUT", "%s isn't a whole number of seconds from %s to %s, as a deployment's "+
			"timeout is", t, minDeployTimeout, maxDeployTimeout)
	}

	c.WorkerBinariesDir = r.String("MYLAB_WORKER_BINARIES_DIR", defaultWorkerBinariesDir)
	if !filepath.IsAbs(c.WorkerBinariesDir) {
		r.Problemf("MYLAB_WORKER_BINARIES_DIR", "%q isn't an absolute path", c.WorkerBinariesDir)
	}
	c.CLIBinariesDir = r.String("MYLAB_CLI_BINARIES_DIR", defaultCLIBinariesDir)
	if !filepath.IsAbs(c.CLIBinariesDir) {
		r.Problemf("MYLAB_CLI_BINARIES_DIR", "%q isn't an absolute path", c.CLIBinariesDir)
	}
	c.WorkerImage = r.String("MYLAB_WORKER_IMAGE", DefaultWorkerImage)
	if !imageRepository.MatchString(c.WorkerImage) {
		r.Problemf("MYLAB_WORKER_IMAGE", "%q isn't an image's repository without a tag, such as %s", c.WorkerImage,
			DefaultWorkerImage)
	}
	if u := r.URL("MYLAB_SOURCE_URL", nil); u != nil {
		c.SourceURL = u.String()
	}
	c.DocsDir = r.String("MYLAB_DOCS_DIR", defaultDocsDir)
	if !filepath.IsAbs(c.DocsDir) {
		r.Problemf("MYLAB_DOCS_DIR", "%q isn't an absolute path", c.DocsDir)
	}
	c.DocsFixtures = r.Bool("MYLAB_DOCS_FIXTURES", false)
	if c.DocsFixtures && !dev {
		r.Problemf("MYLAB_DOCS_FIXTURES", "the docs' test fixtures are for development only: unset it, or set MYLAB_ENV=development")
	}

	c.RunRetention = r.Duration("MYLAB_RUN_RETENTION", defaultRunRetention)
	c.AuditRetention = r.Duration("MYLAB_AUDIT_RETENTION", defaultAuditRetention)
	c.AlertsInterval = r.Duration("MYLAB_ALERTS_INTERVAL", defaultAlertsInterval)
	if c.AlertsInterval < time.Second {
		r.Problemf("MYLAB_ALERTS_INTERVAL", "%s is too short: want at least 1s", c.AlertsInterval)
	}
	c.AlertsRetention = r.Duration("MYLAB_ALERTS_RETENTION", c.AuditRetention)
	c.AlertsDurationScale = Parse(r, "MYLAB_ALERTS_DURATION_SCALE", 1.0, parseScale)
	c.LogDownloadMaxBytes = Parse(r, "MYLAB_LOG_DOWNLOAD_MAX_BYTES", int64(defaultLogDownloadMax), parseByteCount)
	c.ContainerSessionIdleTimeout = r.Duration("MYLAB_CONTAINER_SESSION_IDLE_TIMEOUT", defaultSessionIdle)
	c.ContainerSessionMaxDuration = r.Duration("MYLAB_CONTAINER_SESSION_MAX_DURATION", defaultSessionMax)
	c.ServerExecTimeout = Parse(r, "MYLAB_SERVER_EXEC_TIMEOUT", DefaultServerExecTimeout, parseServerExecTimeout)

	c.LogLevel = Parse(r, "MYLAB_LOG_LEVEL", slog.LevelInfo, logging.ParseLevel)
	c.LogFormat = Parse(r, "MYLAB_LOG_FORMAT", logging.FormatJSON, logging.ParseFormat)

	if err := r.Err(); err != nil {
		return nil, nil, err
	}
	return c, r.Warnings(), nil
}

// LoadDataDir reads and checks only MYLAB_ENV and MYLAB_DATA_DIR, for the
// commands that work on the database without serving. It returns the data
// directory, and warnings and errors as Load does.
func LoadDataDir(lookup Lookup) (string, []string, error) {
	r := NewReader(lookup)
	dir := readDataDir(r, readEnv(r) == Development)
	if err := r.Err(); err != nil {
		return "", nil, err
	}
	return dir, r.Warnings(), nil
}

// LoadRunnerPool reads only MYLAB_RUNS_DIR and MYLAB_RUNNER_UIDS, for the
// kill helper (mylab-master internal kill-uid), which runs as a run's uid
// with the environment that the master gives it. It checks their syntax,
// and not the rules that only the master can check, which it checked when
// it loaded them: the runs dir's mode, and that no uid is the master's.
func LoadRunnerPool(lookup Lookup) (runsDir string, uids []int, err error) {
	r := NewReader(lookup)
	runsDir = r.String("MYLAB_RUNS_DIR", defaultRunsDir)
	checkRunsDirPath(r, runsDir)
	uids = Parse(r, "MYLAB_RUNNER_UIDS", defaultUIDs(), parseRunnerUIDs)
	if err := r.Err(); err != nil {
		return "", nil, err
	}
	return runsDir, uids, nil
}

// readEnv reads MYLAB_ENV. An invalid value is a problem, and reads as
// Production, so that the other variables are checked by the stricter
// rules.
func readEnv(r *Reader) string {
	env := r.String("MYLAB_ENV", Production)
	if env != Production && env != Development {
		r.Problemf("MYLAB_ENV", "invalid value %q: want %s or %s", env, Production, Development)
		return Production
	}
	return env
}

// readDataDir reads MYLAB_DATA_DIR, and checks the directory.
func readDataDir(r *Reader, dev bool) string {
	dir := filepath.Clean(r.String("MYLAB_DATA_DIR", defaultDataDir))
	checkDataDir(r, dir, dev)
	return dir
}

// readRunsDir reads MYLAB_RUNS_DIR, and checks the path and the directory.
// The runs dir and the data dir can't hold each other: run uids can't
// traverse the data dir, and the runner deletes what it finds in the runs
// dir.
func readRunsDir(r *Reader, dev bool, dataDir string) string {
	const name = "MYLAB_RUNS_DIR"
	dir := r.String(name, defaultRunsDir)
	if !checkRunsDirPath(r, dir) {
		return dir
	}
	switch dataDir = absPath(dataDir); {
	case within(dir, dataDir):
		r.Problemf(name, "%s is in MYLAB_DATA_DIR, which run uids can't traverse: give the runs a directory of their own", dir)
		return dir
	case within(dataDir, dir):
		r.Problemf(name, "%s holds MYLAB_DATA_DIR: give the runs a directory of their own", dir)
		return dir
	}
	report := r.Problemf
	if dev {
		report = r.Warnf
	}
	if len(dir) > MaxRunsDirLen {
		report(name, "%s is %d bytes long, more than %d: the SSH control sockets in the runs' workspaces "+
			"would be too long for a socket's path, so every SSH connection would fail", dir, len(dir), MaxRunsDirLen)
	}
	checkRunsDir(r, dir, dev)
	return dir
}

// checkRunsDirPath checks that dir is an absolute, clean path of the
// characters that runsDirPath allows, and reports whether it is.
func checkRunsDirPath(r *Reader, dir string) bool {
	if !runsDirPath.MatchString(dir) || filepath.Clean(dir) != dir {
		r.Problemf("MYLAB_RUNS_DIR", "invalid path %q: want an absolute path, without . or .. elements, "+
			"of letters, digits, '.', '_', '-' and '/', such as %s", dir, defaultRunsDir)
		return false
	}
	return true
}

// readRunnerUIDs reads MYLAB_RUNNER_UIDS, whose uids can't be the master's
// own uid or gid: a run's gid is its uid.
func readRunnerUIDs(r *Reader) []int {
	const name = "MYLAB_RUNNER_UIDS"
	uids := Parse(r, name, defaultUIDs(), parseRunnerUIDs)
	for _, uid := range uids {
		switch uid {
		case os.Getuid():
			r.Problemf(name, "uid %d is the master's own uid: give the runs uids that nothing else uses", uid)
		case os.Getgid():
			r.Problemf(name, "uid %d is the master's gid, and a run's gid is its uid: give the runs uids that nothing else uses", uid)
		}
	}
	return uids
}

// defaultUIDs returns the uids of defaultRunnerUIDs.
func defaultUIDs() []int {
	uids, err := parseRunnerUIDs(defaultRunnerUIDs)
	if err != nil {
		panic(err) // the default is valid
	}
	return uids
}

// parseRunnerUIDs parses a list of uids: a range, such as 20001-20004, or
// comma-separated uids and ranges, such as 20001,20003-20004. A uid is a
// decimal number from 1 to 2147483647. The list has at most MaxRunnerUIDs
// uids, each once.
func parseRunnerUIDs(s string) ([]int, error) {
	var uids []int
	seen := make(map[int]bool)
	for item := range strings.SplitSeq(s, ",") {
		item = strings.TrimSpace(item)
		lo, hi, isRange := strings.Cut(item, "-")
		first, err := parseUID(item, strings.TrimSpace(lo))
		if err != nil {
			return nil, err
		}
		last := first
		if isRange {
			if last, err = parseUID(item, strings.TrimSpace(hi)); err != nil {
				return nil, err
			}
			if last < first {
				return nil, fmt.Errorf("invalid range %q: the first uid is above the last", item)
			}
		}
		if last-first >= MaxRunnerUIDs-len(uids) {
			return nil, fmt.Errorf("%q lists more than %d uids", s, MaxRunnerUIDs)
		}
		for uid := first; uid <= last; uid++ {
			if seen[uid] {
				return nil, fmt.Errorf("uid %d is listed twice", uid)
			}
			seen[uid] = true
			uids = append(uids, uid)
		}
	}
	return uids, nil
}

// parseUID parses a uid of the item of a uid list.
func parseUID(item, s string) (int, error) {
	n, err := strconv.ParseUint(s, 10, 31)
	switch {
	case err != nil:
		return 0, fmt.Errorf("invalid uid list item %q: want a uid, such as 20001, or a range, such as 20001-20004", item)
	case n == 0:
		return 0, fmt.Errorf("invalid uid list item %q: uid 0 is root", item)
	}
	return int(n), nil
}

// readSetupToken reads MYLAB_SETUP_TOKEN, which must be a setup token when
// it's set: mlb_ and the base32 of 32 bytes, as token.New makes them. The
// problem never quotes the value, which is a secret.
func readSetupToken(r *Reader) secret.Value {
	const name = "MYLAB_SETUP_TOKEN"
	v, ok := r.value(name)
	if !ok {
		return secret.Value{}
	}
	source := name
	if r.get(name) == "" {
		source = name + "_FILE"
	}
	if !token.Setup.Valid([]byte(v)) {
		r.Problemf(source, "the value isn't a setup token: want %s followed by %d characters of a to z and 2 to 7; "+
			"leave it unset for the master to generate one", token.Setup, token.Len-len(token.Setup))
		return secret.Value{}
	}
	return secret.FromString(v)
}

// emailVariables are the variables that set up email: with none of them, the
// master runs without email.
var emailVariables = []string{
	"MYLAB_SMTP_HOST", "MYLAB_MAIL_FROM", "MYLAB_SMTP_PORT", "MYLAB_SMTP_TLS", "MYLAB_SMTP_USERNAME", "MYLAB_SMTP_PASSWORD",
}

// EmailConfigured reports whether the mail server is set up. Without one,
// the master sends no email, and refuses what needs it.
func (c *Config) EmailConfigured() bool { return c.SMTP.Host != "" }

// readEmail reads the mail server and the sender of the master's emails.
// Email is optional: with none of emailVariables set, both are zero. With
// any of them, the host and the sender are required, so that a typo or a
// forgotten variable never turns email off silently.
func readEmail(r *Reader, dev bool) (s SMTP, from string) {
	if !slices.ContainsFunc(emailVariables, r.IsSet) {
		return SMTP{}, ""
	}
	return readSMTP(r, dev), readMailFrom(r)
}

// emailRequired ends the problem of a variable that email needs, when
// others set it up.
const emailRequired = "; to run without email, unset every MYLAB_SMTP_* variable and MYLAB_MAIL_FROM"

// readSMTP reads the MYLAB_SMTP_* variables, and checks the production rule
// that email goes over TLS. The problems never quote the password.
func readSMTP(r *Reader, dev bool) SMTP {
	var s SMTP
	const hostName = "MYLAB_SMTP_HOST"
	s.Host = r.String(hostName, "")
	switch {
	case !r.IsSet(hostName):
		r.Problemf(hostName, "required: the host name or IP address of the mail server that sends the master's emails"+emailRequired)
	case s.Host != "" && !validHost(s.Host):
		r.Problemf(hostName, "invalid host %q: want a host name or IP address, such as smtp.example.com, "+
			"with no scheme or port; set the port in MYLAB_SMTP_PORT", s.Host)
	}

	port := Parse(r, "MYLAB_SMTP_PORT", 0, func(v string) (int, error) {
		n, err := strconv.ParseUint(v, 10, 16)
		if err != nil || n == 0 {
			return 0, fmt.Errorf("invalid port %q: want a number from 1 to 65535", v)
		}
		return int(n), nil
	})

	s.Username = r.String("MYLAB_SMTP_USERNAME", "")
	if v, ok := r.value("MYLAB_SMTP_PASSWORD"); ok {
		s.Password = secret.FromString(v)
	}
	userSet, passwordSet := r.IsSet("MYLAB_SMTP_USERNAME"), r.IsSet("MYLAB_SMTP_PASSWORD")
	switch {
	case userSet && !passwordSet:
		r.Problemf("MYLAB_SMTP_PASSWORD", "required when MYLAB_SMTP_USERNAME is set")
	case passwordSet && !userSet:
		r.Problemf("MYLAB_SMTP_USERNAME", "required when MYLAB_SMTP_PASSWORD is set")
	}

	s.TLS = r.String("MYLAB_SMTP_TLS", SMTPStartTLS)
	switch s.TLS {
	case SMTPStartTLS, SMTPTLS:
	case SMTPNoTLS:
		if !dev {
			r.Problemf("MYLAB_SMTP_TLS", "%s sends email in plain text, which only MYLAB_ENV=%s allows; use %s or %s",
				SMTPNoTLS, Development, SMTPStartTLS, SMTPTLS)
		}
	default:
		r.Problemf("MYLAB_SMTP_TLS", "invalid value %q: want %s, %s or %s", s.TLS, SMTPStartTLS, SMTPTLS, SMTPNoTLS)
		s.TLS = SMTPStartTLS
	}

	s.Port = port
	if s.Port == 0 {
		s.Port = defaultSMTPPorts[s.TLS]
	}
	return s
}

// readMailFrom reads MYLAB_MAIL_FROM, an email address with or without a
// display name.
func readMailFrom(r *Reader) string {
	const name = "MYLAB_MAIL_FROM"
	const example = `such as noreply@example.com or "myLab <noreply@example.com>"`
	from := r.String(name, "")
	switch {
	case !r.IsSet(name):
		r.Problemf(name, "required: the address that the master's emails come from, %s"+emailRequired, example)
	case from != "":
		if _, err := mail.ParseAddress(from); err != nil {
			r.Problemf(name, "invalid address %q: want one email address, %s", from, example)
		}
	}
	return from
}

// parseOrigins parses a comma-separated list of browser origins, such as
// https://ops.example.com,http://localhost:5173, each as ParseOrigin does.
func parseOrigins(s string) ([]string, error) {
	var origins []string
	for item := range strings.SplitSeq(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		o, err := ParseOrigin(item)
		if err != nil {
			return nil, err
		}
		origins = append(origins, o)
	}
	return origins, nil
}

// ParseOrigin parses a browser origin: an http:// or https:// URL of a
// host, with a port or without, and nothing else, such as
// https://ops.example.com. It returns it as browsers send it in Origin: the
// scheme and the host in lowercase, and the port unless it's the scheme's
// default. The streams check the Origin of a request with it too, so that
// both sides of the comparison are in that form.
func ParseOrigin(s string) (string, error) {
	u, err := url.Parse(s)
	switch {
	case err != nil:
		return "", fmt.Errorf("invalid origin %q: %w", s, errors.Unwrap(err))
	case u.Scheme != "http" && u.Scheme != "https":
		return "", fmt.Errorf("invalid origin %q: want http:// or https://", s)
	case u.Hostname() == "":
		return "", fmt.Errorf("invalid origin %q: no host", s)
	case !validHost(u.Hostname()):
		// Such as a wildcard: an origin is one host.
		return "", fmt.Errorf("invalid origin %q: invalid host", s)
	case u.Port() != "" && !validPort(u.Port()):
		return "", fmt.Errorf("invalid origin %q: invalid port", s)
	case u.User != nil || (u.Path != "" && u.Path != "/") || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.Opaque != "":
		return "", fmt.Errorf("invalid origin %q: want only a scheme, a host and a port, such as https://ops.example.com", s)
	}
	return origin(u), nil
}

// origin returns the origin of u as browsers send it in Origin: the scheme
// and the host in lowercase, and the port unless it's the scheme's default.
func origin(u *url.URL) string {
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if scheme == "http" && port == "80" || scheme == "https" && port == "443" {
		port = ""
	}
	if port != "" {
		return scheme + "://" + net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]" // an IPv6 address
	}
	return scheme + "://" + host
}

// validHost reports whether s is an IP address, or a host name: labels of
// letters, digits, hyphens and underscores, separated by dots.
func validHost(s string) bool {
	if _, err := netip.ParseAddr(s); err == nil {
		return true
	}
	for label := range strings.SplitSeq(strings.TrimSuffix(s, "."), ".") {
		if label == "" || strings.ContainsFunc(label, func(c rune) bool {
			return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_'
		}) {
			return false
		}
	}
	return true
}

// checkHTTPS checks the production rule that the master's URLs use HTTPS
// (DESIGN §6.4). A URL that defaults to the public URL is reported only
// through MYLAB_PUBLIC_URL.
func checkHTTPS(r *Reader, c *Config) {
	for _, u := range []struct {
		name string
		url  *url.URL
	}{
		{"MYLAB_PUBLIC_URL", c.PublicURL},
		{"MYLAB_FRONTEND_URL", c.FrontendURL},
		{"MYLAB_WORKER_URL", c.WorkerURL},
	} {
		explicit := u.name == "MYLAB_PUBLIC_URL" || r.IsSet(u.name)
		if u.url != nil && u.url.Scheme != "https" && explicit {
			r.Problemf(u.name, "must be an https:// URL in production; plain HTTP is allowed only with MYLAB_ENV=%s", Development)
		}
	}
}

// checkTLS checks that the TLS files come as a pair that loads, and the
// production rule that TLS is terminated either by the master or by a
// reverse proxy.
func checkTLS(r *Reader, c *Config, dev bool) {
	certSet, keySet := r.IsSet("MYLAB_TLS_CERT_FILE"), r.IsSet("MYLAB_TLS_KEY_FILE")
	switch {
	case certSet && !keySet:
		r.Problemf("MYLAB_TLS_KEY_FILE", "required when MYLAB_TLS_CERT_FILE is set")
	case keySet && !certSet:
		r.Problemf("MYLAB_TLS_CERT_FILE", "required when MYLAB_TLS_KEY_FILE is set")
	case certSet && keySet:
		// Either is empty only when reading it failed, which is reported.
		if c.TLSCertFile != "" && c.TLSKeyFile != "" {
			if _, err := tls.LoadX509KeyPair(c.TLSCertFile, c.TLSKeyFile); err != nil {
				r.Problemf("MYLAB_TLS_CERT_FILE, MYLAB_TLS_KEY_FILE", "can't load the key pair: %v", err)
			}
		}
	case !dev && !c.TLSBehindProxy:
		r.Problemf("MYLAB_TLS_CERT_FILE, MYLAB_TLS_KEY_FILE, MYLAB_TLS_BEHIND_PROXY",
			"production needs TLS: set MYLAB_TLS_CERT_FILE and MYLAB_TLS_KEY_FILE for the master to terminate TLS itself, "+
				"or set MYLAB_TLS_BEHIND_PROXY=true when a reverse proxy terminates it")
	}
}

// checkDataDir checks that dir is a directory that neither its group nor
// others can access: the database in it holds every secret, encrypted. In
// development, a missing directory is fine, as the store creates it with
// mode 0700, and a lax mode is only a warning.
func checkDataDir(r *Reader, dir string, dev bool) {
	const name = "MYLAB_DATA_DIR"
	report := r.Problemf
	if dev {
		report = r.Warnf
	}
	fi, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !dev {
			r.Problemf(name, "%s doesn't exist; create it with mode 0700", dir)
		}
	case err != nil:
		r.Problemf(name, "%v", err)
	case !fi.IsDir():
		r.Problemf(name, "%s isn't a directory", dir)
	case fi.Mode().Perm()&0o077 != 0:
		report(name, "%s has mode %#o, so its group or others can access it; run chmod 0700 %s",
			dir, uint32(fi.Mode().Perm()), dir)
	}
}

// checkRunsDir checks that dir is a directory with mode 0711 or 0701: its
// owner, the master, creates the workspaces, and run uids traverse it to
// theirs, but can't list it. In development, a missing directory is fine,
// as the runner creates it with mode 0711, and another mode is only a
// warning.
func checkRunsDir(r *Reader, dir string, dev bool) {
	const name = "MYLAB_RUNS_DIR"
	report := r.Problemf
	if dev {
		report = r.Warnf
	}
	fi, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !dev {
			r.Problemf(name, "%s doesn't exist; create it with mode 0711, owned by the master's user", dir)
		}
	case err != nil:
		r.Problemf(name, "%v", err)
	case !fi.IsDir():
		r.Problemf(name, "%s isn't a directory", dir)
	case fi.Mode().Perm() != 0o711 && fi.Mode().Perm() != 0o701:
		report(name, "%s has mode %#o: want 0711 or 0701, so that run uids can traverse it, and nothing else; run chmod 0711 %s",
			dir, uint32(fi.Mode().Perm()), dir)
	}
}

// within reports whether path is dir or is in it. Both are absolute and
// clean.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// absPath returns the absolute form of path, or path itself when the
// working directory can't be read.
func absPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// validPort reports whether port is a decimal port number.
func validPort(port string) bool {
	_, err := strconv.ParseUint(port, 10, 16)
	return err == nil
}

// cloneURL returns a copy of u, or nil for nil, so that the URLs that
// default to the public URL don't share it.
func cloneURL(u *url.URL) *url.URL {
	if u == nil {
		return nil
	}
	c := *u
	return &c
}

// parseScale parses a factor of more than 0 and at most 1, such as 0.1.
func parseScale(s string) (float64, error) {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || f <= 0 || f > 1 {
		return 0, fmt.Errorf("invalid factor %q: want a number of more than 0 and at most 1, such as 0.1", s)
	}
	return f, nil
}

// parseByteCount parses a positive number of bytes, such as 268435456.
func parseByteCount(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	switch {
	case err != nil:
		return 0, fmt.Errorf("invalid byte count %q: want a number of bytes, such as 268435456", s)
	case n <= 0:
		return 0, fmt.Errorf("invalid byte count %q: want more than zero", s)
	}
	return n, nil
}

// imageRepository is an image's repository, as a reference names it before
// its tag: an optional registry host, with an optional port, and lower-case
// path components (K8S-11).
var imageRepository = regexp.MustCompile(`^([a-zA-Z0-9.-]+(:[0-9]{1,5})?/)?[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$`)

// parseServerExecTimeout parses MYLAB_SERVER_EXEC_TIMEOUT: a duration in Go
// syntax, from a second to MaxServerExecTimeout.
func parseServerExecTimeout(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil || d < time.Second || d > MaxServerExecTimeout {
		return 0, fmt.Errorf("invalid duration %q: want Go syntax, from 1s to %s", s, MaxServerExecTimeout)
	}
	return d, nil
}
