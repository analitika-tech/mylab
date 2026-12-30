package cijobs_test

import (
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/cijobs"
	"github.com/analitika-tech/mylab/internal/master/forge"
	"github.com/analitika-tech/mylab/internal/master/store"
)

// A month of a busy organization: every page of the list gives each run
// once, a filter that few runs pass reads the list's index alone, and
// deliveries, retention and a connection's deletion work beside it.
// MYLAB_TEST_CI_RUNS makes more runs than the test's 10,000, of 3 jobs each,
// and -v prints how long each took.
func TestManyRuns(t *testing.T) {
	runs := 10_000
	if v := os.Getenv("MYLAB_TEST_CI_RUNS"); v != "" {
		runs, _ = strconv.Atoi(v)
	}
	e := newEnv(t)
	c, secret := e.connect(forge.GitHub, "")
	db, err := sql.Open("sqlite", "file:"+e.w.DB.Path()+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	took := func(what string, fn func()) {
		t.Helper()
		start := time.Now()
		fn()
		t.Logf("%s: %v", what, time.Since(start).Round(100*time.Microsecond))
	}
	// The runs came evenly over the last 30 days, the newest last. One in
	// 1000 failed, of a repository of its own.
	from := store.TimeToDB(e.now.Add(-cijobs.Retention + time.Hour))
	step := (store.TimeToDB(e.now) - from) / int64(runs)
	took("insert the runs", func() {
		exec(`WITH RECURSIVE n (i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
			INSERT INTO ci_runs (id, project_id, connection_id, forge_run_id, repository, workflow, branch, event, url, attempt,
				status, result, jobs_total, jobs_done, started_at, ended_at, created_at, updated_at)
			SELECT printf('01900000-0000-7000-8000-%012x', i), ?, ?, i, CASE WHEN i % 1000 = 0 THEN 'acme/rare' ELSE 'acme/shop' END,
				'CI', 'main', 'push', 'https://github.com/acme/shop/actions/runs/' || i, 1, 'completed',
				CASE WHEN i % 1000 = 0 THEN 'failure' ELSE 'success' END, 3, 3, ? + i * ?, ? + i * ?, ? + i * ?, ? + i * ? FROM n`,
			runs, e.project, c.ID, from, step, from, step, from, step, from, step)
		exec(`INSERT INTO ci_jobs (id, project_id, run_id, forge_job_id, job_key, attempt, name, url, status, result, created_at, updated_at)
			SELECT substr(r.id, 1, 21) || j.value || substr(r.id, 23), r.project_id, r.id, r.forge_run_id * 10 + j.value, 'job ' || j.value, 1, 'job ' || j.value, '',
				'completed', r.result, r.created_at, r.updated_at FROM ci_runs AS r, json_each('[1,2,3]') AS j`)
	})

	took("read every page", func() {
		seen, before := map[string]bool{}, ""
		for {
			page, err := e.s.Runs(e.ctx, e.project, cijobs.Filter{}, before, 200)
			if err != nil {
				t.Fatal(err)
			}
			if len(page) == 0 {
				break
			}
			for _, r := range page {
				if seen[r.ID] || before != "" && r.ID >= before {
					t.Fatalf("%s is out of order, or came twice", r.ID)
				}
				seen[r.ID] = true
				before = r.ID
			}
		}
		if len(seen) != runs {
			t.Errorf("the pages have %d runs of %d", len(seen), runs)
		}
	})
	for name, f := range map[string]cijobs.Filter{
		"no filter": {}, "result": {Result: cijobs.Failure}, "repository": {Repository: "RARE"}, "nothing passes": {Repository: "nobody"},
		"status and time": {Status: cijobs.Running, Since: e.now.Add(-time.Hour)}, "forge": {Forge: forge.Forgejo},
	} {
		took("filter: "+name, func() {
			got, err := e.s.Runs(e.ctx, e.project, f, "", 51)
			want := min(runs/1000, 51)
			switch name {
			case "no filter":
				want = 51
			case "nothing passes", "status and time", "forge":
				want = 0
			}
			if err != nil || len(got) != want {
				t.Errorf("%s: %d runs, %v, want %d", name, len(got), err, want)
			}
		})
	}
	rows, err := db.QueryContext(t.Context(), `EXPLAIN QUERY PLAN SELECT f.id FROM ci_runs AS f WHERE f.project_id = 'p' AND f.id < 'x'
		AND f.status = 's' AND instr(lower(f.repository), 'r') > 0 AND f.created_at > 1 ORDER BY f.id DESC LIMIT 51`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	plan := ""
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + "\n"
	}
	if err := rows.Err(); err != nil || !strings.Contains(plan, "USING COVERING INDEX ci_runs_list") || strings.Contains(plan, "TEMP B-TREE") {
		t.Errorf("the list's plan: %s%v", plan, err)
	}

	took("300 deliveries of a run of 100 jobs", func() {
		for i := range 300 {
			status := []string{"queued", "in_progress", "completed"}[i/100]
			e.receive(c.ID, githubDelivery("workflow_job", secret, githubJob(runs+1, 1_000_000_000+i%100, 1, fmt.Sprint("job ", i%100), status, "success")))
		}
	})
	if got := summary(e.runs(cijobs.Filter{})[0]); !strings.HasSuffix(got, "completed success 100/100") {
		t.Errorf("the run %q", got)
	}
	e.now = e.now.Add(cijobs.Retention / 2)
	took("delete half of the runs", func() {
		if n, err := e.s.Prune(t.Context()); err != nil || n < int64(runs)/2-int64(runs)/500 || n > int64(runs)/2+int64(runs)/500 {
			t.Errorf("deleted %d, %v", n, err)
		}
	})
	took("delete the connection", func() {
		if err := e.s.Disconnect(e.ctx, e.project, c.ID); err != nil {
			t.Error(err)
		}
	})
	var left int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM ci_jobs`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d jobs are left, %v", left, err)
	}
}
