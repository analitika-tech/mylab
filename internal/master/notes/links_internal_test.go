package notes

import (
	"context"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
)

// "Mark done?" (NOTE-03): a note in its lead time suggests it once a
// resource that it references, and that the reader may read, changed after
// the lead time began. NOTE-02 says when a note is in its lead time.
func TestChangedSince(t *testing.T) {
	w := testworld.New(t)
	owner := w.User(t)
	p := w.Project(t, owner)
	s := New(w.DB, w.RBAC, w.Audit)
	asOwner := testworld.As(t.Context(), owner)
	token := ids.New()
	n := Note{ID: ids.New(), ProjectID: p, State: Open, Refs: []Ref{{Type: RefVariable, ID: token, Name: "BACKUP_S3_KEY"}}}
	before := time.Now().Add(-time.Second)
	changed := func(n Note, since time.Time) bool {
		t.Helper()
		got, err := s.changedSince(t.Context(), n, since)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if changed(n, before) {
		t.Error("an unchanged variable changed")
	}
	err := w.DB.WriteTx(asOwner, func(ctx context.Context, q *queries.Queries) error {
		return w.Audit.Record(ctx, q, audit.Event{Action: audit.VariableUpdated, ProjectID: p, TargetType: RefVariable, TargetID: token})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !changed(n, before) {
		t.Error("a variable changed in the lead time didn't change")
	}
	if changed(n, time.Now().Add(time.Second)) {
		t.Error("a variable changed before the lead time changed in it")
	}
	n.Refs[0].Hidden = true
	if changed(n, before) {
		t.Error("a hidden reference changed")
	}
	// A note is in its lead time from its longest lead time before its
	// date, overdue too, and only with a date and its alert (NOTE-02).
	now := time.Now()
	if _, ok := inLeadTime(n, now); ok {
		t.Error("a note without a date is in its lead time")
	}
	n.DueAt, n.Leads = now.Add(48*time.Hour), []time.Duration{7 * 24 * time.Hour, 24 * time.Hour}
	if _, ok := inLeadTime(n, now); ok {
		t.Error("a dated note without its alert is in its lead time")
	}
	n.Alert = true
	if began, ok := inLeadTime(n, now); !ok || !began.Equal(n.DueAt.Add(-7*24*time.Hour)) {
		t.Errorf("a note due in 2 days, with a lead time of 7: %v, %v", began, ok)
	}
	if _, ok := inLeadTime(n, n.DueAt.Add(-8*24*time.Hour)); ok {
		t.Error("a note is in its lead time 8 days before its date, whose longest lead time is 7")
	}
	if _, ok := inLeadTime(n, n.DueAt.Add(time.Hour)); !ok {
		t.Error("an overdue note isn't in its lead time")
	}
}
