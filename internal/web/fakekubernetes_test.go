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

// fakeNamespace is a namespace of a fakeProject (K8S-04).
type fakeNamespace struct {
	id, name, description string
	// inCluster is whether the cluster has it, or nil when no worker
	// could say.
	inCluster *bool
	// broken makes its GET answer 500, as when the API fails.
	broken bool
}

// json returns ns as the API lists a namespace, or, in p, with whether the
// cluster has it and the resources that use it, if detail.
func (ns *fakeNamespace) json(p *fakeProject, detail bool) map[string]any {
	j := map[string]any{
		"id": ns.id, "name": ns.name, "description": ns.description, "created_at": fakeCreated, "created_by": "u-admin",
		"updated_at": fakeCreated, "updated_by": "u-admin",
	}
	if detail {
		users := []map[string]any{}
		for _, res := range p.resourcesIn(ns.name) {
			users = append(users, map[string]any{"id": res.id, "name": res.name})
		}
		j["in_cluster"], j["resources"] = ns.inCluster, users
	}
	return j
}

// fakeResource is a resource of a fakeProject (K8S-05), with its revisions,
// numbered from 1, in order.
type fakeResource struct {
	id, name, description, namespace string
	revisions                        []*fakeRevision
	// preview is what a preview answers, when it's set: the objects, and
	// pruned and kept, which the tests set; nil previews every object as
	// created.
	preview map[string]any
	// broken makes its GET answer 500, as when the API fails.
	broken bool
	// missing are the CRDs that the cluster keeps though the latest
	// revision no longer has them (K8S-14), and unmanaged the
	// cluster-scoped objects that the cluster has without mylab's labels,
	// which a deploy adopts, or refuses.
	missing   []fakeObject
	unmanaged []string
	// managed is a resource that git manages (GIT-03), which the API
	// refuses to change or delete.
	managed bool
	// git is where git keeps a resource from git, managed or detached.
	git fakeGitSource
}

// fakeResourceManagedByGit is the detail of the API's 409 managed_by_git
// about a resource.
const fakeResourceManagedByGit = "the resource is managed by git: change its file in the repository, or detach the resource first"

func (res *fakeResource) latest() *fakeRevision { return res.revisions[len(res.revisions)-1] }

// fakeObject is an object of a resource's file, as the fake reads it.
type fakeObject struct {
	group, version, kind, namespace, name string
	line                                  int
}

func (o fakeObject) json() map[string]any {
	return map[string]any{"group": o.group, "version": o.version, "kind": o.kind, "namespace": o.namespace, "name": o.name, "missing": false}
}

// fakeClusterScoped are the cluster-scoped kinds that the fake knows, but
// Namespace (K8S-14).
var fakeClusterScoped = map[string]bool{"CustomResourceDefinition": true, "ClusterRole": true, "PersistentVolume": true}

// objectsOf reads the objects of content, a YAML file of documents
// separated by ---, as the fake understands one: each document's top-level
// apiVersion and kind, and its metadata's name and namespace, or ns.
func objectsOf(content, ns string) []fakeObject {
	var objs []fakeObject
	var cur *fakeObject
	inMetadata := false
	flush := func() {
		if cur != nil && cur.kind != "" {
			if cur.namespace == "" && !fakeClusterScoped[cur.kind] {
				cur.namespace = ns
			}
			objs = append(objs, *cur)
		}
		cur = nil
	}
	for i, line := range strings.Split(content, "\n") {
		if strings.TrimSpace(line) == "---" {
			flush()
			continue
		}
		if cur == nil {
			cur = &fakeObject{line: i + 1}
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		key, value, _ := strings.Cut(strings.TrimSpace(line), ":")
		value = strings.TrimSpace(value)
		switch {
		case indent == 0 && key == "apiVersion":
			cur.group, cur.version, _ = strings.Cut(value, "/")
			if cur.version == "" {
				cur.group, cur.version = "", value
			}
		case indent == 0 && key == "kind":
			cur.kind = value
		case indent == 0:
			inMetadata = key == "metadata"
		case indent == 2 && inMetadata && key == "name":
			cur.name = value
		case indent == 2 && inMetadata && key == "namespace":
			cur.namespace = value
		}
	}
	flush()
	return objs
}

// resourcesIn returns p's resources whose latest revisions have an object
// in the namespace name.
func (p *fakeProject) resourcesIn(name string) []*fakeResource {
	var out []*fakeResource
	for _, res := range p.resources {
		if slices.ContainsFunc(objectsOf(res.latest().content, res.namespace), func(o fakeObject) bool { return o.namespace == name }) {
			out = append(out, res)
		}
	}
	return out
}

// revisionJSON returns rev, of res, as the API shows a resource's revision,
// with its content if detail.
func (res *fakeResource) revisionJSON(rev *fakeRevision, detail bool) map[string]any {
	j := rev.json(&fakeStack{id: res.id}, detail)
	j["content_type"] = "application/vnd.mylab.kubernetes+yaml"
	delete(j, "source_reference")
	return j
}

// savedRevisionJSON returns rev, of res, as the API answers a restore of a
// resource's revision: the revision, with its deployment d, or null
// without (#253).
func (res *fakeResource) savedRevisionJSON(rev *fakeRevision, d *fakeDeployment) map[string]any {
	j := res.revisionJSON(rev, true)
	j["deployment"] = nil
	if d != nil {
		j["deployment"] = d.json()
	}
	return j
}

// json returns res as the API shows a resource, with its latest revision's
// content and objects if detail.
func (res *fakeResource) json(detail bool) map[string]any {
	l := res.latest()
	j := map[string]any{
		"id": res.id, "name": res.name, "description": res.description, "namespace": res.namespace,
		"latest_revision": map[string]any{
			"number": l.number, "content_hash": hashOf(l.content), "created_at": l.created, "created_by": "u-admin",
		},
		"created_at": fakeCreated, "created_by": "u-admin", "updated_at": l.created, "updated_by": "u-admin",
	}
	res.git.into(j, res.managed, "projects/shop/"+res.namespace+"/"+res.name+".yaml")
	if detail {
		objs := []map[string]any{}
		for _, o := range objectsOf(l.content, res.namespace) {
			objs = append(objs, o.json())
		}
		for _, o := range res.missing {
			m := o.json()
			m["missing"] = true
			objs = append(objs, m)
		}
		j["content"], j["objects"] = l.content, objs
	}
	return j
}

// addRevision adds to res a revision with content, from source, and
// returns it.
func (res *fakeResource) addRevision(content, description, source string, restoredFrom int64) *fakeRevision {
	rev := &fakeRevision{
		number: int64(len(res.revisions)) + 1, description: description, content: content, source: source,
		restoredFrom: restoredFrom, created: fakeCreated.Add(time.Duration(len(res.revisions)) * time.Hour),
	}
	res.revisions = append(res.revisions, rev)
	return rev
}

// addNamespace adds to p the namespace name, which the cluster has, and
// returns it.
func (f *fakeAPI) addNamespace(p *fakeProject, name string) *fakeNamespace {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addNamespaceLocked(p, name, "")
}

func (f *fakeAPI) addNamespaceLocked(p *fakeProject, name, description string) *fakeNamespace {
	f.nextID++
	in := true
	ns := &fakeNamespace{id: fmt.Sprintf("ns-%04d", f.nextID), name: name, description: description, inCluster: &in}
	p.namespaces = append(p.namespaces, ns)
	return ns
}

// addResource adds to p a resource named name, with revision 1 of content,
// and returns it.
func (f *fakeAPI) addResource(p *fakeProject, name, content string) *fakeResource {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addResourceLocked(p, name, "", "", content, "")
}

func (f *fakeAPI) addResourceLocked(p *fakeProject, name, description, namespace, content, revision string) *fakeResource {
	f.nextID++
	res := &fakeResource{id: fmt.Sprintf("res-%04d", f.nextID), name: name, description: description, namespace: namespace}
	res.addRevision(content, revision, "save", 0)
	p.resources = append(p.resources, res)
	return res
}

// fakeDNSLabel is the form of a namespace's name, and fakeResourceName that
// of a resource's.
var (
	fakeDNSLabel     = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)
	fakeResourceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
)

// serveNamespaces answers the operations of the namespaces of the project
// with projectID, of the user with email, below /projects/{id}/namespaces,
// as the API does, each with its permission: the list, create, and a
// namespace's GET, PATCH and DELETE. A Swarm project's are a 422
// cluster_type_mismatch.
func (f *fakeAPI) serveNamespaces(w http.ResponseWriter, r *http.Request, email, projectID, rest string, body []byte) {
	perm := "namespaces.read"
	if r.Method != http.MethodGet {
		perm = "namespaces.manage"
	}
	p := f.visibleProjectLocked(email, projectID)
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case p.clusterType != clusterKubernetes:
		writeProblem(w, http.StatusUnprocessableEntity, "cluster_type_mismatch", "the project's cluster isn't Kubernetes")
		return
	case !slices.Contains(f.projectPermissionsLocked(email, p), perm):
		writePermissionDenied(w, perm)
		return
	}
	var in struct {
		Name        string  `json:"name"`
		Description *string `json:"description"`
	}
	if len(body) > 0 && json.Unmarshal(body, &in) != nil {
		writeProblem(w, http.StatusBadRequest, "malformed_body", "the body isn't JSON")
		return
	}
	if rest == "" {
		if r.Method == http.MethodGet {
			var items []map[string]any
			for _, ns := range p.namespaces {
				items = append(items, ns.json(p, false))
			}
			writePage(w, r, items)
			return
		}
		f.createNamespaceLocked(w, p, in.Name, in.Description)
		return
	}
	i := slices.IndexFunc(p.namespaces, func(ns *fakeNamespace) bool { return ns.id == rest })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "namespace_not_found", "the namespace doesn't exist")
		return
	}
	ns := p.namespaces[i]
	switch r.Method {
	case http.MethodGet:
		if ns.broken {
			writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
			return
		}
		writeJSON(w, http.StatusOK, ns.json(p, true))
	case http.MethodPatch:
		if in.Description != nil {
			ns.description = *in.Description
		}
		writeJSON(w, http.StatusOK, ns.json(p, false))
	case http.MethodDelete:
		var details []fieldProblem
		for _, res := range p.resourcesIn(ns.name) {
			details = append(details, fieldProblem{Location: "resource." + res.id, Message: res.name})
		}
		switch {
		case r.URL.Query().Get("confirm") != ns.name:
			writeProblem(w, http.StatusUnprocessableEntity, "confirmation_mismatch", "the confirmation isn't the namespace's name",
				fieldProblem{Location: "query.confirm", Message: "isn't the namespace's name"})
		case len(details) > 0:
			writeProblem(w, http.StatusConflict, "namespace_in_use", fmt.Sprintf(
				"the namespace has objects of %d resources, which the details list: delete them, or move their objects, first", len(details)),
				details...)
		case p.clusterDown:
			writeProblem(w, http.StatusServiceUnavailable, "cluster_unavailable", "no worker of the project can reach its Kubernetes cluster")
		case p.namespaceTimeout:
			writeProblem(w, http.StatusGatewayTimeout, "worker_timeout", "the namespace isn't gone after 5 minutes: it waits for its pods")
		default:
			p.namespaces = slices.Delete(p.namespaces, i, i+1)
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
	}
}

// createNamespaceLocked answers POST …/namespaces in p, as the API does, in
// its order: the name's form, a reserved name, a name that the project
// has, the cluster, and one that it has without mylab's labels, which
// p.foreignNamespaces names.
func (f *fakeAPI) createNamespaceLocked(w http.ResponseWriter, p *fakeProject, name string, description *string) {
	switch {
	case !fakeDNSLabel.MatchString(name):
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", fieldProblem{
			Location: "body.name",
			Message:  "isn't 1 to 63 lower-case letters, digits and hyphens, starting with a letter and ending with a letter or a digit",
		})
	case name == "default" || name == "mylab-system" || strings.HasPrefix(name, "kube-"):
		writeProblem(w, http.StatusUnprocessableEntity, "namespace_name_reserved",
			"the name is reserved: default, mylab-system and the names that start with kube- are Kubernetes' or mylab's own",
			fieldProblem{Location: "body.name", Message: "is reserved"})
	case slices.ContainsFunc(p.namespaces, func(ns *fakeNamespace) bool { return ns.name == name }):
		writeProblem(w, http.StatusConflict, "namespace_name_taken", "the project has a namespace with this name",
			fieldProblem{Location: "body.name", Message: "is taken"})
	case p.clusterDown:
		writeProblem(w, http.StatusServiceUnavailable, "cluster_unavailable", "no worker of the project can reach its Kubernetes cluster")
	case slices.Contains(p.foreignNamespaces, name):
		writeProblem(w, http.StatusConflict, "namespace_exists",
			"the cluster has a namespace "+name+" that mylab doesn't manage as this one: mylab doesn't take one over")
	default:
		d := ""
		if description != nil {
			d = *description
		}
		writeJSON(w, http.StatusCreated, f.addNamespaceLocked(p, name, d).json(p, false))
	}
}

// validateResource validates content as the API does a part of, for p's
// resource name, with the default namespace ns: it needs objects, refuses
// a Namespace, a cluster-scoped kind, and an object in a namespace that
// isn't p's, at its line; and warns of variables that neither p nor the
// platform has. It returns the report.
func (f *fakeAPI) validateResource(p *fakeProject, content, ns string) map[string]any {
	errs, warnings, objs := []map[string]any{}, []map[string]any{}, []map[string]any{}
	refs, missing := []map[string]any{}, []string{}
	problem := func(list *[]map[string]any, code, location string, line, column int, message string) {
		*list = append(*list, map[string]any{"code": code, "location": location, "line": line, "column": column,
			"message": code + ": " + message})
	}
	parsed := objectsOf(content, ns)
	if len(parsed) == 0 {
		problem(&errs, "no_objects", "", 0, 0, "the file has no object: a resource holds one or more")
	}
	for i, o := range parsed {
		objs = append(objs, o.json())
		loc := "documents[" + strconv.Itoa(i) + "]"
		switch {
		case o.kind == "Namespace":
			problem(&errs, "cluster_scoped_kind", loc+".kind", o.line, 1,
				"Namespace is cluster-scoped: a resource holds objects of the project's namespaces only")
		case fakeClusterScoped[o.kind]:
		case !slices.ContainsFunc(p.namespaces, func(n *fakeNamespace) bool { return n.name == o.namespace }):
			problem(&errs, "namespace_unknown", loc+".metadata.namespace", o.line, 1,
				"the project has no namespace "+o.namespace+": create it first")
		}
	}
	for i, line := range strings.Split(content, "\n") {
		for _, m := range fakeVariableRef.FindAllStringSubmatchIndex(line, -1) {
			name := line[m[2]:m[3]]
			refs = append(refs, map[string]any{"name": name, "in_secret": false, "required": true})
			if x, _ := f.variableIn(p, name); x == nil && !slices.Contains(missing, name) {
				missing = append(missing, name)
				problem(&warnings, "variable_missing", "documents", i+1, m[0]+1,
					"neither the project nor the platform has the variable "+name+": deploying fails until one does")
			}
		}
	}
	return map[string]any{
		"valid": len(errs) == 0, "errors": errs, "warnings": warnings, "objects": objs,
		"variables_referenced": refs, "variables_missing": missing,
	}
}

// writeResourceInvalid answers the 422 resource_invalid of report's
// errors, if it has some, and reports whether it did.
func writeResourceInvalid(w http.ResponseWriter, report map[string]any) bool {
	if report["valid"] == true {
		return false
	}
	var errs []fieldProblem
	for _, e := range report["errors"].([]map[string]any) {
		errs = append(errs, fieldProblem{Location: e["location"].(string), Message: e["message"].(string),
			Line: e["line"].(int), Column: e["column"].(int)})
	}
	writeProblem(w, http.StatusUnprocessableEntity, "resource_invalid",
		"the resource's file is invalid: the errors say where and why", errs...)
	return true
}

// fakeResourceRequest is the body of the resources' posts.
type fakeResourceRequest struct {
	Name                string  `json:"name"`
	Description         *string `json:"description"`
	Namespace           *string `json:"namespace"`
	Content             *string `json:"content"`
	RevisionDescription string  `json:"revision_description"`
	BaseRevision        int64   `json:"base_revision"`
	Revision            int64   `json:"revision"`
	ExpectedRevision    int64   `json:"expected_revision"`
	Confirm             string  `json:"confirm"`
	Forget              bool    `json:"forget"`
	DeleteVolumes       bool    `json:"delete_volumes"`
	Adopt               bool    `json:"adopt"`
	DeleteCRDs          bool    `json:"delete_crds"`
	Deploy              bool    `json:"deploy"`
}

// resourcePermission returns the permission of an operation below
// /projects/{id}/resources, by its method and its path's parts, or "".
func resourcePermission(method string, parts []string) string {
	switch {
	case len(parts) == 0 && method == http.MethodGet, len(parts) == 1 && parts[0] == "validate" && method == http.MethodPost,
		len(parts) == 1 && method == http.MethodGet, len(parts) == 2 && parts[1] == "revisions" && method == http.MethodGet,
		len(parts) == 3 && parts[1] == "revisions" && method == http.MethodGet:
		return "resources.read"
	case len(parts) == 0 && method == http.MethodPost:
		return "resources.create"
	case len(parts) == 1 && method == http.MethodPatch, len(parts) == 2 && parts[1] == "revisions" && method == http.MethodPost,
		len(parts) == 4 && parts[1] == "revisions" && parts[3] == "restore" && method == http.MethodPost,
		len(parts) == 2 && (parts[1] == "detach" || parts[1] == "attach") && method == http.MethodPost:
		return "resources.update"
	case len(parts) == 1 && method == http.MethodDelete:
		return "resources.delete"
	case len(parts) == 2 && parts[1] == "deployments" && method == http.MethodGet:
		return "deployments.read"
	case len(parts) == 2 && (parts[1] == "deployments" || parts[1] == "preview") && method == http.MethodPost:
		return "deployments.create"
	case len(parts) == 2 && parts[1] == "undeploy" && method == http.MethodPost:
		return "resources.undeploy"
	}
	return ""
}

// serveResources answers the operations of the resources of the project
// with projectID, of the user with email, below /projects/{id}/resources,
// as the API does, each with its permission: the list, create, validate, a
// resource's GET, PATCH and DELETE, its revisions, one revision, a new one,
// restore, its deployments, a deploy, a preview and an undeploy. A Swarm
// project's are a 422 cluster_type_mismatch.
func (f *fakeAPI) serveResources(w http.ResponseWriter, r *http.Request, email, projectID, rest string, body []byte) {
	parts := strings.Split(rest, "/")
	if rest == "" {
		parts = nil
	}
	perm := resourcePermission(r.Method, parts)
	if perm == "" {
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	p := f.visibleProjectLocked(email, projectID)
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case p.clusterType != clusterKubernetes:
		writeProblem(w, http.StatusUnprocessableEntity, "cluster_type_mismatch", "the project's cluster isn't Kubernetes")
		return
	case !slices.Contains(f.projectPermissionsLocked(email, p), perm):
		writePermissionDenied(w, perm)
		return
	}
	var in fakeResourceRequest
	if len(body) > 0 && json.Unmarshal(body, &in) != nil {
		writeProblem(w, http.StatusBadRequest, "malformed_body", "the body isn't JSON")
		return
	}
	content, namespace, description := "", "", ""
	if in.Content != nil {
		content = *in.Content
		if len(content) > 1<<20 {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
				fieldProblem{Location: "body.content", Message: "is longer than 1048576 bytes"})
			return
		}
	}
	if in.Namespace != nil {
		namespace = *in.Namespace
	}
	if in.Description != nil {
		description = *in.Description
	}
	knownNamespace := namespace == "" || slices.ContainsFunc(p.namespaces, func(n *fakeNamespace) bool { return n.name == namespace })
	switch {
	case len(parts) == 0 && r.Method == http.MethodGet:
		var items []map[string]any
		for _, res := range p.resources {
			items = append(items, res.json(false))
		}
		writePage(w, r, items)
		return
	case len(parts) == 0:
		switch {
		case !fakeResourceName.MatchString(in.Name):
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
				fieldProblem{Location: "body.name", Message: "isn't 1 to 63 lower-case letters, digits and hyphens, starting with a letter"})
		case slices.ContainsFunc(p.resources, func(res *fakeResource) bool { return res.name == in.Name }):
			writeProblem(w, http.StatusConflict, "resource_name_taken", "the project has a resource with this name",
				fieldProblem{Location: "body.name", Message: "is taken"})
		case !knownNamespace:
			writeProblem(w, http.StatusUnprocessableEntity, "namespace_unknown", "the project has no namespace "+namespace,
				fieldProblem{Location: "body.namespace", Message: "isn't a namespace of the project's: create it first"})
		case writeResourceInvalid(w, f.validateResource(p, content, namespace)):
		default:
			res := f.addResourceLocked(p, in.Name, description, namespace, content, in.RevisionDescription)
			writeJSON(w, http.StatusCreated, res.json(true))
		}
		return
	case parts[0] == "validate":
		writeJSON(w, http.StatusOK, f.validateResource(p, content, namespace))
		return
	}
	i := slices.IndexFunc(p.resources, func(res *fakeResource) bool { return res.id == parts[0] })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "resource_not_found", "the resource doesn't exist")
		return
	}
	res := p.resources[i]
	switch {
	case len(parts) == 2 && (parts[1] == "detach" || parts[1] == "attach"):
		if res.git.gitAction(w, &res.managed, parts[1]) {
			writeJSON(w, http.StatusOK, res.json(true))
		}
	case res.managed && (len(parts) == 1 && r.Method != http.MethodGet || len(parts) == 2 && parts[1] == "revisions" &&
		r.Method == http.MethodPost):
		writeProblem(w, http.StatusConflict, "managed_by_git", fakeResourceManagedByGit)
	case len(parts) == 1 && r.Method == http.MethodGet:
		if res.broken {
			writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
			return
		}
		writeJSON(w, http.StatusOK, res.json(true))
	case len(parts) == 1 && r.Method == http.MethodPatch:
		if !knownNamespace {
			writeProblem(w, http.StatusUnprocessableEntity, "namespace_unknown", "the project has no namespace "+namespace,
				fieldProblem{Location: "body.namespace", Message: "isn't a namespace of the project's: create it first"})
			return
		}
		if in.Description != nil {
			res.description = description
		}
		if in.Namespace != nil {
			res.namespace = namespace
		}
		writeJSON(w, http.StatusOK, res.json(false))
	case len(parts) == 1:
		switch {
		case p.activeResourceDeployment(res) != nil:
			writeProblem(w, http.StatusConflict, "deployment_in_progress", "a deployment of the resource is queued or running",
				fieldProblem{Location: "deployment_id", Message: p.activeResourceDeployment(res).id})
		case p.resourceMayBeDeployed(res):
			writeProblem(w, http.StatusConflict, "resource_deployed", "the resource may be deployed: undeploy it first")
		default:
			p.resources = slices.Delete(p.resources, i, i+1)
			w.WriteHeader(http.StatusNoContent)
		}
	case parts[1] == "deployments" || parts[1] == "undeploy" || parts[1] == "preview":
		f.serveResourceDeployments(w, r, p, res, parts[1], in)
	case len(parts) == 2 && r.Method == http.MethodGet:
		var items []map[string]any
		for _, rev := range slices.Backward(res.revisions) {
			items = append(items, res.revisionJSON(rev, false))
		}
		writeOrderedPage(w, r, items, "id", true)
	case len(parts) == 2:
		switch {
		case in.BaseRevision != 0 && in.BaseRevision != res.latest().number:
			writeProblem(w, http.StatusConflict, "revision_conflict", "base_revision isn't the latest revision",
				fieldProblem{Location: "body.base_revision", Message: "isn't the latest revision, " + strconv.FormatInt(res.latest().number, 10)})
		case content == res.latest().content:
			writeProblem(w, http.StatusConflict, "revision_unchanged", "the content is the latest revision's")
		case writeResourceInvalid(w, f.validateResource(p, content, res.namespace)):
		default:
			writeJSON(w, http.StatusCreated, res.revisionJSON(res.addRevision(content, description, "save", 0), true))
		}
	default:
		n, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || n < 1 || n > int64(len(res.revisions)) {
			writeProblem(w, http.StatusNotFound, "revision_not_found", "the resource has no revision with this number")
			return
		}
		rev := res.revisions[n-1]
		if len(parts) == 3 {
			writeJSON(w, http.StatusOK, res.revisionJSON(rev, true))
			return
		}
		if in.Deploy {
			f.restoreResourceAndDeploy(w, r, email, p, res, rev, description, in.Adopt)
			return
		}
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			writeProblem(w, http.StatusBadRequest, "idempotency_key_required", "the request needs an Idempotency-Key")
			return
		}
		if number, seen := f.idempotent[key]; seen {
			k, _ := strconv.ParseInt(number, 10, 64)
			writeJSON(w, http.StatusCreated, res.savedRevisionJSON(res.revisions[k-1], nil))
			return
		}
		switch {
		case rev.content == res.latest().content:
			writeProblem(w, http.StatusConflict, "revision_unchanged", "the content is the latest revision's")
		case writeResourceInvalid(w, f.validateResource(p, rev.content, res.namespace)):
		default:
			restored := res.addRevision(rev.content, description, "restore", n)
			if f.idempotent == nil {
				f.idempotent = map[string]string{}
			}
			f.idempotent[key] = strconv.FormatInt(restored.number, 10)
			writeJSON(w, http.StatusCreated, res.savedRevisionJSON(restored, nil))
		}
	}
}

// restoreResourceAndDeploy answers a restore of res's revision rev, in p,
// of the user with email, with deploy: true (#253), as the API does: it
// needs deployments.create besides resources.update; a key that it has
// seen answers the same revision and deployment; then come the restore's
// checks and the deploy's, against rev's content, and the revision and its
// deployment are saved, both or neither, with 202.
func (f *fakeAPI) restoreResourceAndDeploy(w http.ResponseWriter, r *http.Request, email string, p *fakeProject, res *fakeResource,
	rev *fakeRevision, description string, adopt bool) {
	if !slices.Contains(f.projectPermissionsLocked(email, p), "deployments.create") {
		writePermissionDenied(w, "deployments.create")
		return
	}
	done, key, ok := f.idempotentDeployment(w, r, p)
	switch {
	case !ok:
		return
	case done != nil:
		writeJSON(w, http.StatusAccepted, res.savedRevisionJSON(res.revisions[done.revision-1], done))
		return
	case rev.content == res.latest().content:
		writeProblem(w, http.StatusConflict, "revision_unchanged", "the content is the latest revision's")
		return
	case f.resourceDeployChecks(w, p, res, rev.content, adopt):
		return
	}
	restored := res.addRevision(rev.content, description, "restore", rev.number)
	d := f.newResourceDeploymentLocked(p, res, actionDeploy)
	f.remember(key, d)
	writeJSON(w, http.StatusAccepted, res.savedRevisionJSON(restored, d))
}

// resourceDeployChecks answers what a deploy of content to res, in p, is
// refused with, in the API's order: the file's validation and its
// variables, its cluster-scoped objects that the cluster has without
// mylab's labels, unless adopt, a worker with Kubernetes credentials, and
// no other deployment of res active. It reports whether it refused it.
func (f *fakeAPI) resourceDeployChecks(w http.ResponseWriter, p *fakeProject, res *fakeResource, content string, adopt bool) bool {
	report := f.validateResource(p, content, res.namespace)
	if writeResourceInvalid(w, report) {
		return true
	}
	if missing := report["variables_missing"].([]string); len(missing) > 0 {
		fields := make([]fieldProblem, len(missing))
		for i, name := range missing {
			fields[i] = fieldProblem{Location: "variables[" + strconv.Itoa(i) + "].name", Message: name}
		}
		writeProblem(w, http.StatusUnprocessableEntity, "variables_missing", "neither the project nor the platform has the variables …", fields...)
		return true
	}
	if len(res.unmanaged) > 0 && !adopt {
		fields := make([]fieldProblem, len(res.unmanaged))
		for i, o := range res.unmanaged {
			fields[i] = fieldProblem{Location: "objects", Message: "the " + o + " has no label of mylab's: adopt takes it over"}
		}
		writeProblem(w, http.StatusConflict, "object_not_managed",
			"a cluster-scoped object of the file is in the cluster already, without mylab's labels: deploy with adopt "+
				"(labctl resource deploy --adopt) to take it over; the details name it", fields...)
		return true
	}
	return p.resourceClusterRefused(w, res)
}

// resourceClusterRefused answers a 503 cluster_unavailable when p's
// cluster is down, or a 409 deployment_in_progress while a deployment of
// res is queued or running, and reports whether it did.
func (p *fakeProject) resourceClusterRefused(w http.ResponseWriter, res *fakeResource) bool {
	if p.clusterDown {
		writeProblem(w, http.StatusServiceUnavailable, "cluster_unavailable", "no worker of the project with Kubernetes credentials is connected")
		return true
	}
	if d := p.activeResourceDeployment(res); d != nil {
		writeProblem(w, http.StatusConflict, "deployment_in_progress", "a deployment of the resource is queued or running: wait for it, or cancel it",
			fieldProblem{Location: "deployment_id", Message: d.id})
		return true
	}
	return false
}

// activeResourceDeployment returns p's deployment of res that's queued or
// running, or nil.
func (p *fakeProject) activeResourceDeployment(res *fakeResource) *fakeDeployment {
	for _, d := range p.deployments {
		if d.resource == res && d.active() {
			return d
		}
	}
	return nil
}

// resourceMayBeDeployed reports whether res may be in p's cluster: a deploy
// of it started after its last removal that succeeded, if any.
func (p *fakeProject) resourceMayBeDeployed(res *fakeResource) bool {
	deployed := false
	for _, d := range p.deployments {
		switch {
		case d.resource != res:
		case d.action == actionRemove && d.status == runSucceeded:
			deployed = false
		case d.action == actionDeploy && d.started != nil:
			deployed = true
		}
	}
	return deployed
}

// addResourceDeployment adds to p a deployment of res, as addDeployment
// does a stack's.
func (f *fakeAPI) addResourceDeployment(p *fakeProject, res *fakeResource, action, status, workerID string, chunks ...string) *fakeDeployment {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.newResourceDeploymentLocked(p, res, action)
	d.status, d.chunks = status, chunks
	if status != runQueued {
		started := d.created.Add(time.Second)
		d.started, d.workerID = &started, workerID
	}
	if !d.active() {
		finished := d.started.Add(42 * time.Second)
		d.finished = &finished
	}
	return d
}

// newResourceDeploymentLocked adds to p a queued deployment of res, with
// action, of its latest revision for a deploy, and returns it.
func (f *fakeAPI) newResourceDeploymentLocked(p *fakeProject, res *fakeResource, action string) *fakeDeployment {
	f.nextID++
	d := &fakeDeployment{
		id: fmt.Sprintf("dep-%04d", f.nextID), resource: res, action: action, status: runQueued, timeout: 900,
		created: fakeCreated.Add(time.Duration(f.nextID) * time.Minute),
	}
	switch action {
	case actionDeploy:
		d.revision = res.latest().number
		d.chunks = []string{"[mylab] deploying revision " + strconv.FormatInt(d.revision, 10) + " of the resource " + res.name + "\n"}
	default:
		d.timeout = 300
		d.chunks = []string{"[mylab] removing the resource " + res.name + " from the cluster\n"}
	}
	p.deployments = append(p.deployments, d)
	return d
}

// serveResourceDeployments answers, below a resource res of p, GET and POST
// of …/deployments, POST of …/preview, and POST of …/undeploy, whose
// permissions the caller checked.
func (f *fakeAPI) serveResourceDeployments(w http.ResponseWriter, r *http.Request, p *fakeProject, res *fakeResource, sub string, in fakeResourceRequest) {
	switch {
	case sub == "deployments" && r.Method == http.MethodGet:
		q := r.URL.Query()
		items := []map[string]any{}
		for _, d := range slices.Backward(p.deployments) {
			if d.resource == res && (q.Get("status") == "" || d.status == q.Get("status")) && (q.Get("action") == "" || d.action == q.Get("action")) {
				items = append(items, d.json())
			}
		}
		writeOrderedPage(w, r, items, "id", true)
		return
	case sub == "preview":
		f.previewResourceLocked(w, p, res, in)
		return
	}
	done, key, ok := f.idempotentDeployment(w, r, p)
	switch {
	case !ok:
		return
	case done != nil:
		writeJSON(w, http.StatusAccepted, done.json())
		return
	}
	var d *fakeDeployment
	if sub == "deployments" {
		if in.ExpectedRevision != 0 && in.ExpectedRevision != res.latest().number {
			writeProblem(w, http.StatusConflict, "stale_revision", "expected_revision isn't the resource's latest revision",
				fieldProblem{Location: "body.expected_revision", Message: "the latest revision is " + strconv.FormatInt(res.latest().number, 10)})
			return
		}
		if f.resourceDeployChecks(w, p, res, res.latest().content, in.Adopt) {
			return
		}
		d = f.newResourceDeploymentLocked(p, res, actionDeploy)
	} else {
		if in.Confirm != res.name {
			writeProblem(w, http.StatusUnprocessableEntity, "confirmation_mismatch", "confirm isn't the resource's name",
				fieldProblem{Location: "body.confirm", Message: "isn't the resource's name"})
			return
		}
		if !in.Forget && p.resourceClusterRefused(w, res) {
			return
		}
		d = f.newResourceDeploymentLocked(p, res, actionRemove)
		d.deleteVolumes = in.DeleteVolumes
		if in.Forget {
			now := d.created
			d.status, d.started, d.finished, d.chunks = runSucceeded, &now, &now, []string{fakeForgottenLine}
		}
	}
	f.remember(key, d)
	writeJSON(w, http.StatusAccepted, d.json())
}

// previewResourceLocked answers POST …/preview of res, in p: the revision's
// objects, each as res.preview says, or created; a 503 cluster_unavailable
// when p's cluster is down, and a 504 worker_timeout when p.previewTimeout.
func (f *fakeAPI) previewResourceLocked(w http.ResponseWriter, p *fakeProject, res *fakeResource, in fakeResourceRequest) {
	number := res.latest().number
	if in.Revision != 0 {
		number = in.Revision
	}
	switch {
	case number < 1 || number > int64(len(res.revisions)):
		writeProblem(w, http.StatusNotFound, "revision_not_found", "the resource has no revision with this number")
		return
	case p.clusterDown:
		writeProblem(w, http.StatusServiceUnavailable, "cluster_unavailable", "no worker of the project with Kubernetes credentials is connected")
		return
	case p.previewTimeout:
		writeProblem(w, http.StatusGatewayTimeout, "worker_timeout", "the worker didn't answer within 30 seconds")
		return
	}
	pv := map[string]any{
		"resource_id": res.id, "revision_number": number, "observed_at": fakeCreated, "objects": []map[string]any{},
		"pruned": []map[string]any{}, "kept": []map[string]any{}, "warnings": []map[string]any{},
	}
	if res.preview != nil {
		for k, v := range res.preview {
			pv[k] = v
		}
	} else {
		var objs []map[string]any
		for _, o := range objectsOf(res.revisions[number-1].content, res.namespace) {
			j := o.json()
			delete(j, "version")
			j["action"], j["changes"], j["keys"], j["error"] = "created", []map[string]any{}, []string{}, nil
			objs = append(objs, j)
		}
		pv["objects"] = objs
	}
	writeJSON(w, http.StatusOK, pv)
}

// updateClusterKinds answers PATCH /projects/{id} with cluster_kinds, of
// the user with email, as the API does (K8S-14): an admin's alone, of a
// Kubernetes project, each a kind with its group, never a Namespace.
func (f *fakeAPI) updateClusterKinds(w http.ResponseWriter, email, id string, kinds []apiClusterKind) {
	p := f.visibleProjectLocked(email, id)
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case !f.users[email].admin:
		writeProblem(w, http.StatusForbidden, "permission_denied",
			"only an admin changes a project's cluster_kinds, the cluster-scoped kinds that its resources may hold",
			fieldProblem{Location: "body.cluster_kinds", Message: "only an admin changes it"})
		return
	case p.clusterType != clusterKubernetes:
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "a Swarm project deploys no Kubernetes objects",
			fieldProblem{Location: "body.cluster_kinds", Message: "is for a Kubernetes project only"})
		return
	}
	for i, k := range kinds {
		loc := "body.cluster_kinds[" + strconv.Itoa(i) + "]"
		switch {
		case k.Group != "" && k.Group != "*" && strings.ContainsAny(k.Group, "_ "):
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "a kind's group is invalid",
				fieldProblem{Location: loc + ".group", Message: "must be empty for the core group, an API group such as apiextensions.k8s.io, or *"})
			return
		case k.Group == "" && k.Kind == "Namespace":
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "a Namespace is never a resource's object",
				fieldProblem{Location: loc + ".kind", Message: "mylab creates the project's namespaces, with labctl namespace create: a resource can't hold one"})
			return
		}
	}
	p.clusterKinds = kinds
	writeJSON(w, http.StatusOK, p.json())
}
