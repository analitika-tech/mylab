package audit_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/store/storetest"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// listAll returns every event that f selects, newest first, read in pages
// of limit events.
func listAll(t *testing.T, rec *audit.Recorder, f audit.Filter, limit int) []audit.Entry {
	t.Helper()
	var all []audit.Entry
	after := ""
	for {
		page, err := rec.List(t.Context(), f, after, limit)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page...)
		if len(page) < limit {
			return all
		}
		after = page[len(page)-1].ID
	}
}

func TestRecordInTransaction(t *testing.T) {
	db := storetest.New(t)
	rec := audit.NewRecorder(db)
	user := request.Principal{Kind: request.User, ID: ids.New(), Email: "ada@example.com", Method: request.MethodSession}
	ctx := request.NewContext(t.Context(), request.Info{
		ID:        ids.New(),
		ClientIP:  netip.MustParseAddr("203.0.113.7"),
		UserAgent: "curl/8.7.1",
		Principal: user,
	})
	projectID := ids.New()
	event := audit.Event{
		Action:     audit.ProjectCreated,
		ProjectID:  projectID,
		TargetType: "project",
		TargetID:   projectID,
		Details:    audit.Details{"name": "web <prod>"},
	}

	errRollback := errors.New("roll back")
	err := db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if err := rec.Record(ctx, q, event); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("WriteTx = %v, want the rollback", err)
	}
	if got := listAll(t, rec, audit.Filter{}, 10); len(got) != 0 {
		t.Fatalf("the transaction rolled back, but it stored %d events", len(got))
	}

	start := time.Now()
	err = db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		return rec.Record(ctx, q, event)
	})
	if err != nil {
		t.Fatal(err)
	}
	got := listAll(t, rec, audit.Filter{}, 10)
	if len(got) != 1 {
		t.Fatalf("the transaction committed, and it stored %d events, want 1", len(got))
	}
	entry := got[0]
	if !ids.Valid(entry.ID) {
		t.Errorf("the event's ID is %q", entry.ID)
	}
	if entry.Time.Before(start.Truncate(time.Millisecond)) || entry.Time.After(time.Now()) {
		t.Errorf("the event's time is %v, want the time it was recorded", entry.Time)
	}
	entry.ID, entry.Time = "", time.Time{}
	want := audit.Entry{
		// The actor, the IP address and the user agent come from the
		// request.
		Actor:      audit.Actor{Type: audit.ActorUser, ID: user.ID, Email: user.Email},
		ProjectID:  projectID,
		Action:     audit.ProjectCreated,
		TargetType: "project",
		TargetID:   projectID,
		Outcome:    audit.Success,
		IP:         "203.0.113.7",
		UserAgent:  "curl/8.7.1",
		Details:    json.RawMessage(`{"name":"web <prod>"}`),
	}
	if !reflect.DeepEqual(entry, want) {
		t.Errorf("the stored event is\n%+v\nwant\n%+v", entry, want)
	}
}

func TestRecordNow(t *testing.T) {
	db := storetest.New(t)
	rec := audit.NewRecorder(db)

	// A client that hangs up doesn't stop the record of its failure.
	ctx, cancel := context.WithCancel(request.NewContext(t.Context(), request.Info{
		ClientIP:  netip.MustParseAddr("2001:db8::1"),
		UserAgent: "é" + strings.Repeat("x", 510) + "é",
	}))
	cancel()
	if err := rec.RecordNow(ctx, audit.Event{Action: audit.AuthSignInFailed, Outcome: audit.Failed}); err != nil {
		t.Fatal(err)
	}
	// Work that no request does names the system as its actor.
	if err := rec.RecordNow(t.Context(), audit.Event{Action: audit.MailFailed, Actor: audit.System, Outcome: audit.Failed}); err != nil {
		t.Fatal(err)
	}
	// RecordNow can't run inside a write transaction, which would wait for
	// it forever.
	err := db.WriteTx(t.Context(), func(ctx context.Context, _ *queries.Queries) error {
		return rec.RecordNow(ctx, audit.Event{Action: audit.MailFailed, Actor: audit.System})
	})
	if err == nil {
		t.Error("RecordNow inside a write transaction succeeded")
	}

	got := listAll(t, rec, audit.Filter{}, 10)
	if len(got) != 2 {
		t.Fatalf("RecordNow stored %d events, want 2", len(got))
	}
	mail, signIn := got[0], got[1]
	if mail.Action != audit.MailFailed || mail.Actor != audit.System || mail.IP != "" || mail.UserAgent != "" || string(mail.Details) != "{}" {
		t.Errorf("the system's event is %+v", mail)
	}
	if signIn.Actor != (audit.Actor{Type: audit.ActorAnonymous}) || signIn.Outcome != audit.Failed || signIn.IP != "2001:db8::1" {
		t.Errorf("the anonymous client's event is %+v", signIn)
	}
	// The user agent is cut to 512 bytes, before the é that would cross
	// the limit.
	if want := "é" + strings.Repeat("x", 510); signIn.UserAgent != want {
		t.Errorf("the user agent is %d bytes, want %d", len(signIn.UserAgent), len(want))
	}
}

func TestActorOf(t *testing.T) {
	id := ids.New()
	tests := []struct {
		principal request.Principal
		want      audit.Actor
	}{
		{request.Principal{}, audit.Actor{Type: audit.ActorAnonymous}},
		{request.Principal{Kind: request.User, ID: id, Email: "ada@example.com"}, audit.Actor{Type: audit.ActorUser, ID: id, Email: "ada@example.com"}},
		{request.Principal{Kind: request.Worker, ID: id, ProjectID: ids.New()}, audit.Actor{Type: audit.ActorWorker, ID: id}},
		// A join token isn't an actor; the event's target names it.
		{request.Principal{Kind: request.JoinToken, ID: id, ProjectID: ids.New()}, audit.Actor{Type: audit.ActorAnonymous}},
	}
	for _, tt := range tests {
		if got := audit.ActorOf(tt.principal); got != tt.want {
			t.Errorf("ActorOf(%v principal) = %+v, want %+v", tt.principal.Kind, got, tt.want)
		}
	}
}

func TestRecordRejectsInvalidEvents(t *testing.T) {
	db := storetest.New(t)
	rec := audit.NewRecorder(db)
	user := audit.Actor{Type: audit.ActorUser, ID: ids.New(), Email: "ada@example.com"}
	tests := map[string]audit.Event{
		"unknown action":     {Action: "user.teleported", Actor: user},
		"unknown outcome":    {Action: audit.UserUpdated, Actor: user, Outcome: "maybe"},
		"unknown actor type": {Action: audit.UserUpdated, Actor: audit.Actor{Type: "robot"}},
		"user without an ID": {Action: audit.UserUpdated, Actor: audit.Actor{Type: audit.ActorUser, Email: "ada@example.com"}},
		"system with an ID":  {Action: audit.MailFailed, Actor: audit.Actor{Type: audit.ActorSystem, ID: ids.New()}},
		"worker with email":  {Action: audit.WorkerRevoked, Actor: audit.Actor{Type: audit.ActorWorker, ID: ids.New(), Email: "w@example.com"}},
		"invalid project ID": {Action: audit.ProjectUpdated, Actor: user, ProjectID: "web"},
		"target ID only":     {Action: audit.UserUpdated, Actor: user, TargetID: ids.New()},
		"unencodable detail": {Action: audit.UserUpdated, Actor: user, Details: audit.Details{"f": func() {}}},
	}
	for name, e := range tests {
		if err := rec.RecordNow(t.Context(), e); err == nil {
			t.Errorf("%s: RecordNow succeeded", name)
		}
	}
	if got := listAll(t, rec, audit.Filter{}, 10); len(got) != 0 {
		t.Errorf("the invalid events stored %d events", len(got))
	}
}

func TestDetailsNeverHoldSecrets(t *testing.T) {
	db := storetest.New(t)
	rec := audit.NewRecorder(db)
	const revealed = "hunter2-correct-horse"
	value := secret.FromString(revealed)
	type wrapper struct{ Note secret.Value }
	type embeds struct{ secret.Value }
	// encoding/json promotes the exported fields of an embedded struct,
	// even one of an unexported type.
	type promotes struct{ wrapper }
	type tagged struct {
		Name string `json:"db_password"`
	}
	// anID is an ID, as ids.New makes them.
	const anID = "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8d"

	rejected := map[string]audit.Details{
		// Secret values, wherever encoding/json would find them.
		"a secret value":              {"note": value},
		"a pointer to a secret value": {"note": &value},
		"a secret value in a slice":   {"notes": []any{"a", value}},
		"a secret value in a map":     {"notes": map[string]any{"a": map[string]secret.Value{"b": value}}},
		"a secret value as a map key": {"notes": map[secret.Value]int{value: 1}},
		"a secret value in a field":   {"note": wrapper{Note: value}},
		"an embedded secret value":    {"note": embeds{value}},
		"a promoted secret value":     {"note": promotes{wrapper{Note: value}}},
		// Keys that name secrets, at any depth, in any case and spelling,
		// unless their values are booleans.
		"password":                {"password": "x"},
		"a word with password":    {"new_password_set": "yes"},
		"a boolean as a string":   {"secret": "true"},
		"a number":                {"secret": 1},
		"null":                    {"secret": nil},
		"booleans in a slice":     {"secrets": []bool{true}},
		"a boolean in an object":  {"secret": map[string]any{"set": true}},
		"token in camel case":     {"apiToken": "x"},
		"private_key":             {"private_key": "x"},
		"private key with a dash": {"Private-Key": "x"},
		"private key in camel":    {"sshPrivateKey": "x"},
		"secret":                  {"client_secret": "x"},
		"credential":              {"CREDENTIALS": []string{"x"}},
		"a nested key":            {"smtp": map[string]any{"user": "a", "Password": "x"}},
		"a key in a slice":        {"hosts": []any{map[string]any{"ssh_private_key": "x"}}},
		"a struct field":          {"join": struct{ JoinToken string }{"x"}},
		"a struct field's tag":    {"db": tagged{Name: "x"}},
		// An ID's key ends in _id, and its value is an ID.
		"a token as an ID":        {"join_token_id": "mlj_" + strings.Repeat("a", 52)},
		"an ID's key without _id": {"join_token": anID},
		"an ID in upper case":     {"join_token_id": strings.ToUpper(anID)},
	}
	for name, details := range rejected {
		err := rec.RecordNow(t.Context(), audit.Event{Action: audit.UserUpdated, Actor: audit.System, Details: details})
		if err == nil {
			t.Errorf("%s: recording succeeded", name)
		} else if strings.Contains(err.Error(), revealed) {
			t.Errorf("%s: the error reveals the secret: %v", name, err)
		}
	}
	// The same check runs inside a transaction, which then rolls back.
	err := db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		return rec.Record(ctx, q, audit.Event{Action: audit.UserUpdated, Actor: audit.System, Details: audit.Details{"token": "x"}})
	})
	if err == nil {
		t.Error("Record with a key that names a secret succeeded")
	}
	if got := listAll(t, rec, audit.Filter{}, 10); len(got) != 0 {
		t.Fatalf("details that could hold secrets stored %d events", len(got))
	}

	at := time.Date(2026, 12, 3, 10, 30, 0, 0, time.UTC)
	allowed := audit.Details{
		"email":   "ada@example.com",
		"count":   3,
		"fields":  []string{"name", "email"},
		"expires": at,
		"role":    map[string]any{"name": "admin", "builtin": true},
		// Unexported fields aren't encoded, so they can't leak.
		"hidden": struct{ note secret.Value }{value},
		// A key that names a secret holds a boolean, at any depth.
		"secret":   true,
		"variable": map[string]any{"name": "DB_PASSWORD", "secret": false},
		"key":      struct{ PrivateKey bool }{true},
		// A key that names a token holds the token's ID.
		"join_token_id": anID,
	}
	if err := rec.RecordNow(t.Context(), audit.Event{Action: audit.UserUpdated, Actor: audit.System, Details: allowed}); err != nil {
		t.Fatal(err)
	}
	got := listAll(t, rec, audit.Filter{}, 10)
	want := `{"count":3,"email":"ada@example.com","expires":"2026-12-03T10:30:00Z","fields":["name","email"],"hidden":{},` +
		`"join_token_id":"019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8d",` +
		`"key":{"PrivateKey":true},"role":{"builtin":true,"name":"admin"},"secret":true,` +
		`"variable":{"name":"DB_PASSWORD","secret":false}}`
	if len(got) != 1 || string(got[0].Details) != want {
		t.Errorf("the stored details are %s, want %s", got[0].Details, want)
	}
}

func TestRetentionJob(t *testing.T) {
	db := storetest.New(t)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	clock := now
	// Two events per transaction, so that the job deletes the old events
	// in batches.
	rec := audit.NewTestRecorder(db, func() time.Time { return clock }, 2)
	const retention = 30 * 24 * time.Hour
	cutoff := now.Add(-retention)

	record := func(at time.Time, n int) {
		t.Helper()
		clock = at
		for range n {
			if err := rec.RecordNow(t.Context(), audit.Event{Action: audit.MailFailed, Actor: audit.System}); err != nil {
				t.Fatal(err)
			}
		}
	}
	record(cutoff.Add(-365*24*time.Hour), 2)
	record(cutoff.Add(-time.Millisecond), 3)
	record(cutoff, 1)
	record(cutoff.Add(time.Millisecond), 1)
	record(now, 1)
	clock = now

	job := rec.PruneJob(slog.New(slog.DiscardHandler), retention)
	if err := job(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := listAll(t, rec, audit.Filter{}, 10)
	if len(got) != 3 {
		t.Fatalf("after the job, %d events are left, want the 3 from the cutoff on", len(got))
	}
	for _, e := range got {
		if e.Time.Before(cutoff) {
			t.Errorf("the job left an event from %v, before the cutoff %v", e.Time, cutoff)
		}
	}

	// A day later, the next run deletes what has aged past the retention
	// since.
	clock = now.Add(24 * time.Hour)
	if err := job(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := listAll(t, rec, audit.Filter{}, 10); len(got) != 1 || !got[0].Time.Equal(now) {
		t.Errorf("a day later, the events left are %+v, want the newest one", got)
	}
}
