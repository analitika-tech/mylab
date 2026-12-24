package auditlogapi_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/auditlog"
	"github.com/analitika-tech/myLab/internal/master/auditlog/auditlogapi"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
)

// server is the API with the operations of the audit log, authenticated
// with sessions, and the world of its services.
type server struct {
	t        *testing.T
	h        http.Handler
	w        *testworld.World
	sessions *auth.Service
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	auditlogapi.RegisterAuditLog(a, auditlog.New(w.Audit, w.RBAC))
	return &server{t: t, h: a, w: w, sessions: sessions}
}

// signIn returns the token of a new session of the user.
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

// get serves a GET of the path with the bearer token, unless it's "".
func (s *server) get(path, tok string) *httptest.ResponseRecorder {
	s.t.Helper()
	r := httptest.NewRequestWithContext(s.t.Context(), http.MethodGet, path, nil)
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, r)
	return rec
}

// decode decodes the JSON body of a response with the status into v, or
// fails the test.
func decode(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, v any) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("%s = %d %s, want %d", what, rec.Code, rec.Body, status)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("%s: the body %s: %v", what, rec.Body, err)
	}
}

// checkProblem fails the test unless the response is a problem with the
// status and the code, and with exactly the errors, each "location:
// message": none when none are given.
func checkProblem(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string, errs ...string) {
	t.Helper()
	var p struct {
		Code   string `json:"code"`
		Errors []struct {
			Location string `json:"location"`
			Message  string `json:"message"`
		} `json:"errors"`
	}
	if rec.Code != status || rec.Header().Get("Content-Type") != "application/problem+json" ||
		json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code != code {
		t.Errorf("%s = %d %s, want a %d %s problem", what, rec.Code, rec.Body, status, code)
		return
	}
	var got []string
	for _, e := range p.Errors {
		got = append(got, e.Location+": "+e.Message)
	}
	if !slices.Equal(got, errs) {
		t.Errorf("%s: the errors are %q, want %q", what, got, errs)
	}
}

// projectPath returns the path of the audit events of the project with the
// ID.
func projectPath(id string) string {
	return strings.Replace(auditlogapi.ProjectAuditEventsPath, "{project_id}", id, 1)
}

// page is a page of a list of audit events.
type page struct {
	Items      []auditlogapi.Event `json:"items"`
	NextCursor *string             `json:"next_cursor"`
}

// eventLog is the audit log of the test: the events that it stores, numbered
// from 1, each a minute after the one before.
type eventLog struct {
	s *server
	// start is the time of the event 0, which doesn't exist.
	start time.Time
	// ids are the IDs of the events, by number.
	ids []string
}

// at returns the time of the event with the number n.
func (l *eventLog) at(n int) time.Time {
	return l.start.Add(time.Duration(n) * time.Minute)
}

// store stores the events, numbered from 1, in order, as the audit log
// stores them: each with a new ID, which sorts after those before it.
func (l *eventLog) store(events []queries.CreateAuditEventParams) {
	l.s.t.Helper()
	l.ids = []string{""}
	err := l.s.w.DB.WriteTx(l.s.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		for i, e := range events {
			e.ID = ids.New()
			e.OccurredAt = store.TimeToDB(l.at(i + 1))
			e.Outcome = cmpOr(e.Outcome, string(audit.Success))
			e.Details = cmpOr(e.Details, "{}")
			if err := q.CreateAuditEvent(ctx, e); err != nil {
				return err
			}
			l.ids = append(l.ids, e.ID)
		}
		return nil
	})
	if err != nil {
		l.s.t.Fatal(err)
	}
}

// cmpOr returns s, or def when s is "".
func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// numbers returns the numbers of the events with the IDs.
func (l *eventLog) numbers(eventIDs []string) []int {
	ns := []int{}
	for _, id := range eventIDs {
		ns = append(ns, slices.Index(l.ids, id))
	}
	return ns
}

// list returns the numbers of the events of the list at the path, with the
// query, following its cursors with pages of up to limit events, and the
// number of pages.
func (l *eventLog) list(what, path string, query url.Values, limit int, tok string) (numbers []int, pages int) {
	l.s.t.Helper()
	query = maps.Clone(query)
	if query == nil {
		query = url.Values{}
	}
	if limit > 0 {
		query.Set("limit", strconv.Itoa(limit))
	}
	var eventIDs []string
	for {
		var p page
		decode(l.s.t, what, l.s.get(path+"?"+query.Encode(), tok), http.StatusOK, &p)
		pages++
		if p.Items == nil {
			l.s.t.Fatalf("%s: items is null, want an array", what)
		}
		if limit > 0 && len(p.Items) > limit {
			l.s.t.Fatalf("%s: a page has %d events, over the limit of %d", what, len(p.Items), limit)
		}
		for _, e := range p.Items {
			eventIDs = append(eventIDs, e.ID)
		}
		if p.NextCursor == nil {
			return l.numbers(eventIDs), pages
		}
		if pages > 100 {
			l.s.t.Fatalf("%s: over 100 pages", what)
		}
		query.Set("cursor", *p.NextCursor)
	}
}

// values returns the query of the key-value pairs.
func values(kv ...string) url.Values {
	if len(kv)%2 != 0 {
		panic("values: the key " + kv[len(kv)-1] + " has no value")
	}
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

// ptr returns a pointer to s.
func ptr(s string) *string { return &s }

// The fixture of the tests: an admin, the owner, a maintainer and a viewer
// of project A, a member of project B only, and an outsider, and a log of
// twelve events about both projects and the platform.
type fixture struct {
	s                                             *server
	log                                           *eventLog
	projectA, projectB                            string
	admin, ownerA, maintainerA, viewerA, outsider string
	memberB                                       string
	adaID, graceID, workerID, roleID, serverID    string
	adaEmail, graceEmail                          string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	s := newServer(t)
	w := s.w
	owner, ownerB := w.User(t), w.User(t)
	maintainer, viewer, memberB := w.User(t), w.User(t), w.User(t)
	f := &fixture{
		s:        s,
		projectA: w.Project(t, owner),
		projectB: w.Project(t, ownerB),
		admin:    s.signIn(w.User(t, rbac.AdminRole)),
		outsider: s.signIn(w.User(t)),
		adaID:    ids.New(), graceID: ids.New(), workerID: ids.New(), roleID: ids.New(), serverID: ids.New(),
		adaEmail: "ada@example.com", graceEmail: "grace@example.com",
	}
	w.Bind(t, f.projectA, maintainer, rbac.MaintainerRole)
	w.Bind(t, f.projectA, viewer, rbac.ViewerRole)
	w.Bind(t, f.projectB, memberB, rbac.MaintainerRole)
	f.ownerA, f.maintainerA, f.viewerA, f.memberB = s.signIn(owner), s.signIn(maintainer), s.signIn(viewer), s.signIn(memberB)

	ada := func(e queries.CreateAuditEventParams) queries.CreateAuditEventParams {
		e.ActorType, e.ActorID, e.ActorEmail = string(audit.ActorUser), &f.adaID, &f.adaEmail
		return e
	}
	grace := func(e queries.CreateAuditEventParams) queries.CreateAuditEventParams {
		e.ActorType, e.ActorID, e.ActorEmail = string(audit.ActorUser), &f.graceID, &f.graceEmail
		return e
	}
	a, b := &f.projectA, &f.projectB
	f.log = &eventLog{s: s, start: time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)}
	f.log.store([]queries.CreateAuditEventParams{
		// 1
		ada(queries.CreateAuditEventParams{Action: string(audit.AuthSignedIn), TargetType: ptr("user"), TargetID: &f.adaID,
			Ip: ptr("192.0.2.1"), UserAgent: ptr("curl/8.11"), Details: `{"method":"password"}`}),
		// 2
		{ActorType: string(audit.ActorAnonymous), Action: string(audit.AuthSignInFailed), Outcome: string(audit.Failed),
			Ip: ptr("192.0.2.2"), Details: `{"reason":"wrong_password"}`},
		// 3
		ada(queries.CreateAuditEventParams{ProjectID: a, Action: string(audit.ProjectCreated), TargetType: ptr("project"), TargetID: a}),
		// 4
		ada(queries.CreateAuditEventParams{ProjectID: a, Action: string(audit.RoleBindingGranted), TargetType: ptr("user"), TargetID: &f.graceID}),
		// 5
		ada(queries.CreateAuditEventParams{Action: string(audit.RoleCreated), TargetType: ptr("role"), TargetID: &f.roleID}),
		// 6
		grace(queries.CreateAuditEventParams{ProjectID: a, Action: string(audit.ServerCreated), TargetType: ptr("server"), TargetID: &f.serverID}),
		// 7
		grace(queries.CreateAuditEventParams{ProjectID: b, Action: string(audit.AuthzDenied), Outcome: string(audit.Denied),
			Details: `{"permission":"project.delete"}`}),
		// 8
		{ActorType: string(audit.ActorWorker), ActorID: &f.workerID, ProjectID: a, Action: string(audit.WorkerRegistered),
			TargetType: ptr("server"), TargetID: &f.serverID},
		// 9
		grace(queries.CreateAuditEventParams{ProjectID: b, Action: string(audit.ProjectCreated), TargetType: ptr("project"), TargetID: b}),
		// 10
		ada(queries.CreateAuditEventParams{Action: string(audit.AuthSignedOut), TargetType: ptr("user"), TargetID: &f.adaID}),
		// 11
		{ActorType: string(audit.ActorSystem), Action: string(audit.MailFailed), Outcome: string(audit.Failed), TargetType: ptr("email"),
			Details: `{"attempts":10,"kind":"invite","last_error":{"stage":"dial","code":12345678901234567890}}`},
		// 12
		ada(queries.CreateAuditEventParams{ProjectID: a, Action: string(audit.ServerUpdated), TargetType: ptr("server"), TargetID: &f.serverID}),
	})
	return f
}

// An event shows every field, each null when the event doesn't have it, and
// its details as they're stored.
func TestEventShape(t *testing.T) {
	f := newFixture(t)
	var p struct {
		Items []map[string]any `json:"items"`
	}
	rec := f.s.get(auditlogapi.AuditEventsPath+"?limit=200", f.admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", auditlogapi.AuditEventsPath, rec.Code, rec.Body)
	}
	dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
	dec.UseNumber()
	if err := dec.Decode(&p); err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]any{}
	for _, e := range p.Items {
		byID[e["id"].(string)] = e
	}
	tests := []struct {
		n    int
		want map[string]any
	}{
		{1, map[string]any{
			"id":          f.log.ids[1],
			"occurred_at": "2026-12-03T09:01:00Z",
			"actor":       map[string]any{"type": "user", "id": f.adaID, "email": f.adaEmail, "token_id": nil},
			"project_id":  nil,
			"action":      "auth.signed_in",
			"target":      map[string]any{"type": "user", "id": f.adaID},
			"outcome":     "success",
			"ip":          "192.0.2.1",
			"user_agent":  "curl/8.11",
			"details":     map[string]any{"method": "password"},
		}},
		{8, map[string]any{
			"id":          f.log.ids[8],
			"occurred_at": "2026-12-03T09:08:00Z",
			"actor":       map[string]any{"type": "worker", "id": f.workerID, "email": nil, "token_id": nil},
			"project_id":  f.projectA,
			"action":      "worker.registered",
			"target":      map[string]any{"type": "server", "id": f.serverID},
			"outcome":     "success",
			"ip":          nil,
			"user_agent":  nil,
			"details":     map[string]any{},
		}},
		// A big number in the details stays as it's stored.
		{11, map[string]any{
			"id":          f.log.ids[11],
			"occurred_at": "2026-12-03T09:11:00Z",
			"actor":       map[string]any{"type": "system", "id": nil, "email": nil, "token_id": nil},
			"project_id":  nil,
			"action":      "mail.failed",
			"target":      map[string]any{"type": "email", "id": nil},
			"outcome":     "failed",
			"ip":          nil,
			"user_agent":  nil,
			"details": map[string]any{"attempts": json.Number("10"), "kind": "invite",
				"last_error": map[string]any{"stage": "dial", "code": json.Number("12345678901234567890")}},
		}},
		{7, map[string]any{
			"id":          f.log.ids[7],
			"occurred_at": "2026-12-03T09:07:00Z",
			"actor":       map[string]any{"type": "user", "id": f.graceID, "email": f.graceEmail, "token_id": nil},
			"project_id":  f.projectB,
			"action":      "authz.denied",
			"target":      map[string]any{"type": nil, "id": nil},
			"outcome":     "denied",
			"ip":          nil,
			"user_agent":  nil,
			"details":     map[string]any{"permission": "project.delete"},
		}},
	}
	for _, tt := range tests {
		if got := byID[f.log.ids[tt.n]]; !reflect.DeepEqual(got, tt.want) {
			t.Errorf("the event %d is\n%v, want\n%v", tt.n, got, tt.want)
		}
	}
}

// EventOf refuses details that aren't a JSON object, which the audit log
// never stores: a CHECK constraint of its table holds them to objects.
func TestEventOfInvalidDetails(t *testing.T) {
	for _, details := range []string{"", "null", "[]", `"text"`, "1", "{"} {
		if _, err := auditlogapi.EventOf(audit.Entry{ID: "an-event", Details: json.RawMessage(details)}); err == nil {
			t.Errorf("EventOf with the details %q succeeded, want an error", details)
		}
	}
}

// The list of the whole log filters, newest first, and pages.
func TestListAuditEvents(t *testing.T) {
	f := newFixture(t)
	at := func(n int) string { return f.log.at(n).Format(time.RFC3339) }
	tests := []struct {
		name  string
		query url.Values
		want  []int
	}{
		{"everything", nil, []int{12, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1}},
		{"a project", values("project_id", f.projectA), []int{12, 8, 6, 4, 3}},
		{"another project", values("project_id", f.projectB), []int{9, 7}},
		{"a project without events", values("project_id", ids.New()), []int{}},
		{"an actor type", values("actor_type", "user"), []int{12, 10, 9, 7, 6, 5, 4, 3, 1}},
		{"a user", values("actor_type", "user", "actor_id", f.graceID), []int{9, 7, 6}},
		{"a worker", values("actor_id", f.workerID), []int{8}},
		{"the system", values("actor_type", "system"), []int{11}},
		{"anonymous", values("actor_type", "anonymous"), []int{2}},
		{"an action prefix", values("action", "auth."), []int{10, 2, 1}},
		{"a shorter prefix", values("action", "role"), []int{5, 4}},
		{"a prefix with an underscore", values("action", "role_"), []int{4}},
		{"a whole action", values("action", "project.created"), []int{9, 3}},
		{"a target type", values("target_type", "server"), []int{12, 8, 6}},
		{"a target", values("target_type", "user", "target_id", f.adaID), []int{10, 1}},
		{"a target ID", values("target_id", f.serverID), []int{12, 8, 6}},
		{"a failure", values("outcome", "failed"), []int{11, 2}},
		{"a denial", values("outcome", "denied"), []int{7}},
		{"a success", values("outcome", "success"), []int{12, 10, 9, 8, 6, 5, 4, 3, 1}},
		{"a time range", values("since", at(3), "until", at(7)), []int{6, 5, 4, 3}},
		{"since", values("since", at(11)), []int{12, 11}},
		{"until", values("until", at(2)), []int{1}},
		// Without since, until never makes the range empty, even before
		// Go's zero time.
		{"an early until", values("until", "0000-06-01T00:00:00Z"), []int{}},
		{"a time range in another zone", values("since", f.log.at(3).In(time.FixedZone("", 3600)).Format(time.RFC3339),
			"until", f.log.at(5).In(time.FixedZone("", -3600)).Format(time.RFC3339)), []int{4, 3}},
		{"a combination", values("project_id", f.projectA, "action", "server.", "since", at(7)), []int{12}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, pages := f.log.list("GET "+auditlogapi.AuditEventsPath, auditlogapi.AuditEventsPath, tt.query, 0, f.admin)
			if !slices.Equal(got, tt.want) || pages != 1 {
				t.Errorf("the list is %v, in %d pages, want %v, in one", got, pages, tt.want)
			}
			// Pages of 2 list the same events, from where the previous
			// page ended.
			got, pages = f.log.list("GET "+auditlogapi.AuditEventsPath, auditlogapi.AuditEventsPath, tt.query, 2, f.admin)
			if wantPages := max(1, (len(tt.want)+1)/2); !slices.Equal(got, tt.want) || pages != wantPages {
				t.Errorf("in pages of 2, the list is %v, in %d pages, want %v, in %d", got, pages, tt.want, wantPages)
			}
		})
	}
}

// The list of a project's events filters only those, and pages.
func TestListProjectAuditEvents(t *testing.T) {
	f := newFixture(t)
	at := func(n int) string { return f.log.at(n).Format(time.RFC3339) }
	tests := []struct {
		name    string
		project string
		tok     string
		query   url.Values
		want    []int
	}{
		{"everything", f.projectA, f.maintainerA, nil, []int{12, 8, 6, 4, 3}},
		{"as the owner", f.projectA, f.ownerA, nil, []int{12, 8, 6, 4, 3}},
		{"as an admin", f.projectA, f.admin, nil, []int{12, 8, 6, 4, 3}},
		{"another project", f.projectB, f.memberB, nil, []int{9, 7}},
		// project_id isn't a filter of the project's list.
		{"another project's ID", f.projectA, f.maintainerA, values("project_id", f.projectB), []int{12, 8, 6, 4, 3}},
		{"an actor type", f.projectA, f.maintainerA, values("actor_type", "worker"), []int{8}},
		{"a user", f.projectA, f.maintainerA, values("actor_id", f.graceID), []int{6}},
		{"an action prefix", f.projectA, f.maintainerA, values("action", "server."), []int{12, 6}},
		{"a target", f.projectA, f.maintainerA, values("target_type", "user", "target_id", f.graceID), []int{4}},
		{"an outcome of another project", f.projectA, f.maintainerA, values("outcome", "denied"), []int{}},
		{"a denial", f.projectB, f.memberB, values("outcome", "denied"), []int{7}},
		{"a time range", f.projectA, f.maintainerA, values("since", at(5), "until", at(12)), []int{8, 6}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := projectPath(tt.project)
			got, pages := f.log.list("GET "+path, path, tt.query, 0, tt.tok)
			if !slices.Equal(got, tt.want) || pages != 1 {
				t.Errorf("the list is %v, in %d pages, want %v, in one", got, pages, tt.want)
			}
			got, pages = f.log.list("GET "+path, path, tt.query, 2, tt.tok)
			if wantPages := max(1, (len(tt.want)+1)/2); !slices.Equal(got, tt.want) || pages != wantPages {
				t.Errorf("in pages of 2, the list is %v, in %d pages, want %v, in %d", got, pages, tt.want, wantPages)
			}
		})
	}
}

// A page starts after the cursor's event, which needn't still match.
func TestCursor(t *testing.T) {
	f := newFixture(t)
	cursor := api.EncodeCursor(f.log.ids[9])
	got, _ := f.log.list("from 9", auditlogapi.AuditEventsPath, values("cursor", cursor), 0, f.admin)
	if want := []int{8, 7, 6, 5, 4, 3, 2, 1}; !slices.Equal(got, want) {
		t.Errorf("the page after the event 9 is %v, want %v", got, want)
	}
	got, _ = f.log.list("from 9 in A", projectPath(f.projectA), values("cursor", cursor), 0, f.maintainerA)
	if want := []int{8, 6, 4, 3}; !slices.Equal(got, want) {
		t.Errorf("the page of A after the event 9 is %v, want %v", got, want)
	}
	got, _ = f.log.list("from 1", auditlogapi.AuditEventsPath, values("cursor", api.EncodeCursor(f.log.ids[1])), 0, f.admin)
	if len(got) != 0 {
		t.Errorf("the page after the oldest event is %v, want none", got)
	}
}

// Invalid filters and cursors are validation errors, which name the query
// parameter.
func TestInvalidQueries(t *testing.T) {
	f := newFixture(t)
	at := func(n int) string { return url.QueryEscape(f.log.at(n).Format(time.RFC3339)) }
	for _, path := range []string{auditlogapi.AuditEventsPath, projectPath(f.projectA)} {
		tok := f.admin
		tests := []struct {
			query string
			// location is the parameter that the error names.
			location, message string
		}{
			{"cursor=" + url.QueryEscape("not a cursor!"), "query.cursor", "isn't a next_cursor that the API returned"},
			{"cursor=" + base64.RawURLEncoding.EncodeToString([]byte("not-an-id")), "query.cursor", "isn't a next_cursor that the API returned"},
			{"since=" + at(3) + "&until=" + at(3), "query.until", "must be later than since"},
			{"since=" + at(4) + "&until=" + at(3), "query.until", "must be later than since"},
			{"since=yesterday", "query.since", ""},
			{"until=2026-12-03", "query.until", ""},
			{"actor_type=robot", "query.actor_type", ""},
			{"outcome=maybe", "query.outcome", ""},
			{"action=" + strings.Repeat("a", 101), "query.action", ""},
			{"limit=0", "query.limit", ""},
			{"limit=201", "query.limit", ""},
		}
		for _, tt := range tests {
			what := "GET " + path + "?" + tt.query
			rec := f.s.get(path+"?"+tt.query, tok)
			var p struct {
				Code   string `json:"code"`
				Errors []struct {
					Location string `json:"location"`
					Message  string `json:"message"`
				} `json:"errors"`
			}
			if rec.Code != http.StatusUnprocessableEntity || json.Unmarshal(rec.Body.Bytes(), &p) != nil ||
				p.Code != "validation_failed" || len(p.Errors) != 1 || p.Errors[0].Location != tt.location ||
				(tt.message != "" && p.Errors[0].Message != tt.message) {
				t.Errorf("%s = %d %s, want a 422 validation_failed about %s", what, rec.Code, rec.Body, tt.location)
			}
		}
	}
}

// Only those allowed to read the events list them: audit.read_all for the
// whole log, and audit.read in the project for the project's events.
func TestAuthorization(t *testing.T) {
	f := newFixture(t)
	a, b, missing := projectPath(f.projectA), projectPath(f.projectB), projectPath(ids.New())
	tests := []struct {
		what   string
		path   string
		tok    string
		status int
		code   string
		errs   []string
	}{
		// A viewer sees the project, without audit.read.
		{"a viewer of A, in A", a, f.viewerA, http.StatusForbidden, "permission_denied", []string{"permission: audit.read"}},
		// A non-member doesn't see it.
		{"an outsider, in A", a, f.outsider, http.StatusNotFound, "project_not_found", nil},
		{"a maintainer of A, in B", b, f.maintainerA, http.StatusNotFound, "project_not_found", nil},
		{"the owner of A, in B", b, f.ownerA, http.StatusNotFound, "project_not_found", nil},
		{"a member of B, in A", a, f.memberB, http.StatusNotFound, "project_not_found", nil},
		{"an admin, in a missing project", missing, f.admin, http.StatusNotFound, "project_not_found", nil},
		{"anonymous, in A", a, "", http.StatusUnauthorized, "unauthenticated", nil},
		// The whole log needs audit.read_all, which only admins hold.
		{"the owner of A, the whole log", auditlogapi.AuditEventsPath, f.ownerA, http.StatusForbidden, "permission_denied", []string{"permission: audit.read_all"}},
		{"a maintainer of A, the whole log", auditlogapi.AuditEventsPath, f.maintainerA, http.StatusForbidden, "permission_denied", []string{"permission: audit.read_all"}},
		{"an outsider, the whole log", auditlogapi.AuditEventsPath, f.outsider, http.StatusForbidden, "permission_denied", []string{"permission: audit.read_all"}},
		{"anonymous, the whole log", auditlogapi.AuditEventsPath, "", http.StatusUnauthorized, "unauthenticated", nil},
	}
	for _, tt := range tests {
		checkProblem(t, tt.what, f.s.get(tt.path, tt.tok), tt.status, tt.code, tt.errs...)
		// A filter doesn't change who may list.
		checkProblem(t, tt.what+", filtered", f.s.get(tt.path+"?project_id="+f.projectA+"&outcome=success", tt.tok),
			tt.status, tt.code, tt.errs...)
	}
	// audit.read isn't sensitive: denying it records nothing.
	got, _ := f.log.list("the log", auditlogapi.AuditEventsPath, values("action", "authz."), 0, f.admin)
	if want := []int{7}; !slices.Equal(got, want) {
		t.Errorf("the authz events are %v, want only %v", got, want)
	}
}
