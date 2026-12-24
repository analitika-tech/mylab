package web

import (
	"net/http"
	"slices"
	"strings"
	"time"
)

// previewStackNotAllowed is the 403 page's message of a stack's deploy's
// preview, which needs what a deploy does, as labctl stack diff does.
const previewStackNotAllowed = "Previewing a deploy of a stack requires the permission deployments.create."

// apiStackPreview is DEP-09's preview of a deploy of a stack's latest
// revision, as a manager's worker answered it: what the deploy would do to
// each service, and to the networks, configs and secrets, with the
// warnings, such as DEP-13's of a service that a bad version would hurt.
type apiStackPreview struct {
	RevisionNumber *int64                  `json:"revision_number"`
	ObservedAt     time.Time               `json:"observed_at"`
	Services       []apiServicePreview     `json:"services"`
	Networks       []apiSwarmObjectPreview `json:"networks"`
	Configs        []apiSwarmObjectPreview `json:"configs"`
	Secrets        []apiSwarmObjectPreview `json:"secrets"`
	Warnings       []string                `json:"warnings"`
}

// apiServicePreview is what a deploy would do to a service: create,
// update, remove or leave it unchanged; whether its tasks would restart,
// yes, no or maybe, and why; the fields that would change; and its image.
type apiServicePreview struct {
	Name    string             `json:"name"`
	Action  string             `json:"action"`
	Restart string             `json:"restart"`
	Reasons []string           `json:"reasons"`
	Changes []apiServiceChange `json:"changes"`
	Image   *apiServiceImage   `json:"image"`
}

// apiServiceChange is a field of a service's spec that a deploy would
// change, its items now and after, each a line of text, never a value of a
// variable.
type apiServiceChange struct {
	Field  string   `json:"field"`
	Before []string `json:"before"`
	After  []string `json:"after"`
}

// apiServiceImage is what the preview says of a service's image: whether
// its tag names another digest now than the one that runs, or why its
// digest is unknown.
type apiServiceImage struct {
	TagMoved bool    `json:"tag_moved"`
	Error    *string `json:"error"`
}

// apiSwarmObjectPreview is a network, a config or a secret that a deploy
// would create, remove or keep, and why, when that isn't plain.
type apiSwarmObjectPreview struct {
	Name   string  `json:"name"`
	Action string  `json:"action"`
	Reason *string `json:"reason"`
}

// The actions of a preview's service, and whether its tasks restart.
const (
	serviceCreate    = "create"
	serviceUpdate    = "update"
	serviceRemove    = "remove"
	serviceUnchanged = "unchanged"
	restartNo        = "no"
	objectKeep       = "keep"
)

// previewStack asks what a deploy of the stack's latest revision would do
// (DEP-09), as labctl stack diff does, changing nothing.
func (c *apiClient) previewStack(projectID, id string) (apiStackPreview, error) {
	var pv apiStackPreview
	err := c.call(http.MethodPost, stackAPIPath(projectID, id)+"/preview", map[string]any{}, &pv)
	return pv, err
}

// previewStackPath is the path of the page of a preview of a deploy of the
// stack.
func (p apiProject) previewStackPath(id string) string { return p.stackPath(id) + "/preview" }

// changed reports whether a deploy would change something, as labctl stack
// diff's exit code says it: a service that isn't unchanged, or whose tasks
// would or may restart, or a network, a config or a secret that it would
// create or remove.
func (p apiStackPreview) changed() bool {
	if slices.ContainsFunc(p.Services, func(s apiServicePreview) bool { return s.Action != serviceUnchanged || s.Restart != restartNo }) {
		return true
	}
	return slices.ContainsFunc(p.objects(), func(o stackObjectRow) bool { return o.Action != objectKeep })
}

// stackObjectRow is a network, a config or a secret of a preview, with its
// kind.
type stackObjectRow struct {
	kind string
	apiSwarmObjectPreview
}

// objects returns the preview's networks, configs and secrets, in that
// order.
func (p apiStackPreview) objects() []stackObjectRow {
	var out []stackObjectRow
	for _, kind := range []struct {
		name string
		objs []apiSwarmObjectPreview
	}{{"Network", p.Networks}, {"Config", p.Configs}, {"Secret", p.Secrets}} {
		for _, o := range kind.objs {
			out = append(out, stackObjectRow{kind: kind.name, apiSwarmObjectPreview: o})
		}
	}
	return out
}

// objectAction says what a deploy would do to a network, a config or a
// secret: Created, Removed or Kept.
func (o stackObjectRow) objectAction() string {
	switch o.Action {
	case serviceCreate:
		return "Created"
	case serviceRemove:
		return "Removed"
	case objectKeep:
		return "Kept"
	}
	return o.Action
}

// statusOf returns how the service's action shows: Created, Updated,
// Removed or Unchanged.
func (s apiServicePreview) statusOf() (status, string) {
	switch s.Action {
	case serviceCreate:
		return statusPending, "Created"
	case serviceUpdate:
		return statusWarning, "Updated"
	case serviceRemove:
		return statusWarning, "Removed"
	case serviceUnchanged:
		return statusInactive, "Unchanged"
	}
	return statusInactive, s.Action
}

// restartLabel says whether the service's tasks would restart, yes, no or
// maybe, with why: "Restart: yes, its image's tag names another digest
// now."
func (s apiServicePreview) restartLabel() string {
	out := "Restart: " + s.Restart
	if len(s.Reasons) > 0 {
		out += ", " + strings.Join(s.Reasons, "; ")
	}
	return out + "."
}

// changes returns the fields that a deploy would change, as the resource's
// preview shows its changes (previewChanges): each field, then the items
// that go, marked −, and those that come, marked +, a line each. Items
// that only change places show whole, before and after.
func (s apiServicePreview) changes() []apiPreviewChange {
	out := make([]apiPreviewChange, len(s.Changes))
	for i, c := range s.Changes {
		label := strings.ReplaceAll(c.Field, "_", " ")
		gone, added := itemsMissing(c.Before, c.After), itemsMissing(c.After, c.Before)
		if len(gone) == 0 && len(added) == 0 {
			label += " (the order changes)"
			gone, added = c.Before, c.After
		}
		out[i] = apiPreviewChange{Path: label, Before: strings.Join(gone, "\n"), After: strings.Join(added, "\n")}
	}
	return out
}

// itemsMissing returns the items of a that b lacks, as many times as a has
// them more often, as labctl stack diff finds them.
func itemsMissing(a, b []string) []string {
	rest := slices.Clone(b)
	var out []string
	for _, item := range a {
		if i := slices.Index(rest, item); i >= 0 {
			rest = slices.Delete(rest, i, i+1)
			continue
		}
		out = append(out, item)
	}
	return out
}

// stackPreviewView is the page of a preview of a deploy of a stack's
// latest revision: what it would do to each service, network, config and
// secret, with its warnings, or why it can't be previewed; and the form
// that deploys the revision that it previewed.
type stackPreviewView struct {
	project apiProject
	stack   apiStackDetail
	preview *apiStackPreview
	failed  deployFailure
	deploy  deployForm
}

// revision is the number of the revision that the page previews, which
// its form deploys.
func (v stackPreviewView) revision() int64 { return v.deploy.expected }

// previewStack serves GET /projects/{id}/stacks/{stack_id}/preview: what a
// deploy of the stack's latest revision would do, which a manager's worker
// says, changing nothing, made for this request, with the form that deploys
// the revision that it previewed. A preview that can't be made says why,
// and never shows an older one.
func (s *server) previewStack(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("deployments.create") {
		s.notAllowed(w, r, v, previewStackNotAllowed)
		return
	}
	st, ok := s.loadStack(w, r, v, proj, r.PathValue("stack_id"))
	if !ok {
		return
	}
	pv := stackPreviewView{project: proj, stack: st, deploy: deployForm{key: newIdempotencyKey(), expected: st.LatestRevision.Number}}
	status := http.StatusOK
	preview, err := v.api.previewStack(proj.ID, st.ID)
	switch {
	case err == nil:
		pv.preview = &preview
		if preview.RevisionNumber != nil {
			// The revision that it previewed: a deploy of a later one,
			// saved since, is refused as stale.
			pv.deploy.expected = *preview.RevisionNumber
		}
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "worker_timeout"):
		e, _ := asAPIError(err)
		pv.failed.notice = &alert{kind: noticeError, title: "No preview.",
			message: sentence(e.detail) + " Try again: a preview changes nothing.", requestID: e.requestID}
		status = e.status
	default:
		pv.failed, status = s.deployFailed(w, r, v, proj, st.ID, st.LatestRevision.Number, err, "No preview.")
	}
	p := s.newPage(r, v, "Preview of "+st.Name)
	s.render(w, r, status, stackPreviewPage(p, pv))
}
