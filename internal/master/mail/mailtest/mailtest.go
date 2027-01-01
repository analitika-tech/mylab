// Package mailtest provides a mail.Sender for tests, and an outbox that
// sends through one.
package mailtest

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/store"
)

// Sent is a message that a Sender sent.
type Sent struct {
	// ID is the message's outbox ID.
	ID   string
	Kind mail.Kind
	To   string
	// Subject and Text are the message's subject and body; Text is a copy.
	Subject, Text string
}

// Sender is a mail.Sender that keeps a copy of each message that it sends,
// and fails the sends while a failure is set. The zero Sender sends.
type Sender struct {
	mu       sync.Mutex
	sent     []Sent
	attempts int
	fail     error
}

// Send keeps a copy of m, or returns the failure that's set.
func (s *Sender) Send(_ context.Context, id string, m mail.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts++
	if s.fail != nil {
		return s.fail
	}
	s.sent = append(s.sent, Sent{ID: id, Kind: m.Kind, To: m.To, Subject: m.Subject, Text: string(m.Text.Reveal())})
	return nil
}

// Fail makes the sends fail with err, or succeed again when err is nil.
func (s *Sender) Fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = err
}

// Sent returns the messages that s sent, in the order of their sends.
func (s *Sender) Sent() []Sent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Sent(nil), s.sent...)
}

// Attempts returns how many times Send was called, failed sends included.
func (s *Sender) Attempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attempts
}

// Wait waits up to 5 seconds for s to have sent n messages, and returns the
// messages that it sent. It fails the test when they don't come.
func (s *Sender) Wait(tb testing.TB, n int) []Sent {
	tb.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		sent := s.Sent()
		if len(sent) >= n {
			return sent
		}
		if time.Now().After(deadline) {
			tb.Fatalf("%d messages sent, want %d", len(sent), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// NewOutbox returns an outbox in db, which is migrated, that seals its
// messages with the platform DEK of keyring, which is initialized, records
// its events with recorder, and sends through the Sender that it returns.
// Its sender runs until the test ends.
func NewOutbox(tb testing.TB, db *store.DB, keyring *encryption.Keyring, recorder *audit.Recorder) (*mail.Outbox, *Sender) {
	tb.Helper()
	log := slog.New(slog.DiscardHandler)
	sender := &Sender{}
	outbox := mail.NewOutbox(db, keyring, recorder, sender, log, mail.Config{})
	job := outbox.SendJob()
	if err := job.Start(context.Background()); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := job.Stop(context.Background()); err != nil {
			tb.Error(err)
		}
	})
	return outbox, sender
}

// NoEmail returns the outbox of a master without email, in db, as NewOutbox
// does.
func NoEmail(db *store.DB, keyring *encryption.Keyring, recorder *audit.Recorder) *mail.Outbox {
	return mail.NewOutbox(db, keyring, recorder, nil, slog.New(slog.DiscardHandler), mail.Config{})
}
