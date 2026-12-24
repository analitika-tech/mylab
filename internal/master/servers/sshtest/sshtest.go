// Package sshtest provides an SSH server for tests, in process, on a port of
// 127.0.0.1: a server to probe and ping, whose host keys, users and answers
// the test sets, and changes as it goes.
package sshtest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"net"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// Command is the command that the default handler answers: the one that
// the master runs.
const Command = "hostname && uname -m"

// Reply is what the server answers to a command.
type Reply struct {
	// Stdout and Stderr are what the command prints.
	Stdout, Stderr string
	// Status is the command's exit status, a uint32 as SSH sends it.
	Status uint32
	// NoStatus ends the command without an exit status.
	NoStatus bool
	// Hang makes the command never end, as long as the connection is open.
	Hang bool
}

// Handler returns the reply to a command.
type Handler func(command string) Reply

// Exec is a command that a client runs, as a StreamHandler serves it.
type Exec struct {
	// Command is the command line, and User the user who signed in.
	Command, User string
	// Stdin is what the client sends, until it closes its input.
	Stdin io.Reader
	// Stdout and Stderr reach the client.
	Stdout, Stderr io.Writer
	// Signals are the names of the signals that the client sends, such as
	// TERM.
	Signals <-chan string
	// Closed is closed once the client closes the session, or the
	// connection closes.
	Closed <-chan struct{}
}

// StreamHandler serves a command, with its input and output, as long as it
// runs, and returns its exit status, or ok false to end it without one.
type StreamHandler func(e Exec) (status uint32, ok bool)

// Mode is how the server treats a connection.
type Mode int

// The modes of a server.
const (
	// SSH serves SSH. It's the default.
	SSH Mode = iota
	// Silent accepts connections, and never says anything: the SSH
	// handshake doesn't start.
	Silent
	// NotSSH answers as an HTTP server would, and closes the connection.
	NotSSH
	// NoSessions serves SSH, but refuses to open sessions.
	NoSessions
	// SilentSessions serves SSH, but never answers a request to open a
	// session.
	SilentSessions
	// DropOnSignIn serves SSH until the client tries to sign in, and closes
	// the connection then.
	DropOnSignIn
)

// Server is an SSH server for tests. Its methods are safe for concurrent
// use.
type Server struct {
	listener net.Listener
	wg       sync.WaitGroup

	mu       sync.Mutex
	conns    map[net.Conn]bool
	closed   bool
	hostKeys []ssh.Signer
	// authorized maps a user to the public keys that may sign in as the
	// user, in SSH's wire format. anyKey lets every key sign in.
	authorized map[string]map[string]bool
	anyKey     bool
	mode       Mode
	handler    Handler
	stream     StreamHandler
	onConnect  func()
	commands   []string
	users      []string
}

// Start starts a server with a new Ed25519 host key, which answers Command
// as the host sshtest of the architecture x86_64, and lets no one sign in
// until Authorize or AuthorizeAny. It stops when the test ends.
func Start(tb testing.TB) *Server {
	tb.Helper()
	l, err := listen(tb)
	if err != nil {
		tb.Fatal(err)
	}
	s := &Server{
		listener:   l,
		conns:      map[net.Conn]bool{},
		hostKeys:   []ssh.Signer{NewHostKey(tb, ssh.KeyAlgoED25519)},
		authorized: map[string]map[string]bool{},
		handler:    Answer("sshtest", "x86_64"),
	}
	s.wg.Add(1)
	go s.serve()
	tb.Cleanup(s.Close)
	return s
}

// Answer returns the handler of a host with the name and the architecture:
// it prints them for Command, and fails any other command, as a shell
// would.
func Answer(hostname, arch string) Handler {
	return func(command string) Reply {
		if command != Command {
			return Reply{Stderr: "sh: 1: " + command + ": not found\n", Status: 127}
		}
		return Reply{Stdout: hostname + "\n" + arch + "\n"}
	}
}

// Address returns the IP address that the server listens on.
func (s *Server) Address() string {
	return s.listener.Addr().(*net.TCPAddr).IP.String()
}

// Port returns the port that the server listens on.
func (s *Server) Port() int {
	return s.listener.Addr().(*net.TCPAddr).Port
}

// HostKey returns the public key of the server's first host key: the one
// that a client sees unless it prefers another type that the server has.
func (s *Server) HostKey() ssh.PublicKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hostKeys[0].PublicKey()
}

// SetHostKeys changes the server's host keys, for the connections from now
// on, as when a host is reinstalled.
func (s *Server) SetHostKeys(keys ...ssh.Signer) {
	if len(keys) == 0 {
		panic("sshtest: a server needs a host key")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostKeys = keys
}

// Authorize lets the key sign in as the user.
func (s *Server) Authorize(user string, key ssh.PublicKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.authorized[user] == nil {
		s.authorized[user] = map[string]bool{}
	}
	s.authorized[user][string(key.Marshal())] = true
}

// AuthorizeAny lets every key sign in as any user.
func (s *Server) AuthorizeAny() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.anyKey = true
}

// SetMode changes how the server treats the connections from now on.
func (s *Server) SetMode(m Mode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mode = m
}

// Handle makes h answer the commands from now on.
func (s *Server) Handle(h Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handler = h
}

// HandleStream makes h serve the commands from now on, in place of the
// Handler, with their input and output: as for the commands on servers
// (RUN-07), which send a script on stdin. nil goes back to the Handler.
func (s *Server) HandleStream(h StreamHandler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stream = h
}

// OnConnect makes f run each time the server accepts a connection, from
// now on, before the server says anything: what f changes applies to the
// connection. nil runs nothing.
func (s *Server) OnConnect(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onConnect = f
}

// Commands returns the commands that the clients ran, in order.
func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

// Users returns the users that the clients signed in as, in order.
func (s *Server) Users() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.users...)
}

// Close stops the server, and closes its connections.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	_ = s.listener.Close()
	s.wg.Wait()
}

func (s *Server) serve() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.conns[conn] = true
		onConnect := s.onConnect
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.conns, conn)
				s.mu.Unlock()
				_ = conn.Close()
			}()
			if onConnect != nil {
				onConnect()
			}
			s.mu.Lock()
			mode, keys := s.mode, s.hostKeys
			s.mu.Unlock()
			s.handle(conn, mode, keys)
		}()
	}
}

func (s *Server) handle(conn net.Conn, mode Mode, keys []ssh.Signer) {
	switch mode {
	case Silent:
		_, _ = io.Copy(io.Discard, conn)
		return
	case NotSSH:
		_, _ = io.WriteString(conn, "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		return
	}
	config := &ssh.ServerConfig{PublicKeyCallback: s.authorize}
	if mode == DropOnSignIn {
		config.PublicKeyCallback = func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
			_ = conn.Close()
			return nil, errUnauthorized
		}
	}
	for _, k := range keys {
		config.AddHostKey(k)
	}
	sconn, chans, reqs, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	defer func() { _ = sconn.Close() }()
	s.mu.Lock()
	s.users = append(s.users, sconn.User())
	s.mu.Unlock()
	go ssh.DiscardRequests(reqs)
	var sessions sync.WaitGroup
	defer sessions.Wait()
	for nc := range chans {
		switch {
		case nc.ChannelType() != "session":
			_ = nc.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		case mode == NoSessions:
			_ = nc.Reject(ssh.Prohibited, "no sessions")
			continue
		case mode == SilentSessions:
			// The request waits until the connection closes.
			continue
		}
		ch, chReqs, err := nc.Accept()
		if err != nil {
			continue
		}
		sessions.Add(1)
		go func() {
			defer sessions.Done()
			s.session(ch, chReqs, sconn.User())
		}()
	}
}

func (s *Server) authorize(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.anyKey || s.authorized[meta.User()][string(key.Marshal())] {
		return &ssh.Permissions{}, nil
	}
	return nil, errUnauthorized
}

var errUnauthorized = errors.New("sshtest: the key may not sign in as the user")

// session serves a session channel: its first exec request, through the
// stream handler, or the handler.
func (s *Server) session(ch ssh.Channel, reqs <-chan *ssh.Request, user string) {
	defer func() { _ = ch.Close() }()
	for req := range reqs {
		if req.Type != "exec" {
			if req.WantReply {
				_ = req.Reply(false, nil)
			}
			continue
		}
		var exec struct{ Command string }
		if err := ssh.Unmarshal(req.Payload, &exec); err != nil {
			_ = req.Reply(false, nil)
			continue
		}
		_ = req.Reply(true, nil)
		s.mu.Lock()
		s.commands = append(s.commands, exec.Command)
		h, stream := s.handler, s.stream
		s.mu.Unlock()
		if stream != nil {
			serveStream(ch, reqs, stream, Exec{Command: exec.Command, User: user})
			return
		}
		r := h(exec.Command)
		if r.Hang {
			// The requests end when the channel closes, or the connection
			// does. The standard input ends at once, as the client sends
			// none.
			ssh.DiscardRequests(reqs)
			return
		}
		go ssh.DiscardRequests(reqs)
		_, _ = io.WriteString(ch, r.Stdout)
		_, _ = io.WriteString(ch.Stderr(), r.Stderr)
		if !r.NoStatus {
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{r.Status}))
		}
		return
	}
}

// serveStream serves a command through h: the channel's requests, until
// they end, are its signals.
func serveStream(ch ssh.Channel, reqs <-chan *ssh.Request, h StreamHandler, e Exec) {
	signals := make(chan string, 8)
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for r := range reqs {
			var sig struct{ Signal string }
			if r.Type == "signal" && ssh.Unmarshal(r.Payload, &sig) == nil {
				select {
				case signals <- sig.Signal:
				default:
				}
			}
			if r.WantReply {
				_ = r.Reply(false, nil)
			}
		}
	}()
	e.Stdin, e.Stdout, e.Stderr, e.Signals, e.Closed = ch, ch, ch.Stderr(), signals, closed
	if status, ok := h(e); ok {
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
	}
}

// NewHostKey returns a new host key of the type: ssh-ed25519,
// ecdsa-sha2-nistp256, ecdsa-sha2-nistp384, ecdsa-sha2-nistp521 or
// ssh-rsa, of 2048 bits.
func NewHostKey(tb testing.TB, keyType string) ssh.Signer {
	tb.Helper()
	var (
		key crypto.Signer
		err error
	)
	switch keyType {
	case ssh.KeyAlgoED25519:
		_, key, err = ed25519.GenerateKey(rand.Reader)
	case ssh.KeyAlgoECDSA256:
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case ssh.KeyAlgoECDSA384:
		key, err = ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	case ssh.KeyAlgoECDSA521:
		key, err = ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	case ssh.KeyAlgoRSA:
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	default:
		tb.Fatalf("sshtest: no host keys of the type %q", keyType)
	}
	if err != nil {
		tb.Fatal(err)
	}
	signer, err := ssh.NewSignerFromSigner(key)
	if err != nil {
		tb.Fatal(err)
	}
	return signer
}

// ClosedPort returns a port of 127.0.0.1 on which nothing listens, as far
// as anyone can tell: one that a listener had, and closed.
func ClosedPort(tb testing.TB) int {
	tb.Helper()
	l, err := listen(tb)
	if err != nil {
		tb.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		tb.Fatal(err)
	}
	return port
}

// listen listens on a new port of 127.0.0.1.
func listen(tb testing.TB) (net.Listener, error) {
	var lc net.ListenConfig
	return lc.Listen(tb.Context(), "tcp", "127.0.0.1:0")
}
