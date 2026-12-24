//go:build e2e

package e2e

import (
	"strings"
	"testing"
	"time"
)

// jobFire is how long a job with the schedule * * * * * takes to fire, at
// most: the minute, the master's tick of 15 s, and the run's start.
const jobFire = 100 * time.Second

// nextAt returns the next time after now that is hour:minute in the zone,
// in UTC, as a job's schedule "minute hour * * *" counts it: a day whose
// clock change skips it has none.
func nextAt(t *testing.T, zone string, hour, minute int) time.Time {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(loc)
	for d := 0; d < 3; d++ {
		at := time.Date(now.Year(), now.Month(), now.Day()+d, hour, minute, 0, 0, loc)
		if at.Hour() == hour && at.After(now) {
			return at.UTC()
		}
	}
	t.Fatalf("no %02d:%02d in %s within 3 days", hour, minute, zone)
	return time.Time{}
}

// daily checks that times, in UTC, are each at hhmm in the zone, on days
// that follow each other there: one a day.
func daily(t *testing.T, what string, times []string, zone, hhmm string) {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	var last time.Time
	for _, s := range times {
		at, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		local := at.In(loc)
		y, mo, d := local.Date()
		day := time.Date(y, mo, d, 0, 0, 0, 0, time.UTC)
		if local.Format("15:04") != hhmm || !last.IsZero() && !day.Equal(last.AddDate(0, 0, 1)) {
			t.Errorf("%s: %v in %s, want %s once a day", what, times, zone, hhmm)
			return
		}
		last = day
	}
}

// areaJobs: a project's playbooks on a schedule, which run as their owners
// (RUN-10). The ticket named it 46-jobs, after Helm's areas, which don't
// exist yet: it takes the next free number. It uses e2e's servers and area
// 12's playbooks, e2e-check and e2e-sleep, and e2e-job and e2e-job-vars,
// playbooks of its own.
func areaJobs(t *testing.T, s *suite) {
	admin := s.user(t, "admin")
	m := s.user(t, "maintainer")
	operator := s.user(t, "operator")
	viewer := s.user(t, "viewer")
	throwaway := s.user(t, "throwaway")
	const dir = "/e2e/playbooks/"
	s.labObj(t, m, "playbook", "create", "e2e-job", "-f", dir+"job.yaml", "--description", "The jobs' playbook")
	s.labObj(t, m, "playbook", "create", "e2e-job-vars", "-f", dir+"job-vars.yaml")
	s.labObj(t, m, "playbook", "create", "e2e-job-pin", "-f", dir+"job.yaml")

	// A job's extra vars are plain text, never templates (RUN-12): one that
	// holds a template is refused when it's saved.
	s.labRefused(t, m, "extra_vars_templated", "job", "create", "templated", "e2e-job", "--schedule", "0 2 * * *",
		"-e", "retain_days={{ 3 + 4 }}")

	// 1. A job, created as the maintainer, fires at 02:00 in Sarajevo.
	nightly := s.labObj(t, m, "job", "create", "nightly", "e2e-job", "--schedule", "0 2 * * *",
		"--time-zone", "Europe/Sarajevo", "-e", "retain_days=7", "--description", "The *nightly* backup")
	want := nextAt(t, "Europe/Sarajevo", 2, 0).Format(time.RFC3339)
	mustEqual(t, "the job's next run", nightly.str("next_run_at"), want)
	mustEqual(t, "the job's owner", nightly.str("owner.email"), m.Email)
	mustEqual(t, "the job's paused", nightly.str("paused"), "false")
	mustEqual(t, "the job's playbook", nightly.str("playbook.name")+" "+nightly.str("playbook.kind"), "e2e-job project")
	mustEqual(t, "the job's next runs", len(nightly.strs("next_runs")), 5)
	preview := s.labObj(t, m, "job", "schedule-preview", "0 2 * * *", "--time-zone", "Europe/Sarajevo")
	mustEqual(t, "schedule-preview's times", len(preview.strs("times")), 5)
	mustEqual(t, "schedule-preview's first time", preview.strs("times")[0], want)
	mustContain(t, "schedule-preview's table", s.lab(t, m, "job", "schedule-preview", "@weekly"), "TIME")

	// A job in Australia/Lord_Howe, whose clock changes by half an hour
	// (#231): its next runs are at 01:30 there, one a day. Around the
	// changes, a preview has one 01:30 a day, not 02:30 too, on the night
	// that clocks go forward from 02:00 to 02:30, and one 02:00 a day, none
	// skipped, around the night that they go back from 02:00 to 01:30.
	const lordHowe = "Australia/Lord_Howe"
	howe := s.labObj(t, m, "job", "create", "lord-howe", "e2e-job", "--schedule", "30 1 * * *", "--time-zone", lordHowe)
	mustEqual(t, "the Lord Howe job's next run", howe.str("next_run_at"), howe.strs("next_runs")[0])
	daily(t, "the Lord Howe job's next runs", howe.strs("next_runs"), lordHowe, "01:30")
	mustEqual(t, "job delete", s.lab(t, m, "job", "delete", "lord-howe"), "Job deleted.\n")
	for _, tc := range []struct{ schedule, after, want string }{
		{"30 1 * * *", "2026-10-02T00:00:00Z",
			"2026-10-02T15:00:00Z 2026-10-03T15:00:00Z 2026-10-04T14:30:00Z 2026-10-05T14:30:00Z 2026-10-06T14:30:00Z"},
		{"0 2 * * *", "2026-04-03T00:00:00Z",
			"2026-04-03T15:00:00Z 2026-04-04T15:30:00Z 2026-04-05T15:30:00Z 2026-04-06T15:30:00Z 2026-04-07T15:30:00Z"},
	} {
		around := s.labObj(t, m, "job", "schedule-preview", tc.schedule, "--time-zone", lordHowe, "--after", tc.after)
		mustEqual(t, "Lord Howe's "+tc.schedule+" after "+tc.after, strings.Join(around.strs("times"), " "), tc.want)
	}

	// 8. The extra vars' values: the maintainer's, and the viewer's keys.
	mustEqual(t, "the maintainer's extra vars", s.labObj(t, m, "job", "get", "nightly").str("extra_vars.retain_days"), "7")
	seen := s.labObj(t, viewer, "job", "get", "nightly")
	mustEqual(t, "the viewer's extra vars", seen.get("extra_vars"), any(nil))
	mustEqual(t, "the viewer's extra var keys", strings.Join(seen.strs("extra_var_keys"), " "), "retain_days")
	mustContain(t, "job get's table", s.lab(t, viewer, "job", "get", "nightly"), "Europe/Sarajevo", "retain_days")
	mustEqual(t, "job list", strings.Join(names(s.labObj(t, viewer, "job", "list").items(), "name"), " "), "nightly")
	mustContain(t, "job list's table", s.lab(t, viewer, "job", "list"), "nightly", "e2e-job", "0 2 * * *")

	// 2. The refusals, with the start's codes.
	s.labRefused(t, m, "schedule_invalid", "job", "create", "bad", "e2e-job", "--schedule", "61 * * * *")
	s.labRefused(t, m, "time_zone_invalid", "job", "create", "bad", "e2e-job", "--schedule", "0 2 * * *",
		"--time-zone", "Mars/Base")
	res := s.labRefused(t, m, "variables_missing", "job", "create", "bad", "e2e-job-vars", "--schedule", "@daily")
	mustContain(t, "a job of a missing variable", res.stderr, "E2E_JOB_TARGET")
	s.labRefused(t, m, "job_name_taken", "job", "create", "nightly", "e2e-job", "--schedule", "@daily")
	s.labRefused(t, viewer, "permission_denied", "job", "create", "mine", "e2e-job", "--schedule", "@daily")
	s.labRefused(t, operator, "permission_denied", "job", "create", "mine", "e2e-job", "--schedule", "@daily")
	s.labRefused(t, viewer, "permission_denied", "job", "run", "nightly")
	res = s.lab2(t, operator, 0, "job", "run", "nightly", "--follow")
	mustContain(t, "the operator's run of the job", res.stdout, "the job ran, keeping 7 days")

	// 3. Run now: the job's run, as the maintainer; the next run stays.
	res = s.lab2(t, m, 0, "job", "run", "nightly", "--follow")
	mustContain(t, "the job's run", res.stdout, "the job ran, keeping 7 days")
	runs := s.labObj(t, m, "playbook-run", "list", "--job", "nightly").items()
	mustEqual(t, "the job's runs", len(runs), 2)
	mustEqual(t, "the job's run's job", runs[0].str("job.name"), "nightly")
	mustEqual(t, "the job's latest run's creator", runs[0].str("created_by"), m.ID)
	mustEqual(t, "the job's earlier run's creator", runs[1].str("created_by"), operator.ID)
	nightlyRuns := []string{runs[0].str("id"), runs[1].str("id")}
	mustEqual(t, "the next run after run now", s.labObj(t, m, "job", "get", "nightly").str("next_run_at"), want)
	mustContain(t, "playbook-run list's job column", s.lab(t, m, "playbook-run", "list", "--job", "nightly"), "JOB", "nightly")
	changed := s.labObj(t, m, "job", "update", "nightly", "--schedule", "30 3 * * *", "--description", "Backs up")
	mustEqual(t, "job update", changed.str("schedule")+" "+changed.str("description"), "30 3 * * * Backs up")
	mustEqual(t, "job update's next run", changed.str("next_run_at"), nextAt(t, "Europe/Sarajevo", 3, 30).Format(time.RFC3339))

	// The jobs that fire every minute, each on a playbook of its own, so
	// that one's run never makes another wait.
	//
	// 6. Permission lost: throwaway's job, whose role goes before its fire.
	s.lab(t, admin, "member", "set", throwaway.ID, "--role", "maintainer", "--project", "e2e")
	orphan := s.labObj(t, throwaway, "job", "create", "orphan", "e2e-job", "--schedule", "* * * * *", "--project", "e2e")
	mustEqual(t, "the orphan's owner", orphan.str("owner.email"), throwaway.Email)
	mustEqual(t, "member remove", s.lab(t, admin, "member", "remove", throwaway.ID, "--project", "e2e"), "Member removed.\n")

	// 10. A job that a token set up pauses once the token is revoked.
	ci := &user{Name: "ci"}
	s.sh(t, "client", "mkdir", "-p", ci.home())
	tok := s.labObj(t, m, "token", "create", "ci-jobs", "--permission", "jobs.manage", "--permission", "jobs.read",
		"--permission", "playbook_runs.execute", "--permission", "playbooks.read", "--limit-project", "e2e", "--expires-in", "1d")
	s.secret("the maintainer's token ci-jobs", tok.str("token"))
	res = s.run(t, withToken(ci, tok.str("token"), 0, "", "job", "create", "tokened", "e2e-job", "--schedule", "* * * * *",
		"--project", "e2e", "-o", "json"))
	mustContain(t, "the token's job", res.stdout, `"email":"`+m.Email+`"`)
	mustEqual(t, "token revoke", s.lab(t, m, "token", "revoke", "ci-jobs"), "Token revoked.\n")
	s.run(t, withToken(ci, tok.str("token"), 3, "", "job", "list", "--project", "e2e"))

	// 7. Refused: a job whose variable is deleted under it.
	s.run(t, call{user: m, args: []string{"variable", "create", "E2E_JOB_TARGET", "--value-file", "-"}, stdin: []byte("s3://backups\n")})
	s.labObj(t, m, "job", "create", "vars", "e2e-job-vars", "--schedule", "* * * * *")
	mustEqual(t, "variable delete", s.lab(t, m, "variable", "delete", "E2E_JOB_TARGET"), "Variable deleted.\n")

	// 5. Waiting: e2e-sleep runs on vm-1 when its job is due.
	sleepRun := s.labObj(t, m, "run", "e2e-sleep", "--server", "vm-1")
	s.labObj(t, m, "job", "create", "sleeper", "e2e-sleep", "--schedule", "* * * * *", "--server", "vm-1")

	// 4. A real fire, as the owner, of the playbook as they approved it.
	minutely := s.labObj(t, m, "job", "create", "minutely", "e2e-job-pin", "--schedule", "* * * * *")
	mustEqual(t, "the approved version", minutely.str("playbook.version"), "1")

	// 4: within a minute and a tick, a run whose creator is the owner.
	var job obj
	waitFor(t, jobFire, "minutely's first fire", func() (bool, string) {
		job = s.labObj(t, m, "job", "get", "minutely")
		return job.str("last_fire.outcome") == "started", job.str("last_fire")
	})
	runs = s.labObj(t, m, "playbook-run", "list", "--job", "minutely").items()
	if len(runs) == 0 || runs[0].str("created_by") != m.ID || runs[0].str("job.id") != minutely.str("id") {
		t.Fatalf("minutely's runs: %v", runs)
	}
	s.waitRunStatus(t, m, runs[0].str("id"), "succeeded")

	// 5: waiting, then one run once sleep is cancelled.
	waitFor(t, jobFire, "sleeper waiting", func() (bool, string) {
		job = s.labObj(t, m, "job", "get", "sleeper")
		return job.str("last_fire.outcome") == "waiting", job.str("last_fire")
	})
	mustEqual(t, "the run that sleeper waits for", job.str("last_fire.run_id"), sleepRun.str("id"))
	mustEqual(t, "sleeper's next run while it waits", job.get("next_run_at") != nil, true)
	s.labObj(t, m, "playbook-run", "cancel", sleepRun.str("id"))
	s.waitRunStatus(t, m, sleepRun.str("id"), "cancelled")
	waitFor(t, time.Minute, "sleeper's start, within a tick", func() (bool, string) {
		job = s.labObj(t, m, "job", "get", "sleeper")
		return job.str("last_fire.outcome") == "started", job.str("last_fire")
	})
	s.labObj(t, m, "job", "pause", "sleeper")
	runs = s.labObj(t, m, "playbook-run", "list", "--job", "sleeper").items()
	mustEqual(t, "sleeper's runs: late, not double", len(runs), 1)
	s.labObj(t, m, "playbook-run", "cancel", runs[0].str("id"))
	s.waitRunStatus(t, m, runs[0].str("id"), "cancelled")

	// 6: the orphan pauses with permission_lost, and job_not_started fires;
	// the admin's resume takes it over, and resolves it.
	waitFor(t, jobFire, "the orphan's pause", func() (bool, string) {
		job = s.labObj(t, m, "job", "get", "orphan")
		return job.str("paused_reason") == "permission_lost", job.str("paused_reason")
	})
	alert := s.jobAlert(t, m, orphan.str("id"))
	mustContain(t, "the orphan's alert", alert.str("summary"), "permission_lost")
	resumed := s.labObj(t, admin, "job", "resume", "orphan", "--project", "e2e")
	mustEqual(t, "the resumed job's owner", resumed.str("owner.email"), admin.Email)
	mustEqual(t, "the resumed job", resumed.str("paused"), "false")
	s.labObj(t, admin, "job", "pause", "orphan", "--project", "e2e")
	waitFor(t, 30*time.Second, "the orphan's alert resolved", func() (bool, string) {
		a := s.labObj(t, m, "alert", "get", alert.str("id"))
		return a.str("state") == "resolved", a.str("state")
	})

	// 7: refused, with the code, and job_not_started.
	waitFor(t, jobFire, "vars refused", func() (bool, string) {
		job = s.labObj(t, m, "job", "get", "vars")
		return job.str("last_fire.outcome") == "refused", job.str("last_fire")
	})
	mustEqual(t, "the refusal's code", job.str("last_fire.error.code"), "variables_missing")
	mustEqual(t, "a refused job runs on", job.str("paused"), "false")
	mustContain(t, "vars' alert", s.jobAlert(t, m, job.str("id")).str("summary"), "variables_missing")
	s.labObj(t, m, "job", "pause", "vars")

	// 10: the revoked token's job pauses with token_ended, still its
	// owner's.
	waitFor(t, jobFire, "the token's job's pause", func() (bool, string) {
		job = s.labObj(t, m, "job", "get", "tokened")
		return job.str("paused_reason") == "token_ended", job.str("paused_reason")
	})
	mustEqual(t, "the token's job's owner", job.str("owner.email"), m.Email)
	mustContain(t, "the token's job's alert", s.jobAlert(t, m, job.str("id")).str("summary"), "token_ended")

	// 4, continued: minutely fired every minute meanwhile. Nothing runs that
	// its owner didn't approve: once its playbook changes, minutely is
	// refused, and raises job_not_started, until a resume that names the
	// content now approves it, though the job isn't paused.
	last := s.labObj(t, m, "playbook-run", "list", "--job", "minutely", "--limit", "1").items()[0].str("id")
	s.waitRunStatus(t, m, last, "succeeded")
	s.labObj(t, m, "playbook", "update", "e2e-job-pin", "-f", dir+"debug.yaml")
	waitFor(t, jobFire, "minutely refused for its changed playbook", func() (bool, string) {
		job = s.labObj(t, m, "job", "get", "minutely")
		return job.str("last_fire.outcome") == "refused", job.str("last_fire")
	})
	mustEqual(t, "the refusal of a changed playbook", job.str("last_fire.error.code"), "playbook_changed")
	mustEqual(t, "a job whose playbook changed runs on", job.str("paused"), "false")
	mustContain(t, "minutely's alert", s.jobAlert(t, m, minutely.str("id")).str("summary"), "playbook_changed")
	// Nothing approves the change but a request that names its content
	// (#231): a change of the description keeps the approved version, and
	// a resume without --approve, or with another content's hash, is
	// refused, with the hash now.
	described := s.labObj(t, m, "job", "update", "minutely", "--description", "Not an approval")
	mustEqual(t, "the version after a change of the description", described.str("playbook.version"), "1")
	hash := s.labObj(t, m, "playbook", "get", "e2e-job-pin").str("content_hash")
	res = s.labRefused(t, m, "playbook_changed", "job", "resume", "minutely")
	mustContain(t, "a resume without an approval", res.stderr, "approve_content_hash", hash, "--approve <hash>")
	s.labRefused(t, m, "playbook_changed", "job", "resume", "minutely", "--approve", minutely.str("playbook.content_hash"))
	approved := s.labObj(t, m, "job", "resume", "minutely", "--approve", hash)
	mustEqual(t, "the version approved by the resume", approved.str("playbook.version"), "2")
	mustEqual(t, "the content approved by the resume", approved.str("playbook.content_hash"), hash)
	waitFor(t, jobFire, "minutely's fire of the approved playbook", func() (bool, string) {
		job = s.labObj(t, m, "job", "get", "minutely")
		return job.str("last_fire.outcome") == "started" && job.str("last_fire.run_id") != last, job.str("last_fire")
	})
	paused := s.labObj(t, m, "job", "pause", "minutely")
	mustEqual(t, "the paused job's reason", paused.str("paused_reason"), "user")
	mustEqual(t, "the paused job's next run", paused.get("next_run_at"), any(nil))
	approvedRun := s.waitRunStatus(t, m, job.str("last_fire.run_id"), "succeeded")
	mustEqual(t, "minutely's run of the approved playbook", approvedRun.str("playbook.version"), "2")
	mustContain(t, "the approved playbook's output", s.lab(t, m, "playbook-run", "output", approvedRun.str("id")),
		"hello from the end-to-end suite")

	// 9. A playbook that jobs run can't be deleted.
	res = s.labRefused(t, m, "playbook_has_jobs", "playbook", "delete", "e2e-job")
	mustContain(t, "the delete guard's jobs", res.stderr, "job."+s.labObj(t, m, "job", "get", "nightly").str("id"), "nightly",
		"job."+orphan.str("id"), "orphan", "tokened")
	for _, name := range []string{"nightly", "orphan", "tokened"} {
		mustEqual(t, "job delete", s.lab(t, m, "job", "delete", name), "Job deleted.\n")
	}
	s.labRefused(t, m, "job_not_found", "job", "get", nightly.str("id"))
	mustEqual(t, "playbook delete", s.lab(t, m, "playbook", "delete", "e2e-job"), "Playbook deleted.\n")
	for _, id := range nightlyRuns {
		mustEqual(t, "a deleted job's run", s.labObj(t, m, "playbook-run", "get", id).get("job"), any(nil))
	}

	for _, name := range []string{"minutely", "sleeper", "vars"} {
		s.lab(t, m, "job", "delete", name)
	}
	s.lab(t, m, "playbook", "delete", "e2e-job-vars")
	s.lab(t, m, "playbook", "delete", "e2e-job-pin")
	mustEqual(t, "job list at the end", len(s.labObj(t, m, "job", "list").items()), 0)
}

// jobAlert returns the job's job_not_started alert, firing, as u lists it,
// once it fires.
func (s *suite) jobAlert(t *testing.T, u *user, jobID string) obj {
	t.Helper()
	var found obj
	waitFor(t, 30*time.Second, "job_not_started for the job "+jobID, func() (bool, string) {
		for _, a := range s.labObj(t, u, "alert", "list", "--rule", "job_not_started", "--state", "firing").items() {
			if a.str("target.type") == "job" && a.str("target.id") == jobID {
				found = a
				return true, ""
			}
		}
		return false, "none firing"
	})
	return found
}
