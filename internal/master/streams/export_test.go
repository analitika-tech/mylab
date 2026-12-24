package streams

import "context"

// Check checks the stream once, as the guard's watching does at each tick,
// and returns the reason to end it, or "" to let it go on.
func (g *Guard) Check(ctx context.Context) string {
	return g.check(ctx)
}
