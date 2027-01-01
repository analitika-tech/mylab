package mail

import (
	"context"
	"crypto/x509"
	"time"

	"github.com/analitika-tech/mylab/internal/master/lifecycle"
)

// SetClock makes o take the time from now.
func SetClock(o *Outbox, now func() time.Time) {
	o.now = now
}

// SetSendTimeout makes o give each send d.
func SetSendTimeout(o *Outbox, d time.Duration) {
	o.sendTimeout = d
}

// SetSendEvery makes o's sender look for due messages every d. Call it
// before the sender starts.
func SetSendEvery(o *Outbox, d time.Duration) {
	o.job = lifecycle.NewPeriodic(o.log, "mail outbox", d, o.sendDue)
}

// SendDue sends the messages that are due, as each run of o's sender does.
func SendDue(ctx context.Context, o *Outbox) error {
	return o.sendDue(ctx)
}

// SetRootCAs makes s trust the CAs of pool only.
func SetRootCAs(s *SMTPSender, pool *x509.CertPool) {
	s.rootCAs = pool
}

// Discard deletes the messages that wait, as each run of the component of an
// outbox without a sender does.
func Discard(ctx context.Context, o *Outbox) error {
	return o.discard(ctx)
}
