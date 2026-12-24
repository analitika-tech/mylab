package kubernetes

import (
	"context"
	"slices"
	"sync"

	"k8s.io/client-go/rest"
)

// maxWarnings bounds the warnings that a call collects.
const maxWarnings = 20

// warnings collects what the API server warns of in the answers to the
// requests of a context, such as Pod Security's refusals of the pods of a
// workload that a dry run applies (K8S-11).
type warnings struct {
	mu   sync.Mutex
	list []string
}

// warningsKey is the context key of a request's warnings.
type warningsKey struct{}

// collectWarnings returns a context whose requests' warnings w collects.
func collectWarnings(ctx context.Context) (context.Context, *warnings) {
	w := &warnings{}
	return context.WithValue(ctx, warningsKey{}, w), w
}

// take returns the warnings collected so far, and forgets them.
func (w *warnings) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.list
	w.list = nil
	return out
}

// warningHandler hands the API server's warnings to the context's
// collector, if any, and logs them otherwise, as client-go does.
type warningHandler struct{}

// HandleWarningHeaderWithContext implements rest.WarningHandlerWithContext.
func (warningHandler) HandleWarningHeaderWithContext(ctx context.Context, code int, agent, text string) {
	w, ok := ctx.Value(warningsKey{}).(*warnings)
	if !ok {
		rest.WarningLogger{}.HandleWarningHeaderWithContext(ctx, code, agent, text)
		return
	}
	if code != 299 || text == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.list) < maxWarnings && !slices.Contains(w.list, text) {
		w.list = append(w.list, text)
	}
}
