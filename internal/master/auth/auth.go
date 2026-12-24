// Package auth is how people get into the master (DESIGN §6.3):
//
//   - Setup creates the first admin once, for whoever holds the setup token;
//   - Service signs users in with a password, and keeps their sessions: it
//     creates them, authenticates their mls_ tokens, revokes them, and
//     deletes them a while after they end. It also serves the signed-in
//     user's own account;
//   - SignInLinks signs users in with links that it emails to them;
//   - DeviceLogins signs in a client without a browser, such as labctl, once
//     a signed-in user approves it.
//
// Invites, in a package of their own, create sessions with
// Service.CreateSession too.
//
// auth is a service: its HTTP operations are in the subpackage authapi.
package auth

import (
	"context"

	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// Hasher hashes and verifies passwords, as password.Hasher does: auth
// takes the interface, so that tests can count the verifications.
type Hasher interface {
	// Hash returns the PHC string of a hash of pw.
	Hash(ctx context.Context, pw secret.Value) (secret.Value, error)
	// Verify reports whether pw is the password of hash, and whether
	// hash needs a rehash.
	Verify(ctx context.Context, pw, hash secret.Value) (match, rehash bool, err error)
	// VerifyDummy runs one full verification of pw that never matches,
	// for a sign-in with an unknown email address.
	VerifyDummy(ctx context.Context, pw secret.Value) error
}
