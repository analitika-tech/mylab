package kubernetes

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

// A context's requests collect the API server's warnings, once each and
// up to maxWarnings; a request without a collector logs them, as
// client-go's default does (K8S-11).
func TestWarnings(t *testing.T) {
	ctx, w := collectWarnings(t.Context())
	var h warningHandler
	h.HandleWarningHeaderWithContext(ctx, 299, "-", `would violate PodSecurity "restricted:latest": runAsNonRoot != true`)
	h.HandleWarningHeaderWithContext(ctx, 299, "-", `would violate PodSecurity "restricted:latest": runAsNonRoot != true`)
	h.HandleWarningHeaderWithContext(ctx, 199, "-", "another code")
	h.HandleWarningHeaderWithContext(ctx, 299, "-", "")
	if got := w.take(); !slices.Equal(got, []string{`would violate PodSecurity "restricted:latest": runAsNonRoot != true`}) {
		t.Errorf("the warnings are %q", got)
	}
	if got := w.take(); got != nil {
		t.Errorf("the warnings once taken are %q", got)
	}
	for i := range maxWarnings + 5 {
		h.HandleWarningHeaderWithContext(ctx, 299, "-", fmt.Sprint("warning ", i))
	}
	if got := w.take(); len(got) != maxWarnings {
		t.Errorf("%d warnings, want %d", len(got), maxWarnings)
	}
	h.HandleWarningHeaderWithContext(context.Background(), 299, "-", "logged")
}
