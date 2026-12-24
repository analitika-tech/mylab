package invitesapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/auth/authapi"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/invites"
	"github.com/analitika-tech/myLab/internal/master/invites/invitesapi"
	"github.com/analitika-tech/myLab/internal/master/mail"
	"github.com/analitika-tech/myLab/internal/master/mail/mailtest"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
)

// inviteLink matches the line of an invite's email that holds the link, and
// the token in its fragment.
var inviteLink = regexp.MustCompile(`(?m)^https://lab\.example\.com/accept-invite#token=(mli_[a-z2-7]{52})$`)

// sessionToken matches a session token.
var sessionToken = regexp.MustCompile(`^mls_[a-z2-7]{52}$`)

// server is the API with the operations of the invites and of the caller's
// account, authenticated with sessions, the world of its services, and the
// sender of its outbox.
type server struct {
	t        *testing.T
	h        http.Handler
	w        *testworld.World
	sessions *auth.Service
	sender   *mailtest.Sender
}

func newServer(t *testing.T) *server {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	sessions := auth.New(w.DB, w.Users, w.Audit, password.NewHasher(), log,
		auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	outbox, sender := mailtest.NewOutbox(t, w.DB, w.Keyring, w.Audit)
	renderer, err := mail.NewRenderer("https://lab.example.com")
	if err != nil {
		t.Fatal(err)
	}
	a := api.New(api.Config{Authenticators: map[string]api.Authenticator{string(token.Session): sessions}}, log)
	authapi.RegisterAccount(a, sessions)
	invitesapi.RegisterInvites(a, invites.New(w.DB, w.RBAC, sessions, w.Audit, outbox, renderer, log))
	return &server{t: t, h: a, w: w, sessions: sessions, sender: sender}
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

// send serves a request from the client IP address 192.0.2.1, with the
// bearer token, unless it's "", and the JSON of body, unless it's nil.
func (s *server) send(method, path, tok string, body any) *httptest.ResponseRecorder {
	s.t.Helper()
	return s.sendFrom("192.0.2.1", method, path, tok, body)
}

// sendFrom is send from the client IP address.
func (s *server) sendFrom(ip, method, path, tok string, body any) *httptest.ResponseRecorder {
	s.t.Helper()
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			s.t.Fatal(err)
		}
	}
	r := httptest.NewRequestWithContext(s.t.Context(), method, path, bytes.NewReader(b))
	r.RemoteAddr = ip + ":40000"
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if tok != "" {
		r.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, r)
	return rec
}

// tokenOf returns the token of the email at index n of those that the
// outbox sent, which must be an invite to the address.
func (s *server) tokenOf(n int, email string) string {
	s.t.Helper()
	m := s.sender.Wait(s.t, n+1)[n]
	match := inviteLink.FindStringSubmatch(m.Text)
	if m.To != email || match == nil {
		s.t.Fatalf("the email is %+v, want an invite to %s", m, email)
	}
	return match[1]
}

// create invites the address with the grants as the holder of the session
// token, and returns the invite.
func (s *server) create(tok, email string, grants ...map[string]any) invitesapi.Invite {
	s.t.Helper()
	var inv invitesapi.Invite
	decode(s.t, "inviting "+email, s.send(http.MethodPost, invitesapi.InvitesPath, tok, invite(email, grants...)),
		http.StatusCreated, &inv)
	return inv
}

// invite returns the body of a request that invites the address with the
// grants.
func invite(email string, grants ...map[string]any) map[string]any {
	return map[string]any{"email": email, "grants": append([]map[string]any{}, grants...)}
}

// grant returns a grant of the role with the ID, in the project with the
// ID, when one is given, and otherwise on the platform.
func grant(roleID string, projectID ...string) map[string]any {
	g := map[string]any{"role_id": roleID}
	if len(projectID) > 0 {
		g["project_id"] = projectID[0]
	}
	return g
}

// accept returns the body of a request that accepts the invite of the
// token as Ada Lovelace.
func accept(tok string) map[string]string {
	return map[string]string{"token": tok, "display_name": "Ada Lovelace"}
}

// invitePath returns the path of the invite with the ID, and resendPath
// that of its resend.
func invitePath(id string) string {
	return strings.Replace(invitesapi.InvitePath, "{invite_id}", id, 1)
}

func resendPath(id string) string {
	return strings.Replace(invitesapi.ResendInvitePath, "{invite_id}", id, 1)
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

// fieldsOf decodes the JSON object of a response with the status, or fails
// the test, and returns its fields.
func fieldsOf(t *testing.T, what string, rec *httptest.ResponseRecorder, status int) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	decode(t, what, rec, status, &fields)
	return fields
}

// checkFields fails the test unless the fields are the wanted ones.
func checkFields(t *testing.T, what string, fields map[string]json.RawMessage, want ...string) {
	t.Helper()
	if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, want) {
		t.Errorf("%s has the fields %q, want %q", what, got, want)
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

// checkNoToken fails the test if the response shows an invite's token: one
// of the tokens, any part of one, or its hash.
func checkNoToken(t *testing.T, what string, rec *httptest.ResponseRecorder, tokens ...string) {
	t.Helper()
	body := rec.Body.String()
	if strings.Contains(body, string(token.Invite)) {
		t.Errorf("%s shows a token: %s", what, body)
	}
	for _, tok := range tokens {
		if strings.Contains(body, tok[len(token.Invite):]) || strings.Contains(body, token.Hash([]byte(tok))) {
			t.Errorf("%s shows the token %s, or its hash: %s", what, tok, body)
		}
	}
}

// roleID returns the ID of the role called name.
func roleID(t *testing.T, w *testworld.World, name string) string {
	t.Helper()
	r, err := w.RBAC.RoleByName(t.Context(), w.DB.Read(), name)
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// page is a page of GET /api/v1/invites.
type page struct {
	Items      []invitesapi.Invite `json:"items"`
	NextCursor *string             `json:"next_cursor"`
}

// list returns the page of the invites at the query, as the holder of the
// session token.
func (s *server) list(tok, query string) page {
	s.t.Helper()
	var p page
	decode(s.t, "listing the invites"+query, s.send(http.MethodGet, invitesapi.InvitesPath+query, tok, nil), http.StatusOK, &p)
	return p
}

// The tags of the requests, which huma checks before the service, say what
// the service checks.
func TestRequestTags(t *testing.T) {
	f, _ := reflect.TypeFor[invitesapi.CreateInviteRequest]().FieldByName("Grants")
	if got, want := f.Tag.Get("maxItems"), strconv.Itoa(invites.MaxGrants); got != want {
		t.Errorf("grants holds at most %q items, want %s", got, want)
	}
	if f.Tag.Get("minItems") != "1" {
		t.Errorf("grants has the tags %q, want 1 item at least", f.Tag)
	}
}

// The acceptance criteria of RBAC-04, over HTTP. An admin invites an
// address with a project role and a platform role. The invite's email holds
// the token, which no other answer shows; the invitee previews the invite
// with it, and accepts it, which creates their account and signs them in.
func TestInvitesAPI(t *testing.T) {
	s := newServer(t)
	admin := s.w.User(t, rbac.AdminRole)
	asAdmin := s.signIn(admin)
	p := s.w.Project(t, admin)
	operator, creator := roleID(t, s.w, rbac.OperatorRole), roleID(t, s.w, rbac.ProjectCreatorRole)

	rec := s.send(http.MethodPost, invitesapi.InvitesPath, asAdmin, map[string]any{
		"email":  " Ada@Example.COM ",
		"grants": []map[string]any{{"project_id": p, "role_id": operator}, {"project_id": nil, "role_id": creator}},
	})
	fields := fieldsOf(t, "creating an invite", rec, http.StatusCreated)
	checkFields(t, "an invite", fields, "created_at", "created_by", "email", "expires_at", "grants", "id", "resent_count", "status")
	wantGrants := `[{"project_id":null,"project_name":null,"role_id":"` + creator + `","role_name":"project-creator"},` +
		`{"project_id":"` + p + `","project_name":"Project 1","role_id":"` + operator + `","role_name":"operator"}]`
	if string(fields["grants"]) != wantGrants {
		t.Errorf("the invite's grants are %s, want %s", fields["grants"], wantGrants)
	}
	var inv invitesapi.Invite
	decode(t, "creating an invite", rec, http.StatusCreated, &inv)
	if inv.Email != "ada@example.com" || inv.Status != invites.Pending || inv.ResentCount != 0 || inv.CreatedBy != admin.ID ||
		!inv.ExpiresAt.Equal(inv.CreatedAt.Add(invites.Lifetime)) {
		t.Errorf("the invite is %+v", inv)
	}
	first := s.tokenOf(0, "ada@example.com")
	checkNoToken(t, "the created invite", rec, first)

	// The invite is listed, among those of its status, without its token.
	rec = s.send(http.MethodGet, invitesapi.InvitesPath+"?status=pending", asAdmin, nil)
	var pending page
	decode(t, "listing the pending invites", rec, http.StatusOK, &pending)
	if len(pending.Items) != 1 || !reflect.DeepEqual(pending.Items[0], inv) || pending.NextCursor != nil {
		t.Errorf("the pending invites are %+v, want %+v", pending, inv)
	}
	checkNoToken(t, "the list of the invites", rec, first)
	if got := s.list(asAdmin, "?status=accepted"); len(got.Items) != 0 {
		t.Errorf("the accepted invites are %+v, want none", got.Items)
	}

	// A resend emails a new token, and stops the first.
	rec = s.send(http.MethodPost, resendPath(inv.ID), asAdmin, nil)
	var resent invitesapi.Invite
	decode(t, "resending the invite", rec, http.StatusOK, &resent)
	if resent.ID != inv.ID || resent.ResentCount != 1 || !reflect.DeepEqual(resent.Grants, inv.Grants) ||
		resent.ExpiresAt.Before(inv.ExpiresAt) {
		t.Errorf("the resent invite is %+v", resent)
	}
	second := s.tokenOf(1, "ada@example.com")
	checkNoToken(t, "the resent invite", rec, first, second)
	checkProblem(t, "previewing the replaced token", s.send(http.MethodPost, invitesapi.PreviewInvitePath, "",
		map[string]string{"token": first}), http.StatusUnauthorized, "invalid_or_expired_invite")

	// The preview shows the roles by name.
	fields = fieldsOf(t, "previewing the invite", s.send(http.MethodPost, invitesapi.PreviewInvitePath, "",
		map[string]string{"token": second}), http.StatusOK)
	checkFields(t, "a preview", fields, "email", "expires_at", "grants", "inviter_display_name")
	if want := `[{"project_name":null,"role_name":"project-creator"},{"project_name":"Project 1","role_name":"operator"}]`; string(fields["grants"]) != want {
		t.Errorf("the preview's grants are %s, want %s", fields["grants"], want)
	}
	var preview invitesapi.InvitePreview
	decode(t, "previewing the invite", s.send(http.MethodPost, invitesapi.PreviewInvitePath, "",
		map[string]string{"token": second}), http.StatusOK, &preview)
	if preview.Email != "ada@example.com" || preview.InviterDisplayName != admin.DisplayName ||
		!preview.ExpiresAt.Equal(resent.ExpiresAt) {
		t.Errorf("the preview is %+v", preview)
	}

	// The acceptance signs the new user in, as a password sign-in does.
	rec = s.send(http.MethodPost, invitesapi.AcceptInvitePath, "", accept(second))
	fields = fieldsOf(t, "accepting the invite", rec, http.StatusOK)
	checkFields(t, "an acceptance", fields, "dropped_grants", "session", "token", "user")
	if string(fields["dropped_grants"]) != "[]" {
		t.Errorf("the acceptance dropped the grants %s, want []", fields["dropped_grants"])
	}
	var acc invitesapi.AcceptInviteResponse
	decode(t, "accepting the invite", rec, http.StatusOK, &acc)
	if !sessionToken.MatchString(acc.Token) || acc.Session.Method != auth.MethodInvite || acc.User.Email != "ada@example.com" ||
		acc.User.DisplayName != "Ada Lovelace" || acc.User.Status != users.Active || acc.User.HasPassword ||
		acc.User.LastSignInAt == nil {
		t.Errorf("the acceptance is %+v", acc)
	}
	var me authapi.User
	decode(t, "GET /me with the new session", s.send(http.MethodGet, authapi.MePath, acc.Token, nil), http.StatusOK, &me)
	if me.ID != acc.User.ID {
		t.Errorf("GET /me = %+v, want the new user", me)
	}
	checkProblem(t, "accepting the invite again", s.send(http.MethodPost, invitesapi.AcceptInvitePath, "", accept(second)),
		http.StatusUnauthorized, "invalid_or_expired_invite")
	checkProblem(t, "previewing the accepted invite", s.send(http.MethodPost, invitesapi.PreviewInvitePath, "",
		map[string]string{"token": second}), http.StatusUnauthorized, "invalid_or_expired_invite")

	// The accepted invite gives no grants any more.
	var all struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	decode(t, "listing the invites", s.send(http.MethodGet, invitesapi.InvitesPath, asAdmin, nil), http.StatusOK, &all)
	if len(all.Items) != 1 || string(all.Items[0]["status"]) != `"accepted"` || string(all.Items[0]["grants"]) != "[]" {
		t.Errorf("the invites are %+v, want the accepted one, without grants", all.Items)
	}
}

// The invites are listed by pages, in the order of their IDs.
func TestListPages(t *testing.T) {
	s := newServer(t)
	admin := s.w.User(t, rbac.AdminRole)
	asAdmin := s.signIn(admin)
	creator := grant(roleID(t, s.w, rbac.ProjectCreatorRole))
	var want []string
	for _, email := range []string{"a@example.com", "b@example.com", "c@example.com"} {
		want = append(want, s.create(asAdmin, email, creator).ID)
	}
	first := s.list(asAdmin, "?limit=2")
	if first.NextCursor == nil || len(first.Items) != 2 {
		t.Fatalf("the first page is %+v", first)
	}
	second := s.list(asAdmin, "?limit=2&cursor="+*first.NextCursor)
	var got []string
	for _, inv := range append(first.Items, second.Items...) {
		got = append(got, inv.ID)
	}
	if !slices.Equal(got, want) || second.NextCursor != nil {
		t.Errorf("the pages hold %q, then the next cursor %v; want %q", got, second.NextCursor, want)
	}
}

// The grants that the inviter can no longer give when the invite is
// accepted are left out, and listed as the invites list their grants.
func TestAcceptDropsGrants(t *testing.T) {
	s := newServer(t)
	admin, inviter := s.w.User(t, rbac.AdminRole), s.w.User(t, rbac.AdminRole)
	p := s.w.Project(t, admin)
	operator, creator := roleID(t, s.w, rbac.OperatorRole), roleID(t, s.w, rbac.ProjectCreatorRole)
	s.create(s.signIn(inviter), "ada@example.com", grant(creator), grant(operator, p))
	tok := s.tokenOf(0, "ada@example.com")
	s.w.Revoke(t, inviter, rbac.AdminRole)

	fields := fieldsOf(t, "accepting the invite", s.send(http.MethodPost, invitesapi.AcceptInvitePath, "", accept(tok)),
		http.StatusOK)
	want := `[{"project_id":null,"project_name":null,"role_id":"` + creator + `","role_name":"project-creator"},` +
		`{"project_id":"` + p + `","project_name":"Project 1","role_id":"` + operator + `","role_name":"operator"}]`
	if string(fields["dropped_grants"]) != want {
		t.Errorf("the acceptance dropped the grants %s, want %s", fields["dropped_grants"], want)
	}
}

// A revoke answers 204, and the revoked invite's token stops working.
func TestRevokeAPI(t *testing.T) {
	s := newServer(t)
	admin := s.w.User(t, rbac.AdminRole)
	asAdmin := s.signIn(admin)
	inv := s.create(asAdmin, "ada@example.com", grant(roleID(t, s.w, rbac.ProjectCreatorRole)))
	tok := s.tokenOf(0, "ada@example.com")

	if rec := s.send(http.MethodDelete, invitePath(inv.ID), asAdmin, nil); rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Errorf("revoking the invite = %d %s, want 204", rec.Code, rec.Body)
	}
	checkProblem(t, "previewing the revoked invite", s.send(http.MethodPost, invitesapi.PreviewInvitePath, "",
		map[string]string{"token": tok}), http.StatusUnauthorized, "invalid_or_expired_invite")
	checkProblem(t, "revoking the revoked invite", s.send(http.MethodDelete, invitePath(inv.ID), asAdmin, nil),
		http.StatusConflict, "invite_not_pending")
	checkProblem(t, "resending the revoked invite", s.send(http.MethodPost, resendPath(inv.ID), asAdmin, nil),
		http.StatusConflict, "invite_not_pending")
	if got := s.list(asAdmin, "?status=revoked"); len(got.Items) != 1 || got.Items[0].ID != inv.ID {
		t.Errorf("the revoked invites are %+v", got.Items)
	}
}

// Each invite is resent 5 times a day at most: the sixth resend is a 429,
// which says when to try again.
func TestResendLimitAPI(t *testing.T) {
	s := newServer(t)
	admin := s.w.User(t, rbac.AdminRole)
	asAdmin := s.signIn(admin)
	inv := s.create(asAdmin, "ada@example.com", grant(roleID(t, s.w, rbac.ProjectCreatorRole)))
	for i := range invites.ResendLimit.Count {
		if rec := s.send(http.MethodPost, resendPath(inv.ID), asAdmin, nil); rec.Code != http.StatusOK {
			t.Fatalf("resend %d = %d %s, want 200", i+1, rec.Code, rec.Body)
		}
	}
	rec := s.send(http.MethodPost, resendPath(inv.ID), asAdmin, nil)
	checkProblem(t, "the sixth resend", rec, http.StatusTooManyRequests, "rate_limited")
	if got := rec.Header().Get("Retry-After"); got != "17280" {
		t.Errorf("the sixth resend's Retry-After is %q, want 17280, a fifth of a day in seconds", got)
	}
}

// Each client IP address can make 20 previews a minute, and 20 acceptances,
// whoever signs the requests: sessions don't add to an address's requests.
// A request over the limit reaches no service, so no acceptance records a
// failed sign-in.
func TestTokenRateLimits(t *testing.T) {
	s := newServer(t)
	unknown, _ := token.New(token.Invite)
	tok := string(unknown.Reveal())
	const ip = "192.0.2.7"
	sessions := []string{"", s.signIn(s.w.User(t)), s.signIn(s.w.User(t))}
	for path, body := range map[string]any{
		invitesapi.PreviewInvitePath: map[string]string{"token": tok},
		invitesapi.AcceptInvitePath:  accept(tok),
	} {
		for i := range 20 {
			checkProblem(t, "a request to "+path, s.sendFrom(ip, http.MethodPost, path, sessions[i%len(sessions)], body),
				http.StatusUnauthorized, "invalid_or_expired_invite")
		}
		rec := s.sendFrom(ip, http.MethodPost, path, "", body)
		checkProblem(t, "the 21st request to "+path, rec, http.StatusTooManyRequests, "rate_limited")
		if got := rec.Header().Get("Retry-After"); got != "3" {
			t.Errorf("the 21st request to %s has the Retry-After %q, want 3", path, got)
		}
		checkProblem(t, "a request to "+path+" from another address", s.sendFrom("192.0.2.8", http.MethodPost, path, "",
			body), http.StatusUnauthorized, "invalid_or_expired_invite")
	}
	failed, err := s.w.Audit.List(t.Context(), audit.Filter{ActionPrefix: string(audit.AuthSignInFailed)}, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 21 {
		t.Errorf("%d failed sign-ins recorded, want 21", len(failed))
	}
	for i, e := range failed {
		wantIP := ip
		if i == 0 {
			wantIP = "192.0.2.8"
		}
		if e.IP != wantIP || string(e.Details) != `{"method":"invite","reason":"unknown_invite"}` {
			t.Errorf("a failed sign-in is %+v %s, want one from %s about an unknown invite", e, e.Details, wantIP)
		}
	}
}

// The problems of the operations: their statuses, codes and errors.
func TestProblems(t *testing.T) {
	s := newServer(t)
	admin, u := s.w.User(t, rbac.AdminRole), s.w.User(t)
	p := s.w.Project(t, admin)
	inviter := s.w.User(t, s.w.Role(t, rbac.ScopePlatform, rbac.UsersInvite).Name)
	asAdmin, asUser, asInviter := s.signIn(admin), s.signIn(u), s.signIn(inviter)
	viewer, creator := roleID(t, s.w, rbac.ViewerRole), roleID(t, s.w, rbac.ProjectCreatorRole)
	adminRole := roleID(t, s.w, rbac.AdminRole)
	unknown := ids.New()
	unknownToken, _ := token.New(token.Invite)
	tooMany := make([]map[string]any, invites.MaxGrants+1)
	for i := range tooMany {
		tooMany[i] = grant(ids.New())
	}
	pending := s.create(asAdmin, "pending@example.com", grant(creator))
	pendingToken := s.tokenOf(0, "pending@example.com")
	s.create(asAdmin, "late@example.com", grant(creator))
	lateToken := s.tokenOf(1, "late@example.com")
	err := s.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		_, err := s.w.Users.Create(ctx, q, users.NewUser{Email: "late@example.com", DisplayName: "Late"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, r := range []struct {
		what, method, path, tok string
		body                    any
		status                  int
		code                    string
		errs                    []string
	}{
		{"inviting anonymously", http.MethodPost, invitesapi.InvitesPath, "", invite("ada@example.com", grant(creator)),
			http.StatusUnauthorized, "unauthenticated", nil},
		{"listing the invites anonymously", http.MethodGet, invitesapi.InvitesPath, "", nil,
			http.StatusUnauthorized, "unauthenticated", nil},
		{"revoking anonymously", http.MethodDelete, invitePath(pending.ID), "", nil,
			http.StatusUnauthorized, "unauthenticated", nil},
		{"resending anonymously", http.MethodPost, resendPath(pending.ID), "", nil,
			http.StatusUnauthorized, "unauthenticated", nil},
		{"inviting without users.invite", http.MethodPost, invitesapi.InvitesPath, asUser,
			invite("ada@example.com", grant(creator)), http.StatusForbidden, "permission_denied",
			[]string{"permission: users.invite"}},
		{"listing the invites without users.invite", http.MethodGet, invitesapi.InvitesPath, asUser, nil,
			http.StatusForbidden, "permission_denied", []string{"permission: users.invite"}},
		{"revoking without users.invite", http.MethodDelete, invitePath(pending.ID), asUser, nil,
			http.StatusForbidden, "permission_denied", []string{"permission: users.invite"}},
		{"resending without users.invite", http.MethodPost, resendPath(pending.ID), asUser, nil,
			http.StatusForbidden, "permission_denied", []string{"permission: users.invite"}},
		{"inviting without grants", http.MethodPost, invitesapi.InvitesPath, asAdmin, invite("ada@example.com"),
			http.StatusUnprocessableEntity, "validation_failed", nil},
		{"inviting with null grants", http.MethodPost, invitesapi.InvitesPath, asAdmin,
			map[string]any{"email": "ada@example.com", "grants": nil}, http.StatusUnprocessableEntity, "validation_failed", nil},
		{"inviting with too many grants", http.MethodPost, invitesapi.InvitesPath, asAdmin,
			invite("ada@example.com", tooMany...), http.StatusUnprocessableEntity, "validation_failed", nil},
		{"inviting with an empty project ID", http.MethodPost, invitesapi.InvitesPath, asAdmin,
			invite("ada@example.com", grant(viewer, "")), http.StatusUnprocessableEntity, "validation_failed", nil},
		{"inviting an invalid address", http.MethodPost, invitesapi.InvitesPath, asAdmin, invite("ada", grant(creator)),
			http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.email: isn't an email address, such as ann@example.com"}},
		{"repeating a grant", http.MethodPost, invitesapi.InvitesPath, asAdmin,
			invite("ada@example.com", grant(creator), map[string]any{"project_id": nil, "role_id": creator}),
			http.StatusUnprocessableEntity, "validation_failed", []string{"body.grants[1]: is already in the list"}},
		{"inviting a user", http.MethodPost, invitesapi.InvitesPath, asAdmin, invite(u.Email, grant(creator)),
			http.StatusConflict, "user_exists", []string{"body.email: is a user's"}},
		{"inviting an address with a pending invite", http.MethodPost, invitesapi.InvitesPath, asAdmin,
			invite("pending@example.com", grant(creator)), http.StatusConflict, "invite_pending",
			[]string{"body.email: has a pending invite"}},
		{"inviting to a project that doesn't exist", http.MethodPost, invitesapi.InvitesPath, asAdmin,
			invite("ada@example.com", grant(creator), grant(viewer, unknown)), http.StatusNotFound, "project_not_found",
			[]string{"body.grants[1].project_id: isn't a project that you see"}},
		{"inviting with a role that doesn't exist", http.MethodPost, invitesapi.InvitesPath, asAdmin,
			invite("ada@example.com", grant(unknown)), http.StatusNotFound, "role_not_found",
			[]string{"body.grants[0].role_id: isn't a role"}},
		{"inviting with a project role on the platform", http.MethodPost, invitesapi.InvitesPath, asAdmin,
			invite("ada@example.com", grant(viewer), grant(viewer, p)), http.StatusUnprocessableEntity, "role_scope_mismatch",
			[]string{"body.grants[0].role_id: viewer is a project role"}},
		{"a non-admin inviting an admin", http.MethodPost, invitesapi.InvitesPath, asInviter,
			invite("ada@example.com", grant(adminRole)), http.StatusForbidden, "escalation_denied", []string{"role: admin"}},
		{"listing the invites of an unknown status", http.MethodGet, invitesapi.InvitesPath + "?status=unknown", asAdmin,
			nil, http.StatusUnprocessableEntity, "validation_failed", nil},
		{"revoking an unknown invite", http.MethodDelete, invitePath(unknown), asAdmin, nil,
			http.StatusNotFound, "invite_not_found", nil},
		{"resending an unknown invite", http.MethodPost, resendPath(unknown), asAdmin, nil,
			http.StatusNotFound, "invite_not_found", nil},
		{"previewing an empty token", http.MethodPost, invitesapi.PreviewInvitePath, "", map[string]string{"token": ""},
			http.StatusUnauthorized, "invalid_or_expired_invite", nil},
		{"previewing a session token", http.MethodPost, invitesapi.PreviewInvitePath, "", map[string]string{"token": asAdmin},
			http.StatusUnauthorized, "invalid_or_expired_invite", nil},
		{"accepting an unknown token", http.MethodPost, invitesapi.AcceptInvitePath, "", accept(string(unknownToken.Reveal())),
			http.StatusUnauthorized, "invalid_or_expired_invite", nil},
		{"accepting without a display name", http.MethodPost, invitesapi.AcceptInvitePath, "",
			map[string]string{"token": pendingToken, "display_name": " "}, http.StatusUnprocessableEntity, "validation_failed",
			[]string{"body.display_name: is empty"}},
		{"accepting the invite of an address that a user has by now", http.MethodPost, invitesapi.AcceptInvitePath, "",
			accept(lateToken), http.StatusConflict, "user_exists", nil},
	} {
		rec := s.send(r.method, r.path, r.tok, r.body)
		checkProblem(t, r.what, rec, r.status, r.code, r.errs...)
		checkNoToken(t, r.what, rec)
	}
	if got := s.list(asAdmin, ""); len(got.Items) != 2 {
		t.Errorf("the invites are %+v, want the two created", got.Items)
	}
}
