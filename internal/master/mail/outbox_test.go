package mail_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/mail/mailtest"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// token is the token that the test messages hold.
const token = "mll_testtokenabcdefghijklmnopqrstuvwxyz234567abcdefghijklm"

// recipient is the test messages' recipient.
const recipient = "ada@example.com"

// fixture is an outbox in a database of its own.
type fixture struct {
	// dir is the database's directory.
	dir     string
	db      *store.DB
	keyring *encryption.Keyring
	audit   *audit.Recorder
	outbox  *mail.Outbox
	// now is the outbox's time, unless the fixture has the real clock.
	now time.Time
}

// newFixture returns an outbox that sends through sender, and takes the time
// from the fixture's now.
func newFixture(t *testing.T, sender mail.Sender) *fixture {
	t.Helper()
	f := newRealTimeFixture(t, sender)
	f.now = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	mail.SetClock(f.outbox, func() time.Time { return f.now })
	return f
}

// newRealTimeFixture returns an outbox that sends through sender, and takes
// the time from the clock.
func newRealTimeFixture(t *testing.T, sender mail.Sender) *fixture {
	t.Helper()
	f := &fixture{dir: t.TempDir()}
	var err error
	if f.db, err = store.Open(t.Context(), f.dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.db.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := f.db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	kek := make([]byte, 32)
	_, _ = rand.Read(kek)
	keyring, err := encryption.New(f.db, log, secret.New(kek), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := keyring.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.keyring, f.audit = keyring, audit.NewRecorder(f.db)
	f.outbox = mail.NewOutbox(f.db, keyring, f.audit, sender, log, mail.Config{})
	return f
}

// message returns a test message, which holds token.
func message() mail.Message {
	return mail.Message{
		Kind:    mail.KindTest,
		To:      recipient,
		Subject: "Sign in to myLab",
		Text:    secret.FromString("Sign in: https://lab.example.com/sign-in#token=" + token + "\n"),
	}
}

// enqueue enqueues m in a transaction of its own, and returns its ID.
func (f *fixture) enqueue(t *testing.T, m mail.Message) string {
	t.Helper()
	var id string
	err := f.db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		var err error
		id, err = f.outbox.Enqueue(ctx, q, m)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// sendDue runs the sender once.
func (f *fixture) sendDue(t *testing.T) {
	t.Helper()
	if err := mail.SendDue(t.Context(), f.outbox); err != nil {
		t.Fatal(err)
	}
}

// rows returns the outbox's messages.
func (f *fixture) rows(t *testing.T) []queries.EmailOutbox {
	t.Helper()
	rows, err := f.db.Read().ListDueOutboxMessages(t.Context(), queries.ListDueOutboxMessagesParams{Now: math.MaxInt64, RowLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestOutboxSendsAndDeletes(t *testing.T) {
	sender := &mailtest.Sender{}
	f := newFixture(t, sender)
	id := f.enqueue(t, message())

	f.sendDue(t)
	want := mailtest.Sent{
		ID: id, Kind: mail.KindTest, To: recipient, Subject: "Sign in to myLab",
		Text: "Sign in: https://lab.example.com/sign-in#token=" + token + "\n",
	}
	if sent := sender.Sent(); len(sent) != 1 || sent[0] != want {
		t.Fatalf("sent %+v, want %+v", sent, want)
	}
	if rows := f.rows(t); len(rows) != 0 {
		t.Errorf("the outbox holds %d messages after the send, want none", len(rows))
	}
	f.sendDue(t)
	if n := sender.Attempts(); n != 1 {
		t.Errorf("%d sends, want the message sent once", n)
	}
}

// TestOutboxEncrypts checks that the database's files, the WAL included,
// hold none of the message but its ID and kind.
func TestOutboxEncrypts(t *testing.T) {
	f := newFixture(t, &mailtest.Sender{})
	m := message()
	id := f.enqueue(t, m)

	var raw []byte
	for _, suffix := range []string{"", "-wal", "-shm"} {
		b, err := os.ReadFile(filepath.Join(f.dir, store.FileName+suffix)) //nolint:gosec // G304: the test's own database.
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		raw = append(raw, b...)
	}
	// The ID is stored in the clear, so the files hold the row.
	if !bytes.Contains(raw, []byte(id)) {
		t.Fatal("the database's files don't hold the message's ID: they aren't where the test looks")
	}
	text := m.Text.Reveal()
	for _, s := range []string{token, recipient, m.Subject, base64.StdEncoding.EncodeToString(text)} {
		if bytes.Contains(raw, []byte(s)) {
			t.Errorf("the database's files hold %q", s)
		}
	}
}

func TestOutboxRollback(t *testing.T) {
	sender := &mailtest.Sender{}
	f := newFixture(t, sender)
	rollback := errors.New("rolled back")
	err := f.db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		if _, err := f.outbox.Enqueue(ctx, q, message()); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("WriteTx: %v, want the rollback", err)
	}
	f.sendDue(t)
	if n := sender.Attempts(); n != 0 {
		t.Errorf("%d sends of a rolled-back message", n)
	}
	if rows := f.rows(t); len(rows) != 0 {
		t.Errorf("the outbox holds %d messages after a rollback", len(rows))
	}
}

// TestEnqueueChecks checks that the outbox refuses a message that can't be
// sent, such as one whose subject would add a header.
func TestEnqueueChecks(t *testing.T) {
	tests := []struct {
		name   string
		change func(*mail.Message)
	}{
		{"subject with a header", func(m *mail.Message) { m.Subject = "Sign in\r\nBcc: eve@example.com" }},
		{"subject with a newline", func(m *mail.Message) { m.Subject = "Sign in\nto myLab" }},
		{"blank subject", func(m *mail.Message) { m.Subject = " " }},
		{"recipient with a header", func(m *mail.Message) { m.To = recipient + "\r\nBcc: eve@example.com" }},
		{"two recipients", func(m *mail.Message) { m.To = recipient + ", eve@example.com" }},
		{"no recipient", func(m *mail.Message) { m.To = "" }},
		{"kind with capitals", func(m *mail.Message) { m.Kind = "Sign_In" }},
		{"no text", func(m *mail.Message) { m.Text = secret.Value{} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sender := &mailtest.Sender{}
			f := newFixture(t, sender)
			m := message()
			tt.change(&m)
			err := f.db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
				_, err := f.outbox.Enqueue(ctx, q, m)
				return err
			})
			if err == nil {
				t.Fatal("Enqueue succeeded")
			}
			if strings.Contains(err.Error(), "eve@") || strings.Contains(err.Error(), "Sign in") {
				t.Errorf("the error %q quotes the message", err)
			}
			f.sendDue(t)
			if n := sender.Attempts(); n != 0 {
				t.Errorf("%d sends", n)
			}
		})
	}
}

func TestEnqueueNeedsWriteTx(t *testing.T) {
	f := newFixture(t, &mailtest.Sender{})
	if _, err := f.outbox.Enqueue(t.Context(), f.db.Read(), message()); err == nil {
		t.Fatal("Enqueue outside a write transaction succeeded")
	}
}

// TestOutboxRetriesAndGivesUp checks the backoff and the last attempt, with
// a server that refuses the recipient for now, and with no server at all.
func TestOutboxRetriesAndGivesUp(t *testing.T) {
	refusing := &mailtest.Sender{}
	refusing.Fail(&mail.SendError{Stage: "RCPT TO", Code: 450, Enhanced: "4.2.0", Temporary: true})
	unreachable, err := mail.NewSMTPSender(mail.SMTPConfig{
		Host: "127.0.0.1", Port: closedPort(t), TLS: mail.NoTLS, From: "noreply@lab.example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name      string
		sender    mail.Sender
		lastError string
	}{
		{"refused for now", refusing, "RCPT TO: temporary failure, reply code 450 4.2.0"},
		{"unreachable", unreachable, "connect: connection failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkRetriesAndGivesUp(t, tt.sender, tt.lastError)
		})
	}
}

// checkRetriesAndGivesUp checks that each send through sender fails with
// lastError, and is tried again after the backoff's delay, until the last
// attempt deletes the message and records mail.failed.
func checkRetriesAndGivesUp(t *testing.T, sender mail.Sender, lastError string) {
	t.Helper()
	f := newFixture(t, sender)
	id := f.enqueue(t, message())

	delays := []time.Duration{
		30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute,
		16 * time.Minute, 30 * time.Minute, 30 * time.Minute, 30 * time.Minute,
	}
	if len(delays) != mail.MaxAttempts-1 {
		t.Fatalf("%d delays for %d attempts", len(delays), mail.MaxAttempts)
	}
	for i, delay := range delays {
		f.sendDue(t)
		rows := f.rows(t)
		if len(rows) != 1 {
			t.Fatalf("after %d failed sends, the outbox holds %d messages, want 1", i+1, len(rows))
		}
		r, next := rows[0], f.now.Add(delay)
		if r.Attempts != int64(i+1) || r.NextAttemptAt != store.TimeToDB(next) || r.LastError == nil || *r.LastError != lastError {
			t.Fatalf("after %d failed sends, the message has %d attempts, next at %v, last error %v; want next at %v after %s, with %q",
				i+1, r.Attempts, store.TimeFromDB(r.NextAttemptAt), r.LastError, next, delay, lastError)
		}
		// Not due until the delay is over: a send would count an attempt.
		f.now = next.Add(-time.Millisecond)
		f.sendDue(t)
		if rows := f.rows(t); len(rows) != 1 || rows[0].Attempts != int64(i+1) {
			t.Fatalf("the message was sent before its delay was over: the outbox holds %+v", rows)
		}
		f.now = next
	}

	f.sendDue(t)
	if rows := f.rows(t); len(rows) != 0 {
		t.Fatalf("the outbox holds %d messages after the last attempt, want none", len(rows))
	}
	events, err := f.audit.List(t.Context(), audit.Filter{}, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("%d audit events, want mail.failed", len(events))
	}
	e := events[0]
	if e.Action != audit.MailFailed || e.Outcome != audit.Failed || e.Actor != audit.System || e.TargetType != "email" || e.TargetID != id {
		t.Errorf("the event is %+v, want mail.failed of the message by the system", e)
	}
	var details map[string]any
	if err := json.Unmarshal(e.Details, &details); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"kind": "test", "attempts": float64(mail.MaxAttempts), "last_error": lastError}
	if len(details) != len(want) {
		t.Errorf("details %v, want %v", details, want)
	}
	for k, v := range want {
		if details[k] != v {
			t.Errorf("details %v, want %v", details, want)
		}
	}
}

// blockingSender is a mail.Sender whose sends wait for their context to end.
// It calls onSend first, if it's set.
type blockingSender struct {
	onSend func()
}

func (s *blockingSender) Send(ctx context.Context, _ string, _ mail.Message) error {
	if s.onSend != nil {
		s.onSend()
	}
	<-ctx.Done()
	return ctx.Err()
}

// TestOutboxTimeoutAndShutdown checks that a send that times out counts as
// a failed attempt, and one that shutdown interrupts doesn't.
func TestOutboxTimeoutAndShutdown(t *testing.T) {
	sender := &blockingSender{}
	f := newFixture(t, sender)
	mail.SetSendTimeout(f.outbox, 10*time.Millisecond)
	f.enqueue(t, message())

	f.sendDue(t)
	rows := f.rows(t)
	if len(rows) != 1 || rows[0].Attempts != 1 || rows[0].LastError == nil || *rows[0].LastError != "send: timeout" {
		t.Fatalf("after a timeout, the outbox holds %+v, want the message with 1 attempt and a timeout", rows)
	}

	f.now = store.TimeFromDB(rows[0].NextAttemptAt)
	mail.SetSendTimeout(f.outbox, time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	sender.onSend = cancel
	if err := mail.SendDue(ctx, f.outbox); !errors.Is(err, context.Canceled) {
		t.Fatalf("SendDue: %v, want it canceled", err)
	}
	if rows := f.rows(t); len(rows) != 1 || rows[0].Attempts != 1 {
		t.Errorf("after an interrupted send, the outbox holds %+v, want the message with 1 attempt", rows)
	}
}

// TestOutboxWakes checks that the sender sends a message as soon as its
// transaction commits, not at its next interval.
func TestOutboxWakes(t *testing.T) {
	sender := &mailtest.Sender{}
	f := newRealTimeFixture(t, sender)
	mail.SetSendEvery(f.outbox, time.Hour)
	// The sender sends the first message as soon as it starts.
	f.enqueue(t, message())
	job := f.outbox.SendJob()
	if err := job.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := job.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	waitForSends(t, sender, 1)
	f.enqueue(t, message())
	waitForSends(t, sender, 2)
}

// waitForSends waits up to 5s for sender to have sent n messages.
func waitForSends(t *testing.T, sender *mailtest.Sender, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); len(sender.Sent()) < n; {
		if time.Now().After(deadline) {
			t.Fatalf("%d messages sent, want %d", len(sender.Sent()), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRender(t *testing.T) {
	r, err := mail.NewRenderer("https://lab.example.com/")
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.Render(mail.KindTest, recipient, mail.Data{"Note": secret.FromString("The token is " + token + ".")})
	if err != nil {
		t.Fatal(err)
	}
	text := string(m.Text.Reveal())
	if m.Kind != mail.KindTest || m.To != recipient || m.Subject != "A test email from myLab" ||
		!strings.Contains(text, "myLab at https://lab.example.com.\n") || !strings.Contains(text, "The token is "+token+".") {
		t.Errorf("rendered %+v with the text %q", m, text)
	}

	if _, err := r.Render(mail.KindTest, recipient, mail.Data{}); err == nil || !strings.Contains(err.Error(), "Note") {
		t.Errorf("rendering without a field: %v, want an error naming it", err)
	}
	if _, err := r.Render(mail.KindTest, recipient, mail.Data{"Note": "", mail.FrontendURLField: "https://evil.example"}); err == nil {
		t.Error("data that sets FrontendURL rendered")
	}
	if _, err := r.Render("no_such_kind", recipient, mail.Data{}); err == nil {
		t.Error("a kind with no template rendered")
	}
}

// Without a sender, email isn't set up: the outbox takes no message, and
// deletes those that wait from before, due or not, with a mail.failed each,
// so that they don't go out, out of date, once email is set up again.
func TestOutboxWithoutEmail(t *testing.T) {
	sender := &mailtest.Sender{}
	f := newFixture(t, sender)
	due := f.enqueue(t, message())
	sender.Fail(errors.New("refused"))
	f.sendDue(t) // fails: it's due again later, after one attempt
	waiting := f.enqueue(t, message())
	if !f.outbox.Configured() {
		t.Error("an outbox with a sender says that email isn't set up")
	}

	off := mailtest.NoEmail(f.db, f.keyring, f.audit)
	if off.Configured() {
		t.Error("an outbox without a sender says that email is set up")
	}
	err := f.db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		_, err := off.Enqueue(ctx, q, message())
		return err
	})
	if !errors.Is(err, mail.ErrNotConfigured) {
		t.Errorf("Enqueue without email = %v, want ErrNotConfigured", err)
	}
	if err := mail.Discard(t.Context(), off); err != nil {
		t.Fatal(err)
	}
	if rows := f.rows(t); len(rows) != 0 {
		t.Errorf("%d messages are left, want none", len(rows))
	}
	events, err := f.audit.List(t.Context(), audit.Filter{ActionPrefix: string(audit.MailFailed)}, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	attempts := map[string]string{}
	for _, e := range events {
		var d struct {
			Attempts int `json:"attempts"`
		}
		if err := json.Unmarshal(e.Details, &d); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(e.Details), `"last_error":"email isn't set up"`) {
			t.Errorf("the event's details are %s", e.Details)
		}
		attempts[e.TargetID] = strconv.Itoa(d.Attempts)
	}
	if len(events) != 2 || attempts[due] != "1" || attempts[waiting] != "0" {
		t.Errorf("the mail.failed events by message: %v, want %s after 1 attempt and %s after none", attempts, due, waiting)
	}
}
