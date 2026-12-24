package servers_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/master/servers/sshtest"
)

// reply returns a handler that answers r to any command.
func reply(r sshtest.Reply) sshtest.Handler {
	return func(string) sshtest.Reply { return r }
}

// A probe that fails says why, in the master's own words, with the host
// key when the server presented one.
func TestProbeFailures(t *testing.T) {
	e := newEnv(t)
	servers.SetTimeouts(e.s, 5*time.Second, 500*time.Millisecond, 500*time.Millisecond)
	for _, tt := range []struct {
		name string
		// set prepares the host, and the connection to it.
		set           func(h *sshtest.Server, c *servers.Connection)
		code, message string
		// presented reports whether the host presented its key.
		presented bool
	}{
		{"a closed port", func(_ *sshtest.Server, c *servers.Connection) { c.Port = sshtest.ClosedPort(t) },
			servers.ProbeUnreachable, "the server refused the connection: nothing listens on the port", false},
		{"a server that never speaks", func(h *sshtest.Server, _ *servers.Connection) { h.SetMode(sshtest.Silent) },
			servers.ProbeTimeout, "the SSH handshake didn't finish within 500ms", false},
		{"an HTTP server", func(h *sshtest.Server, _ *servers.Connection) { h.SetMode(sshtest.NotSSH) },
			servers.ProbeUnreachable, "the server didn't complete an SSH handshake: it may not be an SSH server", false},
		{"a user that the key can't sign in as", func(_ *sshtest.Server, c *servers.Connection) { c.SSHUser = "nobody" },
			servers.ProbeAuthFailed, "the server refused the SSH key for the user nobody", true},
		{"a server that hangs up on the sign-in",
			func(h *sshtest.Server, _ *servers.Connection) { h.SetMode(sshtest.DropOnSignIn) },
			servers.ProbeUnreachable, "the server closed the connection during the SSH handshake", true},
		{"a server without sessions", func(h *sshtest.Server, _ *servers.Connection) { h.SetMode(sshtest.NoSessions) },
			servers.ProbeCommandFailed, "the server refused to open a session", true},
		{"a server that never opens a session",
			func(h *sshtest.Server, _ *servers.Connection) { h.SetMode(sshtest.SilentSessions) },
			servers.ProbeTimeout, "the command didn't finish within 500ms", true},
		// The first line of the standard error that isn't blank, with its
		// printable characters alone. The status wins over the output.
		{"a command that fails", func(h *sshtest.Server, _ *servers.Connection) {
			h.Handle(reply(sshtest.Reply{
				Stdout: "web-1\nx86_64\n", Stderr: "\n \x1b[1mbash: warning\x07\r\nsecond line\n", Status: 3,
			}))
		}, servers.ProbeCommandFailed, "the command exited with status 3: [1mbash: warning", true},
		{"a command that fails without a word", func(h *sshtest.Server, _ *servers.Connection) {
			h.Handle(reply(sshtest.Reply{Stderr: " \n", Status: 1}))
		}, servers.ProbeCommandFailed, "the command exited with status 1", true},
		{"a command whose error is long", func(h *sshtest.Server, _ *servers.Connection) {
			h.Handle(reply(sshtest.Reply{Stderr: strings.Repeat("é", 300) + "\n", Status: 2}))
		}, servers.ProbeCommandFailed, "the command exited with status 2: " + strings.Repeat("é", 200) + "…", true},
		{"a command whose error is longer than the master keeps", func(h *sshtest.Server, _ *servers.Connection) {
			h.Handle(reply(sshtest.Reply{Stderr: strings.Repeat("y", 3*servers.MaxOutput), Status: 2}))
		}, servers.ProbeCommandFailed, "the command exited with status 2: " + strings.Repeat("y", 200) + "…", true},
		{"a command without an exit status", func(h *sshtest.Server, _ *servers.Connection) {
			h.Handle(reply(sshtest.Reply{Stdout: "web-1\nx86_64\n", NoStatus: true}))
		}, servers.ProbeCommandFailed, "the command ended without an exit status", true},
		{"a command that prints one line", func(h *sshtest.Server, _ *servers.Connection) {
			h.Handle(reply(sshtest.Reply{Stdout: "web-1\n"}))
		}, servers.ProbeCommandFailed,
			"the command's output doesn't end with a host name and an architecture, each on a line", true},
		{"a command whose output ends with a sentence", func(h *sshtest.Server, _ *servers.Connection) {
			h.Handle(reply(sshtest.Reply{Stdout: "web-1\nx86_64\nsee you soon\n"}))
		}, servers.ProbeCommandFailed,
			"the command's output doesn't end with a host name and an architecture, each on a line", true},
		{"a command that never ends", func(h *sshtest.Server, _ *servers.Connection) {
			h.Handle(reply(sshtest.Reply{Hang: true}))
		}, servers.ProbeTimeout, "the command didn't finish within 500ms", true},
	} {
		h := e.host()
		c := e.conn(h)
		tt.set(h, &c)
		var key ssh.PublicKey
		if tt.presented {
			key = h.HostKey()
		}
		res, err := e.s.Probe(e.ctx, e.p, c)
		checkResult(t, "Probe of "+tt.name, res, err, failed(tt.code, tt.message, key))
	}
	checkNoServers(t, e, e.p)
	checkEvents(t, e.w, e.p)
}

// The host name and the architecture are the last two lines of the output
// that aren't blank, which a noisy login shell may follow.
func TestProbeOutput(t *testing.T) {
	e := newEnv(t)
	for _, tt := range []struct {
		name  string
		reply sshtest.Reply
	}{
		{"a noisy login shell", sshtest.Reply{
			Stdout: "Welcome to Ubuntu 24.04\r\n\r\n  web-1 \r\n\taarch64\r\n\r\n", Stderr: "mesg: ttyname failed\n",
		}},
		{"an output longer than the master keeps", sshtest.Reply{
			Stdout: strings.Repeat("a line of the message of the day\n", servers.MaxOutput) + "web-1\naarch64\n",
		}},
	} {
		h := e.host()
		h.Handle(reply(tt.reply))
		res, err := e.s.Probe(e.ctx, e.p, e.conn(h))
		checkResult(t, "Probe of "+tt.name, res, err, succeeded("web-1", "aarch64", h.HostKey()))
	}
}

// The end of the request's context ends a connection in any phase: the
// call returns the context's cause, and saves nothing.
func TestContextEnd(t *testing.T) {
	e := newEnv(t)
	hw := e.host()
	web := e.create("web", hw)
	cause := errors.New("the test ends the context")

	phases := []struct {
		name string
		// end makes h end the context with cancel, in the phase.
		end func(h *sshtest.Server, cancel context.CancelCauseFunc)
	}{
		// The host runs its hooks before it says anything.
		{"during the handshake", func(h *sshtest.Server, cancel context.CancelCauseFunc) {
			h.OnConnect(once(func() { cancel(cause) }))
		}},
		{"during the command", func(h *sshtest.Server, cancel context.CancelCauseFunc) {
			h.Handle(func(string) sshtest.Reply {
				cancel(cause)
				return sshtest.Reply{Hang: true}
			})
		}},
	}
	calls := []struct {
		name string
		// host returns the host that the call connects to.
		host func() *sshtest.Server
		call func(ctx context.Context, h *sshtest.Server) error
	}{
		{"Probe", e.host, func(ctx context.Context, h *sshtest.Server) error {
			res, err := e.s.Probe(ctx, e.p, e.conn(h))
			if res != (servers.Result{}) {
				t.Errorf("Probe = %s, want none", show(res))
			}
			return err
		}},
		{"Create", e.host, func(ctx context.Context, h *sshtest.Server) error {
			srv, err := e.s.Create(ctx, e.p, servers.NewServer{Name: "db", Connection: e.conn(h)})
			if srv != (servers.Server{}) {
				t.Errorf("Create = %s, want none", show(srv))
			}
			return err
		}},
		{"a move", e.host, func(ctx context.Context, h *sshtest.Server) error {
			_, err := e.s.Update(ctx, e.p, web.ID, servers.Update{Port: ptr(h.Port())})
			return err
		}},
		{"a change of the user", func() *sshtest.Server { return hw }, func(ctx context.Context, _ *sshtest.Server) error {
			_, err := e.s.Update(ctx, e.p, web.ID, servers.Update{SSHUser: ptr("deploy")})
			return err
		}},
		{"Ping", func() *sshtest.Server { return hw }, func(ctx context.Context, _ *sshtest.Server) error {
			res, err := e.s.Ping(ctx, e.p, web.ID)
			if res != (servers.Result{}) {
				t.Errorf("Ping = %s, want none", show(res))
			}
			return err
		}},
	}
	hw.Authorize("deploy", e.pub)
	for _, phase := range phases {
		for _, c := range calls {
			h := c.host()
			ctx, cancel := context.WithCancelCause(e.ctx)
			phase.end(h, cancel)
			if err := c.call(ctx, h); !errors.Is(err, cause) {
				t.Errorf("%s, with the context ended %s: %v, want the context's cause", c.name, phase.name, err)
			}
			cancel(nil)
			h.OnConnect(nil)
			h.Handle(sshtest.Answer("sshtest", "x86_64"))
		}
	}

	// A context that ended before: nothing connects.
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(cause)
	var connections atomic.Int32
	hw.OnConnect(func() { connections.Add(1) })
	res, err := servers.Connect(ctx, e.s, e.conn(hw), sshtest.NewHostKey(t, ssh.KeyAlgoED25519))
	if !errors.Is(err, cause) || res != (servers.Result{}) {
		t.Errorf("Connect with a context that ended = %s, %v; want the context's cause", show(res), err)
	}
	if n := connections.Load(); n != 0 {
		t.Errorf("Connect with a context that ended connected %d times", n)
	}

	checkServer(t, "Get after the ends", e.get(web.ID), nil, web)
	checkEvents(t, e.w, e.p, pinned(web.ID, e.owner.ID, web.HostKey, "first_use", ""), created(web))
}

// A ping of a server that's deleted while it connects records no pending
// key: the server doesn't exist.
func TestPingDeleted(t *testing.T) {
	e := newEnv(t)
	h := e.host()
	srv := e.create("web", h)
	h.SetHostKeys(sshtest.NewHostKey(t, ssh.KeyAlgoED25519))
	h.OnConnect(once(func() {
		if err := e.s.Delete(e.ctx, e.p, srv.ID); err != nil {
			t.Errorf("deleting the server during the ping: %v", err)
		}
	}))
	_, err := e.s.Ping(e.ctx, e.p, srv.ID)
	checkCode(t, "pinging a server deleted during the ping", err, apperr.NotFound, "server_not_found")
	checkEvents(t, e.w, e.p,
		deleted(srv, e.owner.ID), pinned(srv.ID, e.owner.ID, srv.HostKey, "first_use", ""), created(srv))
}

// keyTypes are the types of the host keys that the master pins, strongest
// first.
var keyTypes = []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA521, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA256, ssh.KeyAlgoRSA}

// A probe pins the strongest key that the server has. A later connection
// asks for the pinned key's type first: a server that gains a stronger key
// keeps presenting the pinned one.
func TestHostKeyTypes(t *testing.T) {
	e := newEnv(t)
	keys := map[string]ssh.Signer{}
	for _, typ := range keyTypes {
		keys[typ] = sshtest.NewHostKey(t, typ)
	}
	h := e.host()
	for i := range keyTypes {
		// The host has the keys of the types from the ith, the strongest
		// last.
		var has []ssh.Signer
		for _, typ := range slices.Backward(keyTypes[i:]) {
			has = append(has, keys[typ])
		}
		h.SetHostKeys(has...)
		res, err := e.s.Probe(e.ctx, e.p, e.conn(h))
		checkResult(t, "Probe of a host whose strongest key is "+keyTypes[i], res, err,
			succeeded("sshtest", "x86_64", keys[keyTypes[i]].PublicKey()))
	}

	for _, typ := range keyTypes {
		h := e.host()
		only := sshtest.NewHostKey(t, typ)
		h.SetHostKeys(only)
		srv := e.create(typ, h)
		if want := hostKey(only.PublicKey()); srv.HostKey != want || want.Type != typ {
			t.Errorf("the server pins %s, want %s", show(srv.HostKey), show(want))
		}
		// The host gains a key of each other type, which it lists first.
		var gained []ssh.Signer
		for _, other := range keyTypes {
			if other != typ {
				gained = append(gained, sshtest.NewHostKey(t, other))
			}
		}
		h.SetHostKeys(append(gained, only)...)
		res, err := e.s.Ping(e.ctx, e.p, srv.ID)
		checkResult(t, "Ping of the server that pins "+typ, res, err, succeeded("sshtest", "x86_64", only.PublicKey()))
	}
}

// A connection offers the host key algorithms of the pinned key first, and
// never ssh-rsa, whose signatures are SHA-1.
func TestHostKeyAlgorithms(t *testing.T) {
	const (
		ed25519 = ssh.KeyAlgoED25519
		p521    = ssh.KeyAlgoECDSA521
		p384    = ssh.KeyAlgoECDSA384
		p256    = ssh.KeyAlgoECDSA256
		rsa512  = ssh.KeyAlgoRSASHA512
		rsa256  = ssh.KeyAlgoRSASHA256
	)
	all := []string{ed25519, p521, p384, p256, rsa512, rsa256}
	for _, tt := range []struct {
		// pinned is the type of the pinned key, or "" for none.
		pinned string
		want   []string
	}{
		{"", all},
		{ssh.KeyAlgoED25519, all},
		{ssh.KeyAlgoECDSA521, []string{p521, ed25519, p384, p256, rsa512, rsa256}},
		{ssh.KeyAlgoECDSA384, []string{p384, ed25519, p521, p256, rsa512, rsa256}},
		{ssh.KeyAlgoECDSA256, []string{p256, ed25519, p521, p384, rsa512, rsa256}},
		{ssh.KeyAlgoRSA, []string{rsa512, rsa256, ed25519, p521, p384, p256}},
	} {
		var pinned ssh.PublicKey
		if tt.pinned != "" {
			pinned = sshtest.NewHostKey(t, tt.pinned).PublicKey()
		}
		if got := servers.HostKeyAlgorithms(pinned); !slices.Equal(got, tt.want) {
			t.Errorf("HostKeyAlgorithms(%q) = %q, want %q", tt.pinned, got, tt.want)
		}
	}
	// The calls leave the default as it was.
	if got := servers.HostKeyAlgorithms(nil); !slices.Equal(got, all) {
		t.Errorf("HostKeyAlgorithms(nil) = %q at the end, want %q", got, all)
	}
}

func TestParseOutput(t *testing.T) {
	a := func(n int) string { return strings.Repeat("a", n) }
	for _, tt := range []struct {
		out string
		// hostname and arch are what ParseOutput returns, or "" when it
		// refuses the output.
		hostname, arch string
	}{
		{"web-1\nx86_64\n", "web-1", "x86_64"},
		{"web-1\nx86_64", "web-1", "x86_64"},
		{"web-1\r\nx86_64\r\n", "web-1", "x86_64"},
		{"Last login: today\n\n  web-1\t\n x86_64 \n\n\n", "web-1", "x86_64"},
		{"wéb\naarch64\n", "wéb", "aarch64"},
		{a(253) + "\n" + a(64) + "\n", a(253), a(64)},
		{a(254) + "\nx86_64\n", "", ""},
		{"web-1\n" + a(65) + "\n", "", ""},
		{"", "", ""},
		{"\n \n", "", ""},
		{"x86_64\n", "", ""},
		{"web 1\nx86_64\n", "", ""},
		{"web-1\nx86 64\n", "", ""},
		{"web\x00-1\nx86_64\n", "", ""},
		{"web-1\nx86_64\x1b\n", "", ""},
		{"\xff\nx86_64\n", "", ""},
	} {
		hostname, arch, ok := servers.ParseOutput([]byte(tt.out))
		if hostname != tt.hostname || arch != tt.arch || ok != (tt.hostname != "") {
			t.Errorf("ParseOutput(%q) = %q, %q, %t; want %q, %q", tt.out, hostname, arch, ok, tt.hostname, tt.arch)
		}
	}
}

func TestFirstLine(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"", ""},
		{"\n \n\t\r\n", ""},
		{"  sh: 1: hostname: not found  \nsecond\n", "sh: 1: hostname: not found"},
		{"\x00\x01\n\x7fnext", "next"},
		{"\x1b[31merror\x1b[0m\x07\r\n", "[31merror[0m"},
		{"a\tb\n", "ab"},
		{"\xffbad\n", "�bad"},
		{strings.Repeat("é", 200), strings.Repeat("é", 200)},
		{strings.Repeat("é", 201) + "\n", strings.Repeat("é", 200) + "…"},
	} {
		if got := servers.FirstLine([]byte(tt.in)); got != tt.want {
			t.Errorf("FirstLine(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// A failed TCP connection is classified by the error's type, never by its
// text.
func TestDialFailure(t *testing.T) {
	dial := func(err error) error { return &net.OpError{Op: "dial", Net: "tcp", Err: err} }
	connect := func(errno syscall.Errno) error { return dial(os.NewSyscallError("connect", errno)) }
	for _, tt := range []struct {
		name          string
		err           error
		code, message string
	}{
		{"a name that doesn't resolve", dial(&net.DNSError{Err: "no such host", Name: "web.example", IsNotFound: true}),
			servers.ProbeUnreachable, "the address doesn't resolve"},
		{"a DNS server that doesn't answer", dial(&net.DNSError{Err: "i/o timeout", Name: "web.example", IsTimeout: true}),
			servers.ProbeTimeout, "the DNS lookup of the address timed out"},
		{"a server that doesn't answer", dial(os.ErrDeadlineExceeded),
			servers.ProbeTimeout, "the server didn't accept the connection within 10s"},
		{"a connection that times out", connect(syscall.ETIMEDOUT),
			servers.ProbeTimeout, "the server didn't accept the connection within 10s"},
		{"a closed port", connect(syscall.ECONNREFUSED),
			servers.ProbeUnreachable, "the server refused the connection: nothing listens on the port"},
		{"a host without a route", connect(syscall.EHOSTUNREACH),
			servers.ProbeUnreachable, "the master can't connect to the server"},
		{"another error", errors.New("connection refused"),
			servers.ProbeUnreachable, "the master can't connect to the server"},
	} {
		want := &servers.ProbeError{Code: tt.code, Message: tt.message}
		if got := servers.DialFailure(tt.err); !reflect.DeepEqual(got, want) {
			t.Errorf("DialFailure of %s = %+v, want %+v", tt.name, got, want)
		}
	}
}

// A failed SSH handshake is classified by the time, what the host key
// callback saw and the error's type, never by its text. Whatever the
// error, a handshake that ends past its deadline timed out.
func TestHandshakeFailure(t *testing.T) {
	// The errors as the SSH package returns them.
	read := func(err error) error {
		return fmt.Errorf("ssh: handshake failed: %w", &net.OpError{Op: "read", Net: "tcp", Err: err})
	}
	timeout, reset := read(os.ErrDeadlineExceeded), read(os.NewSyscallError("read", syscall.ECONNRESET))
	eof := fmt.Errorf("ssh: handshake failed: %w", io.EOF)
	refused := errors.New("ssh: handshake failed: ssh: unable to authenticate, attempted methods [none publickey]")
	past, future := time.Now().Add(-time.Second), time.Now().Add(time.Hour)
	const (
		timedOut = "the SSH handshake didn't finish within 15s"
		closed   = "the server closed the connection during the SSH handshake"
	)
	for _, tt := range []struct {
		name          string
		err           error
		accepted      bool
		deadline      time.Time
		code, message string
	}{
		{"a read that timed out", timeout, true, future, servers.ProbeTimeout, timedOut},
		{"a read that timed out, before the host key", timeout, false, future, servers.ProbeTimeout, timedOut},
		{"an end past the deadline", eof, true, past, servers.ProbeTimeout, timedOut},
		{"a refusal past the deadline", refused, true, past, servers.ProbeTimeout, timedOut},
		{"an end before the host key", eof, false, future, servers.ProbeUnreachable,
			"the server didn't complete an SSH handshake: it may not be an SSH server"},
		{"an end", eof, true, future, servers.ProbeUnreachable, closed},
		{"a reset", reset, true, future, servers.ProbeUnreachable, closed},
		{"a refusal", refused, true, future, servers.ProbeAuthFailed, "the server refused the SSH key for the user root"},
	} {
		want := &servers.ProbeError{Code: tt.code, Message: tt.message}
		if got := servers.HandshakeFailure(tt.err, tt.accepted, tt.deadline); !reflect.DeepEqual(got, want) {
			t.Errorf("HandshakeFailure of %s = %+v, want %+v", tt.name, got, want)
		}
	}
}

// The command's standard error keeps its start, and its standard output
// its end, however the writes cut them.
func TestBuffers(t *testing.T) {
	if servers.MaxOutput != 4<<10 {
		t.Errorf("MaxOutput = %d, want 4 KiB", servers.MaxOutput)
	}
	data := make([]byte, 3*servers.MaxOutput+123)
	_, _ = rand.NewChaCha8([32]byte{}).Read(data)
	write := func(b servers.Buffer, data []byte, size int) {
		t.Helper()
		for chunk := range slices.Chunk(data, size) {
			if n, err := b.Write(chunk); n != len(chunk) || err != nil {
				t.Fatalf("Write of %d bytes = %d, %v", len(chunk), n, err)
			}
		}
	}
	for _, n := range []int{0, 10, servers.MaxOutput, len(data)} {
		data := data[:n]
		head, tail := data[:min(n, servers.MaxOutput)], data[n-min(n, servers.MaxOutput):]
		for _, size := range []int{1, 7, 1000, servers.MaxOutput - 1, servers.MaxOutput, servers.MaxOutput + 1, len(data)} {
			h, tb := servers.HeadBuffer(), servers.TailBuffer()
			write(h, data, max(size, 1))
			write(tb, data, max(size, 1))
			if !bytes.Equal(h.Bytes(), head) {
				t.Errorf("the head buffer of %d bytes written %d at a time kept %d bytes, not the first %d",
					n, size, len(h.Bytes()), len(head))
			}
			if !bytes.Equal(tb.Bytes(), tail) {
				t.Errorf("the tail buffer of %d bytes written %d at a time kept %d bytes, not the last %d",
					n, size, len(tb.Bytes()), len(tail))
			}
		}
	}
}

func TestNormalizeAddress(t *testing.T) {
	a := func(n int) string { return strings.Repeat("a", n) }
	for _, tt := range []struct{ in, want string }{
		{"10.0.0.11", "10.0.0.11"},
		{"::1", "::1"},
		{"2001:DB8:0:0::1", "2001:db8::1"},
		{"::FFFF:10.0.0.1", "::ffff:10.0.0.1"},
		{"vm-1", "vm-1"},
		{"VM-1.Example.COM", "vm-1.example.com"},
		{"AZ.Example", "az.example"},
		{"1.example", "1.example"},
		{"vm.0xg", "vm.0xg"},
		{a(63) + ".example", a(63) + ".example"},
		{a(63) + "." + a(63) + "." + a(63) + "." + a(61), a(63) + "." + a(63) + "." + a(63) + "." + a(61)},
	} {
		got, err := servers.NormalizeAddress(tt.in)
		if got != tt.want || err != nil {
			t.Errorf("NormalizeAddress(%q) = %q, %v; want %q", tt.in, got, err, tt.want)
		}
	}
	for _, in := range []string{
		"", " ", "vm-1 ", " vm-1", "vm-1.", ".vm-1", "vm..1", "-vm", "vm-", "vm_1", "vm-1:22", "ssh://vm-1",
		"root@vm-1", "[::1]", "[::1]:22", "10.0.0.256", "10.0.0", "010.0.0.1", "example.123", "10.0.0.0x1",
		"vm.0x", "vm.0XFF", "wéb", "Kelvin", "vm\x00", a(64) + ".example",
		a(63) + "." + a(63) + "." + a(63) + "." + a(62),
	} {
		_, err := servers.NormalizeAddress(in)
		checkError(t, "NormalizeAddress("+in+")", err, apperr.Validation, "validation_failed",
			"body.address: isn't an IP address or a DNS name of up to 253 characters, without a scheme or a port")
	}
	_, err := servers.NormalizeAddress("fe80::1%en0")
	checkError(t, "NormalizeAddress of an address with a zone", err, apperr.Validation, "validation_failed",
		"body.address: has an IPv6 zone")
}

func TestLimits(t *testing.T) {
	connect, handshake, command := servers.Timeouts(servers.New(nil, nil, nil, nil))
	if connect != 10*time.Second || handshake != 15*time.Second || command != 20*time.Second {
		t.Errorf("the limits are %v to connect, %v for the handshake and %v for the command; want 10s, 15s and 20s",
			connect, handshake, command)
	}
	if servers.Command != "hostname && uname -m" || sshtest.Command != servers.Command {
		t.Errorf("Command = %q, and sshtest answers %q", servers.Command, sshtest.Command)
	}
}
