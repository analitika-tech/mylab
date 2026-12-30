package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
)

// logsNotAllowed is the 403 page's message of a service's logs.
const logsNotAllowed = "Seeing services' logs requires the permission logs.read."

// The limits of a live stream's tail, as the API has them: 200 when it
// gives none, and 10,000 at most, which the viewer keeps, too.
const (
	defaultLogTail = 200
	maxLogTail     = 10000
)

// The log viewer's events: a batch of lines, appended, and the stream's
// end, or why it couldn't start, after which the viewer closes it.
const (
	logLinesEvent   = "lines"
	logEndEvent     = "end"
	logWarningEvent = "warning"
	logLinesID      = "log-lines"
	logStatusID     = "log-end"
	logWarningsID   = "log-warnings"
)

// apiLogWarning is a part of a service's logs that the stream doesn't
// have (LOG-03): recovered when the master reads it from the node's own
// worker instead.
type apiLogWarning struct {
	Message   string `json:"message"`
	Recovered bool   `json:"recovered"`
}

// logWarningNotice says which part of the logs the stream doesn't have,
// or that a node's worker serves it instead.
func logWarningNotice(w apiLogWarning) alert {
	if w.Recovered {
		return alert{kind: noticeInfo, title: "Some lines come from a node's worker.", message: sentence(w.Message)}
	}
	return alert{kind: noticeWarning, title: "Some logs are missing.", message: sentence(w.Message)}
}

// logStreams are the streams that the filter offers.
var logStreams = []string{"stdout", "stderr"}

// apiLogLine is a line of a service's logs: when, from which stream, task
// and node; or of a Kubernetes pod's (K8S-08), from which pod and
// container. A line over 16 KiB comes in pieces, each partial but the
// last.
type apiLogLine struct {
	TS        time.Time `json:"ts"`
	Stream    string    `json:"stream"`
	TaskID    string    `json:"task_id"`
	NodeID    string    `json:"node_id"`
	Pod       string    `json:"pod"`
	Container string    `json:"container"`
	Text      string    `json:"text"`
	Partial   bool      `json:"partial"`
}

// apiLogEnd is the end of a stream of logs: completed, max_duration or
// error, with the error.
type apiLogEnd struct {
	Reason string `json:"reason"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// ansiEscape matches the terminal's escape sequences: CSI's, such as
// colors, OSC's, such as a window's title, and the other two-character
// ones.
var ansiEscape = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)

// plainText returns a log line's text without the terminal's escape
// sequences, and without any other control character than a tab, so that
// a line is only text: templ escapes the rest.
func plainText(s string) string {
	s = ansiEscape.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		if r == '\t' || r >= 0x20 && r != 0x7f && (r < 0x80 || r > 0x9f) {
			return r
		}
		return -1
	}, s)
}

// time returns when the line was logged, in UTC, to the second, as docker
// logs -t does.
func (l apiLogLine) time() string { return l.TS.UTC().Format("2006-01-02T15:04:05Z") }

// streamLabel names the line's stream, in three letters: out, err or tty.
func (l apiLogLine) streamLabel() string {
	switch l.Stream {
	case "stdout":
		return "out"
	case "stderr":
		return "err"
	}
	return l.Stream
}

// streamClass colors the line's stream: stderr's as a warning.
func (l apiLogLine) streamClass() string {
	if l.Stream == "stderr" {
		return "text-warning"
	}
	return "text-muted"
}

// logFilter is the filter of a service's logs, from its query: how many of
// the latest lines, since and until when, whether to follow, and which
// streams, both when none is checked.
type logFilter struct {
	tail, since, until string
	follow             bool
	streams            []string
}

// logFilterOf returns the filter of r's query. A query without tail is the
// page's first view: 200 lines, followed, from both streams.
func logFilterOf(r *http.Request) logFilter {
	q := r.URL.Query()
	f := logFilter{tail: strings.TrimSpace(q.Get("tail")), since: strings.TrimSpace(q.Get("since")),
		until: strings.TrimSpace(q.Get("until")), follow: q.Get("follow") != "false"}
	if !q.Has("tail") {
		f.tail = strconv.Itoa(defaultLogTail)
	}
	for _, s := range q["stream"] {
		if slices.Contains(logStreams, s) && !slices.Contains(f.streams, s) {
			f.streams = append(f.streams, s)
		}
	}
	return f
}

// query returns f as the API's query, live or, for a download, without
// follow, and with tail only if it's set.
func (f logFilter) query(download bool) url.Values {
	q := url.Values{}
	if f.tail != "" {
		q.Set("tail", f.tail)
	}
	if f.since != "" {
		q.Set("since", f.since)
	}
	if f.until != "" {
		q.Set("until", f.until)
	}
	if !download {
		q.Set("follow", strconv.FormatBool(f.follow))
	}
	for _, s := range f.streams {
		q.Add("stream", s)
	}
	return q
}

// errors returns the errors of f's fields, by name, as the API would have
// them, so that the page never opens a stream that the API refuses: a
// tail that isn't a whole number up to 10,000, a time that's neither an
// RFC 3339 time nor a duration, and a since after until.
func (f logFilter) errors(now time.Time) map[string]string {
	errs := map[string]string{}
	if f.tail != "" {
		if n, err := strconv.Atoi(f.tail); err != nil || n < 0 || n > maxLogTail {
			errs["tail"] = "Lines must be a whole number from 0 to 10,000."
		}
	}
	since, sinceErr := logTime(f.since, now)
	until, untilErr := logTime(f.until, now)
	if sinceErr != nil {
		errs["since"] = "Since must be an RFC 3339 time, such as 2026-12-08T15:00:00Z, or a duration, such as 1h."
	}
	if untilErr != nil {
		errs["until"] = "Until must be an RFC 3339 time, such as 2026-12-08T16:00:00Z, or a duration, such as 30m."
	}
	if since != nil && until != nil && since.After(*until) {
		errs["until"] = "Until must not be earlier than since."
	}
	return errs
}

// logTime parses since or until as the API does: an RFC 3339 time, or a
// duration that means that long before now.
func logTime(s string, now time.Time) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return &t, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		t := now.Add(-d)
		return &t, nil
	}
	return nil, errors.New("web: not a time")
}

// logsPath returns the path of a service's logs' page, below which are
// its stream and its download.
func (p apiProject) logsPath(serviceID string) string {
	return projectPath(p.ID) + "/services/" + url.PathEscape(serviceID) + "/logs"
}

// logsAPIPath returns the path, in the API, of the logs of the project's
// service with serviceID, live, or, for a download, as text.
func logsAPIPath(projectID, serviceID string, download bool) string {
	path := monitoringAPIPath(projectID, "services/"+url.PathEscape(serviceID)+"/logs")
	if download {
		path += "/download"
	}
	return path
}

// logsView is a service's logs' page: the filter's form, with its errors,
// and the viewer, unless the filter has errors.
type logsView struct {
	project apiProject
	id      string
	// name is the service's name, or its ID when the page doesn't know it.
	name   string
	filter logFilter
	tail   formField
	since  formField
	until  formField
	follow selectField
	// streams are the filter's checkboxes.
	streams []checkField
	invalid bool
	// canMonitor links back to the service's drawer.
	canMonitor bool
	// server is a container's server's ID, for the logs of a bare-metal
	// project's container (P45), whose ID id is; "" for a service's.
	server string
}

// path, eventsPath and downloadPath return the paths of the logs' page,
// of its stream and of its download, with the filter.
func (v logsView) path() string {
	if v.server != "" {
		return v.project.containerPath(v.server, v.id, "/logs")
	}
	return v.project.logsPath(v.id)
}

func (v logsView) eventsPath() string { return v.path() + "/events?" + v.filter.query(false).Encode() }

func (v logsView) downloadPath() string {
	if q := v.filter.query(true); len(q) > 0 {
		return v.path() + "/download?" + q.Encode()
	}
	return v.path() + "/download"
}

// newLogsView returns the page of the logs of the service with id, named
// name, filtered by f, with the errors of its fields.
func newLogsView(proj apiProject, id, name string, f logFilter, errs map[string]string) logsView {
	v := logsView{
		project: proj, id: id, name: name, filter: f, invalid: len(errs) > 0,
		tail: formField{id: "tail", name: "tail", label: "Lines", kind: "text", value: f.tail, inputMode: "numeric",
			autocomplete: "off", hint: "How many of each task's latest lines, up to 10,000.", err: errs["tail"]},
		since: formField{id: "since", name: "since", label: "Since", kind: "text", value: f.since, autocomplete: "off", verbatim: true,
			hint: "Optional. An RFC 3339 time, or a duration, such as 1h, for that long ago.", err: errs["since"]},
		until: formField{id: "until", name: "until", label: "Until", kind: "text", value: f.until, autocomplete: "off", verbatim: true,
			hint: "Optional, as Since. With Lines, the latest lines before then.", err: errs["until"]},
		follow: selectField{id: "follow", name: "follow", label: "Follow", value: strconv.FormatBool(f.follow),
			options: []selectOption{{value: "true", label: "Follow the new lines"}, {value: "false", label: "Stop at the latest"}}},
	}
	for _, s := range logStreams {
		v.streams = append(v.streams, checkField{id: "stream-" + s, name: "stream", value: s,
			checked: len(f.streams) == 0 || slices.Contains(f.streams, s)})
	}
	return v
}

// fieldErrors counts the filter's fields with an error.
func (v logsView) fieldErrors() int {
	n := 0
	for _, e := range []string{v.tail.err, v.since.err, v.until.err} {
		if e != "" {
			n++
		}
	}
	return n
}

// serviceLogs serves GET /projects/{id}/services/{service_id}/logs: the
// service's logs, filtered by the query, which a GET form sets, so that a
// view is a link, in the viewer, which follows its stream. A filter that
// the API would refuse shows its errors, and no viewer. A service that the
// cluster doesn't have goes to the list of services, with a notice, for
// those who may see the cluster, who see its name too.
func (s *server) serviceLogs(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("logs.read") {
		s.notAllowed(w, r, v, logsNotAllowed)
		return
	}
	id := r.PathValue("service_id")
	name := id
	canMonitor := v.perms.canInProject("monitoring.read")
	if canMonitor {
		d, err := v.api.clusterService(proj.ID, id)
		switch {
		case err == nil:
			name = d.Name
		case hasCode(err, "service_not_found"):
			s.setFlash(w, serviceGone)
			http.Redirect(w, r, proj.clusterPath(), http.StatusSeeOther) //nolint:gosec // G710: clusterPath is below /projects/ on this site.
			return
		case clusterDown(err) == nil:
			s.failPage(w, r, v, err)
			return
		}
	}
	f := logFilterOf(r)
	lv := newLogsView(proj, id, name, f, f.errors(time.Now()))
	lv.canMonitor = canMonitor
	status := http.StatusOK
	if lv.invalid {
		status = http.StatusUnprocessableEntity
	}
	p := s.newPage(r, v, "Logs of "+name)
	p.live = !lv.invalid
	s.render(w, r, status, logsPage(p, lv))
}

// logsEvents serves GET …/services/{service_id}/logs/events: the stream of
// the service's logs, filtered by the query, each of the API's batches of
// lines as lines, appended, then its end, which the viewer says. A stream
// that the API refuses to open, as for a service that's gone or a cluster
// that's unavailable, ends at once, with why.
func (s *server) logsEvents(w http.ResponseWriter, r *http.Request, v *viewer) {
	if v != nil && !v.perms.canInProject("logs.read") {
		s.endLive(w, r, notAllowed)
		return
	}
	s.streamLogs(w, r, v, logsAPIPath(r.PathValue("id"), r.PathValue("service_id"), false), logEndNotice, logRefusedNotice)
}

// streamLogs serves the stream of the logs at path, in the API, filtered
// by r's query, as logsEvents says: ended says why it ended, and refused
// why the API didn't open it.
func (s *server) streamLogs(w http.ResponseWriter, r *http.Request, v *viewer, path string,
	ended func(end apiLogEnd, follow bool) alert, refused func(err error) alert,
) {
	f := logFilterOf(r)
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
				return logLinesEvent, logLines(d.Lines), true
			case logEndEvent:
				var end apiLogEnd
				if json.Unmarshal(e.data, &end) != nil {
					return "", nil, false
				}
				return logEndEvent, alertNotice(ended(end, f.follow)), true
			case logWarningEvent:
				var w apiLogWarning
				if json.Unmarshal(e.data, &w) != nil {
					return "", nil, false
				}
				return logWarningEvent, alertNotice(logWarningNotice(w)), true
			}
			return "", nil, false
		},
		refused: func(err error) (string, templ.Component) {
			return logEndEvent, alertNotice(refused(err))
		},
	})
}

// logEndNotice says why a stream of logs ended.
func logEndNotice(end apiLogEnd, follow bool) alert {
	switch {
	case end.Reason == "max_duration":
		return alert{kind: noticeInfo, title: "The logs stopped following.",
			message: "A stream of logs lasts 4 hours at most. Load the page again to follow them on."}
	case end.Reason == "error" && end.Error != nil:
		return alert{kind: noticeError, title: "The logs stopped.", message: sentence(end.Error.Message), code: end.Error.Code}
	case end.Reason == "error":
		return alert{kind: noticeError, title: "The logs stopped."}
	case follow:
		return alert{kind: noticeInfo, title: "The logs ended.", message: "The service has no more lines to follow."}
	}
	return alert{kind: noticeInfo, title: "That's every line.", message: "The view doesn't follow the new ones."}
}

// logRefusedNotice says why the API refused to open a stream of logs: the
// service is gone, the cluster can't answer, the filter is refused, or the
// user has as many log streams open as they may.
func logRefusedNotice(err error) alert {
	e, _ := asAPIError(err)
	switch {
	case hasCode(err, "service_not_found"):
		return alert{kind: noticeInfo, title: "The service is gone.", message: "The cluster no longer has it, so it has no logs to show."}
	case hasCode(err, "stream_limit_reached"):
		return alert{kind: noticeWarning, title: "Too many log streams.",
			message: "You have as many log streams open as you may, live and downloads together: close one, then load this page again."}
	case clusterDown(err) != nil:
		return *clusterDown(err)
	case e != nil:
		return alert{kind: noticeError, title: "The logs can't be shown.", message: sentence(e.detail), code: e.code, requestID: e.requestID}
	}
	return alert{kind: noticeError, title: "The logs can't be shown."}
}

// logsDownload serves GET …/services/{service_id}/logs/download: the
// service's logs, filtered by the query, which never follows, as a
// plain-text attachment, which streams from the API to the browser as it
// comes, however long it is. A filter that the API would refuse gets the
// logs' page, with its errors.
func (s *server) logsDownload(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("logs.read") {
		s.notAllowed(w, r, v, logsNotAllowed)
		return
	}
	id := r.PathValue("service_id")
	lv := newLogsView(proj, id, id, logFilterOf(r), nil)
	lv.canMonitor = v.perms.canInProject("monitoring.read")
	s.downloadLogs(w, r, v, lv, logsAPIPath(proj.ID, id, true))
}

// downloadLogs answers the download of the logs of page, at path in the
// API, as logsDownload says.
func (s *server) downloadLogs(w http.ResponseWriter, r *http.Request, v *viewer, page logsView, path string) {
	f, id := page.filter, page.id
	if !r.URL.Query().Has("tail") {
		// A download without a tail is every line, as the API's.
		f.tail = ""
	}
	if errs := f.errors(time.Now()); len(errs) > 0 {
		lv := newLogsView(page.project, id, page.name, f, errs)
		lv.canMonitor, lv.server = page.canMonitor, page.server
		s.render(w, r, http.StatusUnprocessableEntity, logsPage(s.newPage(r, v, "Logs of "+page.name), lv))
		return
	}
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
		h.Set("Content-Disposition", `attachment; filename="`+safeFileName(id)+`.log"`)
	}
	w.WriteHeader(http.StatusOK)
	if err := copyLive(w, body); err != nil && r.Context().Err() == nil {
		s.log.Warn("a logs download stopped", "error", err.Error())
	}
}

// copyLive copies body to w as it comes, each write with a deadline, as a
// live stream's, so that a browser that stops reading is dropped, and
// flushed.
func copyLive(w http.ResponseWriter, body io.Reader) error {
	rc := http.NewResponseController(w)
	buf := make([]byte, 32<<10)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if derr := rc.SetWriteDeadline(time.Now().Add(liveWriteTimeout)); derr != nil && !errors.Is(derr, http.ErrNotSupported) {
				return derr
			}
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if ferr := rc.Flush(); ferr != nil && !errors.Is(ferr, http.ErrNotSupported) {
				return ferr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
