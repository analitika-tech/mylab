package store_test

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/storetest"
)

func TestErrorMapTranslate(t *testing.T) {
	ctx := t.Context()
	write, _ := storetest.New(t).Conns()
	if _, err := write.ExecContext(ctx, `
		CREATE TABLE parents (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, alias TEXT, gone INTEGER NOT NULL DEFAULT 0);
		CREATE UNIQUE INDEX parents_alias ON parents (alias) WHERE gone = 0;
		CREATE TABLE children (parent_id INTEGER NOT NULL REFERENCES parents (id));
		INSERT INTO parents VALUES (1, 'a', 'x', 0);
		INSERT INTO children VALUES (1);
	`); err != nil {
		t.Fatal(err)
	}
	exec := func(query string) error {
		_, err := write.ExecContext(ctx, query)
		return err
	}
	noRow := write.QueryRowContext(ctx, "SELECT id FROM parents WHERE id = 2").Scan(new(int))

	m := store.ErrorMap{
		NotFound: apperr.New(apperr.NotFound, "parent_not_found", "the parent doesn't exist"),
		Unique: map[string]*apperr.Error{
			"parents.name": apperr.New(apperr.Conflict, "parent_name_taken", "a parent with this name already exists").
				WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"}),
			// A partial index is named by its columns too.
			"parents.alias": apperr.New(apperr.Conflict, "parent_alias_taken", "a parent with this alias already exists"),
		},
	}
	tests := []struct {
		name  string
		m     store.ErrorMap
		err   error
		kind  apperr.Kind
		code  string
		field string // of the detail, if there's one
	}{
		{"missing row", m, noRow, apperr.NotFound, "parent_not_found", ""},
		{"missing row, generic", store.ErrorMap{}, noRow, apperr.NotFound, "not_found", ""},
		{"unique", m, exec("INSERT INTO parents (id, name) VALUES (2, 'a')"), apperr.Conflict, "parent_name_taken", "body.name"},
		{"unique, unmapped", store.ErrorMap{}, exec("INSERT INTO parents (id, name) VALUES (2, 'a')"), apperr.Conflict, "already_exists", ""},
		{"partial unique index", m, exec("INSERT INTO parents (id, name, alias) VALUES (2, 'b', 'x')"), apperr.Conflict, "parent_alias_taken", ""},
		{"primary key", m, exec("INSERT INTO parents (id, name) VALUES (1, 'b')"), apperr.Conflict, "already_exists", ""},
		{"foreign key", m, exec("DELETE FROM parents WHERE id = 1"), apperr.Conflict, "in_use", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.err == nil {
				t.Fatal("the statement didn't fail")
			}
			got := tt.m.Translate(fmt.Errorf("wrapped: %w", tt.err))
			e, ok := errors.AsType[*apperr.Error](got)
			if !ok {
				t.Fatalf("Translate(%v) = %v, not an application error", tt.err, got)
			}
			if e.Kind != tt.kind || e.Code != tt.code {
				t.Errorf("Translate(%v) = %v %v, want %v %s", tt.err, e.Kind, e.Code, tt.kind, tt.code)
			}
			switch {
			case tt.field == "" && len(e.Details) != 0:
				t.Errorf("details %v, want none", e.Details)
			case tt.field != "" && (len(e.Details) != 1 || e.Details[0].Location != tt.field):
				t.Errorf("details %v, want one about %s", e.Details, tt.field)
			}
		})
	}

	for _, err := range []error{sql.ErrConnDone, m.NotFound} {
		if got := m.Translate(err); !errors.Is(got, err) {
			t.Errorf("Translate(%v) = %v, want it as it is", err, got)
		}
	}
}
