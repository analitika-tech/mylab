package api

import (
	"fmt"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/master/request"
)

// RateLimit limits an operation's requests: Count per Per, for each client
// IP address or each principal.
type RateLimit struct {
	ratelimit.Limit
	// By says whose requests count together.
	By RateLimitKey
	// Shared names a limit that several operations share: the requests of
	// every operation with a RateLimit of the name count together, as the
	// tests of a registry's credentials do, saved or not. They must all
	// give it the same Limit and By. "" is the operation's own limit.
	Shared string
}

// RateLimitKey says whose requests a RateLimit counts together.
type RateLimitKey uint8

// The keys of rate limits.
const (
	// PerClientIP counts the requests from each client IP address. It's
	// the default.
	PerClientIP RateLimitKey = iota
	// PerPrincipal counts the requests of each principal, and the
	// anonymous ones of each client IP address.
	PerPrincipal
)

// String returns whose requests the key counts together, such as
// "principal".
func (k RateLimitKey) String() string {
	switch k {
	case PerClientIP:
		return "client IP address"
	case PerPrincipal:
		return "principal"
	}
	return fmt.Sprintf("RateLimitKey(%d)", uint8(k))
}

// limiter applies a RateLimit to an operation.
type limiter struct {
	*ratelimit.Limiter
	by RateLimitKey
}

// sharedLimiter is the limiter of a shared RateLimit, with the limit that
// the operations that share it give.
type sharedLimiter struct {
	limit RateLimit
	limiter
}

// limiterOf returns the limiter of the operation's rate limit: a new one,
// or, for a shared limit, the one that its operations share. It fails when
// another operation gives the shared limit another Limit or By.
func (a *API) limiterOf(rl RateLimit) (limiter, error) {
	if rl.Shared == "" {
		return limiter{Limiter: ratelimit.New(rl.Limit), by: rl.By}, nil
	}
	if s, ok := a.shared[rl.Shared]; ok {
		if s.limit != rl {
			return limiter{}, fmt.Errorf("the shared rate limit %q is %v for each %v elsewhere", rl.Shared, s.limit.Limit, s.limit.By)
		}
		return s.limiter, nil
	}
	s := sharedLimiter{limit: rl, limiter: limiter{Limiter: ratelimit.New(rl.Limit), by: rl.By}}
	a.shared[rl.Shared] = s
	return s.limiter, nil
}

// key returns the key of the request in the limiter.
func (l limiter) key(info request.Info) string {
	if l.by == PerPrincipal && info.Principal.Kind != request.Anonymous {
		return info.Principal.Kind.String() + ":" + info.Principal.ID
	}
	if !info.ClientIP.IsValid() {
		return "ip:unknown"
	}
	return "ip:" + info.ClientIP.String()
}

var errRateLimited = apperr.New(apperr.RateLimited, "rate_limited", "too many requests: try again later")

// rateLimit is the middleware that applies an operation's rate limits. A
// request refused by one limit has still counted against those before it.
func (a *API) rateLimit(ctx huma.Context, next func(huma.Context)) {
	oc := opConfigOf(ctx.Operation())
	if oc == nil || len(oc.limiters) == 0 {
		next(ctx)
		return
	}
	info := request.FromContext(ctx.Context())
	now := a.now()
	for _, l := range oc.limiters {
		if ok, retryAfter := l.AllowAt(l.key(info), now); !ok {
			writeHumaProblem(ctx, toProblem(errRateLimited.WithRetryAfter(retryAfter)))
			return
		}
	}
	next(ctx)
}
