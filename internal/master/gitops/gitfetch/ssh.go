package gitfetch

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5/plumbing/format/pktline"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"golang.org/x/crypto/ssh"
)

// hostKeyAlgorithms are the host key algorithms that a fetch offers,
// strongest first, so that the key that it pins is the strongest that the
// server has, as the servers' probes do (RES-02).
var hostKeyAlgorithms = []string{
	ssh.KeyAlgoED25519,
	ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoECDSA384,
	ssh.KeyAlgoECDSA256,
	ssh.KeyAlgoRSASHA512,
	ssh.KeyAlgoRSASHA256,
}

// algorithmsFor returns the host key algorithms to offer when the pinned
// key is expected: its type's first, so that a server that gained a
// stronger key keeps presenting the pinned one.
func algorithmsFor(pinned ssh.PublicKey) []string {
	if pinned == nil {
		return hostKeyAlgorithms
	}
	first := []string{pinned.Type()}
	if pinned.Type() == ssh.KeyAlgoRSA {
		first = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	rest := slices.DeleteFunc(slices.Clone(hostKeyAlgorithms), func(a string) bool { return slices.Contains(first, a) })
	return append(first, rest...)
}

// hostKeys is what a handshake's host key callback saw.
type hostKeys struct {
	mu        sync.Mutex
	presented ssh.PublicKey
	accepted  bool
	rejected  bool
}

var errHostKey = errors.New("gitfetch: the host key isn't the pinned one")

// callback accepts the pinned key, or any key without one, and records
// what it saw.
func (h *hostKeys) callback(pinned ssh.PublicKey) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		ok := pinned == nil || bytes.Equal(key.Marshal(), pinned.Marshal())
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

// sshConn speaks git's upload-pack over one SSH connection: each exchange
// is a session that runs git-upload-pack, which advertises the references
// first.
type sshConn struct {
	client *ssh.Client
	host   string
	path   string
	// open is the session whose advertisement was read, and to which no
	// request went yet.
	open *sshSession
}

type sshSession struct {
	session *ssh.Session
	stdin   io.WriteCloser
	stdout  io.Reader
}

// dialSSH connects to the endpoint with the signer, accepting only the
// pinned host key, or any without one, and returns the connection and the
// host key that the server presented.
func (c *Client) dialSSH(ctx context.Context, req Request) (*sshConn, ssh.PublicKey, error) {
	ep := req.Endpoint
	if req.Credentials.Signer == nil {
		return nil, nil, fail(CodeAuthFailed, "an ssh:// repository needs an SSH key", nil)
	}
	conn, err := c.dial(ctx, ep.Address())
	if err != nil {
		return nil, nil, connectionError(ctx, ep.Host, err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	hk := &hostKeys{}
	config := &ssh.ClientConfig{
		User:              ep.User,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(req.Credentials.Signer)},
		HostKeyCallback:   hk.callback(req.HostKey),
		HostKeyAlgorithms: algorithmsFor(req.HostKey),
	}
	deadline := time.Now().Add(c.handshakeTimeout())
	_ = conn.SetDeadline(deadline)
	sc, chans, reqs, err := ssh.NewClientConn(conn, ep.Address(), config)
	presented, accepted, rejected := hk.state()
	if err != nil {
		_ = conn.Close()
		switch {
		case rejected:
			e := fail(CodeHostKeyChanged, "the server presented the host key "+ssh.FingerprintSHA256(presented)+
				", not the pinned "+ssh.FingerprintSHA256(req.HostKey)+": accept the new key if the change is expected", err)
			e.Presented = presented
			return nil, presented, e
		case ctx.Err() != nil || !time.Now().Before(deadline) || isTimeout(err):
			return nil, presented, fail(CodeTimeout, "the SSH handshake with "+ep.Host+" didn't finish in time", err)
		case !accepted:
			return nil, presented, fail(CodeUnreachable, ep.Host+" didn't complete an SSH handshake: it may not be an SSH server", err)
		case isTransport(err):
			return nil, presented, fail(CodeUnreachable, ep.Host+" closed the connection during the SSH handshake", err)
		}
		// After the host key, the handshake only signs in.
		return nil, presented, fail(CodeAuthFailed, "the server refused the SSH key for the user "+ep.User+
			": add the repository's deploy key on the forge", err)
	}
	_ = conn.SetDeadline(time.Time{})
	return &sshConn{client: ssh.NewClient(sc, chans, reqs), host: ep.Host, path: ep.Path}, presented, nil
}

// command is git-upload-pack's command line, with the path quoted as git
// quotes it for a shell.
func (s *sshConn) command() string {
	return "git-upload-pack '" + strings.ReplaceAll(s.path, "'", `'\''`) + "'"
}

// start runs git-upload-pack in a new session, and reads its advertisement.
func (s *sshConn) start(ctx context.Context) (*sshSession, *packp.AdvRefs, error) {
	session, err := s.client.NewSession()
	if err != nil {
		return nil, nil, s.transportError(ctx, err, "the server refused to open a session")
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		_ = session.Close()
		return nil, nil, fail(CodeProtocolError, "the session's input can't be opened", err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		_ = session.Close()
		return nil, nil, fail(CodeProtocolError, "the session's output can't be opened", err)
	}
	if err := session.Start(s.command()); err != nil {
		_ = session.Close()
		return nil, nil, s.transportError(ctx, err, "the server refused to run git-upload-pack")
	}
	adv := packp.NewAdvRefs()
	if err := adv.Decode(io.LimitReader(stdout, maxAdvertisement)); err != nil {
		defer func() { _ = session.Close() }()
		// The rest of the output, which the exit waits for.
		go func() { _, _ = io.Copy(io.Discard, io.LimitReader(stdout, maxAdvertisement)) }()
		return nil, nil, s.advertisementError(ctx, err, session)
	}
	return &sshSession{session: session, stdin: stdin, stdout: stdout}, adv, nil
}

// advertisementError describes an advertisement that couldn't be read: a
// server that exits before one, as git-upload-pack does for a repository
// that doesn't exist or that the key can't read, or one that isn't git's.
func (s *sshConn) advertisementError(ctx context.Context, err error, session *ssh.Session) error {
	switch {
	case errors.Is(err, packp.ErrEmptyAdvRefs):
		return fail(CodeBranchNotFound, "the repository is empty", err)
	case ctx.Err() != nil:
		return fail(CodeTimeout, "the fetch from "+s.host+" took too long", err)
	case errors.Is(err, packp.ErrEmptyInput) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		exitedWithError(session):
		// git-upload-pack exits before its advertisement, and a forge's
		// own SSH server may say why on the output, as Forgejo does.
		return fail(CodeRepositoryUnavailable, "the server doesn't serve the repository "+s.path+
			": it doesn't exist, or the deploy key can't read it", err)
	}
	return fail(CodeProtocolError, "the server's answer isn't git's", err)
}

// exitedWithError reports whether the session's command exits with a
// status other than 0 within a second: the server refused to serve.
func exitedWithError(session *ssh.Session) bool {
	done := make(chan error, 1)
	go func() { done <- session.Wait() }()
	select {
	case err := <-done:
		var exit *ssh.ExitError
		return errors.As(err, &exit) && exit.ExitStatus() != 0
	case <-time.After(time.Second):
		return false
	}
}

func (s *sshConn) transportError(ctx context.Context, err error, message string) error {
	if ctx.Err() != nil {
		return fail(CodeTimeout, "the fetch from "+s.host+" took too long", err)
	}
	if isTransport(err) {
		return fail(CodeUnreachable, s.host+" closed the connection", err)
	}
	return fail(CodeProtocolError, message, err)
}

func (s *sshConn) refs(ctx context.Context) (*packp.AdvRefs, error) {
	session, adv, err := s.start(ctx)
	if err != nil {
		return nil, err
	}
	s.open = session
	return adv, nil
}

func (s *sshConn) uploadPack(ctx context.Context, req *packp.UploadPackRequest) (io.ReadCloser, error) {
	session := s.open
	s.open = nil
	if session == nil {
		var err error
		if session, _, err = s.start(ctx); err != nil {
			return nil, err
		}
	}
	if err := encodeRequest(session.stdin, req, true); err != nil {
		_ = session.session.Close()
		return nil, s.transportError(ctx, err, "the request can't be sent")
	}
	if err := session.stdin.Close(); err != nil {
		_ = session.session.Close()
		return nil, s.transportError(ctx, err, "the request can't be sent")
	}
	return &sessionReader{Reader: session.stdout, session: session.session}, nil
}

// close ends the open session, if any, with a flush-pkt, which tells
// git-upload-pack that nothing is wanted, and the connection.
func (s *sshConn) close() {
	if s.open != nil {
		_ = pktline.NewEncoder(s.open.stdin).Flush()
		_ = s.open.stdin.Close()
		_ = s.open.session.Close()
		s.open = nil
	}
	_ = s.client.Close()
}

// sessionReader reads a session's output, and closes the session with it.
type sessionReader struct {
	io.Reader
	session *ssh.Session
}

func (r *sessionReader) Close() error {
	return r.session.Close()
}

// encodeRequest writes an upload-pack request as git's client does: the
// wants and their lines, the haves, and done. Over SSH, the haves end with
// a flush-pkt; over HTTP, which is stateless, they don't.
func encodeRequest(w io.Writer, req *packp.UploadPackRequest, flushHaves bool) error {
	if err := req.UploadRequest.Encode(w); err != nil {
		return err
	}
	if err := req.UploadHaves.Encode(w, flushHaves); err != nil {
		return err
	}
	return pktline.NewEncoder(w).EncodeString("done\n")
}

// isTransport reports whether err is the connection's failure rather than
// the server's answer.
func isTransport(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed)
}
