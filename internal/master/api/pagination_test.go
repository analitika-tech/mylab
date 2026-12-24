package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/ids"
)

type item struct {
	ID string `json:"id"`
}

func itemID(it item) string { return it.ID }

func TestNewPage(t *testing.T) {
	a, b, c := item{ids.New()}, item{ids.New()}, item{ids.New()}
	tests := []struct {
		name  string
		items []item
		limit int
		want  string
	}{
		{"empty", nil, 2, `{"items":[],"next_cursor":null}`},
		{"fewer than the limit", []item{a}, 2, fmt.Sprintf(`{"items":[{"id":%q}],"next_cursor":null}`, a.ID)},
		{"the limit", []item{a, b}, 2, fmt.Sprintf(`{"items":[{"id":%q},{"id":%q}],"next_cursor":null}`, a.ID, b.ID)},
		{
			"more than the limit", []item{a, b, c}, 2,
			fmt.Sprintf(`{"items":[{"id":%q},{"id":%q}],"next_cursor":%q}`, a.ID, b.ID, api.EncodeCursor(b.ID)),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(api.NewPage(tt.items, tt.limit, itemID))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("page = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestCursor(t *testing.T) {
	id := ids.New()
	cursor := api.EncodeCursor(id)
	if got, err := (api.ListParams{Cursor: cursor}).After(); err != nil || got != id {
		t.Errorf("After = %q, %v; want %q", got, err, id)
	}
	if got, err := (api.ListParams{}).After(); err != nil || got != "" {
		t.Errorf("After without a cursor = %q, %v; want the first page", got, err)
	}
	for _, cursor := range []string{"not base64!", api.EncodeCursor("not an ID"), id, cursor + "="} {
		_, err := api.ListParams{Cursor: cursor}.After()
		checkInvalidCursor(t, "After", cursor, err)
	}
}

func TestCursorByKey(t *testing.T) {
	name := regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`).MatchString
	cursor := api.EncodeCursor("DB_PASSWORD")
	if got, err := (api.ListParams{Cursor: cursor}).AfterKey(name); err != nil || got != "DB_PASSWORD" {
		t.Errorf("AfterKey = %q, %v; want DB_PASSWORD", got, err)
	}
	if got, err := (api.ListParams{}).AfterKey(name); err != nil || got != "" {
		t.Errorf("AfterKey without a cursor = %q, %v; want the first page", got, err)
	}
	for _, c := range []string{"not base64!", api.EncodeCursor("lower"), api.EncodeCursor(ids.New()), cursor + "="} {
		_, err := api.ListParams{Cursor: c}.AfterKey(name)
		checkInvalidCursor(t, "AfterKey", c, err)
	}
}

// checkInvalidCursor checks that err, the error of the method on the
// cursor, is a validation error about query.cursor.
func checkInvalidCursor(t *testing.T, method, cursor string, err error) {
	t.Helper()
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Kind != apperr.Validation ||
		len(e.Details) != 1 || e.Details[0].Location != "query.cursor" {
		t.Errorf("%s(%q) = %v, want a validation error about query.cursor", method, cursor, err)
	}
}

type listInput struct {
	api.ListParams
}

type listOutput struct {
	Body api.Page[item]
}

func TestListParams(t *testing.T) {
	ta := newAPI(t, api.Config{})
	all := make([]item, 250)
	for i := range all {
		all[i] = item{ids.New()}
	}
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "list-items", Method: http.MethodGet, Path: "/api/v1/items"},
		Permission: api.Public,
	}, func(_ context.Context, in *listInput) (*listOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		// What a service does: up to limit+1 items, after the cursor's.
		start := 0
		if after != "" {
			start = slices.IndexFunc(all, func(it item) bool { return it.ID == after }) + 1
		}
		end := min(start+in.Limit+1, len(all))
		return &listOutput{Body: api.NewPage(all[start:end], in.Limit, itemID)}, nil
	})

	// The pages, from the first.
	var got []item
	cursor, pages := "", 0
	for {
		rec := ta.get(t, "/api/v1/items?cursor="+cursor, "")
		checkStatus(t, rec, http.StatusOK)
		page := decode[api.Page[item]](t, rec)
		got = append(got, page.Items...)
		pages++
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if pages != 5 || !slices.Equal(got, all) {
		t.Errorf("got %d items in %d pages, want the 250 items in 5 pages of 50", len(got), pages)
	}

	rec := ta.get(t, "/api/v1/items?limit=200", "")
	checkStatus(t, rec, http.StatusOK)
	if page := decode[api.Page[item]](t, rec); len(page.Items) != 200 {
		t.Errorf("got %d items, want 200", len(page.Items))
	}
	for _, query := range []string{"limit=0", "limit=201", "limit=ten"} {
		p := checkProblem(t, ta.get(t, "/api/v1/items?"+query, ""), http.StatusUnprocessableEntity, "validation_failed")
		if len(p.Errors) != 1 || p.Errors[0].Location != "query.limit" {
			t.Errorf("%s: errors = %+v, want one about query.limit", query, p.Errors)
		}
	}
	p := checkProblem(t, ta.get(t, "/api/v1/items?cursor=bogus", ""), http.StatusUnprocessableEntity, "validation_failed")
	if len(p.Errors) != 1 || p.Errors[0].Location != "query.cursor" {
		t.Errorf("errors = %+v, want one about query.cursor", p.Errors)
	}
}
