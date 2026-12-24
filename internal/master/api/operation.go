package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
)

// The x-permission values that aren't permissions of the catalog (DESIGN
// §5). Each admits principals of some kinds, and the API refuses the others:
// an anonymous one with a 401, and one of another kind with a 403.
const (
	// Public admits anyone, even without a credential.
	Public = "public"
	// Authenticated admits any signed-in user.
	Authenticated = "authenticated"
	// Worker admits registered workers.
	Worker = "worker"
	// JoinToken admits the holders of a join token.
	JoinToken = "join_token"
	// JoinTokenOrAuthenticated admits the holders of a join token and
	// signed-in users.
	JoinTokenOrAuthenticated = "join_token_or_authenticated" //nolint:gosec // G101: a permission's name, not a credential.
)

// permissionExtension is the OpenAPI extension that declares an operation's
// permission.
const permissionExtension = "x-permission"

// sessionOnlyExtension is the OpenAPI extension that marks the operations
// that only a session may call (LATER-01): those that manage the caller's
// account and credentials.
const sessionOnlyExtension = "x-session-only"

// CodeSessionRequired is the code of the 403 that a session-only operation
// answers a user who authenticated with a personal access token.
const CodeSessionRequired = "session_required"

// beforeMFAExtension is the OpenAPI extension that marks the operations
// that a user without MFA may call while MYLAB_MFA_REQUIRED is on
// (LATER-05): their account, enrolling, and signing out.
const beforeMFAExtension = "x-before-mfa-enrollment"

// CodeMFAEnrollmentRequired is the code of the 403 that every other
// operation answers such a user.
const CodeMFAEnrollmentRequired = "mfa_enrollment_required"

// restOfPathExtension is the OpenAPI extension that names the parameter of
// an operation with RestOfPath, which takes the rest of the path.
const restOfPathExtension = "x-rest-of-path"

// catalogPermission is the form of a permission of the catalog (DESIGN
// §7.1), such as servers.read: two parts, or three, as
// alerts.checks.manage (ALR-04).
var catalogPermission = regexp.MustCompile(`^[a-z][a-z_]*(\.[a-z][a-z_]*){1,2}$`)

// The defaults of an operation's limits on its request body.
const (
	// DefaultMaxBodyBytes is the size limit of a request body, unless the
	// operation sets its own, as those that take a stack or a playbook do.
	DefaultMaxBodyBytes = 1 << 20
	// defaultBodyReadTimeout is how long a request body may take to
	// arrive, as in huma.
	defaultBodyReadTimeout = 5 * time.Second
)

// Operation is an API operation: huma's description of it, and what the API
// needs to apply the conventions of DESIGN §5.
type Operation struct {
	huma.Operation
	// Permission is the x-permission that the operation requires: a
	// permission of the catalog (DESIGN §7.1), such as servers.read, or
	// one of Public, Authenticated, Worker, JoinToken and
	// JoinTokenOrAuthenticated. A catalog permission admits users, and the
	// service checks that the user has the permission.
	Permission string
	// RateLimits limit the operation's requests. A request over any of
	// them gets a 429, with Retry-After.
	RateLimits []RateLimit
	// Idempotent makes the operation accept an Idempotency-Key header
	// (DESIGN §5). A request with a key that the principal used within
	// idempotency.TTL gets the first response again rather than running
	// again, when it has the same content; otherwise a 422. Operations that
	// take a multipart body can't be idempotent.
	Idempotent bool
	// Text, for an SSE operation, says what the plain text holds that the
	// operation answers in place of a stream, when ServeText serves it,
	// such as a run's stored output for ?format=text. The response is
	// documented as text/plain too.
	Text string
	// RestOfPath makes the path's last parameter, with which the path
	// ends, take the rest of the path, slashes and all, such as a docs
	// page's guides/deploy-a-stack. The OpenAPI document shows it as any
	// other parameter, whose slashes a client may send as they are, or
	// escaped as %2F, and names it in the operation's x-rest-of-path, for
	// the tools that match requests to operations, such as the end-to-end
	// suite's coverage.
	RestOfPath bool
	// SessionOnly makes the operation refuse a user who authenticated with
	// a personal access token, with a 403 session_required, as the OpenAPI
	// document's x-session-only says (LATER-01): a token can't manage its
	// user's account, such as their sessions, their tokens, their password
	// and their personal settings, nor turn itself into a session.
	SessionOnly bool
	// BeforeMFAEnrollment admits a user without MFA while MFA is required
	// (Config.MFARequired), as the OpenAPI document's
	// x-before-mfa-enrollment says (LATER-05). Every other operation that
	// admits users refuses them with a 403 mfa_enrollment_required until
	// they enroll.
	BeforeMFAEnrollment bool
	// ClusterType is the cluster type of the projects whose endpoint the
	// operation is, ClusterSwarm or ClusterKubernetes, which the OpenAPI
	// document gives as x-cluster-type (K8S-01): a project of the other
	// type refuses it with 422 cluster_type_mismatch, before anything
	// else. Empty is an operation for both, or for no project.
	ClusterType string
}

// opConfig is what the middlewares need to know about an operation.
// Register keeps it in the operation's huma Metadata.
type opConfig struct {
	permission  string
	sessionOnly bool
	beforeMFA   bool
	limiters    []limiter
	idempotent  bool
	// clusterType is the operation's x-cluster-type, or "".
	clusterType string
	// pathParams are the names of the parameters in the path, in order.
	pathParams []string
}

// metadataKey is the key of an operation's opConfig in its huma Metadata.
const metadataKey = "github.com/analitika-tech/mylab/internal/master/api"

// opConfigOf returns the opConfig of op, or nil when Register didn't
// register op.
func opConfigOf(op *huma.Operation) *opConfig {
	oc, _ := op.Metadata[metadataKey].(*opConfig)
	return oc
}

// Register adds the operation to the API, served by the handler, which
// returns domain types and application errors (package apperr). Register
// documents the operation in the OpenAPI document, with x-permission, the
// bearer security scheme unless it's Public, and the errors that the API
// itself may answer with. An operation whose output is SSEOutput is
// documented as a stream of server-sent events (ServeSSE), and one whose
// output is UpgradeOutput as a switch to a WebSocket (Upgrade). One whose
// output is a DocumentOutput is documented as answering JSON and Markdown.
//
// It sets the operation's MaxBodyBytes to DefaultMaxBodyBytes when it's 0.
//
// It panics when the operation breaks a convention: when it has no valid
// permission (one of the special values, or a permission of the catalog;
// under ProjectPath a project permission, and elsewhere no project
// permission), a path outside BasePath, a path parameter that isn't
// snake_case or is a bare {id} (name them after the resource, such as
// {project_id}), a negative MaxBodyBytes, an invalid rate limit, a shared
// rate limit that another operation gives another limit, is both Public
// and Idempotent, since only a principal can own an idempotency key, is an
// SSE operation without a description, which lists its events, isn't an
// SSE operation and has Text, has RestOfPath and a path that doesn't end
// with a parameter, or has a ClusterType that isn't ClusterSwarm or
// ClusterKubernetes, or on a path outside ProjectPath.
func Register[I, O any](a *API, op Operation, handler func(context.Context, *I) (*O, error)) {
	hop := op.Operation
	fail := func(format string, args ...any) {
		panic(fmt.Sprintf("api: %s %s: %s", hop.Method, hop.Path, fmt.Sprintf(format, args...)))
	}
	if err := checkPermission(hop.Path, op.Permission); err != nil {
		fail("%v", err)
	}
	if err := checkClusterType(hop.Path, op.ClusterType); err != nil {
		fail("%v", err)
	}
	if !strings.HasPrefix(hop.Path, BasePath+"/") {
		fail("the path isn't under %s/", BasePath)
	}
	params, err := pathParams(hop.Path)
	if err != nil {
		fail("%v", err)
	}
	switch {
	case hop.MaxBodyBytes < 0:
		fail("MaxBodyBytes is negative: request bodies must have a limit")
	case hop.MaxBodyBytes == 0:
		hop.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if hop.BodyReadTimeout == 0 {
		hop.BodyReadTimeout = defaultBodyReadTimeout
	}
	if op.Idempotent && op.Permission == Public {
		fail("a public operation can't be idempotent: idempotency keys belong to principals")
	}
	if op.SessionOnly && (op.Permission == Public || !admits(op.Permission, request.User)) {
		fail("a session-only operation needs a session: its permission is %s, which doesn't need one", op.Permission)
	}
	if op.RestOfPath && (len(params) == 0 || !strings.HasSuffix(hop.Path, "/{"+params[len(params)-1]+"}")) {
		fail("RestOfPath needs a path that ends with a parameter")
	}
	if reflect.TypeFor[O]() == reflect.TypeFor[UpgradeOutput]() {
		documentUpgrade(&hop)
	}
	if reflect.TypeFor[O]() == reflect.TypeFor[SSEOutput]() {
		documentSSE(&hop, op.Text, a.huma.OpenAPI().Components.Schemas)
	} else if op.Text != "" {
		fail("only an SSE operation answers plain text in place of a stream")
	}

	var out O
	if d, ok := any(out).(documented); ok {
		d.document(&hop, a.huma.OpenAPI().Components.Schemas)
	}

	if op.BeforeMFAEnrollment && (op.Permission == Public || !admits(op.Permission, request.User)) {
		fail("only an operation for users can be marked BeforeMFAEnrollment: its permission is %s", op.Permission)
	}
	oc := &opConfig{permission: op.Permission, sessionOnly: op.SessionOnly, beforeMFA: op.BeforeMFAEnrollment,
		idempotent:  op.Idempotent,
		clusterType: op.ClusterType, pathParams: params}
	for _, rl := range op.RateLimits {
		if rl.By != PerClientIP && rl.By != PerPrincipal {
			fail("invalid rate limit key %d", rl.By)
		}
		if !rl.Valid() {
			fail("invalid limit %v: it must allow a request in a positive time", rl.Limit)
		}
		l, err := a.limiterOf(rl)
		if err != nil {
			fail("%v", err)
		}
		oc.limiters = append(oc.limiters, l)
	}

	hop.Extensions = maps.Clone(hop.Extensions)
	if hop.Extensions == nil {
		hop.Extensions = map[string]any{}
	}
	hop.Extensions[permissionExtension] = op.Permission
	if op.SessionOnly {
		hop.Extensions[sessionOnlyExtension] = true
	}
	if op.BeforeMFAEnrollment {
		hop.Extensions[beforeMFAExtension] = true
	}
	if op.ClusterType != "" {
		hop.Extensions[clusterTypeExtension] = op.ClusterType
	}
	if op.RestOfPath {
		hop.Extensions[restOfPathExtension] = params[len(params)-1]
	}
	hop.Metadata = maps.Clone(hop.Metadata)
	if hop.Metadata == nil {
		hop.Metadata = map[string]any{}
	}
	hop.Metadata[metadataKey] = oc

	// The errors that the API itself may answer with. huma adds a 422 for
	// an operation with parameters or a body.
	errs := slices.Clone(hop.Errors)
	if op.Permission != Public {
		if hop.Security == nil {
			hop.Security = []map[string][]string{{bearerAuth: {}}}
		}
		errs = append(errs, http.StatusUnauthorized, http.StatusForbidden)
	}
	if len(op.RateLimits) > 0 {
		errs = append(errs, http.StatusTooManyRequests)
	}
	if op.Idempotent {
		errs = append(errs, http.StatusConflict, http.StatusUnprocessableEntity)
		hop.Parameters = append(slices.Clip(hop.Parameters), &huma.Param{
			Name: idempotencyKeyHeader,
			In:   "header",
			Description: "A key, chosen by the client, that makes retries safe. A retry with the same key and the same " +
				"content within 24 hours gets the first response again, with Idempotent-Replayed: true, rather than " +
				"running again. Reusing the key for other content is a 422 idempotency_key_reused, and retrying " +
				"while the first request is still running a 409 idempotency_key_in_progress.",
			Schema: &huma.Schema{Type: huma.TypeString, MinLength: new(1), MaxLength: new(maxIdempotencyKeyLen)},
		})
	}
	errs = append(errs, http.StatusInternalServerError)
	slices.Sort(errs)
	hop.Errors = slices.Compact(errs)

	// huma registers the route while Register runs, through routeMux.
	if op.RestOfPath {
		a.restOfPath = hop.Method + " " + hop.Path
		defer func() { a.restOfPath = "" }()
	}
	huma.Register(a.huma, hop, func(ctx context.Context, in *I) (*O, error) {
		out, err := handler(ctx, in)
		if err != nil {
			return nil, toProblem(err)
		}
		return out, nil
	})
}

// routeMux is the mux on which huma's adapter registers the operations'
// routes. The route of an operation with RestOfPath, which Register is
// registering, ends with a wildcard, {name...}, which ServeMux matches with
// the rest of the path.
type routeMux struct {
	*http.ServeMux
	api *API
}

func (m routeMux) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	if m.api.restOfPath != "" && pattern == m.api.restOfPath {
		pattern = strings.TrimSuffix(pattern, "}") + "...}"
	}
	m.ServeMux.HandleFunc(pattern, handler)
}

// inProject reports whether the path is ProjectPath or under it.
func inProject(path string) bool {
	return path == ProjectPath || strings.HasPrefix(path, ProjectPath+"/")
}

// ProjectPath is the path of a project. The operations on it, and on the
// paths under it, declare a project permission.
const ProjectPath = BasePath + "/projects/{project_id}"

// checkPermission returns an error when p isn't a valid x-permission for an
// operation on the path: the operations on ProjectPath and under it declare
// a project permission of the catalog (DESIGN §7.1), and the others a
// platform permission or one of the special values.
func checkPermission(path, p string) error {
	inProject := inProject(path)
	switch p {
	case "":
		return errors.New("no permission: every operation declares one (DESIGN §5)")
	case Public:
		// A public operation under ProjectPath authenticates by a secret
		// in its path, which its service checks, as a service's webhook
		// does (DEP-07).
		return nil
	case Authenticated, Worker, JoinToken, JoinTokenOrAuthenticated:
		if inProject {
			return fmt.Errorf("%s isn't a project permission, which the operations under %s declare", p, ProjectPath)
		}
		return nil
	}
	if !strings.Contains(p, ".") {
		return fmt.Errorf("unknown permission %q: not one of %s, %s, %s, %s and %s",
			p, Public, Authenticated, Worker, JoinToken, JoinTokenOrAuthenticated)
	}
	if !catalogPermission.MatchString(p) {
		return fmt.Errorf("invalid permission %q: catalog permissions are like servers.read", p)
	}
	def, ok := rbac.Lookup(rbac.Permission(p))
	switch {
	case !ok:
		return fmt.Errorf("unknown permission %q: the catalog doesn't have it (DESIGN §7.1)", p)
	case inProject && def.Scope != rbac.ScopeProject:
		return fmt.Errorf("%s is a %s permission, but the operations under %s declare a project permission", p, def.Scope, ProjectPath)
	case !inProject && def.Scope != rbac.ScopePlatform:
		return fmt.Errorf("%s is a %s permission, which only the operations under %s declare", p, def.Scope, ProjectPath)
	}
	return nil
}

// snakeCase is the form of a path parameter's name.
var snakeCase = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)

// pathParams returns the names of the parameters in path, in order. It
// fails when one isn't snake_case.
func pathParams(path string) ([]string, error) {
	var names []string
	rest := path
	for {
		_, after, ok := strings.Cut(rest, "{")
		if !ok {
			return names, nil
		}
		name, after, ok := strings.Cut(after, "}")
		if !ok {
			return nil, errors.New("a path parameter has no closing }")
		}
		if !snakeCase.MatchString(name) {
			return nil, fmt.Errorf("the path parameter {%s} isn't snake_case, as {project_id} is", name)
		}
		if name == "id" {
			return nil, errors.New("the path parameter {id} doesn't name its resource, as {project_id} does")
		}
		names = append(names, name)
		rest = after
	}
}

// SessionOnly reports whether the operation of an OpenAPI document is
// session-only: whether its x-session-only is true.
func SessionOnly(op *huma.Operation) bool {
	v, _ := op.Extensions[sessionOnlyExtension].(bool)
	return v
}

// BeforeMFAEnrollment reports whether the operation of an OpenAPI document
// admits a user who must enroll in MFA first: whether its
// x-before-mfa-enrollment is true.
func BeforeMFAEnrollment(op *huma.Operation) bool {
	v, _ := op.Extensions[beforeMFAExtension].(bool)
	return v
}

// CheckPermissions reports the operations of the OpenAPI document that don't
// declare a valid x-permission: one of the special values, or a permission
// of the catalog (DESIGN §7.1) of the path's scope. The operations on
// ProjectPath and under it declare a project permission, and the others a
// platform permission or a special value. Register declares a valid one on
// every operation it registers, so a test of the API with all its
// operations catches those that bypassed it.
func CheckPermissions(doc *huma.OpenAPI) error {
	var errs []error
	for _, path := range slices.Sorted(maps.Keys(doc.Paths)) {
		item := doc.Paths[path]
		for _, mo := range []struct {
			method string
			op     *huma.Operation
		}{
			{http.MethodGet, item.Get},
			{http.MethodPut, item.Put},
			{http.MethodPost, item.Post},
			{http.MethodDelete, item.Delete},
			{http.MethodOptions, item.Options},
			{http.MethodHead, item.Head},
			{http.MethodPatch, item.Patch},
			{http.MethodTrace, item.Trace},
		} {
			if mo.op == nil {
				continue
			}
			v, ok := mo.op.Extensions[permissionExtension]
			if !ok {
				errs = append(errs, fmt.Errorf("%s %s: no %s", mo.method, path, permissionExtension))
				continue
			}
			p, ok := v.(string)
			if !ok {
				errs = append(errs, fmt.Errorf("%s %s: %s is a %T, not a string", mo.method, path, permissionExtension, v))
				continue
			}
			if err := checkPermission(path, p); err != nil {
				errs = append(errs, fmt.Errorf("%s %s: %w", mo.method, path, err))
			}
		}
	}
	return errors.Join(errs...)
}
