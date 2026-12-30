// Package request holds what the master knows about the API request that a
// context serves: its ID, the client's IP address and user agent, and the
// principal that made it (DESIGN §5). The API puts it in the context of
// every request, and services read it from there, for authorization, audit
// and rate limits, without depending on the API.
package request

import (
	"context"
	"net/netip"
	"slices"
	"strconv"
	"time"
)

// Info describes an API request.
type Info struct {
	// ID is the request's ID: a UUIDv7, or the X-Request-ID of a trusted
	// proxy. Problems carry it as their instance, and the logs as
	// request_id.
	ID string
	// ClientIP is the client's address. It's the connection's peer, unless
	// the peer is a trusted proxy (MYLAB_TRUSTED_PROXIES), whose
	// X-Forwarded-For names the client. It's the zero Addr when the peer's
	// address doesn't parse.
	ClientIP netip.Addr
	// UserAgent is the User-Agent header, which the client chooses.
	UserAgent string
	// Principal is who made the request.
	Principal Principal
}

// Principal is who made a request: anonymous, or the holder of a valid
// credential. Which fields are set depends on the kind.
type Principal struct {
	Kind Kind
	// ID is the user's, the worker's or the join token's ID. It's empty
	// for an anonymous principal.
	ID string
	// Email is a user's email address.
	Email string
	// Method is how a user authenticated.
	Method Method
	// SessionID is the session of a user who authenticated with one.
	SessionID string
	// Token is the personal access token of a user who authenticated with
	// one (LATER-01): its ID, and what it limits the user to. It's nil for
	// any other principal.
	Token *Token
	// MFAEnabled is whether a user has MFA on (LATER-05), as of the request:
	// with MYLAB_MFA_REQUIRED, a user without it may only enroll.
	MFAEnabled bool
	// MFADelegated is whether the user's credential leaves MFA to an OpenID
	// Connect provider (LATER-06): a session of a sign-in through one, or a
	// device login or a personal access token that such a session approved
	// or created. MYLAB_MFA_REQUIRED doesn't have it enroll.
	MFADelegated bool
	// ProjectID is the project of a worker or a join token.
	ProjectID string
	// ServerID is a worker's server.
	ServerID string
}

// Kind is the kind of a principal. The zero Kind is Anonymous, so the zero
// Principal is anonymous.
type Kind uint8

// The kinds of principals.
const (
	// Anonymous is a request without a credential.
	Anonymous Kind = iota
	// User is a person, signed in with a session or a personal access
	// token.
	User
	// Worker is a registered worker, with its credential.
	Worker
	// JoinToken is a server that registers a worker with a join token.
	JoinToken
)

var kindNames = [...]string{
	Anonymous: "anonymous",
	User:      "user",
	Worker:    "worker",
	JoinToken: "join_token",
}

// String returns the kind's name, such as join_token.
func (k Kind) String() string {
	if int(k) < len(kindNames) {
		return kindNames[k]
	}
	return "Kind(" + strconv.Itoa(int(k)) + ")"
}

// Method is how a user authenticated.
type Method string

// The authentication methods of users.
const (
	// MethodSession is a session token (AUTH-03).
	MethodSession Method = "session"
	// MethodPAT is a personal access token (LATER-01).
	MethodPAT Method = "pat"
)

// Token is the personal access token that a user authenticated with, and
// its limits (LATER-01): a request that it authenticates may do only what
// the user may do now, what Permissions name, and, when ProjectIDs isn't
// nil, only in those projects.
type Token struct {
	// ID is the token's ID.
	ID string
	// Permissions are the permissions of the catalog that the token may
	// use, sorted.
	Permissions []string
	// ProjectIDs are the projects to which the token is limited, sorted,
	// or nil for every project that its user sees.
	ProjectIDs []string
	// ExpiresAt is when the token expires.
	ExpiresAt time.Time
}

// Allows reports whether the token may use the permission.
func (t *Token) Allows(permission string) bool {
	_, ok := slices.BinarySearch(t.Permissions, permission)
	return ok
}

// AllowsProject reports whether the token may act in the project with the
// ID: in every project without a list, and otherwise in those listed.
func (t *Token) AllowsProject(projectID string) bool {
	if t.ProjectIDs == nil {
		return true
	}
	_, ok := slices.BinarySearch(t.ProjectIDs, projectID)
	return ok
}

type infoKey struct{}

// NewContext returns a copy of ctx that carries info.
func NewContext(ctx context.Context, info Info) context.Context {
	return context.WithValue(ctx, infoKey{}, info)
}

// FromContext returns the Info that ctx carries. Without one, as for work
// that no request started, it's the zero Info: no ID, and an anonymous
// principal.
func FromContext(ctx context.Context) Info {
	info, _ := ctx.Value(infoKey{}).(Info)
	return info
}
