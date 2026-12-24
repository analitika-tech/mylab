package gitfetch

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/egress"
)

// The codes of a fetch that fails, which the syncs record and the API
// shows.
const (
	// CodeUnreachable: the host doesn't resolve, refuses the connection, or
	// can't be reached.
	CodeUnreachable = "unreachable"
	// CodeTimeout: the fetch didn't finish in time.
	CodeTimeout = "timeout"
	// CodeAddressNotAllowed: the host is at an address that the master
	// doesn't connect to (DESIGN §6.4).
	CodeAddressNotAllowed = "address_not_allowed"
	// CodeTLSError: the TLS handshake failed, such as with a certificate
	// that the master doesn't trust.
	CodeTLSError = "tls_error"
	// CodeHostKeyChanged: the SSH server presented another host key than
	// the pinned one.
	CodeHostKeyChanged = "host_key_changed"
	// CodeAuthFailed: the server refused the credentials, or asked for
	// some when there are none.
	CodeAuthFailed = "auth_failed"
	// CodeRepositoryUnavailable: the server doesn't serve the repository:
	// it doesn't exist, or the credentials can't read it.
	CodeRepositoryUnavailable = "repository_unavailable"
	// CodeBranchNotFound: the repository has no such branch.
	CodeBranchNotFound = "branch_not_found"
	// CodeTooLarge: what the fetch would hold is over the limit.
	CodeTooLarge = "too_large"
	// CodeTooManyFiles: the folders hold more files than the limit.
	CodeTooManyFiles = "too_many_files"
	// CodeProtocolError: the server answered as a git server doesn't, or
	// reported an error.
	CodeProtocolError = "protocol_error"
	// CodeUnexpectedResponse: an HTTP server answered with a status that a
	// git server doesn't, or redirected.
	CodeUnexpectedResponse = "unexpected_response"
)

// Error is a fetch that failed: a code, and a message for people that
// quotes nothing that the server sent. The cause is for the master's log.
type Error struct {
	Code    string
	Message string
	// Presented is the host key that the SSH server presented: the other
	// key of a CodeHostKeyChanged.
	Presented ssh.PublicKey
	cause     error
}

func (e *Error) Error() string {
	if e.cause != nil {
		return e.Message + ": " + e.cause.Error()
	}
	return e.Message
}

func (e *Error) Unwrap() error { return e.cause }

func fail(code, message string, cause error) *Error {
	return &Error{Code: code, Message: message, cause: cause}
}

// AsError returns err's *Error, if it has one.
func AsError(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}

// connectionError describes an error of a connection to host, from its
// type, never from its text.
func connectionError(ctx context.Context, host string, err error) *Error {
	var (
		dnsErr  *net.DNSError
		unknown x509.UnknownAuthorityError
		invalid x509.CertificateInvalidError
		hostErr x509.HostnameError
		recErr  tls.RecordHeaderError
		alert   tls.AlertError
		certErr *tls.CertificateVerificationError
	)
	switch {
	case errors.Is(err, egress.ErrNotAllowed):
		return fail(CodeAddressNotAllowed, host+" is at an address that the master doesn't connect to: "+egress.NotAllowed, err)
	case ctx.Err() != nil || isTimeout(err):
		return fail(CodeTimeout, "the fetch from "+host+" took too long", err)
	case errors.As(err, &dnsErr):
		return fail(CodeUnreachable, host+" doesn't resolve", err)
	case errors.As(err, &unknown), errors.As(err, &invalid), errors.As(err, &hostErr), errors.As(err, &recErr),
		errors.As(err, &alert), errors.As(err, &certErr):
		return fail(CodeTLSError, "the TLS handshake with "+host+" failed", err)
	default:
		return fail(CodeUnreachable, host+" can't be reached", err)
	}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout()
}
