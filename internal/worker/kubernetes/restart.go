package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/analitika-tech/myLab/internal/worker/driver"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// restartCommand is k8s.restart_workload (DEP-12).
func (d *Driver) restartCommand() driver.Command {
	return driver.Command{Name: protocol.CmdK8sRestartWorkload, Register: func(m *mux.Mux) {
		mux.HandleStream(m, protocol.K8sRestartWorkload, d.restartWorkload)
	}}
}

// restartWorkload serves k8s.restart_workload, as kubectl rollout restart
// does it: it reads the workload from the API server, never a cache,
// checks that the resource deployed it, sets its pod template's
// AnnotationRestartedAt to the time, as FieldManagerRestart, forcing, of a
// partial object, so that a deploy's fields stay the deploy's, and waits
// for the rollout, as a deploy does.
func (d *Driver) restartWorkload(ctx context.Context, req protocol.KubeRestartRequest,
	items mux.Items[protocol.DeployOutput]) (protocol.KubeRestartEnd, error) {
	clients, _, _, mask, err := d.current()
	if err != nil {
		return protocol.KubeRestartEnd{}, err
	}
	if err := checkNames(req.Namespace, req.Name, ""); err != nil {
		return protocol.KubeRestartEnd{}, err
	}
	lower := strings.ToLower(req.Kind)
	gvr, ok := refreshKinds[lower]
	if !ok || req.Name == "" || req.ResourceID == "" {
		return protocol.KubeRestartEnd{}, protocol.Errorf(protocol.CodeBadRequest,
			"a restart takes a Deployment, StatefulSet or DaemonSet of a resource, by its name")
	}
	id := protocol.KubeObjectID{Group: "apps", Kind: kindNames[lower], Namespace: req.Namespace, Name: req.Name}
	out := func(format string, args ...any) error {
		return items.Send(protocol.DeployOutput{Text: mask.MaskString(fmt.Sprintf(format, args...)) + "\n"})
	}
	fail := func(err error) (protocol.KubeRestartEnd, error) {
		if ctx.Err() != nil {
			return protocol.KubeRestartEnd{}, ctx.Err()
		}
		if pe, ok := errors.AsType[*protocol.Error](err); ok {
			return protocol.KubeRestartEnd{}, protocol.Errorf(pe.Code, "%s", mask.MaskString(pe.Message))
		}
		return protocol.KubeRestartEnd{}, apiError(err, mask, id.String())
	}

	if _, err := d.refreshTarget(ctx, clients, gvr, id, req.ResourceID); err != nil {
		return fail(err)
	}
	at := time.Now().UTC().Format(time.RFC3339)
	d.opts.Log.Info("restarting a workload", "resource_id", req.ResourceID, "workload", id.String())
	if _, err := clients.Dynamic.Resource(gvr).Namespace(id.Namespace).Apply(ctx, id.Name, restartPatch(id, at),
		metav1.ApplyOptions{FieldManager: protocol.FieldManagerRestart, Force: true}); err != nil {
		return fail(err)
	}
	if err := out("%s: restarting its pods: %s set to %s", id, protocol.AnnotationRestartedAt, at); err != nil {
		return fail(err)
	}
	if err := d.wait(ctx, clients, []object{{gvr: gvr, id: id}}, out); err != nil {
		return fail(err)
	}
	if err := out("%s: restarted", id); err != nil {
		return fail(err)
	}
	return protocol.KubeRestartEnd{RestartedAt: at}, nil
}

// restartPatch is a restart's server-side apply: the workload's identity,
// and its pod template's AnnotationRestartedAt, nothing else, so that
// FieldManagerRestart owns that annotation alone.
func restartPatch(id protocol.KubeObjectID, at string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       id.Kind,
		"metadata":   map[string]any{"name": id.Name, "namespace": id.Namespace},
		"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{
			"annotations": map[string]any{protocol.AnnotationRestartedAt: at},
		}}},
	}}
}
