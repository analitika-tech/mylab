package alerts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// Personal thresholds (ALR-05): each user's own levels of the vitals rules,
// cpu, memory and disk, for every server, a project's, or one. A threshold
// is at or above the rule's lowest level (decided with the user on
// 2026-12-17), so that the alerts stay shared facts, which the engine
// raises once for everyone: a threshold hides them from its user alone,
// in the list, the stream and the notifications, until their value has
// been above it for its duration. Like silences, they need no permission,
// aren't audited, and go with the user's account.

const (
	// MaxThresholds is how many thresholds a user may have.
	MaxThresholds = 1000
	// MaxThresholdFor is the longest duration of a threshold.
	MaxThresholdFor = 7 * 24 * time.Hour
)

// The types of the targets that a threshold may name: a vitals alert's.
var thresholdTargets = []string{TargetServer, TargetWorker}

// PersonalThreshold is a user's threshold of a vitals rule.
type PersonalThreshold struct {
	ID   string
	Rule string
	// Above is the percent above which the rule's alerts show to the
	// user, once the value has stayed above it for For, which
	// MYLAB_ALERTS_DURATION_SCALE scales, as the rules' durations.
	Above float64
	For   time.Duration
	// ProjectID, TargetType and TargetID are the alerts that it applies
	// to: each "" for any, and a target is one of the project.
	ProjectID, TargetType, TargetID string
	CreatedAt, UpdatedAt            time.Time
}

// matches reports whether the threshold applies to the alert: one of its
// rule, of its project and of its target, when they're set.
func (t PersonalThreshold) matches(a Alert) bool {
	match := func(want, got string) bool { return want == "" || want == got }
	return t.Rule == a.Rule && match(t.ProjectID, a.ProjectID) && match(t.TargetType, a.Target.Type) &&
		match(t.TargetID, a.Target.ID)
}

// specificity orders the thresholds that match an alert: a target's, then
// a project's, then the rule's.
func (t PersonalThreshold) specificity() int {
	switch {
	case t.TargetID != "":
		return 2
	case t.ProjectID != "":
		return 1
	}
	return 0
}

// governing returns the threshold of ths, a user's, that applies to the
// alert: the most specific of those that match it.
func governing(ths []PersonalThreshold, a Alert) (PersonalThreshold, bool) {
	var (
		best  PersonalThreshold
		found bool
	)
	for _, t := range ths {
		if t.matches(a) && (!found || t.specificity() > best.specificity()) {
			best, found = t, true
		}
	}
	return best, found
}

// NewThreshold is a threshold to set.
type NewThreshold struct {
	Rule  string
	Above float64
	// For is how long the value must stay above it, or nil for the
	// rule's own duration.
	For                             *time.Duration
	ProjectID, TargetType, TargetID string
}

// The errors about thresholds, besides the validation errors.
var (
	// ErrThresholdNotFound is a threshold that doesn't exist, or another
	// user's.
	ErrThresholdNotFound = apperr.New(apperr.NotFound, "alert_threshold_not_found", "the threshold doesn't exist")
	// ErrThresholdLimit is a threshold beyond the MaxThresholds that a user
	// may have.
	ErrThresholdLimit = apperr.New(apperr.Conflict, "alert_threshold_limit_reached",
		fmt.Sprintf("you have %d thresholds, the most: delete one first", MaxThresholds))
)

// DefaultAbove returns the lowest level of the vitals rule, the lowest
// that a threshold of it may have, and whether it's a vitals rule.
func DefaultAbove(rule string) (float64, bool) {
	r, ok := ruleNamed(rule)
	if !ok || r.Source != Vitals || len(r.Thresholds) == 0 {
		return 0, false
	}
	return r.Thresholds[0].Above, true
}

// checkThreshold checks a threshold to set, and returns it with its
// duration.
func checkThreshold(nt NewThreshold) (time.Duration, error) {
	const msg = "the threshold is invalid"
	low, ok := DefaultAbove(nt.Rule)
	if !ok {
		return 0, invalid(msg, "body.rule", "isn't a vitals rule: disk, memory or cpu")
	}
	r, _ := ruleNamed(nt.Rule)
	var errs []error
	switch {
	case math.IsNaN(nt.Above) || nt.Above > 100:
		errs = append(errs, invalid(msg, "body.above", "must be a percent, at most 100"))
	case nt.Above < low:
		errs = append(errs, invalid(msg, "body.above", fmt.Sprintf(
			"is below %s's default, %g%%: a threshold may only be at or above it, up to 100", nt.Rule, low)))
	}
	d := r.For
	if nt.For != nil {
		d = *nt.For
	}
	if d < 0 || d > MaxThresholdFor || d%time.Second != 0 {
		errs = append(errs, invalid(msg, "body.for_seconds", "must be whole seconds, from 0 to 604800 (7 days)"))
	}
	if (nt.TargetType == "") != (nt.TargetID == "") {
		errs = append(errs, invalid(msg, "body.target_id", "needs target_type, and target_type needs it: a target is both"))
	}
	if nt.TargetType != "" && !slices.Contains(thresholdTargets, nt.TargetType) {
		errs = append(errs, invalid(msg, "body.target_type", "must be server or worker, a vitals alert's target"))
	}
	if nt.TargetID != "" && nt.ProjectID == "" {
		errs = append(errs, invalid(msg, "body.project_id", "is needed with a target: the target's project"))
	}
	return d, apperr.JoinValidation(errs...)
}

// thresholdOf returns the threshold that a row stores.
func thresholdOf(row queries.AlertThreshold) PersonalThreshold {
	return PersonalThreshold{
		ID: row.ID, Rule: row.Rule, Above: row.Above, For: time.Duration(row.ForSeconds) * time.Second,
		ProjectID: deref(row.ProjectID), TargetType: deref(row.TargetType), TargetID: deref(row.TargetID),
		CreatedAt: store.TimeFromDB(row.CreatedAt), UpdatedAt: store.TimeFromDB(row.UpdatedAt),
	}
}

func thresholdsOf(rows []queries.AlertThreshold) []PersonalThreshold {
	out := make([]PersonalThreshold, len(rows))
	for i, row := range rows {
		out[i] = thresholdOf(row)
	}
	return out
}

// SetThreshold sets a threshold of the caller's, which needs no
// permission: it creates the threshold of the rule for the project and the
// target, or replaces the level and the duration of the one that they have,
// and reports whether it created it. A project must be one whose alerts the
// caller may read, else rbac.ErrProjectNotFound. It applies at once to the
// rule's pending and firing alerts, whose time above it starts again, so
// that they're hidden from the caller until their value has been above it
// for its duration; a resolved alert stays as it was.
func (s *Service) SetThreshold(ctx context.Context, nt NewThreshold) (PersonalThreshold, bool, error) {
	e, userID, err := s.caller(ctx)
	if err != nil {
		return PersonalThreshold{}, false, err
	}
	d, err := checkThreshold(nt)
	if err != nil {
		return PersonalThreshold{}, false, err
	}
	if nt.ProjectID != "" {
		if ok, err := s.readable(ctx, e, nt.ProjectID); err != nil || !ok {
			return PersonalThreshold{}, false, cmpErr(err, rbac.ErrProjectNotFound)
		}
	}
	now := s.now().UTC()
	t := PersonalThreshold{ID: ids.New(), Rule: nt.Rule, Above: nt.Above, For: d, ProjectID: nt.ProjectID,
		TargetType: nt.TargetType, TargetID: nt.TargetID, CreatedAt: now, UpdatedAt: now}
	var created, shown bool
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		before, err := q.ListUserAlertThresholdsOfRule(ctx, queries.ListUserAlertThresholdsOfRuleParams{
			UserID: userID, Rule: t.Rule,
		})
		if err != nil {
			return err
		}
		row, err := q.GetUserAlertThresholdByKey(ctx, queries.GetUserAlertThresholdByKeyParams{
			UserID: userID, Rule: t.Rule, ProjectID: optional(t.ProjectID), TargetType: optional(t.TargetType),
			TargetID: optional(t.TargetID),
		})
		switch {
		case err == nil:
			created, t.ID, t.CreatedAt = false, row.ID, store.TimeFromDB(row.CreatedAt)
			err = q.UpdateAlertThreshold(ctx, queries.UpdateAlertThresholdParams{
				UserID: userID, ID: t.ID, Above: t.Above, ForSeconds: int64(d / time.Second), UpdatedAt: store.TimeToDB(now),
			})
		case errors.Is(err, sql.ErrNoRows):
			created, err = true, s.createThreshold(ctx, q, userID, t)
		}
		if err != nil {
			return err
		}
		after := append(slices.DeleteFunc(thresholdsOf(before), func(o PersonalThreshold) bool { return o.ID == t.ID }), t)
		if shown, err = s.restartThresholds(ctx, q, userID, t.Rule, thresholdsOf(before), after, t.ID); err != nil {
			return err
		}
		if shown {
			return s.release(ctx, q, userID)
		}
		return nil
	})
	if err != nil {
		return PersonalThreshold{}, false, fmt.Errorf("alerts: set a threshold: %w", err)
	}
	s.silences.notify(userID)
	return t, created, nil
}

// createThreshold stores a new threshold of the user's, within the
// MaxThresholds that they may have.
func (s *Service) createThreshold(ctx context.Context, q *queries.Queries, userID string, t PersonalThreshold) error {
	n, err := q.CountUserAlertThresholds(ctx, userID)
	if err != nil {
		return err
	}
	if n >= MaxThresholds {
		return ErrThresholdLimit
	}
	return q.CreateAlertThreshold(ctx, queries.CreateAlertThresholdParams{
		ID: t.ID, UserID: userID, Rule: t.Rule, Above: t.Above, ForSeconds: int64(t.For / time.Second),
		ProjectID: optional(t.ProjectID), TargetType: optional(t.TargetType), TargetID: optional(t.TargetID),
		CreatedAt: store.TimeToDB(t.CreatedAt), UpdatedAt: store.TimeToDB(t.UpdatedAt),
	})
}

// ListThresholds returns up to limit of the caller's thresholds, in the
// order of their IDs, from the one after the ID after, or from the first
// when it's "".
func (s *Service) ListThresholds(ctx context.Context, after string, limit int) ([]PersonalThreshold, error) {
	_, userID, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.Read().ListUserAlertThresholds(ctx, queries.ListUserAlertThresholdsParams{
		UserID: userID, AfterID: after, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("alerts: list the thresholds: %w", err)
	}
	return thresholdsOf(rows), nil
}

// DeleteThreshold deletes the caller's threshold with the ID: the alerts
// that it hid come back to them, or a less specific threshold of theirs
// applies to them, whose time above it starts then. Another user's is
// ErrThresholdNotFound, as one that doesn't exist.
func (s *Service) DeleteThreshold(ctx context.Context, id string) error {
	_, userID, err := s.caller(ctx)
	if err != nil {
		return err
	}
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetUserAlertThreshold(ctx, queries.GetUserAlertThresholdParams{UserID: userID, ID: id})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrThresholdNotFound
		}
		if err != nil {
			return err
		}
		rows, err := q.ListUserAlertThresholdsOfRule(ctx, queries.ListUserAlertThresholdsOfRuleParams{
			UserID: userID, Rule: row.Rule,
		})
		if err != nil {
			return err
		}
		before := thresholdsOf(rows)
		after := slices.DeleteFunc(slices.Clone(before), func(t PersonalThreshold) bool { return t.ID == id })
		// Before the deletion, which deletes the states that it made: the
		// alerts that it hid are told apart from those that it showed.
		shown, err := s.restartThresholds(ctx, q, userID, row.Rule, before, after, id)
		if err != nil {
			return err
		}
		if _, err := q.DeleteUserAlertThreshold(ctx, queries.DeleteUserAlertThresholdParams{UserID: userID, ID: id}); err != nil {
			return err
		}
		if shown {
			return s.release(ctx, q, userID)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("alerts: delete the threshold %s: %w", id, err)
	}
	s.silences.notify(userID)
	return nil
}

// thresholdState is what a user's threshold makes of an alert for them.
type thresholdState struct {
	ThresholdID string
	// OverSince is since when the alert's value has been above the
	// threshold, without a break, or zero while it isn't.
	OverSince time.Time
	Hidden    bool
}

func stateOf(row queries.AlertThresholdState) thresholdState {
	return thresholdState{ThresholdID: row.ThresholdID, OverSince: store.NullTimeFromDB(row.OverSince), Hidden: row.Hidden == 1}
}

// evaluate returns the state that the threshold t makes of an alert whose
// value is value at the time now, continuing prev, its state before, when
// it's of t: the alert is hidden until its value has been above t for t's
// duration, scaled.
func (s *Service) evaluate(t PersonalThreshold, prev *thresholdState, value *float64, now time.Time) thresholdState {
	st := thresholdState{ThresholdID: t.ID, Hidden: true}
	if value == nil || *value <= t.Above {
		return st
	}
	st.OverSince = now
	if prev != nil && prev.ThresholdID == t.ID && !prev.OverSince.IsZero() {
		st.OverSince = prev.OverSince
	}
	st.Hidden = !held(now.Sub(st.OverSince), scaled(t.For, s.cfg.Scale))
	return st
}

// setState stores the user's state of the alert.
func setState(ctx context.Context, q *queries.Queries, alertID, userID string, st thresholdState) error {
	hidden := int64(0)
	if st.Hidden {
		hidden = 1
	}
	err := q.SetAlertThresholdState(ctx, queries.SetAlertThresholdStateParams{
		AlertID: alertID, UserID: userID, ThresholdID: st.ThresholdID, OverSince: store.NullTimeToDB(st.OverSince),
		Hidden: hidden,
	})
	if err != nil {
		return fmt.Errorf("alerts: store the threshold's state of the alert %s for %s: %w", alertID, userID, err)
	}
	return nil
}

// restartThresholds applies a change of the user's thresholds of the rule,
// from before to after, in the write transaction whose queries are q, to the
// rule's pending and firing alerts: each one whose threshold changed, to
// another, or is changedID, which was set or is deleted, starts again,
// hidden unless the threshold has no duration and the alert's value, as of
// its latest change, is above it; one that no threshold applies to any
// more shows. It reports whether an alert that was hidden shows now.
func (s *Service) restartThresholds(ctx context.Context, q *queries.Queries, userID, rule string,
	before, after []PersonalThreshold, changedID string) (bool, error) {
	rows, err := q.ListActiveAlertsOfRule(ctx, rule)
	if err != nil {
		return false, fmt.Errorf("alerts: the active alerts of %s: %w", rule, err)
	}
	now, shown := s.now().UTC(), false
	for _, row := range rows {
		a := alertOf(row)
		was, had := governing(before, a)
		t, has := governing(after, a)
		if had == has && (!has || was.ID == t.ID && t.ID != changedID) {
			continue
		}
		cur, err := q.GetAlertThresholdState(ctx, queries.GetAlertThresholdStateParams{AlertID: a.ID, UserID: userID})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		wasHidden := err == nil && cur.Hidden == 1
		if !has {
			if err := q.DeleteAlertThresholdState(ctx, queries.DeleteAlertThresholdStateParams{
				AlertID: a.ID, UserID: userID,
			}); err != nil {
				return false, err
			}
			shown = shown || wasHidden
			continue
		}
		st := s.evaluate(t, nil, a.Value, now)
		if err := setState(ctx, q, a.ID, userID, st); err != nil {
			return false, err
		}
		shown = shown || wasHidden && !st.Hidden
	}
	return shown, nil
}

// thresholdCheck is a vitals alert whose value a report gave, which the
// users' thresholds are applied to.
type thresholdCheck struct {
	alert Alert
	value *float64
	// created is set for an alert that the report raised.
	created bool
}

// applyThresholds applies the users' thresholds to the alerts of the
// checks, in the write transaction whose queries are q, at the time now:
// each alert's state for each user whose threshold applies to it continues,
// or starts, from the value that it has now. It returns the users whose
// alerts were hidden and show now, whose held-back firings are to be sent,
// and every user for whom an alert showed or hid, whose streams are told.
func (s *Service) applyThresholds(ctx context.Context, q *queries.Queries, checks []thresholdCheck, now time.Time) (
	shown, changed []string, err error) {
	byRule := map[string]map[string][]PersonalThreshold{}
	for _, c := range checks {
		users, ok := byRule[c.alert.Rule]
		if !ok {
			rows, err := q.ListAlertThresholdsOfRule(ctx, c.alert.Rule)
			if err != nil {
				return nil, nil, fmt.Errorf("alerts: the thresholds of %s: %w", c.alert.Rule, err)
			}
			users = map[string][]PersonalThreshold{}
			for _, row := range rows {
				users[row.UserID] = append(users[row.UserID], thresholdOf(row))
			}
			byRule[c.alert.Rule] = users
		}
		rows, err := q.ListAlertThresholdStates(ctx, c.alert.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("alerts: the thresholds' states of the alert %s: %w", c.alert.ID, err)
		}
		if len(users) == 0 && len(rows) == 0 {
			continue
		}
		states := make(map[string]thresholdState, len(rows))
		for _, row := range rows {
			states[row.UserID] = stateOf(row)
		}
		userIDs := make([]string, 0, len(users)+len(states))
		for u := range users {
			userIDs = append(userIDs, u)
		}
		for u := range states {
			if _, ok := users[u]; !ok {
				userIDs = append(userIDs, u)
			}
		}
		slices.Sort(userIDs)
		for _, u := range userIDs {
			cur, has := states[u]
			t, ok := governing(users[u], c.alert)
			var st thresholdState
			switch {
			case !ok && !has:
				continue
			case !ok:
				// No threshold of theirs applies any more: it shows.
				if err := q.DeleteAlertThresholdState(ctx, queries.DeleteAlertThresholdStateParams{
					AlertID: c.alert.ID, UserID: u,
				}); err != nil {
					return nil, nil, err
				}
			default:
				var prev *thresholdState
				if has {
					prev = &cur
				}
				if st = s.evaluate(t, prev, c.value, now); has && st == cur {
					continue
				}
				if err := setState(ctx, q, c.alert.ID, u, st); err != nil {
					return nil, nil, err
				}
			}
			switch {
			case !has:
				// A new alert, which no stream showed yet, and nothing was
				// held back of; or one that the user saw, which hides now.
				if !c.created && st.Hidden {
					changed = append(changed, u)
				}
			case cur.Hidden != st.Hidden:
				changed = append(changed, u)
				if cur.Hidden {
					shown = append(shown, u)
				}
			}
		}
	}
	return shown, changed, nil
}

// HiddenFor reports whether a threshold of the user with the ID hides the
// alert with the ID from them, as the stream checks each change against.
func (s *Service) HiddenFor(ctx context.Context, userID, alertID string) (bool, error) {
	return hiddenFor(ctx, s.DB.Read(), userID, alertID)
}

func hiddenFor(ctx context.Context, q *queries.Queries, userID, alertID string) (bool, error) {
	row, err := q.GetAlertThresholdState(ctx, queries.GetAlertThresholdStateParams{AlertID: alertID, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("alerts: the threshold's state of the alert %s for %s: %w", alertID, userID, err)
	}
	return row.Hidden == 1, nil
}

// thresholdFor returns the user's threshold that applies to the alert, and
// whether it hides the alert from them now, for the alert's detail.
func (s *Service) thresholdFor(ctx context.Context, userID string, a Alert) (*PersonalThreshold, bool, error) {
	if _, ok := DefaultAbove(a.Rule); !ok {
		return nil, false, nil
	}
	q := s.DB.Read()
	rows, err := q.ListUserAlertThresholdsOfRule(ctx, queries.ListUserAlertThresholdsOfRuleParams{
		UserID: userID, Rule: a.Rule,
	})
	if err != nil {
		return nil, false, fmt.Errorf("alerts: the thresholds of %s: %w", userID, err)
	}
	hidden, err := hiddenFor(ctx, q, userID, a.ID)
	if err != nil {
		return nil, false, err
	}
	t, ok := governing(thresholdsOf(rows), a)
	if !ok {
		return nil, hidden, nil
	}
	return &t, hidden, nil
}

// thresholdChecks returns the checks of the vitals alerts of the
// observations, dropping them all when no user has a threshold of their
// rules, so that a report opens no write transaction for them.
func (s *Service) thresholdChecks(ctx context.Context, checks []thresholdCheck) []thresholdCheck {
	if len(checks) == 0 {
		return nil
	}
	rules := map[string]bool{}
	for _, c := range checks {
		rules[c.alert.Rule] = true
	}
	for rule := range rules {
		rows, err := s.DB.Read().ListAlertThresholdsOfRule(ctx, rule)
		if err != nil {
			s.Log.Warn("alerts: can't read the thresholds", "rule", rule, "error", err.Error())
			return checks
		}
		if len(rows) > 0 {
			return checks
		}
	}
	// An alert whose thresholds were all deleted has no state left: their
	// deletion deleted it.
	return nil
}
