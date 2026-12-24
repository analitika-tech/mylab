package mail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	netmail "net/mail"
	"net/textproto"
	"regexp"
	"strings"
	"time"

	gomail "github.com/wneessen/go-mail"

	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// TLSMode is how an SMTPSender secures its connection to the mail server.
type TLSMode string

// The TLS modes, which are the values of MYLAB_SMTP_TLS.
const (
	// StartTLS connects in plain text and upgrades the connection with
	// STARTTLS, which the server must offer.
	StartTLS TLSMode = "starttls"
	// ImplicitTLS connects over TLS from the start.
	ImplicitTLS TLSMode = "tls"
	// NoTLS never uses TLS.
	NoTLS TLSMode = "none"
)

// stepTimeout bounds each step of a session with the mail server, such as
// the greeting or DATA. The outbox bounds the whole send as well.
const stepTimeout = 30 * time.Second

// SMTPConfig configures an SMTPSender.
type SMTPConfig struct {
	// Host and Port are the mail server's address.
	Host string
	Port int
	// Username and Password are the credentials that the sender
	// authenticates with, or "" and the zero Value to send without
	// authenticating.
	Username string
	Password secret.Value
	// TLS is how the sender secures its connection.
	TLS TLSMode
	// From is the sender's address, such as "myLab <noreply@example.com>".
	From string
}

// SMTPSender sends each message through the mail server in a session of its
// own. It verifies the server's certificate against the system's CAs, and
// authenticates, when it has credentials, with the strongest mechanism that
// the server offers: over a connection without TLS, never with one that
// sends the password, such as PLAIN.
type SMTPSender struct {
	cfg SMTPConfig
	// domain is the domain of the sender's address, which the Message-IDs
	// end with.
	domain string
	// rootCAs are the CAs that the sender trusts, or nil for the system's.
	// Tests change them.
	rootCAs *x509.CertPool
}

// NewSMTPSender returns a sender that sends through the server that cfg
// names.
func NewSMTPSender(cfg SMTPConfig) (*SMTPSender, error) {
	switch cfg.TLS {
	case StartTLS, ImplicitTLS, NoTLS:
	default:
		return nil, fmt.Errorf("mail: unknown TLS mode %q", cfg.TLS)
	}
	if cfg.Host == "" || cfg.Port < 1 || cfg.Port > 65535 {
		return nil, errors.New("mail: the mail server's host or port is missing")
	}
	from, err := netmail.ParseAddress(cfg.From)
	if err != nil {
		return nil, fmt.Errorf("mail: the sender's address: %w", err)
	}
	return &SMTPSender{cfg: cfg, domain: from.Address[strings.LastIndexByte(from.Address, '@')+1:]}, nil
}

// Send sends m, whose outbox ID is id, and returns when the server has
// accepted it, or with a *SendError. The Message-ID of the email is made of
// id, so that a message that the outbox sends twice, which at-least-once
// delivery allows, has the same one both times.
func (s *SMTPSender) Send(ctx context.Context, id string, m Message) error {
	// go-mail bounds each step of the session, but not the session: the
	// dialer closes the connection when ctx ends, which ends the step under
	// way. Canceling ctx when Send returns makes sure that the connection
	// is closed by then.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	msg, err := s.message(id, m)
	if err != nil {
		return &SendError{Stage: "message", Reason: "invalid message"}
	}
	client, err := gomail.NewClient(s.cfg.Host, s.options(ctx)...)
	if err != nil {
		return &SendError{Stage: "connect", Reason: "invalid configuration"}
	}
	session, err := client.DialToSMTPClientWithContext(ctx)
	if err != nil {
		return sessionError(ctx, err)
	}
	defer func() {
		// QUIT. The message has been sent, or Send has failed already.
		_ = client.CloseWithSMTPClient(session)
	}()
	// go-mail resets the session after DATA, and reports a failed RSET as a
	// failed send: the message counts as sent once the server has accepted
	// it.
	if err := client.SendWithSMTPClient(session, msg); err != nil && !msg.IsDelivered() {
		return transactionError(ctx, err)
	}
	return nil
}

// message returns the email of m, whose outbox ID is id.
func (s *SMTPSender) message(id string, m Message) (*gomail.Msg, error) {
	msg := gomail.NewMsg(gomail.WithNoDefaultUserAgent())
	if err := msg.From(s.cfg.From); err != nil {
		return nil, err
	}
	if err := msg.To(m.To); err != nil {
		return nil, err
	}
	msg.Subject(m.Subject)
	msg.SetMessageIDWithValue(id + "@" + s.domain)
	// RFC 3834: no auto-replies, such as out-of-office notices.
	msg.SetGenHeader(gomail.Header("Auto-Submitted"), "auto-generated")
	// The body is written straight from the secret, never as a string.
	text := m.Text
	msg.SetBodyWriter(gomail.TypeTextPlain, func(w io.Writer) (int64, error) {
		n, err := w.Write(text.Reveal())
		return int64(n), err
	})
	return msg, nil
}

// options returns the go-mail options of a send whose context is ctx.
func (s *SMTPSender) options(ctx context.Context) []gomail.Option {
	tlsConfig := &tls.Config{ServerName: s.cfg.Host, MinVersion: tls.VersionTLS12, RootCAs: s.rootCAs}
	opts := []gomail.Option{
		gomail.WithPort(s.cfg.Port),
		gomail.WithTimeout(stepTimeout),
		gomail.WithTLSConfig(tlsConfig),
		gomail.WithDialContextFunc(s.dialer(ctx, tlsConfig)),
	}
	switch s.cfg.TLS {
	case StartTLS:
		opts = append(opts, gomail.WithTLSPolicy(gomail.TLSMandatory))
	case ImplicitTLS:
		// The dialer does the TLS handshake, so go-mail must not: with
		// WithSSL, it would take the connection for one without TLS, and
		// never authenticate with PLAIN or LOGIN. Opportunistic makes it
		// see the connection's TLS, and use STARTTLS only if the server
		// offers it, which RFC 3207 forbids once TLS is under way.
		opts = append(opts, gomail.WithTLSPolicy(gomail.TLSOpportunistic))
	case NoTLS:
		opts = append(opts, gomail.WithTLSPolicy(gomail.NoTLS))
	}
	if s.cfg.Username != "" {
		// go-mail keeps the password as a string, for this send only.
		opts = append(opts,
			gomail.WithSMTPAuth(gomail.SMTPAuthAutoDiscover),
			gomail.WithUsername(s.cfg.Username),
			gomail.WithPassword(string(s.cfg.Password.Reveal())),
		)
	}
	return opts
}

// dialer returns the dialer of a send whose context is ctx: it connects,
// does the TLS handshake in ImplicitTLS mode, and closes the connection
// when ctx ends. It fails with a *SendError.
func (s *SMTPSender) dialer(ctx context.Context, tlsConfig *tls.Config) gomail.DialContextFunc {
	return func(dialCtx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		conn, err := d.DialContext(dialCtx, network, addr)
		if err != nil {
			return nil, failure(ctx, "connect", err, "connection failed")
		}
		context.AfterFunc(ctx, func() { _ = conn.Close() })
		if s.cfg.TLS != ImplicitTLS {
			return conn, nil
		}
		tlsConn := tls.Client(conn, tlsConfig)
		if err := tlsConn.HandshakeContext(dialCtx); err != nil {
			_ = conn.Close()
			if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
				return nil, &SendError{Stage: "tls", Reason: "certificate not trusted"}
			}
			return nil, failure(ctx, "tls", err, "handshake failed")
		}
		return tlsConn, nil
	}
}

// The reasons of failures that aren't the server's refusals.
const (
	reasonTimeout = "timeout"
	reasonFailed  = "failed"
)

// sessionError describes the failure of the session before MAIL FROM: the
// connection, the greeting, EHLO, STARTTLS or AUTH. ctx is the send's.
func sessionError(ctx context.Context, err error) *SendError {
	if se, ok := errors.AsType[*SendError](err); ok {
		return se // the dialer's
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return &SendError{Stage: "tls", Reason: "certificate not trusted"}
	}
	if ctx.Err() == nil {
		if te, ok := errors.AsType[*textproto.Error](err); ok {
			return refusal("session", te.Code, enhancedCodeOf(te.Msg))
		}
	}
	// go-mail has no error values for these, which are likely
	// misconfigurations, so its messages tell them apart: a test checks
	// them.
	reason := reasonFailed
	switch msg := err.Error(); {
	case strings.Contains(msg, "does not support STARTTLS"):
		reason = "STARTTLS not offered"
	case strings.Contains(msg, "does not support SMTP AUTH"):
		reason = "AUTH not offered"
	case errors.Is(err, gomail.ErrNoSupportedAuthDiscovered):
		reason = "no AUTH mechanism allowed"
	}
	return failure(ctx, "session", err, reason)
}

// transactionError describes the failure of the mail transaction: MAIL
// FROM, RCPT TO or DATA. ctx is the send's.
func transactionError(ctx context.Context, err error) *SendError {
	se, ok := errors.AsType[*gomail.SendError](err)
	if !ok {
		return failure(ctx, "send", err, reasonFailed)
	}
	stage := "send"
	switch se.Reason {
	case gomail.ErrGetSender, gomail.ErrGetRcpts, gomail.ErrNoUnencoded:
		stage = "message"
	case gomail.ErrConnCheck:
		stage = "session"
	case gomail.ErrSMTPMailFrom:
		stage = "MAIL FROM"
	case gomail.ErrSMTPRcptTo:
		stage = "RCPT TO"
	case gomail.ErrSMTPData, gomail.ErrWriteContent, gomail.ErrSMTPDataClose:
		stage = "DATA"
	}
	if code := se.ErrorCode(); code != 0 && ctx.Err() == nil {
		enhanced := se.EnhancedStatusCode()
		if !enhancedCode.MatchString(enhanced) {
			enhanced = ""
		}
		return refusal(stage, code, enhanced)
	}
	return failure(ctx, stage, err, reasonFailed)
}

// enhancedCode matches an enhanced status code (RFC 3463), such as 5.1.1.
var enhancedCode = regexp.MustCompile(`^[245]\.\d{1,3}\.\d{1,3}$`)

// enhancedCodeOf returns the enhanced status code that the text of a reply
// starts with, or "".
func enhancedCodeOf(text string) string {
	code, _, _ := strings.Cut(text, " ")
	if !enhancedCode.MatchString(code) {
		return ""
	}
	return code
}

// refusal returns the SendError of the server's refusal at the stage, with
// its reply code and enhanced status code.
func refusal(stage string, code int, enhanced string) *SendError {
	return &SendError{Stage: stage, Code: code, Enhanced: enhanced, Temporary: code/100 == 4}
}

// failure returns the SendError of a stage that failed with err: a timeout
// when the send's ctx has ended or err is one, or else the reason.
func failure(ctx context.Context, stage string, err error, reason string) *SendError {
	if ne, ok := errors.AsType[net.Error](err); ctx.Err() != nil || ok && ne.Timeout() {
		reason = reasonTimeout
	}
	return &SendError{Stage: stage, Reason: reason}
}
