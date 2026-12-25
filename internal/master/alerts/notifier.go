package alerts

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/analitika-tech/mylab/internal/master/egress"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// The notifier sends what the rules queued (ALR-03): a webhook's changes at
// once, one POST each, retried as the email outbox retries; a user's
// emails once their window has ended, a minute from the first change that
// it holds (MYLAB_ALERTS_DURATION_SCALE scales it too, decided with the
// user on 2026-12-15): one message for each change, or one for them all
// when they're more than 10, so that an outage doesn't flood the inbox.
// It checks again, as it sends, that each change's user may read its
// project's alerts.

const (
	// notifyEvery is how often the notifier looks for what's due,
	// besides when a transaction that queued a change wakes it.
	notifyEvery = time.Second
	// groupWindow is how long a user's emails wait, from the first change
	// that they hold, before MYLAB_ALERTS_DURATION_SCALE.
	groupWindow = time.Minute
	// GroupAbove is how many changes of a window go one email each: more
	// go as one email.
	GroupAbove = 10
	// webhookBatch is how many due changes of webhooks the notifier lists
	// at a time.
	webhookBatch = 20
	// WebhookTimeout bounds a webhook's POST, its connection included.
	WebhookTimeout = 10 * time.Second
	// maxAnswerBytes is how much of a webhook's answer the notifier reads,
	// and throws away.
	maxAnswerBytes = 64 << 10
	// writeTimeout bounds the write that records a POST that went, which
	// shutdown doesn't cancel.
	writeTimeout = 5 * time.Second
)

// The changes that a webhook's JSON names: an alert's, or a test's.
const changeTest = "test"

// MailRenderer renders the notifications' emails.
type MailRenderer interface {
	Render(kind mail.Kind, to string, data mail.Data) (mail.Message, error)
}

// MailOutbox enqueues the notifications' emails in the transaction of
// queries q.
type MailOutbox interface {
	Enqueue(ctx context.Context, q *queries.Queries, m mail.Message) (string, error)
}

// notifier is the state of the notifications' sender.
type notifier struct {
	job    *lifecycle.Periodic
	client *http.Client
	window time.Duration
}

// guardedClient returns the client of the webhooks' POSTs (ALR-03) and of
// the URL checks (ALR-04), which trusts rootCAs, or the system's CAs when
// it's nil, and bounds each request with timeout, unless it's 0. It
// connects to no proxy, only to the addresses that allowed accepts, which
// it checks for each connection, after the DNS lookup, keeps no
// connection, so that each one is checked, and follows no redirect: a
// webhook's redirect is a failure, and a check's is its status.
func guardedClient(allowed func(netip.Addr) bool, rootCAs *x509.CertPool, timeout time.Duration) *http.Client {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: rootCAs}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:                  nil,
			DialContext:            egress.Dialer(allowed).DialContext,
			TLSClientConfig:        cfg,
			DisableKeepAlives:      true,
			MaxResponseHeaderBytes: maxAnswerBytes,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// NotificationJob returns the lifecycle component that sends what the
// notification rules queued: at startup, every second, and as soon as a
// transaction that queued a change commits.
func (s *Service) NotificationJob() *lifecycle.Periodic {
	return s.notifier.job
}

// sendNotifications sends the webhooks' changes that are due, and the
// emails of the users whose window has ended.
func (s *Service) sendNotifications(ctx context.Context) error {
	if err := s.sendWebhooks(ctx); err != nil {
		return err
	}
	return s.sendEmails(ctx)
}

// sendWebhooks POSTs the webhooks' changes that are due, a batch at a time.
// A rule whose POST fails sends nothing more until its next attempt.
func (s *Service) sendWebhooks(ctx context.Context) error {
	due, err := s.DB.Read().ListDueAlertWebhooks(ctx, queries.ListDueAlertWebhooksParams{
		Now: store.TimeToDB(s.now()), RowLimit: webhookBatch,
	})
	if err != nil {
		return fmt.Errorf("alerts: list the due webhooks: %w", err)
	}
	failed := map[string]bool{}
	for _, row := range due {
		if failed[row.NotificationID] {
			continue
		}
		ok, err := s.deliver(ctx, row)
		if err != nil {
			return err
		}
		failed[row.NotificationID] = !ok
	}
	if len(due) == webhookBatch {
		s.notifier.job.Wake()
	}
	return nil
}

// deliver POSTs a queued change to its rule's webhook, and reports whether
// the rule may go on: false when the POST failed. It returns an error only
// when the database fails, or ctx ends: a POST that shutdown interrupts
// doesn't count as an attempt.
func (s *Service) deliver(ctx context.Context, row queries.AlertNotificationQueue) (bool, error) {
	n, err := s.DB.Read().GetAlertNotification(ctx, row.NotificationID)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil // deleted, with what it queued
	}
	if err != nil {
		return false, fmt.Errorf("alerts: get the notification rule %s: %w", row.NotificationID, err)
	}
	ok, err := s.Readable(ctx, row.UserID, row.ProjectID)
	if err != nil {
		return false, err
	}
	if !ok {
		return true, s.dropQueued(ctx, row.ID)
	}
	var qa queuedAlert
	if err := json.Unmarshal([]byte(row.Alert), &qa); err != nil {
		return false, fmt.Errorf("alerts: the queued change %s: %w", row.ID, err)
	}
	a := qa.alert()
	payload := webhookPayload{Change: row.Change, Alert: s.APIAlert(a),
		Text: s.text(ctx, Change(row.Change), a)}
	failure := s.post(ctx, n, payload)
	if ctx.Err() != nil {
		return false, context.Cause(ctx)
	}
	now := s.now()
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if failure == "" {
		err := s.DB.WriteTx(wctx, func(ctx context.Context, q *queries.Queries) error {
			if _, err := q.DeleteQueuedAlertNotification(ctx, row.ID); err != nil {
				return err
			}
			return q.RecordAlertNotificationSent(ctx, queries.RecordAlertNotificationSentParams{
				ID: n.ID, At: new(store.TimeToDB(now)),
			})
		})
		if err != nil {
			return false, fmt.Errorf("alerts: record the sent change %s: %w", row.ID, err)
		}
		return true, nil
	}
	attempts := row.Attempts + 1
	next := now.Add(mail.RetryDelay(attempts))
	err = s.DB.WriteTx(wctx, func(ctx context.Context, q *queries.Queries) error {
		if attempts >= mail.MaxAttempts {
			if _, err := q.DeleteQueuedAlertNotification(ctx, row.ID); err != nil {
				return err
			}
		} else {
			err := q.RecordQueuedAlertNotificationFailure(ctx, queries.RecordQueuedAlertNotificationFailureParams{
				ID: row.ID, Attempts: attempts, NextAttemptAt: store.TimeToDB(next), LastError: &failure,
			})
			if err != nil {
				return err
			}
			err = q.DeferQueuedAlertWebhooks(ctx, queries.DeferQueuedAlertWebhooksParams{
				NotificationID: n.ID, NextAttemptAt: store.TimeToDB(next),
			})
			if err != nil {
				return err
			}
		}
		return q.RecordAlertNotificationError(ctx, queries.RecordAlertNotificationErrorParams{
			ID: n.ID, LastError: &failure, At: new(store.TimeToDB(now)),
		})
	})
	if err != nil {
		return false, fmt.Errorf("alerts: record the failed change %s: %w", row.ID, err)
	}
	if attempts >= mail.MaxAttempts {
		s.Log.Error("gave up sending an alert to a webhook", "notification_id", n.ID, "alert_id", row.AlertID,
			"attempts", attempts, "error", failure)
	} else {
		s.Log.Warn("sending an alert to a webhook failed", "notification_id", n.ID, "alert_id", row.AlertID,
			"attempt", attempts, "next_attempt_at", next.UTC(), "error", failure)
	}
	return false, nil
}

// dropQueued deletes a queued change that isn't for its user any more.
func (s *Service) dropQueued(ctx context.Context, ids ...string) error {
	return s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		for _, id := range ids {
			if _, err := q.DeleteQueuedAlertNotification(ctx, id); err != nil {
				return fmt.Errorf("alerts: drop the queued change %s: %w", id, err)
			}
		}
		return nil
	})
}

// webhookPayload is the JSON of a webhook's POST: the change, the alert as
// the API shows it, or null for a test, and a text, which Slack and
// Mattermost show.
type webhookPayload struct {
	Change string `json:"change"`
	Alert  any    `json:"alert"`
	Text   string `json:"text"`
}

// post POSTs the payload to the rule's webhook, and returns why it failed,
// or "": a 2xx answer is a success, and anything else a failure. The
// reason is the master's own, which never quotes what the server answered.
func (s *Service) post(ctx context.Context, n queries.AlertNotification, payload webhookPayload) string {
	body, err := json.Marshal(payload)
	if err != nil {
		return "the message doesn't encode"
	}
	u, err := s.Keyring.Open(ctx, notificationField(n.ID), n.WebhookUrl)
	if err != nil {
		return "the URL can't be opened"
	}
	defer u.Wipe()
	// net/http takes the URL as a string, which nothing can wipe.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, string(u.Reveal()), bytes.NewReader(body))
	if err != nil {
		return "the URL isn't one that a request can go to"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "mylab")
	resp, err := s.notifier.client.Do(req)
	if err != nil {
		return describeRequest(err, WebhookTimeout)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswerBytes))
	_ = resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return ""
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return fmt.Sprintf("HTTP %d: the master follows no redirect", resp.StatusCode)
	}
	return fmt.Sprintf("HTTP %d", resp.StatusCode)
}

// describeRequest returns why a request, whose bound was timeout, failed
// with err, without its text, which may quote what a server sent.
func describeRequest(err error, timeout time.Duration) string {
	var ne net.Error
	switch {
	case errors.Is(err, egress.ErrNotAllowed):
		return "the host is at an address that the master doesn't connect to: " + egress.NotAllowed
	case errors.As(err, new(*net.DNSError)):
		return "the host doesn't resolve"
	case errors.As(err, &ne) && ne.Timeout(), errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("no answer within %s", timeout)
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the connection was refused: nothing listens on the port"
	case errors.As(err, new(*tls.CertificateVerificationError)):
		return "the certificate isn't valid for the host, or a CA that the master trusts didn't issue it"
	case errors.As(err, new(tls.RecordHeaderError)), errors.Is(err, http.ErrSchemeMismatch):
		return "the server didn't answer with TLS"
	}
	if oe, ok := errors.AsType[*net.OpError](err); ok && oe.Op == "dial" {
		return "the master can't connect to the host"
	}
	return "the server closed the connection, or didn't answer with HTTP"
}

// sendEmails sends the emails of the users whose window has ended.
func (s *Service) sendEmails(ctx context.Context) error {
	now := s.now()
	windows, err := s.DB.Read().ListAlertEmailWindowsEnded(ctx, store.TimeToDB(now.Add(-s.notifier.window)))
	if err != nil {
		return fmt.Errorf("alerts: list the ended windows of emails: %w", err)
	}
	for _, w := range windows {
		if err := s.sendEmail(ctx, w.UserID, store.TimeFromDB(w.FirstQueuedAt).Add(s.notifier.window)); err != nil {
			return err
		}
	}
	return nil
}

// sendEmail enqueues in the outbox the email of the user's changes that
// were queued before the end of their window: one message for each, or one
// for them all when they're more than GroupAbove. A change of a project
// whose alerts the user may no longer read is left out.
func (s *Service) sendEmail(ctx context.Context, userID string, end time.Time) error {
	rows, err := s.DB.Read().ListUserQueuedAlertEmails(ctx, queries.ListUserQueuedAlertEmailsParams{
		UserID: userID, Before: store.TimeToDB(end),
	})
	if err != nil {
		return fmt.Errorf("alerts: list the queued emails of %s: %w", userID, err)
	}
	all := make([]string, len(rows))
	var keep []queries.AlertNotificationQueue
	for i, row := range rows {
		all[i] = row.ID
		ok, err := s.Readable(ctx, userID, row.ProjectID)
		if err != nil {
			return err
		}
		if ok {
			keep = append(keep, row)
		}
	}
	user, err := s.DB.Read().GetUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("alerts: get the user %s: %w", userID, err)
	}
	msgs, err := s.emails(ctx, user.Email, keep)
	defer func() {
		for _, m := range msgs {
			m.Text.Wipe()
		}
	}()
	if err != nil {
		// A message that doesn't render never will: the changes go, so
		// that they don't hold up the next ones.
		s.Log.Error("can't render the email of alerts", "user_id", userID, "changes", len(keep), "error", err.Error())
		return s.dropQueued(ctx, all...)
	}
	now := s.now()
	return s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		for _, id := range all {
			if _, err := q.DeleteQueuedAlertNotification(ctx, id); err != nil {
				return err
			}
		}
		for _, m := range msgs {
			if _, err := s.Outbox.Enqueue(ctx, q, m); err != nil {
				return fmt.Errorf("alerts: enqueue the email of alerts of %s: %w", userID, err)
			}
		}
		sent := map[string]bool{}
		for _, row := range keep {
			if sent[row.NotificationID] {
				continue
			}
			sent[row.NotificationID] = true
			err := q.RecordAlertNotificationSent(ctx, queries.RecordAlertNotificationSentParams{
				ID: row.NotificationID, At: new(store.TimeToDB(now)),
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// emails renders the email of the changes to the address to.
func (s *Service) emails(ctx context.Context, to string, rows []queries.AlertNotificationQueue) ([]mail.Message, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	type change struct {
		c Change
		a Alert
		n string
	}
	changes := make([]change, len(rows))
	for i, row := range rows {
		var qa queuedAlert
		if err := json.Unmarshal([]byte(row.Alert), &qa); err != nil {
			return nil, fmt.Errorf("the queued change %s: %w", row.ID, err)
		}
		changes[i] = change{c: Change(row.Change), a: qa.alert(), n: row.NotificationID}
	}
	names := map[string]string{}
	project := func(id string) string {
		if _, ok := names[id]; !ok {
			names[id] = s.projectName(ctx, id)
		}
		return names[id]
	}
	if len(changes) <= GroupAbove {
		var msgs []mail.Message
		for _, ch := range changes {
			// The labels of the times, as wide as the template's others.
			when, at := "Fired:    ", ch.a.FiredAt
			if ch.c == ChangeResolved {
				when, at = "Resolved: ", ch.a.ResolvedAt
			}
			where := "on the platform"
			if ch.a.ProjectID != "" {
				where = "in the project " + project(ch.a.ProjectID)
			}
			m, err := s.Renderer.Render(mail.KindAlert, to, mail.Data{
				"Change": changeTitle(ch.c), "Severity": string(ch.a.Severity), "Summary": oneLine(ch.a.Summary),
				"Where": where, "Rule": ch.a.Rule, "Target": ch.a.Target.Type + " " + ch.a.Target.Name,
				"When": when, "At": at.UTC().Format(time.RFC1123), "AlertID": ch.a.ID, "Notification": ch.n,
			})
			if err != nil {
				return msgs, err
			}
			msgs = append(msgs, m)
		}
		return msgs, nil
	}
	lines := make([]string, len(changes))
	firing := 0
	for i, ch := range changes {
		if ch.c == ChangeFiring {
			firing++
		}
		lines[i] = fmt.Sprintf("%-9s %-8s %s: %s", changeTitle(ch.c), ch.a.Severity, project(ch.a.ProjectID),
			oneLine(ch.a.Summary))
	}
	var counts []string
	if firing > 0 {
		counts = append(counts, fmt.Sprintf("%d firing", firing))
	}
	if resolved := len(changes) - firing; resolved > 0 {
		counts = append(counts, fmt.Sprintf("%d resolved", resolved))
	}
	m, err := s.Renderer.Render(mail.KindAlerts, to, mail.Data{
		"Count": len(changes), "Counts": strings.Join(counts, ", "), "Window": windowText(s.notifier.window),
		"Lines": lines,
	})
	if err != nil {
		return nil, err
	}
	return []mail.Message{m}, nil
}

// changeTitle names a change in a message: Firing or Resolved.
func changeTitle(c Change) string {
	if c == ChangeResolved {
		return "Resolved"
	}
	return "Firing"
}

// windowText says how long the window is, such as "a minute".
func windowText(d time.Duration) string {
	if d == time.Minute {
		return "a minute"
	}
	return d.String()
}

// oneLine returns s with each control character, such as a line break, as
// a space, for a subject.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// projectName returns the project's name, or its ID once it's deleted,
// or "platform" for the platform's alerts, of "".
func (s *Service) projectName(ctx context.Context, id string) string {
	if id == "" {
		return "platform"
	}
	p, err := s.DB.Read().GetProject(ctx, id)
	if err != nil {
		return id
	}
	return p.Name
}

// text is a webhook's text of a change of an alert, such as "Firing,
// critical, in shop: Service web: 0 of 1 tasks run", or "on the platform"
// for a platform note's.
func (s *Service) text(ctx context.Context, c Change, a Alert) string {
	where := "in " + s.projectName(ctx, a.ProjectID)
	if a.ProjectID == "" {
		where = "on the platform"
	}
	if c == ChangeResolved {
		return fmt.Sprintf("Resolved %s: %s", where, a.Summary)
	}
	return fmt.Sprintf("Firing, %s, %s: %s", a.Severity, where, a.Summary)
}

// The outcomes of a test of a notification rule.
const (
	// TestQueued is an email's, in the outbox.
	TestQueued = "queued"
	// TestSent is a webhook's that answered with 2xx.
	TestSent = "sent"
	// TestFailed is a webhook's that failed: Error says why.
	TestFailed = "failed"
)

// TestResult is how a test of a notification rule went.
type TestResult struct {
	// Status is TestQueued, TestSent or TestFailed.
	Status string
	// Error is why a webhook's POST failed, or "".
	Error string
}

// TestNotification sends a test message of the caller's rule with the ID:
// an email, into the outbox, or a webhook's POST, at once, whose failure is
// the rule's last error too.
func (s *Service) TestNotification(ctx context.Context, id string) (TestResult, error) {
	_, userID, err := s.caller(ctx)
	if err != nil {
		return TestResult{}, err
	}
	row, err := s.DB.Read().GetUserAlertNotification(ctx, queries.GetUserAlertNotificationParams{UserID: userID, ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return TestResult{}, ErrNotificationNotFound
	}
	if err != nil {
		return TestResult{}, fmt.Errorf("alerts: get the notification rule %s: %w", id, err)
	}
	now := s.now()
	if row.Channel == ChannelEmail {
		user, err := s.DB.Read().GetUser(ctx, userID)
		if err != nil {
			return TestResult{}, fmt.Errorf("alerts: get the user %s: %w", userID, err)
		}
		m, err := s.Renderer.Render(mail.KindAlertTest, user.Email, mail.Data{"Notification": id})
		if err != nil {
			return TestResult{}, err
		}
		defer m.Text.Wipe()
		err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			if _, err := s.Outbox.Enqueue(ctx, q, m); err != nil {
				return err
			}
			return q.RecordAlertNotificationSent(ctx, queries.RecordAlertNotificationSentParams{
				ID: id, At: new(store.TimeToDB(now)),
			})
		})
		if err != nil {
			return TestResult{}, fmt.Errorf("alerts: enqueue the test of %s: %w", id, err)
		}
		return TestResult{Status: TestQueued}, nil
	}
	failure := s.post(ctx, row, webhookPayload{Change: changeTest, Alert: nil,
		Text: "A test of your mylab alert notification rule " + id + ": the alerts that it matches will come here."})
	if ctx.Err() != nil {
		return TestResult{}, context.Cause(ctx)
	}
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if failure == "" {
			return q.RecordAlertNotificationSent(ctx, queries.RecordAlertNotificationSentParams{
				ID: id, At: new(store.TimeToDB(now)),
			})
		}
		return q.RecordAlertNotificationError(ctx, queries.RecordAlertNotificationErrorParams{
			ID: id, LastError: &failure, At: new(store.TimeToDB(now)),
		})
	})
	if err != nil {
		return TestResult{}, fmt.Errorf("alerts: record the test of %s: %w", id, err)
	}
	if failure != "" {
		return TestResult{Status: TestFailed, Error: failure}, nil
	}
	return TestResult{Status: TestSent}, nil
}
