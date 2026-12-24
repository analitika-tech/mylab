package web

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The note editor (UI-41): a new note's, …/notes/new, and a note's,
// …/notes/{note_id}/edit. It takes the title, the description in Markdown,
// with Preview, which shows it as the note's page will; the labels, the
// scope's as checkboxes, and new ones; the references, each a checkbox,
// which the reference picker adds to: a type, then Find, which lists that
// type's resources of the scope whose names match; and the links, one a
// line. Preview and Find post the form back to itself, and Save saves it.

// maxFoundRefs is how many resources the reference picker lists at most.
const maxFoundRefs = 50

// noteRefChoice is a reference of the editor: a checkbox, checked while
// the note keeps it.
type noteRefChoice struct {
	key, typ, id string
	// name is the resource's name, or "" when it's deleted or hidden, or
	// the picker doesn't know it.
	name string
	// project is the project's name of a platform note's worker or join
	// token, or "".
	project         string
	deleted, hidden bool
	checked         bool
}

// label says what the reference is, for people.
func (c noteRefChoice) label() string {
	name := c.name
	if c.project != "" && name != "" {
		name = c.project + " / " + name
	}
	switch {
	case c.hidden:
		return refTypeLabel(c.typ) + ", which you may not read"
	case c.deleted:
		return refTypeLabel(c.typ) + " " + c.id + ", deleted"
	case name == "":
		return refTypeLabel(c.typ) + " " + c.id
	}
	return refTypeLabel(c.typ) + " " + name
}

// field returns the reference's checkbox, the i-th of its list, prefix.
func (c noteRefChoice) field(prefix string, i int) checkField {
	return checkField{id: prefix + strconv.Itoa(i), name: "ref", value: c.key, checked: c.checked}
}

// noteForm is the editor of a note of a scope: a new one, or the one that
// it changes.
type noteForm struct {
	scope noteScope
	// note is the note that it changes, or nil for a new one.
	note *apiNote
	// title, description, newLabels and links are the fields of text.
	title, description, newLabels, links formField
	// due, alert, lead and repeat are the note's date (NOTE-02): when it's
	// due, in UTC, whether it raises its alert, the alert's lead times, and
	// how often it repeats.
	due, lead, repeat formField
	alert             checkField
	// labels are the scope's labels and the note's, each a checkbox.
	labels []checkField
	// refs are the references: the note's, or those that the address
	// named, and those that the form added, each a checkbox; refsErr says
	// what the API refused of them.
	refs    []noteRefChoice
	refsErr string
	// refType and refQuery are the picker's type and search; found are
	// the resources that Find listed, while finding, foundMore how many
	// more matched, and findFailed why they couldn't be listed.
	refType    selectField
	refQuery   formField
	found      []noteRefChoice
	finding    bool
	foundMore  int
	findFailed string
	// previewed says that Preview posted the form, and previewHTML is the
	// description, rendered.
	previewed   bool
	previewHTML string
	failed      *alert
	// sentLabels, sentRefs and sentLinkLines are what Save sent, which
	// the API's errors name by their index: the labels, the references,
	// and the line of each link.
	sentLabels    []string
	sentRefs      []apiNoteRefKey
	sentLinkLines []int
}

// newNoteForm returns the editor of the scope's note n, with its values,
// or of a new note for nil, for the viewer v.
func newNoteForm(v *viewer, sc noteScope, n *apiNote) noteForm {
	f := noteForm{scope: sc, note: n}
	f.title = formField{id: "note-title", name: "title", label: "Title", kind: "text", required: true,
		hint: "Up to 200 characters, such as Rotate the backup key."}
	f.description = formField{id: "note-description", name: "description", label: "Description (optional)", rows: 14, code: true,
		hint: "Markdown, as the docs are written: what it is, why, and the steps. Up to 64 KiB. Preview shows it as the note's page will."}
	f.newLabels = formField{id: "note-new-labels", name: "new_labels", label: "New labels", kind: "text", verbatim: true,
		hint: "Optional. Lower-case letters, digits and hyphens, separated by spaces or commas, such as secret-rotation: up to 20 labels in all."}
	f.links = formField{id: "note-links", name: "links", label: "Links (optional)", rows: 3, verbatim: true,
		hint: "One a line: a URL, then its title after a space, such as https://storage.example.com/access-keys The storage's access keys; or text alone, such as a file that a script reads. Up to 20."}
	f.due = formField{id: "note-due", name: "due_at", label: "Date (UTC)", kind: "text", verbatim: true,
		hint: "Optional: when it's due, a day, such as 2027-12-09, or a day and a time, 2027-12-09 17:59, in UTC. Empty for none."}
	f.alert = checkField{id: "note-alert", name: "alert", value: "1",
		hint: "The alert reminder_due fires at the first lead time before the date, changes at each further one, and turns critical once the date has passed, until the note is done. It needs a date."}
	f.lead = formField{id: "note-lead", name: "lead", label: "Lead times", kind: "text", verbatim: true,
		hint: "With the alert: up to 5, in days (d), hours (h) or minutes (m), separated by commas, such as 30d, 7d, 1d, which empty means."}
	f.repeat = formField{id: "note-repeat", name: "repeat", label: "Repeat", kind: "text", verbatim: true,
		hint: "Optional, with a date: months (mo) or days (d), such as 12mo or 90d. Marking the note done keeps it open, and moves the date on, counted from the date."}
	f.refQuery = formField{id: "note-ref-q", name: "ref_q", label: "Name", kind: "search", verbatim: true,
		hint: "Optional: a part of the name. Find lists the matching resources of the type."}
	f.refType = selectField{id: "note-ref-type", name: "ref_type", label: "Type"}
	for _, t := range sc.refTypes(v.perms) {
		f.refType.options = append(f.refType.options, selectOption{value: t.name, label: t.label})
	}
	if len(f.refType.options) > 0 {
		f.refType.value = f.refType.options[0].value
	}
	if n == nil {
		return f
	}
	f.title.value, f.description.value = n.Title, n.Description
	f.due.value, f.alert.checked = dueFieldValue(n.DueAt), n.Alert
	f.lead.value, f.repeat.value = strings.Join(n.Lead, ", "), str(n.Repeat)
	lines := make([]string, len(n.Links))
	for i, l := range n.Links {
		lines[i] = strings.TrimSpace(l.URL + " " + l.Title)
	}
	f.links.value = strings.Join(lines, "\n")
	for _, r := range n.Refs {
		f.refs = append(f.refs, noteRefChoice{key: r.key(), typ: r.Type, id: r.ID, name: r.name(), deleted: r.Deleted,
			hidden: r.Hidden, checked: true})
	}
	return f
}

// action is the path that the form posts to.
func (f noteForm) action() string {
	if f.note != nil {
		return f.scope.notePath(f.note.ID) + "/edit"
	}
	return f.scope.newPath()
}

// back is the page that Cancel goes to.
func (f noteForm) back() string {
	if f.note != nil {
		return f.scope.notePath(f.note.ID)
	}
	return f.scope.path()
}

// pageTitle is the editor's page's title.
func (f noteForm) pageTitle() string {
	if f.note != nil {
		return "Edit note"
	}
	if f.scope.isPlatform() {
		return "New platform note"
	}
	return "New note"
}

// setLabels sets the label checkboxes: the scope's labels and the note's,
// with those of checked checked.
func (f *noteForm) setLabels(scopeLabels, checked []string) {
	all := slices.Clone(scopeLabels)
	all = append(all, checked...)
	slices.Sort(all)
	f.labels = nil
	for _, l := range slices.Compact(all) {
		f.labels = append(f.labels, checkField{id: "note-label-" + l, name: "label", value: l, checked: slices.Contains(checked, l)})
	}
}

// scopeLabels returns the labels of the scope's notes, archived ones too,
// or none when they can't be listed: the form has New labels then.
func (s *server) scopeLabels(r *http.Request, v *viewer, sc noteScope) []string {
	notes, err := listAll[apiNote](v.api, sc.apiPath()+"?state=all")
	if err != nil {
		if !isUnauthenticated(err) {
			s.log.Warn("can't list the labels of the notes", "path", r.URL.Path, "error", err.Error())
		}
		return nil
	}
	var out []string
	for _, n := range notes {
		out = append(out, n.Labels...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// addRefs adds the references of the keys to the form's, checked, unless
// it has them, named from the catalog.
func (f *noteForm) addRefs(keys []string, cat *refCatalog) {
	for _, key := range keys {
		k, ok := parseRefKey(key)
		if !ok || slices.ContainsFunc(f.refs, func(c noteRefChoice) bool { return c.key == key }) {
			continue
		}
		c := noteRefChoice{key: key, typ: k.Type, id: k.ID, checked: true}
		if it, ok := cat.find(k.Type, k.ID); ok {
			c.name, c.project = it.name, it.project
		}
		f.refs = append(f.refs, c)
	}
}

// fill sets the form's fields to what the form posted: the references that
// it lists stay, checked as posted, and those that it adds follow.
func (f *noteForm) fill(form url.Values, cat *refCatalog) {
	f.title.value = strings.TrimSpace(form.Get("title"))
	f.description.value = lineFeeds(form.Get("description"))
	f.newLabels.value = strings.TrimSpace(form.Get("new_labels"))
	f.links.value = strings.TrimSpace(lineFeeds(form.Get("links")))
	f.refQuery.value = strings.TrimSpace(form.Get("ref_q"))
	f.due.value, f.alert.checked = strings.TrimSpace(form.Get("due_at")), form.Get("alert") != ""
	f.lead.value, f.repeat.value = strings.TrimSpace(form.Get("lead")), strings.TrimSpace(form.Get("repeat"))
	if t := form.Get("ref_type"); slices.ContainsFunc(f.refType.options, func(o selectOption) bool { return o.value == t }) {
		f.refType.value = t
	}
	posted := form["ref"]
	for i := range f.refs {
		f.refs[i].checked = slices.Contains(posted, f.refs[i].key)
	}
	f.addRefs(posted, cat)
	var checked []string
	for _, l := range form["label"] {
		if l = strings.TrimSpace(l); l != "" {
			checked = append(checked, l)
		}
	}
	scope := make([]string, len(f.labels))
	for i, c := range f.labels {
		scope[i] = c.value
	}
	f.setLabels(scope, checked)
}

// find lists the resources of the picker's type whose names have its
// search, but those that the form references.
func (f *noteForm) find(cat *refCatalog) {
	f.finding = true
	items, err := cat.list(f.refType.value)
	if err != nil {
		f.findFailed = "The " + strings.ToLower(refTypeLabel(f.refType.value)) + "s can't be listed: " + findReason(err)
		return
	}
	q := strings.ToLower(f.refQuery.value)
	f.found = []noteRefChoice{}
	for _, it := range items {
		if slices.ContainsFunc(f.refs, func(c noteRefChoice) bool { return c.key == it.key() }) ||
			!strings.Contains(strings.ToLower(it.label()), q) {
			continue
		}
		if len(f.found) == maxFoundRefs {
			f.foundMore++
			continue
		}
		f.found = append(f.found, noteRefChoice{key: it.key(), typ: it.typ, id: it.id, name: it.name, project: it.project})
	}
}

// findReason says why a list of resources failed, for the picker.
func findReason(err error) string {
	if e, ok := asAPIError(err); ok {
		if e.status == http.StatusForbidden {
			return "you may not read them."
		}
		return sentence(e.detail)
	}
	return "something went wrong."
}

// labelsOf returns the labels that the form posts: the checked ones, in
// the note's order, then the others, then the new ones, each once.
func (f *noteForm) labelsOf() []string {
	var checked []string
	for _, c := range f.labels {
		if c.checked {
			checked = append(checked, c.value)
		}
	}
	var out []string
	if f.note != nil {
		for _, l := range f.note.Labels {
			if slices.Contains(checked, l) {
				out = append(out, l)
			}
		}
	}
	for _, l := range checked {
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	for _, l := range strings.FieldsFunc(f.newLabels.value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

// linksOf returns the links of the form's lines, and the line of each: a
// line that starts with http:// or https:// is a URL, with its title after
// the first space; any other is text.
func (f *noteForm) linksOf() ([]apiNoteLink, []int) {
	links, lines := []apiNoteLink{}, []int{}
	for i, line := range strings.Split(f.links.value, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		l := apiNoteLink{Title: line}
		if strings.HasPrefix(line, "http://") || strings.HasPrefix(line, "https://") {
			u, title, _ := strings.Cut(line, " ")
			l = apiNoteLink{URL: u, Title: strings.TrimSpace(title)}
		}
		links, lines = append(links, l), append(lines, i+1)
	}
	return links, lines
}

// refsOf returns the references that the form keeps, in its order.
func (f *noteForm) refsOf() []apiNoteRefKey {
	out := []apiNoteRefKey{}
	for _, c := range f.refs {
		if c.checked {
			out = append(out, apiNoteRefKey{Type: c.typ, ID: c.id})
		}
	}
	return out
}

// body returns the API's body of the form: a new note's fields, or the
// fields of a change that differ from the note's. ok is false when the
// date isn't one, whose field says so.
func (f *noteForm) body() (map[string]any, bool) {
	labels, refs := f.labelsOf(), f.refsOf()
	links, lines := f.linksOf()
	f.sentLabels, f.sentRefs, f.sentLinkLines = labels, refs, lines
	var due *time.Time
	if f.due.value != "" {
		t, ok := parseFilterTime(f.due.value)
		if !ok {
			f.due.err = "Date isn't one: a day, such as 2027-12-09, or a day and a time, 2027-12-09 17:59, in UTC."
			return nil, false
		}
		t = t.UTC()
		due = &t
	}
	lead := leadsOf(f.lead.value)
	if f.note == nil {
		// A new note's body has its title, and what else it has.
		all := map[string]any{"title": f.title.value, "description": f.description.value, "labels": labels, "refs": refs,
			"links": links, "repeat": f.repeat.value}
		for k, v := range all {
			if k != "title" && (v == "" || emptyList(v)) {
				delete(all, k)
			}
		}
		if due != nil {
			all["due_at"] = due.Format(time.RFC3339)
		}
		if f.alert.checked {
			all["alert"] = true
			if len(lead) > 0 {
				all["lead"] = lead
			}
		}
		return all, true
	}
	n := f.note
	changes := map[string]any{}
	if f.title.value != n.Title {
		changes["title"] = f.title.value
	}
	if f.description.value != n.Description {
		changes["description"] = f.description.value
	}
	if !slices.Equal(labels, n.Labels) {
		changes["labels"] = labels
	}
	had := make([]apiNoteRefKey, len(n.Refs))
	for i, r := range n.Refs {
		had[i] = apiNoteRefKey{Type: r.Type, ID: r.ID}
	}
	if !slices.Equal(refs, had) {
		changes["refs"] = refs
	}
	if !slices.Equal(links, n.Links) && (len(links) > 0 || len(n.Links) > 0) {
		changes["links"] = links
	}
	// The date: removing it removes the alert and the repeat too, which
	// the change then doesn't send.
	switch {
	case due == nil && n.DueAt != nil:
		changes["due_at"] = ""
		return changes, true
	case due != nil && (n.DueAt == nil || !due.Equal(*n.DueAt)):
		changes["due_at"] = due.Format(time.RFC3339)
	}
	if f.alert.checked != n.Alert {
		changes["alert"] = f.alert.checked
	}
	if f.alert.checked && !slices.Equal(lead, n.Lead) && (len(lead) > 0 || !n.Alert) {
		changes["lead"] = lead
	}
	if f.repeat.value != str(n.Repeat) {
		changes["repeat"] = f.repeat.value
	}
	return changes, true
}

// emptyList reports whether v is a list without items.
func emptyList(v any) bool {
	switch l := v.(type) {
	case []string:
		return len(l) == 0
	case []apiNoteRefKey:
		return len(l) == 0
	case []apiNoteLink:
		return len(l) == 0
	}
	return false
}

// indexOf returns the index in a location such as "labels[2].url" after
// prefix, "labels[", and what follows the index, ".url".
func indexOf(loc, prefix string) (int, string, bool) {
	rest, ok := strings.CutPrefix(loc, prefix)
	if !ok {
		return 0, "", false
	}
	num, after, ok := strings.Cut(rest, "]")
	i, err := strconv.Atoi(num)
	if !ok || err != nil {
		return 0, "", false
	}
	return i, after, true
}

// placeErrors puts what the API refused of the form under its fields, and
// returns how many fields have an error, and the errors that aren't a
// field's. It reports false when err isn't a refusal of the form's
// values.
func (f *noteForm) placeErrors(err error) (int, []string, bool) {
	e, ok := asAPIError(err)
	if !ok || e.code != "validation_failed" && e.code != "note_ref_not_found" {
		return 0, nil, false
	}
	var rest []string
	set := func(dst *string, msg string) {
		if *dst == "" {
			*dst = msg
		}
	}
	for _, p := range e.fields {
		loc := strings.TrimPrefix(p.Location, "body.")
		switch {
		case loc == "title":
			set(&f.title.err, fieldError(f.title.label, p.Message))
		case loc == "description":
			set(&f.description.err, fieldError("The description", p.Message))
		case loc == "labels":
			set(&f.newLabels.err, fieldError("The labels", p.Message))
		case strings.HasPrefix(loc, "labels["):
			if i, _, ok := indexOf(loc, "labels["); ok && i < len(f.sentLabels) {
				set(&f.newLabels.err, sentence(fmt.Sprintf("The label %s %s", f.sentLabels[i], p.Message)))
			}
		case loc == "links":
			set(&f.links.err, fieldError("The links", p.Message))
		case strings.HasPrefix(loc, "links["):
			if i, sub, ok := indexOf(loc, "links["); ok && i < len(f.sentLinkLines) {
				what := map[string]string{".url": "its URL ", ".title": "its title "}[sub]
				set(&f.links.err, sentence(fmt.Sprintf("Line %d: %s%s", f.sentLinkLines[i], what, p.Message)))
			}
		case loc == "due_at":
			set(&f.due.err, fieldError("Date", p.Message))
		case loc == "alert":
			set(&f.due.err, fieldError("The alert", dateWords(p.Message)))
		case loc == "lead" || strings.HasPrefix(loc, "lead["):
			set(&f.lead.err, fieldError(f.lead.label, dateWords(p.Message)))
		case loc == "repeat":
			set(&f.repeat.err, fieldError(f.repeat.label, dateWords(p.Message)))
		case loc == "refs":
			set(&f.refsErr, fieldError("The references", p.Message))
		case strings.HasPrefix(loc, "refs["):
			if i, _, ok := indexOf(loc, "refs["); ok && i < len(f.sentRefs) {
				r := f.sentRefs[i]
				label := refTypeLabel(r.Type) + " " + r.ID
				if j := slices.IndexFunc(f.refs, func(c noteRefChoice) bool { return c.key == refKey(r.Type, r.ID) }); j >= 0 {
					label = f.refs[j].label()
				}
				set(&f.refsErr, sentence(label+" "+p.Message))
			}
		default:
			rest = append(rest, sentence(p.Message))
		}
	}
	n := 0
	for _, msg := range []string{f.title.err, f.description.err, f.newLabels.err, f.links.err, f.refsErr, f.due.err,
		f.lead.err, f.repeat.err} {
		if msg != "" {
			n++
		}
	}
	if n == 0 && len(rest) == 0 {
		rest = append(rest, sentence(e.detail))
	}
	return n, rest, true
}

// dateWords returns the API's message about a note's date in the words of
// the form: due_at is its Date, and alert its Raise an alert.
func dateWords(msg string) string {
	return strings.NewReplacer("due_at", "a date", "need alert", "need Raise an alert").Replace(msg)
}

// renderNoteForm renders the editor with status.
func (s *server) renderNoteForm(w http.ResponseWriter, r *http.Request, v *viewer, status int, f noteForm) {
	s.render(w, r, status, noteFormPage(s.newPage(r, v, f.pageTitle()), f))
}

// noteFormOf returns the editor of the path: a new note's, or the note's of
// its note_id, which it reads. It answers, and ok is false, when the viewer
// may not change the scope's notes, the note can't be read, or it's
// archived, which makes it read-only.
func (s *server) noteFormOf(w http.ResponseWriter, r *http.Request, v *viewer, sc noteScope) (noteForm, bool) {
	if !sc.canManage(v.perms) {
		s.notAllowed(w, r, v, sc.manageNotAllowed())
		return noteForm{}, false
	}
	id := r.PathValue("note_id")
	if id == "" {
		return newNoteForm(v, sc, nil), true
	}
	n, err := v.api.note(sc, id)
	if err != nil {
		s.failPage(w, r, v, err)
		return noteForm{}, false
	}
	if n.State == noteArchived {
		s.setFlash(w, alert{kind: noticeWarning, title: "The note is archived.",
			message: "An archived note is read-only: reopen it to change it."})
		http.Redirect(w, r, sc.notePath(n.ID), http.StatusSeeOther) //nolint:gosec // G710: notePath escapes the IDs, so the path stays below the notes on this site.
		return noteForm{}, false
	}
	return newNoteForm(v, sc, &n), true
}

// noteEditor serves GET …/notes/new, with ?ref= type:id for each
// reference that it starts with, as a resource's Add a note has, and GET
// …/notes/{note_id}/edit: the editor, with the note's values.
func (s *server) noteEditor(w http.ResponseWriter, r *http.Request, v *viewer, sc noteScope) {
	f, ok := s.noteFormOf(w, r, v, sc)
	if !ok {
		return
	}
	var checked []string
	if f.note != nil {
		checked = f.note.Labels
	} else {
		f.addRefs(r.URL.Query()["ref"], newRefCatalog(v, sc))
	}
	f.setLabels(s.scopeLabels(r, v, sc), checked)
	s.renderNoteForm(w, r, v, http.StatusOK, f)
}

// noteEditorPost serves POST …/notes/new and …/notes/{note_id}/edit: Find,
// which lists the picker's resources, Preview, which renders the
// description, or Save, which creates the note, or changes what the form
// changed, and goes to its page. What the API refuses shows under its
// field.
func (s *server) noteEditorPost(w http.ResponseWriter, r *http.Request, v *viewer, sc noteScope) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	f, ok := s.noteFormOf(w, r, v, sc)
	if !ok {
		return
	}
	cat := newRefCatalog(v, sc)
	var checked []string
	if f.note != nil {
		checked = f.note.Labels
	}
	f.setLabels(s.scopeLabels(r, v, sc), checked)
	f.fill(form, cat)
	switch {
	case form.Has("find"):
		f.find(cat)
		s.renderNoteForm(w, r, v, http.StatusOK, f)
		return
	case form.Has("preview"):
		html, err := renderNoteText(r.Context(), f.description.value)
		if err != nil {
			s.log.Error("can't render a note's description", "path", r.URL.Path, "error", err.Error())
			http.Error(w, "Internal server error", http.StatusInternalServerError)
			return
		}
		f.previewed, f.previewHTML = true, html
		s.renderNoteForm(w, r, v, http.StatusOK, f)
		return
	}
	title := "Note not created."
	if f.note != nil {
		title = "Note not saved."
	}
	body, ok := f.body()
	if !ok {
		f.failed = &alert{kind: noticeError, title: title, message: fixBelow(1)}
		s.renderNoteForm(w, r, v, http.StatusUnprocessableEntity, f)
		return
	}
	var n apiNote
	var err error
	switch {
	case f.note == nil:
		n, err = v.api.createNote(sc, body)
	case len(body) == 0:
		s.setFlash(w, alert{kind: noticeInfo, title: "Nothing changed.", message: "The form had the note's values."})
		http.Redirect(w, r, sc.notePath(f.note.ID), http.StatusSeeOther) //nolint:gosec // G710: notePath escapes the IDs, so the path stays below the notes on this site.
		return
	default:
		n, err = v.api.updateNote(sc, f.note.ID, body)
	}
	if err != nil {
		if refused(err) || isUnauthenticated(err) {
			s.failPage(w, r, v, err)
			return
		}
		status := statusOf(err)
		if n, rest, ok := f.placeErrors(err); ok {
			msg := strings.Join(rest, " ")
			if n > 0 {
				msg = strings.TrimSpace(msg + " " + fixBelow(n))
			}
			f.failed = &alert{kind: noticeError, title: title, message: msg}
		} else {
			a, st := s.failure(r, err)
			a.title, status = title, st
			passRetryAfter(w, err)
			f.failed = &a
		}
		s.renderNoteForm(w, r, v, status, f)
		return
	}
	done := "Note created."
	if f.note != nil {
		done = "Note saved."
	}
	s.setFlash(w, alert{kind: noticeSuccess, title: done})
	http.Redirect(w, r, sc.notePath(n.ID), http.StatusSeeOther) //nolint:gosec // G710: notePath escapes the IDs, so the path stays below the notes on this site.
}
