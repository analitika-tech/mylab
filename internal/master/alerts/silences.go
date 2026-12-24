package alerts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/lifecycle"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// Silences are personal (ALR-02): each belongs to one user, silences the
// alerts that its matchers match for that user alone, and changes nothing
// for anyone else. They need no permission, aren't audited, and go with
// the user's account.

const (
	// MaxSilences is how many silences a user may have.
	MaxSilences = 1000
	// MaxSilenceComment is the longest comment of a silence, in characters.
	MaxSilenceComment = 1000
	// expireEvery is how often the master deletes the silences that
	// expired; matching never counts one that has, in the meantime.
	expireEvery = 5 * time.Second
)

// The modes of the silenced filter.
const (
	SilencedShow = "show"
	SilencedHide = "hide"
	SilencedOnly = "only"
)

// Matchers select alerts: those that match each field that's set.
type Matchers struct {
	Rule, ProjectID, TargetType, TargetID string
	Severity                              Severity
}

// empty reports whether no matcher is set.
func (m Matchers) empty() bool {
	return m == Matchers{}
}

// Matches reports whether the alert matches every matcher that's set.
func (m Matchers) Matches(a Alert) bool {
	match := func(want, got string) bool { return want == "" || want == got }
	return match(m.Rule, a.Rule) && match(m.ProjectID, a.ProjectID) && match(m.TargetType, a.Target.Type) &&
		match(m.TargetID, a.Target.ID) && match(string(m.Severity), string(a.Severity))
}

// Silence is a user's silence.
type Silence struct {
	ID string
	Matchers
	// ExpiresAt is when it stops matching, or zero: always, or, when
	// UntilAlertID is set, until that alert resolves.
	ExpiresAt    time.Time
	UntilAlertID string
	Comment      string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// active reports whether the silence matches anything at the time now.
func (s Silence) active(now time.Time) bool {
	return s.ExpiresAt.IsZero() || s.ExpiresAt.After(now)
}

// NewSilence is a silence to create.
type NewSilence struct {
	Matchers
	// AlertID, when it's set, names an alert that the caller may read,
	// whose rule, project and target are the matchers, and which none of
	// Matchers may be given with.
	AlertID string
	// ExpiresAt is when it stops matching, or zero; UntilResolved makes it
	// last until the alert of AlertID resolves, with no ExpiresAt.
	ExpiresAt     time.Time
	UntilResolved bool
	Comment       string
}

// SilenceUpdate changes a silence: each field that's set.
type SilenceUpdate struct {
	Comment *string
	// ExpiresAt sets a new expiry, and Always removes it: at most one.
	ExpiresAt time.Time
	Always    bool
}

// The errors about silences, besides the validation errors.
var (
	// ErrSilenceNotFound is a silence that doesn't exist, or another
	// user's.
	ErrSilenceNotFound = apperr.New(apperr.NotFound, "alert_silence_not_found", "the silence doesn't exist")
	// ErrSilenceLimit is a silence beyond the MaxSilences that a user may
	// have.
	ErrSilenceLimit = apperr.New(apperr.Conflict, "alert_silence_limit_reached",
		fmt.Sprintf("you have %d silences, the most: delete one first", MaxSilences))
	// ErrAlertResolved is a silence until an alert resolves, of one that
	// has.
	ErrAlertResolved = apperr.New(apperr.Conflict, "alert_resolved",
		"the alert has resolved: a silence until it resolves would end at once")
)

// invalid returns a validation error about the field at the location.
func invalid(message, location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", message).
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// caller returns the ID of the user who makes the request, who must be an
// active user.
func (s *Service) caller(ctx context.Context) (rbac.Effective, string, error) {
	e, err := s.RBAC.Caller(ctx)
	if err != nil {
		return rbac.Effective{}, "", err
	}
	return e, request.FromContext(ctx).Principal.ID, nil
}

// CreateSilence creates a silence of the caller's, which needs no
// permission: a project of the matchers, or the alert of AlertID, must be
// one whose alerts the caller may read, else rbac.ErrProjectNotFound or
// ErrNotFound.
func (s *Service) CreateSilence(ctx context.Context, ns NewSilence) (Silence, error) {
	e, userID, err := s.caller(ctx)
	if err != nil {
		return Silence{}, err
	}
	now := s.now().UTC()
	var errs []error
	if ns.AlertID != "" && !ns.empty() {
		errs = append(errs, invalid("the silence is invalid", "body.alert_id",
			"takes its matchers from the alert: give no rule, project_id, target_type, target_id or severity with it"))
	}
	if ns.AlertID == "" && ns.empty() {
		errs = append(errs, invalid("the silence is invalid", "body",
			"needs a matcher: rule, project_id, target_type, target_id or severity, or an alert_id"))
	}
	if ns.UntilResolved && ns.AlertID == "" {
		errs = append(errs, invalid("the silence is invalid", "body.until_resolved", "needs an alert_id"))
	}
	if ns.UntilResolved && !ns.ExpiresAt.IsZero() {
		errs = append(errs, invalid("the silence is invalid", "body.expires_at", "can't be given with until_resolved"))
	}
	errs = append(errs, checkExpiry(ns.ExpiresAt, now), checkComment(ns.Comment))
	if err := apperr.JoinValidation(errs...); err != nil {
		return Silence{}, err
	}
	sil := Silence{ID: ids.New(), Matchers: ns.Matchers, ExpiresAt: ns.ExpiresAt.UTC(), Comment: ns.Comment,
		CreatedAt: now, UpdatedAt: now}
	if ns.AlertID != "" {
		row, err := s.DB.Read().GetAlert(ctx, ns.AlertID)
		if errors.Is(err, sql.ErrNoRows) {
			return Silence{}, ErrNotFound
		}
		if err != nil {
			return Silence{}, fmt.Errorf("alerts: get the alert %s: %w", ns.AlertID, err)
		}
		if ok, err := s.readable(ctx, e, row.ProjectID); err != nil || !ok {
			return Silence{}, cmpErr(err, ErrNotFound)
		}
		a := alertOf(row)
		if ns.UntilResolved && a.State == Resolved {
			return Silence{}, ErrAlertResolved
		}
		sil.Matchers = Matchers{Rule: a.Rule, ProjectID: a.ProjectID, TargetType: a.Target.Type, TargetID: a.Target.ID}
		if ns.UntilResolved {
			sil.UntilAlertID = a.ID
		}
	} else if ns.ProjectID != "" {
		if ok, err := s.readable(ctx, e, ns.ProjectID); err != nil || !ok {
			return Silence{}, cmpErr(err, rbac.ErrProjectNotFound)
		}
	}
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.CountUserAlertSilences(ctx, userID)
		if err != nil {
			return err
		}
		if n >= MaxSilences {
			return ErrSilenceLimit
		}
		return q.CreateAlertSilence(ctx, queries.CreateAlertSilenceParams{
			ID: sil.ID, UserID: userID, Rule: optional(sil.Rule), ProjectID: optional(sil.ProjectID),
			TargetType: optional(sil.TargetType), TargetID: optional(sil.TargetID), Severity: optional(string(sil.Severity)),
			ExpiresAt: store.NullTimeToDB(sil.ExpiresAt), UntilAlertID: optional(sil.UntilAlertID), Comment: sil.Comment,
			CreatedAt: store.TimeToDB(now), UpdatedAt: store.TimeToDB(now),
		})
	})
	if err != nil {
		return Silence{}, fmt.Errorf("alerts: create a silence: %w", err)
	}
	s.silences.notify(userID)
	return sil, nil
}

// cmpErr returns err, or else alt.
func cmpErr(err, alt error) error {
	if err != nil {
		return err
	}
	return alt
}

// checkExpiry checks an expiry: zero, or after the time now.
func checkExpiry(t, now time.Time) error {
	if !t.IsZero() && !t.After(now) {
		return invalid("the silence is invalid", "body.expires_at", "is past: give a time to come")
	}
	return nil
}

// checkComment checks a comment's length.
func checkComment(c string) error {
	if n := len([]rune(c)); n > MaxSilenceComment {
		return invalid("the silence is invalid", "body.comment", fmt.Sprintf("has %d characters, more than %d", n,
			MaxSilenceComment))
	}
	return nil
}

// optional returns s, or nil when it's "".
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// deref returns what p points to, or "".
func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// silenceOf returns the silence that a row stores.
func silenceOf(row queries.AlertSilence) Silence {
	return Silence{
		ID: row.ID,
		Matchers: Matchers{Rule: deref(row.Rule), ProjectID: deref(row.ProjectID), TargetType: deref(row.TargetType),
			TargetID: deref(row.TargetID), Severity: Severity(deref(row.Severity))},
		ExpiresAt: store.NullTimeFromDB(row.ExpiresAt), UntilAlertID: deref(row.UntilAlertID), Comment: row.Comment,
		CreatedAt: store.TimeFromDB(row.CreatedAt), UpdatedAt: store.TimeFromDB(row.UpdatedAt),
	}
}

// ListSilences returns up to limit of the caller's silences, in the order of
// their IDs, from the one after the ID after, or from the first when it's
// "". An expired one is deleted within seconds, and never listed.
func (s *Service) ListSilences(ctx context.Context, after string, limit int) ([]Silence, error) {
	_, userID, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.Read().ListUserAlertSilences(ctx, queries.ListUserAlertSilencesParams{
		UserID: userID, AfterID: after, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("alerts: list the silences: %w", err)
	}
	now := s.now()
	out := make([]Silence, 0, len(rows))
	for _, row := range rows {
		if sil := silenceOf(row); sil.active(now) {
			out = append(out, sil)
		}
	}
	return out, nil
}

// GetSilence returns the caller's silence with the ID: another user's is
// ErrSilenceNotFound, as one that doesn't exist.
func (s *Service) GetSilence(ctx context.Context, id string) (Silence, error) {
	_, userID, err := s.caller(ctx)
	if err != nil {
		return Silence{}, err
	}
	return s.silence(ctx, s.DB.Read(), userID, id)
}

func (s *Service) silence(ctx context.Context, q *queries.Queries, userID, id string) (Silence, error) {
	row, err := q.GetUserAlertSilence(ctx, queries.GetUserAlertSilenceParams{UserID: userID, ID: id})
	if errors.Is(err, sql.ErrNoRows) {
		return Silence{}, ErrSilenceNotFound
	}
	if err != nil {
		return Silence{}, fmt.Errorf("alerts: get the silence %s: %w", id, err)
	}
	sil := silenceOf(row)
	if !sil.active(s.now()) {
		return Silence{}, ErrSilenceNotFound
	}
	return sil, nil
}

// UpdateSilence changes the caller's silence with the ID: its comment, and
// its expiry, a new one or none, which ends a silence until an alert
// resolves.
func (s *Service) UpdateSilence(ctx context.Context, id string, upd SilenceUpdate) (Silence, error) {
	_, userID, err := s.caller(ctx)
	if err != nil {
		return Silence{}, err
	}
	now := s.now().UTC()
	var errs []error
	if upd.Always && !upd.ExpiresAt.IsZero() {
		errs = append(errs, invalid("the change is invalid", "body.always", "can't be given with expires_at"))
	}
	errs = append(errs, checkExpiry(upd.ExpiresAt, now))
	if upd.Comment != nil {
		errs = append(errs, checkComment(*upd.Comment))
	}
	if err := apperr.JoinValidation(errs...); err != nil {
		return Silence{}, err
	}
	var sil Silence
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if sil, err = s.silence(ctx, q, userID, id); err != nil {
			return err
		}
		if upd.Comment != nil {
			sil.Comment = *upd.Comment
		}
		if upd.Always || !upd.ExpiresAt.IsZero() {
			sil.ExpiresAt, sil.UntilAlertID = upd.ExpiresAt.UTC(), ""
		}
		sil.UpdatedAt = now
		return q.UpdateUserAlertSilence(ctx, queries.UpdateUserAlertSilenceParams{
			UserID: userID, ID: id, Comment: sil.Comment, ExpiresAt: store.NullTimeToDB(sil.ExpiresAt),
			UntilAlertID: optional(sil.UntilAlertID), UpdatedAt: store.TimeToDB(now),
		})
	})
	if err != nil {
		return Silence{}, fmt.Errorf("alerts: update the silence %s: %w", id, err)
	}
	s.silences.notify(userID)
	return sil, nil
}

// DeleteSilence deletes the caller's silence with the ID. The firings that
// it held back from the caller's notification rules, of the alerts that
// still fire, are sent then, when no other silence matches them.
func (s *Service) DeleteSilence(ctx context.Context, id string) error {
	_, userID, err := s.caller(ctx)
	if err != nil {
		return err
	}
	var n int64
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err = q.DeleteUserAlertSilence(ctx, queries.DeleteUserAlertSilenceParams{UserID: userID, ID: id})
		if err != nil || n == 0 {
			return err
		}
		// The firings that it held back from the user's notification
		// rules, of the alerts that still fire, go now (ALR-03).
		return s.release(ctx, q, userID)
	})
	if err != nil {
		return fmt.Errorf("alerts: delete the silence %s: %w", id, err)
	}
	if n == 0 {
		return ErrSilenceNotFound
	}
	s.silences.notify(userID)
	return nil
}

// ActiveSilences returns the silences of the user with the ID that match
// alerts now, as the stream checks each change against.
func (s *Service) ActiveSilences(ctx context.Context, userID string) ([]Silence, error) {
	now := s.now()
	rows, err := s.DB.Read().ActiveUserAlertSilences(ctx, queries.ActiveUserAlertSilencesParams{
		UserID: userID, Now: new(store.TimeToDB(now)),
	})
	if err != nil {
		return nil, fmt.Errorf("alerts: the active silences of %s: %w", userID, err)
	}
	out := make([]Silence, len(rows))
	for i, row := range rows {
		out[i] = silenceOf(row)
	}
	return out, nil
}

// Silenced reports whether one of the silences matches the alert at the
// time now.
func Silenced(silences []Silence, a Alert, now time.Time) bool {
	return slices.ContainsFunc(silences, func(sil Silence) bool { return sil.active(now) && sil.Matches(a) })
}

// View is a user's saved filters of the alerts: each one's value, by its
// name, such as severity.
type View map[string]string

// ViewFilters are the names of the filters that a view saves.
var ViewFilters = []string{"severity", "project_id", "rule", "target_type", "target_id", "state", "silenced"}

// GetView returns the caller's saved filters, empty when they saved none.
func (s *Service) GetView(ctx context.Context) (View, time.Time, error) {
	_, userID, err := s.caller(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	row, err := s.DB.Read().GetAlertView(ctx, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return View{}, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("alerts: get the view of %s: %w", userID, err)
	}
	v := View{}
	if err := json.Unmarshal([]byte(row.Filters), &v); err != nil {
		return nil, time.Time{}, fmt.Errorf("alerts: the view of %s: %w", userID, err)
	}
	return v, store.TimeFromDB(row.UpdatedAt), nil
}

// SetView saves the caller's filters, replacing those that they saved
// before: only the ViewFilters, each at most 512 characters long; an empty
// value isn't saved.
func (s *Service) SetView(ctx context.Context, v View) (View, time.Time, error) {
	_, userID, err := s.caller(ctx)
	if err != nil {
		return nil, time.Time{}, err
	}
	var errs []error
	clean := View{}
	for name, value := range v {
		switch {
		case !slices.Contains(ViewFilters, name):
			errs = append(errs, invalid("the view is invalid", "body."+name, "isn't a filter: "+strings.Join(ViewFilters, ", ")))
		case len(value) > 512:
			errs = append(errs, invalid("the view is invalid", "body."+name, "is longer than 512 bytes"))
		case value != "":
			clean[name] = value
		}
	}
	if err := apperr.JoinValidation(errs...); err != nil {
		return nil, time.Time{}, err
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return nil, time.Time{}, err
	}
	now := s.now().UTC()
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		return q.SetAlertView(ctx, queries.SetAlertViewParams{UserID: userID, Filters: string(raw), UpdatedAt: store.TimeToDB(now)})
	})
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("alerts: save the view of %s: %w", userID, err)
	}
	return clean, now, nil
}

// UserRemoved deletes the silences, the saved view, the notification
// rules, with what they queued, and the thresholds, with their states, of
// the user with the ID, whose account is removed, through q, in the
// removal's transaction: a useradmin.RemovalHook.
func (s *Service) UserRemoved(ctx context.Context, q *queries.Queries, userID string) error {
	if err := q.DeleteUserAlertSilences(ctx, userID); err != nil {
		return fmt.Errorf("alerts: delete the silences of %s: %w", userID, err)
	}
	if err := q.DeleteAlertView(ctx, userID); err != nil {
		return fmt.Errorf("alerts: delete the view of %s: %w", userID, err)
	}
	if err := q.DeleteUserAlertNotifications(ctx, userID); err != nil {
		return fmt.Errorf("alerts: delete the notification rules of %s: %w", userID, err)
	}
	if err := q.DeleteUserAlertThresholds(ctx, userID); err != nil {
		return fmt.Errorf("alerts: delete the thresholds of %s: %w", userID, err)
	}
	return nil
}

// ExpireSilences deletes the silences that expired, sends the firings that
// they held back from their users' notification rules, of the alerts that
// still fire, and tells their users' streams.
func (s *Service) ExpireSilences(ctx context.Context) error {
	var rows []queries.AlertSilence
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if rows, err = q.DeleteExpiredAlertSilences(ctx, new(store.TimeToDB(s.now()))); err != nil {
			return err
		}
		users := make([]string, len(rows))
		for i, row := range rows {
			users[i] = row.UserID
		}
		return s.release(ctx, q, users...)
	})
	if err != nil {
		return fmt.Errorf("alerts: delete the expired silences: %w", err)
	}
	for _, row := range rows {
		s.silences.notify(row.UserID)
	}
	return nil
}

// SilenceExpiryJob returns the lifecycle component that deletes the
// silences that expired, every few seconds.
func (s *Service) SilenceExpiryJob() *lifecycle.Periodic {
	return lifecycle.NewPeriodic(s.Log, "alert silence expiry", expireEvery, s.ExpireSilences)
}

// WatchSilences returns a channel that receives a value when the silences
// of the user with the ID change, created, changed, deleted, expired or
// ended with their alert, or their thresholds do, or a threshold of theirs
// shows or hides an alert (ALR-05), and the function that stops the watch.
// A change that comes while one waits to be received is folded into it.
func (s *Service) WatchSilences(userID string) (<-chan struct{}, func()) {
	return s.silences.subscribe(userID)
}

// userEvents tells the subscribers of each user that something of theirs
// changed.
type userEvents struct {
	mu   sync.Mutex
	subs map[string]map[chan struct{}]struct{}
}

func (u *userEvents) subscribe(userID string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.subs == nil {
		u.subs = map[string]map[chan struct{}]struct{}{}
	}
	if u.subs[userID] == nil {
		u.subs[userID] = map[chan struct{}]struct{}{}
	}
	u.subs[userID][ch] = struct{}{}
	return ch, func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		delete(u.subs[userID], ch)
		if len(u.subs[userID]) == 0 {
			delete(u.subs, userID)
		}
	}
}

func (u *userEvents) notify(userIDs ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, id := range userIDs {
		for ch := range u.subs[id] {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}
