package store_test

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	sqlparser "github.com/rqlite/sql"

	"github.com/analitika-tech/mylab/internal/master/store/storetest"
)

// The rule of DESIGN §3: a query that touches a project table, one with a
// project_id column, filters it on project_id, or says why it doesn't in a
// "-- unscoped: <reason>" comment.
//
// checkScope parses a query and checks each SELECT, UPDATE and DELETE in
// it, including subqueries, CTEs and the parts of a compound SELECT. Each
// project table that one reads must be scoped by a condition of its WHERE,
// or of a join's ON, that's ANDed with the rest and has the form
//
//	t.project_id = x
//
// where x is a parameter, a literal, or the project_id of a table of an
// outer query or of another table of the statement that's scoped itself.
// An outer join's ON doesn't filter the rows of the side that the join
// keeps whole, so it doesn't scope that side's tables. An INSERT into a
// project table must name project_id among its columns.

func TestQueriesScoped(t *testing.T) {
	_, read := storetest.New(t).Conns()
	rows, err := read.QueryContext(t.Context(), `
		SELECT DISTINCT m.name
		FROM sqlite_schema AS m JOIN pragma_table_info(m.name) AS c
		WHERE m.type = 'table' AND c.name = 'project_id'`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	projectTables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		projectTables[strings.ToLower(name)] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	files, err := filepath.Glob("queries/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("no queries: %v", err)
	}
	for _, file := range files {
		src, err := os.ReadFile(file) //nolint:gosec // G304: the file is one of the queries.
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range splitQueries(string(src)) {
			problems, err := checkScope(q.text, projectTables)
			if err != nil {
				t.Errorf("%s: %s: %v", file, q.name, err)
			}
			for _, p := range problems {
				t.Errorf("%s: %s: %s", file, q.name, p)
			}
		}
	}
}

func TestCheckScope(t *testing.T) {
	projectTables := map[string]bool{"servers": true, "ssh_keys": true}
	tests := []struct {
		query string
		ok    bool
	}{
		{"SELECT * FROM servers WHERE id = @id", false},
		{"-- unscoped: the startup check reads every server\nSELECT * FROM servers WHERE id = @id", true},
		{"-- unscoped:\nSELECT * FROM servers WHERE id = @id", false},
		{"SELECT * FROM servers WHERE project_id = @project_id AND id = sqlc.arg(id)", true},
		{"SELECT * FROM servers WHERE project_id = @project_id OR id = @id", false},
		{"SELECT s.id FROM servers s JOIN ssh_keys k ON k.project_id = s.project_id AND k.id = s.ssh_key_id WHERE s.project_id = @project_id", true},
		{"SELECT s.id FROM servers s JOIN ssh_keys k ON k.id = s.ssh_key_id WHERE s.project_id = @project_id", false},
		{"SELECT s.id FROM servers s JOIN ssh_keys k ON k.project_id = s.ssh_key_id WHERE s.project_id = @project_id", false},
		{"SELECT s.id FROM servers s LEFT JOIN ssh_keys k ON k.project_id = s.project_id AND k.id = s.ssh_key_id WHERE s.project_id = @project_id", true},
		// A LEFT JOIN keeps every server, whatever its ON says.
		{"SELECT s.id FROM servers s LEFT JOIN ssh_keys k ON s.project_id = @project_id AND k.project_id = s.project_id AND k.id = s.ssh_key_id", false},
		{"SELECT id FROM servers s WHERE s.project_id = @project_id AND EXISTS (SELECT 1 FROM ssh_keys k WHERE k.project_id = s.project_id AND k.id = s.ssh_key_id)", true},
		{"SELECT id FROM servers WHERE project_id = @project_id AND ssh_key_id IN (SELECT id FROM ssh_keys)", false},
		{"WITH k AS (SELECT id FROM ssh_keys) SELECT id FROM k", false},
		{"UPDATE servers SET name = @name WHERE id = @id", false},
		{"DELETE FROM servers WHERE project_id = @project_id AND id = @id", true},
		{"INSERT INTO servers (id, name) VALUES (@id, @name)", false},
		{"INSERT INTO servers (id, project_id, name) VALUES (@id, @project_id, @name)", true},
		{"SELECT value FROM instance_metadata WHERE name = @name", true},
	}
	for _, tt := range tests {
		problems, err := checkScope(tt.query, projectTables)
		if err != nil {
			t.Errorf("%s: %v", tt.query, err)
			continue
		}
		if ok := len(problems) == 0; ok != tt.ok {
			t.Errorf("%s: problems %q, want ok=%v", tt.query, problems, tt.ok)
		}
	}
}

// query is one query of a file in queries/.
type query struct {
	name string // from its "-- name:" comment
	text string
}

var queryName = regexp.MustCompile(`(?m)^--\s*name:\s*(\S+)`)

// splitQueries splits the text of a file in queries/ into its queries.
func splitQueries(src string) []query {
	locs := queryName.FindAllStringSubmatchIndex(src, -1)
	queries := make([]query, 0, len(locs))
	for i, loc := range locs {
		end := len(src)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		queries = append(queries, query{name: src[loc[2]:loc[3]], text: src[loc[0]:end]})
	}
	return queries
}

var (
	unscoped = regexp.MustCompile(`(?m)^\s*--\s*unscoped:(.*)$`)
	// sqlc's macros, which the parser doesn't know.
	sqlcArg   = regexp.MustCompile(`sqlc\.(?:arg|narg|slice)\(\s*'?(\w+)'?\s*\)`)
	sqlcEmbed = regexp.MustCompile(`sqlc\.embed\(\s*(\w+)\s*\)`)
)

// checkScope returns how the query, one statement, breaks the rule.
// projectTables has the lower-case names of the project tables.
func checkScope(text string, projectTables map[string]bool) ([]string, error) {
	if m := unscoped.FindStringSubmatch(text); m != nil {
		if strings.TrimSpace(m[1]) == "" {
			return []string{"the -- unscoped: comment gives no reason"}, nil
		}
		return nil, nil
	}
	text = sqlcArg.ReplaceAllString(text, "@$1")
	text = sqlcEmbed.ReplaceAllString(text, "$1.*")
	stmts, err := sqlparser.NewParser(strings.NewReader(text)).ParseStatements()
	if err != nil {
		return nil, err
	}
	if len(stmts) != 1 {
		return nil, fmt.Errorf("%d statements, want 1", len(stmts))
	}
	c := &scopeChecker{projectTables: projectTables}
	_, err = sqlparser.Walk(c, stmts[0])
	return c.problems, err
}

// scopeChecker checks each statement in the tree that it walks.
type scopeChecker struct {
	projectTables map[string]bool
	problems      []string
}

// source is a table, or another source of rows, of a statement.
type source struct {
	name    string // what the statement calls it: its alias, or its table
	table   string // "" for a subquery or a table function
	project bool   // it's a project table
}

func (s *source) String() string {
	if s.name != s.table {
		return s.table + " (" + s.name + ")"
	}
	return s.table
}

// condition is a condition of a statement, and the sources whose rows it
// filters.
type condition struct {
	expr    sqlparser.Expr
	filters []*source
}

func (c *scopeChecker) Visit(n sqlparser.Node) (sqlparser.Visitor, sqlparser.Node, error) {
	switch n := n.(type) {
	case *sqlparser.SelectStatement:
		srcs, ons := c.sources(n.Source)
		c.check(srcs, append(ons, condition{n.WhereExpr, srcs}))
	case *sqlparser.UpdateStatement:
		srcs, ons := c.sources(n.Source)
		srcs = append(srcs, c.table(n.Table.Name, n.Table.Alias))
		c.check(srcs, append(ons, condition{n.WhereExpr, srcs}))
	case *sqlparser.DeleteStatement:
		srcs := []*source{c.table(n.Table.Name, n.Table.Alias)}
		c.check(srcs, []condition{{n.WhereExpr, srcs}})
	case *sqlparser.InsertStatement:
		named := slices.ContainsFunc(n.Columns, func(col *sqlparser.Ident) bool {
			return strings.EqualFold(col.Name, "project_id")
		})
		if c.table(n.Table, nil).project && !named {
			c.problems = append(c.problems, "the INSERT into "+n.Table.Name+" doesn't name project_id")
		}
	}
	return c, n, nil
}

func (c *scopeChecker) VisitEnd(n sqlparser.Node) (sqlparser.Node, error) {
	return n, nil
}

func (c *scopeChecker) table(name, alias *sqlparser.Ident) *source {
	s := &source{name: name.Name, table: name.Name, project: c.projectTables[strings.ToLower(name.Name)]}
	if alias != nil {
		s.name = alias.Name
	}
	return s
}

// sources returns the sources of a FROM clause, and the conditions of its
// joins.
func (c *scopeChecker) sources(from sqlparser.Source) (srcs []*source, ons []condition) {
	// add adds the sources of from, and returns them.
	var add func(sqlparser.Source) []*source
	add = func(from sqlparser.Source) []*source {
		start := len(srcs)
		switch from := from.(type) {
		case *sqlparser.QualifiedTableName:
			srcs = append(srcs, c.table(from.Name, from.Alias))
		case *sqlparser.QualifiedTableFunctionName:
			srcs = append(srcs, &source{name: cmp.Or(sqlparser.IdentName(from.Alias), from.Name.Name)})
		case *sqlparser.ParenSource:
			if _, ok := from.X.(*sqlparser.SelectStatement); ok {
				srcs = append(srcs, &source{name: sqlparser.IdentName(from.Alias)})
			} else {
				add(from.X)
			}
		case *sqlparser.SelectStatement: // VALUES
			srcs = append(srcs, &source{})
		case *sqlparser.JoinClause:
			// The parser nests joins to the left: X holds every source
			// before Y.
			left, right := add(from.X), add(from.Y)
			if on, ok := from.Constraint.(*sqlparser.OnConstraint); ok {
				ons = append(ons, condition{on.X, joinFilters(from.Operator, left, right)})
			}
		}
		return slices.Clone(srcs[start:])
	}
	add(from)
	return srcs, ons
}

// joinFilters returns the sources whose rows the ON condition of a join
// filters. An outer join keeps every row of one side, or of both, and only
// fills the other side with NULLs where the condition fails.
func joinFilters(op *sqlparser.JoinOperator, left, right []*source) []*source {
	switch {
	case op.Full.IsValid():
		return nil
	case op.Left.IsValid():
		return right
	case op.Right.IsValid():
		return left
	}
	return slices.Concat(left, right)
}

// check checks that the conditions of a statement, conds, scope each
// project table among its sources.
func (c *scopeChecker) check(srcs []*source, conds []condition) {
	var projects []*source
	for _, s := range srcs {
		if s.project {
			projects = append(projects, s)
		}
	}
	if len(projects) == 0 {
		return
	}

	// A scoping scopes src when ref is nil, or a project table that's
	// scoped itself.
	type scoping struct {
		src, ref *source
	}
	var scopings []scoping
	for _, cond := range conds {
		for _, term := range sqlparser.SplitExprTree(cond.expr) {
			eq, ok := term.(*sqlparser.BinaryExpr)
			if !ok || eq.Op != sqlparser.EQ {
				continue
			}
			for _, side := range [][2]sqlparser.Expr{{eq.X, eq.Y}, {eq.Y, eq.X}} {
				src := projectID(side[0], srcs, projects)
				if src == nil || !slices.Contains(cond.filters, src) {
					continue
				}
				if ref, ok := scopeValue(side[1], srcs); ok {
					scopings = append(scopings, scoping{src, ref})
				}
			}
		}
	}
	scoped := map[*source]bool{}
	for changed := true; changed; {
		changed = false
		for _, s := range scopings {
			if !scoped[s.src] && (s.ref == nil || s.ref.project && scoped[s.ref]) {
				scoped[s.src], changed = true, true
			}
		}
	}
	for _, s := range projects {
		if !scoped[s] {
			c.problems = append(c.problems, s.String()+" isn't filtered on project_id")
		}
	}
}

// projectID returns the project table whose project_id x is, if it's one
// of srcs.
func projectID(x sqlparser.Expr, srcs, projects []*source) *source {
	switch x := x.(type) {
	case *sqlparser.ParenExpr:
		return projectID(x.X, srcs, projects)
	case *sqlparser.Ident:
		// SQLite refuses an unqualified column that two tables have.
		if strings.EqualFold(x.Name, "project_id") && len(projects) == 1 {
			return projects[0]
		}
	case *sqlparser.QualifiedRef:
		if x.Column != nil && strings.EqualFold(x.Column.Name, "project_id") {
			if s := lookup(srcs, x.Table); s != nil && s.project {
				return s
			}
		}
	}
	return nil
}

// scopeValue reports whether x, compared with a project_id, can scope it:
// whether it's a parameter, a literal, or a project_id of another table.
// When that table is one of srcs, rather than one of an outer query, it
// returns it as ref, and the comparison scopes only if ref is scoped too.
func scopeValue(x sqlparser.Expr, srcs []*source) (ref *source, ok bool) {
	switch x := x.(type) {
	case *sqlparser.BindExpr, *sqlparser.StringLit, *sqlparser.NumberLit:
		return nil, true
	case *sqlparser.ParenExpr:
		return scopeValue(x.X, srcs)
	case *sqlparser.QualifiedRef:
		if x.Column == nil || !strings.EqualFold(x.Column.Name, "project_id") {
			return nil, false
		}
		return lookup(srcs, x.Table), true
	}
	// Nothing else scopes. That includes an unqualified project_id, which
	// SQLite looks for in the statement's own tables first, so it's the
	// project_id that it's compared with, or an ambiguous one.
	return nil, false
}

func lookup(srcs []*source, name *sqlparser.Ident) *source {
	for _, s := range srcs {
		if name != nil && strings.EqualFold(s.name, name.Name) {
			return s
		}
	}
	return nil
}
