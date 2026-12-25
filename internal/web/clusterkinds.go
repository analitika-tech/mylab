package web

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Cluster-scoped objects and CRDs (K8S-14, UI-42): a Kubernetes project's
// cluster_kinds, which an admin sets on the project's settings, a deploy's
// Adopt existing objects, and a removal's Also delete its CRDs.

// clusterKindsNotAllowed is the 403 page's message of a change of a
// project's cluster-scoped kinds by anyone but an admin.
const clusterKindsNotAllowed = "Changing the cluster-scoped kinds that a project's resources may hold requires the admin role."

// apiClusterKind is a cluster-scoped kind that a Kubernetes project's
// resources may hold: its API group, "" for the core group, and its kind,
// either of which may be *.
type apiClusterKind struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
}

// String writes the kind as labctl's --cluster-kinds does: group/Kind, or
// Kind for the core group.
func (k apiClusterKind) String() string {
	if k.Group == "" {
		return k.Kind
	}
	return k.Group + "/" + k.Kind
}

// clusterKindsText writes kinds a line each, as the form takes them.
func clusterKindsText(kinds []apiClusterKind) string {
	lines := make([]string, len(kinds))
	for i, k := range kinds {
		lines[i] = k.String()
	}
	return strings.Join(lines, "\n")
}

// parseClusterKinds reads the form's kinds, separated by lines or commas,
// each group/Kind, or Kind alone for the core group, as labctl's
// --cluster-kinds does, and returns them with what was typed of each, or
// the error under the field.
func parseClusterKinds(text string) (kinds []apiClusterKind, items []string, err string) {
	for item := range strings.FieldsFuncSeq(text, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' }) {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		group, kind, ok := strings.Cut(item, "/")
		if !ok {
			group, kind = "", item
		}
		if kind == "" || strings.Contains(kind, "/") {
			return nil, nil, "“" + item + "” isn't a kind: write group/Kind, such as apiextensions.k8s.io/CustomResourceDefinition, " +
				"or Kind alone for the core group."
		}
		kinds, items = append(kinds, apiClusterKind{Group: group, Kind: kind}), append(items, item)
	}
	return kinds, items, ""
}

// clusterKindsField is the form's field of the kinds, with text.
func clusterKindsField(text string) formField {
	return formField{
		id: "cluster-kinds", name: "cluster_kinds", label: "Cluster-scoped kinds", value: text, rows: 4, code: true,
		hint: "One kind a line, with its API group: apiextensions.k8s.io/CustomResourceDefinition, " +
			"rbac.authorization.k8s.io/ClusterRole, or PersistentVolume alone for the core group; * stands for any group or " +
			"kind, as example.com/* or */*. Empty for none, the default. Never Namespace: mylab creates the project's namespaces.",
	}
}

// kindProblem matches the location of an error of a kind of the API's
// body: its index, and its group or its kind.
var kindProblem = regexp.MustCompile(`^body\.cluster_kinds\[(\d+)\]\.(group|kind)$`)

// clusterKindsError returns the error under the field of err, a 422 of the
// kinds, from items, what was typed of each, or "" when it isn't one.
func clusterKindsError(err error, items []string) string {
	e, ok := asAPIError(err)
	if !ok || e.code != "validation_failed" {
		return ""
	}
	for _, p := range e.fields {
		if m := kindProblem.FindStringSubmatch(p.Location); m != nil {
			i, _ := strconv.Atoi(m[1])
			item := m[1]
			if i < len(items) {
				item = items[i]
			}
			msg := p.Message
			if strings.HasPrefix(msg, "must") {
				msg = "its " + m[2] + " " + msg
			}
			return sentence(fmt.Sprintf("“%s”: %s", item, msg))
		}
		if p.Location == "body.cluster_kinds" {
			return fieldError("Cluster-scoped kinds", p.Message)
		}
	}
	return ""
}

// updateClusterKinds serves POST /projects/{id}/settings/cluster-kinds: an
// admin's change of the cluster-scoped kinds that the Kubernetes project's
// resources may hold, PATCH /projects/{id} with cluster_kinds alone.
func (s *server) updateClusterKinds(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.IsAdmin {
		s.notAllowed(w, r, v, clusterKindsNotAllowed)
		return
	}
	if !proj.isKubernetes() {
		s.notFound(w, r, v)
		return
	}
	text := lineFeeds(form.Get("cluster_kinds"))
	kinds, items, msg := parseClusterKinds(text)
	status := http.StatusUnprocessableEntity
	if msg == "" {
		if kinds == nil {
			kinds = []apiClusterKind{}
		}
		err := v.api.call(http.MethodPatch, "/projects/"+url.PathEscape(proj.ID), map[string]any{"cluster_kinds": kinds}, nil)
		switch {
		case err == nil:
			s.setFlash(w, alert{kind: noticeSuccess, title: "Cluster-scoped kinds saved."})
			http.Redirect(w, r, proj.settingsPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
			return
		case isUnauthenticated(err), refused(err):
			s.failPage(w, r, v, err)
			return
		}
		if msg = clusterKindsError(err, items); msg == "" {
			a, st := s.failure(r, err)
			a.title = "Cluster-scoped kinds not saved."
			passRetryAfter(w, err)
			sv := newSettingsView(v, proj)
			sv.kinds = clusterKindsField(text)
			sv.kindsFailed = &a
			s.renderSettings(w, r, v, st, sv)
			return
		}
	}
	sv := newSettingsView(v, proj)
	sv.kinds = clusterKindsField(text)
	sv.kinds.err = msg
	sv.kindsFailed = &alert{kind: noticeError, title: "Cluster-scoped kinds not saved.", message: fixBelow(1)}
	s.renderSettings(w, r, v, status, sv)
}

// renderSettings renders sv, the project's settings, with status, at their
// own path, for the theme switch.
func (s *server) renderSettings(w http.ResponseWriter, r *http.Request, v *viewer, status int, sv settingsView) {
	p := s.newPage(r, v, "Settings")
	p.path = sv.project.settingsPath()
	s.render(w, r, status, projectSettingsPage(p, sv))
}

// isCRD reports whether the object is a CustomResourceDefinition, which an
// admin's removal may delete (K8S-14).
func (o apiResourceObject) isCRD() bool {
	return o.Group == "apiextensions.k8s.io" && o.Kind == "CustomResourceDefinition"
}

// anyMissing reports whether objects has one that the latest revision no
// longer has, which the cluster keeps: a CRD.
func anyMissing(objects []apiResourceObject) bool {
	for _, o := range objects {
		if o.Missing {
			return true
		}
	}
	return false
}

// hasCRDs reports whether a resource's objects have a CRD, missing or not.
func hasCRDs(objects []apiResourceObject) bool {
	for _, o := range objects {
		if o.isCRD() {
			return true
		}
	}
	return false
}

// adoptField is a deploy's Adopt existing objects, checked when the post
// asked for it (K8S-14).
func adoptField(checked bool) *checkField {
	return &checkField{
		id: "adopt", name: "adopt", value: "true", checked: checked,
		hint: "Takes over the file's cluster-scoped objects that the cluster has without mylab's labels, such as CRDs that " +
			"were installed by hand or with Helm: the deploy applies them with the project's labels, and they're the " +
			"resource's from then on. Another project's objects are never taken over.",
	}
}

// deleteCRDsField is a removal's Also delete its CRDs, an admin's (K8S-14).
func deleteCRDsField(checked bool) *checkField {
	return &checkField{
		id: "delete_crds", name: "delete_crds", value: "true", checked: checked,
		hint: "Deletes the resource's CustomResourceDefinitions too, the missing ones included, after their objects, as " +
			"the warning above says. Without it, they stay in the cluster.",
	}
}

// clusterScopedFailure returns the failure of a deploy that the API refused
// for its cluster-scoped objects (K8S-14), titled title, with the objects
// or kinds that the API names, or false for another error.
func clusterScopedFailure(err error, title string) (deployFailure, bool) {
	e, ok := asAPIError(err)
	if !ok {
		return deployFailure{}, false
	}
	var message string
	switch e.code {
	case "object_not_managed":
		message = "The cluster has these cluster-scoped objects already, without mylab's labels: check Adopt existing objects to take them over, then deploy again."
	case "owned_by_another_project":
		message = "These cluster-scoped objects are another project's, or mylab's own: a deploy never changes them."
	case "cluster_scoped_not_permitted":
		message = "The project's workers may not create or patch these cluster-scoped kinds."
	default:
		return deployFailure{}, false
	}
	f := deployFailure{notice: &alert{kind: noticeError, title: title, message: message, code: e.code}}
	for _, p := range e.fields {
		f.problems = append(f.problems, fieldProblem{Message: sentence(p.Message)})
	}
	return f, true
}
