// Package streams guards the master's long-lived streams, SSE and WebSocket
// (DESIGN §5): it checks the Origin of the requests that open them, limits
// how many a user has open at once, and watches each one, which it ends
// when its session, its user, its permission or its project goes away.
//
// An operation that opens a stream checks the request's permission as it
// checks any other's, then the Origin (Service.CheckOrigin), then opens a
// guard (Service.Open), which may refuse the stream, all before the stream
// starts. Once it has started, the guard watches it (Guard.Watch) until it
// ends, when the stream closes the guard (Guard.Close).
package streams

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/auth"
	"github.com/analitika-tech/myLab/internal/master/config"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/users"
)

const (
	// MaxPerUser is how many guarded streams a user may have open at once.
	MaxPerUser = 20
	// CheckEvery is how often a guard checks its stream.
	CheckEvery = time.Minute
)

// The reasons for which a guard ends a stream, which the stream sends in
// its closed event.
const (
	// SessionEnded: the session or the personal access token that opened
	// the stream ended, or its user is no longer active.
	SessionEnded = "session_ended"
	// PermissionRevoked: the user no longer holds the stream's permission
	// in its project.
	PermissionRevoked = "permission_revoked"
	// ProjectDeleted: the stream's project was deleted.
	ProjectDeleted = "project_deleted"
)

// The errors that refuse a stream.
var (
	// ErrOriginNotAllowed is a request whose Origin isn't allowed to open
	// a stream: neither the master's own, nor one of
	// MYLAB_ALLOWED_ORIGINS.
	ErrOriginNotAllowed = apperr.New(apperr.Forbidden, "origin_not_allowed",
		"the request's Origin isn't allowed to open a stream")
	// ErrStreamLimitReached is a user's stream beyond the MaxPerUser that
	// they have open.
	ErrStreamLimitReached = apperr.New(apperr.RateLimited, "stream_limit_reached",
		fmt.Sprintf("you have %d streams open, the most at once: close one first", MaxPerUser))
)

// Service guards the streams. It's safe for concurrent use.
type Service struct {
	sessions *auth.Service
	// tokens checks the personal access tokens: nil ends every stream
	// that a token opened at its first check.
	tokens  Tokens
	rbac    *rbac.Service
	origins map[string]bool
	log     *slog.Logger

	mu sync.Mutex
	// open counts the open guards of each user, by their ID.
	open map[string]int
	// byProject holds the open guards of each project, by its ID.
	byProject map[string]map[*Guard]struct{}
}

// New returns a Service that checks sessions with sessions, and
// permissions with roles, and allows the browser origins, as
// config.Config.Origins returns them.
func New(sessions *auth.Service, roles *rbac.Service, origins []string, log *slog.Logger) *Service {
	s := &Service{
		sessions:  sessions,
		rbac:      roles,
		origins:   map[string]bool{},
		log:       log,
		open:      map[string]int{},
		byProject: map[string]map[*Guard]struct{}{},
	}
	for _, o := range origins {
		s.origins[o] = true
	}
	return s
}

// Tokens checks that a personal access token still authenticates
// (LATER-01): pats.Service. An Unauthenticated error, such as for a token
// that's revoked or expired, ends the stream.
type Tokens interface {
	Check(ctx context.Context, tokenID string) error
}

// SetTokens sets what checks the personal access tokens of the streams
// that they open. It's set before the API serves.
func (s *Service) SetTokens(t Tokens) {
	s.tokens = t
}

// CheckOrigin checks the Origin header of a request that opens a stream:
// it returns ErrOriginNotAllowed unless it's empty, as from curl or the
// CLI, which send none, or it's an allowed origin. A browser sends one with
// every request that opens a stream, so a page of another site can't open
// one with the user's credentials. null, which a sandboxed page or a file
// sends, isn't allowed.
func (s *Service) CheckOrigin(origin string) error {
	if origin == "" {
		return nil
	}
	if o, err := config.ParseOrigin(origin); err == nil && s.origins[o] {
		return nil
	}
	return ErrOriginNotAllowed
}

// Open opens a guard of a stream of the request that ctx carries, which
// must be a user's: of the project with the ID, which needs the project
// permission p there, or, with "" for both, of no project, for a stream
// that checks the permission of each event that it sends, such as the
// events stream. It returns ErrStreamLimitReached when the user has
// MaxPerUser guards open already.
//
// The caller has checked the permission already, as the request's own.
// The guard counts toward the user's streams until it's closed, which the
// stream does when it ends, and which happens anyway once ctx is done: the
// request ended, or the client went away.
func (s *Service) Open(ctx context.Context, projectID string, p rbac.Permission) (*Guard, error) {
	pr := request.FromContext(ctx).Principal
	if pr.Kind != request.User {
		return nil, fmt.Errorf("streams: a guard of a stream of a %s: only users' streams are guarded", pr.Kind)
	}
	if (projectID == "") != (p == "") {
		return nil, errors.New("streams: a guard has both a project and a permission, or neither")
	}
	if def, ok := rbac.Lookup(p); p != "" && (!ok || def.Scope != rbac.ScopeProject) {
		return nil, fmt.Errorf("streams: a guard under %q, which isn't a project permission of the catalog", p)
	}
	g := &Guard{
		s:          s,
		principal:  pr,
		userID:     pr.ID,
		sessionID:  pr.SessionID,
		projectID:  projectID,
		permission: p,
		closed:     make(chan struct{}),
	}

	s.mu.Lock()
	if s.open[g.userID] >= MaxPerUser {
		s.mu.Unlock()
		return nil, ErrStreamLimitReached
	}
	s.open[g.userID]++
	if projectID != "" {
		if s.byProject[projectID] == nil {
			s.byProject[projectID] = map[*Guard]struct{}{}
		}
		s.byProject[projectID][g] = struct{}{}
	}
	s.mu.Unlock()

	context.AfterFunc(ctx, g.Close)
	return g, nil
}

// ProjectDeleted ends every guarded stream of the project with the ID, with
// ProjectDeleted. It's the project deletion hook of the streams
// (projects.DeletionHook).
func (s *Service) ProjectDeleted(_ context.Context, projectID string) {
	s.mu.Lock()
	guards := slices.Collect(maps.Keys(s.byProject[projectID]))
	s.mu.Unlock()
	for _, g := range guards {
		g.stop(ProjectDeleted)
	}
}

// Guard watches one stream of a user.
type Guard struct {
	s *Service
	// principal is who opened the stream: its permission is checked with
	// the limits of their personal access token, when they used one.
	principal  request.Principal
	userID     string
	sessionID  string
	projectID  string
	permission rbac.Permission

	closeOnce sync.Once
	closed    chan struct{}

	// mu guards end, which ends the stream, and reason, the reason for
	// which the guard ended it, once it has.
	mu     sync.Mutex
	end    func(reason string)
	reason string
}

// Watch starts watching the stream, until ctx is done or the guard is
// closed. Every CheckEvery, it checks that the session that opened the
// stream is still valid (auth.Service.CheckSession), which counts as its
// activity, or the personal access token that opened it (Tokens), or, for
// a user who signed in with neither, that they're still active; and that
// the user still holds the guard's permission in its project, within their
// token's limits (rbac.Service.HoldsAs). When a check fails, or the project is
// deleted, it calls end, once, with the reason: SessionEnded,
// PermissionRevoked or ProjectDeleted. end must be quick, such as
// api.SSE.Close.
//
// A check that can't be made, such as when the database fails, is logged,
// and made again at the next tick: the stream goes on meanwhile.
//
// Watch returns at once, and is called once per guard.
func (g *Guard) Watch(ctx context.Context, end func(reason string)) {
	g.mu.Lock()
	g.end = end
	reason := g.reason
	g.mu.Unlock()
	if reason != "" {
		// The project was deleted before the stream started.
		end(reason)
		return
	}
	go g.watch(ctx)
}

func (g *Guard) watch(ctx context.Context) {
	t := time.NewTicker(CheckEvery)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			if reason := g.check(ctx); reason != "" {
				g.stop(reason)
				return
			}
		case <-ctx.Done():
			return
		case <-g.closed:
			return
		}
	}
}

// check checks the stream once, and returns the reason to end it, or "" to
// let it go on.
func (g *Guard) check(ctx context.Context) string {
	switch {
	case g.sessionID != "":
		err := g.s.sessions.CheckSession(ctx, g.sessionID)
		if errors.Is(err, auth.ErrSessionInvalid) {
			return SessionEnded
		}
		if err != nil {
			g.failed(ctx, "the session", err)
			return ""
		}
	case g.principal.Token != nil:
		if g.s.tokens == nil {
			return SessionEnded
		}
		err := g.s.tokens.Check(ctx, g.principal.Token.ID)
		if apperr.Is(err, apperr.Unauthenticated) {
			return SessionEnded
		}
		if err != nil {
			g.failed(ctx, "the token", err)
			return ""
		}
	default:
		e, err := g.s.rbac.Resolve(ctx, g.userID)
		switch {
		case apperr.Is(err, apperr.NotFound):
			return SessionEnded
		case err != nil:
			g.failed(ctx, "the user", err)
			return ""
		case e.Status != users.Active:
			return SessionEnded
		}
	}
	if g.projectID == "" {
		return ""
	}
	holds, err := g.s.rbac.HoldsAs(ctx, g.principal, g.permission, g.projectID)
	if err != nil {
		g.failed(ctx, "the permission", err)
		return ""
	}
	if !holds {
		return PermissionRevoked
	}
	return ""
}

// failed logs a check that couldn't be made, unless the stream ended.
func (g *Guard) failed(ctx context.Context, what string, err error) {
	if ctx.Err() != nil {
		return
	}
	g.s.log.Warn("can't check a stream: it goes on until the next check",
		"what", what, "user_id", g.userID, "project_id", g.projectID, "error", err.Error())
}

// stop ends the stream for the reason, unless the guard ended it already:
// it calls end when Watch has set it, and Watch calls it otherwise.
func (g *Guard) stop(reason string) {
	g.mu.Lock()
	if g.reason != "" {
		g.mu.Unlock()
		return
	}
	g.reason = reason
	end := g.end
	g.mu.Unlock()
	if end != nil {
		end(reason)
	}
}

// Close closes the guard: the stream no longer counts toward its user's,
// and the watching stops. It may be called more than once.
func (g *Guard) Close() {
	g.closeOnce.Do(func() {
		close(g.closed)
		s := g.s
		s.mu.Lock()
		defer s.mu.Unlock()
		s.open[g.userID]--
		if s.open[g.userID] <= 0 {
			delete(s.open, g.userID)
		}
		if g.projectID != "" {
			delete(s.byProject[g.projectID], g)
			if len(s.byProject[g.projectID]) == 0 {
				delete(s.byProject, g.projectID)
			}
		}
	})
}
