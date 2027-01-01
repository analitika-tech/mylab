package alerts_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/alerts"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/inventory"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// sentMail is an email that the notifications enqueued.
type sentMail struct {
	Kind              mail.Kind
	To, Subject, Text string
}

// outbox records what's enqueued in it.
type outbox struct {
	mu   sync.Mutex
	msgs []sentMail
	off  atomic.Bool
}

func (o *outbox) Configured() bool { return !o.off.Load() }

func (o *outbox) Enqueue(_ context.Context, _ *queries.Queries, m mail.Message) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.msgs = append(o.msgs, sentMail{Kind: m.Kind, To: m.To, Subject: m.Subject, Text: string(m.Text.Reveal())})
	return fmt.Sprintf("m%d", len(o.msgs)), nil
}

// take returns what was enqueued since the last take.
func (o *outbox) take() []sentMail {
	o.mu.Lock()
	defer o.mu.Unlock()
	msgs := o.msgs
	o.msgs = nil
	return msgs
}

func renderer(t *testing.T) *mail.Renderer {
	t.Helper()
	r, err := mail.NewRenderer("https://lab.example.com")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// notifyEnv is an env with a project p, named shop, which users a and b
// view.
type notifyEnv struct {
	*env
	p    projects.Project
	a, b users.User
}

func newNotifyEnv(t *testing.T) *notifyEnv {
	t.Helper()
	e := &notifyEnv{env: newEnv(t, 1)}
	owner := e.w.User(t)
	e.p = projects.Project{ID: e.w.Project(t, owner), ClusterType: projects.Swarm}
	e.a, e.b = e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.p.ID, e.a, rbac.ViewerRole)
	e.w.Bind(t, e.p.ID, e.b, rbac.ViewerRole)
	return e
}

// rule creates a notification rule of u's.
func (e *notifyEnv) rule(t *testing.T, u users.User, nn alerts.NewNotification) alerts.Notification {
	t.Helper()
	n, err := e.s.CreateNotification(testworld.As(e.ctx, u), nn)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// email is a rule that emails every change.
var email = alerts.NewNotification{Channel: alerts.ChannelEmail, OnFired: true, OnResolved: true}

// down fires service_down of shop_web: pending, then firing 3 min later.
func (e *notifyEnv) down() {
	e.s.ApplyWatch(e.ctx, e.p, swarmInventory(0, 1))
	e.advance(3 * time.Minute)
	e.s.ApplyWatch(e.ctx, e.p, swarmInventory(0, 1))
}

// up resolves service_down of shop_web.
func (e *notifyEnv) up() {
	e.s.ApplyWatch(e.ctx, e.p, swarmInventory(1, 1))
}

// send sends what's due.
func (e *notifyEnv) send(t *testing.T) {
	t.Helper()
	if err := e.s.SendNotifications(e.ctx); err != nil {
		t.Fatal(err)
	}
}

// mails waits out the emails' window, sends, and returns what went.
func (e *notifyEnv) mails(t *testing.T) []sentMail {
	t.Helper()
	e.advance(time.Minute)
	e.send(t)
	return e.mail.take()
}

func subjects(msgs []sentMail) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.To + " " + m.Subject
	}
	return out
}

// A rule emails its user an alert once it fires, after their window, and
// once it resolves; its pending state sends nothing, and a user without a
// rule gets nothing.
func TestNotificationEmail(t *testing.T) {
	e := newNotifyEnv(t)
	n := e.rule(t, e.a, alerts.NewNotification{Channel: alerts.ChannelEmail, MinSeverity: alerts.Critical,
		OnFired: true, OnResolved: true})
	e.s.ApplyWatch(e.ctx, e.p, swarmInventory(0, 1))
	check(t, "a pending alert's emails", subjects(e.mails(t)))
	e.advance(2 * time.Minute)
	e.s.ApplyWatch(e.ctx, e.p, swarmInventory(0, 1))
	// The window holds it for a minute.
	e.advance(59 * time.Second)
	e.send(t)
	check(t, "the emails within the window", subjects(e.mail.take()))
	e.advance(time.Second)
	e.send(t)
	msgs := e.mail.take()
	check(t, "the firing's emails", subjects(msgs), e.a.Email+" [myLab] Firing: Service shop_web: 0 of 1 tasks run")
	if m := msgs[0]; m.Kind != mail.KindAlert || !strings.Contains(m.Text, "Firing, critical, in the project ") ||
		!strings.Contains(m.Text, "Rule:     service_down") || !strings.Contains(m.Text, "Target:   service shop_web") ||
		!strings.Contains(m.Text, "Fired:    ") ||
		!strings.Contains(m.Text, n.ID) || !strings.Contains(m.Text, "https://lab.example.com/") {
		t.Errorf("the firing's email is %+v", m)
	}
	if got, err := e.s.GetNotification(testworld.As(e.ctx, e.a), n.ID); err != nil || got.LastSentAt.IsZero() {
		t.Errorf("the rule after its email: %+v, %v", got, err)
	}
	e.up()
	msgs = e.mails(t)
	check(t, "the resolution's emails", subjects(msgs), e.a.Email+" [myLab] Resolved: Service shop_web: 0 of 1 tasks run")
	if !strings.Contains(msgs[0].Text, "\nResolved: ") || !strings.Contains(msgs[0].Text, "\nAlert:    ") {
		t.Errorf("the resolution's email is %+v", msgs[0])
	}
}

// A rule sends only what it matches: its matchers, its minimum severity,
// and the changes of its on.
func TestNotificationMatches(t *testing.T) {
	e := newNotifyEnv(t)
	e.rule(t, e.a, alerts.NewNotification{Channel: alerts.ChannelEmail, Matchers: alerts.Matchers{Rule: alerts.RuleCPU},
		OnFired: true, OnResolved: true})
	e.rule(t, e.b, alerts.NewNotification{Channel: alerts.ChannelEmail, OnResolved: true})
	e.down()
	check(t, "the firing's emails", subjects(e.mails(t)))
	e.up()
	check(t, "the resolution's emails", subjects(e.mails(t)), e.b.Email+" [myLab] Resolved: Service shop_web: 0 of 1 tasks run")

	n := alerts.Notification{Matchers: alerts.Matchers{ProjectID: "p", TargetType: "server"}, MinSeverity: alerts.Critical}
	for _, c := range []struct {
		a    alerts.Alert
		want bool
	}{
		{alerts.Alert{ProjectID: "p", Severity: alerts.Critical, Target: alerts.Target{Type: "server"}}, true},
		{alerts.Alert{ProjectID: "p", Severity: alerts.Warning, Target: alerts.Target{Type: "server"}}, false},
		{alerts.Alert{ProjectID: "q", Severity: alerts.Critical, Target: alerts.Target{Type: "server"}}, false},
		{alerts.Alert{ProjectID: "p", Severity: alerts.Critical, Target: alerts.Target{Type: "service"}}, false},
	} {
		if got := n.Matches(c.a); got != c.want {
			t.Errorf("Matches(%+v) = %v, want %v", c.a, got, c.want)
		}
	}
}

// Two email rules of a user that match one change send one email.
func TestNotificationEmailOnce(t *testing.T) {
	e := newNotifyEnv(t)
	e.rule(t, e.a, email)
	e.rule(t, e.a, alerts.NewNotification{Channel: alerts.ChannelEmail, Matchers: alerts.Matchers{ProjectID: e.p.ID},
		OnFired: true})
	e.down()
	check(t, "the emails", subjects(e.mails(t)), e.a.Email+" [myLab] Firing: Service shop_web: 0 of 1 tasks run")
}

// A user's silence holds back their rules' messages: an alert that fires
// while it matches sends nothing, and sends its firing once the silence
// expires, while it still fires.
func TestNotificationSilenceExpires(t *testing.T) {
	e := newNotifyEnv(t)
	asA := testworld.As(e.ctx, e.a)
	e.rule(t, e.a, email)
	e.rule(t, e.b, email)
	_, err := e.s.CreateSilence(asA, alerts.NewSilence{Matchers: alerts.Matchers{Rule: alerts.RuleServiceDown},
		ExpiresAt: e.now.Add(10 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	e.down()
	check(t, "the firing's emails", subjects(e.mails(t)), e.b.Email+" [myLab] Firing: Service shop_web: 0 of 1 tasks run")
	e.advance(10 * time.Minute)
	if err := e.s.ExpireSilences(e.ctx); err != nil {
		t.Fatal(err)
	}
	check(t, "the emails once the silence expired", subjects(e.mails(t)),
		e.a.Email+" [myLab] Firing: Service shop_web: 0 of 1 tasks run")
	e.up()
	check(t, "the resolution's emails", subjects(e.mails(t)),
		e.a.Email+" [myLab] Resolved: Service shop_web: 0 of 1 tasks run",
		e.b.Email+" [myLab] Resolved: Service shop_web: 0 of 1 tasks run")
}

// A silence that a user deletes while its alert fires sends the firing that
// it held back, unless another of their silences still matches it.
func TestNotificationSilenceDeleted(t *testing.T) {
	e := newNotifyEnv(t)
	asA := testworld.As(e.ctx, e.a)
	e.rule(t, e.a, email)
	silence := func(m alerts.Matchers) alerts.Silence {
		sil, err := e.s.CreateSilence(asA, alerts.NewSilence{Matchers: m})
		if err != nil {
			t.Fatal(err)
		}
		return sil
	}
	one, two := silence(alerts.Matchers{Rule: alerts.RuleServiceDown}), silence(alerts.Matchers{ProjectID: e.p.ID})
	e.down()
	check(t, "the firing's emails", subjects(e.mails(t)))
	if err := e.s.DeleteSilence(asA, one.ID); err != nil {
		t.Fatal(err)
	}
	check(t, "the emails while a silence matches", subjects(e.mails(t)))
	if err := e.s.DeleteSilence(asA, two.ID); err != nil {
		t.Fatal(err)
	}
	check(t, "the emails once no silence matches", subjects(e.mails(t)),
		e.a.Email+" [myLab] Firing: Service shop_web: 0 of 1 tasks run")
}

// An alert whose firing a silence held back sends nothing when it
// resolves, nor once the silence ends after that; a silence until an alert
// resolves, which ends with it, holds back its resolution too.
func TestNotificationSilencedResolution(t *testing.T) {
	e := newNotifyEnv(t)
	asA := testworld.As(e.ctx, e.a)
	e.rule(t, e.a, email)
	sil, err := e.s.CreateSilence(asA, alerts.NewSilence{Matchers: alerts.Matchers{Rule: alerts.RuleServiceDown}})
	if err != nil {
		t.Fatal(err)
	}
	e.down()
	e.up()
	check(t, "a silenced alert's emails", subjects(e.mails(t)))
	if err := e.s.DeleteSilence(asA, sil.ID); err != nil {
		t.Fatal(err)
	}
	check(t, "the emails once the silence ended", subjects(e.mails(t)))

	e.down()
	alert := e.only(t, e.a)
	check(t, "the second firing's emails", subjects(e.mails(t)), e.a.Email+" [myLab] Firing: Service shop_web: 0 of 1 tasks run")
	if _, err := e.s.CreateSilence(asA, alerts.NewSilence{AlertID: alert.ID, UntilResolved: true}); err != nil {
		t.Fatal(err)
	}
	e.up()
	check(t, "the emails of a resolution until which a silence lasted", subjects(e.mails(t)))
}

// only returns the one firing alert that u lists.
func (e *notifyEnv) only(t *testing.T, u users.User) alerts.Alert {
	t.Helper()
	list, err := e.s.List(testworld.As(e.ctx, u), alerts.Filter{State: alerts.Firing}, "", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("%s's firing alerts are %+v, %v; want one", u.Email, list, err)
	}
	return list[0]
}

// servicesDown returns the project's inventory with n services, none of
// whose tasks run.
func servicesDown(n int) inventory.Inventory {
	inv := swarmInventory(1, 1)
	inv.Services.Items = nil
	for i := range n {
		id, name := fmt.Sprintf("svc-%02d", i), fmt.Sprintf("shop_web%02d", i)
		inv.Services.Items = append(inv.Services.Items, inventory.ClusterService{
			ServiceView: monitoring.ServiceView{Service: orchestrator.Service{ID: id, Name: name, Running: 0, Desired: 1}},
		})
		inv.Attention.Items = append(inv.Attention.Items, inventory.Item{Code: inventory.ServiceUnhealthy,
			Resource: &inventory.Resource{Type: "service", Named: inventory.Named{ID: id, Name: name}}})
	}
	return inv
}

// Up to 10 changes within a user's window go one email each; more go as one
// email that lists them.
func TestNotificationGrouped(t *testing.T) {
	for _, c := range []struct {
		services int
		want     []string
	}{
		{10, nil},
		{20, []string{"[myLab] 20 alerts changed: 20 firing"}},
	} {
		t.Run(fmt.Sprint(c.services), func(t *testing.T) {
			e := newNotifyEnv(t)
			e.rule(t, e.a, email)
			e.s.ApplyWatch(e.ctx, e.p, servicesDown(c.services))
			e.advance(3 * time.Minute)
			e.s.ApplyWatch(e.ctx, e.p, servicesDown(c.services))
			msgs := e.mails(t)
			if c.want == nil {
				if len(msgs) != c.services || msgs[0].Kind != mail.KindAlert {
					t.Errorf("%d changes sent %d emails: %v", c.services, len(msgs), subjects(msgs))
				}
				return
			}
			if len(msgs) != 1 || msgs[0].Subject != c.want[0] || msgs[0].Kind != mail.KindAlerts {
				t.Fatalf("%d changes sent %v", c.services, subjects(msgs))
			}
			for _, s := range []string{"20 alerts changed within a minute", "Firing    critical", "shop_web00", "shop_web19"} {
				if !strings.Contains(msgs[0].Text, s) {
					t.Errorf("the grouped email lacks %q:\n%s", s, msgs[0].Text)
				}
			}
		})
	}
}

// MYLAB_ALERTS_DURATION_SCALE scales the emails' window too.
func TestNotificationWindowScaled(t *testing.T) {
	e := &notifyEnv{env: newEnv(t, 0.1)}
	owner := e.w.User(t)
	e.p = projects.Project{ID: e.w.Project(t, owner), ClusterType: projects.Swarm}
	e.a = e.w.User(t)
	e.w.Bind(t, e.p.ID, e.a, rbac.ViewerRole)
	e.rule(t, e.a, email)
	e.s.ApplyWatch(e.ctx, e.p, swarmInventory(0, 1))
	e.advance(18 * time.Second)
	e.s.ApplyWatch(e.ctx, e.p, swarmInventory(0, 1))
	e.advance(6 * time.Second)
	e.send(t)
	check(t, "the emails after 6 s", subjects(e.mail.take()), e.a.Email+" [myLab] Firing: Service shop_web: 0 of 1 tasks run")
}

// A user who can't read a project's alerts gets none of them: a rule
// queues nothing of them, and what it queued before goes once its user
// lost access.
func TestNotificationAccess(t *testing.T) {
	e := newNotifyEnv(t)
	outsider := e.w.User(t)
	e.rule(t, outsider, email)
	e.rule(t, e.a, email)
	e.down()
	e.w.Unbind(t, e.p.ID, e.a, rbac.ViewerRole)
	check(t, "the emails", subjects(e.mails(t)))
	e.w.Bind(t, e.p.ID, e.a, rbac.ViewerRole)
	e.up()
	check(t, "the emails once back", subjects(e.mails(t)), e.a.Email+" [myLab] Resolved: Service shop_web: 0 of 1 tasks run")
}

// receiver is a test's webhook, which answers each POST with the next of
// its statuses, the last one again once it has used them all.
type receiver struct {
	srv      *httptest.Server
	mu       sync.Mutex
	statuses []int
	posts    int
	bodies   []map[string]any
}

func newReceiver(t *testing.T, statuses ...int) *receiver {
	t.Helper()
	r := &receiver{statuses: statuses}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		var body map[string]any
		b, _ := io.ReadAll(req.Body)
		if err := json.Unmarshal(b, &body); err != nil || req.Method != http.MethodPost ||
			req.Header.Get("Content-Type") != "application/json" || req.URL.Query().Get("token") != "t0k3n" {
			t.Errorf("the webhook got %s %s %q", req.Method, req.URL, b)
		}
		r.bodies = append(r.bodies, body)
		r.posts++
		status := r.statuses[min(r.posts, len(r.statuses))-1]
		if status == http.StatusFound {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

// take returns the bodies that it got since the last take.
func (r *receiver) take() []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.bodies
	r.bodies = nil
	return b
}

func (r *receiver) url() secret.Value { return secret.New([]byte(r.srv.URL + "/hook?token=t0k3n")) }

// A webhook gets a POST of {change, alert, text} for each change, at once;
// one that fails is retried as the outbox retries, and its last error is
// the rule's.
func TestNotificationWebhook(t *testing.T) {
	e := newNotifyEnv(t)
	alerts.AllowLoopback(e.s, nil)
	r := newReceiver(t, http.StatusInternalServerError, http.StatusNoContent)
	asA := testworld.As(e.ctx, e.a)
	n := e.rule(t, e.a, alerts.NewNotification{Channel: alerts.ChannelWebhook, WebhookURL: r.url(), OnFired: true})
	if n.WebhookHost != strings.TrimPrefix(r.srv.URL, "http://") {
		t.Errorf("the rule's host is %q", n.WebhookHost)
	}
	e.down()
	e.send(t)
	if b := r.take(); len(b) != 1 {
		t.Fatalf("the webhook got %v", b)
	}
	got, _ := e.s.GetNotification(asA, n.ID)
	if got.LastError != "HTTP 500" || got.LastErrorAt.IsZero() || !got.LastSentAt.IsZero() {
		t.Errorf("the rule after a failure: %+v", got)
	}
	e.advance(29 * time.Second)
	e.send(t)
	if b := r.take(); len(b) != 0 {
		t.Fatalf("the webhook got %v before its retry", b)
	}
	e.advance(time.Second)
	e.send(t)
	b := r.take()
	if len(b) != 1 {
		t.Fatalf("the webhook's retry got %v", b)
	}
	alert, _ := b[0]["alert"].(map[string]any)
	if b[0]["change"] != "firing" || alert["rule"] != "service_down" || alert["state"] != "firing" ||
		!strings.HasPrefix(fmt.Sprint(b[0]["text"]), "Firing, critical, in ") ||
		!strings.HasSuffix(fmt.Sprint(b[0]["text"]), ": Service shop_web: 0 of 1 tasks run") {
		t.Errorf("the webhook got %v", b[0])
	}
	if got, _ := e.s.GetNotification(asA, n.ID); got.LastSentAt.IsZero() || got.LastError != "HTTP 500" {
		t.Errorf("the rule after its retry: %+v", got)
	}
	e.up()
	e.send(t)
	if b := r.take(); len(b) != 0 {
		t.Errorf("a rule on fired sent the resolution: %v", b)
	}
}

// A webhook that keeps failing is given up on after the outbox's attempts.
func TestNotificationWebhookGivesUp(t *testing.T) {
	e := newNotifyEnv(t)
	alerts.AllowLoopback(e.s, nil)
	r := newReceiver(t, http.StatusServiceUnavailable)
	e.rule(t, e.a, alerts.NewNotification{Channel: alerts.ChannelWebhook, WebhookURL: r.url(), OnFired: true})
	e.down()
	posts := 0
	for range 2 * mail.MaxAttempts {
		e.send(t)
		posts += len(r.take())
		e.advance(time.Hour)
	}
	if posts != mail.MaxAttempts {
		t.Errorf("the webhook got %d POSTs, want %d", posts, mail.MaxAttempts)
	}
}

// A test sends an email into the outbox, or a webhook's POST at once,
// whose failure is the rule's last error; the webhooks connect to no
// loopback address, and follow no redirect.
func TestNotificationTest(t *testing.T) {
	e := newNotifyEnv(t)
	asA := testworld.As(e.ctx, e.a)
	n := e.rule(t, e.a, email)
	if r, err := e.s.TestNotification(asA, n.ID); err != nil || r.Status != alerts.TestQueued {
		t.Errorf("the email's test: %+v, %v", r, err)
	}
	if msgs := e.mail.take(); len(msgs) != 1 || msgs[0].Kind != mail.KindAlertTest || msgs[0].To != e.a.Email ||
		!strings.Contains(msgs[0].Text, n.ID) {
		t.Errorf("the test's email: %+v", msgs)
	}
	if _, err := e.s.TestNotification(testworld.As(e.ctx, e.b), n.ID); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("B's test of A's rule: %v, want a 404", err)
	}

	r := newReceiver(t, http.StatusOK, http.StatusFound)
	hook := e.rule(t, e.a, alerts.NewNotification{Channel: alerts.ChannelWebhook, WebhookURL: r.url(), OnFired: true})
	if res, err := e.s.TestNotification(asA, hook.ID); err != nil || res.Status != alerts.TestFailed ||
		!strings.Contains(res.Error, "doesn't connect to") {
		t.Errorf("a test of a loopback webhook: %+v, %v", res, err)
	}
	alerts.AllowLoopback(e.s, nil)
	if res, err := e.s.TestNotification(asA, hook.ID); err != nil || res.Status != alerts.TestSent {
		t.Errorf("the webhook's test: %+v, %v", res, err)
	}
	if b := r.take(); len(b) != 1 || b[0]["change"] != "test" || b[0]["alert"] != nil || !strings.Contains(fmt.Sprint(b[0]["text"]), hook.ID) {
		t.Errorf("the webhook's test sent %v", b)
	}
	if res, err := e.s.TestNotification(asA, hook.ID); err != nil || res.Status != alerts.TestFailed ||
		res.Error != "HTTP 302: the master follows no redirect" {
		t.Errorf("a redirect: %+v, %v", res, err)
	}
	if got, _ := e.s.GetNotification(asA, hook.ID); got.LastError != "HTTP 302: the master follows no redirect" {
		t.Errorf("the rule's last error is %q", got.LastError)
	}
}

// A rule's channel, URL, severity and changes are checked; its project must
// be one that its user may read; another user's is a 404; the webhook's URL
// is stored sealed, and shown by its host alone.
func TestNotificationCreate(t *testing.T) {
	e := newNotifyEnv(t)
	asA := testworld.As(e.ctx, e.a)
	url := func(s string) secret.Value { return secret.New([]byte(s)) }
	for name, nn := range map[string]alerts.NewNotification{
		"no channel":       {OnFired: true},
		"email with a URL": {Channel: alerts.ChannelEmail, WebhookURL: url("https://hooks.example.com/x"), OnFired: true},
		"webhook, no URL":  {Channel: alerts.ChannelWebhook, OnFired: true},
		"ftp":              {Channel: alerts.ChannelWebhook, WebhookURL: url("ftp://example.com/x"), OnFired: true},
		"no host":          {Channel: alerts.ChannelWebhook, WebhookURL: url("https:///x"), OnFired: true},
		"severity matcher": {Channel: alerts.ChannelEmail, Matchers: alerts.Matchers{Severity: alerts.Critical}, OnFired: true},
		"bad min severity": {Channel: alerts.ChannelEmail, MinSeverity: "info", OnFired: true},
		"nothing to send":  {Channel: alerts.ChannelEmail},
		"a URL too long":   {Channel: alerts.ChannelWebhook, WebhookURL: url("https://example.com/" + strings.Repeat("x", 2048)), OnFired: true},
	} {
		if _, err := e.s.CreateNotification(asA, nn); !apperr.Is(err, apperr.Validation) {
			t.Errorf("%s: %v, want a validation error", name, err)
		}
	}
	other := e.w.Project(t, e.w.User(t))
	if _, err := e.s.CreateNotification(asA, alerts.NewNotification{Channel: alerts.ChannelEmail,
		Matchers: alerts.Matchers{ProjectID: other}, OnFired: true}); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("a project that A doesn't see: %v, want a 404", err)
	}
	n, err := e.s.CreateNotification(asA, alerts.NewNotification{Channel: alerts.ChannelWebhook,
		WebhookURL: url("https://Hooks.Slack.com:8443/services/T0/B0/s3cr3t"), OnResolved: true})
	if err != nil {
		t.Fatal(err)
	}
	if n.WebhookHost != "hooks.slack.com:8443" || n.MinSeverity != alerts.Warning || n.OnFired || !n.OnResolved {
		t.Errorf("the rule is %+v", n)
	}
	row, err := e.w.DB.Read().GetAlertNotification(e.ctx, n.ID)
	if err != nil || strings.Contains(string(row.WebhookUrl), "s3cr3t") || len(row.WebhookUrl) == 0 {
		t.Errorf("the stored URL is %q, %v", row.WebhookUrl, err)
	}
	asB := testworld.As(e.ctx, e.b)
	if _, err := e.s.GetNotification(asB, n.ID); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("B's get of A's rule: %v", err)
	}
	if err := e.s.DeleteNotification(asB, n.ID); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("B's deletion of A's rule: %v", err)
	}
	if list, _ := e.s.ListNotifications(asB, "", 10); len(list) != 0 {
		t.Errorf("B lists %+v", list)
	}
	if list, _ := e.s.ListNotifications(asA, "", 10); len(list) != 1 {
		t.Errorf("A lists %+v", list)
	}
	if err := e.s.DeleteNotification(asA, n.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.GetNotification(asA, n.ID); !apperr.Is(err, apperr.NotFound) {
		t.Errorf("a deleted rule: %v", err)
	}
	for range alerts.MaxNotifications {
		e.rule(t, e.a, email)
	}
	if _, err := e.s.CreateNotification(asA, email); !apperr.Is(err, apperr.Conflict) {
		t.Errorf("a rule beyond the limit: %v", err)
	}
}

// Without email, a rule by email can't be made or tested. One from before
// stays, says why it sends nothing, and drops what it had queued, while a
// webhook's goes on. Once email is set up again, it sends again, but nothing
// of an alert that fired meanwhile.
func TestNotificationWithoutEmail(t *testing.T) {
	e := newNotifyEnv(t)
	asA := testworld.As(e.ctx, e.a)
	n := e.rule(t, e.a, email)
	alerts.AllowLoopback(e.s, nil)
	r := newReceiver(t, http.StatusNoContent)
	e.rule(t, e.a, alerts.NewNotification{Channel: alerts.ChannelWebhook, WebhookURL: r.url(), OnFired: true, OnResolved: true})
	e.down() // queued, and dropped with email
	e.mail.off.Store(true)
	check(t, "the emails that waited", subjects(e.mails(t)))

	_, err := e.s.CreateNotification(asA, email)
	if !errors.Is(err, mail.ErrNotConfigured) {
		t.Errorf("a rule by email = %v, want ErrNotConfigured", err)
	}
	_, err = e.s.TestNotification(asA, n.ID)
	if !errors.Is(err, mail.ErrNotConfigured) {
		t.Errorf("its test = %v, want ErrNotConfigured", err)
	}
	const why = "email isn't set up on this master"
	if got, err := e.s.GetNotification(asA, n.ID); err != nil || got.LastError != why || !got.LastErrorAt.IsZero() {
		t.Errorf("the rule without email: %+v, %v", got, err)
	}
	if list, err := e.s.ListNotifications(asA, "", 10); err != nil || len(list) != 2 || list[0].LastError != why || list[1].LastError != "" {
		t.Errorf("the rules without email: %+v, %v", list, err)
	}
	e.up()
	e.down()
	check(t, "the emails without email", subjects(e.mails(t)))
	if got := len(r.take()); got != 3 {
		t.Errorf("the webhook got %d changes, want 3", got)
	}

	e.mail.off.Store(false)
	if got, err := e.s.GetNotification(asA, n.ID); err != nil || got.LastError != "" {
		t.Errorf("the rule with email again: %+v, %v", got, err)
	}
	e.up()
	check(t, "the emails of an alert that fired without email", subjects(e.mails(t)))
	e.down()
	check(t, "the emails of the next", subjects(e.mails(t)), e.a.Email+" [myLab] Firing: Service shop_web: 0 of 1 tasks run")
}
