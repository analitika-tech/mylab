package web

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

// addPlatformVariable adds a platform variable named name, with value, secret
// if secret, created at fakeCreated, and returns it.
func (f *fakeAPI) addPlatformVariable(name, value string, secret bool) *fakeVariable {
	x := f.addVariable(f.platform, name, value, secret)
	x.scope = "every_project"
	return x
}

// addPlatformPlaybooksVariable adds a platform variable as
// addPlatformVariable does, for the platform playbooks alone (RES-10).
func (f *fakeAPI) addPlatformPlaybooksVariable(name, value string, secret bool) *fakeVariable {
	x := f.addVariable(f.platform, name, value, secret)
	x.scope = "platform_playbooks"
	return x
}

// variableIn returns the variable that name is in p, as the API resolves it:
// p's own, or the platform's, whose scope it also returns, or nil when
// neither has one.
func (f *fakeAPI) variableIn(p *fakeProject, name string) (x *fakeVariable, scope string) {
	named := func(x *fakeVariable) bool { return x.name == name }
	if i := slices.IndexFunc(p.variables, named); i >= 0 {
		return p.variables[i], "project"
	}
	// A variable of the platform playbooks doesn't exist for a project's
	// own (RES-10).
	if i := slices.IndexFunc(f.platform.variables, named); i >= 0 && f.platform.variables[i].scope != "platform_playbooks" {
		return f.platform.variables[i], "platform"
	}
	return nil, ""
}

// usedIn returns the variables_used of a run or a deployment in p that
// references the variables named names.
func (f *fakeAPI) usedIn(p *fakeProject, names []string) []map[string]any {
	used := []map[string]any{}
	for _, name := range names {
		if x, scope := f.variableIn(p, name); x != nil {
			used = append(used, map[string]any{"name": name, "version": x.version, "secret": x.secret, "scope": scope})
		}
	}
	return used
}

// fakeUsed returns used, or, when it's nil, the variables that the runs and
// the deployments that a test adds used.
func fakeUsed(used []map[string]any) []map[string]any {
	if used == nil {
		return []map[string]any{{"name": "GREETING", "version": 2, "secret": false, "scope": "project"}}
	}
	return used
}

// servePlatformVariables answers the operations of the platform's variables,
// of the user with email, below /platform-variables, as serveVariables does
// those of a project's: only holders of platform_variables.manage do any.
func (f *fakeAPI) servePlatformVariables(w http.ResponseWriter, r *http.Request, email, rest string, body []byte) {
	if !slices.Contains(f.platformPermissionsLocked(email), "platform_variables.manage") {
		writePermissionDenied(w, "platform_variables.manage")
		return
	}
	var in fakeVariableRequest
	if len(body) > 0 {
		_ = json.Unmarshal(body, &in)
	}
	p := f.platform
	values := r.URL.Query().Get("include_values") == "true"
	i := slices.IndexFunc(p.variables, func(x *fakeVariable) bool { return x.name == rest })
	switch op := r.Method; {
	case op == http.MethodGet && rest == "":
		writePageBy(w, r, variablesJSON(p, values), "name")
	case op == http.MethodPost && rest == "":
		f.createVariable(w, p, in)
	case op == http.MethodPost || rest == "" || strings.Contains(rest, "/"):
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
	case i < 0:
		writeProblem(w, http.StatusNotFound, "variable_not_found", "the platform variable doesn't exist")
	case op == http.MethodGet:
		j := p.variables[i].json(values)
		j["notes"] = f.linkedNotesLocked(email, "", "platform_variable", fakeVariableID(p.variables[i].name))
		writeJSON(w, http.StatusOK, j)
	case op == http.MethodPatch:
		f.updateVariable(w, p.variables[i], in)
	case p.variables[i].description == brokenName:
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
	default:
		p.variables = slices.Delete(p.variables, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	}
}

// serveProjectPlatformVariables answers GET
// /projects/{id}/platform-variables of the project with projectID, to the
// user with email: the platform's variables, each with whether the project
// overrides it, under the permissions of the project's own.
func (f *fakeAPI) serveProjectPlatformVariables(w http.ResponseWriter, r *http.Request, email, projectID string) {
	values := r.URL.Query().Get("include_values") == "true"
	p := f.visibleProjectLocked(email, projectID)
	switch {
	case r.Method != http.MethodGet:
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
	case p == nil:
		writeProjectNotFound(w)
	case !slices.Contains(f.projectPermissionsLocked(email, p), "variables.read"):
		writePermissionDenied(w, "variables.read")
	case values && !slices.Contains(f.projectPermissionsLocked(email, p), "variables.read_values"):
		writePermissionDenied(w, "variables.read_values")
	case f.platformVariablesBroken:
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
	default:
		// Those of the platform playbooks don't exist for a project (RES-10).
		items := slices.DeleteFunc(variablesJSON(f.platform, values), func(item map[string]any) bool {
			return item["scope"] == "platform_playbooks"
		})
		for _, item := range items {
			item["overridden"] = slices.ContainsFunc(p.variables, func(x *fakeVariable) bool { return x.name == item["name"] })
		}
		writePageBy(w, r, items, "name")
	}
}
