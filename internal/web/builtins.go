package web

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// apiBuiltin is a built-in playbook, as the API lists it: one that the
// master ships, which a run names by its key.
type apiBuiltin struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	// Description says what it does.
	Description string `json:"description"`
	// ClusterType is the cluster type of the projects that may run it, or
	// nil for any.
	ClusterType *string `json:"cluster_type"`
	// FormsCluster says that it forms the project's cluster: its runs
	// target the cluster's servers alone, never a database server
	// (RES-09).
	FormsCluster bool `json:"forms_cluster"`
	// ContentHash is the SHA-256 of its content, in lower-case hex.
	ContentHash string `json:"content_hash"`
	// Parameters are the extra vars that a run may set.
	Parameters []apiBuiltinParameter `json:"parameters"`
	// ExtraPermissions are the project permissions that a run needs
	// besides playbook_runs.execute.
	ExtraPermissions []string `json:"extra_permissions"`
}

// apiBuiltinParameter is a parameter of a built-in playbook: an extra var
// that a run may set; or an object's field, or the type of a list's or a
// map's items (RUN-11).
type apiBuiltinParameter struct {
	Name string `json:"name"`
	// Type is bool, string, int, enum, secret, object, list or map.
	Type string `json:"type"`
	// Default is its value when a run doesn't set it, of its type, or nil.
	Default any `json:"default"`
	// Required is whether a run must set it.
	Required    bool   `json:"required"`
	Description string `json:"description"`
	// Values are an enum's, Fields an object's, and Items the type of a
	// list's or a map's items.
	Values []string              `json:"values"`
	Fields []apiBuiltinParameter `json:"fields"`
	Items  *apiBuiltinParameter  `json:"items"`
	// Format says what a string is, such as ipv4_cidr.
	Format string `json:"format"`
	// When is the condition of an object's field.
	When *apiBuiltinCondition `json:"when"`
	// ClusterTypes are the types of the projects whose runs may set it, or
	// none for every type.
	ClusterTypes []string `json:"cluster_types"`
}

// parametersIn returns the parameters that a run of the built-in in proj
// may set.
func (b apiBuiltin) parametersIn(proj apiProject) []apiBuiltinParameter {
	out := []apiBuiltinParameter{}
	for _, p := range b.Parameters {
		if len(p.ClusterTypes) == 0 || slices.Contains(p.ClusterTypes, cmp.Or(proj.ClusterType, clusterSwarm)) {
			out = append(out, p)
		}
	}
	return out
}

// apiBuiltinCondition is the condition of an object's field: it applies
// only while the object's field Field, an enum, has one of the Values.
type apiBuiltinCondition struct {
	Field  string   `json:"field"`
	Values []string `json:"values"`
}

// builtinsAPIPath is the path, in the API, of the built-in playbooks.
const builtinsAPIPath = "/builtin-playbooks"

// builtins returns the built-in playbooks, in the API's order. Every
// signed-in user may read them.
func (c *apiClient) builtins() ([]apiBuiltin, error) {
	return listAll[apiBuiltin](c, builtinsAPIPath)
}

// apiBuiltinDetail is a built-in playbook with its content.
type apiBuiltinDetail struct {
	apiBuiltin
	Content string `json:"content"`
}

// builtin returns the built-in playbook with key, with its content. One
// that doesn't exist is a 404 builtin_playbook_not_found.
func (c *apiClient) builtin(key string) (apiBuiltinDetail, error) {
	var b apiBuiltinDetail
	err := c.call(http.MethodGet, builtinsAPIPath+"/"+url.PathEscape(key), nil, &b)
	return b, err
}

// builtinsPath returns the path of the project's catalog of built-in
// playbooks, below its playbooks, builtinPath that of the page of the
// built-in with key, and runBuiltinPath that of the form that runs it.
func (p apiProject) builtinsPath() string { return p.playbooksPath() + "/builtin" }
func (p apiProject) builtinPath(key string) string {
	return p.builtinsPath() + "/" + url.PathEscape(key)
}
func (p apiProject) runBuiltinPath(key string) string { return p.builtinPath(key) + "/run" }

// runsOfBuiltin returns the path of the project's runs of the built-in
// with key.
func (p apiProject) runsOfBuiltin(key string) string {
	return p.runsPath() + "?" + url.Values{"builtin_key": {key}}.Encode()
}

// clusterLabel says which projects may run the built-in: "Docker Swarm",
// or "Any".
func (b apiBuiltin) clusterLabel() string {
	if b.ClusterType == nil {
		return "Any"
	}
	return clusterLabel(*b.ClusterType)
}

// missingPermissions returns the permissions that a run of b needs, and
// that perms lacks in the project: playbook_runs.execute, then b's extra
// ones.
func (b apiBuiltin) missingPermissions(perms myPermissions) []string {
	var missing []string
	for _, perm := range append([]string{"playbook_runs.execute"}, b.ExtraPermissions...) {
		if !perms.canInProject(perm) {
			missing = append(missing, perm)
		}
	}
	return missing
}

// runNotAllowed says what a run of b takes that the viewer lacks.
func (b apiBuiltin) runNotAllowed(missing []string) string {
	noun := "the permission " + missing[0]
	if len(missing) > 1 {
		noun = "the permissions " + strings.Join(missing[:len(missing)-1], ", ") + " and " + missing[len(missing)-1]
	}
	return "Running " + b.Name + " requires " + noun + "."
}

// defaultLabel shows a parameter's default: its value, as JSON for a list
// or an object, Required for a parameter that a run must set, or Optional.
func (p apiBuiltinParameter) defaultLabel() string {
	switch p.Default.(type) {
	case nil:
		if p.Required || p.Type == "bool" || p.Type == "string" || p.Type == "int" {
			return "Required"
		}
		return "Optional"
	case []any, map[string]any:
		b, _ := json.Marshal(p.Default)
		return string(b)
	}
	return fmt.Sprint(p.Default)
}

// typeLabel says a parameter's type, for its page: such as "list of
// objects", or "one of s3, posix, none".
func (p apiBuiltinParameter) typeLabel() string {
	switch p.Type {
	case "enum":
		return "one of " + strings.Join(p.Values, ", ")
	case "secret":
		return "secret variable"
	case "list", "map":
		if p.Items != nil {
			return p.Type + " of " + p.Items.Type + "s"
		}
	}
	return p.Type
}

// parameterRow is a row of a built-in's parameters on its page: a
// parameter, an object's field, or a list's items' field, by its path, such
// as backup.s3.endpoint, or databases[].name.
type parameterRow struct {
	name  string
	param apiBuiltinParameter
}

// parameterRows returns the rows of params, below prefix: each, then its
// fields, or its items' fields.
func parameterRows(params []apiBuiltinParameter, prefix string) []parameterRow {
	var out []parameterRow
	for _, p := range params {
		name := prefix + p.Name
		out = append(out, parameterRow{name: name, param: p})
		switch {
		case p.Type == "object":
			out = append(out, parameterRows(p.Fields, name+".")...)
		case p.Items != nil && p.Items.Type == "object":
			out = append(out, parameterRows(p.Items.Fields, name+"[].")...)
		}
	}
	return out
}

// builtinListView is the catalog of built-in playbooks, in a project.
type builtinListView struct {
	project  apiProject
	builtins []apiBuiltin
}

// builtinView is a built-in's page: what it is, its parameters, the
// permissions that a run needs, and its content, read-only, with Run for
// those who may run it, and its runs for those who may read them.
type builtinView struct {
	project             apiProject
	builtin             apiBuiltinDetail
	canRun, canReadRuns bool
	// jobs are its jobs, with Schedule… (UI-52), or nil.
	jobs *playbookJobsView
}

// runPermissions are the permissions that a run of the built-in needs:
// playbook_runs.execute, then its extra ones.
func (v builtinView) runPermissions() []string {
	return append([]string{"playbook_runs.execute"}, v.builtin.ExtraPermissions...)
}

// contentField is the read-only field of the built-in's content, which a
// code editor shows.
func (v builtinView) contentField() formField {
	return formField{
		id: "builtin-content", name: "content", label: "Content", value: v.builtin.Content, code: true, readonly: true,
		rows: 20, hint: "The playbook as the master ships it, which a run copies, as it does a saved playbook's.",
	}
}

// builtinList serves GET /projects/{id}/playbooks/builtin: the built-in
// playbooks, which every signed-in user may read.
func (s *server) builtinList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	list, err := v.api.builtins()
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	s.render(w, r, http.StatusOK, builtinListPage(s.newPage(r, v, "Built-in playbooks"), builtinListView{project: proj, builtins: list}))
}

// loadBuiltin returns the built-in with key. Should the API fail, as for a
// key that's no built-in's, it answers with failPage, and ok is false.
func (s *server) loadBuiltin(w http.ResponseWriter, r *http.Request, v *viewer, key string) (apiBuiltinDetail, bool) {
	b, err := v.api.builtin(key)
	if err != nil {
		s.failPage(w, r, v, err)
		return apiBuiltinDetail{}, false
	}
	return b, true
}

// showBuiltin serves GET /projects/{id}/playbooks/builtin/{key}: the
// built-in, with its content read-only in the code editor.
func (s *server) showBuiltin(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	b, ok := s.loadBuiltin(w, r, v, r.PathValue("key"))
	if !ok {
		return
	}
	bv := builtinView{
		project: proj, builtin: b, canRun: len(b.missingPermissions(v.perms)) == 0,
		canReadRuns: v.perms.canInProject("playbook_runs.read"),
		jobs:        s.playbookJobs(v, proj, playbookRef{kind: jobKindBuiltin, id: b.Key}),
	}
	s.render(w, r, http.StatusOK, builtinPage(s.newPage(r, v, b.Name), bv))
}

// loadBuiltinRun returns the form that starts a run of the built-in with
// key, filled with form, if posted. A viewer who lacks a
// permission that the run needs gets the 403 page, which names them.
// Should the API fail, it answers with failPage. Either way, ok is false.
func (s *server) loadBuiltinRun(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, key string, form url.Values, posted bool) (startRunView, startRunRequest, bool) {
	if !v.perms.canInProject("playbook_runs.execute") {
		s.notAllowed(w, r, v, startRunNotAllowed)
		return startRunView{}, startRunRequest{}, false
	}
	b, ok := s.loadBuiltin(w, r, v, key)
	if !ok {
		return startRunView{}, startRunRequest{}, false
	}
	if missing := b.missingPermissions(v.perms); len(missing) > 0 {
		s.notAllowed(w, r, v, b.runNotAllowed(missing))
		return startRunView{}, startRunRequest{}, false
	}
	srvs, err := s.projectServers(v, proj)
	if err != nil {
		s.failPage(w, r, v, err)
		return startRunView{}, startRunRequest{}, false
	}
	params := b.parametersIn(proj)
	if b.FormsCluster && srvs != nil {
		// A database server is in no cluster: the run never targets it.
		srvs = slices.DeleteFunc(srvs, func(srv apiServer) bool { return srv.ClusterRole == clusterRoleDatabase })
	}
	var secrets []string
	if hasSecret(params) {
		secrets = secretVariableNames(v, proj)
	}
	sv := startRunView{
		project: proj, name: b.Name, back: proj.builtinPath(b.Key), needs: builtinView{builtin: b}.runPermissions(),
		executes: "The run executes the built-in playbook " + b.Key + ", as the master ships it,",
		form:     newStartRunForm(proj.runBuiltinPath(b.Key), srvs, params, secrets, form, posted),
	}
	sv.form.clusterOnly = b.FormsCluster
	return sv, startRunRequest{Builtin: b.Key}, true
}

// newBuiltinRun serves GET /projects/{id}/playbooks/builtin/{key}/run: the
// form that starts a run of the built-in, with a field for each of its
// parameters, filled with its default.
func (s *server) newBuiltinRun(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	sv, _, ok := s.loadBuiltinRun(w, r, v, proj, r.PathValue("key"), url.Values{}, false)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, startRunPage(s.newPage(r, v, "Run "+sv.name), sv))
}

// startBuiltinRun serves POST /projects/{id}/playbooks/builtin/{key}/run:
// it starts the run, with the parameters as its extra vars, as postRun
// does. A list's Add or Remove posts the form too: it shows the form again
// with a row more or less, and starts nothing.
func (s *server) startBuiltinRun(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	op := form.Get(paramOp)
	if op != "" {
		form = applyParamOp(form, op)
	}
	sv, in, ok := s.loadBuiltinRun(w, r, v, proj, r.PathValue("key"), form, true)
	if !ok {
		return
	}
	if op != "" {
		s.render(w, r, http.StatusOK, sv.render(s.newPage(r, v, sv.pageTitle())))
		return
	}
	s.postRun(w, r, v, sv, in, form)
}

// secretVariableNames returns the names of the secret variables of the
// project, its own and the platform's that it has none of its own for, in
// order, for a built-in's secret references, or nil when the viewer may
// not list them, whose form then asks for a name.
func secretVariableNames(v *viewer, proj apiProject) []string {
	if !v.perms.canInProject("variables.read") {
		return nil
	}
	own, err := v.api.variables(proj.ID, false)
	if err != nil {
		return nil
	}
	names := []string{}
	for _, x := range own {
		if x.Secret {
			names = append(names, x.Name)
		}
	}
	if platform, err := v.api.projectPlatformVariables(proj.ID, false); err == nil {
		for _, x := range platform {
			if x.Secret && !x.Overridden {
				names = append(names, x.Name)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}
