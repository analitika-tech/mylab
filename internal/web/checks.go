package web

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A project's custom checks (UI-43, DESIGN §13): the Checks tab of its
// Alerts page, which lists ALR-04's checks with their last runs; the form
// that creates one, or changes one; Run now; and Delete, which asks first.
// alerts.read lists them, alerts.checks.manage changes them, and a command
// check takes servers.exec too, as the API says.

// The checks' messages of the 403 page.
const (
	checksNotAllowed       = "Seeing a project's custom checks requires the permission alerts.read."
	manageChecksNotAllowed = "Changing a project's custom checks requires the permission alerts.checks.manage."
	commandCheckNotAllowed = "A command check runs its command on the project's servers, which requires the permission servers.exec too."
)

// The kinds of checks, as the API names them.
const (
	checkKindURL     = "url"
	checkKindCommand = "command"
)

// apiCheck is a custom check, as the API shows it (ALR-04).
type apiCheck struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Description     string     `json:"description"`
	Kind            string     `json:"kind"`
	Method          *string    `json:"method"`
	URL             *string    `json:"url"`
	ExpectedStatus  *int       `json:"expected_status"`
	Command         *string    `json:"command"`
	ServerIDs       []string   `json:"server_ids"`
	All             *bool      `json:"all"`
	NoRoot          *bool      `json:"no_root"`
	TimeoutSeconds  int        `json:"timeout_seconds"`
	IntervalSeconds int        `json:"interval_seconds"`
	ForSeconds      int        `json:"for_seconds"`
	Severity        string     `json:"severity"`
	NextRunAt       time.Time  `json:"next_run_at"`
	LastRunAt       *time.Time `json:"last_run_at"`
	LastOK          *bool      `json:"last_ok"`
	LastSummary     *string    `json:"last_summary"`
	CreatedAt       time.Time  `json:"created_at"`
}

func apiChecksPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/alert-checks"
}

func apiCheckPath(projectID, id string) string {
	return apiChecksPath(projectID) + "/" + url.PathEscape(id)
}

func (c *apiClient) checks(projectID string) ([]apiCheck, error) {
	return listAll[apiCheck](c, apiChecksPath(projectID))
}

func (c *apiClient) check(projectID, id string) (apiCheck, error) {
	var out apiCheck
	err := c.call(http.MethodGet, apiCheckPath(projectID, id), nil, &out)
	return out, err
}

func (c *apiClient) createCheck(projectID string, body map[string]any) (apiCheck, error) {
	var out apiCheck
	err := c.call(http.MethodPost, apiChecksPath(projectID), body, &out)
	return out, err
}

func (c *apiClient) updateCheck(projectID, id string, body map[string]any) (apiCheck, error) {
	var out apiCheck
	err := c.call(http.MethodPatch, apiCheckPath(projectID, id), body, &out)
	return out, err
}

func (c *apiClient) runCheck(projectID, id string) (apiCheck, error) {
	var out apiCheck
	err := c.call(http.MethodPost, apiCheckPath(projectID, id)+"/run", nil, &out)
	return out, err
}

func (c *apiClient) deleteCheck(projectID, id string) error {
	return c.call(http.MethodDelete, apiCheckPath(projectID, id), nil, nil)
}

// The checks' pages, below the project's Alerts page.
func (p apiProject) checksPath() string { return p.alertsPath() + "/checks" }
func (p apiProject) newCheckPath(kind string) string {
	return p.checksPath() + "/new?kind=" + url.QueryEscape(kind)
}
func (p apiProject) checkPath(id string) string       { return p.checksPath() + "/" + url.PathEscape(id) }
func (p apiProject) checkAnchorPath(id string) string { return p.checksPath() + "#check-" + id }

// alertsTabs are the switch between a project's alerts and its checks.
func alertsTabs(p apiProject, checks bool) []switchLink {
	return []switchLink{
		{label: "Alerts", href: p.alertsPath(), current: !checks},
		{label: "Checks", href: p.checksPath(), current: checks},
	}
}

// durationText says a number of seconds for people: "at once" for 0, and
// else in hours, minutes or seconds, whichever is whole.
func durationText(secs int) string {
	switch {
	case secs == 0:
		return "at once"
	case secs%3600 == 0:
		return fmt.Sprintf("%d h", secs/3600)
	case secs%60 == 0:
		return fmt.Sprintf("%d min", secs/60)
	}
	return fmt.Sprintf("%d s", secs)
}

// checksView is the Checks tab: the project's checks, the alert of each
// that fires or is pending, and the servers' names.
type checksView struct {
	project apiProject
	checks  []apiCheck
	// alerts are the checks' alerts that fire or are pending, by the
	// check's ID.
	alerts map[string]apiAlert
	// servers are the project's servers' names, by ID, or nil when the
	// viewer can't read them.
	servers            map[string]string
	canManage, canExec bool
}

// target says what a check checks: a URL check's method, URL and status, or
// where a command check's command runs, and as whom.
func (v checksView) target(c apiCheck) string {
	if c.Kind == checkKindURL {
		return fmt.Sprintf("%s, expects %d", str(c.Method), intOf(c.ExpectedStatus))
	}
	where := "on every server"
	if c.All == nil || !*c.All {
		names := make([]string, len(c.ServerIDs))
		for i, id := range c.ServerIDs {
			names[i] = cmp.Or(v.servers[id], id)
		}
		where = "on " + strings.Join(names, ", ")
	}
	if c.NoRoot != nil && *c.NoRoot {
		return where + ", as the SSH user"
	}
	return where + ", as root"
}

// code returns a check's URL or command.
func (c apiCheck) code() string {
	if c.Kind == checkKindURL {
		return str(c.URL)
	}
	return str(c.Command)
}

// kindLabel names a check's kind.
func (c apiCheck) kindLabel() string {
	if c.Kind == checkKindURL {
		return "URL"
	}
	return "Command"
}

// schedule says how often a check runs, and when its alert fires.
func (c apiCheck) schedule() string {
	fires := "fires at once"
	if c.ForSeconds > 0 {
		fires = "fires after " + durationText(c.ForSeconds)
	}
	return fmt.Sprintf("Every %s; %s", durationText(c.IntervalSeconds), fires)
}

// canEdit reports whether the viewer may change the check.
func (v checksView) canEdit(c apiCheck) bool {
	return v.canManage && (c.Kind == checkKindURL || v.canExec)
}

// intOf returns what p points to, or 0.
func intOf(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// checkAlerts returns the project's custom_check alerts that fire or are
// pending, by their check's ID: one that can't be read leaves the page
// without them.
func (s *server) checkAlerts(v *viewer, proj apiProject) map[string]apiAlert {
	q := url.Values{"project_id": {proj.ID}, "rule": {"custom_check"}, "silenced": {"show"},
		"since": {time.Now().UTC().Format(time.RFC3339)}}
	as, err := listAll[apiAlert](v.api, "/alerts?"+q.Encode())
	if err != nil {
		if !isUnauthenticated(err) {
			s.log.Warn("can't read the checks' alerts", "project_id", proj.ID, "error", err.Error())
		}
		return nil
	}
	out := map[string]apiAlert{}
	for _, a := range as {
		if a.State != "resolved" && a.Target.Type == "check" {
			out[a.Target.ID] = a
		}
	}
	return out
}

// serverNames returns the project's servers' names, by ID, or nil when the
// viewer can't read them.
func serverNames(v *viewer, proj apiProject) map[string]string {
	if !v.perms.canInProject("servers.read") {
		return nil
	}
	list, err := v.api.servers(proj.ID)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, srv := range list {
		out[srv.ID] = srv.Name
	}
	return out
}

// checksPage serves GET /projects/{id}/alerts/checks: the project's checks,
// each with what it checks, how often, and its last run, and for those who
// may, Run now, Edit and Delete, and New check.
func (s *server) checksPage(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("alerts.read") {
		s.notAllowed(w, r, v, checksNotAllowed)
		return
	}
	list, err := v.api.checks(proj.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	cv := checksView{project: proj, checks: list, alerts: s.checkAlerts(v, proj), servers: serverNames(v, proj),
		canManage: v.perms.canInProject("alerts.checks.manage"), canExec: v.perms.canInProject("servers.exec")}
	s.render(w, r, http.StatusOK, checksPage(s.newPage(r, v, "Checks"), cv))
}

// checkForm is the form that creates a check, of a kind, or changes one.
type checkForm struct {
	project apiProject
	// check is the check that it changes, or nil for a new one.
	check *apiCheck
	kind  string
	name, description, url, expected, command,
	interval, forField, timeout formField
	method, severity selectField
	// servers are the project's servers, and serversUnknown says why
	// they're not listed; checked are the IDs of the checked ones.
	servers        []apiServer
	serversUnknown string
	checked        map[string]bool
	all, noRoot    checkField
	// canExec says that the viewer may create a command check.
	canExec bool
	failed  *alert
}

// newCheckForm returns the form of a new check of the kind, with the
// API's defaults, or of the check's values when it changes c.
func newCheckForm(proj apiProject, kind string, c *apiCheck) checkForm {
	f := checkForm{project: proj, check: c, kind: kind, checked: map[string]bool{}}
	f.name = formField{id: "check-name", name: "name", label: "Name", kind: "text", required: true, verbatim: true,
		hint: "A DNS label, unique in the project, such as seaweedfs: 1 to 63 lowercase letters, digits and hyphens."}
	f.description = formField{id: "check-description", name: "description", label: "Description (optional)",
		rows: 2, hint: "What it checks, for people."}
	f.url = formField{id: "check-url", name: "url", label: "URL", kind: "text", required: true, verbatim: true,
		hint: "http:// or https://. The master sends the request itself, follows no redirect, and connects to no loopback or metadata address."}
	f.method = selectField{id: "check-method", name: "method", label: "Method", value: "GET",
		options: []selectOption{{value: "GET", label: "GET"}, {value: "HEAD", label: "HEAD"}, {value: "POST", label: "POST"}}}
	f.expected = formField{id: "check-expected", name: "expected_status", label: "Expected status", kind: "text",
		inputMode: "numeric", value: "200", hint: "Any other status fails the check: a redirect can be expected."}
	f.command = formField{id: "check-command", name: "command", label: "Command", rows: 3, code: true, required: true,
		hint: "A shell command, which must exit 0 on each server. ${NAME} is the project's variable, and the output is masked."}
	f.all = checkField{id: "check-all", name: "all", value: "1", hint: "Every server that the project has when it runs."}
	f.noRoot = checkField{id: "check-no-root", name: "no_root", value: "1",
		hint: "It runs as root otherwise, through sudo -n where the SSH user isn't root."}
	f.interval = formField{id: "check-interval", name: "interval_seconds", label: "Interval (seconds)", kind: "text",
		inputMode: "numeric", value: "60", hint: "How often it runs: every 30 seconds at least."}
	f.forField = formField{id: "check-for", name: "for_seconds", label: "Fires after (seconds)", kind: "text",
		inputMode: "numeric", value: "0", hint: "How long it must fail before its alert fires: 0 fires at once."}
	f.timeout = formField{id: "check-timeout", name: "timeout_seconds", label: "Timeout (seconds)", kind: "text",
		inputMode: "numeric", value: "10", hint: "How long a run may take: up to the interval, and an hour."}
	f.severity = selectField{id: "check-severity", name: "severity", label: "Severity", value: "warning",
		options: []selectOption{{value: "warning", label: "Warning"}, {value: "critical", label: "Critical"}}}
	if c == nil {
		f.all.checked = true
		return f
	}
	f.name.value, f.description.value = c.Name, c.Description
	f.url.value, f.method.value, f.expected.value = str(c.URL), cmp.Or(str(c.Method), "GET"), strconv.Itoa(intOf(c.ExpectedStatus))
	f.command.value = str(c.Command)
	f.all.checked, f.noRoot.checked = c.All != nil && *c.All, c.NoRoot != nil && *c.NoRoot
	for _, id := range c.ServerIDs {
		f.checked[id] = true
	}
	f.interval.value, f.forField.value = strconv.Itoa(c.IntervalSeconds), strconv.Itoa(c.ForSeconds)
	f.timeout.value, f.severity.value = strconv.Itoa(c.TimeoutSeconds), c.Severity
	return f
}

// action is the path that the form posts to.
func (f checkForm) action() string {
	if f.check != nil {
		return f.project.checkPath(f.check.ID) + "/edit"
	}
	return f.project.checksPath() + "/new?kind=" + url.QueryEscape(f.kind)
}

// title is the form's page's title.
func (f checkForm) title() string {
	if f.check != nil {
		return "Edit check " + f.check.Name
	}
	return "New check"
}

// kinds are the links of the switch of a new check's kind: the command's
// only for a holder of servers.exec.
func (f checkForm) kinds() []switchLink {
	links := []switchLink{{label: "URL", href: f.project.newCheckPath(checkKindURL), current: f.kind == checkKindURL}}
	if f.canExec {
		links = append(links, switchLink{label: "Command", href: f.project.newCheckPath(checkKindCommand),
			current: f.kind == checkKindCommand})
	}
	return links
}

// serverField returns the checkbox of a server.
func (f checkForm) serverField(srv apiServer) checkField {
	return checkField{id: "check-server-" + srv.ID, name: "server_id", value: srv.ID, checked: f.checked[srv.ID],
		hint: srv.Address}
}

// fill sets the form's fields to what the form posted.
func (f *checkForm) fill(form url.Values) {
	for _, fld := range []*formField{&f.name, &f.description, &f.url, &f.expected, &f.command, &f.interval,
		&f.forField, &f.timeout} {
		fld.value = form.Get(fld.name)
		if fld.rows == 0 || fld.name == "description" {
			fld.value = strings.TrimSpace(fld.value)
		}
	}
	f.method.value, f.severity.value = form.Get("method"), form.Get("severity")
	f.all.checked, f.noRoot.checked = form.Get("all") != "", form.Get("no_root") != ""
	f.checked = map[string]bool{}
	for _, id := range form["server_id"] {
		f.checked[id] = true
	}
}

// numbers reads the form's numbers into body, by their names, and sets the
// error of each that isn't a whole number. It reports whether all are.
func (f *checkForm) numbers(body map[string]any, fields ...*formField) bool {
	ok := true
	for _, fld := range fields {
		n, err := strconv.Atoi(strings.TrimSpace(fld.value))
		if err != nil || n < 0 {
			fld.err = fieldError(fld.label, "must be a whole number")
			ok = false
			continue
		}
		body[fld.name] = n
	}
	return ok
}

// body returns the API's body of the form: a new check's whole, or a
// change's fields that differ from the check's. ok is false when a number
// isn't one, whose field says so.
func (f *checkForm) body() (map[string]any, bool) {
	all := map[string]any{"name": f.name.value, "description": f.description.value, "severity": f.severity.value}
	nums := []*formField{&f.interval, &f.forField, &f.timeout}
	if f.kind == checkKindURL {
		all["url"], all["method"] = f.url.value, f.method.value
		nums = append(nums, &f.expected)
	} else {
		all["command"] = f.command.value
		all["no_root"] = f.noRoot.checked
		all["all"] = f.all.checked
		if !f.all.checked {
			ids := []string{}
			for _, srv := range f.servers {
				if f.checked[srv.ID] {
					ids = append(ids, srv.ID)
				}
			}
			// Servers that the form doesn't list stay checked.
			for id := range f.checked {
				if !slices.ContainsFunc(f.servers, func(srv apiServer) bool { return srv.ID == id }) {
					ids = append(ids, id)
				}
			}
			all["server_ids"] = ids
		}
	}
	if !f.numbers(all, nums...) {
		return nil, false
	}
	if f.check == nil {
		all["kind"] = f.kind
		if all["description"] == "" {
			delete(all, "description")
		}
		return all, true
	}
	// A change sends what differs.
	old := newCheckForm(f.project, f.kind, f.check)
	before := map[string]any{"name": old.name.value, "description": old.description.value, "severity": old.severity.value,
		"url": old.url.value, "method": old.method.value, "command": old.command.value, "no_root": old.noRoot.checked,
		"all": old.all.checked, "expected_status": intOf(f.check.ExpectedStatus), "interval_seconds": f.check.IntervalSeconds,
		"for_seconds": f.check.ForSeconds, "timeout_seconds": f.check.TimeoutSeconds}
	changes := map[string]any{}
	for k, val := range all {
		if k == "server_ids" {
			ids, _ := val.([]string)
			if !slices.Equal(sortedCopy(ids), sortedCopy(f.check.ServerIDs)) || old.all.checked {
				changes[k] = val
			}
			continue
		}
		if before[k] != val {
			changes[k] = val
		}
	}
	return changes, true
}

// sortedCopy returns a sorted copy of l.
func sortedCopy(l []string) []string {
	out := slices.Clone(l)
	slices.Sort(out)
	return out
}

// loadServers lists the project's servers in a command check's form, or
// says why they aren't listed.
func (f *checkForm) loadServers(v *viewer) {
	if f.kind != checkKindCommand {
		return
	}
	if !v.perms.canInProject("servers.read") {
		f.serversUnknown = "Listing the servers requires the permission servers.read: the check can run on all of them."
		return
	}
	list, err := v.api.servers(f.project.ID)
	if err != nil {
		f.serversUnknown = "The servers can't be listed: the check can run on all of them."
		return
	}
	f.servers = list
}

// renderCheckForm renders the form with status.
func (s *server) renderCheckForm(w http.ResponseWriter, r *http.Request, v *viewer, status int, f checkForm) {
	s.render(w, r, status, checkFormPage(s.newPage(r, v, f.title()), f))
}

// newCheck serves GET /projects/{id}/alerts/checks/new: the form of a new
// check, of the kind that the query says, URL by default.
func (s *server) newCheck(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	f, ok := s.newCheckFormOf(w, r, v, proj)
	if !ok {
		return
	}
	f.loadServers(v)
	s.renderCheckForm(w, r, v, http.StatusOK, f)
}

// newCheckFormOf returns the form of a new check of the query's kind, or
// answers the 403 page, when the viewer may not create one, and ok is
// false.
func (s *server) newCheckFormOf(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (checkForm, bool) {
	if !v.perms.canInProject("alerts.checks.manage") {
		s.notAllowed(w, r, v, manageChecksNotAllowed)
		return checkForm{}, false
	}
	kind := checkKindURL
	if r.URL.Query().Get("kind") == checkKindCommand {
		kind = checkKindCommand
	}
	canExec := v.perms.canInProject("servers.exec")
	if kind == checkKindCommand && !canExec {
		s.notAllowed(w, r, v, commandCheckNotAllowed)
		return checkForm{}, false
	}
	f := newCheckForm(proj, kind, nil)
	f.canExec = canExec
	return f, true
}

// createCheck serves POST /projects/{id}/alerts/checks/new: it creates the
// check that the form posts, which runs at once, and goes to the list, or
// shows the form again with what the API refused.
func (s *server) createCheck(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	f, ok := s.newCheckFormOf(w, r, v, proj)
	if !ok {
		return
	}
	f.loadServers(v)
	f.fill(form)
	body, ok := f.body()
	if !ok {
		f.failed = &alert{kind: noticeError, title: "Check not created.", message: fixBelow(1)}
		s.renderCheckForm(w, r, v, http.StatusUnprocessableEntity, f)
		return
	}
	c, err := v.api.createCheck(proj.ID, body)
	if err != nil {
		s.checkFailed(w, r, v, err, "Check not created.", f)
		return
	}
	s.setFlash(w, alert{kind: noticeSuccess, title: "Check " + c.Name + " created.",
		message: "It runs now, then every " + durationText(c.IntervalSeconds) + ": its result shows here in a moment."})
	http.Redirect(w, r, proj.checkAnchorPath(c.ID), http.StatusSeeOther)
}

// checkFailed shows the form again, with what err says: a field's errors
// beside it, and anything else above the form.
func (s *server) checkFailed(w http.ResponseWriter, r *http.Request, v *viewer, err error, title string, f checkForm) {
	status := statusOf(err)
	if hasCode(err, "alert_check_name_taken") {
		f.name.err = "Another check of the project has this name."
		f.failed = &alert{kind: noticeError, title: title, message: fixBelow(1)}
		s.renderCheckForm(w, r, v, http.StatusConflict, f)
		return
	}
	if fields, others, ok := validationErrors(err); ok {
		n := setFieldErrors(fields, &f.name, &f.description, &f.url, &f.expected, &f.command, &f.interval,
			&f.forField, &f.timeout)
		for name, sel := range map[string]*selectField{"method": &f.method, "severity": &f.severity} {
			if msg, ok := fields[name]; ok {
				sel.err = fieldError(sel.label, msg)
				n++
			}
		}
		var rest []string
		for name, msg := range fields {
			if !slices.Contains([]string{"name", "description", "url", "expected_status", "command", "interval_seconds",
				"for_seconds", "timeout_seconds", "method", "severity"}, name) {
				rest = append(rest, sentence(map[string]string{"server_ids": "Servers", "all": "All servers",
					"no_root": "Not as root", "kind": "Kind"}[name]+" "+msg))
			}
		}
		for _, o := range others {
			rest = append(rest, sentence(o.Message))
		}
		msg := fixBelow(n)
		if len(rest) > 0 {
			msg = strings.Join(rest, " ")
			if n > 0 {
				msg += " " + fixBelow(n)
			}
		}
		f.failed = &alert{kind: noticeError, title: title, message: msg}
		s.renderCheckForm(w, r, v, http.StatusUnprocessableEntity, f)
		return
	}
	if status == http.StatusConflict || status == http.StatusNotFound && !hasCode(err, "alert_check_not_found") {
		// The project's server_exec setting, or a server that's gone.
		a, _ := s.failure(r, err)
		a.title = title
		f.failed = &a
		s.renderCheckForm(w, r, v, status, f)
		return
	}
	s.failPage(w, r, v, err)
}

// editCheckFormOf returns the form that changes the check of the path, or
// answers, when the viewer may not change it, or it can't be read, and ok
// is false.
func (s *server) editCheckFormOf(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (checkForm, bool) {
	if !v.perms.canInProject("alerts.checks.manage") {
		s.notAllowed(w, r, v, manageChecksNotAllowed)
		return checkForm{}, false
	}
	c, err := v.api.check(proj.ID, r.PathValue("check_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return checkForm{}, false
	}
	canExec := v.perms.canInProject("servers.exec")
	if c.Kind == checkKindCommand && !canExec {
		s.notAllowed(w, r, v, commandCheckNotAllowed)
		return checkForm{}, false
	}
	f := newCheckForm(proj, c.Kind, &c)
	f.canExec = canExec
	f.loadServers(v)
	return f, true
}

// editCheck serves GET /projects/{id}/alerts/checks/{check_id}/edit: the
// form of the check, with its values, whose kind can't change.
func (s *server) editCheck(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if f, ok := s.editCheckFormOf(w, r, v, proj); ok {
		s.renderCheckForm(w, r, v, http.StatusOK, f)
	}
}

// updateCheck serves POST /projects/{id}/alerts/checks/{check_id}/edit: it
// changes what the form changed, after which the check runs at once, and
// goes to the list, or shows the form again with what the API refused.
func (s *server) updateCheck(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	f, ok := s.editCheckFormOf(w, r, v, proj)
	if !ok {
		return
	}
	f.fill(form)
	body, ok := f.body()
	if !ok {
		f.failed = &alert{kind: noticeError, title: "Check not changed.", message: fixBelow(1)}
		s.renderCheckForm(w, r, v, http.StatusUnprocessableEntity, f)
		return
	}
	if len(body) == 0 {
		s.setFlash(w, alert{kind: noticeInfo, title: "Nothing changed.", message: "The form had the check's values."})
		http.Redirect(w, r, proj.checkAnchorPath(f.check.ID), http.StatusSeeOther)
		return
	}
	c, err := v.api.updateCheck(proj.ID, f.check.ID, body)
	if err != nil {
		s.checkFailed(w, r, v, err, "Check not changed.", f)
		return
	}
	s.setFlash(w, alert{kind: noticeSuccess, title: "Check " + c.Name + " changed.",
		message: "It runs now with its changes: its result shows here in a moment."})
	http.Redirect(w, r, proj.checkAnchorPath(c.ID), http.StatusSeeOther)
}

// runCheckNow serves POST /projects/{id}/alerts/checks/{check_id}/run: it
// makes the check run now, and goes back to the list.
func (s *server) runCheckNow(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	id := r.PathValue("check_id")
	c, err := v.api.runCheck(proj.ID, id)
	if err != nil {
		a, _ := s.failure(r, err)
		a.title = "The check didn't run."
		s.setFlash(w, a)
	} else {
		s.setFlash(w, alert{kind: noticeSuccess, title: "Check " + c.Name + " runs now.",
			message: "Reload the page in a moment to see how it went."})
	}
	http.Redirect(w, r, proj.checkAnchorPath(id), http.StatusSeeOther)
}

// deleteCheckForm serves GET /projects/{id}/alerts/checks/{check_id}/delete:
// what the check is, and Delete check, which asks first.
func (s *server) deleteCheckForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("alerts.checks.manage") {
		s.notAllowed(w, r, v, manageChecksNotAllowed)
		return
	}
	c, err := v.api.check(proj.ID, r.PathValue("check_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	cv := checksView{project: proj, servers: serverNames(v, proj)}
	s.render(w, r, http.StatusOK, deleteCheckPage(s.newPage(r, v, "Delete check "+c.Name), cv, c))
}

// deleteCheck serves POST /projects/{id}/alerts/checks/{check_id}/delete:
// it deletes the check, which resolves its alert, and goes to the list.
func (s *server) deleteCheck(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if err := v.api.deleteCheck(proj.ID, r.PathValue("check_id")); err != nil {
		if refused(err) {
			s.failPage(w, r, v, err)
			return
		}
		a, _ := s.failure(r, err)
		a.title = "Check not deleted."
		s.setFlash(w, a)
	} else {
		s.setFlash(w, alert{kind: noticeSuccess, title: "Check deleted.", message: "Its alert, if it had one, resolved."})
	}
	http.Redirect(w, r, proj.checksPath(), http.StatusSeeOther)
}
