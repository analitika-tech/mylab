package labctl

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// job resume of a job whose playbook changed since it was approved (#231):
// without --approve, off a terminal, it says how to approve, and approves
// nothing; on a terminal, it shows what changed, against a run that keeps
// the approved content, and asks, and approves the content that it showed
// on a yes alone; --approve approves the content that it names.
func TestJobResumeApproves(t *testing.T) {
	const (
		jobID = "01a25eb5-0000-7000-8000-0000000000a1"
		pbID  = "01a25eb5-0000-7000-8000-0000000000b1"
		runID = "01a25eb5-0000-7000-8000-0000000000c1"
	)
	approved, now := strings.Repeat("a", 64), strings.Repeat("b", 64)
	m := newFakeMaster(t)
	job := `{"id":"` + jobID + `","name":"nightly","playbook":{"kind":"project","id":"` + pbID + `","platform_playbook_id":null,` +
		`"builtin_key":null,"name":"backup","version":1,"content_hash":"` + approved + `"}}`
	jobs := "/projects/" + projectID + "/jobs/" + jobID
	m.json("GET "+jobs, job)
	m.json("GET /projects/"+projectID+"/playbooks/"+pbID,
		`{"id":"`+pbID+`","name":"backup","version":2,"content_hash":"`+now+`","content":"- hosts: all\n  tasks:\n    - ping:\n"}`)
	m.json("GET /projects/"+projectID+"/playbook-runs",
		`{"items":[{"id":"`+runID+`","playbook":{"content_hash":"`+approved+`"}}],"next_cursor":null}`)
	m.json("GET /projects/"+projectID+"/playbook-runs/"+runID,
		`{"id":"`+runID+`","playbook_content":"- hosts: all\n  tasks: []\n"}`)
	m.handle("POST "+jobs+"/resume", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Approve string `json:"approve_content_hash"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Approve != now {
			problem(w, http.StatusConflict, "playbook_changed", "the job's playbook changed since its owner approved it",
				`{"location":"body.approve_content_hash","message":"is missing: the playbook's content is `+now+` now, version 2"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.Replace(job, approved, now, 1)))
	})
	u := loggedIn(t, m)
	resumes := func() []string {
		var bodies []string
		for _, c := range m.callsTo("POST " + jobs + "/resume") {
			bodies = append(bodies, c.body)
		}
		return bodies
	}

	// Off a terminal: the refusal, and how to approve.
	if code := u.run("job", "resume", jobID); code != exitError ||
		!strings.Contains(u.err.String(), "playbook_changed") || !strings.Contains(u.err.String(), "--approve <hash>") {
		t.Errorf("job resume off a terminal = %d: %s", code, u.err.String())
	}
	if got := resumes(); len(got) != 1 || got[0] != "" {
		t.Errorf("job resume off a terminal sent %q", got)
	}

	// On a terminal, no: what changed, and nothing approved.
	u.env.Stdin, u.env.Terminal = strings.NewReader("n\n"), terminal{}
	if code := u.run("job", "resume", jobID); code != exitError || !strings.Contains(u.err.String(), "not approved") {
		t.Errorf("job resume, answered no = %d: %s", code, u.err.String())
	}
	for _, want := range []string{
		"The playbook backup of the job nightly changed since its owner approved it.",
		"Approved: version 1, content " + approved, "Now:      version 2, content " + now,
		"--- the approved content, as the run " + runID + " keeps it",
		"@@ lines 1 to 3 @@\n - hosts: all\n-  tasks: []\n+  tasks:\n+    - ping:\n",
		"Approve the content as it is now, " + now + ", and resume the job? [y/N]",
	} {
		if !strings.Contains(u.err.String(), want) {
			t.Errorf("job resume doesn't show %q:\n%s", want, u.err.String())
		}
	}
	if got := resumes(); len(got) != 2 {
		t.Errorf("job resume, answered no, resumed %d times in all, want 2: %q", len(got), got)
	}

	// Yes: the content that it showed, approved.
	u.env.Stdin = strings.NewReader("y\n")
	if code := u.run("job", "resume", jobID); code != 0 || !strings.Contains(u.out.String(), now) {
		t.Errorf("job resume, answered yes = %d: %s%s", code, u.out.String(), u.err.String())
	}
	if got := resumes(); len(got) != 4 || !strings.Contains(got[3], `"approve_content_hash":"`+now+`"`) {
		t.Errorf("job resume, answered yes, sent %q", got)
	}

	// --approve: no question.
	u.env.Stdin, u.env.Terminal = strings.NewReader(""), nil
	if code := u.run("job", "resume", jobID, "--approve", now); code != 0 {
		t.Errorf("job resume --approve = %d: %s", code, u.err.String())
	}
	if got := resumes(); len(got) != 5 || !strings.Contains(got[4], now) {
		t.Errorf("job resume --approve sent %q", got)
	}
}
