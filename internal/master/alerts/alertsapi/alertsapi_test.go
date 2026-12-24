package alertsapi_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/analitika-tech/myLab/internal/master/alerts"
	"github.com/analitika-tech/myLab/internal/master/alerts/alertsapi"
	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/api/ssetest"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/events"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/mail"
	"github.com/analitika-tech/myLab/internal/master/mail/mailtest"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/streams"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
)

// server is the API with the alerts' operations, authenticated with
// sessions, and the world of its services.
type server struct {
	t        *testing.T
	api      *api.API
	w        *testworld.World
	sessions *auth.Service
	broker   *events.Broker
	pub      alerts.Publisher
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	b := events.New()
	renderer, err := mail.NewRenderer("https://lab.example.com")
	if err != nil {
		t.Fatal(err)
	}
	outbox, _ := mailtest.NewOutbox(t, w.DB, w.Keyring, w.Audit)
	s := alerts.New(alerts.Deps{DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Renderer: renderer, Outbox: outbox,
		APIAlert: alertsapi.APIAlert, Audit: w.Audit, Log: log}, alerts.Config{Scale: 0.1})
	alertsapi.RegisterAlerts(a, s, b, streams.New(sessions, w.RBAC, nil, log))
	alertsapi.RegisterSilences(a, s)
	alertsapi.RegisterThresholds(a, s)
	alertsapi.RegisterNotifications(a, s)
	alertsapi.RegisterChecks(a, s)
	return &server{t: t, api: a, w: w, sessions: sessions, broker: b, pub: alertsapi.NewPublisher(b)}
}

func (s *server) signIn(u users.User) string {
	s.t.Helper()
	var tok string
	err := s.w.DB.WriteTx(s.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := s.sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
		tok = string(v.Reveal())
		return err
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return tok
}

// get serves a GET of the path with the token, and decodes its JSON into v,
// when it isn't nil.
func (s *server) get(path, tok string, v any) *httptest.ResponseRecorder {
	s.t.Helper()
	return s.do(http.MethodGet, path, tok, nil, v)
}

// do serves a request of the method and the path with the token and the
// body as JSON, unless it's nil, and decodes a 2xx's JSON into v, when it
// isn't nil.
func (s *server) do(method, path, tok string, body, v any) *httptest.ResponseRecorder {
	s.t.Helper()
	var rd *strings.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			s.t.Fatal(err)
		}
		rd = strings.NewReader(string(b))
	} else {
		rd = strings.NewReader("")
	}
	r := httptest.NewRequestWithContext(s.t.Context(), method, path, rd)
	r.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	s.api.ServeHTTP(rec, r)
	if v != nil && rec.Code/100 == 2 {
		if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
			s.t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return rec
}

// alert stores a firing alert of the project, with its history, and
// publishes its change.
func (s *server) alert(projectID, rule string) alerts.Alert {
	s.t.Helper()
	now := time.Now().UTC().Truncate(time.Millisecond)
	a := alerts.Alert{ID: ids.New(), ProjectID: projectID, Rule: rule, Severity: alerts.Critical, State: alerts.Firing,
		Target:  alerts.Target{Type: alerts.TargetService, ID: "svc-" + rule, Name: "shop_web"},
		Summary: "Service shop_web: 0 of 1 tasks run", Value: new(0.0), StartedAt: now, FiredAt: now}
	err := s.w.DB.WriteTx(s.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		err := q.CreateAlert(ctx, queries.CreateAlertParams{ID: a.ID, ProjectID: projectID, Rule: rule,
			Severity: string(a.Severity), TargetType: a.Target.Type, TargetID: a.Target.ID, TargetName: a.Target.Name,
			State: string(a.State), Summary: a.Summary, Value: a.Value, StartedAt: store.TimeToDB(now),
			FiredAt: store.NullTimeToDB(now)})
		if err != nil {
			return err
		}
		for _, st := range []alerts.State{alerts.Pending, alerts.Firing} {
			err = q.CreateAlertChange(ctx, queries.CreateAlertChangeParams{ID: ids.New(), AlertID: a.ID, State: string(st),
				Severity: string(a.Severity), Summary: a.Summary, At: store.TimeToDB(now)})
			if err != nil {
				return err
			}
		}
		return s.pub.Changed(ctx, alerts.ChangeFiring, a)
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return a
}

type problem struct {
	Code   string `json:"code"`
	Errors []struct {
		Location, Message string
	} `json:"errors"`
}

func checkProblem(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var p problem
	if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code != code {
		t.Errorf("%s: %d %s, want %d %s", what, rec.Code, rec.Body, status, code)
	}
}

// The rules are listed with their durations as the master applies them,
// MYLAB_ALERTS_DURATION_SCALE included, and the filter of the rules is
// their names.
func TestRules(t *testing.T) {
	s := newServer(t)
	tok := s.signIn(s.w.User(t))
	var page api.Page[alertsapi.AlertRule]
	if rec := s.get(alertsapi.RulesPath, tok, &page); rec.Code != http.StatusOK {
		t.Fatalf("the rules: %d %s", rec.Code, rec.Body)
	}
	var names []string
	for _, r := range page.Items {
		names = append(names, r.Name)
		if r.Name == alerts.RuleDisk && (r.ForSeconds != 30 || len(r.Thresholds) != 2 || r.Thresholds[1].Above != 95 ||
			r.Thresholds[1].Severity != "critical") {
			t.Errorf("the disk rule is %+v", r)
		}
	}
	if !slices.Equal(names, alerts.RuleNames()) || page.NextCursor != nil {
		t.Errorf("the rules are %v, %v", names, page.NextCursor)
	}
	// The list's filter of the rules is an enum of the same names.
	doc := s.api.OpenAPI()
	for _, p := range doc.Paths[alertsapi.AlertsPath].Get.Parameters {
		if p.Name != "rule" {
			continue
		}
		var enum []string
		for _, v := range p.Schema.Enum {
			enum = append(enum, v.(string))
		}
		if !slices.Equal(enum, alerts.RuleNames()) {
			t.Errorf("the filter's rules are %v, want %v", enum, alerts.RuleNames())
		}
	}
}

// A user lists and gets the alerts of the projects in which they hold
// alerts.read: another's are a 404, scope=platform needs alerts.read_all,
// and an admin reads them all.
func TestListAndGet(t *testing.T) {
	s := newServer(t)
	owner, viewer := s.w.User(t), s.w.User(t)
	a, b := s.w.Project(t, owner), s.w.Project(t, owner)
	s.w.Bind(t, a, viewer, rbac.ViewerRole)
	inA, inB := s.alert(a, alerts.RuleServiceDown), s.alert(b, alerts.RuleServiceDown)
	tok, admin := s.signIn(viewer), s.signIn(s.w.User(t, rbac.AdminRole))

	var page api.Page[alertsapi.Alert]
	if rec := s.get(alertsapi.AlertsPath, tok, &page); rec.Code != http.StatusOK || len(page.Items) != 1 ||
		page.Items[0].ID != inA.ID || page.Items[0].State != "firing" || page.Items[0].Target.Type != "service" ||
		page.Items[0].ResolvedAt != nil || page.Items[0].FiredAt == nil {
		t.Errorf("the viewer's list: %d %s", rec.Code, rec.Body)
	}
	checkProblem(t, "the viewer's list of b", s.get(alertsapi.AlertsPath+"?project_id="+b, tok, nil), 404, "project_not_found")
	checkProblem(t, "the viewer's platform list", s.get(alertsapi.AlertsPath+"?scope=platform", tok, nil), 403,
		rbac.CodePermissionDenied)
	checkProblem(t, "an unknown rule", s.get(alertsapi.AlertsPath+"?rule=ram", tok, nil), 422, "validation_failed")
	if rec := s.get(alertsapi.AlertsPath+"?scope=platform&state=firing", admin, &page); rec.Code != http.StatusOK ||
		len(page.Items) != 2 || page.Items[0].ID != inB.ID {
		t.Errorf("the admin's platform list: %d %s", rec.Code, rec.Body)
	}
	if rec := s.get(alertsapi.AlertsPath+"?state=resolved", admin, &page); rec.Code != http.StatusOK || len(page.Items) != 0 {
		t.Errorf("the resolved ones: %d %s", rec.Code, rec.Body)
	}

	var d alertsapi.AlertDetail
	if rec := s.get(alertsapi.AlertsPath+"/"+inA.ID, tok, &d); rec.Code != http.StatusOK || d.ID != inA.ID ||
		len(d.History) != 2 || d.History[0].State != "pending" || d.History[1].State != "firing" {
		t.Errorf("the viewer's alert: %d %s", rec.Code, rec.Body)
	}
	checkProblem(t, "the viewer's get of b's", s.get(alertsapi.AlertsPath+"/"+inB.ID, tok, nil), 404, "alert_not_found")
	checkProblem(t, "an alert that doesn't exist", s.get(alertsapi.AlertsPath+"/"+ids.New(), admin, nil), 404, "alert_not_found")
}

// The stream sends the changes of the alerts that the user may read, as
// they may when each is sent, that its filters select.
func TestStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		owner, viewer := s.w.User(t), s.w.User(t)
		a, b := s.w.Project(t, owner), s.w.Project(t, owner)
		s.w.Bind(t, a, viewer, rbac.ViewerRole)
		tok := s.signIn(viewer)
		open := func(query string) (*ssetest.Conn, context.CancelFunc) {
			ctx, cancel := context.WithCancel(t.Context())
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, alertsapi.StreamPath+query, nil)
			r.Header.Set("Authorization", "Bearer "+tok)
			c := ssetest.NewConn()
			go s.api.ServeHTTP(c, r)
			synctest.Wait()
			return c, cancel
		}
		all, stopAll := open("")
		defer stopAll()
		cpu, stopCPU := open("?rule=cpu")
		defer stopCPU()
		inA := s.alert(a, alerts.RuleServiceDown)
		s.alert(b, alerts.RuleServiceDown)
		cpuA := s.alert(a, alerts.RuleCPU)
		synctest.Wait()
		changes := func(c *ssetest.Conn) []string {
			var out []string
			for _, e := range c.Events() {
				var ch alertsapi.AlertChange
				if e.Name != "alert" || json.Unmarshal([]byte(e.Data), &ch) != nil {
					t.Errorf("an event %+v", e)
					continue
				}
				out = append(out, ch.Change+" "+ch.Alert.ID)
			}
			return out
		}
		if got := changes(all); !slices.Equal(got, []string{"firing " + inA.ID, "firing " + cpuA.ID}) {
			t.Errorf("the stream sent %v", got)
		}
		if got := changes(cpu); !slices.Equal(got, []string{"firing " + cpuA.ID}) {
			t.Errorf("the stream of cpu sent %v", got)
		}
		// A project that the viewer doesn't see is a 404 before it starts,
		// and the platform's a 403.
		c, cancel := open("?project_id=" + b)
		defer cancel()
		if c.Status() != http.StatusNotFound {
			t.Errorf("the stream of b: %d %s", c.Status(), c.Body())
		}
		c, cancel = open("?scope=platform")
		defer cancel()
		if c.Status() != http.StatusForbidden {
			t.Errorf("the platform's stream: %d %s", c.Status(), c.Body())
		}
	})
}

// A user creates, lists, gets, changes and deletes their own silences,
// which mark the alerts that they match for them alone; another user's are
// a 404; and the saved view round-trips.
func TestSilences(t *testing.T) {
	s := newServer(t)
	owner, a, b := s.w.User(t), s.w.User(t), s.w.User(t)
	p := s.w.Project(t, owner)
	s.w.Bind(t, p, a, rbac.ViewerRole)
	s.w.Bind(t, p, b, rbac.ViewerRole)
	al := s.alert(p, alerts.RuleCPU)
	tokA, tokB := s.signIn(a), s.signIn(b)

	var sil alertsapi.AlertSilence
	if rec := s.do(http.MethodPost, alertsapi.MySilencesPath, tokA, map[string]any{"alert_id": al.ID, "comment": "Forgejo Actions"},
		&sil); rec.Code != http.StatusCreated || sil.Rule == nil || *sil.Rule != "cpu" || sil.ExpiresAt != nil || sil.Comment != "Forgejo Actions" {
		t.Fatalf("the creation: %d %s", rec.Code, rec.Body)
	}
	checkProblem(t, "no matcher", s.do(http.MethodPost, alertsapi.MySilencesPath, tokA, map[string]any{"comment": "x"}, nil),
		422, "validation_failed")
	checkProblem(t, "an unknown rule", s.do(http.MethodPost, alertsapi.MySilencesPath, tokA, map[string]any{"rule": "ram"}, nil),
		422, "validation_failed")

	var page api.Page[alertsapi.Alert]
	if s.get(alertsapi.AlertsPath+"?silenced=hide", tokA, &page); len(page.Items) != 0 {
		t.Errorf("A's list without the silenced: %+v", page.Items)
	}
	if s.get(alertsapi.AlertsPath+"?silenced=only", tokA, &page); len(page.Items) != 1 || !page.Items[0].Silenced {
		t.Errorf("A's list of the silenced: %+v", page.Items)
	}
	if s.get(alertsapi.AlertsPath+"?silenced=hide", tokB, &page); len(page.Items) != 1 || page.Items[0].Silenced {
		t.Errorf("B's list: %+v", page.Items)
	}
	var d alertsapi.AlertDetail
	if s.get(alertsapi.AlertsPath+"/"+al.ID, tokA, &d); !d.Silenced || len(d.Silences) != 1 || d.Silences[0].ID != sil.ID {
		t.Errorf("A's alert: %+v", d)
	}

	var silences api.Page[alertsapi.AlertSilence]
	if s.get(alertsapi.MySilencesPath, tokA, &silences); len(silences.Items) != 1 {
		t.Errorf("A's silences: %+v", silences.Items)
	}
	if s.get(alertsapi.MySilencesPath, tokB, &silences); len(silences.Items) != 0 {
		t.Errorf("B's silences: %+v", silences.Items)
	}
	one := alertsapi.MySilencesPath + "/" + sil.ID
	checkProblem(t, "B's get of A's", s.get(one, tokB, nil), 404, "alert_silence_not_found")
	checkProblem(t, "B's change of A's", s.do(http.MethodPatch, one, tokB, map[string]any{"always": true}, nil), 404,
		"alert_silence_not_found")
	checkProblem(t, "B's deletion of A's", s.do(http.MethodDelete, one, tokB, nil, nil), 404, "alert_silence_not_found")
	in := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if rec := s.do(http.MethodPatch, one, tokA, map[string]any{"expires_at": in, "comment": "for an hour"}, &sil); rec.Code != http.StatusOK ||
		sil.ExpiresAt == nil || !sil.ExpiresAt.Equal(in) || sil.Comment != "for an hour" {
		t.Errorf("A's change: %d %s", rec.Code, rec.Body)
	}
	if rec := s.do(http.MethodDelete, one, tokA, nil, nil); rec.Code != http.StatusNoContent {
		t.Errorf("A's deletion: %d %s", rec.Code, rec.Body)
	}
	checkProblem(t, "A's get of the deleted", s.get(one, tokA, nil), 404, "alert_silence_not_found")

	var view alertsapi.AlertView
	if s.get(alertsapi.MyViewPath, tokA, &view); view.UpdatedAt != nil || view.Severity != nil {
		t.Errorf("a view never saved: %+v", view)
	}
	if rec := s.do(http.MethodPut, alertsapi.MyViewPath, tokA, map[string]any{"severity": "critical", "silenced": "hide"}, &view); rec.Code != http.StatusOK ||
		view.Severity == nil || *view.Severity != "critical" || view.Silenced == nil || *view.Silenced != "hide" || view.UpdatedAt == nil {
		t.Errorf("A's saved view: %d %s", rec.Code, rec.Body)
	}
	checkProblem(t, "a view with an unknown state", s.do(http.MethodPut, alertsapi.MyViewPath, tokA, map[string]any{"state": "x"}, nil),
		422, "validation_failed")
}

// The stream marks each change with the user's silences as they are when
// it's sent, filters them by silenced, and says when the user's silences
// change.
func TestStreamSilenced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		owner, a := s.w.User(t), s.w.User(t)
		p := s.w.Project(t, owner)
		s.w.Bind(t, p, a, rbac.ViewerRole)
		tok := s.signIn(a)
		open := func(query string) *ssetest.Conn {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, alertsapi.StreamPath+query, nil)
			r.Header.Set("Authorization", "Bearer "+tok)
			c := ssetest.NewConn()
			go s.api.ServeHTTP(c, r)
			synctest.Wait()
			return c
		}
		all, hide := open(""), open("?silenced=hide")
		if rec := s.do(http.MethodPost, alertsapi.MySilencesPath, tok, map[string]any{"rule": "cpu"}, nil); rec.Code != http.StatusCreated {
			t.Fatalf("the silence: %d %s", rec.Code, rec.Body)
		}
		synctest.Wait()
		cpu, disk := s.alert(p, alerts.RuleCPU), s.alert(p, alerts.RuleDisk)
		synctest.Wait()
		describe := func(c *ssetest.Conn) []string {
			var out []string
			for _, e := range c.Events() {
				if e.Name != "alert" {
					out = append(out, e.Name+" "+e.ID)
					continue
				}
				var ch alertsapi.AlertChange
				if err := json.Unmarshal([]byte(e.Data), &ch); err != nil {
					t.Fatal(err)
				}
				out = append(out, ch.Alert.ID+map[bool]string{true: " silenced", false: ""}[ch.Alert.Silenced])
			}
			return out
		}
		if got, want := describe(all), []string{"silences ", cpu.ID + " silenced", disk.ID}; !slices.Equal(got, want) {
			t.Errorf("the stream sent %v, want %v", got, want)
		}
		if got, want := describe(hide), []string{"silences ", disk.ID}; !slices.Equal(got, want) {
			t.Errorf("the stream without the silenced sent %v, want %v", got, want)
		}
	})
}

// A user sets, lists and deletes their own thresholds, which hide the
// alerts of their rule from them alone, in the list and the stream; one
// below the rule's default is a 422, and another user's a 404.
func TestThresholds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newServer(t)
		owner, a, b := s.w.User(t), s.w.User(t), s.w.User(t)
		p := s.w.Project(t, owner)
		s.w.Bind(t, p, a, rbac.ViewerRole)
		s.w.Bind(t, p, b, rbac.ViewerRole)
		cpu := s.alert(p, alerts.RuleCPU)
		tokA, tokB := s.signIn(a), s.signIn(b)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, alertsapi.StreamPath, nil)
		r.Header.Set("Authorization", "Bearer "+tokA)
		stream := ssetest.NewConn()
		go s.api.ServeHTTP(stream, r)
		synctest.Wait()

		var th alertsapi.AlertThreshold
		if rec := s.do(http.MethodPost, alertsapi.MyThresholdsPath, tokA, map[string]any{"rule": "cpu", "above": 99, "project_id": p},
			&th); rec.Code != http.StatusOK || th.Rule != "cpu" || th.Above != 99 || th.ForSeconds != 900 ||
			th.ProjectID == nil || *th.ProjectID != p || th.TargetID != nil {
			t.Fatalf("the threshold: %d %s", rec.Code, rec.Body)
		}
		synctest.Wait()
		var bad problem
		rec := s.do(http.MethodPost, alertsapi.MyThresholdsPath, tokA, map[string]any{"rule": "cpu", "above": 80}, nil)
		if rec.Code != 422 || json.Unmarshal(rec.Body.Bytes(), &bad) != nil || len(bad.Errors) != 1 ||
			bad.Errors[0].Location != "body.above" || !strings.Contains(bad.Errors[0].Message, "default, 90%") {
			t.Errorf("a threshold below the default: %d %s", rec.Code, rec.Body)
		}
		checkProblem(t, "a rule without levels", s.do(http.MethodPost, alertsapi.MyThresholdsPath, tokA,
			map[string]any{"rule": "run_failed", "above": 95}, nil), 422, "validation_failed")

		var page api.Page[alertsapi.Alert]
		if s.get(alertsapi.AlertsPath, tokA, &page); len(page.Items) != 0 {
			t.Errorf("A's list: %+v", page.Items)
		}
		if s.get(alertsapi.AlertsPath, tokB, &page); len(page.Items) != 1 {
			t.Errorf("B's list: %+v", page.Items)
		}
		var d alertsapi.AlertDetail
		if s.get(alertsapi.AlertsPath+"/"+cpu.ID, tokA, &d); !d.Hidden || d.Threshold == nil || d.Threshold.ID != th.ID {
			t.Errorf("A's alert: %+v", d)
		}
		// A change of the hidden alert isn't sent to A's stream.
		err := s.w.DB.WriteTx(t.Context(), func(ctx context.Context, _ *queries.Queries) error {
			return s.pub.Changed(ctx, alerts.ChangeResolved, cpu)
		})
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		var list api.Page[alertsapi.AlertThreshold]
		if s.get(alertsapi.MyThresholdsPath, tokA, &list); len(list.Items) != 1 || list.Items[0].ID != th.ID {
			t.Errorf("A's thresholds: %+v", list.Items)
		}
		if s.get(alertsapi.MyThresholdsPath, tokB, &list); len(list.Items) != 0 {
			t.Errorf("B's thresholds: %+v", list.Items)
		}
		one := alertsapi.MyThresholdsPath + "/" + th.ID
		checkProblem(t, "B's deletion of A's", s.do(http.MethodDelete, one, tokB, nil, nil), 404, "alert_threshold_not_found")
		if rec := s.do(http.MethodDelete, one, tokA, nil, nil); rec.Code != http.StatusNoContent {
			t.Errorf("A's deletion: %d %s", rec.Code, rec.Body)
		}
		synctest.Wait()
		if s.get(alertsapi.AlertsPath, tokA, &page); len(page.Items) != 1 {
			t.Errorf("A's list without the threshold: %+v", page.Items)
		}
		var got []string
		for _, e := range stream.Events() {
			got = append(got, e.Name)
		}
		if want := []string{"silences", "silences"}; !slices.Equal(got, want) {
			t.Errorf("A's stream sent %v, want %v: the threshold's changes, and not the hidden alert's", got, want)
		}
	})
}

// The caller's notification rules: a webhook's URL is never shown, but its
// host; on defaults to both changes; another user's is a 404
// alert_notification_not_found; an email's test is queued.
func TestNotifications(t *testing.T) {
	s := newServer(t)
	a, b := s.w.User(t), s.w.User(t)
	ta, tb := s.signIn(a), s.signIn(b)
	var hook alertsapi.AlertNotification
	rec := s.do(http.MethodPost, alertsapi.MyNotificationsPath, ta, map[string]any{
		"channel": "webhook", "webhook_url": "https://hooks.example.com/services/s3cr3t", "min_severity": "critical",
	}, &hook)
	if rec.Code != http.StatusCreated || strings.Contains(rec.Body.String(), "s3cr3t") {
		t.Fatalf("the webhook's creation: %d %s", rec.Code, rec.Body)
	}
	if hook.WebhookHost == nil || *hook.WebhookHost != "hooks.example.com" || !slices.Equal(hook.On, []string{"fired", "resolved"}) ||
		hook.MinSeverity != "critical" || hook.LastError != nil {
		t.Errorf("the webhook's rule is %+v", hook)
	}
	var email alertsapi.AlertNotification
	if rec := s.do(http.MethodPost, alertsapi.MyNotificationsPath, ta, map[string]any{"channel": "email", "on": []string{"resolved"}},
		&email); rec.Code != http.StatusCreated || email.WebhookHost != nil || !slices.Equal(email.On, []string{"resolved"}) {
		t.Fatalf("the email's creation: %d %s", rec.Code, rec.Body)
	}
	if rec := s.do(http.MethodPost, alertsapi.MyNotificationsPath, ta, map[string]any{"channel": "webhook",
		"webhook_url": "ftp://example.com"}, nil); rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "body.webhook_url") {
		t.Errorf("an ftp:// webhook: %d %s", rec.Code, rec.Body)
	}
	var page api.Page[alertsapi.AlertNotification]
	if rec := s.get(alertsapi.MyNotificationsPath, ta, &page); rec.Code != http.StatusOK || len(page.Items) != 2 ||
		strings.Contains(rec.Body.String(), "s3cr3t") {
		t.Errorf("A's list: %d %s", rec.Code, rec.Body)
	}
	if s.get(alertsapi.MyNotificationsPath, tb, &page); len(page.Items) != 0 {
		t.Errorf("B lists %+v", page.Items)
	}
	one := strings.Replace(alertsapi.MyNotificationPath, "{notification_id}", email.ID, 1)
	if rec := s.get(one, tb, nil); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "alert_notification_not_found") {
		t.Errorf("B's get of A's rule: %d %s", rec.Code, rec.Body)
	}
	var res alertsapi.AlertNotificationTest
	if rec := s.do(http.MethodPost, one+"/test", ta, nil, &res); rec.Code != http.StatusOK || res.Status != "queued" || res.Error != nil {
		t.Errorf("the email's test: %d %s", rec.Code, rec.Body)
	}
	if rec := s.do(http.MethodPost, one+"/test", tb, nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("B's test of A's rule: %d %s", rec.Code, rec.Body)
	}
	if rec := s.do(http.MethodDelete, one, ta, nil, nil); rec.Code != http.StatusNoContent {
		t.Errorf("the deletion: %d %s", rec.Code, rec.Body)
	}
	if rec := s.get(one, ta, nil); rec.Code != http.StatusNotFound {
		t.Errorf("a deleted rule: %d %s", rec.Code, rec.Body)
	}
}

// A project's URL check, as the API shows it: a command check's fields are
// null; a viewer reads it, and can't create one (403); another project's
// is a 404.
func TestChecks(t *testing.T) {
	s := newServer(t)
	owner, viewer := s.w.User(t), s.w.User(t)
	p := s.w.Project(t, owner)
	s.w.Bind(t, p, viewer, rbac.ViewerRole)
	to, tv := s.signIn(owner), s.signIn(viewer)
	path := strings.Replace(alertsapi.ChecksPath, "{project_id}", p, 1)
	var c alertsapi.AlertCheck
	rec := s.do(http.MethodPost, path, to, map[string]any{"name": "seaweedfs", "kind": "url",
		"url": "http://10.0.0.5:9333/cluster/status", "for_seconds": 120, "severity": "critical"}, &c)
	if rec.Code != http.StatusCreated {
		t.Fatalf("the creation: %d %s", rec.Code, rec.Body)
	}
	for _, null := range []string{`"command":null`, `"server_ids":null`, `"all":null`, `"no_root":null`, `"last_ok":null`} {
		if !strings.Contains(rec.Body.String(), null) {
			t.Errorf("the check lacks %s: %s", null, rec.Body)
		}
	}
	if *c.Method != "GET" || *c.ExpectedStatus != 200 || c.IntervalSeconds != 60 || c.TimeoutSeconds != 10 ||
		c.ForSeconds != 120 || c.Severity != "critical" {
		t.Errorf("the check is %+v", c)
	}
	var page api.Page[alertsapi.AlertCheck]
	if rec := s.get(path, tv, &page); rec.Code != http.StatusOK || len(page.Items) != 1 {
		t.Errorf("the viewer's list: %d %s", rec.Code, rec.Body)
	}
	if rec := s.do(http.MethodPost, path, tv, map[string]any{"name": "x", "kind": "url", "url": "http://x/"}, nil); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), "permission_denied") {
		t.Errorf("the viewer's creation: %d %s", rec.Code, rec.Body)
	}
	other := strings.Replace(alertsapi.CheckPath, "{project_id}", s.w.Project(t, owner), 1)
	if rec := s.get(strings.Replace(other, "{check_id}", c.ID, 1), to, nil); rec.Code != http.StatusNotFound ||
		!strings.Contains(rec.Body.String(), "alert_check_not_found") {
		t.Errorf("the check in another project: %d %s", rec.Code, rec.Body)
	}
}
