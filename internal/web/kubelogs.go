package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
)

// kubeLogFilter is the filter of a pod's or a workload's logs (K8S-08),
// from its query: how many of the latest lines, since when, whether to
// follow, which container, and, for a pod, whether to read the previous
// container's log, which never follows.
type kubeLogFilter struct {
	tail, since, container string
	follow, previous       bool
}

// kubeLogFilterOf returns the filter of r's query. A query without tail
// is the page's first view: 200 lines, followed.
func kubeLogFilterOf(r *http.Request) kubeLogFilter {
	q := r.URL.Query()
	f := kubeLogFilter{tail: strings.TrimSpace(q.Get("tail")), since: strings.TrimSpace(q.Get("since")),
		container: strings.TrimSpace(q.Get("container")), follow: q.Get("follow") != "false", previous: q.Get("previous") == "true"}
	if !q.Has("tail") {
		f.tail = strconv.Itoa(defaultLogTail)
	}
	if f.previous {
		f.follow = false
	}
	return f
}

// query returns f as the API's query, live or, for a download, without
// follow, and with tail only if it's set.
func (f kubeLogFilter) query(download bool) url.Values {
	q := url.Values{}
	if f.tail != "" {
		q.Set("tail", f.tail)
	}
	if f.since != "" {
		q.Set("since", f.since)
	}
	if f.container != "" {
		q.Set("container", f.container)
	}
	if f.previous {
		q.Set("previous", "true")
	}
	if !download {
		q.Set("follow", strconv.FormatBool(f.follow))
	}
	return q
}

// errors returns the errors of f's fields, by name, as the API would have
// them: a tail that isn't a whole number up to 10,000, and a since that's
// neither an RFC 3339 time nor a duration.
func (f kubeLogFilter) errors(now time.Time) map[string]string {
	lf := logFilter{tail: f.tail, since: f.since}
	return lf.errors(now)
}

// The paths of a pod's logs, and of a workload's: their pages, their
// streams, and a pod's download, with f's query.
func (p apiProject) podLogsPath(namespace, pod, container string, previous bool) string {
	path := p.podPath(namespace, pod) + "/logs"
	q := url.Values{}
	if container != "" {
		q.Set("container", container)
	}
	if previous {
		q.Set("previous", "true")
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return path
}

// kubeLogsView is a pod's or a workload's logs' page: the filter's form,
// with its errors, and the viewer, unless the filter has errors.
type kubeLogsView struct {
	project apiProject
	// title names what the logs are of: "pod whoami-7c9d" or "Deployment
	// whoami"; base is its page's path, without a query; drawer its
	// drawer's, for those who may see the cluster, or "".
	title, base, drawer string
	namespace           string
	// pod is the pod's name, for a pod's logs, or "" for a workload's,
	// whose lines name their pods.
	pod        string
	filter     kubeLogFilter
	tail       formField
	since      formField
	follow     selectField
	container  *selectField
	containerT *formField
	previous   *checkField
	invalid    bool
}

// eventsPath and downloadPath are the paths of the logs' stream, and of a
// pod's download, with the filter.
func (v kubeLogsView) eventsPath() string {
	return v.base + "/events?" + v.filter.query(false).Encode()
}
func (v kubeLogsView) downloadPath() string {
	q := v.filter.query(true)
	if len(q) == 0 {
		return v.base + "/download"
	}
	return v.base + "/download?" + q.Encode()
}

// fieldErrors counts the filter's fields with an error.
func (v kubeLogsView) fieldErrors() int {
	n := 0
	for _, e := range []string{v.tail.err, v.since.err} {
		if e != "" {
			n++
		}
	}
	return n
}

// newKubeLogsView returns the logs' page, filtered by f, with the errors
// of its fields; containers are the pod's, for its picker, nil when the
// page doesn't know them.
func newKubeLogsView(proj apiProject, f kubeLogFilter, errs map[string]string, pod bool, containers []apiKubeContainer) kubeLogsView {
	v := kubeLogsView{
		project: proj, filter: f, invalid: len(errs) > 0,
		tail: formField{id: "tail", name: "tail", label: "Lines", kind: "text", value: f.tail, inputMode: "numeric",
			autocomplete: "off", hint: "How many of the latest lines, up to 10,000.", err: errs["tail"]},
		since: formField{id: "since", name: "since", label: "Since", kind: "text", value: f.since, autocomplete: "off", verbatim: true,
			hint: "Optional. An RFC 3339 time, or a duration, such as 1h, for that long ago.", err: errs["since"]},
		follow: selectField{id: "follow", name: "follow", label: "Follow", value: strconv.FormatBool(f.follow),
			options: []selectOption{{value: "true", label: "Follow the new lines"}, {value: "false", label: "Stop at the latest"}}},
	}
	switch {
	case len(containers) > 1:
		c := selectField{id: "container", name: "container", label: "Container", value: f.container,
			hint: "The pod's containers each have their own log."}
		for _, ct := range containers {
			c.options = append(c.options, selectOption{value: ct.Name, label: ct.Name})
		}
		v.container = &c
	case len(containers) == 0:
		hint := "Optional: the container's name, which a pod of several containers needs."
		if !pod {
			hint = "Optional: only this container's lines, of the pods that have it, an init container's too; every app container's when it's empty."
		}
		v.containerT = &formField{id: "container", name: "container", label: "Container", kind: "text", value: f.container,
			autocomplete: "off", verbatim: true, hint: hint}
	}
	if pod {
		v.previous = &checkField{id: "previous", name: "previous", value: "true", checked: f.previous,
			hint: "The log of the container that ended before this one, as in a crash loop: the kubelet keeps it until the next restart. It never follows."}
	}
	return v
}

// podLogs serves GET …/namespaces/{namespace}/pods/{pod}/logs: a pod's
// container's logs, filtered by the query, in the viewer, which follows its
// stream, with a picker of the pod's containers, and Previous.
func (s *server) podLogs(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("logs.read") {
		s.notAllowed(w, r, v, logsNotAllowed)
		return
	}
	namespace, pod := r.PathValue("namespace"), r.PathValue("pod")
	f := kubeLogFilterOf(r)
	var containers []apiKubeContainer
	canMonitor := v.perms.canInProject("monitoring.read")
	if canMonitor {
		d, err := v.api.kubePod(proj.ID, namespace, pod)
		switch {
		case err == nil:
			containers = d.Containers
		case hasCode(err, "not_found"):
			s.setFlash(w, podGone)
			http.Redirect(w, r, proj.clusterPath()+"#"+namespaceKey(namespace), http.StatusSeeOther) //nolint:gosec // G710: clusterPath escapes the project's ID, so the path stays below /projects/ on this site.
			return
		case clusterDown(err) == nil:
			s.failPage(w, r, v, err)
			return
		}
	}
	if f.container == "" && len(containers) > 0 {
		f.container = containers[0].Name
	}
	lv := newKubeLogsView(proj, f, f.errors(time.Now()), true, containers)
	lv.title, lv.namespace, lv.pod = "pod "+pod, namespace, pod
	lv.base = proj.podPath(namespace, pod) + "/logs"
	if canMonitor {
		lv.drawer = proj.podPath(namespace, pod)
	}
	s.renderKubeLogs(w, r, v, lv, "Logs of "+pod)
}

// workloadLogs serves GET …/namespaces/{namespace}/workloads/{kind}/{name}/logs:
// the logs of every pod of a workload, each line with its pod and
// container, filtered by the query.
func (s *server) workloadLogs(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("logs.read") {
		s.notAllowed(w, r, v, logsNotAllowed)
		return
	}
	namespace, kind, name := r.PathValue("namespace"), strings.ToLower(r.PathValue("kind")), r.PathValue("name")
	if !slices.Contains(workloadPathKinds, kind) {
		s.notFound(w, r, v)
		return
	}
	f := kubeLogFilterOf(r)
	f.previous = false
	lv := newKubeLogsView(proj, f, f.errors(time.Now()), false, nil)
	lv.title, lv.namespace = workloadTitle(kubeKindLabel(kind), name), namespace
	lv.base = proj.workloadPath(namespace, kind, name) + "/logs"
	if v.perms.canInProject("monitoring.read") {
		lv.drawer = proj.workloadPath(namespace, kind, name)
	}
	s.renderKubeLogs(w, r, v, lv, "Logs of "+name)
}

// renderKubeLogs renders a logs' page, titled title.
func (s *server) renderKubeLogs(w http.ResponseWriter, r *http.Request, v *viewer, lv kubeLogsView, title string) {
	status := http.StatusOK
	if lv.invalid {
		status = http.StatusUnprocessableEntity
	}
	p := s.newPage(r, v, title)
	p.live = !lv.invalid
	s.render(w, r, status, kubeLogsPage(p, lv))
}

// kubeLogsAPIPath returns the path, in the API, of the logs below the
// project's namespace: rest is pods/{pod}/logs or
// workloads/{kind}/{name}/logs.
func kubeLogsAPIPath(projectID, namespace, rest string) string {
	return kubeAPIPath(projectID, "namespaces/"+url.PathEscape(namespace)+"/"+rest)
}

// podLogsEvents and workloadLogsEvents serve the streams of a pod's logs,
// and of a workload's, …/logs/events: each of the API's batches of lines
// as lines, appended, then its end, as a service's (logsEvents).
func (s *server) podLogsEvents(w http.ResponseWriter, r *http.Request, v *viewer) {
	rest := "pods/" + url.PathEscape(r.PathValue("pod")) + "/logs"
	s.kubeLogsEvents(w, r, v, kubeLogsAPIPath(r.PathValue("id"), r.PathValue("namespace"), rest), false)
}

func (s *server) workloadLogsEvents(w http.ResponseWriter, r *http.Request, v *viewer) {
	rest := "workloads/" + url.PathEscape(strings.ToLower(r.PathValue("kind"))) + "/" + url.PathEscape(r.PathValue("name")) + "/logs"
	s.kubeLogsEvents(w, r, v, kubeLogsAPIPath(r.PathValue("id"), r.PathValue("namespace"), rest), true)
}

// kubeLogsEvents serves a stream of Kubernetes logs from the API's at
// path, filtered by r's query: lines with their pods too, when pods.
func (s *server) kubeLogsEvents(w http.ResponseWriter, r *http.Request, v *viewer, path string, pods bool) {
	if v != nil && !v.perms.canInProject("logs.read") {
		s.endLive(w, r, notAllowed)
		return
	}
	f := kubeLogFilterOf(r)
	s.serveLive(w, r, v, liveFeed{
		path: path + "?" + f.query(false).Encode(),
		render: func(e apiEvent) (string, templ.Component, bool) {
			switch e.name {
			case logLinesEvent:
				var d struct {
					Lines []apiLogLine `json:"lines"`
				}
				if json.Unmarshal(e.data, &d) != nil || len(d.Lines) == 0 {
					return "", nil, false
				}
				return logLinesEvent, kubeLogLines(d.Lines, pods), true
			case logEndEvent:
				var end apiLogEnd
				if json.Unmarshal(e.data, &end) != nil {
					return "", nil, false
				}
				return logEndEvent, alertNotice(kubeLogEndNotice(end, f.follow)), true
			}
			return "", nil, false
		},
		refused: func(err error) (string, templ.Component) {
			return logEndEvent, alertNotice(kubeLogRefusedNotice(err))
		},
	})
}

// kubeLogEndNotice says why a stream of Kubernetes logs ended.
func kubeLogEndNotice(end apiLogEnd, follow bool) alert {
	a := logEndNotice(end, follow)
	if end.Reason == "completed" && follow {
		a.message = "The container has no more lines to follow: it ended."
	}
	return a
}

// kubeLogRefusedNotice says why the API refused to open a stream of
// Kubernetes logs: the pod or the workload is gone, a container is
// needed, or the reasons of a service's logs.
func kubeLogRefusedNotice(err error) alert {
	e, _ := asAPIError(err)
	switch {
	case hasCode(err, "not_found"):
		return alert{kind: noticeInfo, title: "It's gone.", message: "The cluster no longer has it, so it has no logs to show."}
	case hasCode(err, "container_required"):
		var names []string
		for _, p := range e.fields {
			names = append(names, p.Message)
		}
		msg := "The pod has several containers: choose one."
		if len(names) > 0 {
			msg += " They are: " + strings.Join(names, ", ") + "."
		}
		return alert{kind: noticeWarning, title: "Which container?", message: msg}
	case hasCode(err, "container_not_found"):
		return alert{kind: noticeWarning, title: "No such container.", message: "The pod has no container of that name."}
	}
	return logRefusedNotice(err)
}

// podLogsDownload serves GET …/pods/{pod}/logs/download: the container's
// logs, filtered by the query, which never follows, as a plain-text
// attachment, streamed from the API as it comes.
func (s *server) podLogsDownload(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("logs.read") {
		s.notAllowed(w, r, v, logsNotAllowed)
		return
	}
	namespace, pod := r.PathValue("namespace"), r.PathValue("pod")
	f := kubeLogFilterOf(r)
	if !r.URL.Query().Has("tail") {
		f.tail = ""
	}
	if errs := f.errors(time.Now()); len(errs) > 0 {
		lv := newKubeLogsView(proj, f, errs, true, nil)
		lv.title, lv.namespace, lv.pod = "pod "+pod, namespace, pod
		lv.base = proj.podPath(namespace, pod) + "/logs"
		s.render(w, r, http.StatusUnprocessableEntity, kubeLogsPage(s.newPage(r, v, "Logs of "+pod), lv))
		return
	}
	path := kubeLogsAPIPath(proj.ID, namespace, "pods/"+url.PathEscape(pod)+"/logs/download")
	if q := f.query(true); len(q) > 0 {
		path += "?" + q.Encode()
	}
	header, body, err := v.api.body(r.Context(), path, "text/plain")
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	defer func() { _ = body.Close() }()
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	if cd := header.Get("Content-Disposition"); cd != "" {
		h.Set("Content-Disposition", cd)
	} else {
		h.Set("Content-Disposition", `attachment; filename="`+safeFileName(pod)+`.log"`)
	}
	w.WriteHeader(http.StatusOK)
	if err := copyLive(w, body); err != nil && r.Context().Err() == nil {
		s.log.Warn("a logs download stopped", "error", err.Error())
	}
}
