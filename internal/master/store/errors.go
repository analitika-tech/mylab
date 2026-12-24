package store

import (
	"database/sql"
	"errors"
	"strings"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/analitika-tech/myLab/internal/master/apperr"
)

// ErrorMap translates the errors of one resource's queries into
// application errors, so that no database error reaches the API. A service
// keeps one per resource:
//
//	var serverErrors = store.ErrorMap{
//		NotFound: apperr.New(apperr.NotFound, "server_not_found", "the server doesn't exist"),
//		Unique: map[string]*apperr.Error{
//			"servers.project_id, servers.name": apperr.New(apperr.Conflict, "server_name_taken", "a server with this name already exists").
//				WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"}),
//		},
//	}
//
// The zero ErrorMap translates to generic errors.
type ErrorMap struct {
	// NotFound is the error for a missing row. When it's nil, the error is
	// a generic not_found.
	NotFound *apperr.Error
	// Unique maps a unique constraint, as SQLite names it in its error
	// message, to the error for a violation of it: a conflict with the
	// resource's own code, whose details name the API field. SQLite names a
	// constraint by its columns, such as "servers.project_id,
	// servers.name", also for a partial index, or, for an index on
	// expressions, by the index, such as "index 'servers_name'".
	Unique map[string]*apperr.Error
}

// The generic errors of the translation.
var (
	errNotFound = apperr.New(apperr.NotFound, "not_found", "the resource doesn't exist")
	errExists   = apperr.New(apperr.Conflict, "already_exists", "the resource already exists")
	errInUse    = apperr.New(apperr.Conflict, "in_use", "the resource is still in use")
)

// Translate returns the application error for err:
//
//   - a missing row, sql.ErrNoRows, is the map's NotFound;
//   - a violated unique or primary key constraint is the map's error for
//     the constraint, or a conflict with code already_exists when Unique
//     doesn't have it;
//   - a violated foreign key constraint is a conflict with code in_use.
//
// The foreign key rule assumes that the violation is a delete of a row that
// other rows still reference. A service that writes a reference checks
// first that the referenced row exists.
//
// Translate returns any other error, including an application error, as it
// is.
func (m ErrorMap) Translate(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*apperr.Error](err); ok {
		return err
	}
	if errors.Is(err, sql.ErrNoRows) {
		if m.NotFound != nil {
			return m.NotFound
		}
		return errNotFound
	}
	serr, ok := errors.AsType[*sqlite.Error](err)
	if !ok {
		return err
	}
	switch serr.Code() {
	case sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
		if e, ok := m.Unique[uniqueConstraint(serr.Error())]; ok {
			return e
		}
		return errExists
	case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
		return errInUse
	}
	return err
}

// uniqueConstraint returns the constraint that msg, the message of a
// unique constraint error, names: the text between "UNIQUE constraint
// failed: " and the result code that modernc.org/sqlite appends, as in
//
//	constraint failed: UNIQUE constraint failed: servers.project_id, servers.name (2067)
func uniqueConstraint(msg string) string {
	_, name, ok := strings.Cut(msg, "UNIQUE constraint failed: ")
	if !ok {
		return ""
	}
	if i := strings.LastIndex(name, " ("); i >= 0 {
		name = name[:i]
	}
	return name
}
