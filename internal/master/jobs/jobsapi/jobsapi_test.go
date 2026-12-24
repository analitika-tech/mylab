package jobsapi_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/jobs"
	"github.com/analitika-tech/mylab/internal/master/jobs/jobsapi"
)

// A job's extra vars are in its answer only for a holder of jobs.manage,
// whose service fills them in, and its keys for everyone; a list has the
// keys alone.
func TestExtraVarsShown(t *testing.T) {
	j := jobs.Job{
		ID: "j", Name: "nightly", Playbook: jobs.PlaybookRef{Kind: jobs.KindPlatform, PlatformID: "p", Name: "backup"},
		ExtraVarKeys: []string{"retain_days"}, Schedule: "0 2 * * *", TimeZone: "UTC",
		NextRunAt: time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC),
	}
	answer := func(j jobs.Job) string {
		t.Helper()
		b, err := json.Marshal(jobsapi.JobDetailOf(j))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := answer(j); strings.Contains(got, `"extra_vars"`) || !strings.Contains(got, `"extra_var_keys":["retain_days"]`) {
		t.Errorf("a reader's job: %s", got)
	}
	j.ExtraVars = []byte(`{"retain_days": 7}`)
	if got := answer(j); !strings.Contains(got, `"extra_vars":{"retain_days":7}`) {
		t.Errorf("a manager's job: %s", got)
	}
	j.ExtraVars = []byte(`{}`)
	if got := answer(j); !strings.Contains(got, `"extra_vars":{}`) {
		t.Errorf("a manager's job without extra vars: %s", got)
	}
	b, err := json.Marshal(jobsapi.JobOf(j))
	if err != nil || strings.Contains(string(b), `"extra_vars"`) {
		t.Errorf("a job in a list: %s, %v", b, err)
	}
	got := answer(j)
	for _, want := range []string{`"kind":"platform"`, `"platform_playbook_id":"p"`, `"id":null`, `"paused":false`,
		`"next_run_at":"2026-12-22T02:00:00Z"`, `"last_fire":null`, `"timeout_seconds":null`, `"next_runs":[]`} {
		if !strings.Contains(got, want) {
			t.Errorf("the job's answer lacks %s: %s", want, got)
		}
	}
}
