package servers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

// The limits of a connection to a server.
const (
	// ConnectTimeout limits the TCP connection.
	ConnectTimeout = 10 * time.Second
	// HandshakeTimeout limits the SSH handshake, with the authentication.
	HandshakeTimeout = 15 * time.Second
	// CommandTimeout limits the command.
	CommandTimeout = 20 * time.Second
)

// Command is the only command that the master runs on a server: it prints
// the server's host name and its architecture, each on a line. Callers
// can't give another.
const Command = "hostname && uname -m"

// maxOutput is how much of each of the command's output streams the master
// keeps: the end of the standard output, whose last lines it reads, and the
// start of the standard error, whose first line it quotes. It reads the
// rest, and drops it.
const maxOutput = 4 << 10

// maxErrorLine is how many characters of the first line of the command's
// standard error an error message quotes.
const maxErrorLine = 200

// hostKeyAlgorithms are the host key algorithms that the master offers,
// strongest first, so that the key that a probe sees, and pins, is the
// strongest that the server has.
var hostKeyAlgorithms = []string{
	ssh.KeyAlgoED25519,
	ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoECDSA384,
	ssh.KeyAlgoECDSA256,
	ssh.KeyAlgoRSASHA512,
	ssh.KeyAlgoRSASHA256,
}

// algorithmsFor returns the host key algorithms that a connection offers
// when it expects the pinned key: those of the pinned key's type first, as
// OpenSSH does with the keys of known_hosts, and then the others, in the
// order of hostKeyAlgorithms. A server that gains a stronger key keeps
// presenting the pinned one, as it does to Ansible, which reads the same
// pins. Without a pinned key, it returns hostKeyAlgorithms.
func algorithmsFor(pinned ssh.PublicKey) []string {
	if pinned == nil {
		return hostKeyAlgorithms
	}
	var first []string
	switch pinned.Type() {
	case ssh.KeyAlgoRSA:
		first = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	default:
		first = []string{pinned.Type()}
	}
	rest := slices.DeleteFunc(slices.Clone(hostKeyAlgorithms), func(a string) bool { return slices.Contains(first, a) })
	return append(first, rest...)
}

// connector makes the connections to the servers, within its limits,
// which tests shorten.
type connector struct {
	connectTimeout, handshakeTimeout, commandTimeout time.Duration
	// dialContext, when it's not nil, opens the TCP connections in place
	// of a net.Dialer: tests send them elsewhere with it.
	dialContext func(ctx context.Context, network, address string) (net.Conn, error)
}

// dial is a connection to make: where to, as whom, and which host keys to
// accept. With neither pinned nor fingerprint, it accepts any host key, as
// a probe does.
type dial struct {
	Connection
	signer ssh.Signer
	// pinned is the only host key to accept, when it's not nil.
	pinned ssh.PublicKey
	// fingerprint is the fingerprint of the only host key to accept, when
	// it's not "".
	fingerprint string
}

// outcome is how a connection went.
type outcome struct {
	Result
	// presented is the host key that the server presented, or nil when the
	// connection didn't get that far.
	presented ssh.PublicKey
	// rejected reports whether the connection refused the presented key:
	// it wasn't the pinned key, or didn't have the fingerprint.
	rejected bool
}

// hostKeys is what a connection's host key callback saw. The callback runs
// in the goroutine of the key exchange.
type hostKeys struct {
	mu        sync.Mutex
	presented ssh.PublicKey
	accepted  bool
	rejected  bool
}

// errHostKey is the error of a host key callback that refuses the key. The
// connection reads what happened from its hostKeys, not from the error,
// which the SSH package wraps.
var errHostKey = errors.New("servers: the host key isn't the expected one")

// callback returns the host key callback of the dial: it accepts the key
// that the dial accepts, and records what it saw.
func (h *hostKeys) callback(d dial) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		ok := true
		switch {
		case d.pinned != nil:
			ok = bytes.Equal(key.Marshal(), d.pinned.Marshal())
		case d.fingerprint != "":
			ok = ssh.FingerprintSHA256(key) == d.fingerprint
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		h.presented, h.accepted, h.rejected = key, ok, !ok
		if !ok {
			return errHostKey
		}
		return nil
	}
}

func (h *hostKeys) state() (presented ssh.PublicKey, accepted, rejected bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.presented, h.accepted, h.rejected
}

// connect connects to the server of the dial, signs in, and runs Command.
// A connection that fails is an outcome whose Error says why; the error is
// for the context's end alone.
func (c connector) connect(ctx context.Context, d dial) (outcome, error) {
	start := time.Now()
	out, err := c.run(ctx, d)
	if err != nil {
		return outcome{}, err
	}
	out.Latency = time.Since(start)
	if out.presented != nil {
		hk := hostKeyOf(out.presented)
		out.HostKey = &hk
	}
	out.OK = out.Error == nil
	return out, nil
}

func (c connector) run(ctx context.Context, d dial) (outcome, error) {
	open, out, err := c.open(ctx, d, time.Time{})
	if err != nil || open == nil {
		return out, err
	}
	defer open.close()
	deadline := time.Now().Add(c.commandTimeout)
	_ = open.conn.SetDeadline(deadline)
	hostname, arch, perr := c.runCommand(open.client, deadline)
	if ctx.Err() != nil {
		return outcome{}, fmt.Errorf("servers: run the command on %s: %w", open.addr, context.Cause(ctx))
	}
	out.Hostname, out.Arch, out.Error = hostname, arch, perr
	return out, nil
}

// openConn is a connection to a server, signed in.
type openConn struct {
	addr   string
	conn   net.Conn
	client *ssh.Client
	// stop stops closing the connection at the context's end.
	stop func() bool
}

// close closes the connection.
func (o *openConn) close() {
	o.stop()
	_ = o.client.Close()
	_ = o.conn.Close()
}

// open connects to the server of the dial, and signs in, within the
// connector's limits, or by the deadline, when it's set, which limits the
// TCP connection and the handshake together. A connection that fails is an
// outcome whose Error says why, without an openConn; the error is for the
// context's end alone. The context's end closes the connection, which ends
// any phase, until the openConn is closed. The connection has no deadline
// once it's open.
func (c connector) open(ctx context.Context, d dial, deadline time.Time) (*openConn, outcome, error) {
	addr := net.JoinHostPort(d.Address, strconv.Itoa(d.Port))
	dialer := net.Dialer{Timeout: c.connectTimeout, Deadline: deadline}
	dialContext := dialer.DialContext
	if c.dialContext != nil {
		dialContext = c.dialContext
	}
	conn, err := dialContext(ctx, "tcp", addr)
	if err != nil {
		if ctx.Err() != nil {
			return nil, outcome{}, fmt.Errorf("servers: connect to %s: %w", addr, context.Cause(ctx))
		}
		return nil, outcome{Result: Result{Error: c.dialFailure(err)}}, nil
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })

	hk := &hostKeys{}
	config := &ssh.ClientConfig{
		User:              d.SSHUser,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(d.signer)},
		HostKeyCallback:   hk.callback(d),
		HostKeyAlgorithms: algorithmsFor(d.pinned),
	}
	if deadline.IsZero() {
		deadline = time.Now().Add(c.handshakeTimeout)
	}
	_ = conn.SetDeadline(deadline)
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, addr, config)
	presented, accepted, rejected := hk.state()
	out := outcome{presented: presented, rejected: rejected}
	if err != nil {
		stop()
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil, outcome{}, fmt.Errorf("servers: connect to %s: %w", addr, context.Cause(ctx))
		}
		out.Error = c.handshakeFailure(err, d, presented, accepted, rejected, deadline)
		return nil, out, nil
	}
	_ = conn.SetDeadline(time.Time{})
	return &openConn{addr: addr, conn: conn, client: ssh.NewClient(sshConn, chans, reqs), stop: stop}, out, nil
}

// runCommand runs Command through the client, and returns the host name
// and the architecture that it printed. The connection's deadline ends it.
func (c connector) runCommand(client *ssh.Client, deadline time.Time) (hostname, arch string, _ *ProbeError) {
	session, err := client.NewSession()
	if err != nil {
		if !time.Now().Before(deadline) {
			return "", "", c.commandTimedOut()
		}
		return "", "", &ProbeError{Code: ProbeCommandFailed, Message: "the server refused to open a session"}
	}
	defer func() { _ = session.Close() }()
	stdout, stderr := &tailBuffer{}, &headBuffer{}
	session.Stdout, session.Stderr = stdout, stderr
	err = session.Run(Command)
	exit, exited := errors.AsType[*ssh.ExitError](err)
	switch {
	case err == nil:
	case !time.Now().Before(deadline) || isTimeout(err):
		return "", "", c.commandTimedOut()
	case exited:
		msg := "the command exited with status " + strconv.Itoa(exit.ExitStatus())
		if line := firstLine(stderr.Bytes()); line != "" {
			msg += ": " + line
		}
		return "", "", &ProbeError{Code: ProbeCommandFailed, Message: msg}
	default:
		return "", "", &ProbeError{Code: ProbeCommandFailed, Message: "the command ended without an exit status"}
	}
	hostname, arch, ok := parseOutput(stdout.Bytes())
	if !ok {
		return "", "", &ProbeError{Code: ProbeCommandFailed,
			Message: "the command's output doesn't end with a host name and an architecture, each on a line"}
	}
	return hostname, arch, nil
}

func (c connector) commandTimedOut() *ProbeError {
	return &ProbeError{Code: ProbeTimeout, Message: "the command didn't finish within " + c.commandTimeout.String()}
}

// dialFailure returns the probe error of a TCP connection that failed.
func (c connector) dialFailure(err error) *ProbeError {
	switch {
	case isDNS(err) && isTimeout(err):
		return &ProbeError{Code: ProbeTimeout, Message: "the DNS lookup of the address timed out"}
	case isDNS(err):
		return &ProbeError{Code: ProbeUnreachable, Message: "the address doesn't resolve"}
	case isTimeout(err):
		return &ProbeError{Code: ProbeTimeout,
			Message: "the server didn't accept the connection within " + c.connectTimeout.String()}
	case errors.Is(err, syscall.ECONNREFUSED):
		return &ProbeError{Code: ProbeUnreachable, Message: "the server refused the connection: nothing listens on the port"}
	}
	return &ProbeError{Code: ProbeUnreachable, Message: "the master can't connect to the server"}
}

// handshakeFailure returns the probe error of an SSH handshake that failed
// with err, from what the host key callback saw and the time. It never
// reads the error's text, which is the SSH package's.
func (c connector) handshakeFailure(err error, d dial, presented ssh.PublicKey, accepted, rejected bool, deadline time.Time) *ProbeError {
	switch {
	case rejected:
		msg := "the server presented the host key " + ssh.FingerprintSHA256(presented)
		if d.pinned != nil {
			msg += ", not the pinned " + ssh.FingerprintSHA256(d.pinned) +
				": accept the new key if the change is expected"
		} else {
			msg += ", not the expected " + d.fingerprint
		}
		return &ProbeError{Code: ProbeHostKeyChanged, Message: msg}
	case !time.Now().Before(deadline) || isTimeout(err):
		return &ProbeError{Code: ProbeTimeout,
			Message: "the SSH handshake didn't finish within " + c.handshakeTimeout.String()}
	case !accepted:
		return &ProbeError{Code: ProbeUnreachable,
			Message: "the server didn't complete an SSH handshake: it may not be an SSH server"}
	case isTransport(err):
		return &ProbeError{Code: ProbeUnreachable, Message: "the server closed the connection during the SSH handshake"}
	}
	// After the host key, the handshake only signs in.
	return &ProbeError{Code: ProbeAuthFailed, Message: "the server refused the SSH key for the user " + d.SSHUser}
}

// isTimeout reports whether err is a network operation that timed out.
func isTimeout(err error) bool {
	ne, ok := errors.AsType[net.Error](err)
	return ok && ne.Timeout()
}

// isDNS reports whether err is a failed lookup of a DNS name.
func isDNS(err error) bool {
	_, ok := errors.AsType[*net.DNSError](err)
	return ok
}

// isTransport reports whether err is the connection's failure rather than
// the server's answer.
func isTransport(err error) bool {
	_, ok := errors.AsType[net.Error](err)
	return ok || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed)
}

// parseOutput returns the host name and the architecture that Command
// printed: the last two lines that aren't blank, which a noisy login shell
// may follow. Each must be printable, without spaces.
func parseOutput(out []byte) (hostname, arch string, ok bool) {
	var lines []string
	for line := range strings.SplitSeq(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) < 2 {
		return "", "", false
	}
	hostname, arch = lines[len(lines)-2], lines[len(lines)-1]
	word := func(s string, limit int) bool {
		return len(s) <= limit && utf8.ValidString(s) &&
			!strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) })
	}
	if !word(hostname, 253) || !word(arch, 64) {
		return "", "", false
	}
	return hostname, arch, true
}

// firstLine returns the first line of out that isn't blank, with only its
// printable characters, cut to maxErrorLine characters.
func firstLine(out []byte) string {
	for line := range strings.SplitSeq(strings.ToValidUTF8(string(out), "�"), "\n") {
		line = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsPrint(r) {
				return r
			}
			return -1
		}, line))
		if line == "" {
			continue
		}
		if utf8.RuneCountInString(line) > maxErrorLine {
			line = string([]rune(line)[:maxErrorLine]) + "…"
		}
		return line
	}
	return ""
}

// headBuffer keeps the first maxOutput bytes written to it, and drops the
// rest.
type headBuffer struct {
	b []byte
}

func (h *headBuffer) Write(p []byte) (int, error) {
	if room := maxOutput - len(h.b); room > 0 {
		h.b = append(h.b, p[:min(len(p), room)]...)
	}
	return len(p), nil
}

// Bytes returns what the buffer kept.
func (h *headBuffer) Bytes() []byte {
	return h.b
}

// tailBuffer keeps the last maxOutput bytes written to it, and drops the
// rest.
type tailBuffer struct {
	b []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) > maxOutput {
		p = p[len(p)-maxOutput:]
	}
	if over := len(t.b) + len(p) - maxOutput; over > 0 {
		t.b = append(t.b[:0], t.b[over:]...)
	}
	t.b = append(t.b, p...)
	return n, nil
}

// Bytes returns what the buffer kept.
func (t *tailBuffer) Bytes() []byte {
	return t.b
}

// hostKeyOf returns the HostKey of key.
func hostKeyOf(key ssh.PublicKey) HostKey {
	return HostKey{Type: key.Type(), Fingerprint: ssh.FingerprintSHA256(key), PublicKey: publicKeyLine(key)}
}

// publicKeyLine returns key in SSH's public key format, as authorized_keys
// and known_hosts hold it: its type and its base64, without a comment.
func publicKeyLine(key ssh.PublicKey) string {
	return strings.TrimSuffix(string(ssh.MarshalAuthorizedKey(key)), "\n")
}

// parsePublicKeyLine returns the key that publicKeyLine wrote.
func parsePublicKeyLine(line string) (ssh.PublicKey, error) {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil, fmt.Errorf("servers: read the host key %q: %w", line, err)
	}
	return key, nil
}
