package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// Authenticator checks the bearer tokens of one kind, those with its prefix
// (DESIGN §6.1), and returns the principal that a valid one authenticates.
// The API has one for each prefix, and handlers never see tokens.
type Authenticator interface {
	// Authenticate returns the principal that token authenticates. An
	// invalid token is an apperr.Unauthenticated error, which the client
	// gets as a 401 with its code. The token is wiped when Authenticate
	// returns.
	Authenticate(ctx context.Context, token secret.Value) (request.Principal, error)
}

// AuthenticatorFunc is a function that's an Authenticator.
type AuthenticatorFunc func(ctx context.Context, token secret.Value) (request.Principal, error)

// Authenticate calls f.
func (f AuthenticatorFunc) Authenticate(ctx context.Context, token secret.Value) (request.Principal, error) {
	return f(ctx, token)
}

// validPrefix reports whether prefix is a token prefix: lowercase letters
// followed by an underscore, such as mls_.
func validPrefix(prefix string) bool {
	letters, ok := strings.CutSuffix(prefix, "_")
	if !ok || letters == "" {
		return false
	}
	for _, r := range letters {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return true
}

// The errors of the authentication middleware.
var (
	errMalformedAuthorization = apperr.New(apperr.Unauthenticated, "unauthenticated",
		`the Authorization header must be one "Bearer" and a token`)
	errInvalidToken = apperr.New(apperr.Unauthenticated, "unauthenticated",
		"the bearer token is invalid")
	errNoCredential = apperr.New(apperr.Unauthenticated, "unauthenticated",
		"the operation requires a bearer token")
	// errSessionRequired is a user who authenticated with a personal
	// access token, which a session-only operation refuses (LATER-01).
	errSessionRequired = apperr.New(apperr.Forbidden, CodeSessionRequired,
		"the operation requires a session: a personal access token can't manage its user's account")
	// errMFAEnrollmentRequired is a user without MFA while MFA is
	// required, who may only enroll (LATER-05).
	errMFAEnrollmentRequired = apperr.New(apperr.Forbidden, CodeMFAEnrollmentRequired,
		"MFA is required: add an authenticator app to your account first")
)

// authenticate is the first middleware. It sets the request's principal,
// from its bearer token, and refuses the principals that the operation
// doesn't admit. An invalid token is a 401 even for a public operation, so
// that a client learns that its token doesn't work.
func (a *API) authenticate(ctx huma.Context, next func(huma.Context)) {
	st := stateOf(ctx.Context())
	oc := opConfigOf(ctx.Operation())
	if oc == nil {
		// An operation registered with huma directly, which nothing
		// guards: refuse it rather than serve it unguarded.
		st.log.Error("an API operation wasn't registered with api.Register",
			"request_id", st.info.ID,
			"method", ctx.Operation().Method,
			"route", ctx.Operation().Path,
		)
		writeHumaProblem(ctx, internalProblem(""))
		return
	}
	p, err := a.principal(ctx)
	if err != nil {
		writeHumaProblem(ctx, toProblem(err))
		return
	}
	// The access log names the principal, even when it's refused below.
	st.info.Principal = p
	switch {
	case oc.sessionOnly && p.Kind == request.User && p.Method != request.MethodSession:
		writeHumaProblem(ctx, toProblem(errSessionRequired))
		return
	case a.cfg.MFARequired && p.Kind == request.User && !p.MFAEnabled && !p.MFADelegated && !oc.beforeMFA &&
		oc.permission != Public && admits(oc.permission, p.Kind):
		writeHumaProblem(ctx, toProblem(errMFAEnrollmentRequired))
		return
	case admits(oc.permission, p.Kind):
	case p.Kind == request.Anonymous:
		writeHumaProblem(ctx, toProblem(errNoCredential))
		return
	default:
		writeHumaProblem(ctx, toProblem(apperr.New(apperr.Forbidden, "forbidden",
			"the operation isn't available to a "+strings.ReplaceAll(p.Kind.String(), "_", " "))))
		return
	}
	next(huma.WithContext(ctx, request.NewContext(ctx.Context(), st.info)))
}

// principal returns the principal that the request's bearer token
// authenticates, and the anonymous principal for a request without an
// Authorization header.
func (a *API) principal(ctx huma.Context) (request.Principal, error) {
	values := headerValues(ctx, "Authorization")
	switch len(values) {
	case 0:
		return request.Principal{}, nil
	case 1:
	default:
		return request.Principal{}, errMalformedAuthorization
	}
	fields := strings.Fields(values[0])
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		return request.Principal{}, errMalformedAuthorization
	}
	token := fields[1]
	prefix, _, ok := strings.Cut(token, "_")
	if !ok {
		return request.Principal{}, errInvalidToken
	}
	auth, ok := a.cfg.Authenticators[prefix+"_"]
	if !ok || auth == nil {
		return request.Principal{}, errInvalidToken
	}
	secretToken := secret.FromString(token)
	defer secretToken.Wipe()
	p, err := auth.Authenticate(ctx.Context(), secretToken)
	if err != nil {
		return request.Principal{}, err
	}
	if p.Kind == request.Anonymous || p.ID == "" {
		return request.Principal{}, fmt.Errorf("api: the authenticator of %s_ tokens returned an invalid principal: kind %s, ID %q",
			prefix, p.Kind, p.ID)
	}
	return p, nil
}

// admits reports whether an operation with the permission admits principals
// of the kind. A permission of the catalog admits users, and the service
// checks that the user has it.
func admits(permission string, kind request.Kind) bool {
	switch permission {
	case Public:
		return true
	case Worker:
		return kind == request.Worker
	case JoinToken:
		return kind == request.JoinToken
	case JoinTokenOrAuthenticated:
		return kind == request.JoinToken || kind == request.User
	default: // Authenticated, or a permission of the catalog
		return kind == request.User
	}
}

// headerValues returns the values of the request's header called name, in
// order.
func headerValues(ctx huma.Context, name string) []string {
	var values []string
	ctx.EachHeader(func(n, v string) {
		if strings.EqualFold(n, name) {
			values = append(values, v)
		}
	})
	return values
}
