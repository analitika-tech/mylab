package audit_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/store/storetest"
)

// matches reports whether f selects e, as the test's model of List.
func matches(f audit.Filter, e audit.Entry) bool {
	return (f.ProjectID == "" || e.ProjectID == f.ProjectID) &&
		(f.ActorType == "" || e.Actor.Type == f.ActorType) &&
		(f.ActorID == "" || e.Actor.ID == f.ActorID) &&
		strings.HasPrefix(string(e.Action), f.ActionPrefix) &&
		(f.TargetType == "" || e.TargetType == f.TargetType) &&
		(f.TargetID == "" || e.TargetID == f.TargetID) &&
		(f.Outcome == "" || e.Outcome == f.Outcome) &&
		(f.Since.IsZero() || !e.Time.Before(f.Since)) &&
		(f.Until.IsZero() || e.Time.Before(f.Until))
}

// entryIDs returns the IDs of entries.
func entryIDs(entries []audit.Entry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.ID
	}
	return out
}

func TestList(t *testing.T) {
	db := storetest.New(t)
	start := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	clock := start
	rec := audit.NewTestRecorder(db, func() time.Time { return clock }, 1000)
	// at returns the time of the event with the number n, from 1.
	at := func(n int) time.Time { return start.Add(time.Duration(n) * time.Minute) }

	p1, p2, server := ids.New(), ids.New(), ids.New()
	ada := audit.Actor{Type: audit.ActorUser, ID: ids.New(), Email: "ada@example.com"}
	grace := audit.Actor{Type: audit.ActorUser, ID: ids.New(), Email: "grace@example.com"}
	worker := audit.Actor{Type: audit.ActorWorker, ID: ids.New()}
	anonymous := audit.Actor{Type: audit.ActorAnonymous}
	events := []audit.Event{
		1:  {Action: audit.AuthSignedIn, Actor: ada, TargetType: "user", TargetID: ada.ID},
		2:  {Action: audit.AuthSignInFailed, Actor: anonymous, Outcome: audit.Failed},
		3:  {Action: audit.ProjectCreated, Actor: ada, ProjectID: p1, TargetType: "project", TargetID: p1},
		4:  {Action: audit.RoleBindingGranted, Actor: ada, ProjectID: p1, TargetType: "user", TargetID: grace.ID},
		5:  {Action: audit.RoleCreated, Actor: ada, TargetType: "role", TargetID: ids.New()},
		6:  {Action: audit.ServerCreated, Actor: grace, ProjectID: p1, TargetType: "server", TargetID: server},
		7:  {Action: audit.AuthzDenied, Actor: grace, ProjectID: p2, Outcome: audit.Denied},
		8:  {Action: audit.WorkerRegistered, Actor: worker, ProjectID: p1, TargetType: "server", TargetID: server},
		9:  {Action: audit.ProjectCreated, Actor: grace, ProjectID: p2, TargetType: "project", TargetID: p2},
		10: {Action: audit.AuthSignedOut, Actor: ada, TargetType: "user", TargetID: ada.ID},
		11: {Action: audit.MailFailed, Actor: audit.System, Outcome: audit.Failed},
		12: {Action: audit.ServerUpdated, Actor: ada, ProjectID: p1, TargetType: "server", TargetID: server},
	}
	for n, e := range events[1:] {
		clock = at(n + 1)
		if err := rec.RecordNow(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	all := listAll(t, rec, audit.Filter{}, 100)
	if len(all) != 12 {
		t.Fatalf("List returned %d events, want 12", len(all))
	}
	for i, e := range all {
		if n := 12 - i; e.Action != events[n].Action || !e.Time.Equal(at(n)) {
			t.Fatalf("List's event %d is %s at %v, want the newest first", i, e.Action, e.Time)
		}
	}

	tests := []struct {
		name   string
		filter audit.Filter
		// want is how many events the filter selects.
		want int
	}{
		{"everything", audit.Filter{}, 12},
		{"a project", audit.Filter{ProjectID: p1}, 5},
		{"another project", audit.Filter{ProjectID: p2}, 2},
		{"an actor type", audit.Filter{ActorType: audit.ActorUser}, 9},
		{"a user", audit.Filter{ActorType: audit.ActorUser, ActorID: grace.ID}, 3},
		{"a worker", audit.Filter{ActorID: worker.ID}, 1},
		{"the system", audit.Filter{ActorType: audit.ActorSystem}, 1},
		{"an action prefix", audit.Filter{ActionPrefix: "auth."}, 3},
		{"a shorter prefix", audit.Filter{ActionPrefix: "role"}, 2},
		// The prefix is matched as it is: _ isn't a wildcard.
		{"a prefix with an underscore", audit.Filter{ActionPrefix: "role_"}, 1},
		{"a whole action", audit.Filter{ActionPrefix: string(audit.ProjectCreated)}, 2},
		{"a target type", audit.Filter{TargetType: "server"}, 3},
		{"a target", audit.Filter{TargetType: "user", TargetID: ada.ID}, 2},
		{"a failure", audit.Filter{Outcome: audit.Failed}, 2},
		{"a denial", audit.Filter{Outcome: audit.Denied}, 1},
		{"a time range", audit.Filter{Since: at(3), Until: at(7)}, 4},
		{"since", audit.Filter{Since: at(11)}, 2},
		{"until", audit.Filter{Until: at(2)}, 1},
		{"a combination", audit.Filter{ProjectID: p1, ActionPrefix: "server.", Since: at(7)}, 1},
		{"a project's successes", audit.Filter{ProjectID: p2, Outcome: audit.Success}, 1},
		{"nothing", audit.Filter{ActionPrefix: "project.", ActorType: audit.ActorWorker}, 0},
	}
	for _, tt := range tests {
		var want []audit.Entry
		for _, e := range all {
			if matches(tt.filter, e) {
				want = append(want, e)
			}
		}
		if len(want) != tt.want {
			t.Fatalf("%s: the model selects %d events, want %d", tt.name, len(want), tt.want)
		}
		// Every page size gives the same events, each once, newest first.
		for _, limit := range []int{1, 2, 5, 100} {
			got := listAll(t, rec, tt.filter, limit)
			if !slices.Equal(entryIDs(got), entryIDs(want)) {
				t.Errorf("%s, in pages of %d: List returned %d events %v, want %d %v",
					tt.name, limit, len(got), entryIDs(got), len(want), entryIDs(want))
			}
		}
	}

	// Events recorded between two pages don't show up in the later pages,
	// which go on from the cursor.
	first, err := rec.List(t.Context(), audit.Filter{}, "", 5)
	if err != nil {
		t.Fatal(err)
	}
	clock = at(13)
	if err := rec.RecordNow(t.Context(), audit.Event{Action: audit.MailFailed, Actor: audit.System}); err != nil {
		t.Fatal(err)
	}
	rest, err := rec.List(t.Context(), audit.Filter{}, first[len(first)-1].ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := append(entryIDs(first), entryIDs(rest)...); !slices.Equal(got, entryIDs(all)) {
		t.Errorf("paging while an event was recorded returned %v, want %v", got, entryIDs(all))
	}

	for _, bad := range []struct {
		after string
		limit int
	}{{"", 0}, {"", -1}, {"not-an-id", 10}} {
		if _, err := rec.List(t.Context(), audit.Filter{}, bad.after, bad.limit); err == nil {
			t.Errorf("List after %q with limit %d succeeded", bad.after, bad.limit)
		}
	}
}
