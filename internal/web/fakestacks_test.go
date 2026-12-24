package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// fakeStack is a stack of a fakeProject, with its revisions, numbered from
// 1, in order.
type fakeStack struct {
	id, name, description string
	revisions             []*fakeRevision
	// deployed makes its delete a 409 stack_deployed, and deploying one
	// a 409 deployment_in_progress.
	deployed, deploying bool
	// managed is a stack that git manages (GIT-03), which the API refuses
	// to change or delete.
	managed bool
	// git is where git keeps a stack from git, managed or detached.
	git fakeGitSource
	// preview is what a preview of a deploy answers, when it's set: its
	// services, objects and warnings, which the tests set; nil previews
	// each service of the latest revision as unchanged (UI-58).
	preview map[string]any
}

// previewStackLocked answers POST …/stacks/{id}/preview of st, in p, for
// its latest revision (DEP-09): the file's errors, as a 422 stack_invalid,
// its missing variables, a 503 cluster_unavailable when p's cluster is
// down, and a 504 worker_timeout when p.previewTimeout; else what
// st.preview says, or each service unchanged.
func (f *fakeAPI) previewStackLocked(w http.ResponseWriter, p *fakeProject, st *fakeStack) {
	rev := st.latest()
	report := f.compose(p, rev.content)
	if writeStackInvalid(w, report) {
		return
	}
	if missing := report["variables_missing"].([]string); len(missing) > 0 {
		fields := make([]fieldProblem, len(missing))
		for i, name := range missing {
			fields[i] = fieldProblem{Location: "variables[" + strconv.Itoa(i) + "].name", Message: name}
		}
		writeProblem(w, http.StatusUnprocessableEntity, "variables_missing", "neither the project nor the platform has the variables …", fields...)
		return
	}
	switch {
	case p.clusterDown:
		writeProblem(w, http.StatusServiceUnavailable, "cluster_unavailable",
			"no worker of a server whose cluster role is manager is connected, with control available")
		return
	case p.previewTimeout:
		writeProblem(w, http.StatusGatewayTimeout, "worker_timeout", "the worker didn't answer within 30 seconds")
		return
	}
	services := []map[string]any{}
	for _, name := range report["services"].([]string) {
		services = append(services, map[string]any{
			"name": st.name + "_" + name, "action": "unchanged", "restart": "no", "reasons": []string{}, "changes": []map[string]any{},
			"image": map[string]any{"image": "nginx", "running": "nginx", "running_digest": nil, "digest": nil, "tag_moved": false, "error": nil},
		})
	}
	pv := map[string]any{
		"stack_id": st.id, "revision_number": rev.number, "observed_at": fakeCreated, "services": services,
		"networks": []map[string]any{}, "configs": []map[string]any{}, "secrets": []map[string]any{}, "warnings": []string{},
	}
	for k, v := range st.preview {
		pv[k] = v
	}
	writeJSON(w, http.StatusOK, pv)
}

// fakeStackManagedByGit is the detail of the API's 409 managed_by_git about
// a stack.
const fakeStackManagedByGit = "the stack is managed by git: change its file in the repository, or detach the stack first"

// fakeRevision is a revision of a fakeStack.
type fakeRevision struct {
	number      int64
	description string
	content     string
	source      string
	// commit is the commit that a revision of the source git came from.
	commit       string
	restoredFrom int64
	created      time.Time
}

func (st *fakeStack) latest() *fakeRevision { return st.revisions[len(st.revisions)-1] }

// json returns rev, of st, as the API shows a revision, with its content
// if detail.
func (rev *fakeRevision) json(st *fakeStack, detail bool) map[string]any {
	var restored any
	if rev.restoredFrom > 0 {
		restored = rev.restoredFrom
	}
	j := map[string]any{
		"id": fmt.Sprintf("%s-rev-%04d", st.id, rev.number), "number": rev.number, "description": rev.description,
		"content_type": "application/compose+yaml", "content_hash": hashOf(rev.content), "source": rev.source,
		"source_reference": nil, "restored_from": restored, "created_at": rev.created, "created_by": "u-admin", "git": nil,
	}
	if rev.commit != "" {
		j["git"] = map[string]any{"commit": rev.commit, "subject": rev.description}
	}
	if detail {
		j["content"] = rev.content
	}
	return j
}

// json returns st as the API shows a stack, with its latest revision's
// content if detail.
func (st *fakeStack) json(detail bool) map[string]any {
	l := st.latest()
	j := map[string]any{
		"id": st.id, "name": st.name, "description": st.description,
		"latest_revision": map[string]any{
			"number": l.number, "content_hash": hashOf(l.content), "created_at": l.created, "created_by": "u-admin",
		},
		"created_at": fakeCreated, "created_by": "u-admin", "updated_at": l.created, "updated_by": "u-admin",
	}
	st.git.into(j, st.managed, "projects/lab/"+st.name+"/compose.yaml")
	if detail {
		j["content"] = l.content
	}
	return j
}

// addRevision adds to st a revision with content, from source, and
// returns it.
func (st *fakeStack) addRevision(content, description, source string, restoredFrom int64) *fakeRevision {
	rev := &fakeRevision{
		number: int64(len(st.revisions)) + 1, description: description, content: content, source: source,
		restoredFrom: restoredFrom, created: fakeCreated.Add(time.Duration(len(st.revisions)) * time.Hour),
	}
	st.revisions = append(st.revisions, rev)
	return rev
}

// addStack adds to p a stack named name, with revision 1 of content, and
// returns it.
func (f *fakeAPI) addStack(p *fakeProject, name, content string) *fakeStack {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addStackLocked(p, name, "", content, "")
}

func (f *fakeAPI) addStackLocked(p *fakeProject, name, description, content, revision string) *fakeStack {
	f.nextID++
	st := &fakeStack{id: fmt.Sprintf("stack-%04d", f.nextID), name: name, description: description}
	st.addRevision(content, revision, "api", 0)
	p.stacks = append(p.stacks, st)
	return st
}

// stackName is the form of a stack's name.
var stackName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,22}[a-z0-9])?$`)

// fakeVariableRef matches a reference to a variable in a Compose file.
var fakeVariableRef = regexp.MustCompile(`\$\{([A-Z_][A-Z0-9_]*)\}`)

// compose validates content as the API does a part of: it needs services,
// refuses build at its position, warns of container_name, which Swarm
// ignores, and of variables that neither p nor the platform has, and lists
// the services, images and variables.
func (f *fakeAPI) compose(p *fakeProject, content string) map[string]any {
	errs, warnings := []map[string]any{}, []map[string]any{}
	services, images := []string{}, []string{}
	refs, missing := []map[string]any{}, []string{}
	problem := func(list *[]map[string]any, location string, line, column int, message string) {
		*list = append(*list, map[string]any{"location": location, "line": line, "column": column, "message": message})
	}
	if !strings.Contains(content, "services:") {
		problem(&errs, "services", 1, 1, "the file has no services: give services a mapping of at least one")
	}
	service := ""
	for i, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))
		switch {
		case indent == 2 && strings.HasSuffix(trimmed, ":"):
			service = strings.TrimSuffix(trimmed, ":")
			services = append(services, service)
		case strings.HasPrefix(trimmed, "image:"):
			images = append(images, strings.TrimSpace(strings.TrimPrefix(trimmed, "image:")))
		case strings.HasPrefix(trimmed, "build:"):
			problem(&errs, "services."+service+".build", i+1, indent+1, "the servers build nothing: build and push the image, then set image")
		case strings.HasPrefix(trimmed, "container_name:"):
			problem(&warnings, "services."+service+".container_name", i+1, indent+1,
				"container_name isn't supported by docker stack deploy, which ignores it")
		}
		for _, m := range fakeVariableRef.FindAllStringSubmatchIndex(line, -1) {
			name := line[m[2]:m[3]]
			refs = append(refs, map[string]any{"name": name, "usage": "interpolation", "required": true})
			if x, _ := f.variableIn(p, name); x == nil {
				missing = append(missing, name)
				problem(&warnings, "services."+service, i+1, m[0]+1, "neither the project nor the platform has the variable "+name+": deploying fails until one does")
			}
		}
	}
	return map[string]any{
		"valid": len(errs) == 0, "errors": errs, "warnings": warnings, "services": services, "images": images,
		"variables_referenced": refs, "variables_missing": missing,
	}
}

// writeStackInvalid answers the 422 stack_invalid of report's errors, if
// it has some, and reports whether it did.
func writeStackInvalid(w http.ResponseWriter, report map[string]any) bool {
	if report["valid"] == true {
		return false
	}
	var errs []fieldProblem
	for _, e := range report["errors"].([]map[string]any) {
		errs = append(errs, fieldProblem{Location: e["location"].(string), Message: e["message"].(string), Line: e["line"].(int), Column: e["column"].(int)})
	}
	writeProblem(w, http.StatusUnprocessableEntity, "stack_invalid",
		"the Compose file is invalid: the errors say where and why", errs...)
	return true
}

// fakeStackRequest is the body of the stacks' posts.
type fakeStackRequest struct {
	Name                string  `json:"name"`
	Description         *string `json:"description"`
	Content             *string `json:"content"`
	RevisionDescription string  `json:"revision_description"`
	BaseRevision        int64   `json:"base_revision"`
	StackName           string  `json:"stack_name"`
}

// serveStacks answers the operations of the stacks of the project with
// projectID, of the user with email, below /projects/{id}/stacks, as the
// API does, each with its permission: the list, create, validate, a
// stack's GET, PATCH and DELETE, its revisions, one revision, a new one,
// and restore.
func (f *fakeAPI) serveStacks(w http.ResponseWriter, r *http.Request, email, projectID, rest string, body []byte) {
	parts := strings.Split(rest, "/")
	if rest == "" {
		parts = nil
	}
	var perm string
	switch {
	case len(parts) == 0 && r.Method == http.MethodGet, len(parts) == 1 && parts[0] == "validate" && r.Method == http.MethodPost,
		len(parts) == 1 && r.Method == http.MethodGet, len(parts) == 2 && parts[1] == "revisions" && r.Method == http.MethodGet,
		len(parts) == 3 && parts[1] == "revisions" && r.Method == http.MethodGet:
		perm = "stacks.read"
	case len(parts) == 0 && r.Method == http.MethodPost:
		perm = "stacks.create"
	case len(parts) == 1 && r.Method == http.MethodPatch, len(parts) == 2 && parts[1] == "revisions" && r.Method == http.MethodPost,
		len(parts) == 4 && parts[1] == "revisions" && parts[3] == "restore" && r.Method == http.MethodPost,
		len(parts) == 2 && (parts[1] == "detach" || parts[1] == "attach") && r.Method == http.MethodPost:
		perm = "stacks.update"
	case len(parts) == 1 && r.Method == http.MethodDelete:
		perm = "stacks.delete"
	case len(parts) == 2 && parts[1] == "deployments" && r.Method == http.MethodGet:
		perm = "deployments.read"
	case len(parts) == 2 && (parts[1] == "deployments" || parts[1] == "preview") && r.Method == http.MethodPost:
		perm = "deployments.create"
	case len(parts) == 2 && parts[1] == "undeploy" && r.Method == http.MethodPost:
		perm = "stacks.undeploy"
	default:
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	p := f.visibleProjectLocked(email, projectID)
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case !slices.Contains(f.projectPermissionsLocked(email, p), perm):
		writePermissionDenied(w, perm)
		return
	}
	var in fakeStackRequest
	if len(parts) == 2 && parts[1] == "preview" {
		i := slices.IndexFunc(p.stacks, func(st *fakeStack) bool { return st.id == parts[0] })
		if i < 0 {
			writeProblem(w, http.StatusNotFound, "stack_not_found", "the stack doesn't exist")
			return
		}
		f.previewStackLocked(w, p, p.stacks[i])
		return
	}
	if len(parts) == 2 && (parts[1] == "deployments" || parts[1] == "undeploy") {
		i := slices.IndexFunc(p.stacks, func(st *fakeStack) bool { return st.id == parts[0] })
		if i < 0 {
			writeProblem(w, http.StatusNotFound, "stack_not_found", "the stack doesn't exist")
			return
		}
		f.serveStackDeployments(w, r, p, p.stacks[i], parts[1], body,
			slices.Contains(f.projectPermissionsLocked(email, p), "deployments.cancel"))
		return
	}
	if len(body) > 0 && json.Unmarshal(body, &in) != nil {
		writeProblem(w, http.StatusBadRequest, "malformed_body", "the body isn't JSON")
		return
	}
	content := ""
	if in.Content != nil {
		content = *in.Content
		if len(content) > 256<<10 {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
				fieldProblem{Location: "body.content", Message: "is longer than 262144 bytes"})
			return
		}
	}
	switch {
	case len(parts) == 0 && r.Method == http.MethodGet:
		var items []map[string]any
		for _, st := range p.stacks {
			items = append(items, st.json(false))
		}
		writePage(w, r, items)
		return
	case len(parts) == 0:
		switch {
		case !stackName.MatchString(in.Name):
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
				fieldProblem{Location: "body.name", Message: "isn't 1 to 24 lower-case letters, digits and hyphens, starting and ending with a letter or a digit"})
			return
		case slices.ContainsFunc(p.stacks, func(st *fakeStack) bool { return st.name == in.Name }):
			writeProblem(w, http.StatusConflict, "stack_name_taken", "the project has a stack with this name",
				fieldProblem{Location: "body.name", Message: "is taken"})
			return
		case writeStackInvalid(w, f.compose(p, content)):
			return
		}
		description := ""
		if in.Description != nil {
			description = *in.Description
		}
		st := f.addStackLocked(p, in.Name, description, content, in.RevisionDescription)
		writeJSON(w, http.StatusCreated, st.json(true))
		return
	case parts[0] == "validate":
		writeJSON(w, http.StatusOK, f.compose(p, content))
		return
	}
	i := slices.IndexFunc(p.stacks, func(st *fakeStack) bool { return st.id == parts[0] })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "stack_not_found", "the stack doesn't exist")
		return
	}
	st := p.stacks[i]
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, st.json(true))
	case len(parts) == 2 && (parts[1] == "detach" || parts[1] == "attach"):
		if !st.git.gitAction(w, &st.managed, parts[1]) {
			return
		}
		writeJSON(w, http.StatusOK, st.json(true))
	case st.managed && (len(parts) == 1 || len(parts) == 2 && parts[1] == "revisions" && r.Method == http.MethodPost):
		writeProblem(w, http.StatusConflict, "managed_by_git", fakeStackManagedByGit)
	case len(parts) == 1 && r.Method == http.MethodPatch:
		if in.Description != nil {
			st.description = *in.Description
		}
		writeJSON(w, http.StatusOK, st.json(false))
	case len(parts) == 1:
		switch {
		case st.deploying || p.activeDeployment(st) != nil:
			writeProblem(w, http.StatusConflict, "deployment_in_progress", "a deployment of the stack is queued or running")
		case st.deployed || p.mayBeDeployed(st):
			writeProblem(w, http.StatusConflict, "stack_deployed", "the stack may be deployed: undeploy it first")
		default:
			p.stacks = slices.Delete(p.stacks, i, i+1)
			w.WriteHeader(http.StatusNoContent)
		}
	case len(parts) == 2 && r.Method == http.MethodGet:
		var items []map[string]any
		for _, rev := range slices.Backward(st.revisions) {
			items = append(items, rev.json(st, false))
		}
		writeOrderedPage(w, r, items, "id", true)
	case len(parts) == 2:
		switch {
		case in.BaseRevision != 0 && in.BaseRevision != st.latest().number:
			writeProblem(w, http.StatusConflict, "revision_conflict", "base_revision isn't the latest revision",
				fieldProblem{Location: "body.base_revision", Message: "isn't the latest revision, " + strconv.FormatInt(st.latest().number, 10)})
		case content == st.latest().content:
			writeProblem(w, http.StatusConflict, "revision_unchanged", "the content is the latest revision's")
		case writeStackInvalid(w, f.compose(p, content)):
		default:
			description := ""
			if in.Description != nil {
				description = *in.Description
			}
			writeJSON(w, http.StatusCreated, st.addRevision(content, description, "api", 0).json(st, true))
		}
	default:
		n, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || n < 1 || n > int64(len(st.revisions)) {
			writeProblem(w, http.StatusNotFound, "revision_not_found", "the stack has no revision with this number")
			return
		}
		rev := st.revisions[n-1]
		if len(parts) == 3 {
			writeJSON(w, http.StatusOK, rev.json(st, true))
			return
		}
		if rev.content == st.latest().content {
			writeProblem(w, http.StatusConflict, "revision_unchanged", "the content is the latest revision's")
			return
		}
		description := ""
		if in.Description != nil {
			description = *in.Description
		}
		var restore fakeDeployRequest
		_ = json.Unmarshal(body, &restore)
		if restore.Deploy {
			if !slices.Contains(f.projectPermissionsLocked(email, p), "deployments.create") {
				writePermissionDenied(w, "deployments.create")
				return
			}
			f.restoreAndDeploy(w, r, p, st, rev, description)
			return
		}
		restored := st.addRevision(rev.content, description, "restore", n)
		writeJSON(w, http.StatusCreated, map[string]any{"revision": restored.json(st, true), "deployment": nil})
	}
}
