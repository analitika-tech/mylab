package web

import (
	"cmp"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// fakeVariable is a variable of a fakeProject. The fake keeps its value,
// which the API keeps encrypted, and shows it only as the API does: with
// include_values, and never when it's secret.
type fakeVariable struct {
	name, description string
	secret            bool
	value             string
	version           int64
	created, updated  time.Time
	// scope is a platform variable's, every_project or platform_playbooks,
	// and "" for a project's.
	scope string
}

// json returns x as the API shows a variable: with its value only if
// values, and it isn't secret.
func (x *fakeVariable) json(values bool) map[string]any {
	j := map[string]any{
		"id": fakeVariableID(x.name), "name": x.name, "description": x.description, "secret": x.secret, "version": x.version,
		"created_at": x.created, "created_by": "u-creator", "updated_at": x.updated, "updated_by": "u-creator",
	}
	if values && !x.secret {
		j["value"] = x.value
	}
	if x.scope != "" {
		j["scope"] = x.scope
	}
	return j
}

// The limits of the API's variables: the most that a project can have, the
// most bytes that a value can have, and the fewest characters that a
// secret one can have, without the white space around it.
const (
	fakeMaxVariables   = 1000
	fakeMaxValueBytes  = 65536
	fakeMinSecretChars = 8
)

// fakeVariableName is the pattern of the schema of a new variable's name.
var fakeVariableName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)

// variablesJSON returns the variables of p as the API lists them, in the
// order of their names, with the values of those that aren't secret if
// values.
func variablesJSON(p *fakeProject, values bool) []map[string]any {
	sorted := slices.Clone(p.variables)
	slices.SortFunc(sorted, func(a, b *fakeVariable) int { return strings.Compare(a.name, b.name) })
	items := []map[string]any{}
	for _, x := range sorted {
		items = append(items, x.json(values))
	}
	return items
}

// addVariable adds to p a variable named name, with value, secret if
// secret, created at fakeCreated, and returns it.
func (f *fakeAPI) addVariable(p *fakeProject, name, value string, secret bool) *fakeVariable {
	f.mu.Lock()
	defer f.mu.Unlock()
	x := &fakeVariable{name: name, value: value, secret: secret, version: 1, created: fakeCreated, updated: fakeCreated}
	p.variables = append(p.variables, x)
	return x
}

// fakeVariableRequest is the body of the variables' operations: POST
// /projects/{id}/variables and PATCH .../variables/{name}, whose fields are
// each nil when they're missing or null.
type fakeVariableRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	Secret      *bool   `json:"secret"`
	Value       *string `json:"value"`
	// Scope is a platform variable's (RES-10).
	Scope *string `json:"scope"`
}

// checkScope returns the refusal of a platform variable's scope that isn't
// every_project or platform_playbooks, as the API's schema says it.
func checkScope(scope *string) []fakeRefusal {
	if scope == nil || *scope == "every_project" || *scope == "platform_playbooks" {
		return nil
	}
	return []fakeRefusal{{code: "validation_failed", problem: fieldProblem{Location: "body.scope",
		Message: "expected value to be one of \"every_project, platform_playbooks\""}}}
}

// fakeRefusal is an error of the service's checks of a variable's fields:
// its code, and its problem.
type fakeRefusal struct {
	code    string
	problem fieldProblem
}

// writeRefusals answers errs, if there are any, as the API joins them: a
// lone error with its own code and detail, and several as one 422
// validation_failed with every problem. It reports whether it answered.
func writeRefusals(w http.ResponseWriter, errs []fakeRefusal) bool {
	switch len(errs) {
	case 0:
		return false
	case 1:
		detail := "the request is invalid"
		switch errs[0].code {
		case "variable_name_reserved":
			detail = "the name is reserved: the names that start with MYLAB_ or DOCKER_ are, and PATH, HOME, USER and SHELL"
		case "secret_too_short":
			detail = "a secret value must be at least 8 characters"
		case "secret_flag_irreversible":
			detail = "a secret variable stays secret: to have it plain, delete it and create it again"
		}
		writeProblem(w, http.StatusUnprocessableEntity, errs[0].code, detail, errs[0].problem)
		return true
	}
	problems := make([]fieldProblem, len(errs))
	for i, e := range errs {
		problems[i] = e.problem
	}
	writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", problems...)
	return true
}

// checkVariableValue returns the errors of value, of a variable that's
// secret if secret, as the API checks it.
func checkVariableValue(value string, secret bool) []fakeRefusal {
	var problem string
	switch {
	case len(value) > fakeMaxValueBytes:
		problem = "is longer than " + strconv.Itoa(fakeMaxValueBytes) + " bytes"
	case !utf8.ValidString(value):
		problem = "must be valid UTF-8"
	case strings.Contains(value, "\x00"):
		problem = "has a NUL byte"
	case secret && tooShortForSecret(value):
		return []fakeRefusal{{code: "secret_too_short", problem: fieldProblem{
			Location: "body.value", Message: "is shorter than 8 characters, without the white space around it",
		}}}
	default:
		return nil
	}
	return []fakeRefusal{{code: "validation_failed", problem: fieldProblem{Location: "body.value", Message: problem}}}
}

// tooShortForSecret reports whether value is shorter than a secret may be.
func tooShortForSecret(value string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(value)) < fakeMinSecretChars
}

// checkVariableDescription returns the error of description, if it's too
// long.
func checkVariableDescription(description *string) []fakeRefusal {
	if description == nil || utf8.RuneCountInString(*description) <= 10000 {
		return nil
	}
	return []fakeRefusal{{code: "validation_failed", problem: fieldProblem{
		Location: "body.description", Message: "is longer than 10000 characters",
	}}}
}

// serveVariables answers the operations of the variables of the project
// with projectID, of the user with email, below /projects/{id}/variables,
// at rest: GET and POST of the list, and GET, PATCH and DELETE of a
// variable. As the API does, it checks first that the user sees the
// project, which is a 404 otherwise, and holds the operation's permission,
// and variables.read_values for include_values; then that the variable
// exists in the project; and then the operation, in the API's order.
func (f *fakeAPI) serveVariables(w http.ResponseWriter, r *http.Request, email, projectID, rest string, body []byte) {
	ops := map[string]string{}
	switch {
	case rest == "":
		ops = map[string]string{http.MethodGet: "variables.read", http.MethodPost: "variables.create"}
	case !strings.Contains(rest, "/"):
		ops = map[string]string{http.MethodGet: "variables.read", http.MethodPatch: "variables.update", http.MethodDelete: "variables.delete"}
	}
	need, ok := ops[r.Method]
	if !ok {
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	var in fakeVariableRequest
	if len(body) > 0 {
		_ = json.Unmarshal(body, &in)
	}
	values := r.Method == http.MethodGet && r.URL.Query().Get("include_values") == "true"
	p := f.visibleProjectLocked(email, projectID)
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case !slices.Contains(f.projectPermissionsLocked(email, p), need):
		writePermissionDenied(w, need)
		return
	case values && !slices.Contains(f.projectPermissionsLocked(email, p), "variables.read_values"):
		writePermissionDenied(w, "variables.read_values")
		return
	case rest == "" && r.Method == http.MethodGet:
		writePageBy(w, r, variablesJSON(p, values), "name")
		return
	case rest == "":
		f.createVariable(w, p, in)
		return
	}
	i := slices.IndexFunc(p.variables, func(x *fakeVariable) bool { return x.name == rest })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "variable_not_found", "the variable doesn't exist")
		return
	}
	x := p.variables[i]
	switch r.Method {
	case http.MethodGet:
		j := x.json(values)
		j["notes"] = f.linkedNotesLocked(email, p.id, "variable", fakeVariableID(x.name))
		writeJSON(w, http.StatusOK, j)
	case http.MethodPatch:
		f.updateVariable(w, x, in)
	default:
		p.variables = slices.Delete(p.variables, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	}
}

// createVariable answers POST /projects/{id}/variables of p, or POST
// /platform-variables when p is the platform's, in the API's order: the name must match the schema's pattern, which the API checks
// before the rest; then the fields, all at once; then the project must
// have room for another variable, and the name be free. A name of
// brokenName gets a 500.
func (f *fakeAPI) createVariable(w http.ResponseWriter, p *fakeProject, in fakeVariableRequest) {
	if deref(in.Name) == brokenName {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	require(&in.Name, &in.Description)
	if !fakeVariableName.MatchString(*in.Name) {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "validation failed",
			fieldProblem{Location: "body.name", Message: "expected string to match pattern " + fakeVariableName.String()})
		return
	}
	var errs []fakeRefusal
	if name := *in.Name; name == "PATH" || name == "HOME" || name == "USER" || name == "SHELL" ||
		strings.HasPrefix(name, "MYLAB_") || strings.HasPrefix(name, "DOCKER_") {
		errs = append(errs, fakeRefusal{code: "variable_name_reserved", problem: fieldProblem{Location: "body.name", Message: "is reserved"}})
	}
	errs = append(errs, checkVariableDescription(in.Description)...)
	errs = append(errs, checkScope(in.Scope)...)
	secret := in.Secret != nil && *in.Secret
	if in.Value == nil {
		errs = append(errs, fakeRefusal{code: "validation_failed", problem: fieldProblem{Location: "body.value", Message: "is required"}})
	} else {
		errs = append(errs, checkVariableValue(*in.Value, secret)...)
	}
	if writeRefusals(w, errs) {
		return
	}
	owner := "the project"
	if p == f.platform {
		owner = "the platform"
	}
	switch {
	case len(p.variables) >= fakeMaxVariables:
		writeProblem(w, http.StatusUnprocessableEntity, "variable_limit_reached",
			owner+" has "+strconv.Itoa(fakeMaxVariables)+" variables, the most that it can have")
		return
	case slices.ContainsFunc(p.variables, func(x *fakeVariable) bool { return x.name == *in.Name }):
		writeProblem(w, http.StatusConflict, "variable_name_taken", owner+" has a variable with this name",
			fieldProblem{Location: "body.name", Message: "is taken"})
		return
	}
	now := time.Now()
	x := &fakeVariable{
		name: *in.Name, description: *in.Description, secret: secret, value: *in.Value, version: 1, created: now, updated: now,
	}
	if p == f.platform {
		x.scope = cmp.Or(deref(in.Scope), "every_project")
	}
	p.variables = append(p.variables, x)
	writeJSON(w, http.StatusCreated, x.json(false))
}

// updateVariable answers PATCH /projects/{id}/variables/{name} of x, in the
// API's order: the fields that the request has must be valid, all at once:
// the flag can't turn off, a new value must suit a secret if the variable
// is, or turns, secret, and so must the stored one should the flag turn on
// without one. A value other than the stored one adds 1 to the version,
// and a request that changes nothing leaves the variable as it is, when it
// was updated too. A description of brokenName gets a 500.
func (f *fakeAPI) updateVariable(w http.ResponseWriter, x *fakeVariable, in fakeVariableRequest) {
	if deref(in.Description) == brokenName {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	turnsSecret := !x.secret && in.Secret != nil && *in.Secret
	errs := append(checkVariableDescription(in.Description), checkScope(in.Scope)...)
	if x.secret && in.Secret != nil && !*in.Secret {
		errs = append(errs, fakeRefusal{code: "secret_flag_irreversible", problem: fieldProblem{Location: "body.secret", Message: "can't be turned off"}})
	}
	switch {
	case in.Value != nil:
		errs = append(errs, checkVariableValue(*in.Value, x.secret || turnsSecret)...)
	case turnsSecret && tooShortForSecret(x.value):
		errs = append(errs, fakeRefusal{code: "secret_too_short", problem: fieldProblem{
			Location: "body.secret",
			Message:  "can't be turned on while the value is shorter than 8 characters, without the white space around it: give a longer one with it",
		}})
	}
	if writeRefusals(w, errs) {
		return
	}
	next := *x
	if in.Description != nil {
		next.description = *in.Description
	}
	if turnsSecret {
		next.secret = true
	}
	if in.Value != nil && *in.Value != x.value {
		next.value = *in.Value
		next.version++
	}
	if in.Scope != nil && x.scope != "" {
		next.scope = *in.Scope
	}
	if next != *x {
		next.updated = time.Now()
		*x = next
	}
	writeJSON(w, http.StatusOK, x.json(false))
}
