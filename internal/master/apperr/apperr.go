// Package apperr defines the master's application errors: the typed errors
// that services return, and that the HTTP API maps to problem+json in one
// place (DESIGN §3, §5).
//
// An error has a kind, which decides the HTTP status, a stable snake_case
// code that clients can branch on, a message for people, and optional
// details about the fields involved:
//
//	return apperr.New(apperr.NotFound, "server_not_found", "the server doesn't exist")
//
// Is checks an error's kind through any wrapping.
package apperr

import (
	"errors"
	"slices"
	"strconv"
	"time"
)

// Kind is the class of an application error. The zero Kind is no kind.
type Kind uint8

// The kinds of application errors.
const (
	// NotFound is a resource that doesn't exist, or that the caller can't
	// see.
	NotFound Kind = iota + 1
	// Conflict is a request that conflicts with the current state, such as
	// a name that's taken or a resource that's still in use.
	Conflict
	// Validation is a well-formed request whose content is invalid.
	Validation
	// Forbidden is a caller who lacks a permission.
	Forbidden
	// Unauthenticated is a missing or invalid credential.
	Unauthenticated
	// Unavailable is something the operation needs, such as a worker, that
	// isn't available.
	Unavailable
	// Timeout is something the operation waited for that didn't answer in
	// time.
	Timeout
	// RateLimited is a caller who made too many requests.
	RateLimited
)

var kindNames = [...]string{
	NotFound:        "not_found",
	Conflict:        "conflict",
	Validation:      "validation",
	Forbidden:       "forbidden",
	Unauthenticated: "unauthenticated",
	Unavailable:     "unavailable",
	Timeout:         "timeout",
	RateLimited:     "rate_limited",
}

// String returns the kind's name, such as not_found.
func (k Kind) String() string {
	if int(k) < len(kindNames) && kindNames[k] != "" {
		return kindNames[k]
	}
	return "Kind(" + strconv.Itoa(int(k)) + ")"
}

// Error is an application error.
type Error struct {
	Kind Kind
	// Code is stable and snake_case, such as server_not_found.
	Code string
	// Message is for people.
	Message string
	// Details are about the fields involved, if any.
	Details []Detail
	// RetryAfter is how long a RateLimited caller should wait before
	// trying again. The API sends it as Retry-After.
	RetryAfter time.Duration
}

// Detail is about one field of a request. Details are the items of a
// problem's errors[] (DESIGN §5).
type Detail struct {
	// Location names the field.
	Location string
	Message  string
	// Line and Column point into a field that holds a document, such as a
	// Compose file, counting from 1. They're 0 when they don't apply.
	Line, Column int
}

// New returns an application error of the kind, with the code and the
// message.
func New(kind Kind, code, message string) *Error {
	return &Error{Kind: kind, Code: code, Message: message}
}

// Error returns the code and the message.
func (e *Error) Error() string {
	return e.Code + ": " + e.Message
}

// WithDetails returns a copy of e with the details added. e itself doesn't
// change, so an error kept in a variable can be shared.
func (e *Error) WithDetails(details ...Detail) *Error {
	c := *e
	c.Details = append(slices.Clip(e.Details), details...)
	return &c
}

// WithRetryAfter returns a copy of e with RetryAfter set to d, leaving e as
// it is, like WithDetails.
func (e *Error) WithRetryAfter(d time.Duration) *Error {
	c := *e
	c.RetryAfter = d
	return &c
}

// JoinValidation joins the validation errors among errs, any of which may
// be nil, into one, so that a request learns about every field at fault at
// once. It returns nil when every error is nil, the one error when there's
// one, and otherwise a validation_failed error with all their details, in
// order. An error that isn't a Validation error isn't about a field: the
// first one is returned as it is.
func JoinValidation(errs ...error) error {
	var found []*Error
	for _, err := range errs {
		if err == nil {
			continue
		}
		e, ok := errors.AsType[*Error](err)
		if !ok || e.Kind != Validation {
			return err
		}
		found = append(found, e)
	}
	switch len(found) {
	case 0:
		return nil
	case 1:
		return found[0]
	}
	joined := New(Validation, "validation_failed", "the request is invalid")
	for _, e := range found {
		joined = joined.WithDetails(e.Details...)
	}
	return joined
}

// Is reports whether the first application error in err's chain is of the
// kind.
func Is(err error, kind Kind) bool {
	e, ok := errors.AsType[*Error](err)
	return ok && e.Kind == kind
}
