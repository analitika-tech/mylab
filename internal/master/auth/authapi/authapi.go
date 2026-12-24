// Package authapi is the HTTP API of package auth (DESIGN §6.3): the setup
// operations, which create the first admin (RegisterSetup), and the
// password sign-in, the sign-out, the caller's own account and their
// sessions (RegisterAccount), the sign-in links (RegisterSignInLinks) and the
// device logins (RegisterDeviceLogins). It's the delivery side of auth, which never
// depends on the API (DESIGN §3).
//
// It also has the API's views of a user, User, which never shows the
// password hash, and of a session, Session, which never shows its token
// after the sign-in that created it.
package authapi

import (
	"time"

	"github.com/analitika-tech/mylab/internal/master/users"
)

// User is a user as the API shows them: never their password hash, only
// whether they have a password.
type User struct {
	ID           string       `json:"id" doc:"The user's ID."`
	Email        string       `json:"email" doc:"The email address, trimmed and lowercased." example:"admin@example.com"`
	DisplayName  string       `json:"display_name" doc:"The name that people see." example:"Ada Lovelace"`
	Status       users.Status `json:"status" enum:"active,disabled,removed" doc:"Active users can sign in; disabled ones can't until they're enabled again; removed ones are gone for good."`
	HasPassword  bool         `json:"has_password" doc:"Whether the user has a password. Only the admin that setup created does: the others sign in with links."`
	CreatedAt    time.Time    `json:"created_at" doc:"When the user was created."`
	LastSignInAt *time.Time   `json:"last_sign_in_at" doc:"When the user last signed in, or null before their first sign-in."`
}

// UserOf returns u as the API shows them.
func UserOf(u users.User) User {
	au := User{
		ID:          u.ID,
		Email:       u.Email,
		DisplayName: u.DisplayName,
		Status:      u.Status,
		HasPassword: u.HasPassword(),
		CreatedAt:   u.CreatedAt.UTC(),
	}
	if !u.LastSignInAt.IsZero() {
		au.LastSignInAt = new(u.LastSignInAt.UTC())
	}
	return au
}
