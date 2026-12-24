package notes_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/notes"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/users"
)

// env is a world with a project, p, its owner, and its resources.
type env struct {
	t     *testing.T
	w     *testworld.World
	s     *notes.Service
	owner users.User
	p     string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	w := testworld.New(t)
	owner := w.User(t)
	return &env{t: t, w: w, s: notes.New(w.DB, w.RBAC, w.Audit), owner: owner, p: w.Project(t, owner)}
}

func (e *env) write(fn func(ctx context.Context, q *queries.Queries) error) {
	e.t.Helper()
	if err := e.w.DB.WriteTx(e.t.Context(), fn); err != nil {
		e.t.Fatal(err)
	}
}

// exec changes the database by hand, as no service does.
func (e *env) exec(query string, args ...any) {
	e.t.Helper()
	db, err := sql.Open("sqlite", "file:"+e.w.DB.Path()+"?_pragma=foreign_keys(1)")
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(e.t.Context(), query, args...); err != nil {
		e.t.Fatal(err)
	}
}

// server adds a server, with an SSH key of its own, to the project.
func (e *env) server(projectID, name string) string {
	e.t.Helper()
	key, id, now := ids.New(), ids.New(), time.Now().UnixMilli()
	e.write(func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreateSSHKey(ctx, queries.CreateSSHKeyParams{
			ID: key, ProjectID: projectID, Name: "k-" + name, KeyType: "ssh-ed25519", PublicKey: "AAAA", Fingerprint: "SHA256:k",
			PrivateKey: []byte("not sealed"), CreatedAt: now, CreatedBy: e.owner.ID, UpdatedAt: now, UpdatedBy: e.owner.ID,
		})
		if err != nil {
			return err
		}
		_, err = q.CreateServer(ctx, queries.CreateServerParams{
			ID: id, ProjectID: projectID, Name: name, Address: "192.0.2.1", Port: 22, SSHUser: "root", SSHKeyID: key,
			ClusterRole: "manager", HostKeyType: "ssh-ed25519", HostKey: "AAAA" + name, HostKeyFingerprint: "SHA256:" + name,
			CreatedAt: now, CreatedBy: e.owner.ID, UpdatedAt: now, UpdatedBy: e.owner.ID,
		})
		return err
	})
	return id
}

// variable adds a variable to the project.
func (e *env) variable(projectID, name string) string {
	e.t.Helper()
	id, now := ids.New(), time.Now().UnixMilli()
	e.write(func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreateVariable(ctx, queries.CreateVariableParams{
			ID: id, ProjectID: projectID, Name: name, Value: []byte("not sealed"),
			CreatedAt: now, CreatedBy: e.owner.ID, UpdatedAt: now, UpdatedBy: e.owner.ID,
		})
		return err
	})
	return id
}

func code(err error) string {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e.Code
	}
	return ""
}

func refByType(n notes.Note, t string) notes.Ref {
	i := slices.IndexFunc(n.Refs, func(r notes.Ref) bool { return r.Type == t })
	if i < 0 {
		return notes.Ref{}
	}
	return n.Refs[i]
}

func titles(list []notes.Note) []string {
	out := make([]string, len(list))
	for i, n := range list {
		out[i] = n.Title
	}
	return out
}

// A project's note references its resources by type and ID: their names
// follow a rename, a deletion shows, and a reader who may not read a type
// sees the reference's type alone (NOTE-01).
func TestProjectNotes(t *testing.T) {
	e := newEnv(t)
	operator, viewer, other := e.w.User(t), e.w.User(t), e.w.User(t)
	e.w.Bind(t, e.p, operator, rbac.OperatorRole)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	notesOnly := e.w.Role(t, rbac.ScopeProject, rbac.ProjectRead, rbac.NotesRead, rbac.NotesManage)
	e.w.Bind(t, e.p, other, notesOnly.Name)
	vm1 := e.server(e.p, "vm-1")
	token := e.variable(e.p, "BACKUP_S3_KEY")
	elsewhere := e.w.Project(t, e.owner)
	foreign := e.server(elsewhere, "vm-9")
	asOperator := testworld.As(t.Context(), operator)

	n, err := e.s.Create(asOperator, e.p, notes.NewNote{
		Title: "Rotate the backup key", Description: "The token expires on 2027-12-09.\n\n1. Rotate it in the storage.",
		Labels: []string{"secret-rotation", "secret-rotation", "backup"},
		Refs:   []notes.RefKey{{Type: notes.RefVariable, ID: token}, {Type: notes.RefServer, ID: vm1}},
		Links:  []notes.Link{{URL: "https://storage.example.com/settings", Title: " Storage "}, {Title: "/etc/backup/s3-key"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if n.State != notes.Open || n.ProjectID != e.p || !slices.Equal(n.Labels, []string{"secret-rotation", "backup"}) {
		t.Errorf("the note is %+v", n)
	}
	if r := refByType(n, notes.RefVariable); r.Name != "BACKUP_S3_KEY" || r.Deleted || r.Hidden {
		t.Errorf("the variable's reference is %+v", r)
	}
	if r := refByType(n, notes.RefServer); r.Name != "vm-1" {
		t.Errorf("the server's reference is %+v", r)
	}
	if n.Links[0].Title != "Storage" || n.Links[1].URL != "" {
		t.Errorf("the links are %+v", n.Links)
	}
	entries, err := e.w.Audit.List(t.Context(), audit.Filter{TargetType: notes.TargetType, TargetID: n.ID}, "", 10)
	if err != nil || len(entries) != 1 || entries[0].Action != audit.NoteCreated || entries[0].ProjectID != e.p ||
		!strings.Contains(string(entries[0].Details), "expires on 2027-12-09") {
		t.Errorf("the events are %+v, %v", entries, err)
	}

	// Found by its reference, and by a word of its description.
	for _, f := range []notes.Filter{
		{RefType: notes.RefVariable, RefID: token}, {RefType: notes.RefServer}, {Q: "EXPIRES"}, {Label: "backup"},
	} {
		list, err := e.s.List(asOperator, e.p, f, notes.Cursor{}, 10)
		if err != nil || len(list) != 1 || list[0].ID != n.ID {
			t.Errorf("the list of %+v is %v, %v", f, titles(list), err)
		}
	}
	if list, err := e.s.List(asOperator, e.p, notes.Filter{Label: "certificate"}, notes.Cursor{}, 10); err != nil || len(list) != 0 {
		t.Errorf("the list of another label is %v, %v", titles(list), err)
	}

	// A rename changes the name; a deletion shows.
	e.exec(`UPDATE servers SET name = 'vm-1-renamed' WHERE id = ?`, vm1)
	e.exec(`DELETE FROM variables WHERE id = ?`, token)
	got, err := e.s.Get(testworld.As(t.Context(), viewer), e.p, n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r := refByType(got, notes.RefServer); r.Name != "vm-1-renamed" {
		t.Errorf("the renamed server's reference is %+v", r)
	}
	if r := refByType(got, notes.RefVariable); !r.Deleted || r.Name != "" {
		t.Errorf("the deleted variable's reference is %+v", r)
	}

	// A reader who may not read servers sees the type alone, and keeps the
	// reference when they change the note.
	asOther := testworld.As(t.Context(), other)
	got, err = e.s.Get(asOther, e.p, n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r := refByType(got, notes.RefServer); !r.Hidden || r.Name != "" || r.Deleted {
		t.Errorf("the hidden server's reference is %+v", r)
	}
	keys := []notes.RefKey{{Type: notes.RefServer, ID: vm1}}
	if got, err = e.s.Update(asOther, e.p, n.ID, notes.Update{Refs: &keys}); err != nil || len(got.Refs) != 1 {
		t.Errorf("keeping a hidden reference: %+v, %v", got.Refs, err)
	}
	// But they can't add one.
	vm2 := e.server(e.p, "vm-2")
	keys = append(keys, notes.RefKey{Type: notes.RefServer, ID: vm2})
	if _, err = e.s.Update(asOther, e.p, n.ID, notes.Update{Refs: &keys}); code(err) != notes.CodeRefNotFound {
		t.Errorf("adding a server that they may not read: %v", err)
	}

	// A viewer reads, and can't write.
	if _, err := e.s.Create(testworld.As(t.Context(), viewer), e.p, notes.NewNote{Title: "x"}); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a viewer's note: %v", err)
	}
	// References outside the scope, or of a type that it doesn't take.
	for _, c := range []struct {
		refs []notes.RefKey
		code string
	}{
		{[]notes.RefKey{{Type: notes.RefServer, ID: foreign}}, notes.CodeRefNotFound},
		{[]notes.RefKey{{Type: notes.RefServer, ID: ids.New()}}, notes.CodeRefNotFound},
		{[]notes.RefKey{{Type: notes.RefUser, ID: operator.ID}}, "validation_failed"},
		{[]notes.RefKey{{Type: "cluster", ID: ids.New()}}, "validation_failed"},
		{[]notes.RefKey{{Type: notes.RefServer, ID: vm2}, {Type: notes.RefServer, ID: vm2}}, "validation_failed"},
	} {
		if _, err := e.s.Create(asOperator, e.p, notes.NewNote{Title: "x", Refs: c.refs}); code(err) != c.code {
			t.Errorf("a note with %+v: %v, want %s", c.refs, err, c.code)
		}
	}
	for _, nn := range []notes.NewNote{
		{Title: " "}, {Title: strings.Repeat("x", 201)}, {Title: "x", Labels: []string{"Secret"}},
		{Title: "x", Links: []notes.Link{{URL: "ftp://example.com"}}}, {Title: "x", Links: []notes.Link{{}}},
		{Title: "x", Description: strings.Repeat("x", notes.MaxDescription+1)},
	} {
		if _, err := e.s.Create(asOperator, e.p, nn); code(err) != "validation_failed" {
			t.Errorf("a note of %.40q: %v", nn.Title, err)
		}
	}
	if _, err := e.s.Get(asOperator, elsewhere, n.ID); code(err) != "project_not_found" {
		t.Errorf("the note in a project that the operator doesn't see: %v", err)
	}
	if _, err := e.s.Get(testworld.As(t.Context(), e.owner), elsewhere, n.ID); code(err) != "note_not_found" {
		t.Errorf("the note in another project: %v", err)
	}
}

// Done, archive and reopen, and archived notes in the lists.
func TestNoteStates(t *testing.T) {
	e := newEnv(t)
	ctx := testworld.As(t.Context(), e.owner)
	n, err := e.s.Create(ctx, e.p, notes.NewNote{Title: "Renew the certificate", Description: "Let's Encrypt"})
	if err != nil {
		t.Fatal(err)
	}
	n, err = e.s.MarkDone(ctx, e.p, n.ID, "Renewed with certbot")
	if err != nil || n.State != notes.Done || n.DoneComment != "Renewed with certbot" || n.DoneBy != e.owner.ID || n.DoneAt.IsZero() {
		t.Fatalf("the done note is %+v, %v", n, err)
	}
	if _, err := e.s.MarkDone(ctx, e.p, n.ID, ""); code(err) != "note_not_open" {
		t.Errorf("done twice: %v", err)
	}
	if n, err = e.s.Archive(ctx, e.p, n.ID); err != nil || n.State != notes.Archived || n.DoneComment == "" {
		t.Fatalf("the archived note is %+v, %v", n, err)
	}
	for _, f := range []struct {
		filter notes.Filter
		listed bool
	}{
		{notes.Filter{}, false}, {notes.Filter{State: "done"}, false}, {notes.Filter{State: "archived"}, true},
		{notes.Filter{State: "all"}, true}, {notes.Filter{Q: "encrypt"}, true}, {notes.Filter{Q: "encrypt", State: "open"}, false},
	} {
		list, err := e.s.List(ctx, e.p, f.filter, notes.Cursor{}, 10)
		if err != nil || (len(list) == 1) != f.listed {
			t.Errorf("the list of %+v is %v, %v", f.filter, titles(list), err)
		}
	}
	title := "Changed"
	for what, err := range map[string]error{
		"an update":     func() error { _, err := e.s.Update(ctx, e.p, n.ID, notes.Update{Title: &title}); return err }(),
		"done":          func() error { _, err := e.s.MarkDone(ctx, e.p, n.ID, ""); return err }(),
		"archive again": func() error { _, err := e.s.Archive(ctx, e.p, n.ID); return err }(),
	} {
		if code(err) != "note_archived" {
			t.Errorf("%s of an archived note: %v", what, err)
		}
	}
	if n, err = e.s.Reopen(ctx, e.p, n.ID); err != nil || n.State != notes.Open || !n.DoneAt.IsZero() || !n.ArchivedAt.IsZero() {
		t.Fatalf("the reopened note is %+v, %v", n, err)
	}
	if _, err := e.s.Reopen(ctx, e.p, n.ID); code(err) != "note_already_open" {
		t.Errorf("reopening an open note: %v", err)
	}
	// An update that changes nothing writes nothing.
	same := n.Title
	if u, err := e.s.Update(ctx, e.p, n.ID, notes.Update{Title: &same}); err != nil || !u.UpdatedAt.Equal(n.UpdatedAt) {
		t.Errorf("an update that changes nothing: %+v, %v", u, err)
	}
	description := "Let's Encrypt, with certbot"
	if _, err := e.s.Update(ctx, e.p, n.ID, notes.Update{Title: &title, Description: &description}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.Delete(ctx, e.p, n.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Get(ctx, e.p, n.ID); code(err) != "note_not_found" {
		t.Errorf("a deleted note: %v", err)
	}
	entries, err := e.w.Audit.List(t.Context(), audit.Filter{TargetType: notes.TargetType, TargetID: n.ID}, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, en := range entries {
		actions = append(actions, string(en.Action))
	}
	want := []string{"note.deleted", "note.updated", "note.reopened", "note.archived", "note.done", "note.created"}
	if !slices.Equal(actions, want) {
		t.Errorf("the events are %v, want %v", actions, want)
	}
	var updated map[string]any
	if err := json.Unmarshal(entries[1].Details, &updated); err != nil || updated["description"] != description ||
		updated["old_title"] != "Renew the certificate" {
		t.Errorf("note.updated's details are %s", entries[1].Details)
	}
}

// The platform's notes are the admins', and reference the platform's
// resources, and any project's workers.
func TestPlatformNotes(t *testing.T) {
	e := newEnv(t)
	admin := e.w.User(t, rbac.AdminRole)
	asAdmin := testworld.As(t.Context(), admin)
	gone := e.w.Project(t, e.owner)
	server := e.server(e.p, "vm-1")
	worker, platformVar, now := ids.New(), ids.New(), time.Now().UnixMilli()
	e.write(func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreateWorker(ctx, queries.CreateWorkerParams{
			ID: worker, ProjectID: e.p, CredentialHash: strings.Repeat("a", 64), ServerID: &server, Hostname: "vm", OS: "linux",
			Arch: "arm64", WorkerVersion: "1.4.0", RegisteredAt: now,
		})
		if err != nil {
			return err
		}
		_, err = q.CreatePlatformVariable(ctx, queries.CreatePlatformVariableParams{
			ID: platformVar, Name: "BACKUP_S3_KEY", Scope: "every_project", Value: []byte("not sealed"), CreatedAt: now, CreatedBy: admin.ID,
			UpdatedAt: now, UpdatedBy: admin.ID,
		})
		return err
	})
	n, err := e.s.Create(asAdmin, "", notes.NewNote{Title: "Rotate the backup key", Refs: []notes.RefKey{
		{Type: notes.RefPlatformVariable, ID: platformVar}, {Type: notes.RefWorker, ID: worker},
		{Type: notes.RefUser, ID: e.owner.ID}, {Type: notes.RefProject, ID: gone},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if r := refByType(n, notes.RefWorker); r.Name != "vm-1" || r.ProjectID != e.p {
		t.Errorf("the worker's reference is %+v", r)
	}
	if r := refByType(n, notes.RefUser); r.Name != e.owner.Email {
		t.Errorf("the user's reference is %+v", r)
	}
	// A deleted project's notes go with it; a platform note shows it as
	// deleted.
	pn, err := e.s.Create(asAdmin, gone, notes.NewNote{Title: "In the project that goes"})
	if err != nil {
		t.Fatal(err)
	}
	e.exec(`DELETE FROM projects WHERE id = ?`, gone)
	if n, err = e.s.Get(asAdmin, "", n.ID); err != nil || !refByType(n, notes.RefProject).Deleted {
		t.Errorf("the deleted project's reference is %+v, %v", refByType(n, notes.RefProject), err)
	}
	if _, err := e.w.DB.Read().GetNote(t.Context(), pn.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("the deleted project's note: %v", err)
	}
	// A project's note can't take the platform's types.
	if _, err := e.s.Create(asAdmin, "", notes.NewNote{Title: "x", Refs: []notes.RefKey{{Type: notes.RefServer, ID: server}}}); code(err) != "validation_failed" {
		t.Errorf("a platform note of a server: %v", err)
	}
	// Non-admins don't read them.
	asOwner := testworld.As(t.Context(), e.owner)
	if _, err := e.s.List(asOwner, "", notes.Filter{}, notes.Cursor{}, 10); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a project owner's list of the platform's notes: %v", err)
	}
	if _, err := e.s.Get(asOwner, "", n.ID); code(err) != rbac.CodePermissionDenied {
		t.Errorf("a project owner's get of a platform note: %v", err)
	}
	if _, err := e.s.Get(asAdmin, e.p, n.ID); code(err) != "note_not_found" {
		t.Errorf("a platform note in a project: %v", err)
	}
}

// The board lists what each caller may read, newest change first, a page
// at a time.
func TestBoard(t *testing.T) {
	e := newEnv(t)
	admin, viewer := e.w.User(t, rbac.AdminRole), e.w.User(t)
	e.w.Bind(t, e.p, viewer, rbac.ViewerRole)
	other := e.w.Project(t, e.owner)
	asOwner, asAdmin, asViewer := testworld.As(t.Context(), e.owner), testworld.As(t.Context(), admin), testworld.As(t.Context(), viewer)
	for _, c := range []struct{ project, title string }{{e.p, "p1"}, {e.p, "p2"}, {other, "o1"}, {"", "platform"}} {
		ctx := asOwner
		if c.project == "" {
			ctx = asAdmin
		}
		if _, err := e.s.Create(ctx, c.project, notes.NewNote{Title: c.title}); err != nil {
			t.Fatal(err)
		}
	}
	all := func(ctx context.Context, f notes.Filter) ([]string, error) {
		var out []string
		var after notes.Cursor
		for range 10 {
			list, err := e.s.Board(ctx, f, after, 3)
			if err != nil {
				return nil, err
			}
			out = append(out, titles(list[:min(len(list), 2)])...)
			if len(list) <= 2 {
				return out, nil
			}
			after = notes.CursorOf(list[1], f)
		}
		return out, nil
	}
	for _, c := range []struct {
		who  string
		ctx  context.Context
		f    notes.Filter
		want []string
		code string
	}{
		{"the admin", asAdmin, notes.Filter{}, []string{"platform", "o1", "p2", "p1"}, ""},
		{"the admin, the platform's", asAdmin, notes.Filter{Scope: notes.ScopePlatform}, []string{"platform"}, ""},
		{"the admin, the projects'", asAdmin, notes.Filter{Scope: notes.ScopeProject}, []string{"o1", "p2", "p1"}, ""},
		{"the owner", asOwner, notes.Filter{}, []string{"o1", "p2", "p1"}, ""},
		{"the owner, of a project", asOwner, notes.Filter{ProjectID: other}, []string{"o1"}, ""},
		{"the viewer", asViewer, notes.Filter{}, []string{"p2", "p1"}, ""},
		{"the viewer, the platform's", asViewer, notes.Filter{Scope: notes.ScopePlatform}, nil, rbac.CodePermissionDenied},
		{"the viewer, another project", asViewer, notes.Filter{ProjectID: other}, nil, "project_not_found"},
		{"a bad state", asViewer, notes.Filter{State: "closed"}, nil, "validation_failed"},
		{"an ID without its type", asViewer, notes.Filter{RefID: ids.New()}, nil, "validation_failed"},
	} {
		got, err := all(c.ctx, c.f)
		if code(err) != c.code || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, %v; want %v, %s", c.who, got, err, c.want, c.code)
		}
	}
}

// A webhook's rotation moves the notes' references to its new token.
func TestMoveNoteRefs(t *testing.T) {
	e := newEnv(t)
	ctx := testworld.As(t.Context(), e.owner)
	old, now := ids.New(), time.Now().UnixMilli()
	service := "shop_web"
	e.write(func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreateWebhookToken(ctx, queries.CreateWebhookTokenParams{
			ID: old, ProjectID: e.p, ServiceName: &service, TokenHash: strings.Repeat("b", 64), CreatedAt: now, CreatedBy: e.owner.ID,
		})
		return err
	})
	n, err := e.s.Create(ctx, e.p, notes.NewNote{Title: "Rotate the webhook", Refs: []notes.RefKey{{Type: notes.RefWebhook, ID: old}}})
	if err != nil || refByType(n, notes.RefWebhook).Name != "shop_web" {
		t.Fatalf("the note is %+v, %v", n, err)
	}
	rotated := ids.New()
	e.write(func(ctx context.Context, q *queries.Queries) error {
		if _, err := q.DeleteWebhookToken(ctx, queries.DeleteWebhookTokenParams{ProjectID: e.p, ServiceName: &service}); err != nil {
			return err
		}
		_, err := q.CreateWebhookToken(ctx, queries.CreateWebhookTokenParams{
			ID: rotated, ProjectID: e.p, ServiceName: &service, TokenHash: strings.Repeat("c", 64), CreatedAt: now, CreatedBy: e.owner.ID,
		})
		if err != nil {
			return err
		}
		return q.MoveNoteRefs(ctx, queries.MoveNoteRefsParams{RefType: notes.RefWebhook, OldID: old, NewID: rotated})
	})
	n, err = e.s.Get(ctx, e.p, n.ID)
	if r := refByType(n, notes.RefWebhook); err != nil || r.ID != rotated || r.Name != "shop_web" || r.Deleted {
		t.Errorf("the rotated webhook's reference is %+v, %v", r, err)
	}
}
