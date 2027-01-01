package alertsapi

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/alerts"
	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
)

// The paths of the caller's own notification rules (ALR-03).
const (
	MyNotificationsPath    = api.BasePath + "/me/alert-notifications"
	MyNotificationPath     = MyNotificationsPath + "/{notification_id}"
	MyNotificationTestPath = MyNotificationPath + "/test"
)

// The changes that a rule sends, as its on lists them.
const (
	OnFired    = "fired"
	OnResolved = "resolved"
)

// TestLimit limits the tests of each user's rules: each sends a message.
var TestLimit = ratelimit.Limit{Count: 10, Per: time.Minute}

// AlertNotification is a notification rule as the API shows it.
type AlertNotification struct {
	ID          string     `json:"id" doc:"The rule's ID."`
	Channel     string     `json:"channel" enum:"email,webhook" doc:"How it sends: email, to your address as it is when a message goes, or webhook, a POST to your URL."`
	WebhookHost *string    `json:"webhook_host" doc:"A webhook's host, with its port: all that's shown of its URL, which can hold a chat server's token. null for email."`
	Rule        *string    `json:"rule" doc:"The rule of the alerts that it sends, or null for any."`
	ProjectID   *string    `json:"project_id" doc:"The project of the alerts that it sends, or null for any that you may read."`
	TargetType  *string    `json:"target_type" doc:"The type of the targets of the alerts that it sends, or null for any."`
	TargetID    *string    `json:"target_id" doc:"The target of the alerts that it sends, by its ID, or null for any."`
	MinSeverity string     `json:"min_severity" enum:"warning,critical" doc:"The lowest severity of the alerts that it sends: warning sends every one, critical only the critical ones."`
	On          []string   `json:"on" nullable:"false" enum:"fired,resolved" doc:"What it sends: fired, an alert that fires, or whose severity goes up, and resolved, one that resolves."`
	LastSentAt  *time.Time `json:"last_sent_at" doc:"When a message last went: a webhook's POST that got a 2xx answer, an email into the outbox. null when none did."`
	LastError   *string    `json:"last_error" doc:"Why a webhook's POST last failed, in the master's words, never what the server answered, such as HTTP 404; null when none did. An email's failures are the outbox's: the audit log's mail.failed. But on a master without email, a rule by email sends nothing, and this says so."`
	LastErrorAt *time.Time `json:"last_error_at" doc:"When a webhook's POST last failed, or null."`
	CreatedAt   time.Time  `json:"created_at" doc:"When it was created."`
}

// NotificationOf returns n as the API shows it.
func NotificationOf(n alerts.Notification) AlertNotification {
	on := []string{}
	if n.OnFired {
		on = append(on, OnFired)
	}
	if n.OnResolved {
		on = append(on, OnResolved)
	}
	out := AlertNotification{
		ID: n.ID, Channel: n.Channel, WebhookHost: optionalString(n.WebhookHost), Rule: optionalString(n.Rule),
		ProjectID: optionalString(n.ProjectID), TargetType: optionalString(n.TargetType),
		TargetID: optionalString(n.TargetID), MinSeverity: string(n.MinSeverity), On: on,
		LastSentAt: optionalTime(n.LastSentAt), LastError: optionalString(n.LastError),
		LastErrorAt: optionalTime(n.LastErrorAt), CreatedAt: n.CreatedAt,
	}
	return out
}

// APIAlert returns a as the API shows it, for the webhooks' JSON.
func APIAlert(a alerts.Alert) any {
	return AlertOf(a)
}

type notificationBody struct {
	Channel    string     `json:"channel" enum:"email,webhook" doc:"How it sends: email, to your address as it is when a message goes, or webhook, a POST of JSON to webhook_url."`
	WebhookURL api.Secret `json:"webhook_url,omitempty" required:"false" maxLength:"2048" doc:"A webhook's URL, http:// or https://, such as a Slack or Mattermost incoming webhook's: it gets a POST of {\"change\", \"alert\", \"text\"} for each change. The master stores it encrypted, since it can hold a token, and shows only its host. It connects to no loopback, link-local, multicast or unspecified address, none of 0.0.0.0/8, and no cloud's metadata service, and follows no redirect."`
	Rule       string     `json:"rule,omitempty" enum:"worker_disconnected,node_down,cluster_unavailable,service_down,host_key_changed,disk,memory,cpu,volume_missing,container_restarting,run_failed,job_not_started,deployment_failed,custom_check,reminder_due" doc:"Sends the alerts of the rule."`
	ProjectID  string     `json:"project_id,omitempty" maxLength:"100" doc:"Sends the alerts of the project, whose alerts you may read."`
	TargetType string     `json:"target_type,omitempty" enum:"server,node,cluster,service,workload,worker,playbook_run,deployment,check,note,job" doc:"Sends the alerts about the targets of the type."`
	TargetID   string     `json:"target_id,omitempty" maxLength:"512" doc:"Sends the alerts about the target with the ID."`
	// Severity is refused, with a message that points at min_severity:
	// it's a silence's matcher, which a client may send by habit.
	MinSeverity string   `json:"min_severity,omitempty" enum:"warning,critical" doc:"The lowest severity of the alerts that it sends: warning, the default, sends every one, critical only the critical ones."`
	On          []string `json:"on,omitempty" enum:"fired,resolved" uniqueItems:"true" maxItems:"2" doc:"What it sends: fired, an alert that fires, or whose severity goes up, and resolved, one that resolves. Both by default."`
}

type createNotificationInput struct {
	Body notificationBody
}

type notificationOutput struct {
	Body AlertNotification
}

type listNotificationsInput struct {
	api.ListParams
}

type listNotificationsOutput struct {
	Body api.Page[AlertNotification]
}

type notificationIDInput struct {
	NotificationID string `path:"notification_id" doc:"The rule's ID."`
}

// AlertNotificationTest is how a test of a rule went.
type AlertNotificationTest struct {
	Status string  `json:"status" enum:"queued,sent,failed" doc:"queued: an email, in the outbox, which sends it within seconds; sent: a webhook's POST that got a 2xx answer; failed: a webhook's that didn't, as error says, which is the rule's last_error too."`
	Error  *string `json:"error" doc:"Why a webhook's POST failed, in the master's words, never what the server answered, such as HTTP 404; null otherwise."`
}

type testNotificationOutput struct {
	Body AlertNotificationTest
}

// RegisterNotifications registers on a the operations of the caller's own
// notification rules, which s serves, or nil, for the OpenAPI document.
func RegisterNotifications(a *api.API, s *alerts.Service) {
	const own = " Notification rules are your own: none by default, so that you see the alerts only on the home " +
		"page. A rule sends the alerts that you may read, unless one of your silences matches them; it needs no " +
		"permission, isn't audited, and goes with your account."
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-my-alert-notifications",
			Method:      http.MethodGet,
			Path:        MyNotificationsPath,
			Summary:     "List my alert notification rules",
			Description: "Lists your notification rules, in the order of their IDs, with a webhook's last error." + own,
			Tags:        []string{"Alerts"},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *listNotificationsInput) (*listNotificationsOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.ListNotifications(ctx, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]AlertNotification, len(list))
		for i, n := range list {
			items[i] = NotificationOf(n)
		}
		return &listNotificationsOutput{Body: api.NewPage(items, in.Limit, func(n AlertNotification) string { return n.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID:   "create-my-alert-notification",
			Method:        http.MethodPost,
			Path:          MyNotificationsPath,
			Summary:       "Tell me about alerts",
			DefaultStatus: http.StatusCreated,
			Description: "Creates a notification rule of yours, which sends the alerts that match each of its " +
				"matchers that's given, none needed, and its min_severity, when they fire, resolve, or both: by " +
				"email, to your address, or by a POST of JSON to webhook_url. A webhook gets one POST for each " +
				"change, {\"change\": \"firing\" | \"resolved\", \"alert\": …, \"text\": …}, whose alert is " +
				"as GET /api/v1/alerts/{alert_id} shows it, without its history, and whose text is a line that Slack's " +
				"and Mattermost's incoming webhooks show, retried as the email outbox retries: 30 s after a failure, then twice as long each time, " +
				"up to 30 min, 10 times at most. Your emails wait a minute from the first change: up to 10 " +
				"changes then go one email each, and more go as one email. An alert that fired while one of " +
				"your silences matched it is sent when the silence ends, if it still fires, and its resolution " +
				"isn't sent if it never was. A project that you may not read is a 404. You may have 100 rules. On a master " +
				"without email, a rule by email is a 409 email_not_configured, and those from before send nothing until " +
				"email is set up." + own,
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *createNotificationInput) (*notificationOutput, error) {
		b := in.Body
		nn := alerts.NewNotification{
			Channel: b.Channel, WebhookURL: b.WebhookURL.Value,
			Matchers:    alerts.Matchers{Rule: b.Rule, ProjectID: b.ProjectID, TargetType: b.TargetType, TargetID: b.TargetID},
			MinSeverity: alerts.Severity(b.MinSeverity),
			OnFired:     len(b.On) == 0 || slices.Contains(b.On, OnFired),
			OnResolved:  len(b.On) == 0 || slices.Contains(b.On, OnResolved),
		}
		n, err := s.CreateNotification(ctx, nn)
		if err != nil {
			return nil, err
		}
		return &notificationOutput{Body: NotificationOf(n)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-my-alert-notification",
			Method:      http.MethodGet,
			Path:        MyNotificationPath,
			Summary:     "Get one of my alert notification rules",
			Description: "Returns your notification rule, with a webhook's last error. Another user's is a 404 " +
				"alert_notification_not_found, as one that doesn't exist." + own,
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *notificationIDInput) (*notificationOutput, error) {
		n, err := s.GetNotification(ctx, in.NotificationID)
		if err != nil {
			return nil, err
		}
		return &notificationOutput{Body: NotificationOf(n)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-my-alert-notification",
			Method:      http.MethodDelete,
			Path:        MyNotificationPath,
			Summary:     "Delete one of my alert notification rules",
			Description: "Deletes your notification rule, with what it queued and hasn't sent yet. Another user's is a " +
				"404 alert_notification_not_found." + own,
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
	}, func(ctx context.Context, in *notificationIDInput) (*struct{}, error) {
		return nil, s.DeleteNotification(ctx, in.NotificationID)
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "test-my-alert-notification",
			Method:      http.MethodPost,
			Path:        MyNotificationTestPath,
			Summary:     "Test one of my alert notification rules",
			Description: "Sends a test message of your notification rule: an email to your address, through the " +
				"outbox, or a webhook's POST of {\"change\": \"test\", \"alert\": null, \"text\"}, at once, whose " +
				"failure becomes the rule's last_error too. Another user's is a 404 alert_notification_not_found. " +
				"You may test 10 times a minute. On a master without email, a rule by email is a 409 " +
				"email_not_configured.",
			Tags:   []string{"Alerts"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission:  api.Authenticated,
		SessionOnly: true,
		RateLimits:  []api.RateLimit{{Limit: TestLimit, By: api.PerPrincipal}},
	}, func(ctx context.Context, in *notificationIDInput) (*testNotificationOutput, error) {
		r, err := s.TestNotification(ctx, in.NotificationID)
		if err != nil {
			return nil, err
		}
		return &testNotificationOutput{Body: AlertNotificationTest{Status: r.Status, Error: optionalString(r.Error)}}, nil
	})
}
