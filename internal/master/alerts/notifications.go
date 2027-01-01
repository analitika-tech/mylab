package alerts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// Notifications are personal (ALR-03): each user chooses how they're told
// about alerts, if at all, with rules of their own, which need no
// permission, aren't audited, and go with the user's account. A rule sends
// the alerts that the user may read when they change, by email or to the
// user's webhook, unless one of the user's silences matches them.

// The channels of a notification rule.
const (
	// ChannelEmail sends to the user's address, as it is when a message
	// goes, through the master's outbox.
	ChannelEmail = "email"
	// ChannelWebhook POSTs to the user's URL.
	ChannelWebhook = "webhook"
)

const (
	// MaxNotifications is how many notification rules a user may have.
	MaxNotifications = 100
	// MaxWebhookURL is the longest webhook URL, in bytes.
	MaxWebhookURL = 2048
)

// The errors about notification rules, besides the validation errors.
var (
	// ErrNotificationNotFound is a rule that doesn't exist, or another
	// user's.
	ErrNotificationNotFound = apperr.New(apperr.NotFound, "alert_notification_not_found",
		"the notification rule doesn't exist")
	// ErrNotificationLimit is a rule beyond the MaxNotifications that a
	// user may have.
	ErrNotificationLimit = apperr.New(apperr.Conflict, "alert_notification_limit_reached",
		fmt.Sprintf("you have %d notification rules, the most: delete one first", MaxNotifications))
)

// Keyring seals and opens the webhooks' URLs, with the platform DEK.
type Keyring interface {
	Seal(ctx context.Context, f encryption.Field, plaintext []byte) ([]byte, error)
	Open(ctx context.Context, f encryption.Field, ciphertext []byte) (secret.Value, error)
}

// Notification is a user's notification rule.
type Notification struct {
	ID     string
	UserID string
	// Channel is ChannelEmail or ChannelWebhook.
	Channel string
	// WebhookHost is a webhook's host, with its port: all that's shown of
	// its URL, which can hold a chat server's token.
	WebhookHost string
	// Matchers are the matchers, as a silence's, but Severity, which
	// MinSeverity replaces.
	Matchers
	MinSeverity         Severity
	OnFired, OnResolved bool
	// LastSentAt is when a message last went: a webhook's answered with
	// 2xx, an email's into the outbox. LastError is why a webhook's POST
	// last failed, at LastErrorAt. While email isn't set up, an email's
	// says so, without a time.
	LastSentAt, LastErrorAt time.Time
	LastError               string
	CreatedAt               time.Time
}

// Matches reports whether the rule matches the alert: each of its matchers
// that's set, and its minimum severity.
func (n Notification) Matches(a Alert) bool {
	m := n.Matchers
	m.Severity = ""
	return m.Matches(a) && a.Severity.rank() >= n.MinSeverity.rank()
}

// NewNotification is a notification rule to create.
type NewNotification struct {
	Channel string
	// WebhookURL is a webhook's URL: http:// or https://. The caller
	// wipes it.
	WebhookURL secret.Value
	// Matchers are the matchers, none of which is needed: a rule without
	// any matches every alert that its user may read. Severity mustn't be
	// set: MinSeverity is the rule's.
	Matchers
	// MinSeverity is warning, every alert, when it's "".
	MinSeverity         Severity
	OnFired, OnResolved bool
}

// notificationField is the encrypted field of the rule's webhook URL.
func notificationField(id string) encryption.Field {
	return encryption.Field{Table: "alert_notifications", Column: "webhook_url", RowID: id}
}

// webhookHost checks a webhook's URL, and returns its host, with its port.
func webhookHost(v secret.Value) (string, error) {
	const location = "body.webhook_url"
	if len(v.Reveal()) > MaxWebhookURL {
		return "", invalidNotification(location, fmt.Sprintf("is longer than %d bytes", MaxWebhookURL))
	}
	// url.Parse takes a string, which nothing can wipe, as the POSTs'
	// requests do.
	u, err := url.Parse(string(v.Reveal()))
	switch {
	case err != nil:
		return "", invalidNotification(location, "isn't a URL")
	case u.Scheme != "http" && u.Scheme != "https":
		return "", invalidNotification(location, "must be an http:// or https:// URL")
	case u.Host == "" || u.Hostname() == "":
		return "", invalidNotification(location, "has no host")
	case len(u.Host) > 300:
		return "", invalidNotification(location, "has a host longer than 300 bytes")
	}
	return strings.ToLower(u.Host), nil
}

// invalidNotification returns a validation error about the field at the
// location.
func invalidNotification(location, problem string) error {
	return invalid("the notification rule is invalid", location, problem)
}

// CreateNotification creates a notification rule of the caller's, which
// needs no permission: a project of the matchers must be one whose alerts
// the caller may read, else rbac.ErrProjectNotFound. A webhook's URL is
// sealed with the platform DEK. A rule by email is mail.ErrNotConfigured
// while email isn't set up.
func (s *Service) CreateNotification(ctx context.Context, nn NewNotification) (Notification, error) {
	e, userID, err := s.caller(ctx)
	if err != nil {
		return Notification{}, err
	}
	if nn.MinSeverity == "" {
		nn.MinSeverity = Warning
	}
	var errs []error
	var host string
	switch nn.Channel {
	case ChannelEmail:
		if len(nn.WebhookURL.Reveal()) > 0 {
			errs = append(errs, invalidNotification("body.webhook_url", "is for a webhook: an email goes to your address"))
		}
	case ChannelWebhook:
		if len(nn.WebhookURL.Reveal()) == 0 {
			errs = append(errs, invalidNotification("body.webhook_url", "is needed for a webhook"))
		} else if host, err = webhookHost(nn.WebhookURL); err != nil {
			errs = append(errs, err)
		}
	default:
		errs = append(errs, invalidNotification("body.channel", "must be email or webhook"))
	}
	if nn.Severity != "" {
		errs = append(errs, invalidNotification("body.severity", "isn't a matcher of a rule: give min_severity"))
	}
	if nn.MinSeverity != Warning && nn.MinSeverity != Critical {
		errs = append(errs, invalidNotification("body.min_severity", "must be warning or critical"))
	}
	if !nn.OnFired && !nn.OnResolved {
		errs = append(errs, invalidNotification("body.on", "needs fired, resolved or both"))
	}
	if err := apperr.JoinValidation(errs...); err != nil {
		return Notification{}, err
	}
	if s.paused(nn.Channel) {
		return Notification{}, mail.ErrNotConfigured
	}
	if nn.ProjectID != "" {
		if ok, err := s.readable(ctx, e, nn.ProjectID); err != nil || !ok {
			return Notification{}, cmpErr(err, rbac.ErrProjectNotFound)
		}
	}
	now := s.now().UTC()
	n := Notification{
		ID: ids.New(), UserID: userID, Channel: nn.Channel, WebhookHost: host, Matchers: nn.Matchers,
		MinSeverity: nn.MinSeverity, OnFired: nn.OnFired, OnResolved: nn.OnResolved, CreatedAt: now,
	}
	var sealed []byte
	if nn.Channel == ChannelWebhook {
		if sealed, err = s.Keyring.Seal(ctx, notificationField(n.ID), nn.WebhookURL.Reveal()); err != nil {
			return Notification{}, fmt.Errorf("alerts: seal a webhook's URL: %w", err)
		}
	}
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		count, err := q.CountUserAlertNotifications(ctx, userID)
		if err != nil {
			return err
		}
		if count >= MaxNotifications {
			return ErrNotificationLimit
		}
		return q.CreateAlertNotification(ctx, queries.CreateAlertNotificationParams{
			ID: n.ID, UserID: userID, Channel: n.Channel, WebhookUrl: sealed, WebhookHost: optional(host),
			Rule: optional(n.Rule), ProjectID: optional(n.ProjectID), TargetType: optional(n.TargetType),
			TargetID: optional(n.TargetID), MinSeverity: string(n.MinSeverity), OnFired: boolDB(n.OnFired),
			OnResolved: boolDB(n.OnResolved), CreatedAt: store.TimeToDB(now),
		})
	})
	if err != nil {
		return Notification{}, fmt.Errorf("alerts: create a notification rule: %w", err)
	}
	return n, nil
}

// boolDB returns b as SQLite stores it.
func boolDB(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// notificationOf returns the rule that a row stores.
func notificationOf(row queries.AlertNotification) Notification {
	return Notification{
		ID: row.ID, UserID: row.UserID, Channel: row.Channel, WebhookHost: deref(row.WebhookHost),
		Matchers: Matchers{Rule: deref(row.Rule), ProjectID: deref(row.ProjectID), TargetType: deref(row.TargetType),
			TargetID: deref(row.TargetID)},
		MinSeverity: Severity(row.MinSeverity), OnFired: row.OnFired == 1, OnResolved: row.OnResolved == 1,
		LastSentAt: store.NullTimeFromDB(row.LastSentAt), LastErrorAt: store.NullTimeFromDB(row.LastErrorAt),
		LastError: deref(row.LastError), CreatedAt: store.TimeFromDB(row.CreatedAt),
	}
}

// paused reports whether the rules of the channel send nothing: those by
// email, while email isn't set up. They work again once it is.
func (s *Service) paused(channel string) bool {
	return channel == ChannelEmail && !s.Outbox.Configured()
}

// shown returns the rule that a row stores, as its user sees it: one that's
// paused says why as its last error.
func (s *Service) shown(row queries.AlertNotification) Notification {
	n := notificationOf(row)
	if s.paused(n.Channel) {
		n.LastError, n.LastErrorAt = "email isn't set up on this master", time.Time{}
	}
	return n
}

// ListNotifications returns up to limit of the caller's rules, in the order
// of their IDs, from the one after the ID after, or from the first when
// it's "".
func (s *Service) ListNotifications(ctx context.Context, after string, limit int) ([]Notification, error) {
	_, userID, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.Read().ListUserAlertNotifications(ctx, queries.ListUserAlertNotificationsParams{
		UserID: userID, AfterID: after, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("alerts: list the notification rules: %w", err)
	}
	out := make([]Notification, len(rows))
	for i, row := range rows {
		out[i] = s.shown(row)
	}
	return out, nil
}

// GetNotification returns the caller's rule with the ID: another user's is
// ErrNotificationNotFound, as one that doesn't exist.
func (s *Service) GetNotification(ctx context.Context, id string) (Notification, error) {
	_, userID, err := s.caller(ctx)
	if err != nil {
		return Notification{}, err
	}
	row, err := s.DB.Read().GetUserAlertNotification(ctx, queries.GetUserAlertNotificationParams{UserID: userID, ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return Notification{}, ErrNotificationNotFound
	}
	if err != nil {
		return Notification{}, fmt.Errorf("alerts: get the notification rule %s: %w", id, err)
	}
	return s.shown(row), nil
}

// DeleteNotification deletes the caller's rule with the ID, with what it
// has queued and not sent yet.
func (s *Service) DeleteNotification(ctx context.Context, id string) error {
	_, userID, err := s.caller(ctx)
	if err != nil {
		return err
	}
	var n int64
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err = q.DeleteUserAlertNotification(ctx, queries.DeleteUserAlertNotificationParams{UserID: userID, ID: id})
		return err
	})
	if err != nil {
		return fmt.Errorf("alerts: delete the notification rule %s: %w", id, err)
	}
	if n == 0 {
		return ErrNotificationNotFound
	}
	return nil
}

// queuedAlert is an alert as a queued change stores it.
type queuedAlert struct {
	ID         string   `json:"id"`
	ProjectID  string   `json:"project_id"`
	Rule       string   `json:"rule"`
	Severity   Severity `json:"severity"`
	TargetType string   `json:"target_type"`
	TargetID   string   `json:"target_id"`
	TargetName string   `json:"target_name"`
	State      State    `json:"state"`
	Summary    string   `json:"summary"`
	Value      *float64 `json:"value"`
	StartedAt  int64    `json:"started_at"`
	FiredAt    *int64   `json:"fired_at"`
	ResolvedAt *int64   `json:"resolved_at"`
}

func queuedAlertOf(a Alert) queuedAlert {
	return queuedAlert{
		ID: a.ID, ProjectID: a.ProjectID, Rule: a.Rule, Severity: a.Severity, TargetType: a.Target.Type,
		TargetID: a.Target.ID, TargetName: a.Target.Name, State: a.State, Summary: a.Summary, Value: a.Value,
		StartedAt: store.TimeToDB(a.StartedAt), FiredAt: store.NullTimeToDB(a.FiredAt),
		ResolvedAt: store.NullTimeToDB(a.ResolvedAt),
	}
}

func (q queuedAlert) alert() Alert {
	return Alert{
		ID: q.ID, ProjectID: q.ProjectID, Rule: q.Rule, Severity: q.Severity,
		Target: Target{Type: q.TargetType, ID: q.TargetID, Name: q.TargetName}, State: q.State, Summary: q.Summary,
		Value: q.Value, StartedAt: store.TimeFromDB(q.StartedAt), FiredAt: store.NullTimeFromDB(q.FiredAt),
		ResolvedAt: store.NullTimeFromDB(q.ResolvedAt),
	}
}

// fanOut matches the changes of alerts, in the write transaction that
// stores them, whose queries are q, against every user's rules, and queues
// what each rule sends: a firing or a resolution of an alert that the rule
// matches, and that its user may read, unless one of the user's silences
// matches it then, or one of their thresholds hides it (ALR-05). ended are the silences, by their alert's ID, that ended
// in the transaction with their alert's resolution, which still count for
// it. A firing that a silence held back is recorded: the rule sends it when
// the silence ends while the alert still fires, and sends nothing of the
// alert's resolution.
func (s *Service) fanOut(ctx context.Context, q *queries.Queries, ts []transition,
	ended map[string][]queries.AlertSilence) error {
	var changes []transition
	for _, t := range ts {
		if t.change == ChangeFiring || t.change == ChangeResolved {
			changes = append(changes, t)
		}
	}
	if len(changes) == 0 {
		return nil
	}
	rows, err := q.ListAlertNotifications(ctx)
	if err != nil {
		return fmt.Errorf("alerts: list the notification rules: %w", err)
	}
	if len(rows) == 0 {
		return nil
	}
	f := s.newFan(q)
	for _, t := range changes {
		a := t.alert
		for _, row := range rows {
			n := notificationOf(row)
			if !n.Matches(a) {
				continue
			}
			if err := f.change(ctx, n, t.change, a, ended[a.ID], t.at); err != nil {
				return err
			}
		}
		if t.change == ChangeResolved {
			if err := q.UnsuppressAlert(ctx, a.ID); err != nil {
				return fmt.Errorf("alerts: forget the held-back firings of %s: %w", a.ID, err)
			}
		}
	}
	return f.done(ctx)
}

// fan queues the messages of the rules in one transaction, with what it
// read of their users.
type fan struct {
	s *Service
	q *queries.Queries
	// readable holds whether a user may read a project's alerts, and
	// silences each user's silences.
	readable map[[2]string]bool
	silences map[string][]Silence
	// emailed are the changes that a user's email has queued, by user,
	// alert and change: two of their rules that match an alert send one
	// email.
	emailed map[[3]string]bool
	queued  bool
}

func (s *Service) newFan(q *queries.Queries) *fan {
	return &fan{s: s, q: q, readable: map[[2]string]bool{}, silences: map[string][]Silence{},
		emailed: map[[3]string]bool{}}
}

// mayRead reports whether the user may read the project's alerts now.
func (f *fan) mayRead(ctx context.Context, userID, projectID string) (bool, error) {
	k := [2]string{userID, projectID}
	ok, seen := f.readable[k]
	if !seen {
		var err error
		if ok, err = f.s.Readable(ctx, userID, projectID); err != nil {
			return false, err
		}
		f.readable[k] = ok
	}
	return ok, nil
}

// silencesOf returns the user's silences that are active at the time at.
func (f *fan) silencesOf(ctx context.Context, userID string, at time.Time) ([]Silence, error) {
	sils, ok := f.silences[userID]
	if !ok {
		rows, err := f.q.ActiveUserAlertSilences(ctx, queries.ActiveUserAlertSilencesParams{
			UserID: userID, Now: new(store.TimeToDB(at)),
		})
		if err != nil {
			return nil, fmt.Errorf("alerts: the active silences of %s: %w", userID, err)
		}
		sils = make([]Silence, len(rows))
		for i, row := range rows {
			sils[i] = silenceOf(row)
		}
		f.silences[userID] = sils
	}
	return sils, nil
}

// change queues what the rule n, which matches the alert a, sends of its
// change c at the time at; ended are the silences that ended with a's
// resolution.
func (f *fan) change(ctx context.Context, n Notification, c Change, a Alert, ended []queries.AlertSilence,
	at time.Time) error {
	if c == ChangeResolved {
		held, err := f.q.AlertNotificationSuppressed(ctx, queries.AlertNotificationSuppressedParams{
			NotificationID: n.ID, AlertID: a.ID,
		})
		// A rule whose firing a silence held back never told its user
		// that the alert fired.
		if err != nil || held || !n.OnResolved {
			return err
		}
	} else if !n.OnFired {
		return nil
	}
	if ok, err := f.mayRead(ctx, n.UserID, a.ProjectID); err != nil || !ok {
		return err
	}
	sils, err := f.silencesOf(ctx, n.UserID, at)
	if err != nil {
		return err
	}
	for _, row := range ended {
		if row.UserID == n.UserID {
			sils = append(sils[:len(sils):len(sils)], silenceOf(row))
		}
	}
	hidden, err := hiddenFor(ctx, f.q, n.UserID, a.ID)
	if err != nil {
		return err
	}
	// A threshold of the user's that hides the alert (ALR-05) holds it
	// back as a silence does, and so does a rule by email while email isn't
	// set up: its user isn't told later that an alert resolved of which they
	// never heard.
	if hidden || f.s.paused(n.Channel) || Silenced(sils, a, at) {
		if c == ChangeFiring {
			return f.q.SuppressAlertNotification(ctx, queries.SuppressAlertNotificationParams{
				NotificationID: n.ID, AlertID: a.ID,
			})
		}
		return nil
	}
	if c == ChangeFiring {
		// A firing that a silence held back, sent now at a higher
		// severity.
		err := f.q.UnsuppressAlertNotification(ctx, queries.UnsuppressAlertNotificationParams{
			NotificationID: n.ID, AlertID: a.ID,
		})
		if err != nil {
			return err
		}
	}
	return f.queue(ctx, n, c, a)
}

// queue queues the change c of the alert a for the rule n to send.
func (f *fan) queue(ctx context.Context, n Notification, c Change, a Alert) error {
	if n.Channel == ChannelEmail {
		k := [3]string{n.UserID, a.ID, string(c)}
		if f.emailed[k] {
			return nil
		}
		f.emailed[k] = true
	}
	raw, err := json.Marshal(queuedAlertOf(a))
	if err != nil {
		return err
	}
	err = f.q.QueueAlertNotification(ctx, queries.QueueAlertNotificationParams{
		ID: ids.New(), NotificationID: n.ID, UserID: n.UserID, Channel: n.Channel, AlertID: a.ID,
		ProjectID: a.ProjectID, Change: string(c), Alert: string(raw), QueuedAt: store.TimeToDB(f.s.now()),
	})
	if err != nil {
		return fmt.Errorf("alerts: queue the %s alert %s for %s: %w", c, a.ID, n.ID, err)
	}
	f.queued = true
	return nil
}

// done wakes the notifier once the transaction commits, when it queued
// anything.
func (f *fan) done(ctx context.Context) error {
	if !f.queued || f.s.notifier.job == nil {
		return nil
	}
	return store.AfterCommit(ctx, f.s.notifier.job.Wake)
}

// release sends, in the write transaction whose queries are q, the firings
// that the users' silences and thresholds held back from their rules, of
// the alerts that still fire, once no silence of theirs matches them, and
// no threshold of theirs hides them: a silence that ends while its alert
// fires sends it, as does an alert that shows once its value has been above
// the user's threshold for its duration.
func (s *Service) release(ctx context.Context, q *queries.Queries, userIDs ...string) error {
	f := s.newFan(q)
	now := s.now()
	seen := map[string]bool{}
	for _, userID := range userIDs {
		if seen[userID] {
			continue
		}
		seen[userID] = true
		rows, err := q.ListSuppressedFiringAlerts(ctx, userID)
		if err != nil {
			return fmt.Errorf("alerts: the held-back firings of %s: %w", userID, err)
		}
		for _, row := range rows {
			n, a := notificationOf(row.AlertNotification), alertOf(row.Alert)
			if !n.OnFired || !n.Matches(a) {
				continue
			}
			ok, err := f.mayRead(ctx, userID, a.ProjectID)
			if err != nil {
				return err
			}
			sils, err := f.silencesOf(ctx, userID, now)
			if err != nil {
				return err
			}
			hidden, err := hiddenFor(ctx, q, userID, a.ID)
			if err != nil {
				return err
			}
			if ok && (hidden || s.paused(n.Channel) || Silenced(sils, a, now)) {
				continue
			}
			err = q.UnsuppressAlertNotification(ctx, queries.UnsuppressAlertNotificationParams{
				NotificationID: n.ID, AlertID: a.ID,
			})
			if err != nil {
				return err
			}
			if ok {
				if err := f.queue(ctx, n, ChangeFiring, a); err != nil {
					return err
				}
			}
		}
	}
	return f.done(ctx)
}
