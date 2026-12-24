// Package webhooks is the services' webhooks (DEP-07, DESIGN §6.1): a
// secret URL per service of a deployed stack, whose token, mlh_, is its
// only credential, and whose POST updates that one service to the image
// that its tag names now, as a refresh in the stack's deployments; and the
// same refresh, for a signed-in user or a PAT. A Kubernetes project's
// workloads have the same, a Deployment's, StatefulSet's or DaemonSet's
// that a resource deployed, whose refresh is the resource's deployment
// (K8S-09): a webhook's target is a service, by its name, or a workload,
// by its namespace, kind and name. A signed-in user, or a PAT, may also
// restart a target (DEP-12): its tasks, or its pods, start again, as a
// deployment of the same kind as a refresh, which no webhook makes.
//
// A token belongs to its service, by name, never by ID, which Swarm
// changes when the stack is deployed again, and not to its creator: it
// keeps working when the creator leaves. Only its hash is stored, and the
// URL is shown once, in the answer of its creation. The trigger looks it
// up by its hash, and answers the same 404 for a token that's unknown,
// revoked, rotated away, or another service's.
package webhooks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	k8syaml "sigs.k8s.io/yaml"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/deployments"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/internal/master/pats"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/ratelimit"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/platform/imageref"
	"github.com/analitika-tech/myLab/internal/platform/secret"
	"github.com/analitika-tech/myLab/protocol"
)

// TargetType is the target type of the audit events about webhook tokens.
const TargetType = "webhook_token"

// TokenLimit is how often a token may trigger: then 429.
var TokenLimit = ratelimit.Limit{Count: 30, Per: time.Minute}

// The labels of a stack's service, which docker stack deploy sets.
const (
	labelNamespace = "com.docker.stack.namespace"
	labelImage     = "com.docker.stack.image"
)

// The outcomes of a trigger: a refresh's, or ignored.
const (
	OutcomeStarted = deployments.OutcomeStarted
	OutcomeQueued  = deployments.OutcomeQueued
	OutcomeIgnored = "ignored"
)

// The reasons of an ignored trigger that are codes.
const (
	// ReasonPinned is a service whose image is pinned by digest.
	ReasonPinned = "pinned"
	// ReasonServiceNotFound is a service that has gone since the token
	// was created.
	ReasonServiceNotFound = "service_not_found"
	// ReasonWorkloadNotFound is a workload that has gone since the token
	// was created, or that no resource of the project deploys any more
	// (K8S-09).
	ReasonWorkloadNotFound = "workload_not_found"
	// ReasonTokenRevoked and ReasonTokenExpired are a webhook created or
	// last rotated with a personal access token that's revoked or expired
	// since: it triggers nothing more until a rotation with a session or
	// another active token takes it over (LATER-01).
	ReasonTokenRevoked = "personal_access_token_revoked"
	ReasonTokenExpired = "personal_access_token_expired"
)

// WorkloadKinds are the kinds of the workloads that a refresh takes, in
// lower case, as the paths name them, with the API server's names.
var WorkloadKinds = map[string]string{"deployment": "Deployment", "statefulset": "StatefulSet", "daemonset": "DaemonSet"}

// dnsLabel is a namespace's name, and dnsSubdomain a workload's.
var (
	dnsLabel     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	dnsSubdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
)

// Target is what a webhook refreshes: a Swarm service, by its name, or a
// Kubernetes workload, by its namespace, kind, in lower case, and name
// (K8S-09).
type Target struct {
	Service               string
	Namespace, Kind, Name string
}

// Workload reports whether the target is a workload's.
func (t Target) Workload() bool { return t.Service == "" }

// String names the target as the audit's and the logs' details do.
func (t Target) String() string {
	if t.Workload() {
		return t.Kind + " " + t.Namespace + "/" + t.Name
	}
	return t.Service
}

// valid reports whether the target's names are valid ones.
func (t Target) valid() bool {
	if !t.Workload() {
		return serviceName.MatchString(t.Service)
	}
	_, kind := WorkloadKinds[t.Kind]
	return kind && dnsLabel.MatchString(t.Namespace) && dnsSubdomain.MatchString(t.Name)
}

// details are the audit details of the target.
func (t Target) details() audit.Details {
	if t.Workload() {
		return audit.Details{"namespace": t.Namespace, "kind": t.Kind, "name": t.Name}
	}
	return audit.Details{"service_name": t.Service}
}

// serviceName is a Swarm service's name: 1 to 63 letters, digits, and _ .
// -, starting with a letter or a digit.
var serviceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)

var (
	// ErrWebhookNotFound is a token that isn't a token of this target in
	// this project: unknown, revoked, rotated away, or another service's.
	// It doesn't say whether the service exists.
	ErrWebhookNotFound = apperr.New(apperr.NotFound, "webhook_not_found", "no webhook of this target has this token")
	// ErrNoWebhook is a revoke of a target that has no webhook.
	ErrNoWebhook = apperr.New(apperr.NotFound, "webhook_not_found", "it has no webhook")
	// ErrWorkloadNotManaged is a workload that no resource of the project
	// deployed, by its label mylab.resource_id, such as a system's, which
	// a refresh never touches (K8S-09).
	ErrWorkloadNotManaged = apperr.New(apperr.Validation, "workload_not_managed",
		"no resource of the project deployed this workload: only a resource's Deployment, StatefulSet or DaemonSet "+
			"is refreshed")
	// ErrWorkloadNotFound is a workload that the cluster hasn't.
	ErrWorkloadNotFound = apperr.New(apperr.NotFound, "workload_not_found", "the cluster has no such workload")
	// ErrNothingToRestart is a restart of a service or a workload that
	// runs nothing to restart (DEP-12): one scaled to 0 replicas, or a
	// Swarm job, whose tasks run once. No deployment is created.
	ErrNothingToRestart = apperr.New(apperr.Conflict, "nothing_to_restart",
		"it runs nothing to restart: it has 0 replicas, or it's a job, whose tasks run once")
	// errRateLimited is a token that triggered too often.
	errRateLimited = apperr.New(apperr.RateLimited, "rate_limited",
		fmt.Sprintf("this webhook triggers at most %d times a minute", TokenLimit.Count))
)

// Deps are the services that the webhooks use.
type Deps struct {
	DB            *store.DB
	RBAC          *rbac.Service
	Projects      *projects.Service
	Stacks        StackNames
	Orchestrators *orchestrator.Orchestrators
	Deployments   *deployments.Service
	// Kubernetes and Resources find a Kubernetes project's workloads, and
	// the resources that deployed them (K8S-09).
	Kubernetes KubeReads
	Resources  ResourceNames
	Audit      *audit.Recorder
	// PublicURL is the master's external base URL (MYLAB_PUBLIC_URL),
	// which a webhook's URL starts with.
	PublicURL *url.URL
	Log       *slog.Logger
}

// StackNames is the internal access to the IDs of a project's stacks, by
// their names.
type StackNames interface {
	Names(ctx context.Context, projectID string) (map[string]string, error)
}

// KubeReads are the Kubernetes orchestrator's reads that find a workload
// (K8S-09): an object, from the API server, and a namespace's tree, from
// the worker's caches.
type KubeReads interface {
	KubeObject(ctx context.Context, projectID string, req protocol.KubeObjectRequest) (protocol.KubeObject, orchestrator.Target, error)
	KubeNamespaceTree(ctx context.Context, projectID, namespace string) (protocol.KubeNamespaceTree, orchestrator.Target, error)
}

// ResourceNames is the internal access to the names of a project's
// resources, by their IDs.
type ResourceNames interface {
	Names(ctx context.Context, projectID string) (map[string]string, error)
}

// Service is the webhooks' service.
type Service struct {
	Deps
	now      func() time.Time
	perToken *ratelimit.Limiter
}

// New returns the webhooks' service.
func New(d Deps) *Service {
	return &Service{Deps: d, now: time.Now, perToken: ratelimit.New(TokenLimit)}
}

// LastOutcome is how a token's last trigger went.
type LastOutcome struct {
	// Outcome is started, queued or ignored, and Reason why it was
	// ignored.
	Outcome, Reason string
}

// Token is a service's or a workload's webhook token, as its managers see
// it: never the token, or its URL.
type Token struct {
	ID string
	// Target is its service's, or its workload's (K8S-09).
	Target    Target
	CreatedBy string
	CreatedAt time.Time
	// LastUsedAt is zero, and LastOutcome nil, until a trigger uses it.
	LastUsedAt  time.Time
	LastOutcome *LastOutcome
}

func tokenOf(row queries.WebhookToken) Token {
	t := Token{ID: row.ID, CreatedBy: row.CreatedBy, CreatedAt: store.TimeFromDB(row.CreatedAt)}
	if row.ServiceName != nil {
		t.Target.Service = *row.ServiceName
	} else if row.WorkloadName != nil && row.Namespace != nil && row.WorkloadKind != nil {
		t.Target = Target{Namespace: *row.Namespace, Kind: *row.WorkloadKind, Name: *row.WorkloadName}
	}
	if row.LastUsedAt != nil {
		t.LastUsedAt = store.TimeFromDB(*row.LastUsedAt)
	}
	if row.LastOutcome != nil {
		t.LastOutcome = &LastOutcome{Outcome: *row.LastOutcome}
		if row.LastReason != nil {
			t.LastOutcome.Reason = *row.LastReason
		}
	}
	return t
}

// Get returns the project's webhook of the target, or nil without one,
// whether or not the target exists. The caller needs webhooks.manage.
func (s *Service) Get(ctx context.Context, projectID string, t Target) (*Token, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.WebhooksManage, projectID); err != nil {
		return nil, err
	}
	if !t.valid() {
		return nil, nil
	}
	row, err := s.find(ctx, s.DB.Read(), projectID, t)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	tok := tokenOf(row)
	return &tok, nil
}

// find returns the project's token of the target.
func (s *Service) find(ctx context.Context, q *queries.Queries, projectID string, t Target) (queries.WebhookToken, error) {
	if t.Workload() {
		return q.GetWorkloadWebhookToken(ctx, queries.GetWorkloadWebhookTokenParams{ProjectID: projectID,
			Namespace: &t.Namespace, WorkloadKind: &t.Kind, WorkloadName: &t.Name})
	}
	return q.GetWebhookToken(ctx, queries.GetWebhookTokenParams{ProjectID: projectID, ServiceName: &t.Service})
}

// remove deletes the project's token of the target, and returns it.
func remove(ctx context.Context, q *queries.Queries, projectID string, t Target) (queries.WebhookToken, error) {
	if t.Workload() {
		return q.DeleteWorkloadWebhookToken(ctx, queries.DeleteWorkloadWebhookTokenParams{ProjectID: projectID,
			Namespace: &t.Namespace, WorkloadKind: &t.Kind, WorkloadName: &t.Name})
	}
	return q.DeleteWebhookToken(ctx, queries.DeleteWebhookTokenParams{ProjectID: projectID, ServiceName: &t.Service})
}

// Listed is a webhook of the project's list, with its target as the
// cluster has it now.
type Listed struct {
	Token
	// ServiceID is a service's ID, while the cluster has a service of the
	// name; InCluster is whether the cluster has the target, nil when it
	// couldn't be asked.
	ServiceID string
	InCluster *bool
}

// List returns the project's webhooks, by service name, each with whether
// its service is in the cluster now, which a token whose service has gone
// stays listed with, until it's revoked. When the cluster can't be asked,
// InCluster is nil. The caller needs webhooks.manage.
func (s *Service) List(ctx context.Context, projectID string) ([]Listed, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.WebhooksManage, projectID); err != nil {
		return nil, err
	}
	rows, err := s.DB.Read().ListWebhookTokens(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]Listed, len(rows))
	services, namespaces := false, map[string]map[string]bool{}
	for i, r := range rows {
		out[i] = Listed{Token: tokenOf(r)}
		if t := out[i].Target; t.Workload() {
			namespaces[t.Namespace] = nil
		} else {
			services = true
		}
	}
	if services {
		ids, err := s.serviceIDs(ctx, projectID)
		if err != nil {
			s.Log.Info("the webhooks are listed without their services' status", "project_id", projectID, "error", err.Error())
		}
		for i := range out {
			if t := out[i].Target; err == nil && !t.Workload() {
				id, ok := ids[t.Service]
				out[i].ServiceID, out[i].InCluster = id, &ok
			}
		}
	}
	// A workload's status, from each namespace's tree, which the worker's
	// caches answer.
	for ns := range namespaces {
		workloads, err := s.workloads(ctx, projectID, ns)
		if err != nil {
			s.Log.Info("the webhooks are listed without their workloads' status", "project_id", projectID,
				"namespace", ns, "error", err.Error())
			continue
		}
		namespaces[ns] = workloads
	}
	for i := range out {
		if t := out[i].Target; t.Workload() && namespaces[t.Namespace] != nil {
			out[i].InCluster = new(namespaces[t.Namespace][t.Kind+"/"+t.Name])
		}
	}
	return out, nil
}

// workloads returns the namespace's workloads that a refresh takes, as
// kind/name, from its tree.
func (s *Service) workloads(ctx context.Context, projectID, namespace string) (map[string]bool, error) {
	if s.Kubernetes == nil {
		return nil, orchestrator.ErrKubernetesUnsupported
	}
	tree, _, err := s.Kubernetes.KubeNamespaceTree(ctx, projectID, namespace)
	if isNotFound(err) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, w := range tree.Workloads {
		out[strings.ToLower(w.Kind)+"/"+w.Name] = true
	}
	return out, nil
}

// isNotFound reports whether a Kubernetes read's error is a 404.
func isNotFound(err error) bool {
	ae, ok := errors.AsType[*apperr.Error](err)
	return ok && ae.Kind == apperr.NotFound
}

// serviceIDs returns the IDs of the cluster's services, by name.
func (s *Service) serviceIDs(ctx context.Context, projectID string) (map[string]string, error) {
	orc, err := s.orchestrator(ctx, projectID)
	if err != nil {
		return nil, err
	}
	l, err := orc.Services(ctx, projectID, "")
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(l.Items))
	for _, svc := range l.Items {
		out[svc.Name] = svc.ID
	}
	return out, nil
}

func (s *Service) orchestrator(ctx context.Context, projectID string) (orchestrator.Orchestrator, error) {
	ct, err := s.Projects.ClusterType(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return s.Orchestrators.For(ct)
}

// target is a service that a refresh may update: in the cluster now, and
// of a stack of the project, by its namespace label.
type target struct {
	id, name, stackID, stackName, image string
	// mode is the service's mode, such as replicated, and desired its
	// desired tasks, which a restart checks (DEP-12).
	mode    string
	desired uint64
}

// resolve returns the project's service with the exact name: Docker's
// name filter matches prefixes too, so the list is searched for it. A
// service that the cluster doesn't have, or that isn't of a stack of the
// project, is orchestrator.ErrServiceNotFound.
func (s *Service) resolve(ctx context.Context, projectID, name string) (target, error) {
	if !serviceName.MatchString(name) {
		return target{}, orchestrator.ErrServiceNotFound
	}
	orc, err := s.orchestrator(ctx, projectID)
	if err != nil {
		return target{}, err
	}
	l, err := orc.Services(ctx, projectID, "")
	if err != nil {
		return target{}, err
	}
	i := slices.IndexFunc(l.Items, func(svc orchestrator.Service) bool { return svc.Name == name })
	if i < 0 {
		return target{}, orchestrator.ErrServiceNotFound
	}
	d, err := orc.Service(ctx, projectID, l.Items[i].ID)
	if err != nil {
		return target{}, err
	}
	t := target{id: d.ID, name: name, stackName: d.Labels[labelNamespace], image: d.Labels[labelImage], mode: d.Mode,
		desired: d.Desired}
	names, err := s.Stacks.Names(ctx, projectID)
	if err != nil {
		return target{}, err
	}
	var ok bool
	if t.stackID, ok = names[t.stackName]; !ok || t.stackName == "" || t.image == "" {
		return target{}, orchestrator.ErrServiceNotFound
	}
	return t, nil
}

// workload is a workload that a refresh may update: in the cluster now,
// deployed by a resource of the project, with its images.
type workload struct {
	resourceID, resourceName string
	images                   []string
	// replicas is a Deployment's or a StatefulSet's spec.replicas, 1 when
	// it sets none, and nil for a DaemonSet, which a restart checks
	// (DEP-12).
	replicas *int64
}

// resolveWorkload returns the project's workload, as the API server has it
// now: one that the cluster hasn't is ErrWorkloadNotFound, and one that no
// resource of the project deployed, by its label mylab.resource_id,
// ErrWorkloadNotManaged (K8S-09).
func (s *Service) resolveWorkload(ctx context.Context, projectID string, t Target) (workload, error) {
	if !t.valid() {
		return workload{}, ErrWorkloadNotFound
	}
	if s.Kubernetes == nil {
		return workload{}, orchestrator.ErrKubernetesUnsupported
	}
	obj, _, err := s.Kubernetes.KubeObject(ctx, projectID, protocol.KubeObjectRequest{Group: "apps",
		Kind: WorkloadKinds[t.Kind], Namespace: t.Namespace, Name: t.Name})
	if isNotFound(err) {
		return workload{}, ErrWorkloadNotFound
	}
	if err != nil {
		return workload{}, err
	}
	var o struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
		Spec struct {
			Replicas *int64 `json:"replicas"`
			Template struct {
				Spec struct {
					InitContainers []struct {
						Image string `json:"image"`
					} `json:"initContainers"`
					Containers []struct {
						Image string `json:"image"`
					} `json:"containers"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := k8syaml.Unmarshal([]byte(obj.YAML), &o); err != nil {
		return workload{}, fmt.Errorf("webhooks: the workload %s: %w", t, err)
	}
	w := workload{resourceID: o.Metadata.Labels[protocol.LabelResourceID]}
	if t.Kind != "daemonset" {
		w.replicas = new(int64(1))
		if o.Spec.Replicas != nil {
			w.replicas = o.Spec.Replicas
		}
	}
	names, err := s.Resources.Names(ctx, projectID)
	if err != nil {
		return workload{}, err
	}
	var ok bool
	if w.resourceName, ok = names[w.resourceID]; !ok || w.resourceID == "" {
		return workload{}, ErrWorkloadNotManaged
	}
	for _, c := range o.Spec.Template.Spec.InitContainers {
		w.images = append(w.images, c.Image)
	}
	for _, c := range o.Spec.Template.Spec.Containers {
		w.images = append(w.images, c.Image)
	}
	return w, nil
}

// check resolves the target as Create and Refresh need it: a service of a
// stack of the project, or a workload of one of its resources.
func (s *Service) check(ctx context.Context, projectID string, t Target) error {
	if t.Workload() {
		_, err := s.resolveWorkload(ctx, projectID, t)
		return err
	}
	_, err := s.resolve(ctx, projectID, t.Service)
	return err
}

// Created is a new webhook: its token, and its URL, which holds the token,
// and is shown this once.
type Created struct {
	Token
	URL secret.Value
	// Rotated says that it replaced the service's previous token, whose URL
	// stopped working at once.
	Rotated bool
}

// URLPath is the path of the target's webhook's trigger, after the
// project's: services/<name>/webhook, or
// cluster/namespaces/<namespace>/workloads/<kind>/<name>/webhook.
func (t Target) urlPath() []string {
	if t.Workload() {
		return []string{"cluster", "namespaces", t.Namespace, "workloads", t.Kind, t.Name, "webhook"}
	}
	return []string{"services", t.Service, "webhook"}
}

// Create creates the project's webhook of the target, or rotates it: a
// new token replaces the previous one, whose URL stops working at once.
// The caller needs webhooks.manage, and deployments.create, so that no one
// hands out a trigger they couldn't use themselves. A service must be in
// the cluster now, of a stack of the project: else a 404
// service_not_found; a workload, a resource's (K8S-09): else a 404
// workload_not_found, or a 422 workload_not_managed. It records
// webhook_token.created or webhook_token.rotated, with the target, never
// the token.
func (s *Service) Create(ctx context.Context, projectID string, t Target) (Created, error) {
	for _, p := range []rbac.Permission{rbac.WebhooksManage, rbac.DeploymentsCreate} {
		if err := s.RBAC.CheckProject(ctx, p, projectID); err != nil {
			return Created{}, err
		}
	}
	if err := s.check(ctx, projectID, t); err != nil {
		return Created{}, err
	}
	tok, hash := token.New(token.Webhook)
	u := s.PublicURL.JoinPath(append(append([]string{"api", "v1", "projects", projectID}, t.urlPath()...),
		string(tok.Reveal()))...)
	tok.Wipe()
	out := Created{URL: secret.FromString(u.String())}
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		old, err := remove(ctx, q, projectID, t)
		switch {
		case err == nil:
			out.Rotated = true
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		params := queries.CreateWebhookTokenParams{ID: ids.New(), ProjectID: projectID, TokenHash: hash,
			CreatedAt: store.TimeToDB(s.now()), CreatedBy: request.FromContext(ctx).Principal.ID, PatID: pats.IDOf(ctx)}
		if t.Workload() {
			params.Namespace, params.WorkloadKind, params.WorkloadName = &t.Namespace, &t.Kind, &t.Name
		} else {
			params.ServiceName = &t.Service
		}
		row, err := q.CreateWebhookToken(ctx, params)
		if err != nil {
			return err
		}
		out.Token = tokenOf(row)
		action, details := audit.WebhookTokenCreated, t.details()
		if out.Rotated {
			action, details["previous_token_id"] = audit.WebhookTokenRotated, old.ID
			// The notes that reference the webhook follow it to its new
			// token (NOTE-01, decided with the user on 2026-12-16).
			err := q.MoveNoteRefs(ctx, queries.MoveNoteRefsParams{RefType: TargetType, OldID: old.ID, NewID: row.ID})
			if err != nil {
				return err
			}
		}
		return s.Audit.Record(ctx, q, audit.Event{Action: action, ProjectID: projectID, TargetType: TargetType,
			TargetID: row.ID, Details: details})
	})
	if err != nil {
		out.URL.Wipe()
		return Created{}, fmt.Errorf("webhooks: create the webhook of %s: %w", t, err)
	}
	return out, nil
}

// Revoke revokes the project's webhook of the target: its URL stops
// working at once. One that the target doesn't have is a 404
// webhook_not_found. It records webhook_token.revoked. The caller needs
// webhooks.manage.
func (s *Service) Revoke(ctx context.Context, projectID string, t Target) error {
	if err := s.RBAC.CheckProject(ctx, rbac.WebhooksManage, projectID); err != nil {
		return err
	}
	if !t.valid() {
		return ErrNoWebhook
	}
	return s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := remove(ctx, q, projectID, t)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoWebhook
		}
		if err != nil {
			return err
		}
		return s.Audit.Record(ctx, q, audit.Event{Action: audit.WebhookTokenRevoked, ProjectID: projectID,
			TargetType: TargetType, TargetID: row.ID, Details: t.details()})
	})
}

// Refresh refreshes the project's target with the caller's own
// credential, as a webhook does, without a body to filter, with the
// trigger api or cli: deployments.Refresh's outcome, or RefreshWorkload's
// for a workload (K8S-09). The caller needs deployments.create. A service
// that the cluster doesn't have, or that isn't of a stack of the project,
// is a 404 service_not_found; a workload, as Create says.
func (s *Service) Refresh(ctx context.Context, projectID string, t Target, trigger string) (deployments.RefreshResult, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsCreate, projectID); err != nil {
		return deployments.RefreshResult{}, err
	}
	if t.Workload() {
		w, err := s.resolveWorkload(ctx, projectID, t)
		if err != nil {
			return deployments.RefreshResult{}, err
		}
		return s.Deployments.RefreshWorkload(ctx, projectID, workloadRefresh(t, w, trigger, ""))
	}
	st, err := s.resolve(ctx, projectID, t.Service)
	if err != nil {
		return deployments.RefreshResult{}, err
	}
	return s.Deployments.Refresh(ctx, projectID, deployments.Refresh{
		StackID: st.stackID, StackName: st.stackName, Service: st.name, ServiceID: st.id, Image: st.image, Trigger: trigger,
	})
}

// Restart restarts the project's target with the caller's own credential,
// with the trigger api or cli (DEP-12): deployments.Restart's outcome, or
// RestartWorkload's for a workload, queued as a refresh is. The caller
// needs deployments.create. The target must exist, as Refresh says, and
// run something to restart: a service with 0 replicas, or a job, and a
// Deployment or StatefulSet with 0 replicas are a 409 nothing_to_restart,
// before any deployment is created. A global service, and a DaemonSet,
// restart on each of their nodes.
func (s *Service) Restart(ctx context.Context, projectID string, t Target, trigger string) (deployments.RefreshResult, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsCreate, projectID); err != nil {
		return deployments.RefreshResult{}, err
	}
	if t.Workload() {
		w, err := s.resolveWorkload(ctx, projectID, t)
		if err != nil {
			return deployments.RefreshResult{}, err
		}
		if w.replicas != nil && *w.replicas == 0 {
			return deployments.RefreshResult{}, ErrNothingToRestart.WithDetails(apperr.Detail{Location: "workload",
				Message: fmt.Sprintf("the %s has 0 replicas: scale it up instead", t)})
		}
		return s.Deployments.RestartWorkload(ctx, projectID, workloadRefresh(t, w, trigger, ""))
	}
	st, err := s.resolve(ctx, projectID, t.Service)
	if err != nil {
		return deployments.RefreshResult{}, err
	}
	switch {
	case st.mode == "replicated" && st.desired == 0:
		return deployments.RefreshResult{}, ErrNothingToRestart.WithDetails(apperr.Detail{Location: "service_name",
			Message: fmt.Sprintf("the service %s has 0 replicas: scale it up instead", st.name)})
	case strings.HasSuffix(st.mode, "-job"):
		return deployments.RefreshResult{}, ErrNothingToRestart.WithDetails(apperr.Detail{Location: "service_name",
			Message: fmt.Sprintf("the service %s is a job, whose tasks run once", st.name)})
	}
	return s.Deployments.Restart(ctx, projectID, deployments.Refresh{
		StackID: st.stackID, StackName: st.stackName, Service: st.name, ServiceID: st.id, Trigger: trigger,
	})
}

// workloadRefresh is a workload's refresh, of its resource.
func workloadRefresh(t Target, w workload, trigger, tokenID string) deployments.WorkloadRefresh {
	return deployments.WorkloadRefresh{ResourceID: w.resourceID, ResourceName: w.resourceName, Namespace: t.Namespace,
		Kind: t.Kind, Name: t.Name, Images: w.images, Trigger: trigger, TokenID: tokenID}
}

// Trigger is a trigger's request: its token, from its URL, and its body,
// with the headers that tell what it is.
type Trigger struct {
	Token secret.Value
	// GitHubEvent is GitHub's X-GitHub-Event header, and ContentType the
	// body's.
	GitHubEvent, ContentType string
	Body                     []byte
}

// TriggerResult is how a trigger went: its outcome, why it was ignored,
// and a started refresh's deployment.
type TriggerResult struct {
	Outcome, Reason string
	DeploymentID    string
}

// Trigger serves a webhook's POST: the token must be the target's, in the
// project, else a 404 webhook_not_found, which doesn't say whether the
// target exists; a token triggers TokenLimit times a minute at most. The
// body only decides whether to refresh: a push of a known registry that
// names another image, Harbor's other events, GitHub's ping and a
// version without a tag are ignored; any other body refreshes. A target
// that has gone, or whose images are pinned by digest, is ignored too, and
// a push of another image than the target's, one of a workload's.
// Otherwise the target is refreshed, by system, as deployments.Refresh, or
// RefreshWorkload, says. The token's last use is recorded; an ignored
// trigger isn't audited.
func (s *Service) Trigger(ctx context.Context, projectID string, t Target, tr Trigger) (TriggerResult, error) {
	defer tr.Token.Wipe()
	if !token.Webhook.Valid(tr.Token.Reveal()) || !t.valid() {
		return TriggerResult{}, ErrWebhookNotFound
	}
	var (
		row queries.WebhookToken
		err error
	)
	hash := token.Hash(tr.Token.Reveal())
	if t.Workload() {
		row, err = s.DB.Read().FindWorkloadWebhookToken(ctx, queries.FindWorkloadWebhookTokenParams{
			TokenHash: hash, ProjectID: projectID, Namespace: &t.Namespace, WorkloadKind: &t.Kind, WorkloadName: &t.Name,
		})
	} else {
		row, err = s.DB.Read().FindWebhookToken(ctx, queries.FindWebhookTokenParams{
			TokenHash: hash, ProjectID: projectID, ServiceName: &t.Service,
		})
	}
	if errors.Is(err, sql.ErrNoRows) {
		return TriggerResult{}, ErrWebhookNotFound
	}
	if err != nil {
		return TriggerResult{}, err
	}
	if ok, retry := s.perToken.Allow(row.ID); !ok {
		return TriggerResult{}, errRateLimited.WithRetryAfter(retry)
	}
	if row.PatID != nil {
		ended, err := pats.Ended(ctx, s.DB.Read(), *row.PatID, s.now())
		if err != nil {
			return TriggerResult{}, err
		}
		if ended != "" {
			res := TriggerResult{Outcome: OutcomeIgnored, Reason: ReasonTokenRevoked}
			if ended == pats.EndedExpired {
				res.Reason = ReasonTokenExpired
			}
			s.used(ctx, projectID, row.ID, res)
			return res, nil
		}
	}
	trigger := s.trigger
	if t.Workload() {
		trigger = s.triggerWorkload
	}
	res, err := trigger(ctx, projectID, t, row.ID, tr)
	if err != nil {
		return TriggerResult{}, err
	}
	s.used(ctx, projectID, row.ID, res)
	return res, nil
}

// triggerWorkload decides what a workload's trigger does, and refreshes it
// when it should (K8S-09).
func (s *Service) triggerWorkload(ctx context.Context, projectID string, t Target, tokenID string, tr Trigger) (TriggerResult, error) {
	ev := parseEvent(tr.GitHubEvent, tr.ContentType, tr.Body)
	if ev.ignore != "" {
		return TriggerResult{Outcome: OutcomeIgnored, Reason: ev.ignore}, nil
	}
	w, err := s.resolveWorkload(ctx, projectID, t)
	if errors.Is(err, ErrWorkloadNotFound) || errors.Is(err, ErrWorkloadNotManaged) {
		return TriggerResult{Outcome: OutcomeIgnored, Reason: ReasonWorkloadNotFound}, nil
	}
	if err != nil {
		return TriggerResult{}, err
	}
	if !slices.ContainsFunc(w.images, refreshable) {
		return TriggerResult{Outcome: OutcomeIgnored, Reason: ReasonPinned}, nil
	}
	if ev.source != "" && !slices.ContainsFunc(w.images, func(i string) bool { return names(ev.images, stripDigest(i)) }) {
		pushed := "no image"
		if len(ev.images) > 0 {
			pushed = ev.images[0]
		}
		return TriggerResult{Outcome: OutcomeIgnored, Reason: fmt.Sprintf("%s pushed %s, and the workload's images are %s",
			ev.source, pushed, strings.Join(w.images, ", "))}, nil
	}
	r, err := s.Deployments.RefreshWorkload(ctx, projectID, workloadRefresh(t, w, deployments.TriggerWebhook, tokenID))
	if err != nil {
		return TriggerResult{}, err
	}
	return TriggerResult{Outcome: r.Outcome, DeploymentID: r.Deployment.ID}, nil
}

// refreshable reports whether a refresh resolves the image: it has a tag,
// or none, which means latest, and isn't pinned by its digest alone, as
// image@sha256:… is; a refreshed image, image:tag@sha256:…, has its tag
// still.
func refreshable(image string) bool {
	if !imageref.Pinned(image) {
		return true
	}
	name := stripDigest(image)
	return strings.Contains(name[strings.LastIndexByte(name, '/')+1:], ":")
}

// stripDigest returns the image without its digest: a refreshed one's tag.
func stripDigest(image string) string {
	i, _ := imageref.Split(image)
	return i
}

// trigger decides what the trigger does, and refreshes the service when
// it should.
func (s *Service) trigger(ctx context.Context, projectID string, target Target, tokenID string, tr Trigger) (TriggerResult, error) {
	ev := parseEvent(tr.GitHubEvent, tr.ContentType, tr.Body)
	if ev.ignore != "" {
		return TriggerResult{Outcome: OutcomeIgnored, Reason: ev.ignore}, nil
	}
	t, err := s.resolve(ctx, projectID, target.Service)
	if errors.Is(err, orchestrator.ErrServiceNotFound) {
		return TriggerResult{Outcome: OutcomeIgnored, Reason: ReasonServiceNotFound}, nil
	}
	if err != nil {
		return TriggerResult{}, err
	}
	if imageref.Pinned(t.image) {
		return TriggerResult{Outcome: OutcomeIgnored, Reason: ReasonPinned}, nil
	}
	if ev.source != "" && !names(ev.images, t.image) {
		pushed := "no image"
		if len(ev.images) > 0 {
			pushed = ev.images[0]
		}
		return TriggerResult{Outcome: OutcomeIgnored, Reason: fmt.Sprintf("%s pushed %s, and the service's image is %s",
			ev.source, pushed, t.image)}, nil
	}
	r, err := s.Deployments.Refresh(ctx, projectID, deployments.Refresh{
		StackID: t.stackID, StackName: t.stackName, Service: t.name, ServiceID: t.id, Image: t.image,
		Trigger: deployments.TriggerWebhook, TokenID: tokenID,
	})
	if err != nil {
		return TriggerResult{}, err
	}
	return TriggerResult{Outcome: r.Outcome, DeploymentID: r.Deployment.ID}, nil
}

// names reports whether one of the pushed images is the service's image,
// both normalized.
func names(pushed []string, image string) bool {
	want, ok := imageref.Normalize(image)
	if !ok {
		return false
	}
	return slices.ContainsFunc(pushed, func(p string) bool {
		got, ok := imageref.Normalize(p)
		return ok && got == want
	})
}

// used records the trigger's use of the token: when, from where, and its
// outcome. A failure is logged: the trigger has done its work.
func (s *Service) used(ctx context.Context, projectID, tokenID string, res TriggerResult) {
	var ip, reason *string
	if a := request.FromContext(ctx).ClientIP; a.IsValid() {
		ip = new(a.String())
	}
	if res.Reason != "" {
		reason = &res.Reason
	}
	err := s.DB.WriteTx(context.WithoutCancel(ctx), func(ctx context.Context, q *queries.Queries) error {
		return q.UseWebhookToken(ctx, queries.UseWebhookTokenParams{
			LastUsedAt: new(store.TimeToDB(s.now())), LastUsedIp: ip, LastOutcome: &res.Outcome, LastReason: reason,
			ProjectID: projectID, ID: tokenID,
		})
	})
	if err != nil {
		s.Log.Error("can't record a webhook's use", "project_id", projectID, "webhook_token_id", tokenID, "error", err.Error())
	}
}
