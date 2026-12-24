package gitops

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
)

// The forges whose deliveries the webhook reads.
const (
	ForgeGitHub  = "github"
	ForgeGitLab  = "gitlab"
	ForgeGitea   = "gitea"
	ForgeForgejo = "forgejo"
	ForgeUnknown = "unknown"
)

// The outcomes of a delivery.
const (
	OutcomeAccepted = "accepted"
	OutcomeIgnored  = "ignored"
	OutcomeRejected = "rejected"
)

// The reasons of a delivery's outcome.
const (
	ReasonSyncRequested    = "sync_requested"
	ReasonPing             = "ping"
	ReasonNotAPush         = "not_a_push"
	ReasonOtherBranch      = "other_branch"
	ReasonMissingSignature = "missing_signature"
	ReasonBadSignature     = "bad_signature"
	ReasonRateLimited      = "rate_limited"
)

// The headers that the webhook reads, as each forge names them.
const (
	HeaderGitHubEvent     = "X-GitHub-Event"
	HeaderGitHubDelivery  = "X-GitHub-Delivery"
	HeaderHubSignature    = "X-Hub-Signature-256"
	HeaderGiteaEvent      = "X-Gitea-Event"
	HeaderGiteaDelivery   = "X-Gitea-Delivery"
	HeaderGiteaSignature  = "X-Gitea-Signature"
	HeaderForgejoEvent    = "X-Forgejo-Event"
	HeaderForgejoDelivery = "X-Forgejo-Delivery"
	HeaderForgejoSig      = "X-Forgejo-Signature"
	HeaderGitLabEvent     = "X-Gitlab-Event"
	HeaderGitLabToken     = "X-Gitlab-Token" //nolint:gosec // G101: a header's name, not a credential.
	HeaderGitLabUUID      = "X-Gitlab-Event-UUID"
)

// Delivery is a webhook's request: its headers, by the names above, and
// its body, as it came.
type Delivery struct {
	Headers     map[string]string
	ContentType string
	Body        []byte
}

// DeliveryResult is what the webhook did with a delivery.
type DeliveryResult struct {
	Outcome string
	Reason  string
	// Status is the HTTP status of the answer.
	Status int
}

// The errors of a delivery that's refused.
var (
	ErrMissingSignature = apperr.New(apperr.Unauthenticated, ReasonMissingSignature,
		"the delivery isn't signed: set the webhook's secret on the forge")
	ErrBadSignature = apperr.New(apperr.Unauthenticated, ReasonBadSignature,
		"the delivery's signature isn't the webhook secret's")
)

// forgeOf tells the forge from the delivery's headers. Forgejo and Gitea
// send GitHub's headers too, so theirs come first.
func forgeOf(h map[string]string) (forge, event, delivery string) {
	switch {
	case h[HeaderForgejoEvent] != "":
		return ForgeForgejo, h[HeaderForgejoEvent], h[HeaderForgejoDelivery]
	case h[HeaderGiteaEvent] != "":
		return ForgeGitea, h[HeaderGiteaEvent], h[HeaderGiteaDelivery]
	case h[HeaderGitLabEvent] != "":
		return ForgeGitLab, h[HeaderGitLabEvent], h[HeaderGitLabUUID]
	case h[HeaderGitHubEvent] != "":
		return ForgeGitHub, h[HeaderGitHubEvent], h[HeaderGitHubDelivery]
	}
	return ForgeUnknown, "", ""
}

// verify checks the delivery's signature with the secret, as its forge
// signs: GitLab sends the secret itself, and the others an HMAC-SHA256 of
// the body, in hexadecimal, GitHub's after "sha256=". It returns the reason
// of a refusal, or "".
func verify(forge string, h map[string]string, body, secret []byte) string {
	if forge == ForgeGitLab {
		tok := h[HeaderGitLabToken]
		switch {
		case tok == "":
			return ReasonMissingSignature
		case !hmac.Equal([]byte(tok), secret):
			return ReasonBadSignature
		}
		return ""
	}
	var names []string
	switch forge {
	case ForgeForgejo:
		names = []string{HeaderForgejoSig, HeaderGiteaSignature, HeaderHubSignature}
	case ForgeGitea:
		names = []string{HeaderGiteaSignature, HeaderHubSignature}
	default:
		names = []string{HeaderHubSignature}
	}
	var sig string
	for _, n := range names {
		if sig = h[n]; sig != "" {
			break
		}
	}
	if sig == "" {
		return ReasonMissingSignature
	}
	got, err := hex.DecodeString(strings.TrimPrefix(sig, "sha256="))
	if err != nil {
		return ReasonBadSignature
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return ReasonBadSignature
	}
	return ""
}

// isPush reports whether the event is a push of branches, and whether it's
// a ping.
func isPush(forge, event string) (push, ping bool) {
	switch forge {
	case ForgeGitLab:
		return event == "Push Hook", false
	case ForgeUnknown:
		return true, false
	}
	return event == "push", event == "ping"
}

// pushPayload is what a push's payload says, as every forge has it.
type pushPayload struct {
	Ref   string `json:"ref"`
	After string `json:"after"`
}

// parsePush reads a push's payload: JSON, or a form with the JSON in
// payload, as GitHub and Gitea may send it.
func parsePush(contentType string, body []byte) (pushPayload, bool) {
	if mt, _, _ := mime.ParseMediaType(contentType); mt == "application/x-www-form-urlencoded" {
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return pushPayload{}, false
		}
		body = []byte(form.Get("payload"))
	}
	var p pushPayload
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&p); err != nil || p.Ref == "" {
		return pushPayload{}, false
	}
	return p, true
}

// Receive handles a webhook's delivery to the repository: a push to its
// branch, signed with its secret, asks for a sync. Each delivery is
// recorded with what it got, but one to a repository that doesn't exist,
// which is 404 git_repository_not_found.
func (s *Service) Receive(ctx context.Context, id string, d Delivery) (DeliveryResult, error) {
	row, err := s.DB.Read().GetGitRepository(ctx, id)
	if err != nil {
		return DeliveryResult{}, repositoryErrors.Translate(err)
	}
	forge, event, delivery := forgeOf(d.Headers)
	rec := queries.CreateGitDeliveryParams{
		ID: ids.New(), RepositoryID: id, ReceivedAt: store.TimeToDB(s.now()), Forge: forge,
		Event: truncate(event, 64), Delivery: truncate(delivery, 128), Ip: request.FromContext(ctx).ClientIP.String(),
	}
	finish := func(res DeliveryResult) (DeliveryResult, error) {
		rec.Outcome, rec.Reason, rec.Status = res.Outcome, res.Reason, int64(res.Status)
		err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			if err := q.CreateGitDelivery(ctx, rec); err != nil {
				return err
			}
			if res.Outcome == OutcomeAccepted {
				if _, err := q.RequestGitSync(ctx, queries.RequestGitSyncParams{
					ID: id, Now: &rec.ReceivedAt, Trigger: ptr(TriggerWebhook),
				}); err != nil {
					return err
				}
			}
			return q.PruneGitDeliveries(ctx, queries.PruneGitDeliveriesParams{RepositoryID: id, Keep: deliveriesKept})
		})
		if err != nil {
			return DeliveryResult{}, fmt.Errorf("gitops: record a delivery to %s: %w", id, err)
		}
		if res.Outcome == OutcomeAccepted {
			s.syncer.wake()
		}
		return res, nil
	}

	if ok, retry := s.webhooks.Allow(id); !ok {
		if _, err := finish(DeliveryResult{Outcome: OutcomeRejected, Reason: ReasonRateLimited, Status: http.StatusTooManyRequests}); err != nil {
			return DeliveryResult{}, err
		}
		return DeliveryResult{}, ErrWebhookRateLimited.WithRetryAfter(retry)
	}
	secret, err := s.Keyring.Open(ctx, field(columnWebhookToken, id), row.WebhookSecret)
	if err != nil {
		return DeliveryResult{}, fmt.Errorf("gitops: open the webhook's secret of %s: %w", id, err)
	}
	reason := verify(forge, d.Headers, d.Body, secret.Reveal())
	secret.Wipe()
	if reason != "" {
		if _, err := finish(DeliveryResult{Outcome: OutcomeRejected, Reason: reason, Status: http.StatusUnauthorized}); err != nil {
			return DeliveryResult{}, err
		}
		if reason == ReasonMissingSignature {
			return DeliveryResult{}, ErrMissingSignature
		}
		return DeliveryResult{}, ErrBadSignature
	}
	push, ping := isPush(forge, event)
	switch {
	case ping:
		return finish(DeliveryResult{Outcome: OutcomeIgnored, Reason: ReasonPing, Status: http.StatusOK})
	case !push:
		return finish(DeliveryResult{Outcome: OutcomeIgnored, Reason: ReasonNotAPush, Status: http.StatusOK})
	}
	p, ok := parsePush(d.ContentType, d.Body)
	if !ok {
		return finish(DeliveryResult{Outcome: OutcomeIgnored, Reason: ReasonNotAPush, Status: http.StatusOK})
	}
	rec.Ref, rec.After = ptr(truncate(p.Ref, 255)), ptr(truncate(p.After, 64))
	if p.Ref != "refs/heads/"+row.Branch {
		return finish(DeliveryResult{Outcome: OutcomeIgnored, Reason: ReasonOtherBranch, Status: http.StatusOK})
	}
	return finish(DeliveryResult{Outcome: OutcomeAccepted, Reason: ReasonSyncRequested, Status: http.StatusAccepted})
}

// GitDelivery is a recorded delivery.
type GitDelivery struct {
	ID         string
	ReceivedAt time.Time
	Forge      string
	Event      string
	Delivery   string
	Ref        string
	After      string
	Outcome    string
	Reason     string
	Status     int
	IP         string
}

// Deliveries returns up to limit of the repository's deliveries, the most
// recent first, from the one before the ID before, or the most recent for
// "", under git_repositories.manage.
func (s *Service) Deliveries(ctx context.Context, id, before string, limit int) ([]GitDelivery, error) {
	if err := s.RBAC.CheckPlatform(ctx, rbac.GitRepositoriesManage); err != nil {
		return nil, err
	}
	if _, err := s.DB.Read().GetGitRepository(ctx, id); err != nil {
		return nil, repositoryErrors.Translate(err)
	}
	var b any
	if before != "" {
		b = before
	}
	rows, err := s.DB.Read().ListGitDeliveries(ctx, queries.ListGitDeliveriesParams{
		RepositoryID: id, BeforeID: b, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("gitops: list the deliveries of %s: %w", id, err)
	}
	out := make([]GitDelivery, len(rows))
	for i, r := range rows {
		out[i] = GitDelivery{
			ID: r.ID, ReceivedAt: store.TimeFromDB(r.ReceivedAt), Forge: r.Forge, Event: r.Event, Delivery: r.Delivery,
			Ref: deref(r.Ref), After: deref(r.After), Outcome: r.Outcome, Reason: r.Reason, Status: int(r.Status), IP: r.Ip,
		}
	}
	return out, nil
}
