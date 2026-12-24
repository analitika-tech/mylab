package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The fake's notes (NOTE-01, UI-41), as the API answers them: a project's,
// below /projects/{id}/notes, for notes.read and notes.manage; the
// platform's, below /platform-notes, for platform_notes.read and
// platform_notes.manage; and the board, /notes, of every note that the
// caller may read. The fake checks a part of the API's rules: the title,
// the labels' form, the links' URLs, the references, which must name a
// resource of the scope that the fake knows, and the states.

// fakeNote is a note of the fake, of the project with projectID, or of the
// platform for "".
type fakeNote struct {
	id, projectID      string
	title, description string
	labels             []string
	refs               []apiNoteRefKey
	links              []apiNoteLink
	state, comment     string
	doneAt, archivedAt time.Time
	created, updated   time.Time
	// due is its date, or zero (NOTE-02), with its alert, lead times and
	// repeat, and cycles its dones, newest first.
	due    time.Time
	alert  bool
	lead   []string
	repeat string
	cycles []map[string]any
	// suggestDone and suggestArchive are NOTE-03's suggestions, which
	// the tests set; timeline is its timeline's events, newest first,
	// after its creation's.
	suggestDone, suggestArchive bool
	timeline                    []map[string]any
}

var (
	fakeLeadForm   = regexp.MustCompile(`^[0-9]+(d|h|m)$`)
	fakeRepeatForm = regexp.MustCompile(`^([1-9][0-9]*)(mo|d)$`)
)

// linkedNotesLocked returns the notes that reference the resource of the
// type with the ID, of the project with projectID, or of the platform for
// "", which the user with email reads, as its get shows them (NOTE-03):
// not archived ones, open ones first.
func (f *fakeAPI) linkedNotesLocked(email, projectID, refType, refID string) []map[string]any {
	out := []map[string]any{}
	for _, open := range []bool{true, false} {
		for _, n := range f.notes {
			if n.state == noteArchived || (n.state == noteOpen) != open || n.projectID != "" && n.projectID != projectID ||
				!f.canNotesLocked(email, n.projectID, "notes.read") ||
				!slices.ContainsFunc(n.refs, func(r apiNoteRefKey) bool { return r.Type == refType && r.ID == refID }) {
				continue
			}
			j := map[string]any{"id": n.id, "scope": "platform", "title": n.title, "state": n.state, "due_at": nil}
			if n.projectID != "" {
				j["scope"] = "project"
			}
			if !n.due.IsZero() {
				j["due_at"] = n.due
			}
			out = append(out, j)
		}
	}
	return out
}

var fakeNoteLabel = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// fakeVariableID is the ID of the fake's variable named name: a project's
// and the platform's alike.
func fakeVariableID(name string) string { return "var-" + name }

// addNote adds a note of p, or of the platform for nil, and returns it.
func (f *fakeAPI) addNote(p *fakeProject, title string, refs ...apiNoteRefKey) *fakeNote {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addNoteLocked(p, title, refs...)
}

func (f *fakeAPI) addNoteLocked(p *fakeProject, title string, refs ...apiNoteRefKey) *fakeNote {
	f.nextID++
	n := &fakeNote{id: fmt.Sprintf("note-%04d", f.nextID), title: title, refs: refs, state: noteOpen,
		created: fakeCreated, updated: fakeCreated.Add(time.Duration(f.nextID) * time.Minute)}
	if p != nil {
		n.projectID = p.id
	}
	f.notes = append(f.notes, n)
	return n
}

// note returns the fake's note with id, or nil.
func (f *fakeAPI) fakeNoteByID(id string) *fakeNote {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range f.notes {
		if n.id == id {
			return n
		}
	}
	return nil
}

// refName resolves a reference of a note of the project with projectID,
// or of the platform for "", for the user with email: its name, or
// whether it's deleted or hidden.
func (f *fakeAPI) refNameLocked(email, projectID string, r apiNoteRefKey) (name string, deleted, hidden bool) {
	var p *fakeProject
	if projectID != "" {
		p = f.visibleProjectLocked(email, projectID)
	}
	can := func(perm string) bool {
		return p != nil && slices.Contains(f.projectPermissionsLocked(email, p), perm)
	}
	switch r.Type {
	case "variable":
		if !can("variables.read") {
			return "", false, true
		}
		for _, x := range p.variables {
			if fakeVariableID(x.name) == r.ID {
				return x.name, false, false
			}
		}
	case "server":
		if !can("servers.read") {
			return "", false, true
		}
		for _, srv := range p.servers {
			if srv.id == r.ID {
				return srv.name, false, false
			}
		}
	case "platform_variable":
		for _, x := range f.platform.variables {
			if fakeVariableID(x.name) == r.ID {
				return x.name, false, false
			}
		}
	case "user":
		for email := range f.users {
			if fakeUserID(email) == r.ID {
				return email, false, false
			}
		}
	case "project":
		for _, q := range f.projects {
			if q.id == r.ID {
				return q.name, false, false
			}
		}
	}
	return "", true, false
}

// noteDetailLocked returns n as the operations on one note show it, with
// its cycles.
func (f *fakeAPI) noteDetailLocked(email string, n *fakeNote) map[string]any {
	j := f.noteJSONLocked(email, n)
	j["cycles"] = append([]map[string]any{}, n.cycles...)
	return j
}

// json returns n as the API shows it to the user with email.
func (f *fakeAPI) noteJSONLocked(email string, n *fakeNote) map[string]any {
	j := map[string]any{"id": n.id, "scope": "platform", "project_id": nil, "title": n.title, "description": n.description,
		"labels": append([]string{}, n.labels...), "links": append([]apiNoteLink{}, n.links...), "state": n.state,
		"done_at": nil, "done_by": nil, "done_comment": nil, "archived_at": nil, "archived_by": nil,
		"created_at": n.created, "created_by": "u-creator", "updated_at": n.updated, "updated_by": "u-creator",
		// The fake's cursor: newest change first.
		"sort_key": fmt.Sprintf("%020d-%s", n.updated.UnixNano(), n.id)}
	if n.projectID != "" {
		j["scope"], j["project_id"] = "project", n.projectID
	}
	if !n.doneAt.IsZero() {
		j["done_at"], j["done_by"], j["done_comment"] = n.doneAt, "u-creator", n.comment
	}
	if !n.archivedAt.IsZero() {
		j["archived_at"], j["archived_by"] = n.archivedAt, "u-creator"
	}
	j["due_at"], j["alert"], j["lead"], j["repeat"] = nil, n.alert, append([]string{}, n.lead...), nil
	j["suggest_done"], j["suggest_archive"] = n.suggestDone, n.suggestArchive
	if !n.due.IsZero() {
		j["due_at"] = n.due
		// What's due first, then the rest, each newest change first.
		j["due_key"] = fmt.Sprintf("2%020d-%s", int64(1<<62)-n.due.UnixNano(), j["sort_key"])
	} else {
		j["due_key"] = fmt.Sprintf("1%s", j["sort_key"])
	}
	if n.repeat != "" {
		j["repeat"] = n.repeat
	}
	refs := []map[string]any{}
	for _, r := range n.refs {
		name, deleted, hidden := f.refNameLocked(email, n.projectID, r)
		ref := map[string]any{"type": r.Type, "id": r.ID, "name": nil, "project_id": nil, "deleted": deleted, "hidden": hidden}
		if name != "" {
			ref["name"] = name
		}
		refs = append(refs, ref)
	}
	j["refs"] = refs
	return j
}

// canReadNotesLocked reports whether the user with email reads the notes
// of the project with projectID, or of the platform for "".
func (f *fakeAPI) canNotesLocked(email, projectID, perm string) bool {
	if projectID == "" {
		return slices.Contains(f.platformPermissionsLocked(email), "platform_"+perm)
	}
	p := f.visibleProjectLocked(email, projectID)
	return p != nil && slices.Contains(f.projectPermissionsLocked(email, p), perm)
}

// matchesLocked reports whether n matches the list's query q.
func (f *fakeAPI) noteMatches(n *fakeNote, q url.Values) bool {
	state := q.Get("state")
	switch {
	case state == "all" || state == "" && q.Get("q") != "":
	case state == "" && n.state == noteArchived:
		return false
	case state != "" && n.state != state:
		return false
	}
	if l := q.Get("label"); l != "" && !slices.Contains(n.labels, l) {
		return false
	}
	if t := q.Get("ref_type"); t != "" && !slices.ContainsFunc(n.refs, func(r apiNoteRefKey) bool {
		return r.Type == t && (q.Get("ref_id") == "" || r.ID == q.Get("ref_id"))
	}) {
		return false
	}
	if before := q.Get("due_before"); before != "" {
		t, err := time.Parse(time.RFC3339, before)
		if err != nil || n.due.IsZero() || !n.due.Before(t) {
			return false
		}
	}
	if text := strings.ToLower(q.Get("q")); text != "" && !strings.Contains(strings.ToLower(n.title+" "+n.description+" "+
		strings.Join(n.labels, " ")), text) {
		return false
	}
	return true
}

// serveNotesBoard answers GET /notes of the user with email.
func (f *fakeAPI) serveNotesBoard(w http.ResponseWriter, r *http.Request, email string) {
	q := r.URL.Query()
	if l := q.Get("label"); l != "" && !fakeNoteLabel.MatchString(l) {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the filter is invalid",
			fieldProblem{Location: "query.label", Message: "isn't a label"})
		return
	}
	if pid := q.Get("project_id"); pid != "" && !f.canNotesLocked(email, pid, "notes.read") {
		writeProjectNotFound(w)
		return
	}
	items := []map[string]any{}
	for _, n := range f.notes {
		switch {
		case !f.canNotesLocked(email, n.projectID, "notes.read"),
			q.Get("scope") == "platform" && n.projectID != "", q.Get("scope") == "project" && n.projectID == "",
			q.Get("project_id") != "" && n.projectID != q.Get("project_id"), !f.noteMatches(n, q):
			continue
		}
		items = append(items, f.noteJSONLocked(email, n))
	}
	writeNotes(w, r, items)
}

// writeNotes answers a list of notes with a page of items, in the query's
// sort: the newest change first, or what's due first.
func writeNotes(w http.ResponseWriter, r *http.Request, items []map[string]any) {
	key := "sort_key"
	if r.URL.Query().Get("sort") == "due" {
		key = "due_key"
	}
	slices.SortFunc(items, func(a, b map[string]any) int { return strings.Compare(b[key].(string), a[key].(string)) })
	writeOrderedPage(w, r, items, key, true)
}

// serveNotes answers the operations of the notes of the project with
// projectID, or of the platform for "", of the user with email: rest is
// "", a note's ID, or its ID and an action.
func (f *fakeAPI) serveNotes(w http.ResponseWriter, r *http.Request, email, projectID, rest string, body []byte) {
	if projectID != "" && f.visibleProjectLocked(email, projectID) == nil {
		writeProjectNotFound(w)
		return
	}
	need := "notes.manage"
	if r.Method == http.MethodGet {
		need = "notes.read"
	}
	if !f.canNotesLocked(email, projectID, need) {
		if projectID == "" {
			need = "platform_" + need
		}
		writePermissionDenied(w, need)
		return
	}
	id, action, _ := strings.Cut(rest, "/")
	var n *fakeNote
	if id != "" {
		i := slices.IndexFunc(f.notes, func(n *fakeNote) bool { return n.id == id && n.projectID == projectID })
		if i < 0 {
			writeProblem(w, http.StatusNotFound, "note_not_found", "the scope has no note with the ID")
			return
		}
		n = f.notes[i]
	}
	var in map[string]json.RawMessage
	_ = json.Unmarshal(body, &in)
	now := time.Now().UTC()
	switch {
	case id == "" && r.Method == http.MethodGet:
		items := []map[string]any{}
		for _, n := range f.notes {
			if n.projectID == projectID && f.noteMatches(n, r.URL.Query()) {
				items = append(items, f.noteJSONLocked(email, n))
			}
		}
		writeNotes(w, r, items)
	case id == "" && r.Method == http.MethodPost:
		next := &fakeNote{projectID: projectID, state: noteOpen}
		if !f.applyNoteLocked(w, email, next, in) {
			return
		}
		created := f.addNoteLocked(nil, next.title, next.refs...)
		created.projectID, created.description, created.labels, created.links = projectID, next.description, next.labels, next.links
		created.due, created.alert, created.lead, created.repeat = next.due, next.alert, next.lead, next.repeat
		created.created, created.updated = now, now
		writeJSON(w, http.StatusCreated, f.noteDetailLocked(email, created))
	case action == "" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, f.noteDetailLocked(email, n))
	case action == "timeline" && r.Method == http.MethodGet:
		items := append([]map[string]any{}, n.timeline...)
		items = append(items, map[string]any{"id": "ev-" + n.id, "occurred_at": n.created, "action": "note.created",
			"actor":  map[string]any{"type": "user", "id": "u-creator", "email": "creator@lab.test"},
			"target": map[string]any{"type": "note", "id": n.id, "name": n.title}, "details": map[string]any{}})
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": nil})
	case action == "" && r.Method == http.MethodPatch:
		if n.state == noteArchived {
			writeProblem(w, http.StatusConflict, "note_archived", "the note is archived, which makes it read-only")
			return
		}
		next := *n
		if !f.applyNoteLocked(w, email, &next, in) {
			return
		}
		next.updated = now
		*n = next
		writeJSON(w, http.StatusOK, f.noteDetailLocked(email, n))
	case action == "" && r.Method == http.MethodDelete:
		f.notes = slices.DeleteFunc(f.notes, func(x *fakeNote) bool { return x == n })
		w.WriteHeader(http.StatusNoContent)
	case action == "done" && r.Method == http.MethodPost:
		var comment string
		_ = json.Unmarshal(in["comment"], &comment)
		switch {
		case n.state == noteArchived:
			writeProblem(w, http.StatusConflict, "note_archived", "the note is archived, which makes it read-only")
		case n.state == noteDone:
			writeProblem(w, http.StatusConflict, "note_not_open", "the note is done already")
		case utf8.RuneCountInString(comment) > 10000:
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the comment is invalid",
				fieldProblem{Location: "body.comment", Message: "is longer than 10000 characters"})
		default:
			cycle := map[string]any{"due_at": nil, "done_at": now, "done_by": "u-creator", "comment": comment}
			if !n.due.IsZero() {
				cycle["due_at"] = n.due
			}
			n.cycles = append([]map[string]any{cycle}, n.cycles...)
			n.comment, n.doneAt, n.updated = comment, now, now
			if m := fakeRepeatForm.FindStringSubmatch(n.repeat); m != nil && !n.due.IsZero() {
				// A repeating note stays open, with its next date.
				k, _ := strconv.Atoi(m[1])
				if m[2] == "mo" {
					n.due = n.due.AddDate(0, k, 0)
				} else {
					n.due = n.due.AddDate(0, 0, k)
				}
				n.doneAt = time.Time{}
			} else {
				n.state = noteDone
			}
			writeJSON(w, http.StatusOK, f.noteDetailLocked(email, n))
		}
	case action == "archive" && r.Method == http.MethodPost:
		if n.state == noteArchived {
			writeProblem(w, http.StatusConflict, "note_archived", "the note is archived already")
			return
		}
		n.state, n.archivedAt, n.updated = noteArchived, now, now
		writeJSON(w, http.StatusOK, f.noteDetailLocked(email, n))
	case action == "reopen" && r.Method == http.MethodPost:
		if n.state == noteOpen {
			writeProblem(w, http.StatusConflict, "note_already_open", "the note is open")
			return
		}
		n.state, n.comment, n.doneAt, n.archivedAt, n.updated = noteOpen, "", time.Time{}, time.Time{}, now
		writeJSON(w, http.StatusOK, f.noteDetailLocked(email, n))
	default:
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
	}
}

// applyNoteLocked sets the fields of in on n, or answers why not and
// returns false. A new reference must name a resource of the scope that
// the user with email reads.
func (f *fakeAPI) applyNoteLocked(w http.ResponseWriter, email string, n *fakeNote, in map[string]json.RawMessage) bool {
	had := slices.Clone(n.refs)
	for k, raw := range in {
		var err error
		switch k {
		case "title":
			err = json.Unmarshal(raw, &n.title)
		case "description":
			err = json.Unmarshal(raw, &n.description)
		case "labels":
			n.labels = nil
			err = json.Unmarshal(raw, &n.labels)
		case "refs":
			n.refs = nil
			err = json.Unmarshal(raw, &n.refs)
		case "links":
			n.links = nil
			err = json.Unmarshal(raw, &n.links)
		case "due_at":
			var at string
			if err = json.Unmarshal(raw, &at); err == nil {
				n.due = time.Time{}
				if at != "" {
					n.due, err = time.Parse(time.RFC3339, at)
				}
			}
		case "alert":
			err = json.Unmarshal(raw, &n.alert)
		case "lead":
			n.lead = nil
			err = json.Unmarshal(raw, &n.lead)
		case "repeat":
			err = json.Unmarshal(raw, &n.repeat)
		default:
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
				fieldProblem{Location: "body." + k, Message: "isn't a field of a note"})
			return false
		}
		if err != nil {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid",
				fieldProblem{Location: "body." + k, Message: "isn't valid"})
			return false
		}
	}
	var problems []fieldProblem
	switch {
	case strings.TrimSpace(n.title) == "":
		problems = append(problems, fieldProblem{Location: "body.title", Message: "is empty"})
	case utf8.RuneCountInString(n.title) > 200:
		problems = append(problems, fieldProblem{Location: "body.title", Message: "is longer than 200 characters"})
	}
	for i, l := range n.labels {
		if !fakeNoteLabel.MatchString(l) {
			problems = append(problems, fieldProblem{Location: fmt.Sprintf("body.labels[%d]", i),
				Message: "isn't 1 to 63 lower-case letters, digits and hyphens, starting with a letter or a digit"})
		}
	}
	for i, l := range n.links {
		if u, err := url.Parse(l.URL); l.URL != "" && (err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "") {
			problems = append(problems, fieldProblem{Location: fmt.Sprintf("body.links[%d].url", i),
				Message: "isn't an http or https URL of up to 2048 bytes"})
		}
	}
	if n.due.IsZero() {
		if _, ok := in["due_at"]; ok {
			// No date: no alert, no repeat.
			n.alert, n.lead, n.repeat = false, nil, ""
		}
		if n.alert {
			problems = append(problems, fieldProblem{Location: "body.alert", Message: "needs due_at: a note without a date has no alert"})
		}
		if n.repeat != "" {
			problems = append(problems, fieldProblem{Location: "body.repeat", Message: "needs due_at: it repeats a date"})
		}
	}
	for i, l := range n.lead {
		if !fakeLeadForm.MatchString(l) {
			problems = append(problems, fieldProblem{Location: fmt.Sprintf("body.lead[%d]", i), Message: "isn't a lead time, such as 7d"})
		}
	}
	if n.repeat != "" && !fakeRepeatForm.MatchString(n.repeat) {
		problems = append(problems, fieldProblem{Location: "body.repeat", Message: "isn't a repeat in months (mo) or days (d), such as 12mo"})
	}
	switch {
	case !n.alert:
		n.lead = nil
	case len(n.lead) == 0:
		n.lead = []string{"30d", "7d", "1d"}
	}
	if len(problems) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the note is invalid", problems...)
		return false
	}
	for i, r := range n.refs {
		if slices.Contains(had, r) {
			continue
		}
		if _, deleted, hidden := f.refNameLocked(email, n.projectID, r); deleted || hidden {
			problems = append(problems, fieldProblem{Location: fmt.Sprintf("body.refs[%d]", i),
				Message: "names no " + strings.ReplaceAll(r.Type, "_", " ") + " of the note's scope that you may read"})
		}
	}
	if len(problems) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "note_ref_not_found",
			"a reference names a resource that doesn't exist in the note's scope, or that you may not read", problems...)
		return false
	}
	return true
}
