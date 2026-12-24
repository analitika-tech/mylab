package mail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/encryption"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/lifecycle"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

const (
	// sendEvery is how often the sender looks for messages that are due,
	// besides when an enqueue wakes it.
	sendEvery = 2 * time.Second
	// sendTimeout bounds each send.
	sendTimeout = 30 * time.Second
	// MaxAttempts is how many failed sends of a message the sender makes
	// before it gives up: it then deletes the message and records
	// mail.failed. The alerts' webhooks retry as many times (ALR-03).
	MaxAttempts = 10
	// firstRetry is the delay after the first failed send, which doubles
	// after each failure up to maxRetry.
	firstRetry = 30 * time.Second
	maxRetry   = 30 * time.Minute
	// batch is how many due messages the sender lists at a time.
	batch = 50
	// writeTimeout bounds the write that deletes a message once it's sent,
	// which shutdown doesn't cancel.
	writeTimeout = 5 * time.Second
)

// targetType is the audit target type of an outbox message.
const targetType = "email"

// errCannotOpen is the failure to open a message: its ciphertext doesn't
// open, or what it holds isn't a message.
var errCannotOpen = errors.New("cannot open the message")

// Config configures an Outbox.
type Config struct {
	// Development logs every message that's sent at debug level, text
	// included, with the recipient and subject.
	Development bool
}

// Outbox is the email outbox. Enqueue stores a message, encrypted, in the
// caller's transaction, and the sender, the component that SendJob
// returns, sends the messages in the background. It sends each message at
// least once: if the master stops after the server accepted a message but
// before the sender deleted it, it sends the message again.
type Outbox struct {
	db      *store.DB
	keyring *encryption.Keyring
	audit   *audit.Recorder
	sender  Sender
	log     *slog.Logger
	cfg     Config
	job     *lifecycle.Periodic

	// now and sendTimeout are the clock and the bound of a send, which
	// tests change.
	now         func() time.Time
	sendTimeout time.Duration
}

// NewOutbox returns the outbox in db, which seals its messages with the
// platform DEK of keyring, records mail.failed in auditLog, and sends
// through sender.
func NewOutbox(db *store.DB, keyring *encryption.Keyring, auditLog *audit.Recorder, sender Sender, log *slog.Logger, cfg Config) *Outbox {
	o := &Outbox{
		db: db, keyring: keyring, audit: auditLog, sender: sender, log: log, cfg: cfg,
		now: time.Now, sendTimeout: sendTimeout,
	}
	o.job = lifecycle.NewPeriodic(log, "mail outbox", sendEvery, o.sendDue)
	return o
}

// SendJob returns the lifecycle component that sends the messages: at
// startup, every 2s, and as soon as a transaction that enqueued a message
// commits.
func (o *Outbox) SendJob() *lifecycle.Periodic {
	return o.job
}

// Enqueue stores m in the caller's write transaction, whose queries are q,
// so that m is sent if and only if the transaction commits, and returns
// its ID. It seals m with the platform DEK. Once the transaction commits,
// the sender wakes to send m.
func (o *Outbox) Enqueue(ctx context.Context, q *queries.Queries, m Message) (string, error) {
	if err := m.check(); err != nil {
		return "", err
	}
	if err := store.AfterCommit(ctx, o.job.Wake); err != nil {
		return "", fmt.Errorf("mail: Enqueue needs a write transaction: %w", err)
	}
	id := ids.New()
	plaintext, err := json.Marshal(sealed{To: m.To, Subject: m.Subject, Text: m.Text.Reveal()})
	if err != nil {
		return "", err
	}
	ciphertext, err := o.keyring.Seal(ctx, field(id), plaintext)
	clear(plaintext)
	if err != nil {
		return "", err
	}
	now := store.TimeToDB(o.now())
	err = q.CreateOutboxMessage(ctx, queries.CreateOutboxMessageParams{
		ID:            id,
		Kind:          string(m.Kind),
		Message:       ciphertext,
		NextAttemptAt: now,
		EnqueuedAt:    now,
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

// sealed is what the message column holds, sealed: the text is a JSON
// string of its base64, so that it never becomes a Go string.
type sealed struct {
	To      string `json:"to"`
	Subject string `json:"subject"`
	Text    []byte `json:"text"`
}

// field is the encrypted field of the message with the ID.
func field(id string) encryption.Field {
	return encryption.Field{Table: "email_outbox", Column: "message", RowID: id}
}

// sendDue sends the messages that are due, a batch at a time, until none
// is left.
func (o *Outbox) sendDue(ctx context.Context) error {
	for {
		due, err := o.db.Read().ListDueOutboxMessages(ctx, queries.ListDueOutboxMessagesParams{
			Now:      store.TimeToDB(o.now()),
			RowLimit: batch,
		})
		if err != nil {
			return err
		}
		for _, row := range due {
			if err := o.send(ctx, row); err != nil {
				return err
			}
		}
		// A message that was sent is deleted, and one that failed is due
		// later, so a full batch moves on to the next one.
		if len(due) < batch {
			return nil
		}
	}
}

// send sends the message that row stores, and then deletes it, or records
// the failure. It returns an error only when the database fails, or when
// ctx ends: a send that shutdown interrupts doesn't count as an attempt.
func (o *Outbox) send(ctx context.Context, row queries.EmailOutbox) error {
	m, err := o.open(ctx, row)
	defer m.Text.Wipe()
	if err == nil {
		sendCtx, cancel := context.WithTimeout(ctx, o.sendTimeout)
		err = o.sender.Send(sendCtx, row.ID, m)
		if _, ok := errors.AsType[*SendError](err); err != nil && !ok && sendCtx.Err() != nil {
			err = &SendError{Stage: "send", Reason: "timeout"}
		}
		cancel()
	}
	switch {
	case err == nil:
		return o.sent(ctx, row, m)
	case ctx.Err() != nil:
		return ctx.Err()
	}
	return o.failed(ctx, row, err)
}

// open opens the message that row stores.
func (o *Outbox) open(ctx context.Context, row queries.EmailOutbox) (Message, error) {
	plaintext, err := o.keyring.Open(ctx, field(row.ID), row.Message)
	if err != nil {
		return Message{}, errCannotOpen
	}
	defer plaintext.Wipe()
	var s sealed
	if err := json.Unmarshal(plaintext.Reveal(), &s); err != nil {
		return Message{}, errCannotOpen
	}
	return Message{Kind: Kind(row.Kind), To: s.To, Subject: s.Subject, Text: secret.New(s.Text)}, nil
}

// sent deletes the message that row stores, which the server accepted. The
// deletion runs even when shutdown has begun, so that the message isn't
// sent again.
func (o *Outbox) sent(ctx context.Context, row queries.EmailOutbox, m Message) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	err := o.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		_, err := q.DeleteOutboxMessage(ctx, row.ID)
		return err
	})
	if err != nil {
		return fmt.Errorf("deleting the sent email %s: %w", row.ID, err)
	}
	o.log.Info("sent an email", "message_id", row.ID, "kind", row.Kind, "attempt", row.Attempts+1)
	if o.cfg.Development {
		o.log.Debug("the email sent", "message_id", row.ID,
			"to", m.To, "subject", m.Subject, "text", string(m.Text.Reveal()))
	}
	return nil
}

// failed records the failed send of the message that row stores: it makes
// the message due again after a delay, or after its last attempt deletes
// it and records mail.failed, in the same transaction.
func (o *Outbox) failed(ctx context.Context, row queries.EmailOutbox, sendErr error) error {
	attempts := row.Attempts + 1
	reason := describe(sendErr)
	if attempts >= MaxAttempts {
		err := o.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			if _, err := q.DeleteOutboxMessage(ctx, row.ID); err != nil {
				return err
			}
			return o.audit.Record(ctx, q, audit.Event{
				Action:     audit.MailFailed,
				Outcome:    audit.Failed,
				Actor:      audit.System,
				TargetType: targetType,
				TargetID:   row.ID,
				Details:    audit.Details{"kind": row.Kind, "attempts": attempts, "last_error": reason},
			})
		})
		if err != nil {
			return fmt.Errorf("giving up on the email %s: %w", row.ID, err)
		}
		o.log.Error("gave up sending an email", "message_id", row.ID, "kind", row.Kind, "attempts", attempts, "error", reason)
		return nil
	}

	next := o.now().Add(RetryDelay(attempts))
	err := o.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		_, err := q.RecordOutboxFailure(ctx, queries.RecordOutboxFailureParams{
			ID:            row.ID,
			Attempts:      attempts,
			NextAttemptAt: store.TimeToDB(next),
			LastError:     reason,
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("recording a failed send of the email %s: %w", row.ID, err)
	}
	o.log.Warn("sending an email failed", "message_id", row.ID, "kind", row.Kind,
		"attempt", attempts, "next_attempt_at", next.UTC(), "error", reason)
	return nil
}

// RetryDelay is the delay after the nth failed send of a message: 30s,
// doubling after each failure up to 30m. The alerts' webhooks retry after
// the same delays (ALR-03).
func RetryDelay(n int64) time.Duration {
	d := firstRetry
	for range n - 1 {
		if d >= maxRetry/2 {
			return maxRetry
		}
		d *= 2
	}
	return d
}

// describe returns why a send failed, in words that can be stored and
// logged: what a SendError says, or a fixed description.
func describe(err error) string {
	if se, ok := errors.AsType[*SendError](err); ok {
		return se.Error()
	}
	if errors.Is(err, errCannotOpen) {
		return errCannotOpen.Error()
	}
	return "send: failed"
}
