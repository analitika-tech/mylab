package sshkeysapi_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/sshkeys/sshkeysapi"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
)

// server is the API with the SSH keys operations, authenticated with
// sessions, and the world of its services. It keeps the bodies of its
// responses, none of which may hold a private key: it checks them when the
// test ends.
type server struct {
	t        *testing.T
	a        *api.API
	w        *testworld.World
	sessions *auth.Service
	keys     *sshkeys.Service
	// bodies are the bodies of the responses.
	bodies [][]byte
	// secrets are the lines of the private keys that the test sent or
	// generated, which no response may hold.
	secrets [][]byte
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	sshkeysapi.RegisterSSHKeys(a, keys)
	s := &server{t: t, a: a, w: w, sessions: sessions, keys: keys}
	t.Cleanup(s.checkBodies)
	return s
}

// signIn returns the token of a new session of the user.
func (s *server) signIn(u users.User) string {
	s.t.Helper()
	var tok string
	err := s.w.DB.WriteTx(s.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		v, _, err := s.sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
		tok = string(v.Reveal())
		return err
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return tok
}

// raw is a request body that send sends as it is, rather than as JSON.
type raw string

// send serves a request with the bearer token, unless it's "", and the
// body, unless it's nil: a raw body as it is, and any other as JSON.
func (s *server) send(method, path, tok string, body any) *httptest.ResponseRecorder {
	s.t.Helper()
	var b []byte
	switch body := body.(type) {
	case nil:
	case raw:
		b = []byte(body)
	default:
		var err error
		if b, err = json.Marshal(body); err != nil {
			s.t.Fatal(err)
		}
	}
	r := httptest.NewRequestWithContext(s.t.Context(), method, path, bytes.NewReader(b))
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	s.a.ServeHTTP(rec, r)
	s.bodies = append(s.bodies, rec.Body.Bytes())
	return rec
}

// private returns in, a private key that the test sends, and keeps its
// lines, which no response may hold. pub is its public key, when in holds
// it, as OpenSSH's format does, and otherwise nil.
func (s *server) private(in []byte, pub ssh.PublicKey) string {
	s.t.Helper()
	var inClear string
	if pub != nil {
		inClear = authorizedKey(pub)
	}
	s.keep(pemLines(in, inClear))
	return string(in)
}

// stored keeps the lines of the stored private key of k, a key of the
// project, which no response may hold.
func (s *server) stored(projectID string, k sshkeysapi.SSHKey) {
	s.t.Helper()
	pk, err := s.keys.PrivateKey(s.t.Context(), projectID, k.ID)
	if err != nil {
		s.t.Fatalf("the private key of %s: %v", k.Name, err)
	}
	defer pk.Wipe()
	s.keep(pemLines(pk.Reveal(), k.PublicKey))
}

// keep keeps the lines of a private key, which no response may hold. A key
// without any would be looked for in vain.
func (s *server) keep(lines [][]byte) {
	s.t.Helper()
	if len(lines) == 0 {
		s.t.Fatal("the private key has no line to look for in the responses")
	}
	s.secrets = append(s.secrets, lines...)
}

// checkBodies fails the test if a response held a private key: the type of
// its PEM block, or one of its lines.
func (s *server) checkBodies() {
	for _, b := range s.bodies {
		if bytes.Contains(b, []byte("PRIVATE KEY")) {
			s.t.Errorf("the response %s holds a private key", b)
		}
		for _, line := range s.secrets {
			if bytes.Contains(b, line) {
				s.t.Errorf("the response %s holds the line %s of a private key", b, line)
			}
		}
	}
}

// pemLines returns copies of the lines of base64 of the PEM blocks in in,
// which hold the key material, but for those that the public key pub holds:
// an OpenSSH private key holds its public key in the clear, and a line may
// fall on it.
func pemLines(in []byte, pub string) [][]byte {
	var lines [][]byte
	for line := range bytes.Lines(in) {
		line = bytes.TrimSpace(line)
		if len(line) >= 16 && !bytes.HasPrefix(line, []byte("-----")) && !strings.Contains(pub, string(line)) {
			lines = append(lines, bytes.Clone(line))
		}
	}
	return lines
}

// decode decodes the JSON body of a response with the status into v, or
// fails the test.
func decode(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, v any) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("%s = %d %s, want %d", what, rec.Code, rec.Body, status)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("%s: the body %s: %v", what, rec.Body, err)
	}
}

// checkProblem fails the test unless the response is a problem with the
// status and the code, with the errors, each "location: message", when any
// are given.
func checkProblem(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, code string, errs ...string) {
	t.Helper()
	var p struct {
		Code   string `json:"code"`
		Errors []struct {
			Location string `json:"location"`
			Message  string `json:"message"`
		} `json:"errors"`
	}
	if rec.Code != status || rec.Header().Get("Content-Type") != "application/problem+json" ||
		json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code != code {
		t.Errorf("%s = %d %s, want a %d %s problem", what, rec.Code, rec.Body, status, code)
		return
	}
	if len(errs) == 0 {
		return
	}
	var got []string
	for _, e := range p.Errors {
		got = append(got, e.Location+": "+e.Message)
	}
	if !slices.Equal(got, errs) {
		t.Errorf("%s: the errors are %q, want %q", what, got, errs)
	}
}

// path returns the path of the SSH keys of the project, or, with a key's
// ID, of that key.
func path(projectID string, keyID ...string) string {
	return strings.Join(append([]string{strings.Replace(sshkeysapi.SSHKeysPath, "{project_id}", projectID, 1)},
		keyID...), "/")
}

// page is a page of GET /api/v1/projects/{project_id}/ssh-keys.
type page struct {
	Items      []sshkeysapi.SSHKey `json:"items"`
	NextCursor *string             `json:"next_cursor"`
}

// keyIDs returns the IDs of the keys.
func keyIDs(ks []sshkeysapi.SSHKey) []string {
	out := []string{}
	for _, k := range ks {
		out = append(out, k.ID)
	}
	return out
}

// newKey returns a new Ed25519 private key in OpenSSH's format, with the
// comment laptop, as ssh-keygen writes it, and its public key.
func newKey(t *testing.T) ([]byte, ssh.PublicKey) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "laptop")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(key.Public())
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block), pub
}

// authorizedKey returns pub as an authorized_keys line, without a comment.
func authorizedKey(pub ssh.PublicKey) string {
	return strings.TrimSuffix(string(ssh.MarshalAuthorizedKey(pub)), "\n")
}

// generate is the body of a request that generates a key called name.
func generate(name string) map[string]any {
	return map[string]any{"name": name, "generate": true}
}

// The acceptance criteria of RES-01, over HTTP.
func TestSSHKeys(t *testing.T) {
	s := newServer(t)
	owner, viewer := s.w.User(t), s.w.User(t)
	p := s.w.Project(t, owner)
	s.w.Bind(t, p, viewer, rbac.ViewerRole)
	asOwner, asViewer := s.signIn(owner), s.signIn(viewer)

	// A generated key is an Ed25519 key, whose public key's comment is
	// mylab:<id>. A key has no field for its private key.
	rec := s.send(http.MethodPost, path(p), asOwner, map[string]any{
		"name": " deploy ", "description": "Signs in to the **staging** servers.", "generate": true,
	})
	var fields map[string]json.RawMessage
	decode(t, "generating a key", rec, http.StatusCreated, &fields)
	if got, want := slices.Sorted(maps.Keys(fields)), []string{
		"created_at", "created_by", "description", "fingerprint", "id", "key_type", "name", "public_key", "updated_at",
		"updated_by",
	}; !slices.Equal(got, want) {
		t.Errorf("a key has the fields %q, want %q", got, want)
	}
	var generated sshkeysapi.SSHKey
	decode(t, "generating a key", rec, http.StatusCreated, &generated)
	s.stored(p, generated)
	pub, comment, _, rest, err := ssh.ParseAuthorizedKey([]byte(generated.PublicKey))
	if err != nil || comment != "mylab:"+generated.ID || len(rest) != 0 || pub.Type() != ssh.KeyAlgoED25519 {
		t.Fatalf("the public key %q: %v; want an Ed25519 key, with the comment mylab:%s", generated.PublicKey, err,
			generated.ID)
	}
	if !ids.Valid(generated.ID) || generated.Name != "deploy" ||
		generated.Description != "Signs in to the **staging** servers." || generated.KeyType != sshkeys.TypeEd25519 ||
		generated.Fingerprint != ssh.FingerprintSHA256(pub) || generated.CreatedBy != owner.ID ||
		generated.UpdatedBy != owner.ID || generated.CreatedAt.IsZero() || !generated.UpdatedAt.Equal(generated.CreatedAt) {
		t.Errorf("the generated key is %+v", generated)
	}

	// An imported key keeps its material, with the comment mylab:<id>
	// rather than its own.
	in, inPub := newKey(t)
	var imported sshkeysapi.SSHKey
	decode(t, "importing a key", s.send(http.MethodPost, path(p), asOwner, map[string]any{
		"name": "laptop", "private_key": s.private(in, inPub),
	}), http.StatusCreated, &imported)
	s.stored(p, imported)
	if want := authorizedKey(inPub) + " mylab:" + imported.ID; imported.PublicKey != want ||
		imported.KeyType != sshkeys.TypeEd25519 || imported.Fingerprint != ssh.FingerprintSHA256(inPub) ||
		imported.Name != "laptop" || imported.Description != "" || imported.CreatedBy != owner.ID {
		t.Errorf("the imported key is %+v, want the public key %s", imported, want)
	}

	// A viewer sees the keys, in the order of their IDs, a page at a time,
	// and each key; they can't create one.
	var all, first, second page
	decode(t, "the viewer listing the keys", s.send(http.MethodGet, path(p), asViewer, nil), http.StatusOK, &all)
	if !slices.Equal(all.Items, []sshkeysapi.SSHKey{generated, imported}) || all.NextCursor != nil {
		t.Errorf("the keys are %+v, next %v; want %+v", all.Items, all.NextCursor, []sshkeysapi.SSHKey{generated, imported})
	}
	decode(t, "the first page", s.send(http.MethodGet, path(p)+"?limit=1", asViewer, nil), http.StatusOK, &first)
	if first.NextCursor == nil {
		t.Fatalf("the first page %+v has no next cursor", first)
	}
	decode(t, "the second page", s.send(http.MethodGet, path(p)+"?limit=1&cursor="+*first.NextCursor, asViewer, nil),
		http.StatusOK, &second)
	if got := append(keyIDs(first.Items), keyIDs(second.Items)...); !slices.Equal(got, keyIDs(all.Items)) ||
		second.NextCursor != nil {
		t.Errorf("the pages hold %q, then the next cursor %v", got, second.NextCursor)
	}
	for _, k := range []sshkeysapi.SSHKey{generated, imported} {
		var got sshkeysapi.SSHKey
		decode(t, "the viewer getting "+k.Name, s.send(http.MethodGet, path(p, k.ID), asViewer, nil), http.StatusOK,
			&got)
		if got != k {
			t.Errorf("the key is %+v, want %+v", got, k)
		}
	}
	checkProblem(t, "the viewer generating a key", s.send(http.MethodPost, path(p), asViewer, generate("mine")),
		http.StatusForbidden, "permission_denied", "permission: ssh_keys.create")

	// Names are unique in the project, once trimmed.
	checkProblem(t, "generating a second deploy", s.send(http.MethodPost, path(p), asOwner, generate("deploy\t")),
		http.StatusConflict, "ssh_key_name_taken", "body.name: is taken")
	checkProblem(t, "renaming laptop deploy", s.send(http.MethodPatch, path(p, imported.ID), asOwner,
		map[string]any{"name": "deploy"}), http.StatusConflict, "ssh_key_name_taken", "body.name: is taken")

	// A key can be renamed and described, and its material stays as it
	// is.
	var updated sshkeysapi.SSHKey
	decode(t, "renaming laptop", s.send(http.MethodPatch, path(p, imported.ID), asOwner, map[string]any{
		"name": "workstation", "description": "Imported from my workstation.",
	}), http.StatusOK, &updated)
	want := imported
	want.Name, want.Description, want.UpdatedAt = "workstation", "Imported from my workstation.", updated.UpdatedAt
	if updated != want || updated.UpdatedAt.Before(imported.UpdatedAt) {
		t.Errorf("the renamed key is %+v, want %+v", updated, want)
	}
	var got sshkeysapi.SSHKey
	decode(t, "getting the renamed key", s.send(http.MethodGet, path(p, imported.ID), asOwner, nil), http.StatusOK,
		&got)
	if got != updated {
		t.Errorf("the renamed key is %+v, want %+v", got, updated)
	}

	// A deleted key is gone.
	rec = s.send(http.MethodDelete, path(p, generated.ID), asOwner, nil)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("deleting deploy = %d %s, want 204", rec.Code, rec.Body)
	}
	checkProblem(t, "getting deploy once deleted", s.send(http.MethodGet, path(p, generated.ID), asOwner, nil),
		http.StatusNotFound, "ssh_key_not_found")
	checkProblem(t, "deleting deploy again", s.send(http.MethodDelete, path(p, generated.ID), asOwner, nil),
		http.StatusNotFound, "ssh_key_not_found")
	decode(t, "listing the keys", s.send(http.MethodGet, path(p), asOwner, nil), http.StatusOK, &all)
	if !slices.Equal(all.Items, []sshkeysapi.SSHKey{updated}) {
		t.Errorf("the keys are %+v, want %+v", all.Items, updated)
	}
}

// The key endpoints of a project answer 404 about a key of another
// project, which they leave as it is, and those of a project that the
// caller doesn't see answer 404 about it.
func TestOtherProjects(t *testing.T) {
	s := newServer(t)
	owner, other := s.w.User(t), s.w.User(t)
	mine, alsoMine, theirs := s.w.Project(t, owner), s.w.Project(t, owner), s.w.Project(t, other)
	asOwner, asOther := s.signIn(owner), s.signIn(other)
	var k sshkeysapi.SSHKey
	decode(t, "generating a key", s.send(http.MethodPost, path(alsoMine), asOwner, generate("deploy")),
		http.StatusCreated, &k)
	s.stored(alsoMine, k)

	for _, r := range []struct {
		what, method string
		body         any
	}{
		{"getting", http.MethodGet, nil},
		{"renaming", http.MethodPatch, map[string]any{"name": "renamed"}},
		{"deleting", http.MethodDelete, nil},
	} {
		checkProblem(t, r.what+" the key of another project", s.send(r.method, path(mine, k.ID), asOwner, r.body),
			http.StatusNotFound, "ssh_key_not_found")
		checkProblem(t, r.what+" a key of a project that the user doesn't see", s.send(r.method,
			path(alsoMine, k.ID), asOther, r.body), http.StatusNotFound, "project_not_found")
	}
	checkProblem(t, "listing the keys of a project that the user doesn't see", s.send(http.MethodGet, path(theirs),
		asOwner, nil), http.StatusNotFound, "project_not_found")
	checkProblem(t, "generating a key in a project that the user doesn't see", s.send(http.MethodPost, path(theirs),
		asOwner, generate("deploy")), http.StatusNotFound, "project_not_found")

	var got sshkeysapi.SSHKey
	decode(t, "getting the key", s.send(http.MethodGet, path(alsoMine, k.ID), asOwner, nil), http.StatusOK, &got)
	if got != k {
		t.Errorf("the key is %+v, want %+v", got, k)
	}
}

// The problems of the operations: their statuses, codes and errors.
func TestProblems(t *testing.T) {
	s := newServer(t)
	owner := s.w.User(t)
	p := s.w.Project(t, owner)
	asOwner := s.signIn(owner)
	in, inPub := newKey(t)
	key := s.private(in, inPub)
	// The keys that the master doesn't accept.
	p224, err := ecdsa.GenerateKey(elliptic.P224(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(p224)
	if err != nil {
		t.Fatal(err)
	}
	_, protectedKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	protected, err := ssh.MarshalPrivateKeyWithPassphrase(protectedKey, "laptop", []byte("correct horse battery staple"))
	if err != nil {
		t.Fatal(err)
	}
	protectedPub, err := ssh.NewPublicKey(protectedKey.Public())
	if err != nil {
		t.Fatal(err)
	}
	// The key, with line breaks after it, one byte too long.
	tooLong := key + strings.Repeat("\n", sshkeys.MaxPrivateKeyBytes+1-len(key))
	var existing sshkeysapi.SSHKey
	decode(t, "generating a key", s.send(http.MethodPost, path(p), asOwner, generate("existing")), http.StatusCreated,
		&existing)
	s.stored(p, existing)

	for _, r := range []struct {
		what, method, path, tok string
		body                    any
		status                  int
		code                    string
		errs                    []string
	}{
		{"listing the keys anonymously", http.MethodGet, path(p), "", nil,
			http.StatusUnauthorized, "unauthenticated", nil},
		{"generating and importing", http.MethodPost, path(p), asOwner,
			map[string]any{"name": "deploy", "generate": true, "private_key": key},
			http.StatusUnprocessableEntity, "validation_failed", []string{"body: has both generate: true and a private_key"}},
		{"neither generating nor importing", http.MethodPost, path(p), asOwner, map[string]any{"name": "deploy"},
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body: has neither generate: true nor a private_key"}},
		{"importing an empty private key", http.MethodPost, path(p), asOwner,
			map[string]any{"name": "deploy", "private_key": ""},
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body: has neither generate: true nor a private_key"}},
		// A null is no private key, as is an empty one.
		{"importing a null private key", http.MethodPost, path(p), asOwner,
			map[string]any{"name": "deploy", "private_key": nil},
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body: has neither generate: true nor a private_key"}},
		{"importing a key of an unsupported type", http.MethodPost, path(p), asOwner,
			map[string]any{"name": "deploy", "private_key": s.private(pem.EncodeToMemory(
				&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil)},
			http.StatusUnprocessableEntity, "ssh_key_unsupported",
			[]string{"body.private_key: is of the unsupported type ECDSA P-224"}},
		{"importing a key protected by a passphrase", http.MethodPost, path(p), asOwner,
			map[string]any{"name": "deploy", "private_key": s.private(pem.EncodeToMemory(protected), protectedPub)},
			http.StatusUnprocessableEntity, "ssh_key_passphrase_protected",
			[]string{"body.private_key: is protected by a passphrase"}},
		{"importing what isn't a key", http.MethodPost, path(p), asOwner,
			map[string]any{"name": "deploy", "private_key": "not a key"},
			http.StatusUnprocessableEntity, "ssh_key_invalid",
			[]string{"body.private_key: isn't a PEM block, such as the private key file that ssh-keygen writes"}},
		{"importing a public key", http.MethodPost, path(p), asOwner,
			map[string]any{"name": "deploy", "private_key": authorizedKey(inPub) + " laptop\n"},
			http.StatusUnprocessableEntity, "ssh_key_invalid", []string{
				"body.private_key: is a public key: import the private key, such as ~/.ssh/id_ed25519 rather than " +
					"~/.ssh/id_ed25519.pub",
			}},
		{"importing a key that's too long", http.MethodPost, path(p), asOwner,
			map[string]any{"name": "deploy", "private_key": tooLong},
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{fmt.Sprintf("body.private_key: is longer than %d bytes", sshkeys.MaxPrivateKeyBytes)}},
		{"importing a private key that isn't UTF-8", http.MethodPost, path(p), asOwner,
			raw("{\"name\":\"deploy\",\"private_key\":\"" + strings.ReplaceAll(key[:len(key)/2], "\n", `\n`) + "\xff\"}"),
			http.StatusUnprocessableEntity, "validation_failed", []string{"body: holds a secret that isn't valid UTF-8"}},
		{"importing a private key that isn't a string", http.MethodPost, path(p), asOwner,
			map[string]any{"name": "deploy", "private_key": 42},
			http.StatusUnprocessableEntity, "validation_failed", []string{"body.private_key: expected string"}},
		{"generating a key without a name", http.MethodPost, path(p), asOwner, generate(" "),
			http.StatusUnprocessableEntity, "validation_failed", []string{"body.name: is empty"}},
		{"generating a key that's taken", http.MethodPost, path(p), asOwner, generate("existing"),
			http.StatusConflict, "ssh_key_name_taken", []string{"body.name: is taken"}},
		{"generating a key without a body", http.MethodPost, path(p), asOwner, nil,
			http.StatusBadRequest, "malformed_request", nil},
		{"getting a key that doesn't exist", http.MethodGet, path(p, ids.New()), asOwner, nil,
			http.StatusNotFound, "ssh_key_not_found", nil},
		{"renaming a key that doesn't exist", http.MethodPatch, path(p, ids.New()), asOwner,
			map[string]any{"name": "renamed"}, http.StatusNotFound, "ssh_key_not_found", nil},
		{"renaming a key to nothing", http.MethodPatch, path(p, existing.ID), asOwner, map[string]any{"name": ""},
			http.StatusUnprocessableEntity, "validation_failed", []string{"body.name: is empty"}},
		{"deleting a key that doesn't exist", http.MethodDelete, path(p, ids.New()), asOwner, nil,
			http.StatusNotFound, "ssh_key_not_found", nil},
	} {
		checkProblem(t, r.what, s.send(r.method, r.path, r.tok, r.body), r.status, r.code, r.errs...)
	}

	// The refused requests created nothing.
	var all page
	decode(t, "listing the keys", s.send(http.MethodGet, path(p), asOwner, nil), http.StatusOK, &all)
	if !slices.Equal(all.Items, []sshkeysapi.SSHKey{existing}) {
		t.Errorf("the keys are %+v, want %+v", all.Items, existing)
	}
}

// The OpenAPI document says what the service checks of a key, and holds no
// private key, not even as an example.
func TestOpenAPI(t *testing.T) {
	s := newServer(t)
	oapi := s.a.OpenAPI()
	body := oapi.Paths[sshkeysapi.SSHKeysPath].Post.RequestBody.Content["application/json"].Schema
	privateKey := oapi.Components.Schemas.SchemaFromRef(body.Ref).Properties["private_key"]
	if privateKey == nil || !strings.Contains(privateKey.Description,
		fmt.Sprintf("at most %d KiB", sshkeys.MaxPrivateKeyBytes>>10)) || !strings.Contains(privateKey.Description,
		fmt.Sprintf("RSA key of at least %d bits", sshkeys.MinRSABits)) {
		t.Errorf("the schema of private_key is %+v, want one that gives its limits", privateKey)
	}
	key := oapi.Paths[sshkeysapi.SSHKeyPath].Get.Responses["200"].Content["application/json"].Schema
	keyType := oapi.Components.Schemas.SchemaFromRef(key.Ref).Properties["key_type"]
	want := []any{sshkeys.TypeEd25519, sshkeys.TypeECDSAP256, sshkeys.TypeECDSAP384, sshkeys.TypeECDSAP521, sshkeys.TypeRSA}
	if keyType == nil || !slices.Equal(keyType.Enum, want) {
		t.Errorf("the schema of key_type is %+v, want the enum %q", keyType, want)
	}
	doc, err := s.a.Document()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(doc, []byte("PRIVATE KEY")) {
		t.Error("the OpenAPI document holds a private key")
	}
}
