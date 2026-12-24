package mail_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"io"
	"math/big"
	"mime/quotedprintable"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/mail"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// smtpServer is a fake mail server on 127.0.0.1, with a certificate that
// only certPool trusts.
type smtpServer struct {
	// implicitTLS makes the server speak TLS from the start; startTLS makes
	// it offer STARTTLS; auth is the AUTH mechanisms that it offers, or "".
	implicitTLS, startTLS bool
	auth                  string
	// rcptReply is the reply to RCPT TO, or "" for 250.
	rcptReply string
	// stall makes the server never greet: it reads until the client
	// closes the connection.
	stall bool

	// ctx ends when the test does.
	ctx      context.Context
	port     int
	tls      *tls.Config
	certPool *x509.CertPool

	mu       sync.Mutex
	received []received
}

// received is a message that the server received.
type received struct {
	// tls reports whether the session used TLS when the message came.
	tls bool
	// plain is the credentials that the client sent with AUTH PLAIN.
	plain    string
	from, to string
	data     string
}

// start starts s, which stops when the test ends.
func (s *smtpServer) start(t *testing.T) *smtpServer {
	t.Helper()
	cert, pool := selfSigned(t)
	s.tls = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	s.certPool = pool
	s.ctx = t.Context()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.port = ln.Addr().(*net.TCPAddr).Port
	var wg sync.WaitGroup
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() { s.serve(conn) })
		}
	})
	return s
}

// serve serves one session.
func (s *smtpServer) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if s.stall {
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	var r received
	if s.implicitTLS {
		conn = tls.Server(conn, s.tls)
		r.tls = true
	}
	text := textproto.NewConn(conn)
	reply := func(lines ...string) {
		for i, line := range lines {
			sep := " "
			if i < len(lines)-1 {
				sep = "-"
			}
			_ = text.PrintfLine("%s%s%s", line[:3], sep, line[4:])
		}
	}
	reply("220 fake.example ESMTP")
	for {
		line, err := text.ReadLine()
		if err != nil {
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(verb) {
		case "EHLO":
			lines := []string{"250 fake.example", "250 ENHANCEDSTATUSCODES", "250 8BITMIME"}
			if s.startTLS && !r.tls {
				lines = append(lines, "250 STARTTLS")
			}
			if s.auth != "" {
				lines = append(lines, "250 AUTH "+s.auth)
			}
			reply(lines...)
		case "STARTTLS":
			reply("220 2.0.0 Ready to start TLS")
			tlsConn := tls.Server(conn, s.tls)
			if err := tlsConn.HandshakeContext(s.ctx); err != nil {
				return
			}
			conn, text, r.tls = tlsConn, textproto.NewConn(tlsConn), true
		case "AUTH":
			mech, initial, _ := strings.Cut(arg, " ")
			b, err := base64.StdEncoding.DecodeString(initial)
			if mech != "PLAIN" || err != nil {
				reply("504 5.5.4 Unrecognized authentication type")
				continue
			}
			r.plain = string(b)
			reply("235 2.7.0 Authentication successful")
		case "MAIL":
			r.from = arg
			reply("250 2.1.0 Ok")
		case "RCPT":
			r.to = arg
			reply(cmpOr(s.rcptReply, "250 2.1.5 Ok"))
		case "DATA":
			reply("354 End data with <CR><LF>.<CR><LF>")
			b, err := text.ReadDotBytes()
			if err != nil {
				return
			}
			r.data = string(b)
			s.mu.Lock()
			s.received = append(s.received, r)
			s.mu.Unlock()
			reply("250 2.0.0 Ok: queued")
		case "RSET", "NOOP":
			reply("250 2.0.0 Ok")
		case "QUIT":
			reply("221 2.0.0 Bye")
			return
		default:
			reply("502 5.5.2 Error: command not recognized")
		}
	}
}

// cmpOr returns s, or def when s is "".
func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// messages returns the messages that s received.
func (s *smtpServer) messages() []received {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]received(nil), s.received...)
}

// selfSigned returns a certificate for 127.0.0.1, and a pool that trusts it.
func selfSigned(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "fake.example"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: cert}, pool
}

// newSender returns a sender to srv, which trusts srv's certificate when
// trust is set.
func newSender(t *testing.T, srv *smtpServer, mode mail.TLSMode, username, password string, trust bool) *mail.SMTPSender {
	t.Helper()
	s, err := mail.NewSMTPSender(mail.SMTPConfig{
		Host: "127.0.0.1", Port: srv.port, TLS: mode,
		Username: username, Password: secret.FromString(password),
		From: "myLab <noreply@lab.example.com>",
	})
	if err != nil {
		t.Fatal(err)
	}
	if trust {
		mail.SetRootCAs(s, srv.certPool)
	}
	return s
}

// checkReceived checks that srv received message() over TLS, as the message
// with the ID, with the credentials of AUTH PLAIN, if any.
func checkReceived(t *testing.T, srv *smtpServer, id, plain string) {
	t.Helper()
	got := srv.messages()
	if len(got) != 1 {
		t.Fatalf("the server received %d messages, want 1", len(got))
	}
	r := got[0]
	if !r.tls || r.plain != plain || !strings.HasPrefix(r.from, "FROM:<noreply@lab.example.com>") || r.to != "TO:<"+recipient+">" {
		t.Errorf("received %+v, want it over TLS from noreply to %s, with AUTH PLAIN %q", r, recipient, plain)
	}
	header, body, _ := strings.Cut(r.data, "\n\n")
	for _, h := range []string{
		"Message-ID: <" + id + "@lab.example.com>",
		"Auto-Submitted: auto-generated",
		"Subject: Sign in to myLab",
		"Content-Type: text/plain; charset=UTF-8",
	} {
		if !strings.Contains(header+"\n", h+"\n") {
			t.Errorf("the header lacks %q:\n%s", h, header)
		}
	}
	if strings.Contains(header, "User-Agent") || strings.Contains(header, "X-Mailer") {
		t.Errorf("the header names the mailer:\n%s", header)
	}
	text, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(body)))
	if err != nil || string(text) != string(message().Text.Reveal()) {
		t.Errorf("the body is %q (%v), want the message's text", text, err)
	}
}

func TestSMTPStartTLS(t *testing.T) {
	srv := (&smtpServer{startTLS: true, auth: "PLAIN LOGIN"}).start(t)
	s := newSender(t, srv, mail.StartTLS, "ada", "hunter2", true)
	if err := s.Send(t.Context(), "0193a1b2-0000-7000-8000-000000000001", message()); err != nil {
		t.Fatal(err)
	}
	checkReceived(t, srv, "0193a1b2-0000-7000-8000-000000000001", "\x00ada\x00hunter2")
}

// TestSMTPImplicitTLS checks that the sender authenticates with PLAIN over
// implicit TLS, which go-mail only allows when it sees the connection's TLS.
func TestSMTPImplicitTLS(t *testing.T) {
	srv := (&smtpServer{implicitTLS: true, auth: "PLAIN LOGIN"}).start(t)
	s := newSender(t, srv, mail.ImplicitTLS, "ada", "hunter2", true)
	if err := s.Send(t.Context(), "0193a1b2-0000-7000-8000-000000000002", message()); err != nil {
		t.Fatal(err)
	}
	checkReceived(t, srv, "0193a1b2-0000-7000-8000-000000000002", "\x00ada\x00hunter2")
}

func TestSMTPFailures(t *testing.T) {
	tests := []struct {
		name     string
		srv      *smtpServer
		mode     mail.TLSMode
		username string
		trust    bool
		want     mail.SendError
	}{
		{
			// The server's reply quotes the recipient, which the error
			// mustn't.
			name: "refused recipient",
			srv:  &smtpServer{startTLS: true, rcptReply: "550 5.1.1 <" + recipient + ">: Recipient address rejected: User unknown"},
			mode: mail.StartTLS, trust: true,
			want: mail.SendError{Stage: "RCPT TO", Code: 550, Enhanced: "5.1.1"},
		},
		{
			name: "temporary refusal",
			srv:  &smtpServer{startTLS: true, rcptReply: "451 4.3.0 <" + recipient + ">: Temporary lookup failure"},
			mode: mail.StartTLS, trust: true,
			want: mail.SendError{Stage: "RCPT TO", Code: 451, Enhanced: "4.3.0", Temporary: true},
		},
		{
			name: "untrusted certificate, STARTTLS",
			srv:  &smtpServer{startTLS: true},
			mode: mail.StartTLS,
			want: mail.SendError{Stage: "tls", Reason: "certificate not trusted"},
		},
		{
			name: "untrusted certificate, implicit TLS",
			srv:  &smtpServer{implicitTLS: true},
			mode: mail.ImplicitTLS,
			want: mail.SendError{Stage: "tls", Reason: "certificate not trusted"},
		},
		{
			name: "no STARTTLS",
			srv:  &smtpServer{},
			mode: mail.StartTLS, trust: true,
			want: mail.SendError{Stage: "session", Reason: "STARTTLS not offered"},
		},
		{
			// Without TLS, PLAIN would send the password in the clear.
			name: "PLAIN without TLS",
			srv:  &smtpServer{auth: "PLAIN LOGIN"},
			mode: mail.NoTLS, username: "ada",
			want: mail.SendError{Stage: "session", Reason: "no AUTH mechanism allowed"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := tt.srv.start(t)
			s := newSender(t, srv, tt.mode, tt.username, "hunter2", tt.trust)
			err := s.Send(t.Context(), "0193a1b2-0000-7000-8000-000000000003", message())
			se, ok := errors.AsType[*mail.SendError](err)
			if !ok || *se != tt.want {
				t.Fatalf("Send: %#v, want %#v", err, tt.want)
			}
			if strings.Contains(err.Error(), recipient) || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("the error %q quotes the server's reply or the password", err)
			}
			if got := srv.messages(); len(got) != 0 {
				t.Errorf("the server received %d messages", len(got))
			}
		})
	}
}

// closedPort returns a port on 127.0.0.1 that nothing listens on.
func closedPort(t *testing.T) int {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// TestSMTPUnreachable checks a send to a port that nothing listens on.
func TestSMTPUnreachable(t *testing.T) {
	s, err := mail.NewSMTPSender(mail.SMTPConfig{Host: "127.0.0.1", Port: closedPort(t), TLS: mail.NoTLS, From: "noreply@lab.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	err = s.Send(t.Context(), "0193a1b2-0000-7000-8000-000000000004", message())
	if se, ok := errors.AsType[*mail.SendError](err); !ok || *se != (mail.SendError{Stage: "connect", Reason: "connection failed"}) {
		t.Fatalf("Send: %#v, want a failed connection", err)
	}
}

// TestOutboxStoresNoReply checks that the outbox stores a refusal by its
// codes, without the server's reply, which quotes the recipient.
func TestOutboxStoresNoReply(t *testing.T) {
	srv := (&smtpServer{startTLS: true, rcptReply: "550 5.1.1 <" + recipient + ">: Recipient address rejected"}).start(t)
	f := newFixture(t, newSender(t, srv, mail.StartTLS, "", "", true))
	f.enqueue(t, message())
	f.sendDue(t)
	rows := f.rows(t)
	if len(rows) != 1 || rows[0].LastError == nil {
		t.Fatalf("the outbox holds %+v, want the message with its failure", rows)
	}
	if got, want := *rows[0].LastError, "RCPT TO: permanent failure, reply code 550 5.1.1"; got != want {
		t.Errorf("last_error %q, want %q", got, want)
	}
}

// TestSMTPTimeout checks that a send ends with its context, which the outbox
// gives 30s, even when go-mail's bound of the step under way is further off.
func TestSMTPTimeout(t *testing.T) {
	srv := (&smtpServer{stall: true}).start(t)
	s := newSender(t, srv, mail.NoTLS, "", "", false)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := s.Send(ctx, "0193a1b2-0000-7000-8000-000000000005", message())
	if se, ok := errors.AsType[*mail.SendError](err); !ok || *se != (mail.SendError{Stage: "session", Reason: "timeout"}) {
		t.Fatalf("Send: %#v, want a timeout of the session", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("the send took %s after its context ended", elapsed)
	}
}
