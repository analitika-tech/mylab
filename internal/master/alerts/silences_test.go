package alerts_test

import (
	"database/sql"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/alerts"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/password"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/useradmin"
	"github.com/analitika-tech/mylab/internal/master/users"
)

// silenceEnv is an env with a project p, which users a and b view, and a
// firing service_down in it.
type silenceEnv struct {
	*env
	p     projects.Project
	a, b  users.User
	alert alerts.Alert
}

func newSilenceEnv(t *testing.T) *silenceEnv {
	t.Helper()
	e := &silenceEnv{env: newEnv(t, 1)}
	owner := e.w.User(t)
	e.p = projects.Project{ID: e.w.Project(t, owner), ClusterType: projects.Swarm}
	e.a, e.b = e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.p.ID, e.a, rbac.ViewerRole)
	e.w.Bind(t, e.p.ID, e.b, rbac.ViewerRole)
	e.s.ApplyWatch(e.ctx, e.p, swarmInventory(0, 1))
	e.advance(3 * time.Minute)
	e.s.ApplyWatch(e.ctx, e.p, swarmInventory(0, 1))
	e.rec.take()
	e.alert = e.only(t, e.a, "")
	return e
}

// only returns the one alert that u lists with the silenced mode, and
// fails without exactly one.
func (e *silenceEnv) only(t *testing.T, u users.User, silenced string) alerts.Alert {
	t.Helper()
	list, err := e.s.List(testworld.As(e.ctx, u), alerts.Filter{Silenced: silenced}, "", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("%s's alerts (%s) are %+v, %v; want one", u.Email, silenced, list, err)
	}
	return list[0]
}

// none fails unless u lists no alert with the silenced mode.
func (e *silenceEnv) none(t *testing.T, u users.User, silenced string) {
	t.Helper()
	if list, err := e.s.List(testworld.As(e.ctx, u), alerts.Filter{Silenced: silenced}, "", 10); err != nil || len(list) != 0 {
		t.Errorf("%s's alerts (%s) are %+v, %v; want none", u.Email, silenced, list, err)
	}
}

// A user's silence silences the alerts that it matches for them alone:
// hide leaves them out of their list, only lists them alone, and show
// marks them; another user's list has them, unmarked, and can't read,
// change or delete the silence (404).
func TestSilenceIsPersonal(t *testing.T) {
	e := newSilenceEnv(t)
	asA, asB := testworld.As(e.ctx, e.a), testworld.As(e.ctx, e.b)
	changed, stop := e.s.WatchSilences(e.a.ID)
	defer stop()
	sil, err := e.s.CreateSilence(asA, alerts.NewSilence{
		Matchers: alerts.Matchers{Rule: alerts.RuleServiceDown, TargetType: alerts.TargetService, TargetID: "svc-web"},
		Comment:  "a known outage",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !sil.ExpiresAt.IsZero() || sil.UntilAlertID != "" || sil.Comment != "a known outage" {
		t.Errorf("the silence is %+v", sil)
	}
	select {
	case <-changed:
	default:
		t.Error("the creation wasn't told to A's streams")
	}
	e.none(t, e.a, alerts.SilencedHide)
	if a := e.only(t, e.a, alerts.SilencedOnly); !a.Silenced {
		t.Errorf("A's silenced alert isn't marked: %+v", a)
	}
	if a := e.only(t, e.a, ""); !a.Silenced {
		t.Error("A's list doesn't mark the alert")
	}
	if a := e.only(t, e.b, alerts.SilencedHide); a.Silenced {
		t.Error("B's alert is marked silenced")
	}
	e.none(t, e.b, alerts.SilencedOnly)
	d, err := e.s.Get(asA, e.alert.ID)
	if err != nil || !d.Silenced || len(d.Silences) != 1 || d.Silences[0].ID != sil.ID {
		t.Errorf("A's alert detail: %+v, %v", d, err)
	}
	if d, _ := e.s.Get(asB, e.alert.ID); d.Silenced || len(d.Silences) != 0 {
		t.Errorf("B's alert detail has silences: %+v", d.Silences)
	}

	if _, err := e.s.GetSilence(asB, sil.ID); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("B's get of A's silence: %v, want a 404", err)
	}
	if _, err := e.s.UpdateSilence(asB, sil.ID, alerts.SilenceUpdate{Always: true}); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("B's change of A's silence: %v, want a 404", err)
	}
	if err := e.s.DeleteSilence(asB, sil.ID); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("B's deletion of A's silence: %v, want a 404", err)
	}
	if list, _ := e.s.ListSilences(asB, "", 10); len(list) != 0 {
		t.Errorf("B lists %+v", list)
	}
	if list, _ := e.s.ListSilences(asA, "", 10); len(list) != 1 {
		t.Errorf("A lists %+v", list)
	}
	if err := e.s.DeleteSilence(asA, sil.ID); err != nil {
		t.Fatal(err)
	}
	e.only(t, e.a, alerts.SilencedHide)
}

// A silence that expires stops matching at once, and the expiry job
// deletes it, which A's streams hear of; the alert, still firing, is back.
func TestSilenceExpires(t *testing.T) {
	e := newSilenceEnv(t)
	asA := testworld.As(e.ctx, e.a)
	sil, err := e.s.CreateSilence(asA, alerts.NewSilence{AlertID: e.alert.ID, ExpiresAt: e.now.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if sil.Rule != alerts.RuleServiceDown || sil.ProjectID != e.p.ID || sil.TargetID != "svc-web" || sil.TargetType != "service" {
		t.Errorf("the silence of the alert has the matchers %+v", sil.Matchers)
	}
	e.none(t, e.a, alerts.SilencedHide)
	changed, stop := e.s.WatchSilences(e.a.ID)
	defer stop()
	e.advance(time.Minute)
	e.only(t, e.a, alerts.SilencedHide)
	if list, _ := e.s.ListSilences(asA, "", 10); len(list) != 0 {
		t.Errorf("an expired silence is listed: %+v", list)
	}
	if err := e.s.ExpireSilences(e.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Error("the expiry wasn't told to A's streams")
	}
}

// A silence until an alert resolves ends with it, which A's streams hear
// of; one of an alert that has resolved is refused; and a change of its
// expiry makes it an ordinary one.
func TestSilenceUntilResolved(t *testing.T) {
	e := newSilenceEnv(t)
	asA := testworld.As(e.ctx, e.a)
	sil, err := e.s.CreateSilence(asA, alerts.NewSilence{AlertID: e.alert.ID, UntilResolved: true})
	if err != nil || sil.UntilAlertID != e.alert.ID || !sil.ExpiresAt.IsZero() {
		t.Fatalf("the silence is %+v, %v", sil, err)
	}
	changed, stop := e.s.WatchSilences(e.a.ID)
	defer stop()
	e.s.ApplyWatch(e.ctx, e.p, swarmInventory(1, 1))
	if list, _ := e.s.ListSilences(asA, "", 10); len(list) != 0 {
		t.Errorf("a silence until the alert resolved outlived it: %+v", list)
	}
	select {
	case <-changed:
	default:
		t.Error("the silence's end wasn't told to A's streams")
	}
	if _, err := e.s.CreateSilence(asA, alerts.NewSilence{AlertID: e.alert.ID, UntilResolved: true}); !apperr.Is(err, apperr.Conflict) {
		t.Errorf("a silence until a resolved alert resolves: %v, want a 409", err)
	}

	// Down again: a new alert, whose until silence becomes an ordinary
	// one by a change of its expiry.
	e.s.ApplyWatch(e.ctx, e.p, swarmInventory(0, 1))
	list, err := e.s.List(asA, alerts.Filter{State: alerts.Pending}, "", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("the pending alerts are %+v, %v", list, err)
	}
	pending := list[0]
	sil, err = e.s.CreateSilence(asA, alerts.NewSilence{AlertID: pending.ID, UntilResolved: true})
	if err != nil {
		t.Fatal(err)
	}
	upd, err := e.s.UpdateSilence(asA, sil.ID, alerts.SilenceUpdate{ExpiresAt: e.now.Add(time.Hour), Comment: new("for an hour")})
	if err != nil || upd.UntilAlertID != "" || !upd.ExpiresAt.Equal(e.now.Add(time.Hour)) || upd.Comment != "for an hour" {
		t.Errorf("the changed silence is %+v, %v", upd, err)
	}
	// The pending alert clears: the silence, no longer until it, stays.
	e.s.ApplyWatch(e.ctx, e.p, swarmInventory(1, 1))
	if list, _ := e.s.ListSilences(asA, "", 10); len(list) != 1 {
		t.Errorf("after the alert cleared, the silences are %+v", list)
	}
}

// A silence's request is checked: a matcher or an alert, not both; until
// resolved with an alert, without an expiry; an expiry to come; a project
// or an alert that the caller may read.
func TestSilenceValidation(t *testing.T) {
	e := newSilenceEnv(t)
	asA := testworld.As(e.ctx, e.a)
	outsider := e.w.User(t)
	for _, c := range []struct {
		what string
		ns   alerts.NewSilence
		kind apperr.Kind
	}{
		{"no matcher", alerts.NewSilence{Comment: "x"}, apperr.Validation},
		{"an alert and a matcher", alerts.NewSilence{AlertID: e.alert.ID, Matchers: alerts.Matchers{Rule: "cpu"}}, apperr.Validation},
		{"until resolved without an alert", alerts.NewSilence{Matchers: alerts.Matchers{Rule: "cpu"}, UntilResolved: true}, apperr.Validation},
		{"until resolved with an expiry", alerts.NewSilence{AlertID: e.alert.ID, UntilResolved: true, ExpiresAt: e.now.Add(time.Hour)}, apperr.Validation},
		{"a past expiry", alerts.NewSilence{Matchers: alerts.Matchers{Rule: "cpu"}, ExpiresAt: e.now.Add(-time.Second)}, apperr.Validation},
		{"a project that A doesn't see", alerts.NewSilence{Matchers: alerts.Matchers{ProjectID: e.w.Project(t, outsider)}}, apperr.NotFound},
		{"an alert that doesn't exist", alerts.NewSilence{AlertID: "01a27900-0000-7000-8000-000000000000"}, apperr.NotFound},
	} {
		if _, err := e.s.CreateSilence(asA, c.ns); !apperr.Is(err, c.kind) {
			t.Errorf("%s: %v, want %s", c.what, err, c.kind)
		}
	}
	if _, err := e.s.CreateSilence(testworld.As(e.ctx, outsider), alerts.NewSilence{AlertID: e.alert.ID}); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("a silence of an alert that the outsider may not read: %v, want a 404", err)
	}
	if _, err := e.s.UpdateSilence(asA, "x", alerts.SilenceUpdate{Always: true, ExpiresAt: e.now.Add(time.Hour)}); !apperr.Is(err, apperr.Validation) {
		t.Errorf("a change to always and an expiry: %v", err)
	}
}

// A user's saved filters are their own: empty until saved, replaced by
// each save, and limited to the filters' names.
func TestView(t *testing.T) {
	e := newSilenceEnv(t)
	asA, asB := testworld.As(e.ctx, e.a), testworld.As(e.ctx, e.b)
	if v, at, err := e.s.GetView(asA); err != nil || len(v) != 0 || !at.IsZero() {
		t.Errorf("a view never saved: %v, %v, %v", v, at, err)
	}
	if _, _, err := e.s.SetView(asA, alerts.View{"severity": "critical", "state": "firing", "rule": ""}); err != nil {
		t.Fatal(err)
	}
	if v, at, err := e.s.GetView(asA); err != nil || !maps.Equal(v, alerts.View{"severity": "critical", "state": "firing"}) || at.IsZero() {
		t.Errorf("A's view: %v, %v, %v", v, at, err)
	}
	if v, _, _ := e.s.GetView(asB); len(v) != 0 {
		t.Errorf("B's view is %v", v)
	}
	if _, _, err := e.s.SetView(asA, alerts.View{"silenced": "hide"}); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := e.s.GetView(asA); !maps.Equal(v, alerts.View{"silenced": "hide"}) {
		t.Errorf("A's view after another save: %v", v)
	}
	if _, _, err := e.s.SetView(asA, alerts.View{"colour": "red"}); !apperr.Is(err, apperr.Validation) {
		t.Errorf("an unknown filter: %v", err)
	}
}

// A user's silences, saved filters, notification rules, with what they
// queued, and thresholds go with their account.
func TestRemovedUser(t *testing.T) {
	e := newSilenceEnv(t)
	asA := testworld.As(e.ctx, e.a)
	if _, err := e.s.CreateSilence(asA, alerts.NewSilence{Matchers: alerts.Matchers{Rule: "cpu"}}); err != nil {
		t.Fatal(err)
	}
	_, err := e.s.CreateNotification(asA, alerts.NewNotification{Channel: alerts.ChannelEmail, OnResolved: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.s.SetThreshold(asA, alerts.NewThreshold{Rule: alerts.RuleCPU, Above: 95}); err != nil {
		t.Fatal(err)
	}
	// The firing service_down resolves: its email waits for A's window.
	e.s.ApplyWatch(e.ctx, e.p, swarmInventory(1, 1))
	if _, _, err := e.s.SetView(asA, alerts.View{"state": "firing"}); err != nil {
		t.Fatal(err)
	}
	sessions := auth.New(e.w.DB, e.w.Users, e.w.Audit, password.NewHasher(), slog.New(slog.DiscardHandler),
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	admins := useradmin.New(e.w.DB, e.w.RBAC, sessions, pats.New(e.w.DB, e.w.RBAC, e.w.Audit, nil, nil, slog.New(slog.DiscardHandler)), e.w.Audit)
	admins.AddRemovalHook(e.s.UserRemoved)
	if err := admins.Remove(testworld.As(e.ctx, e.w.User(t, rbac.AdminRole)), e.a.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := e.w.DB.Read().CountUserAlertSilences(e.ctx, e.a.ID); err != nil || n != 0 {
		t.Errorf("the removed user has %d silences, %v", n, err)
	}
	if _, err := e.w.DB.Read().GetAlertView(e.ctx, e.a.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("the removed user's view: %v, want none", err)
	}
	if n, err := e.w.DB.Read().CountUserAlertNotifications(e.ctx, e.a.ID); err != nil || n != 0 {
		t.Errorf("the removed user has %d notification rules, %v", n, err)
	}
	if n, err := e.w.DB.Read().CountUserAlertThresholds(e.ctx, e.a.ID); err != nil || n != 0 {
		t.Errorf("the removed user has %d thresholds, %v", n, err)
	}
	e.advance(time.Hour)
	if err := e.s.SendNotifications(e.ctx); err != nil {
		t.Fatal(err)
	}
	if m := e.mail.take(); len(m) != 0 {
		t.Errorf("the removed user got %+v", m)
	}
}

// Silenced matches the active silences alone.
func TestSilenced(t *testing.T) {
	now := time.Now()
	a := alerts.Alert{Rule: "cpu", ProjectID: "p", Severity: alerts.Warning, Target: alerts.Target{Type: "server", ID: "s1"}}
	for _, c := range []struct {
		sil  alerts.Silence
		want bool
	}{
		{alerts.Silence{Matchers: alerts.Matchers{Rule: "cpu"}}, true},
		{alerts.Silence{Matchers: alerts.Matchers{Rule: "cpu", TargetID: "s2"}}, false},
		{alerts.Silence{Matchers: alerts.Matchers{Severity: alerts.Critical}}, false},
		{alerts.Silence{Matchers: alerts.Matchers{ProjectID: "p", TargetType: "server"}}, true},
		{alerts.Silence{Matchers: alerts.Matchers{Rule: "cpu"}, ExpiresAt: now}, false},
		{alerts.Silence{Matchers: alerts.Matchers{Rule: "cpu"}, ExpiresAt: now.Add(time.Second)}, true},
	} {
		if got := alerts.Silenced([]alerts.Silence{c.sil}, a, now); got != c.want {
			t.Errorf("%+v: %v, want %v", c.sil, got, c.want)
		}
	}
	if slices.ContainsFunc([]alerts.Silence{}, func(alerts.Silence) bool { return true }) {
		t.Fatal("unreachable")
	}
}
