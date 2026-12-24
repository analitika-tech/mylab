package web

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The viewer's thresholds of the vitals rules (ALR-05): on Settings →
// Alerts, for every server or a project's, and on a vitals alert's page,
// for its server. A threshold hides the rule's alerts from the viewer alone
// until their value has been above it for its duration.

const thresholdsPath = settingsAlerts + "/thresholds"

// thresholdPath returns the path of the viewer's threshold with the ID.
func thresholdPath(id string) string { return thresholdsPath + "/" + url.PathEscape(id) }

// vitalsRules are the vitals rules, which thresholds are of.
var vitalsRules = []string{"cpu", "memory", "disk"}

// thresholdHint says what a threshold's level may be.
const thresholdHint = "At or above the rule's default (cpu 90, memory 90, disk 85), up to 100, which hides its alerts always."

// forHint says what a threshold's duration is.
const forHint = "How long the value must stay above it, such as 30m or 2h. Empty: the rule's own (cpu 15m, memory 10m, disk 5m)."

// thresholdForm is the form that sets a threshold, on Settings → Alerts or
// on an alert's page, which gives the rule, the project and the target.
type thresholdForm struct {
	rule, above, forText, projectID string
	err                             string
}

// ruleField returns the form's rule.
func (f thresholdForm) ruleField() selectField {
	opts := make([]selectOption, len(vitalsRules))
	for i, r := range vitalsRules {
		opts[i] = selectOption{value: r, label: r}
	}
	return selectField{id: "threshold-rule", name: "rule", label: "Rule", value: cmp.Or(f.rule, "cpu"), options: opts}
}

// aboveField returns the form's level, with the id's suffix, which tells
// the forms of a page apart.
func (f thresholdForm) aboveField(suffix string) formField {
	return formField{id: "threshold-above" + suffix, name: "above", label: "Show above (%)", kind: "text", value: f.above,
		inputMode: "decimal", verbatim: true, required: true, hint: thresholdHint}
}

// forField returns the form's duration.
func (f thresholdForm) forField(suffix string) formField {
	return formField{id: "threshold-for" + suffix, name: "for", label: "For (optional)", kind: "text", value: f.forText,
		verbatim: true, hint: forHint}
}

// projectField returns the form's project, of the projects.
func (f thresholdForm) projectField(projects []apiProject) selectField {
	opts := []selectOption{{value: "", label: "Every project that you may read"}}
	for _, p := range projects {
		opts = append(opts, selectOption{value: p.ID, label: p.Name})
	}
	return selectField{id: "threshold-project", name: "project_id", label: "Project", value: f.projectID, options: opts}
}

// body returns the API's body of the form's level and duration, with its
// rule and project, or why they're invalid.
func (f thresholdForm) body() (map[string]any, string) {
	above, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(f.above), "%")), 64)
	if err != nil {
		return nil, "Give the percent above which the alerts show to you, such as 100."
	}
	body := map[string]any{"rule": f.rule, "above": above}
	if t := strings.TrimSpace(f.forText); t != "" {
		d, err := time.ParseDuration(t)
		if err != nil || d < 0 || d%time.Second != 0 {
			return nil, "Give how long the value must stay above it in whole seconds, such as 30m, 2h or 1h30m."
		}
		body["for_seconds"] = int(d / time.Second)
	}
	if f.projectID != "" {
		body["project_id"] = f.projectID
	}
	return body, ""
}

// percentText returns a percent as people write it, such as 97.5.
func percentText(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// forText says how long a threshold's value must stay above it, such as
// "for 15 min", or "at once".
func forText(seconds int64) string {
	if seconds == 0 {
		return "at once"
	}
	return "for " + durationText(int(seconds))
}

// thresholdText says when a threshold shows its alerts, such as "Above
// 100%, for 15 min".
func thresholdText(t apiThreshold) string {
	return "Above " + percentText(t.Above) + "%, " + forText(t.ForSeconds)
}

// thresholdMatchers says which alerts a threshold applies to, such as "cpu
// on every server" or "disk on server 01a… in Lab".
func (v settingsAlertsView) thresholdMatchers(t apiThreshold) string {
	parts := []string{t.Rule}
	switch {
	case t.TargetID != nil:
		parts = append(parts, "on "+str(t.TargetType)+" "+str(t.TargetID))
	case t.ProjectID == nil:
		parts = append(parts, "on every server")
	}
	if t.ProjectID != nil {
		parts = append(parts, "in "+cmp.Or(v.projects[*t.ProjectID], *t.ProjectID))
	}
	return strings.Join(parts, " ")
}

// sortedThresholds returns the thresholds by rule, then the least specific
// first: every server's, a project's, then a server's.
func sortedThresholds(ts []apiThreshold) []apiThreshold {
	rank := func(t apiThreshold) int {
		switch {
		case t.TargetID != nil:
			return 2
		case t.ProjectID != nil:
			return 1
		}
		return 0
	}
	out := slices.Clone(ts)
	slices.SortStableFunc(out, func(a, b apiThreshold) int {
		return cmp.Or(cmp.Compare(slices.Index(vitalsRules, a.Rule), slices.Index(vitalsRules, b.Rule)),
			cmp.Compare(rank(a), rank(b)))
	})
	return out
}

// thresholdTarget reports whether an alert is one that a threshold may be
// set for on its page: a vitals rule's, about a server or a worker of a
// project.
func thresholdTarget(a apiAlert) bool {
	return slices.Contains(vitalsRules, a.Rule) && a.ProjectID != "" &&
		(a.Target.Type == "server" || a.Target.Type == "worker")
}

// thresholdFields are the words for a threshold's fields, as the API's
// problems name them.
var thresholdFields = map[string]string{"body.above": "The level", "body.for_seconds": "The duration",
	"body.project_id": "The project", "body.target_id": "The target", "body.target_type": "The target", "body.rule": "The rule"}

// thresholdProblem returns what the API said is wrong with a threshold, for
// the form's notice, and whether it's a problem of the request rather than
// a failure: each field's own message, such as that the level is below the
// rule's default.
func (s *server) thresholdProblem(r *http.Request, err error) (string, bool) {
	switch statusOf(err) {
	case http.StatusUnprocessableEntity, http.StatusConflict, http.StatusNotFound:
	default:
		return "", false
	}
	if e, ok := asAPIError(err); ok && e.code == "validation_failed" && len(e.fields) > 0 {
		msgs := make([]string, len(e.fields))
		for i, p := range e.fields {
			msgs[i] = fieldError(cmp.Or(thresholdFields[p.Location], "It"), p.Message)
		}
		return strings.Join(msgs, " "), true
	}
	a, _ := s.failure(r, err)
	return cmp.Or(a.message, a.title), true
}

// addThreshold serves POST /settings/alerts/thresholds: it sets a threshold
// of the viewer's, or shows the form again with why not.
func (s *server) addThreshold(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	f := thresholdForm{rule: form.Get("rule"), above: form.Get("above"), forText: form.Get("for"),
		projectID: form.Get("project_id")}
	body, msg := f.body()
	if msg != "" {
		f.err = msg
		s.renderSettingsAlerts(w, r, v, http.StatusUnprocessableEntity, notificationForm{onFired: true, onResolved: true}, f)
		return
	}
	t, err := v.api.setThreshold(body)
	if err != nil {
		if msg, ok := s.thresholdProblem(r, err); ok {
			f.err = msg
			s.renderSettingsAlerts(w, r, v, statusOf(err), notificationForm{onFired: true, onResolved: true}, f)
			return
		}
		s.failPage(w, r, v, err)
		return
	}
	s.setFlash(w, alert{kind: noticeSuccess, title: "Threshold set.", message: fmt.Sprintf(
		"The %s alerts that it applies to stay hidden from you until their value has been above %s%%, %s. "+
			"Everyone else still sees them.", t.Rule, percentText(t.Above), forText(t.ForSeconds))})
	http.Redirect(w, r, settingsAlerts, http.StatusSeeOther)
}

// deleteThreshold serves POST /settings/alerts/thresholds/{threshold_id}/delete,
// and goes back to the page that the form names.
func (s *server) deleteThreshold(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	next := safeNext(form.Get("next"), settingsAlerts)
	if err := v.api.deleteThreshold(r.PathValue("threshold_id")); err != nil {
		a, _ := s.failure(r, err)
		a.title = "Not deleted."
		s.setFlash(w, a)
	} else {
		s.setFlash(w, alert{kind: noticeSuccess, title: "Threshold deleted.",
			message: "The alerts that it hid come back to you, if they still fire."})
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// errNoThreshold is an alert whose page can't set a threshold.
var errNoThreshold = errors.New("only a cpu, memory or disk alert about a server can have a threshold")

// setAlertThreshold serves POST /alerts/{alert_id}/threshold: it sets the
// viewer's threshold of the alert's rule on its target, and goes back to
// the alert's page.
func (s *server) setAlertThreshold(w http.ResponseWriter, r *http.Request, v *viewer) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	d, err := v.api.alert(alertID(r))
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	if !thresholdTarget(d.apiAlert) {
		s.setFlash(w, alert{kind: noticeError, title: "Not set.", message: errNoThreshold.Error() + "."})
		http.Redirect(w, r, d.path(), http.StatusSeeOther)
		return
	}
	f := thresholdForm{rule: d.Rule, above: form.Get("above"), forText: form.Get("for"), projectID: d.ProjectID}
	body, msg := f.body()
	if msg == "" {
		body["target_type"], body["target_id"] = d.Target.Type, d.Target.ID
		var t apiThreshold
		if t, err = v.api.setThreshold(body); err == nil {
			s.setFlash(w, alert{kind: noticeSuccess, title: "Threshold set.", message: fmt.Sprintf(
				"%s's %s alerts stay hidden from you until their value has been above %s%%, %s. Everyone else "+
					"still sees them.", cmp.Or(d.Target.Name, d.Target.ID), t.Rule, percentText(t.Above),
				forText(t.ForSeconds))})
			http.Redirect(w, r, d.path(), http.StatusSeeOther)
			return
		}
		var ok bool
		if msg, ok = s.thresholdProblem(r, err); !ok {
			a, _ := s.failure(r, err)
			msg = cmp.Or(a.message, a.title)
		}
	}
	s.setFlash(w, alert{kind: noticeError, title: "Not set.", message: msg})
	http.Redirect(w, r, d.path(), http.StatusSeeOther)
}
