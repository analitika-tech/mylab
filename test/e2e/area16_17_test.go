//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// areaServices: services and their tasks, logs, exec, container sessions and
// events, against what docker on vm-1 says.
func areaServices(t *testing.T, s *suite) {
	operator := s.user(t, "operator")
	viewer := s.user(t, "viewer")

	// The services and their tasks, as docker sees them.
	services := s.labObj(t, operator, "service", "list").items()
	dockerLS := s.vm(t, 1, "docker", "service", "ls", "--format", "{{.Name}} {{.Replicas}}")
	var ours []string
	for _, svc := range services {
		ours = append(ours, svc.str("name")+" "+svc.str("replicas.running")+"/"+svc.str("replicas.desired"))
	}
	mustEqual(t, "service list, as docker service ls on vm-1", strings.Join(sorted(ours), "\n"), sortedLines(dockerLS))
	svc := s.labObj(t, operator, "service", "get", "beta_ticker")
	mustEqual(t, "service get: the ID", svc.str("id"), strings.TrimSpace(s.vm(t, 1, "docker", "service", "inspect", "--format", "{{.ID}}", "beta_ticker")))
	tasks := s.labObj(t, operator, "service", "tasks", "beta_ticker").items()
	var running []string
	for _, task := range tasks {
		if task.str("desired_state") == "running" {
			running = append(running, task.str("id"))
		}
	}
	mustEqual(t, "service tasks, as docker service ps on vm-1", strings.Join(running, "\n"),
		strings.TrimSpace(s.vm(t, 1, "docker", "service", "ps", "--quiet", "--no-trunc", "--filter", "desired-state=running", "beta_ticker")))
	task := running[0]

	// Logs: the tail, since a time, following, and the download.
	tail := strings.Split(strings.TrimRight(s.lab(t, operator, "logs", "beta_ticker", "--tail", "3"), "\n"), "\n")
	mustEqual(t, "logs --tail 3", len(tail), 3)
	tick := regexp.MustCompile(`tick (\d+)$`)
	since := time.Now().Add(-10 * time.Second)
	for _, line := range strings.Split(strings.TrimRight(s.lab(t, operator, "logs", "beta_ticker", "--since", "10s"), "\n"), "\n") {
		m := tick.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("logs --since 10s: %q", line)
		}
		at, _ := strconv.ParseInt(m[1], 10, 64)
		// The ticker's clock is the VM's: a few seconds apart at most.
		if time.Unix(at, 0).Before(since.Add(-5 * time.Second)) {
			t.Fatalf("logs --since 10s has a line from %s", time.Unix(at, 0))
		}
	}
	tailUntil(t, s, operator)
	// Each line's task, as --tasks prints it, is one that service tasks
	// lists, by the same ID (#257).
	ids := map[string]bool{}
	for _, task := range s.labObj(t, operator, "service", "tasks", "beta_ticker", "--history").items() {
		ids[task.str("id")] = true
	}
	for _, line := range strings.Split(strings.TrimRight(s.lab(t, operator, "logs", "beta_ticker", "--tasks", "--tail", "3"), "\n"), "\n") {
		if id, _, _ := strings.Cut(line, " "); !ids[id] {
			t.Fatalf("logs --tasks: the line %q names a task that service tasks --history doesn't list: %v", line, mapKeys(ids))
		}
	}
	b := s.start(t, call{user: operator, args: []string{"logs", "beta_ticker", "--follow", "--tail", "0"}, want: 130}, false)
	b.waitLine(t, 5*time.Second, tick)
	b.interrupt()
	b.wait(t, 30*time.Second)
	mustContain(t, "logs --download", s.lab(t, operator, "logs", "beta_ticker", "--download"), "tick ")

	// exec, in the service and in a task.
	container := strings.TrimSpace(s.vm(t, 1, "docker", "inspect", "--format", "{{.Status.ContainerStatus.ContainerID}}", task))
	if len(container) < 12 {
		t.Fatalf("the task's container: %q", container)
	}
	mustEqual(t, "exec in the task: hostname", s.lab(t, operator, "exec", "beta_ticker", "--task", task, "--", "hostname"), container[:12]+"\n")
	mustEqual(t, "exec in the service: hostname", s.lab(t, operator, "exec", "beta_ticker", "--", "hostname"), container[:12]+"\n")
	s.lab2(t, operator, 7, "exec", "beta_ticker", "--", "sh", "-c", "exit 7")
	s.lab2(t, operator, 7, "exec", "beta_ticker", "--task", task, "--", "sh", "-c", "exit 7")

	// A container session, listed while it runs, and ended.
	b = s.start(t, call{user: operator, args: []string{"exec", "beta_ticker", "--", "sleep", "300"}, want: 3}, false)
	var session obj
	waitFor(t, time.Minute, "the exec's container session", func() (bool, string) {
		// Newest first: the first of the operator's sleeps is this one.
		for _, it := range s.labObj(t, operator, "container-session", "list", "--status", "active").items() {
			if it.str("program") == "sleep" && it.str("user_id") == operator.ID {
				session = it
				return true, ""
			}
		}
		return false, "none"
	})
	mustEqual(t, "the session's service", session.str("service.name"), "beta_ticker")
	mustEqual(t, "container-session end", s.lab(t, operator, "container-session", "end", session.str("id")), "Container session ended.\n")
	b.wait(t, time.Minute)
	ended := find(s.labObj(t, operator, "container-session", "list").items(), "id", session.str("id"))
	mustEqual(t, "the ended session", ended.str("status"), "ended")

	// Events: a deployment's updates while it runs.
	b = s.startStream(t, call{user: operator, args: []string{"events", "--type", "deployment", "-o", "json", "--debug"}, want: 130}, "/api/v1/events")
	res := s.run(t, call{user: operator, args: []string{"deploy", "beta", "-o", "json"}})
	dep := res.obj(t).str("id")
	statuses := map[string]bool{}
	waitFor(t, 2*time.Minute, "the deployment's events up to its end", func() (bool, string) {
		select {
		case line, ok := <-b.lines:
			if !ok {
				t.Fatalf("labctl events ended: %s", b.stderr())
			}
			var e struct {
				Event string `json:"event"`
				Data  obj    `json:"data"`
			}
			if json.Unmarshal([]byte(line), &e) == nil && e.Data.str("resource.id") == dep {
				statuses[e.Data.str("resource.status")] = true
			}
		case <-time.After(time.Second):
		}
		return statuses["succeeded"], strings.Join(mapKeys(statuses), " ")
	})
	if !statuses["running"] {
		t.Fatalf("events showed the deployment %v, never running", mapKeys(statuses))
	}
	b.interrupt()
	b.wait(t, 30*time.Second)

	// The refusals: the viewer reads no logs, and opens no sessions.
	s.labRefused(t, viewer, "permission_denied", "logs", "beta_ticker", "--tail", "1")
	s.labRefused(t, viewer, "permission_denied", "exec", "beta_ticker", "--", "true")
	s.labRefused(t, viewer, "permission_denied", "container-session", "list")

	pausedUpdateHealth(t, s, operator)
}

// tailUntil: logs --tail with --until prints the latest lines before then,
// as many as the tail (#257): the ticker writes a line a second, so a tail
// that Docker took before until, as it does, would print none.
func tailUntil(t *testing.T, s *suite, operator *user) {
	t.Helper()
	until := time.Now().Add(-10 * time.Second).UTC().Truncate(time.Second)
	out := s.lab(t, operator, "logs", "beta_ticker", "--tail", "5", "--until", until.Format(time.RFC3339))
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	mustEqual(t, "logs --tail 5 --until 10 s ago: the lines", len(lines), 5)
	tick := regexp.MustCompile(`tick (\d+)$`)
	var prev int64
	for i, line := range lines {
		m := tick.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("logs --tail 5 --until: %q", line)
		}
		at, _ := strconv.ParseInt(m[1], 10, 64)
		// The ticker's clock is the VM's: a few seconds apart at most.
		if time.Unix(at, 0).After(until.Add(5*time.Second)) || at <= prev {
			t.Fatalf("logs --tail 5 --until %s: line %d is from %s, after %d", until, i, time.Unix(at, 0), prev)
		}
		prev = at
	}
	// The latest before until, not the first ones.
	if time.Unix(prev, 0).Before(until.Add(-10 * time.Second)) {
		t.Fatalf("logs --tail 5 --until %s: the last line is from %s", until, time.Unix(prev, 0))
	}
}

// newestFirstBySlot fails the test unless the service's tasks, with their
// history, are by slot, then newest first, as the API says (#257), and a
// slot has several, as after an update replaced a task.
func newestFirstBySlot(t *testing.T, s *suite, u *user, service string) {
	t.Helper()
	tasks := s.labObj(t, u, "service", "tasks", service, "--history").items()
	replaced := false
	for i := 1; i < len(tasks); i++ {
		a, b := tasks[i-1], tasks[i]
		sa, _ := strconv.Atoi(a.str("slot"))
		sb, _ := strconv.Atoi(b.str("slot"))
		ca, errA := time.Parse(time.RFC3339Nano, a.str("created_at"))
		cb, errB := time.Parse(time.RFC3339Nano, b.str("created_at"))
		if errA != nil || errB != nil || sa > sb || sa == sb && ca.Before(cb) {
			t.Fatalf("service tasks %s --history: %s (slot %d, %s), then %s (slot %d, %s): want by slot, then newest first",
				service, a.str("id"), sa, a.str("created_at"), b.str("id"), sb, b.str("created_at"))
		}
		replaced = replaced || sa == sb
	}
	if !replaced {
		t.Fatalf("service tasks %s --history: no slot has several tasks: %v", service, tasks)
	}
}

// pausedUpdateHealth: a service's health counts only the tasks that Swarm
// means to run, and a paused update makes it degraded (#245). svc-health
// runs two replicas that ignore SIGTERM, so that a task that Swarm stops
// runs on for 30 s; its second revision's image doesn't exist, so its
// update, stop-first, stops one replica's task, whose replacement is
// rejected, and pauses. Right after the deploy fails, while the old task
// may still run, labctl says 1 of 2 running, degraded, with the update
// paused and Docker's message; the service's list and the stack's totals
// say the same, within the few seconds that the master's shared queries
// may take.
func pausedUpdateHealth(t *testing.T, s *suite, operator *user) {
	t.Helper()
	maintainer := s.user(t, "maintainer")
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"svc-health/compose.yaml")
	s.lab2(t, operator, 0, "deploy", "svc-health", "--follow")
	s.labObj(t, maintainer, "stack", "apply", "-f", stacksDir+"svc-health-broken/compose.yaml", "--stack", "svc-health")
	// docker stack deploy says that the update paused, and exits with 1.
	res := s.lab2(t, operator, 1, "deploy", "svc-health", "--follow")
	mustContain(t, "the failed update's deployment", res.stdout, "update paused due to failure or early termination of task ")

	svc := s.labObj(t, operator, "service", "get", "svc-health_app")
	// Whether the old task still ran then: Docker counted it as running
	// until it exited, and labctl's answer came before.
	if stopping := s.vm(t, 1, "docker", "service", "ps", "--filter", "desired-state=shutdown", "--format",
		"{{.CurrentState}}", "svc-health_app"); strings.Contains(stopping, "Running") {
		t.Logf("the stopped task still ran after labctl's answer: %s", strings.TrimSpace(stopping))
	} else {
		t.Logf("the stopped task had exited by labctl's answer: %s", strings.TrimSpace(stopping))
	}
	mustEqual(t, "the paused service's health", svc.str("health"), "degraded")
	mustEqual(t, "the paused service's running tasks", svc.str("replicas.running"), "1")
	mustEqual(t, "the paused service's desired tasks", svc.str("replicas.desired"), "2")
	mustEqual(t, "the paused service's update", svc.str("update.state"), "paused")
	message := svc.str("update.message")
	if message == "" {
		t.Fatalf("the paused update has no message: %v", svc.get("update"))
	}
	mustContain(t, "service get: the paused update", s.lab(t, operator, "service", "get", "svc-health_app"),
		"Update:          paused\n", "Update message:  "+message+"\n")
	// The lists' answers are shared: an answer serves the project's
	// identical queries for orchestrator.ShareFor, 2 s, after it came, and
	// the alerts' watch of the project, every MYLAB_ALERTS_INTERVAL, lists
	// the services and the stacks too. A watch from just before the update
	// paused said ok 2, and so did the lists until its answer expired.
	// Within 10 s, while the stopped task still runs its 30 s, they say
	// what service get says.
	waitFor(t, 10*time.Second, "service list: the paused service's health and running tasks", func() (bool, string) {
		listed := find(s.labObj(t, operator, "service", "list").items(), "name", "svc-health_app")
		got := listed.str("health") + " " + listed.str("replicas.running")
		return got == "degraded 1", got
	})
	waitFor(t, 10*time.Second, "cluster stacks: svc-health's health and running tasks", func() (bool, string) {
		stack := find(s.labObj(t, operator, "cluster", "stacks").items(), "name", "svc-health")
		got := stack.str("health") + " " + stack.str("replicas.running")
		return got == "degraded 1", got
	})
	// The update replaced a task, whose slot's tasks are newest first.
	newestFirstBySlot(t, s, operator, "svc-health_app")

	s.lab2(t, maintainer, 0, "stack", "undeploy", "svc-health", "--confirm", "svc-health", "--follow")
	mustEqual(t, "stack delete svc-health", s.lab(t, maintainer, "stack", "delete", "svc-health"), "Stack deleted.\n")
}

// startStream starts a labctl call with --debug that opens a stream, and
// waits until its debug line says that the master answered the stream's
// request with 200: the stream is open from then on.
func (s *suite) startStream(t *testing.T, c call, path string) *background {
	t.Helper()
	b := s.start(t, c, false)
	waitFor(t, time.Minute, "the stream of labctl "+strings.Join(c.args, " "), func() (bool, string) {
		return strings.Contains(b.stderr(), path+": 200"), b.stderr()
	})
	return b
}

func mapKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return sorted(out)
}

// pushWhoami builds a new image on vm-1, whoami's with one more label, and
// pushes it as registry:5000/whoami:latest, the tag that alpha's web runs. It
// returns its digest.
func (s *suite) pushWhoami(t *testing.T, revision string) string {
	t.Helper()
	password, err := os.ReadFile(filepath.Join(s.cfg.work, "secrets", "registry-password"))
	if err != nil {
		t.Fatal(err)
	}
	s.shIn(t, "vm-1", password, "sh", "-c", "docker login registry:5000 --username lab --password-stdin >/dev/null 2>&1")
	defer s.vm(t, 1, "docker", "logout", "registry:5000")
	dockerfile := "FROM registry:5000/whoami:v1.12.0\nLABEL org.mylab.e2e.revision=" + revision + "\n"
	s.shIn(t, "vm-1", []byte(dockerfile), "docker", "build", "--quiet", "--tag", "registry:5000/whoami:latest", "-")
	out := s.vm(t, 1, "docker", "push", "registry:5000/whoami:latest")
	m := regexp.MustCompile(`digest: (sha256:[0-9a-f]{64})`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("docker push printed no digest: %s", out)
	}
	return m[1]
}

// trigger posts to a webhook's URL from the client, as a registry does, and
// returns the status.
func (s *suite) trigger(t *testing.T, url string) string {
	t.Helper()
	return s.sh(t, "client", "curl", "-sS", "-o", "/dev/null", "-w", "%{http_code}", "-X", "POST", url)
}

// waitRunsDigest waits until alpha_web runs the image's digest, as labctl and
// docker on vm-1 say.
func (s *suite) waitRunsDigest(t *testing.T, u *user, digest string) {
	t.Helper()
	waitFor(t, 2*time.Minute, "alpha_web on "+digest, func() (bool, string) {
		got := s.labObj(t, u, "service", "get", "alpha_web").str("image_digest")
		return got == digest, got
	})
	image := strings.TrimSpace(s.vm(t, 1, "docker", "service", "inspect", "--format", "{{.Spec.TaskTemplate.ContainerSpec.Image}}", "alpha_web"))
	if !strings.HasSuffix(image, "@"+digest) {
		t.Fatalf("docker service inspect alpha_web: the image %s, not %s", image, digest)
	}
}

// areaWebhooks: a service's webhook, which a registry calls when an image is
// pushed, a refresh without it, a restart, and the webhook rotated and
// revoked.
func areaWebhooks(t *testing.T, s *suite) {
	maintainer := s.user(t, "maintainer")
	operator := s.user(t, "operator")

	url := strings.TrimSpace(s.lab(t, maintainer, "webhook", "create", "alpha_web"))
	prefix := masterURL + "/api/v1/projects/" + s.id(t, "project", "e2e") + "/services/alpha_web/webhook/"
	if !strings.HasPrefix(url, prefix) || len(url) == len(prefix) {
		t.Fatalf("webhook create printed %q, not the URL alone", url)
	}
	wh := s.labObj(t, maintainer, "webhook", "get", "alpha_web")
	if strings.Contains(fmt.Sprint(wh), strings.TrimPrefix(url, prefix)) {
		t.Fatal("webhook get shows the token")
	}
	list := s.labObj(t, maintainer, "webhook", "list").items()
	mustEqual(t, "webhook list", strings.Join(names(list, "service_name"), " "), "alpha_web")
	mustEqual(t, "the webhook's service in the cluster", list[0].str("in_cluster"), "true")

	// The registry calls the webhook once a new image has the tag.
	digest := s.pushWhoami(t, "2")
	s.st.Values["whoami digest 2"] = digest
	mustEqual(t, "the webhook's answer", s.trigger(t, url), "202")
	var refresh obj
	waitFor(t, 2*time.Minute, "the webhook's refresh deployment", func() (bool, string) {
		deps := s.labObj(t, maintainer, "deployment", "list", "alpha", "--action", "refresh").items()
		if len(deps) == 0 {
			return false, "none"
		}
		refresh = deps[0]
		return refresh.str("status") == "succeeded", refresh.str("status")
	})
	mustEqual(t, "the refresh's trigger", refresh.str("trigger"), "webhook")
	mustEqual(t, "the refresh's service", refresh.str("service_name"), "alpha_web")
	s.waitRunsDigest(t, maintainer, digest)
	wh = s.labObj(t, maintainer, "webhook", "get", "alpha_web")
	mustEqual(t, "the webhook's last outcome", wh.str("token.last_outcome.outcome"), "started")

	// The same, without the webhook.
	digest = s.pushWhoami(t, "3")
	s.st.Values["whoami digest 3"] = digest
	res := s.lab2(t, operator, 0, "service", "refresh", "alpha_web", "--follow")
	mustContain(t, "service refresh's output", res.stdout, "[mylab] refreshing the service alpha_web of the stack alpha")
	s.waitRunsDigest(t, operator, digest)
	s.restartService(t, operator)

	// The refusal: the operator deploys, and manages no webhooks.
	s.labRefused(t, operator, "permission_denied", "webhook", "create", "alpha_web")

	// Rotated, the old URL is refused; revoked, the new one too.
	next := strings.TrimSpace(s.lab(t, maintainer, "webhook", "rotate", "alpha_web"))
	if next == url || !strings.HasPrefix(next, prefix) {
		t.Fatalf("webhook rotate printed %q", next)
	}
	mustEqual(t, "the old URL", s.trigger(t, url), "404")
	mustEqual(t, "webhook revoke", s.lab(t, maintainer, "webhook", "revoke", "alpha_web"), "Webhook revoked.\n")
	mustEqual(t, "the revoked URL", s.trigger(t, next), "404")
	s.labRefused(t, maintainer, "webhook_not_found", "webhook", "revoke", "alpha_web")
}

// restartService: a restart of alpha_web (DEP-12), as the operator, who
// deploys: its tasks start again, new ones that started after it, as a
// deployment of the stack with the action restart, and nothing else of it
// changes, so the stack's preview says of alpha_web what it said before.
func (s *suite) restartService(t *testing.T, operator *user) {
	t.Helper()
	running := func() []obj {
		t.Helper()
		var out []obj
		for _, task := range s.labObj(t, operator, "service", "tasks", "alpha_web").items() {
			if task.str("desired_state") == "running" {
				out = append(out, task)
			}
		}
		return out
	}
	// alpha_web's part of the preview of alpha's deploy. Its exit says
	// whether anything of the stack differs from its file, which isn't this
	// step's: a refresh's update leaves the image's platform in the spec.
	preview := func() string {
		t.Helper()
		diff := s.run(t, call{user: operator, args: []string{"stack", "diff", "alpha"}, poll: true})
		var part []string
		for _, line := range strings.Split(diff.stdout, "\n") {
			switch {
			case strings.HasPrefix(line, "alpha_web:"):
				part = append(part, line)
			case len(part) > 0 && strings.HasPrefix(line, " "):
				part = append(part, line)
			case len(part) > 0:
				return strings.Join(part, "\n")
			}
		}
		if len(part) == 0 {
			t.Fatalf("stack diff alpha has no alpha_web:\n%s", diff.stdout)
		}
		return strings.Join(part, "\n")
	}
	previewed := preview()
	before := map[string]bool{}
	for _, task := range running() {
		before[task.str("id")] = true
	}
	res := s.lab2(t, operator, 0, "service", "restart", "alpha_web", "--follow")
	mustContain(t, "service restart's output", res.stdout, "[mylab] restarting the service alpha_web of the stack alpha",
		"alpha_web: restarted")
	restarts := s.labObj(t, operator, "deployment", "list", "alpha", "--action", "restart").items()
	if len(restarts) != 1 {
		t.Fatalf("deployment list alpha --action restart: %v", restarts)
	}
	r := restarts[0]
	mustEqual(t, "the restart's status", r.str("status"), "succeeded")
	mustEqual(t, "the restart's service", r.str("service_name"), "alpha_web")
	mustEqual(t, "the restart's trigger", r.str("trigger"), "cli")
	started, err := time.Parse(time.RFC3339Nano, r.str("started_at"))
	if err != nil {
		t.Fatalf("the restart's started_at %q: %v", r.str("started_at"), err)
	}
	tasks := running()
	if len(tasks) == 0 {
		t.Fatal("alpha_web runs no task after its restart")
	}
	for _, task := range tasks {
		created, err := time.Parse(time.RFC3339Nano, task.str("created_at"))
		if before[task.str("id")] || err != nil || created.Before(started) {
			t.Fatalf("alpha_web's task %s, created at %s, wasn't started by the restart, which started at %s",
				task.str("id"), task.str("created_at"), r.str("started_at"))
		}
	}
	s.labRefused(t, s.user(t, "viewer"), "permission_denied", "service", "restart", "alpha_web")
	mustEqual(t, "alpha_web in stack diff alpha, after the restart as before it", preview(), previewed)
}
