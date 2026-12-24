package web

import (
	"fmt"
	"net/http"
	"slices"
	"time"
)

// fakeWebhook is a service's webhook in a fakeProject (DEP-07).
type fakeWebhook struct {
	id, service, createdBy string
	created                time.Time
	lastUsed               *time.Time
	// outcome is its last trigger's, with reason for ignored, or "" before
	// one.
	outcome, reason string
	// url is the URL that its creation showed, with its token.
	url string
	// workload is a Kubernetes workload's webhook's workload (K8S-09),
	// whose service is "namespace/kind/name"; nil for a service's.
	workload map[string]any
}

// json returns h as the API shows a webhook: never its token.
func (h *fakeWebhook) json() map[string]any {
	var last any
	if h.outcome != "" {
		var reason any
		if h.reason != "" {
			reason = h.reason
		}
		last = map[string]any{"outcome": h.outcome, "reason": reason}
	}
	j := map[string]any{"id": h.id, "service_name": h.service, "workload": nil, "created_by": h.createdBy, "created_at": h.created,
		"last_used_at": h.lastUsed, "last_outcome": last}
	if h.workload != nil {
		j["service_name"], j["workload"] = nil, h.workload
	}
	return j
}

// webhook returns p's webhook of the service with name, or nil.
func (p *fakeProject) webhook(name string) *fakeWebhook {
	if i := slices.IndexFunc(p.webhooks, func(h *fakeWebhook) bool { return h.service == name }); i >= 0 {
		return p.webhooks[i]
	}
	return nil
}

// stackService returns p's cluster's service with name, and its stack,
// when it's of a stack of p, as a webhook's or a refresh's service must be,
// or nils.
func (p *fakeProject) stackService(name string) (*fakeService, *fakeStack) {
	if p.cluster == nil {
		return nil, nil
	}
	for _, svc := range p.cluster.services {
		if svc.name != name {
			continue
		}
		if i := slices.IndexFunc(p.stacks, func(st *fakeStack) bool { return st.name == svc.stack }); i >= 0 {
			return svc, p.stacks[i]
		}
	}
	return nil, nil
}

// addWebhook gives p's service with name a webhook, which the user with
// email created, and returns it.
func (f *fakeAPI) addWebhook(p *fakeProject, name, email string) *fakeWebhook {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.newWebhookLocked(p, name, email)
}

func (f *fakeAPI) newWebhookLocked(p *fakeProject, name, email string) *fakeWebhook {
	f.nextID++
	h := &fakeWebhook{id: fmt.Sprintf("wh-%04d", f.nextID), service: name, createdBy: fakeUserID(email),
		created: fakeCreated.Add(time.Duration(f.nextID) * time.Minute)}
	h.url = "https://mylab.example.com/api/v1/projects/" + p.id + "/services/" + name + "/webhook/" +
		fmt.Sprintf("mlh_%032d", f.nextID)
	if i := slices.IndexFunc(p.webhooks, func(o *fakeWebhook) bool { return o.service == name }); i >= 0 {
		p.webhooks[i] = h
	} else {
		p.webhooks = append(p.webhooks, h)
		slices.SortFunc(p.webhooks, func(a, b *fakeWebhook) int {
			if a.service < b.service {
				return -1
			}
			return 1
		})
	}
	return h
}

// serveServiceWebhook answers the operations of a service's webhook, by
// the service's name, below /projects/{id}/services/{name}: GET of
// webhook, POST and DELETE of webhook/token, and POST of refresh, as
// DEP-07's API does, and of restart, as DEP-12's does.
func (f *fakeAPI) serveServiceWebhook(w http.ResponseWriter, r *http.Request, email, projectID, name, sub string) {
	op := r.Method + " " + sub
	perm := map[string]string{"GET webhook": "webhooks.manage", "POST webhook/token": "webhooks.manage",
		"DELETE webhook/token": "webhooks.manage", "POST refresh": "deployments.create",
		"POST restart": "deployments.create"}[op]
	if perm == "" {
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	p := f.visibleProjectLocked(email, projectID)
	if p == nil {
		writeProjectNotFound(w)
		return
	}
	perms := f.projectPermissionsLocked(email, p)
	switch {
	case !slices.Contains(perms, perm):
		writePermissionDenied(w, perm)
		return
	case op == "POST webhook/token" && !slices.Contains(perms, "deployments.create"):
		writePermissionDenied(w, "deployments.create")
		return
	}
	notFound := func() {
		writeProblem(w, http.StatusNotFound, "service_not_found", "the cluster has no service "+name+" in a stack of the project")
	}
	hook := p.webhook(name)
	switch op {
	case "GET webhook":
		var token any
		if hook != nil {
			token = hook.json()
		}
		writeJSON(w, http.StatusOK, map[string]any{"token": token})
	case "POST webhook/token":
		if svc, _ := p.stackService(name); svc == nil {
			notFound()
			return
		}
		h := f.newWebhookLocked(p, name, email)
		j := h.json()
		j["url"], j["rotated"] = h.url, hook != nil
		writeJSON(w, http.StatusCreated, j)
	case "DELETE webhook/token":
		if hook == nil {
			writeProblem(w, http.StatusNotFound, "webhook_not_found", "the service has no webhook")
			return
		}
		p.webhooks = slices.DeleteFunc(p.webhooks, func(h *fakeWebhook) bool { return h == hook })
		w.WriteHeader(http.StatusNoContent)
	case "POST refresh", "POST restart":
		done, key, ok := f.idempotentDeployment(w, r, p)
		switch {
		case !ok:
			return
		case done != nil:
			writeJSON(w, http.StatusAccepted, map[string]any{"outcome": outcomeStarted, "deployment_id": done.id})
			return
		}
		svc, st := p.stackService(name)
		switch {
		case st == nil:
			notFound()
		case sub == "restart" && svc.mode == "replicated" && svc.desired == 0:
			writeProblem(w, http.StatusConflict, "nothing_to_restart",
				"it runs nothing to restart: it has 0 replicas, or it's a job, whose tasks run once")
		case p.activeDeployment(st) != nil:
			writeJSON(w, http.StatusAccepted, map[string]any{"outcome": outcomeQueued, "deployment_id": nil})
		default:
			d := f.newDeploymentLocked(p, st, sub)
			d.service = name
			f.remember(key, d)
			writeJSON(w, http.StatusAccepted, map[string]any{"outcome": outcomeStarted, "deployment_id": d.id})
		}
	}
}

// serveWebhookList answers GET /projects/{id}/webhooks: the project's
// webhooks, in one page, each with its service's ID while the cluster has
// it, and in_cluster, null when the cluster can't be asked.
func (f *fakeAPI) serveWebhookList(w http.ResponseWriter, r *http.Request, email, projectID string) {
	if r.Method != http.MethodGet {
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	p := f.visibleProjectLocked(email, projectID)
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case !slices.Contains(f.projectPermissionsLocked(email, p), "webhooks.manage"):
		writePermissionDenied(w, "webhooks.manage")
		return
	}
	items := []map[string]any{}
	for _, h := range p.webhooks {
		j := h.json()
		if h.workload != nil {
			j["service_id"], j["in_cluster"] = nil, nil
			if p.kube != nil && p.kube.fail == "" {
				_, in := p.kube.hasWorkload(h.workload["namespace"].(string), h.workload["kind"].(string), h.workload["name"].(string))
				j["in_cluster"] = in
			}
			items = append(items, j)
			continue
		}
		svc, _ := p.stackService(h.service)
		switch {
		case p.cluster == nil || p.cluster.fail != "":
			j["service_id"], j["in_cluster"] = nil, nil
		case svc != nil:
			j["service_id"], j["in_cluster"] = svc.id, true
		default:
			j["service_id"], j["in_cluster"] = nil, false
		}
		items = append(items, j)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": nil})
}
