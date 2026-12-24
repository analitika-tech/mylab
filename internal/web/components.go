package web

import (
	"strconv"
	"time"
)

// timeLayout is how pages show a time (docs/GUIDE.md): in UTC, to the
// minute.
const timeLayout = "2006-01-02 15:04"

// formatTime returns t as pages show it: 2026-12-11 14:02, in UTC.
func formatTime(t time.Time) string {
	return t.UTC().Format(timeLayout)
}

// fullTime returns t to the second, in UTC, as a relative time's title
// shows it: 2026-12-11 14:02:09 UTC.
func fullTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05") + " UTC"
}

// htmxConfig is htmx's configuration, which a live page's htmx-config meta
// element holds: no eval, which the Content-Security-Policy refuses too, so
// no hx-on and no expressions; requests to the master only; no scripts in
// what it swaps in; no styles of its own; and no history, so nothing of a
// page goes into the browser's storage.
const htmxConfig = `{"allowEval":false,"selfRequestsOnly":true,"allowScriptTags":false,` +
	`"includeIndicatorStyles":false,"historyEnabled":false,"historyCacheSize":0}`

// noticeKind is the kind of an inline notification (docs/GUIDE.md), which
// sets its color, its icon and its role.
type noticeKind struct {
	// name names the kind in a flash's cookie.
	name string
	// class is the notice's component class in app.css, and iconClass
	// colors its icon.
	class, iconClass string
	icon             iconName
	// role is alert for errors and warnings, which screen readers announce
	// at once, and status for the others, which they announce when idle.
	role string
}

// The kinds of inline notifications.
var (
	noticeError   = noticeKind{name: "error", class: "notice-error", iconClass: "text-danger", icon: iconErrorFilled, role: "alert"}
	noticeWarning = noticeKind{name: "warning", class: "notice-warning", iconClass: "text-warning", icon: iconWarningAltFilled, role: "alert"}
	noticeSuccess = noticeKind{name: "success", class: "notice-success", iconClass: "text-success", icon: iconCheckmarkFilled, role: "status"}
	noticeInfo    = noticeKind{name: "info", class: "notice-info", iconClass: "text-info", icon: iconInformationFilled, role: "status"}
)

// noticeKinds are the kinds of notices, by name.
var noticeKinds = map[string]noticeKind{
	noticeError.name:   noticeError,
	noticeWarning.name: noticeWarning,
	noticeSuccess.name: noticeSuccess,
	noticeInfo.name:    noticeInfo,
}

// formField is a text field of a form (docs/GUIDE.md): an input, or a
// textarea, with its label above it, and its hint or its error below it.
type formField struct {
	// id is the input's id, and name its name in the form.
	id, name string
	label    string
	// kind is the input's type: text, email or password. A textarea has
	// none.
	kind  string
	value string
	// autocomplete tells browsers and password managers what the field
	// holds, such as "username" or "current-password".
	autocomplete string
	// hint is the helper text, which the error replaces when there's one.
	hint string
	// err says what's wrong with the value, as a sentence, or is "".
	err string
	// required makes the browser refuse to post the form while the field
	// is empty.
	required bool
	// rows is how many lines tall a textarea is: 4 when it's 0.
	rows int
	// code is a textarea's for code, such as a private key: its text is
	// monospace, and browsers don't check its spelling.
	code bool
	// verbatim is an input's for a value that machines read as it's
	// typed, such as a host name or a user name: browsers neither
	// capitalize it nor check its spelling, as phones' keyboards would.
	verbatim bool
	// inputMode is the keyboard that an input's value needs on a phone,
	// such as "numeric" for a port, or "" for the input type's.
	inputMode string
	// readonly is a textarea's whose text can't change, such as the
	// content that a run executed: it's shown, selected and copied.
	readonly bool
	// list is the id of the datalist whose options an input suggests as
	// it's typed, such as a job's time zones (UI-52), or "".
	list string
}

// hintID and errID are the ids of the field's hint and error, which its
// input's aria-describedby names.
func (f formField) hintID() string { return f.id + "-hint" }
func (f formField) errID() string  { return f.id + "-error" }

// textRows returns the rows attribute of the field's textarea.
func (f formField) textRows() string {
	if f.rows <= 0 {
		return "4"
	}
	return strconv.Itoa(f.rows)
}

// describedBy returns the id of what describes the field: its error, or
// else its hint, or "" for neither.
func (f formField) describedBy() string {
	switch {
	case f.err != "":
		return f.errID()
	case f.hint != "":
		return f.hintID()
	}
	return ""
}

// checkField is a checkbox of a form (docs/GUIDE.md), whose label the
// checkbox component's children are, with its hint below it.
type checkField struct {
	// id is the input's id, and name and value what the form posts when
	// it's checked.
	id, name, value string
	checked         bool
	// disabled is a checkbox that can't change, such as Run as root where
	// a project's settings rule it out: the form doesn't post it.
	disabled bool
	// hint is the helper text, or "".
	hint string
}

// hintID is the id of the checkbox's hint, which its input's
// aria-describedby names.
func (c checkField) hintID() string { return c.id + "-hint" }

// radioField is a group of radio buttons of a form (docs/GUIDE.md), for
// one of a few choices that each need a line to say what they mean: a
// fieldset, whose legend is its label, with a radio for each choice, the
// one whose value is value checked, and the group's hint, or its error,
// under its legend.
type radioField struct {
	// id is the fieldset's id, which each radio's id starts with, and name
	// what the form posts the checked one's value as.
	id, name, label string
	choices         []radioChoice
	value           string
	// hint is the group's helper text, which the error replaces when
	// there's one, or "".
	hint string
	// err says what's wrong with the choice, as a sentence, or is "".
	err string
}

// radioChoice is a choice of a radio group: the value that the form posts,
// its label, and the line under it that says what it means, or "".
type radioChoice struct {
	value, label, hint string
}

// hintID and errID are the ids of the group's hint and error, which its
// fieldset's aria-describedby names; choiceID is the id of the radio of
// the choice with value, and choiceHintID that of its line.
func (f radioField) hintID() string                   { return f.id + "-hint" }
func (f radioField) errID() string                    { return f.id + "-error" }
func (f radioField) choiceID(value string) string     { return f.id + "-" + value }
func (f radioField) choiceHintID(value string) string { return f.choiceID(value) + "-hint" }

// describedBy returns the id of what describes the group: its error, or
// else its hint, or "" for neither.
func (f radioField) describedBy() string {
	switch {
	case f.err != "":
		return f.errID()
	case f.hint != "":
		return f.hintID()
	}
	return ""
}

// selectField is a select of a form (docs/GUIDE.md): its label, its
// options, in order, with the one whose value is value selected, and its
// hint or its error.
type selectField struct {
	// id is the select's id, and name its name in the form.
	id, name, label string
	options         []selectOption
	value           string
	// hint is the helper text, which the error replaces when there's one,
	// or "".
	hint string
	// err says what's wrong with the choice, as a sentence, or is "".
	err string
}

// selectOption is an option of a select: the value that the form sends,
// and its label.
type selectOption struct {
	value, label string
}

// hintID and errID are the ids of the select's hint and error, which its
// aria-describedby names.
func (f selectField) hintID() string { return f.id + "-hint" }
func (f selectField) errID() string  { return f.id + "-error" }

// describedBy returns the id of what describes the select: its error, or
// else its hint, or "" for neither.
func (f selectField) describedBy() string {
	switch {
	case f.err != "":
		return f.errID()
	case f.hint != "":
		return f.hintID()
	}
	return ""
}

// status is how a state shows (docs/GUIDE.md): an icon in a status color,
// before a label. The icon and the label carry the meaning too, since color
// alone doesn't reach everyone.
type status struct {
	icon iconName
	// class colors the icon.
	class string
}

// The statuses, by what the state is.
var (
	// statusPending is a state that waits or is under way, such as a
	// pending invite: blue, as Carbon's in-progress states are.
	statusPending = status{icon: iconPendingFilled, class: "text-info"}
	// statusSuccess is a state that ended well, or that's as it should
	// be, such as an accepted invite or an active user.
	statusSuccess = status{icon: iconCheckmarkFilled, class: "text-success"}
	// statusWarning is a state that needs attention, such as an expired
	// invite or a disabled user.
	statusWarning = status{icon: iconWarningAltFilled, class: "text-warning"}
	// statusFailed is a state that ended badly, such as a failed run.
	statusFailed = status{icon: iconErrorFilled, class: "text-danger"}
	// statusInactive is a state that nothing will change, such as a
	// revoked invite or a removed user.
	statusInactive = status{icon: iconSubtractAlt, class: "text-muted"}
)
