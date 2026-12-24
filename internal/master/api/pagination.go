package api

import (
	"encoding/base64"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/ids"
)

// ListParams are the query parameters of a list operation, to embed in its
// input (DESIGN §5). A list is ordered by a key, which is the items' IDs
// unless the operation says otherwise, such as the names of variables, and
// a page starts after the cursor's key. Limit is 50 by default, and 200 at
// most.
type ListParams struct {
	Limit  int    `query:"limit" minimum:"1" maximum:"200" default:"50" doc:"The number of items to return, at most."`
	Cursor string `query:"cursor" doc:"The next_cursor of the previous page, to get the next page. Without it, the list starts at its first item."`
}

var errInvalidCursor = apperr.New(apperr.Validation, "validation_failed", "the cursor is invalid").
	WithDetails(apperr.Detail{Location: "query.cursor", Message: "isn't a next_cursor that the API returned"})

// After returns the ID that the page of a list ordered by ID starts after,
// or "" for the first page. A cursor that the API didn't make is an
// apperr.Validation error.
func (p ListParams) After() (string, error) {
	return p.AfterKey(ids.Valid)
}

// AfterKey returns the key that the page of a list ordered by another key,
// one that valid accepts, starts after, or "" for the first page. A cursor
// that the API didn't make, or whose key valid refuses, is an
// apperr.Validation error.
func (p ListParams) AfterKey(valid func(string) bool) (string, error) {
	if p.Cursor == "" {
		return "", nil
	}
	key, ok := DecodeCursor(p.Cursor)
	if !ok || !valid(key) {
		return "", errInvalidCursor
	}
	return key, nil
}

// Page is a page of a list: {"items": [...], "next_cursor": "..." | null}.
type Page[T any] struct {
	Items      []T     `json:"items" nullable:"false" doc:"The items of the page."`
	NextCursor *string `json:"next_cursor" doc:"The cursor of the next page, or null on the last page."`
}

// NewPage returns the page of a list with up to limit items. The service
// fetches up to limit+1 items, from the one after ListParams.After, or
// AfterKey: the item past the limit, if there's one, only shows that a next
// page exists, which starts after the last item of this page. limit is
// positive, as ListParams.Limit is, and keyOf returns the key that the list
// is ordered by of an item: its ID, unless the list is ordered otherwise.
func NewPage[T any](items []T, limit int, keyOf func(T) string) Page[T] {
	page := Page[T]{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		cursor := EncodeCursor(keyOf(items[limit-1]))
		page.NextCursor = &cursor
	}
	if page.Items == nil {
		page.Items = []T{}
	}
	return page
}

// EncodeCursor returns the cursor of the page that starts after the key,
// such as an ID. It's opaque to clients: unpadded base64url.
func EncodeCursor(key string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(key))
}

// DecodeCursor returns the key of a cursor that EncodeCursor made, and
// reports whether the cursor decodes. The key still needs checking.
func DecodeCursor(cursor string) (string, bool) {
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", false
	}
	return string(b), true
}
