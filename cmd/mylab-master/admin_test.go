package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/password"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/master/token"
	"github.com/analitika-tech/myLab/internal/master/users"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// The passwords of the admin tests.
const (
	oldPassword = "correct horse battery staple"
	newPassword = "a new and better passphrase"
)

// signInWith signs in to the master with the email address and the
// password, and returns the response's status and the session's token.
func signInWith(t *testing.T, apiURL, email, pw string) (int, string) {
	t.Helper()
	status, body := call(t, http.MethodPost, apiURL+"/auth/password", map[string]string{"email": email, "password": pw})
	var s struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal([]byte(body), &s)
	return status, s.Token
}

// resetEvents returns the user.password_reset events of the database in
// dir, newest first.
func resetEvents(t *testing.T, dir string) []audit.Entry {
	t.Helper()
	db, err := store.OpenExisting(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	es, err := audit.NewRecorder(db).List(t.Context(), audit.Filter{ActionPrefix: string(audit.UserPasswordReset)}, "", 100)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	return es
}

// The operator resets the admin's password while the master serves: the
// admin's sessions get a 401 from their next request on, the account's
// lockout is cleared, and the new password signs in. A generated password
// is printed once, alone on stdout. Neither the output nor the master's log
// shows a password that the command read.
func TestAdminResetPassword(t *testing.T) {
	vars := devVars(t)
	setupToken, _ := token.New(token.Setup)
	vars["MYLAB_SETUP_TOKEN"] = string(setupToken.Reveal())
	logs, apiURL, stop := startMaster(t, vars)

	const email = "admin@example.com"
	status, body := call(t, http.MethodPost, apiURL+"/setup/admin", map[string]string{
		"setup_token": string(setupToken.Reveal()), "email": email, "display_name": "Ada Lovelace", "password": oldPassword,
	})
	if status != http.StatusCreated {
		t.Fatalf("creating the admin = %d %s, want 201", status, body)
	}
	var toks []string
	for range 2 {
		status, tok := signInWith(t, apiURL, email, oldPassword)
		if status != http.StatusOK {
			t.Fatalf("signing in = %d, want 200", status)
		}
		toks = append(toks, tok)
	}
	// Five wrong passwords lock the account, even for the right one.
	for range 5 {
		if status, _ := signInWith(t, apiURL, email, "wrong horse battery staple"); status != http.StatusUnauthorized {
			t.Fatalf("signing in with a wrong password = %d, want 401", status)
		}
	}
	if status, _ := signInWith(t, apiURL, email, oldPassword); status != http.StatusUnauthorized {
		t.Fatalf("signing in to the locked account = %d, want 401", status)
	}

	// The address is matched as sign-ins match it, whatever its case, and
	// the password is the first line of stdin.
	code, stdout, stderr := runCommandWithInput(t, vars, newPassword+"\nthe second line\n",
		"admin", "reset-password", "--email", "Admin@Example.COM")
	if code != exitOK || stdout != "" || stderr != "reset the password of admin@example.com\nsessions revoked: 2\n" {
		t.Fatalf("admin reset-password = %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	for _, tok := range toks {
		if status, body := callAs(t, tok, http.MethodGet, apiURL+"/me", nil); status != http.StatusUnauthorized {
			t.Errorf("GET /me with a session from before the reset = %d %s, want 401", status, body)
		}
	}
	if status, _ := signInWith(t, apiURL, email, oldPassword); status != http.StatusUnauthorized {
		t.Errorf("signing in with the old password = %d, want 401", status)
	}
	status, tok := signInWith(t, apiURL, email, newPassword)
	if status != http.StatusOK {
		t.Fatalf("signing in with the new password = %d, want 200", status)
	}

	code, stdout, stderr = runCommand(t, vars, "admin", "reset-password", "--email", email, "--generate")
	if code != exitOK || !regexp.MustCompile(`^[A-Za-z0-9]{24}\n$`).MatchString(stdout) ||
		stderr != "reset the password of admin@example.com\nsessions revoked: 1\nthe new password, which won't be shown again:\n" {
		t.Fatalf("admin reset-password --generate = %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	generated := strings.TrimSuffix(stdout, "\n")
	if status, body := callAs(t, tok, http.MethodGet, apiURL+"/me", nil); status != http.StatusUnauthorized {
		t.Errorf("GET /me with a session from before the second reset = %d %s, want 401", status, body)
	}
	if status, _ := signInWith(t, apiURL, email, newPassword); status != http.StatusUnauthorized {
		t.Errorf("signing in with the replaced password = %d, want 401", status)
	}
	if status, _ := signInWith(t, apiURL, email, generated); status != http.StatusOK {
		t.Errorf("signing in with the generated password = %d, want 200", status)
	}
	if code := stop(); code != exitOK {
		t.Fatalf("the master exited with %d; its log:\n%s", code, logs)
	}
	if log := logs.String(); strings.Contains(log, oldPassword) || strings.Contains(log, newPassword) ||
		strings.Contains(log, generated) {
		t.Errorf("the log shows a password:\n%s", log)
	}

	es := resetEvents(t, vars["MYLAB_DATA_DIR"])
	if len(es) != 2 {
		t.Fatalf("%d user.password_reset events, want 2", len(es))
	}
	for i, want := range []string{`{"sessions_revoked":1}`, `{"sessions_revoked":2}`} {
		if e := es[i]; e.Actor != audit.System || e.Outcome != audit.Success || string(e.Details) != want {
			t.Errorf("the user.password_reset event is %+v %s; want a success of the system, with %s", e, e.Details, want)
		}
	}
}

// The command fails, and changes nothing, for a database without the
// migrations, a user without a password, an address that no user has, and a
// new password that stdin doesn't hold or that the policy rejects. Its usage
// errors exit with 2. No output shows the password that it read.
func TestAdminResetPasswordRejected(t *testing.T) {
	vars := devVars(t)
	dir := vars["MYLAB_DATA_DIR"]
	admin := []string{"--email", "admin@example.com"}
	db, err := store.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := runCommandWithInput(t, vars, newPassword+"\n", append([]string{"admin", "reset-password"}, admin...)...)
	if code != exitError || !strings.HasSuffix(stderr, "; run mylab-master migrate up first\n") {
		t.Errorf("admin reset-password without the migrations = %d, stderr %q; want %d, and a hint to migrate", code, stderr, exitError)
	}

	if db, err = store.OpenExisting(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	hash, err := password.NewHasher().Hash(t.Context(), secret.FromString(oldPassword))
	if err != nil {
		t.Fatal(err)
	}
	us := users.NewService()
	err = db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		if _, err := us.Create(ctx, q, users.NewUser{Email: "invited@example.com", DisplayName: "Invited"}); err != nil {
			return err
		}
		_, err := us.Create(ctx, q, users.NewUser{Email: "admin@example.com", DisplayName: "Admin", PasswordHash: hash})
		return err
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}

	tooLong := strings.Repeat("x", maxPasswordLine+1)
	for _, tt := range []struct {
		name, input string
		args        []string
		code        int
		// want is the start of stderr.
		want string
	}{
		// The messages name the address as it was looked up: normalized.
		{"without a password", newPassword + "\n", []string{"--email", "Invited@Example.COM"}, exitError,
			"mylab-master: invited@example.com has no password to reset: users who were invited sign in with links\n"},
		{"unknown address", newPassword + "\n", []string{"--email", "Nobody@Example.COM"}, exitError,
			"mylab-master: no user has the email address nobody@example.com\n"},
		{"empty stdin", "", admin, exitError,
			"mylab-master: stdin holds no password: write the new password there, or use --generate\n"},
		{"empty line", "\r\n" + newPassword + "\n", admin, exitError,
			"mylab-master: stdin holds no password: write the new password there, or use --generate\n"},
		{"line too long", tooLong + "\n", admin, exitError,
			"mylab-master: the new password must be at most 128 characters long\n"},
		{"password too long", strings.Repeat("x", password.MaxLength+1) + "\n", admin, exitError,
			"mylab-master: the password doesn't meet the password policy: password must be at most 128 characters long\n"},
		{"password too short", "too short\n", admin, exitError,
			"mylab-master: the password doesn't meet the password policy: password must be at least 12 characters long\n"},
		{"invalid address", newPassword + "\n", []string{"--email", "not an address"}, exitUsage,
			"mylab-master admin reset-password: --email: \"not an address\" isn't a valid email address\n"},
		{"no address", newPassword + "\n", nil, exitUsage, "mylab-master admin reset-password: --email is required\n"},
		{"argument", newPassword + "\n", append(admin, "extra"), exitUsage,
			"mylab-master admin reset-password: unexpected argument \"extra\"\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := runCommandWithInput(t, vars, tt.input, append([]string{"admin", "reset-password"}, tt.args...)...)
			if code != tt.code || stdout != "" || !strings.HasPrefix(stderr, tt.want) {
				t.Errorf("admin reset-password = %d, stdout %q, stderr %q; want %d, and stderr %q", code, stdout, stderr, tt.code, tt.want)
			}
			if line, _, _ := strings.Cut(tt.input, "\n"); strings.TrimSpace(line) != "" && strings.Contains(stderr, line) {
				t.Errorf("stderr shows the password: %s", stderr)
			}
		})
	}

	db, err = store.OpenExisting(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for email, want := range map[string]secret.Value{"admin@example.com": hash, "invited@example.com": {}} {
		u, err := us.GetByEmail(t.Context(), db.Read(), email)
		if err != nil || !bytes.Equal(u.PasswordHash.Reveal(), want.Reveal()) || u.HasPassword() != (len(want.Reveal()) > 0) {
			t.Errorf("after the failures, the password of %s changed: %v", email, err)
		}
	}
	if es := resetEvents(t, dir); len(es) != 0 {
		t.Errorf("the failures recorded %d user.password_reset events, want none", len(es))
	}

	// The longest line that stdin may hold: the longest password, of four
	// bytes a character, and a carriage return.
	longest := strings.Repeat("🔑", password.MaxLength)
	code, stdout, stderr := runCommandWithInput(t, vars, longest+"\r\n", append([]string{"admin", "reset-password"}, admin...)...)
	if code != exitOK || stdout != "" || strings.Contains(stderr, longest) {
		t.Fatalf("admin reset-password to the longest password = %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	u, err := us.GetByEmail(t.Context(), db.Read(), "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if ok, _, err := password.NewHasher().Verify(t.Context(), secret.FromString(longest), u.PasswordHash); err != nil || !ok {
		t.Errorf("the longest password isn't the admin's: %v", err)
	}
}

// A stdin that fails is an error, and what was read before isn't a
// password. Were the failure ignored, the read would spin forever: a closed
// stdin fails every read.
func TestReadPasswordLineError(t *testing.T) {
	broken := errors.New("bad file descriptor")
	pw, err := readPasswordLine(io.MultiReader(strings.NewReader("the start of a passphrase"), iotest.ErrReader(broken)))
	if !errors.Is(err, broken) || pw.Reveal() != nil {
		t.Errorf("readPasswordLine of a failing stdin = %q, %v; want the error %v", pw.Reveal(), err, broken)
	}
}

// describe adds what an error's details say to its message, and returns an
// error without details as it is.
func TestDescribe(t *testing.T) {
	invalid := apperr.New(apperr.Validation, "validation_failed", "the request is invalid").WithDetails(
		apperr.Detail{Location: "password", Message: "must be at least 12 characters long"},
		apperr.Detail{Location: "email", Message: "must be an email address"})
	if got, want := describe(invalid).Error(),
		"the request is invalid: password must be at least 12 characters long: email must be an email address"; got != want {
		t.Errorf("describe(%v) = %q, want %q", invalid, got, want)
	}
	for _, err := range []error{auth.ErrNoPassword, errors.New("plain")} {
		if got := describe(err); got != err { //nolint:errorlint // the very same error
			t.Errorf("describe(%v) = %v, want the error as it is", err, got)
		}
	}
}
