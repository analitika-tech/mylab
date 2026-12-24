package web

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// fakeHosts are the hosts of a play, in the fake.
var fakeHosts = regexp.MustCompile(`(?m)^- hosts: (.*)$`)

// needsServers reports whether a platform playbook with content needs
// servers: unless each of its plays targets localhost.
func needsServers(content string) bool {
	return slices.ContainsFunc(fakeHosts.FindAllStringSubmatch(content, -1), func(m []string) bool { return m[1] != "localhost" })
}

// playbookJSON returns pb, a playbook of p, as the API returns one alone: a
// platform playbook with needs_servers.
func (f *fakeAPI) playbookJSON(p *fakeProject, pb *fakePlaybook) map[string]any {
	j := pb.json()
	if p == f.platform {
		j["needs_servers"] = needsServers(pb.content)
		j["platform_only_variables"] = pb.declared()
	}
	return j
}

// addPlatformPlaybook adds a platform playbook named name, with content,
// created at fakeCreated, and returns it.
func (f *fakeAPI) addPlatformPlaybook(name, content string) *fakePlaybook {
	return f.addPlaybook(f.platform, name, content)
}

// servePlatformPlaybooks answers the operations of the platform's playbooks,
// of the user with email, below /platform-playbooks, as servePlaybooks does
// those of a project's: everyone reads them, and only holders of
// platform_playbooks.manage do the rest.
func (f *fakeAPI) servePlatformPlaybooks(w http.ResponseWriter, r *http.Request, email, rest string, body []byte) {
	if r.Method != http.MethodGet && !slices.Contains(f.platformPermissionsLocked(email), "platform_playbooks.manage") {
		writePermissionDenied(w, "platform_playbooks.manage")
		return
	}
	var in fakePlaybookRequest
	if len(body) > 0 {
		_ = json.Unmarshal(body, &in)
	}
	p := f.platform
	if id, action, ok := strings.Cut(rest, "/"); ok && r.Method == http.MethodPost && (action == "detach" || action == "attach") {
		if i := slices.IndexFunc(p.playbooks, func(pb *fakePlaybook) bool { return pb.id == id }); i >= 0 {
			gitActionLocked(w, p.playbooks[i], action)
			return
		}
	}
	i := slices.IndexFunc(p.playbooks, func(pb *fakePlaybook) bool { return pb.id == rest })
	switch op := r.Method; {
	case op == http.MethodGet && rest == "":
		items := []map[string]any{}
		for _, pb := range p.playbooks {
			items = append(items, pb.summary())
		}
		writePage(w, r, items)
	case op == http.MethodPost && rest == "":
		f.createPlaybook(w, p, in)
	case op == http.MethodPost && rest == "validate":
		require(&in.Content)
		v := validateFakeOn(*in.Content, true)
		errs := v.errors
		if errs == nil {
			errs = []map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"valid": len(errs) == 0, "errors": errs, "variables_referenced": v.variables()})
	case op == http.MethodPost || strings.Contains(rest, "/"):
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
	case i < 0:
		writeProblem(w, http.StatusNotFound, "playbook_not_found", "the platform playbook doesn't exist")
	case op == http.MethodGet:
		writeJSON(w, http.StatusOK, f.playbookJSON(p, p.playbooks[i]))
	case p.playbooks[i].managed && (op != http.MethodPatch || in.Name != nil || in.Description != nil || in.Content != nil):
		// Its platform_only_variables change alone (RES-10).
		writeProblem(w, http.StatusConflict, "managed_by_git", fakeManagedByGit)
	case op == http.MethodPatch:
		f.updatePlaybook(w, p, p.playbooks[i], in)
	case len(f.jobsUsingLocked(jobKindPlatform, p.playbooks[i].id)) > 0:
		writeProblem(w, http.StatusConflict, "playbook_has_jobs",
			"the playbook can't be deleted while jobs run it: delete the jobs, or change their playbook, first",
			f.jobsUsingLocked(jobKindPlatform, p.playbooks[i].id)...)
	default:
		id := p.playbooks[i].id
		p.playbooks = slices.Delete(p.playbooks, i, i+1)
		// The runs keep their copy, and lose the reference.
		for _, proj := range f.projects {
			for _, run := range proj.runs {
				if run.platformPlaybookID == id {
					run.platformPlaybookID, run.deleted = "", true
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// platformRun returns the platform playbook with id, whose run in p names the
// servers serverIDs, or answers as the API does, and returns nil: it must
// exist; p may have no server called localhost; and one that runs on the
// master alone takes no servers.
func (f *fakeAPI) platformRun(w http.ResponseWriter, p *fakeProject, id string, serverIDs []string) *fakePlaybook {
	i := slices.IndexFunc(f.platform.playbooks, func(pb *fakePlaybook) bool { return pb.id == id })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "playbook_not_found", "the platform playbook doesn't exist",
			fieldProblem{Location: "body.platform_playbook_id", Message: "isn't a platform playbook"})
		return nil
	}
	pb := f.platform.playbooks[i]
	if f.writeInvalid(w, f.platform, pb.content) {
		return nil
	}
	for _, s := range p.servers {
		if s.name == "localhost" {
			writeProblem(w, http.StatusConflict, "server_named_localhost", "the project has a server called localhost",
				fieldProblem{Location: "servers[0].id", Message: s.id}, fieldProblem{Location: "servers[0].name", Message: s.name})
			return nil
		}
	}
	if !needsServers(pb.content) && len(serverIDs) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
			fieldProblem{Location: "body.server_ids", Message: fmt.Sprintf("is given, with %d servers: leave it out", len(serverIDs))})
		return nil
	}
	return pb
}

// literalExtraVars answers, as the API does, a run of pb, a platform playbook
// that declares platform_only_variables, with extra vars that hold a
// template, and reports whether it answered (RES-10).
func literalExtraVars(w http.ResponseWriter, pb *fakePlaybook, extraVars map[string]any) bool {
	if pb.platformOnly == "" {
		return false
	}
	for _, k := range slices.Sorted(maps.Keys(extraVars)) {
		if v, ok := extraVars[k].(string); ok && (strings.Contains(v, "{{") || strings.Contains(v, "{%") || strings.Contains(v, "{#")) {
			writeProblem(w, http.StatusUnprocessableEntity, "extra_vars_templated",
				"the playbook takes variables from the platform alone, so its extra vars are taken as they are, never as templates",
				fieldProblem{Location: "body.extra_vars." + k, Message: "holds {{, {% or {#, or starts with #jinja2:"})
			return true
		}
	}
	return false
}
