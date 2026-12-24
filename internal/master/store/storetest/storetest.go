// Package storetest gives tests a database of their own.
package storetest

import (
	"testing"

	"github.com/analitika-tech/myLab/internal/master/store"
)

// New returns a new database in a temporary directory, with the migrations
// applied. It's closed when the test ends.
func New(tb testing.TB) *store.DB {
	tb.Helper()
	db, err := store.Open(tb.Context(), tb.TempDir())
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := db.Close(); err != nil {
			tb.Error(err)
		}
	})
	if _, err := db.Migrate(tb.Context()); err != nil {
		tb.Fatal(err)
	}
	return db
}
