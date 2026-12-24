package web

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// fakePlaybook is a playbook of a fakeProject.
type fakePlaybook struct {
	id, name, description, content string
	version                        int64
	created, updated               time.Time
	// managed is a playbook that git manages (GIT-02), which the API
	// refuses to change or delete; detached one that came from git, and
	// that a user detached; and missing one whose file is gone from git.
	managed, detached, missing bool
	// bindingID is the binding of a playbook from git: b-0001 when it's "".
	bindingID string
	// platformOnly are a platform playbook's platform_only_variables, sorted,
	// separated by commas, or "" for none (RES-10).
	platformOnly string
}

// declared returns a platform playbook's platform_only_variables.
func (p *fakePlaybook) declared() []string {
	if p.platformOnly == "" {
		return []string{}
	}
	return strings.Split(p.platformOnly, ",")
}

// fakeManagedByGit is the detail of the API's 409 managed_by_git.
const fakeManagedByGit = "the playbook is managed by git: change its file in the repository, or detach the playbook first"

// fakeMaxContentBytes is the most bytes that a playbook's content may have.
const fakeMaxContentBytes = 1 << 20

// fakeReference is how a playbook references a variable, in the fake: the
// API takes mylab_vars['NAME'] and mylab_vars["NAME"] too.
var fakeReference = regexp.MustCompile(`mylab_vars\.([A-Z_][A-Z0-9_]*)`)

// fakeLocalhost is the error of a play that targets localhost, which the
// API refuses.
const fakeLocalhost = "targets localhost, which is the master itself: plays run only on the project's servers"

// fakeRefLocation is the location of every reference to a variable, in the
// fake: the API's is that of the string that has it.
const fakeRefLocation = `content[0].tasks[0]["ansible.builtin.debug"].msg`

// fakeValidation is what the fake's validation of a playbook found.
type fakeValidation struct {
	errors     []map[string]any
	references []fakeRef
}

// fakeRef is a reference to a variable, at its position.
type fakeRef struct {
	name         string
	line, column int
}

// problem returns a problem as the API shows it.
func problem(location, message string, line, column int) map[string]any {
	return map[string]any{"location": location, "message": message, "line": line, "column": column}
}

// validateFake validates content as the API does, in part: a playbook is a
// list of plays, which starts with "- "; a play may not target localhost,
// which is an error at the host's position; and each mylab_vars.NAME is a
// reference to the variable NAME, at its position.
func validateFake(content string) fakeValidation {
	return validateFakeOn(content, false)
}

// validateFakeOn is validateFake, but for a platform playbook, whose plays
// may target localhost, if onMaster.
func validateFakeOn(content string, onMaster bool) fakeValidation {
	var v fakeValidation
	if strings.TrimSpace(content) == "" {
		v.errors = append(v.errors, problem("content", "is empty: a playbook is a list of plays", 1, 1))
		return v
	}
	if !strings.HasPrefix(content, "- ") {
		v.errors = append(v.errors, problem("content", "must be a list of plays", 1, 1))
		return v
	}
	for i, line := range strings.Split(content, "\n") {
		if _, host, ok := strings.Cut(line, "hosts: "); ok && !onMaster && strings.TrimSpace(host) == "localhost" {
			col := utf8.RuneCountInString(line[:strings.Index(line, "localhost")]) + 1
			v.errors = append(v.errors, problem("content[0].hosts", fakeLocalhost, i+1, col))
		}
		for _, m := range fakeReference.FindAllStringSubmatchIndex(line, -1) {
			v.references = append(v.references, fakeRef{
				name: line[m[2]:m[3]], line: i + 1, column: utf8.RuneCountInString(line[:m[0]]) + 1,
			})
		}
	}
	return v
}

// variables returns the names of the variables that v's references are
// to, sorted, each once.
func (v fakeValidation) variables() []string {
	names := []string{}
	for _, ref := range v.references {
		if !slices.Contains(names, ref.name) {
			names = append(names, ref.name)
		}
	}
	slices.Sort(names)
	return names
}

// summary returns p as the API lists a playbook.
func (p *fakePlaybook) summary() map[string]any {
	sum := sha256.Sum256([]byte(p.content))
	return map[string]any{
		"id": p.id, "name": p.name, "description": p.description, "content_hash": hex.EncodeToString(sum[:]),
		"version": p.version, "created_at": p.created, "created_by": "u-creator", "updated_at": p.updated,
		"updated_by": "u-creator", "managed_by_git": p.managed, "missing_from_git": p.missing,
	}
}

// json returns p as the API returns a playbook alone.
func (p *fakePlaybook) json() map[string]any {
	j := p.summary()
	j["content"] = p.content
	j["variables_referenced"] = validateFake(p.content).variables()
	j["git"] = nil
	if p.managed || p.detached {
		j["git"] = map[string]any{"binding_id": cmp.Or(p.bindingID, "b-0001"), "path": "projects/lab/playbooks/" + p.name + ".yml",
			"commit": "9fceb02d0ae598e95dc970b74767f19372d61af8", "subject": "Add a playbook", "detached": p.detached}
	}
	return j
}

// gitActionLocked answers POST …/detach and …/attach of pb, as the API
// does: one that didn't come from git is a 409 playbook_not_from_git.
func gitActionLocked(w http.ResponseWriter, pb *fakePlaybook, action string) {
	switch {
	case !pb.managed && !pb.detached:
		writeProblem(w, http.StatusConflict, "playbook_not_from_git", "the playbook didn't come from git, or its binding was deleted")
		return
	case action == "detach":
		pb.managed, pb.detached = false, true
	default:
		pb.managed, pb.detached = true, false
	}
	writeJSON(w, http.StatusOK, pb.json())
}

// addPlaybook adds to p a playbook named name, with content, created at
// fakeCreated, and returns it.
func (f *fakeAPI) addPlaybook(p *fakeProject, name, content string) *fakePlaybook {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	pb := &fakePlaybook{
		id: fmt.Sprintf("pb-%04d", f.nextID), name: name, content: content, version: 1, created: fakeCreated, updated: fakeCreated,
	}
	p.playbooks = append(p.playbooks, pb)
	return pb
}

// fakePlaybookRequest is the body of the playbooks' operations, whose
// fields are each nil when they're missing.
type fakePlaybookRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	Content     *string `json:"content"`
	// PlatformOnlyVariables are a platform playbook's (RES-10).
	PlatformOnlyVariables *[]string `json:"platform_only_variables"`
}

// platformOnlyOf returns the names as a fakePlaybook keeps them, sorted and
// joined, or the API's problems with them.
func platformOnlyOf(names []string) (string, []fieldProblem) {
	var problems []fieldProblem
	for i, name := range names {
		if !fakeVariableName.MatchString(name) {
			problems = append(problems, fieldProblem{Location: "body.platform_only_variables[" + strconv.Itoa(i) + "]",
				Message: "isn't a variable's name: 1 to 128 upper-case letters, digits and underscores, not starting with a digit, and not reserved"})
		}
	}
	return strings.Join(slices.Compact(slices.Sorted(slices.Values(names))), ","), problems
}

// servePlaybooks answers the operations of the playbooks of the project
// with projectID, of the user with email, below /projects/{id}/playbooks:
// GET and POST of the list, POST of validate, and GET, PATCH and DELETE of
// a playbook. As the API does, it checks first that the user sees the
// project, which is a 404 otherwise, and holds the operation's
// permission; then that the playbook exists in the project; and then the
// operation.
func (f *fakeAPI) servePlaybooks(w http.ResponseWriter, r *http.Request, email, projectID, rest string, body []byte) {
	ops := map[string]string{}
	switch {
	case rest == "":
		ops = map[string]string{http.MethodGet: "playbooks.read", http.MethodPost: "playbooks.create"}
	case rest == "validate":
		ops = map[string]string{http.MethodPost: "playbooks.read"}
	case !strings.Contains(rest, "/"):
		ops = map[string]string{http.MethodGet: "playbooks.read", http.MethodPatch: "playbooks.update", http.MethodDelete: "playbooks.delete"}
	case strings.HasSuffix(rest, "/detach") || strings.HasSuffix(rest, "/attach"):
		ops = map[string]string{http.MethodPost: "playbooks.update"}
	}
	need, ok := ops[r.Method]
	if !ok {
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	var in fakePlaybookRequest
	if len(body) > 0 {
		_ = json.Unmarshal(body, &in)
	}
	p := f.visibleProjectLocked(email, projectID)
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case !slices.Contains(f.projectPermissionsLocked(email, p), need):
		writePermissionDenied(w, need)
		return
	case rest == "" && r.Method == http.MethodGet:
		items := []map[string]any{}
		for _, pb := range p.playbooks {
			items = append(items, pb.summary())
		}
		writePage(w, r, items)
		return
	case rest == "":
		f.createPlaybook(w, p, in)
		return
	case rest == "validate":
		f.validatePlaybook(w, p, in)
		return
	}
	id, action, _ := strings.Cut(rest, "/")
	i := slices.IndexFunc(p.playbooks, func(pb *fakePlaybook) bool { return pb.id == id })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "playbook_not_found", "the playbook doesn't exist")
		return
	}
	pb := p.playbooks[i]
	switch {
	case action != "":
		gitActionLocked(w, pb, action)
	case r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, pb.json())
	case pb.managed:
		writeProblem(w, http.StatusConflict, "managed_by_git", fakeManagedByGit)
	case r.Method == http.MethodPatch:
		f.updatePlaybook(w, p, pb, in)
	case len(f.jobsUsingLocked(jobKindProject, pb.id)) > 0:
		writeProblem(w, http.StatusConflict, "playbook_has_jobs",
			"the playbook can't be deleted while jobs run it: delete the jobs, or change their playbook, first",
			f.jobsUsingLocked(jobKindProject, pb.id)...)
	default:
		p.playbooks = slices.Delete(p.playbooks, i, i+1)
		w.WriteHeader(http.StatusNoContent)
	}
}

// checkPlaybookFields returns the problems of a playbook's fields that the
// request has, as the API checks them, all at once.
func checkPlaybookFields(in fakePlaybookRequest) []fieldProblem {
	var problems []fieldProblem
	if in.Name != nil {
		switch name := strings.TrimSpace(*in.Name); {
		case name == "":
			problems = append(problems, fieldProblem{Location: "body.name", Message: "is empty"})
		case utf8.RuneCountInString(name) > 100:
			problems = append(problems, fieldProblem{Location: "body.name", Message: "is longer than 100 characters"})
		}
	}
	if in.Description != nil && utf8.RuneCountInString(*in.Description) > 10000 {
		problems = append(problems, fieldProblem{Location: "body.description", Message: "is longer than 10000 characters"})
	}
	if in.Content != nil && len(*in.Content) > fakeMaxContentBytes {
		problems = append(problems, fieldProblem{
			Location: "body.content", Message: "is longer than " + strconv.Itoa(fakeMaxContentBytes) + " bytes",
		})
	}
	return problems
}

// writeInvalid answers the errors of a playbook of p that the validation
// found, if there are any, as the API does: a 422 playbook_invalid. It reports
// whether it answered.
func (f *fakeAPI) writeInvalid(w http.ResponseWriter, p *fakeProject, content string) bool {
	errs := validateFakeOn(content, p == f.platform).errors
	if len(errs) == 0 {
		return false
	}
	problems := make([]fieldProblem, len(errs))
	for i, e := range errs {
		problems[i] = fieldProblem{
			Location: e["location"].(string), Message: e["message"].(string), Line: e["line"].(int), Column: e["column"].(int),
		}
	}
	writeProblem(w, http.StatusUnprocessableEntity, "playbook_invalid", "the playbook is invalid", problems...)
	return true
}

// createPlaybook answers POST /projects/{id}/playbooks of p, in the API's
// order: the fields, all at once; then the content's validation; then the
// name must be free. A name of brokenName gets a 500.
func (f *fakeAPI) createPlaybook(w http.ResponseWriter, p *fakeProject, in fakePlaybookRequest) {
	if deref(in.Name) == brokenName {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	require(&in.Name, &in.Description, &in.Content)
	if problems := checkPlaybookFields(in); len(problems) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", problems...)
		return
	}
	if f.writeInvalid(w, p, *in.Content) {
		return
	}
	name := strings.TrimSpace(*in.Name)
	if slices.ContainsFunc(p.playbooks, func(pb *fakePlaybook) bool { return pb.name == name }) {
		writeProblem(w, http.StatusConflict, "playbook_name_taken", "the project has a playbook with this name",
			fieldProblem{Location: "body.name", Message: "is taken"})
		return
	}
	var names []string
	if in.PlatformOnlyVariables != nil {
		names = *in.PlatformOnlyVariables
	}
	declared, problems := platformOnlyOf(names)
	if len(problems) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", problems...)
		return
	}
	f.nextID++
	now := time.Now()
	pb := &fakePlaybook{
		id: fmt.Sprintf("pb-%04d", f.nextID), name: name, description: *in.Description, content: *in.Content,
		version: 1, created: now, updated: now, platformOnly: declared,
	}
	p.playbooks = append(p.playbooks, pb)
	writeJSON(w, http.StatusCreated, f.playbookJSON(p, pb))
}

// updatePlaybook answers PATCH /projects/{id}/playbooks/{playbook_id} of pb,
// in p, in the API's order, as createPlaybook does: content other than the
// stored one adds 1 to the version.
func (f *fakeAPI) updatePlaybook(w http.ResponseWriter, p *fakeProject, pb *fakePlaybook, in fakePlaybookRequest) {
	if deref(in.Description) == brokenName {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	if problems := checkPlaybookFields(in); len(problems) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", problems...)
		return
	}
	if in.Content != nil && f.writeInvalid(w, p, *in.Content) {
		return
	}
	next := *pb
	if in.Name != nil {
		next.name = strings.TrimSpace(*in.Name)
		if slices.ContainsFunc(p.playbooks, func(o *fakePlaybook) bool { return o != pb && o.name == next.name }) {
			writeProblem(w, http.StatusConflict, "playbook_name_taken", "the project has a playbook with this name",
				fieldProblem{Location: "body.name", Message: "is taken"})
			return
		}
	}
	if in.Description != nil {
		next.description = *in.Description
	}
	if in.Content != nil && *in.Content != pb.content {
		next.content = *in.Content
		next.version++
	}
	if in.PlatformOnlyVariables != nil {
		declared, problems := platformOnlyOf(*in.PlatformOnlyVariables)
		if len(problems) > 0 {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", problems...)
			return
		}
		next.platformOnly = declared
	}
	if next != *pb {
		next.updated = time.Now()
		*pb = next
	}
	writeJSON(w, http.StatusOK, f.playbookJSON(p, pb))
}

// validatePlaybook answers POST /projects/{id}/playbooks/validate of p: what
// the validation found, with a warning at each reference to a variable
// that p doesn't have.
func (f *fakeAPI) validatePlaybook(w http.ResponseWriter, p *fakeProject, in fakePlaybookRequest) {
	require(&in.Content)
	if problems := checkPlaybookFields(fakePlaybookRequest{Content: in.Content}); len(problems) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", problems...)
		return
	}
	v := validateFake(*in.Content)
	missing, warnings := []string{}, []map[string]any{}
	for _, ref := range v.references {
		if x, _ := f.variableIn(p, ref.name); x != nil {
			continue
		}
		if !slices.Contains(missing, ref.name) {
			missing = append(missing, ref.name)
		}
		warnings = append(warnings, problem(fakeRefLocation, "references the variable "+ref.name+
			", which neither the project nor the platform has: create it before running the playbook", ref.line, ref.column))
	}
	slices.Sort(missing)
	errs := v.errors
	if errs == nil {
		errs = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"valid": len(v.errors) == 0, "errors": errs, "warnings": warnings,
		"variables_referenced": v.variables(), "variables_missing": missing,
	})
}
