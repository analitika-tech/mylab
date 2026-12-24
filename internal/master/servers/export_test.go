package servers

import (
	"context"
	"io"
	"net"
	"time"

	"golang.org/x/crypto/ssh"
)

// SetNow makes s take the time from now.
func SetNow(s *Service, now func() time.Time) {
	s.now = now
}

// SetTimeouts changes the limits of the connections of s.
func SetTimeouts(s *Service, connect, handshake, command time.Duration) {
	s.connector.connectTimeout, s.connector.handshakeTimeout, s.connector.commandTimeout = connect, handshake, command
}

// SetDialContext makes s open its TCP connections with dial.
func SetDialContext(s *Service, dial func(ctx context.Context, network, address string) (net.Conn, error)) {
	s.connector.dialContext = dial
}

// Timeouts returns the limits of the connections of s.
func Timeouts(s *Service) (connect, handshake, command time.Duration) {
	return s.connector.connectTimeout, s.connector.handshakeTimeout, s.connector.commandTimeout
}

// Connect connects as a probe does, signing in with signer, without the
// checks of Probe, and returns how it went.
func Connect(ctx context.Context, s *Service, c Connection, signer ssh.Signer) (Result, error) {
	out, err := s.connector.connect(ctx, dial{Connection: c, signer: signer})
	return out.Result, err
}

// HostKeyAlgorithms returns the host key algorithms that a connection
// offers, when it expects the pinned key, or any key when pinned is nil.
func HostKeyAlgorithms(pinned ssh.PublicKey) []string {
	return algorithmsFor(pinned)
}

// DialFailure returns the probe error of a TCP connection that failed with
// err, within ConnectTimeout.
func DialFailure(err error) *ProbeError {
	return connector{connectTimeout: ConnectTimeout}.dialFailure(err)
}

// HandshakeFailure returns the probe error of an SSH handshake as root,
// within HandshakeTimeout, that failed with err before the deadline's
// check: after the server's host key was accepted, or before the server
// presented one.
func HandshakeFailure(err error, accepted bool, deadline time.Time) *ProbeError {
	d := dial{Connection: Connection{SSHUser: "root"}}
	return connector{handshakeTimeout: HandshakeTimeout}.handshakeFailure(err, d, nil, accepted, false, deadline)
}

// The parsing of the command's output and the addresses.
var (
	ParseOutput      = parseOutput
	FirstLine        = firstLine
	NormalizeAddress = normalizeAddress
)

// MaxOutput is how much of each of the command's output streams a
// connection keeps.
const MaxOutput = maxOutput

// Buffer is a buffer of the command's output.
type Buffer interface {
	io.Writer
	Bytes() []byte
}

// HeadBuffer returns a buffer that keeps the start of what's written to it,
// as for the command's standard error.
func HeadBuffer() Buffer {
	return &headBuffer{}
}

// TailBuffer returns a buffer that keeps the end of what's written to it,
// as for the command's standard output.
func TailBuffer() Buffer {
	return &tailBuffer{}
}
