package orchestrator_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/orchestrator"
	"github.com/analitika-tech/myLab/protocol"
)

// previewer is a worker of a manager that serves swarm.preview_stack with
// h, besides the deploy.
func previewer(id, serverID string, h func(context.Context, json.RawMessage) (any, error)) *fakeWorker {
	w := worker(id, serverID, succeed)
	w.serves = append(w.serves, protocol.CmdSwarmPreviewStack)
	w.queries = map[string]func(context.Context, json.RawMessage) (any, error){protocol.CmdSwarmPreviewStack: h}
	return w
}

// answers is a preview that answers one unchanged service, and records the
// payload that it got.
func answers(got *json.RawMessage) func(context.Context, json.RawMessage) (any, error) {
	return func(_ context.Context, p json.RawMessage) (any, error) {
		*got = append(json.RawMessage(nil), p...)
		return protocol.StackPreview{Services: []protocol.ServicePreview{{Name: "hello_web", Action: protocol.PreviewUnchanged,
			Restart: protocol.RestartNo}}}, nil
	}
}

// failsWith is a preview that fails with the code.
func failsWith(code string) func(context.Context, json.RawMessage) (any, error) {
	return func(context.Context, json.RawMessage) (any, error) {
		return nil, protocol.Errorf(code, "the worker says %s", code)
	}
}

// A preview goes to the first manager whose worker serves
// swarm.preview_stack and confirms that it's a manager, with its payload as
// it is, and returns its answer; a worker that doesn't serve it isn't a
// candidate, and not_manager is retried once, on the next candidate.
func TestPreview(t *testing.T) {
	payload := json.RawMessage(`{"stack":"hello","compose":"services: {}\n"}`)
	var got json.RawMessage
	t.Run("the first that serves it", func(t *testing.T) {
		old := worker("w1", "s1", succeed) // a manager's worker without the command
		s, _ := cluster(t, old, previewer("w2", "s2", answers(&got)))
		p, err := s.Preview(t.Context(), "p", payload)
		if err != nil || len(p.Services) != 1 || p.Services[0].Name != "hello_web" || string(got) != string(payload) {
			t.Errorf("the preview is %+v, %v; the worker got %s", p, err, got)
		}
	})
	t.Run("not_manager, then another", func(t *testing.T) {
		s, _ := cluster(t, previewer("w1", "s1", failsWith(protocol.CodeNotManager)), previewer("w2", "s2", answers(&got)))
		if p, err := s.Preview(t.Context(), "p", payload); err != nil || len(p.Services) != 1 {
			t.Errorf("the preview is %+v, %v", p, err)
		}
	})
	t.Run("a manager that isn't one any more", func(t *testing.T) {
		w1 := previewer("w1", "s1", answers(&got))
		w1.control = false
		s, _ := cluster(t, w1)
		if _, err := s.Preview(t.Context(), "p", payload); !errors.Is(err, orchestrator.ErrClusterUnavailable) {
			t.Errorf("the preview ended with %v", err)
		}
	})
	for code, want := range map[string]func(error) bool{
		protocol.CodeBadRequest: func(err error) bool {
			pe, ok := errors.AsType[*protocol.Error](err)
			return ok && pe.Code == protocol.CodeBadRequest
		},
		protocol.CodeDockerError: func(err error) bool {
			ae, ok := errors.AsType[*apperr.Error](err)
			return ok && ae.Code == orchestrator.CodeClusterUnavailable && ae.Message != ""
		},
		protocol.CodeDeadlineExceeded: func(err error) bool { return errors.Is(err, orchestrator.ErrWorkerTimeout) },
	} {
		t.Run(code, func(t *testing.T) {
			s, _ := cluster(t, previewer("w1", "s1", failsWith(code)), previewer("w2", "s2", answers(&got)))
			if _, err := s.Preview(t.Context(), "p", payload); !want(err) {
				t.Errorf("the preview ended with %v", err)
			}
		})
	}
	t.Run("only older workers", func(t *testing.T) {
		s, _ := cluster(t, worker("w1", "s1", succeed))
		_, err := s.Preview(t.Context(), "p", payload)
		if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != orchestrator.CodeClusterUnavailable ||
			!strings.Contains(ae.Message, "worker-install") {
			t.Errorf("the preview ended with %v", err)
		}
	})
	t.Run("no candidate", func(t *testing.T) {
		s, _ := cluster(t)
		if _, err := s.Preview(t.Context(), "p", payload); !errors.Is(err, orchestrator.ErrClusterUnavailable) {
			t.Errorf("the preview ended with %v", err)
		}
	})
}
