package docs

import (
	"context"
	"database/sql"
	"fmt"
	"html"
	"strings"
	"unicode"

	// The SQLite driver, "sqlite": pure Go, with FTS5.
	_ "modernc.org/sqlite"
)

// Result is a section that a search found.
type Result struct {
	// Path is the page's path, without .md.
	Path string
	// Title is the page's title.
	Title string
	// HeadingID and Heading are the section's heading, or "" for the part
	// of the page above its first heading.
	HeadingID, Heading string
	// Snippet is HTML: the section's text around the matches, on one
	// line, escaped, with each match in a mark element.
	Snippet string
	// Rank is FTS5's bm25 of the match, as weighted below: the lower, the
	// better. The ranks of two indexes compare only roughly, as a search of
	// several trees of company docs merges them (tree.go).
	Rank float64
}

// The limits of a search.
const (
	// maxQueryWords is how many words of a query count.
	maxQueryWords = 16
	// maxWordLen is the longest word of a query, in bytes.
	maxWordLen = 64
)

// The marks of the matches in snippet()'s answer: characters of Unicode's
// private use area, which no page's text has (index drops them), so that
// the snippet can be escaped before they become mark elements.
const (
	markOpen  = ""
	markClose = ""
)

// section is a section of a page, as search finds it: the text from a
// heading to the next, or from the page's top to its first heading.
type section struct {
	path, title, headingID, heading, text string
}

// index is a version's search index: an in-memory SQLite database with an
// FTS5 table of its pages' sections.
type index struct {
	db *sql.DB
}

// newIndex returns the index of sections.
func newIndex(sections []section) (*index, error) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return nil, fmt.Errorf("docs: open the search index: %w", err)
	}
	// Each connection to :memory: is a database of its own, so the index
	// has one, which never closes.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	ix := &index{db: db}
	if err := ix.fill(sections); err != nil {
		_ = db.Close()
		return nil, err
	}
	return ix, nil
}

func (ix *index) fill(sections []section) error {
	ctx := context.Background()
	// porter stems English words, so "deploying" finds "deploy", and
	// unicode61 splits words at what isn't a letter or a digit.
	if _, err := ix.db.ExecContext(ctx, `CREATE VIRTUAL TABLE sections USING fts5(
		title, heading, text, path UNINDEXED, heading_id UNINDEXED,
		tokenize = 'porter unicode61 remove_diacritics 2')`); err != nil {
		return fmt.Errorf("docs: create the search index: %w", err)
	}
	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("docs: fill the search index: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, s := range sections {
		if _, err := tx.ExecContext(ctx, `INSERT INTO sections (title, heading, text, path, heading_id) VALUES (?, ?, ?, ?, ?)`,
			unmarked(s.title), unmarked(s.heading), unmarked(s.text), s.path, s.headingID); err != nil {
			return fmt.Errorf("docs: fill the search index: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("docs: fill the search index: %w", err)
	}
	return nil
}

// unmarked returns s without the characters that mark matches.
func unmarked(s string) string {
	return strings.NewReplacer(markOpen, "", markClose, "").Replace(s)
}

func (ix *index) close() error { return ix.db.Close() }

// Search returns at most limit sections that match the query q, the best
// first: a match in a page's title counts most, then one in a heading,
// then one in the text. Every word of q must match, and its last word
// matches as a prefix, so that results come while someone types. A query
// without a word finds nothing.
func (b *Bundle) Search(ctx context.Context, q string, limit int) ([]Result, error) {
	return b.search.find(ctx, q, limit)
}

// find returns at most limit sections of the index that match q, the best
// first, as Bundle.Search says.
func (ix *index) find(ctx context.Context, q string, limit int) ([]Result, error) {
	match := matchQuery(q)
	if match == "" || limit <= 0 {
		return nil, nil
	}
	rows, err := ix.db.QueryContext(ctx, `SELECT path, title, heading_id, heading,
			snippet(sections, 2, ?, ?, '…', 16), bm25(sections, 10.0, 5.0, 1.0) AS rank
		FROM sections WHERE sections MATCH ?
		ORDER BY rank LIMIT ?`, markOpen, markClose, match, limit)
	if err != nil {
		return nil, fmt.Errorf("docs: search: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []Result
	for rows.Next() {
		var r Result
		var snippet string
		if err := rows.Scan(&r.Path, &r.Title, &r.HeadingID, &r.Heading, &snippet, &r.Rank); err != nil {
			return nil, fmt.Errorf("docs: search: %w", err)
		}
		snippet = strings.Join(strings.Fields(snippet), " ")
		r.Snippet = strings.NewReplacer(markOpen, "<mark>", markClose, "</mark>").Replace(html.EscapeString(snippet))
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("docs: search: %w", err)
	}
	return out, nil
}

// matchQuery returns FTS5's query for the words of q: each a string, so
// that nothing in it is FTS5's syntax, and the last a prefix. It's "" when
// q has no word.
func matchQuery(q string) string {
	words := strings.FieldsFunc(q, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(words) > maxQueryWords {
		words = words[:maxQueryWords]
	}
	var terms []string
	for i, w := range words {
		if len(w) > maxWordLen {
			continue
		}
		term := `"` + w + `"`
		if i == len(words)-1 {
			term += "*"
		}
		terms = append(terms, term)
	}
	return strings.Join(terms, " ")
}
