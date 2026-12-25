package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
)

// The ids of a pod's drawer, and of its region that polls; a workload's
// are workloadDrawerID and workloadPanelID. workloadPodsID starts the ids
// of the workload's pods' IPs, which the tree under the drawer has too,
// under their namespace's key.
const (
	podDrawerID      = "pod-drawer"
	podPanelID       = "pod-panel"
	workloadDrawerID = "workload-drawer"
	workloadPanelID  = "workload-panel"
	workloadPodsID   = "workload"
)

// apiKubeContainer is a container of a pod: its image, the digest that
// runs, its state, why it's waiting or terminated, its previous end, and
// its restarts.
type apiKubeContainer struct {
	Name            string  `json:"name"`
	Image           string  `json:"image"`
	ImageDigest     *string `json:"image_digest"`
	Ready           bool    `json:"ready"`
	Restarts        int     `json:"restarts"`
	State           string  `json:"state"`
	StateReason     *string `json:"state_reason"`
	LastTermination *struct {
		Reason   string `json:"reason"`
		ExitCode int    `json:"exit_code"`
	} `json:"last_termination"`
}

// apiKubeEvent is an event of the namespace about a pod.
type apiKubeEvent struct {
	Type    string     `json:"type"`
	Reason  string     `json:"reason"`
	Message string     `json:"message"`
	Count   int        `json:"count"`
	Last    *time.Time `json:"last"`
}

// apiKubeOwner is an owner of a pod's chain: its ReplicaSet, then their
// Deployment.
type apiKubeOwner struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// apiKubePodDetail is a pod, as K8S-07's pod endpoint answers it.
type apiKubePodDetail struct {
	Namespace      string              `json:"namespace"`
	Name           string              `json:"name"`
	Phase          string              `json:"phase"`
	Reason         *string             `json:"reason"`
	Message        *string             `json:"message"`
	Node           string              `json:"node"`
	NodeServer     *apiRef             `json:"node_server"`
	IPs            []string            `json:"ips"`
	InitContainers []apiKubeContainer  `json:"init_containers"`
	Containers     []apiKubeContainer  `json:"containers"`
	Owners         []apiKubeOwner      `json:"owners"`
	Events         []apiKubeEvent      `json:"events"`
	CreatedAt      time.Time           `json:"created_at"`
	Resource       *apiKubeResourceRef `json:"resource"`
	apiObserved
}

// apiKubeObjectYAML is an object as YAML, without its managedFields.
type apiKubeObjectYAML struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	YAML      string `json:"yaml"`
	apiObserved
}

func (c *apiClient) kubePod(projectID, namespace, pod string) (apiKubePodDetail, error) {
	var p apiKubePodDetail
	err := c.call(http.MethodGet, kubeAPIPath(projectID, "namespaces/"+url.PathEscape(namespace)+"/pods/"+url.PathEscape(pod)), nil, &p)
	return p, err
}

func (c *apiClient) kubeObject(projectID, namespace, kind, name string) (apiKubeObjectYAML, error) {
	var o apiKubeObjectYAML
	path := kubeAPIPath(projectID, "namespaces/"+url.PathEscape(namespace)+"/objects/"+url.PathEscape(kind)+"/"+url.PathEscape(name))
	err := c.call(http.MethodGet, path, nil, &o)
	return o, err
}

// namespaceManaged reports whether myLab manages the namespace, from the
// cluster's namespaces, or false when they can't be read.
func (c *apiClient) namespaceManaged(projectID, namespace string) bool {
	l, err := c.kubeNamespaces(projectID)
	return err == nil && slices.ContainsFunc(l.Items, func(ns apiKubeNamespace) bool { return ns.Name == namespace && ns.Managed })
}

// statusOf returns how the pod's phase shows, by its containers.
func (p apiKubePodDetail) statusOf() (status, string) {
	ready := 0
	for _, c := range p.Containers {
		if c.Ready {
			ready++
		}
	}
	return podStatus(p.Phase, ready, len(p.Containers))
}

// stateOf returns how the container's state shows: Running, Ready or not,
// Waiting with its reason, such as ImagePullBackOff, or Terminated with
// its reason, such as Completed.
func (c apiKubeContainer) stateOf() (status, string) {
	reason := ""
	if c.StateReason != nil {
		reason = *c.StateReason
	}
	switch c.State {
	case "running":
		if !c.Ready {
			return statusWarning, "Running, not ready"
		}
		return statusSuccess, "Running"
	case "waiting":
		if reason == "" {
			return statusPending, "Waiting"
		}
		return reasonStatus(reason)
	case "terminated":
		if reason == "Completed" {
			return statusInactive, "Completed"
		}
		if reason == "" {
			return statusFailed, "Terminated"
		}
		return statusFailed, reason
	}
	return statusWarning, capitalized(c.State)
}

// hasPrevious reports whether the container has a previous container's
// log to read: it restarted, or ended before.
func (c apiKubeContainer) hasPrevious() bool { return c.Restarts > 0 || c.LastTermination != nil }

// podDrawer is a pod's drawer, over the Cluster page: the pod, live, or
// why the cluster couldn't answer; with links to each container's logs
// and terminal, for those who may, the terminals only in a namespace that
// myLab manages.
type podDrawer struct {
	project   apiProject
	namespace string
	name      string
	pod       apiKubePodDetail
	down      *alert
	// managed is whether myLab manages the pod's namespace, where alone a
	// terminal opens.
	managed               bool
	canLogs, canSession   bool
	canResources, canYAML bool
}

// closePath, panelPath: back to the Cluster page, at the pod's namespace,
// and the drawer's region.
func (d podDrawer) closePath() string {
	return d.project.clusterPath() + "#" + namespaceKey(d.namespace)
}
func (d podDrawer) panelPath() string { return d.project.podPath(d.namespace, d.name) + "/panel" }

// trigger is the hx-trigger of the drawer's region.
func (d podDrawer) trigger() string {
	return "every " + strconv.FormatInt(serviceRefresh.Milliseconds(), 10) + "ms"
}

// ownerPath returns the path of an owner of the pod's chain: a workload's
// drawer, for a kind that the tree shows as a workload, or else its YAML,
// as for a Deployment's ReplicaSet, which the tree folds into it.
func (d podDrawer) ownerPath(o apiKubeOwner, nearest bool) string {
	switch o.Kind {
	case "Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob":
		return d.project.workloadPath(d.namespace, o.Kind, o.Name)
	case "ReplicaSet":
		if nearest && len(d.pod.Owners) == 1 {
			return d.project.workloadPath(d.namespace, o.Kind, o.Name)
		}
		return d.project.objectPath(d.namespace, "apps", o.Kind, o.Name)
	}
	return ""
}

// logsPath and terminalPath return the paths of a container's logs, its
// previous container's too, and of a terminal in it.
func (d podDrawer) logsPath(container string, previous bool) string {
	return d.project.podLogsPath(d.namespace, d.name, container, previous)
}
func (d podDrawer) terminalPath(container string) string {
	return d.project.podTerminalPath(d.namespace, d.name, container)
}

// terminalNote says why the drawer has no terminals, or is "".
func (d podDrawer) terminalNote() string {
	if !d.canSession || d.managed {
		return ""
	}
	return "Terminals open only in the namespaces that myLab manages: a shell elsewhere, such as in kube-system, would have the cluster admin's power over the node."
}

// podGone is the notice of a pod whose drawer closes, since the cluster no
// longer has it.
var podGone = alert{kind: noticeInfo, title: "The pod is gone.",
	message: "The cluster no longer has it: it was replaced, or its workload was removed, so its drawer closed."}

// loadPod returns the drawer of the pod that r's path names, from the
// cluster. gone reports a pod that the cluster doesn't have; err is any
// other error but the cluster's being down, which the drawer shows.
func loadPod(r *http.Request, v *viewer, proj apiProject) (d podDrawer, gone bool, err error) {
	d = podDrawer{project: proj, namespace: r.PathValue("namespace"), name: r.PathValue("pod"),
		canLogs: v.perms.canInProject("logs.read"), canSession: v.perms.canInProject("container_sessions.create"),
		canResources: v.perms.canInProject("resources.read"), canYAML: true}
	d.pod, err = v.api.kubePod(proj.ID, d.namespace, d.name)
	switch {
	case err == nil:
		if d.canSession {
			d.managed = v.api.namespaceManaged(proj.ID, d.namespace)
		}
		return d, false, nil
	case hasCode(err, "not_found"):
		return d, true, nil
	}
	if d.down = clusterDown(err); d.down != nil {
		return d, false, nil
	}
	return d, false, err
}

// showPod serves GET /projects/{id}/cluster/namespaces/{namespace}/pods/{pod}:
// the Cluster page, with the pod's drawer open, which refreshes live. A
// pod that the cluster doesn't have goes to the Cluster page, with a
// notice.
func (s *server) showPod(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("monitoring.read") {
		s.notAllowed(w, r, v, clusterNotAllowed)
		return
	}
	d, gone, err := loadPod(r, v, proj)
	switch {
	case err != nil:
		s.failPage(w, r, v, err)
		return
	case gone:
		s.setFlash(w, podGone)
		http.Redirect(w, r, d.closePath(), http.StatusSeeOther) //nolint:gosec // G710: clusterPath escapes the project's ID, so the path stays below /projects/ on this site.
		return
	}
	s.renderKubeCluster(w, r, v, proj, podDrawerAside(d), d.name, http.StatusOK)
}

// podPanel serves GET …/pods/{pod}/panel, which the pod's drawer polls:
// its region alone, fresh, or why the cluster couldn't answer. A pod that
// the cluster no longer has closes the drawer (HX-Redirect).
func (s *server) podPanel(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("monitoring.read") {
		s.notAllowed(w, r, v, clusterNotAllowed)
		return
	}
	d, gone, err := loadPod(r, v, proj)
	switch {
	case err != nil:
		s.failPage(w, r, v, err)
		return
	case gone:
		s.setFlash(w, podGone)
		if isHTMX(r) {
			w.Header().Set("HX-Redirect", d.closePath())
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, d.closePath(), http.StatusSeeOther) //nolint:gosec // G710: clusterPath escapes the project's ID, so the path stays below /projects/ on this site.
		return
	}
	s.render(w, r, http.StatusOK, podPanel(d))
}

// renderKubeCluster renders a Kubernetes project's Cluster page, with
// drawer over it, when it isn't nil, titled title, with status.
func (s *server) renderKubeCluster(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, drawer templ.Component,
	title string, status int) {
	d, err := loadKube(v, proj, nil)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	p := s.newPage(r, v, title)
	// The Cluster page takes the full width, and makes room for a drawer
	// (UI-57).
	p.live, p.wide, p.drawer = true, true, drawer != nil
	s.render(w, r, status, kubeClusterPageView(p, d, drawer))
}

// objectView is an object's YAML page: the object, as the API server has
// it, read-only, and the resource that manages it, if one does.
type objectView struct {
	project   apiProject
	namespace string
	kind      string
	name      string
	object    apiKubeObjectYAML
	// resource is the resource that manages the object, from its label,
	// or nil; canResources links it.
	resource     *apiKubeResourceRef
	canResources bool
	down         *alert
	// ingress is an Ingress's own entry of its namespace's tree, whose
	// rules the page links as the Cluster page does (UI-53), or nil.
	ingress *apiKubeIngress
}

// ingressKind is an Ingress's kind, as an object's path names it.
const ingressKind = "Ingress.networking.k8s.io"

// treeIngress returns the Ingress named name of the namespace's tree, for
// its object page's links (UI-53), or nil when the tree can't be read or
// hasn't it: the page then shows the YAML alone. The links come from the
// tree, which has the Ingress's TLS hosts, so that the object's API stays
// the YAML as the API server has it.
func treeIngress(v *viewer, proj apiProject, namespace, name string) *apiKubeIngress {
	t, err := v.api.kubeTree(proj.ID, namespace)
	if err != nil {
		return nil
	}
	for i := range t.Ingresses {
		if t.Ingresses[i].Name == name {
			return &t.Ingresses[i]
		}
	}
	return nil
}

// field is the YAML, read-only, in the code editor.
func (v objectView) field() formField {
	return formField{id: "object-yaml", name: "yaml", label: v.kind + " " + v.namespace + "/" + v.name + ", read-only",
		value: v.object.YAML, code: true, rows: 30, readonly: true}
}

// resourceLabelPrefix is the label that names the resource that manages an
// object, which the YAML has in its metadata.
const resourceLabelPrefix = "mylab.resource_id: "

// resourceOfYAML returns the resource that manages the object whose YAML
// is y, by its label mylab.resource_id, or "".
func resourceOfYAML(y string) string {
	for _, line := range strings.Split(y, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), resourceLabelPrefix); ok {
			return strings.Trim(strings.TrimSpace(rest), `"'`)
		}
	}
	return ""
}

// showObject serves GET …/namespaces/{namespace}/objects/{kind}/{name}: an
// object as YAML, read-only, with a copy button, and the resource that
// manages it. A Secret, or an object that the cluster hasn't, is the 404
// page, as the API answers.
func (s *server) showObject(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("monitoring.read") {
		s.notAllowed(w, r, v, clusterNotAllowed)
		return
	}
	ov := objectView{project: proj, namespace: r.PathValue("namespace"), kind: r.PathValue("kind"), name: r.PathValue("name"),
		canResources: v.perms.canInProject("resources.read")}
	o, err := v.api.kubeObject(proj.ID, ov.namespace, ov.kind, ov.name)
	status := http.StatusOK
	switch {
	case err == nil:
		ov.object = o
		if id := resourceOfYAML(o.YAML); id != "" {
			ov.resource = &apiKubeResourceRef{ID: id}
			if ov.canResources {
				if res, err := v.api.resource(proj.ID, id); err == nil {
					ov.resource.Name = &res.Name
				}
			}
		}
		if ov.kind == ingressKind {
			ov.ingress = treeIngress(v, proj, ov.namespace, ov.name)
		}
	case clusterDown(err) != nil:
		ov.down = clusterDown(err)
		status = statusOf(err)
	default:
		s.failPage(w, r, v, err)
		return
	}
	kind, _, _ := strings.Cut(ov.kind, ".")
	s.render(w, r, status, objectPage(s.newPage(r, v, kind+" "+ov.name), ov))
}

// kubeEventStatus returns how an event's type shows: a warning, or
// information.
func kubeEventStatus(e apiKubeEvent) status {
	if e.Type == "Warning" {
		return statusWarning
	}
	return statusInactive
}

// kubeEventCount says how often an event happened: "×3".
func kubeEventCount(n int) string { return "×" + strconv.Itoa(n) }
