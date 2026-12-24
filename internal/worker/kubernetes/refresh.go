package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/analitika-tech/mylab/internal/platform/imageref"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// refreshKinds are the kinds that a refresh takes, by their lower-case
// names, with their resources.
var refreshKinds = map[string]schema.GroupVersionResource{
	"deployment":  {Group: "apps", Version: "v1", Resource: "deployments"},
	"statefulset": {Group: "apps", Version: "v1", Resource: "statefulsets"},
	"daemonset":   {Group: "apps", Version: "v1", Resource: "daemonsets"},
}

// kindNames are the kinds' names, as the API server has them.
var kindNames = map[string]string{"deployment": "Deployment", "statefulset": "StatefulSet", "daemonset": "DaemonSet"}

// registryClient is the HTTP client of the registries that a refresh asks.
var registryClient = &http.Client{Timeout: 2 * registryTimeout}

// refreshCommand is k8s.refresh_workload (K8S-09).
func (d *Driver) refreshCommand() driver.Command {
	return driver.Command{Name: protocol.CmdK8sRefreshWorkload, Register: func(m *mux.Mux) {
		mux.HandleStream(m, protocol.K8sRefreshWorkload, d.refreshWorkload)
	}}
}

// refreshed is a container whose image a refresh resolved.
type refreshed struct {
	init   bool
	name   string
	image  tagged
	before *string
	digest string
}

// refreshWorkload serves k8s.refresh_workload: it reads the workload from the API
// server, never a cache, checks that the resource deployed it, resolves
// each tagged image's digest, and pins those that changed, as
// FieldManagerRefresh, forcing, of a partial object, so that a deploy's
// other fields stay the deploy's; then it waits for the rollout, as a
// deploy does. The output never has a registry's password.
func (d *Driver) refreshWorkload(ctx context.Context, req protocol.KubeRefreshRequest,
	items mux.Items[protocol.DeployOutput]) (protocol.KubeRefreshEnd, error) {
	clients, _, _, mask, err := d.current()
	if err != nil {
		return protocol.KubeRefreshEnd{}, err
	}
	if err := checkNames(req.Namespace, req.Name, ""); err != nil {
		return protocol.KubeRefreshEnd{}, err
	}
	lower := strings.ToLower(req.Kind)
	gvr, ok := refreshKinds[lower]
	if !ok || req.Name == "" || req.ResourceID == "" {
		return protocol.KubeRefreshEnd{}, protocol.Errorf(protocol.CodeBadRequest,
			"a refresh takes a Deployment, StatefulSet or DaemonSet of a resource, by its name")
	}
	var passwords []redact.Secret
	for _, r := range req.Registries {
		passwords = append(passwords, redact.Secret{Label: "registry", Value: secret.FromString(r.Password)})
	}
	set := redact.Merge(mask, redact.NewSet(passwords...))
	id := protocol.KubeObjectID{Group: "apps", Kind: kindNames[lower], Namespace: req.Namespace, Name: req.Name}
	out := func(format string, args ...any) error {
		return items.Send(protocol.DeployOutput{Text: set.MaskString(fmt.Sprintf(format, args...)) + "\n"})
	}
	fail := func(err error) (protocol.KubeRefreshEnd, error) {
		if ctx.Err() != nil {
			return protocol.KubeRefreshEnd{}, ctx.Err()
		}
		if pe, ok := errors.AsType[*protocol.Error](err); ok {
			return protocol.KubeRefreshEnd{}, protocol.Errorf(pe.Code, "%s", set.MaskString(pe.Message))
		}
		return protocol.KubeRefreshEnd{}, apiError(err, set, id.String())
	}

	tmpl, err := d.refreshTarget(ctx, clients, gvr, id, req.ResourceID)
	if err != nil {
		return fail(err)
	}
	containers, err := d.resolveImages(ctx, clients, id, tmpl, req.Registries, out)
	if err != nil {
		return fail(err)
	}
	var end protocol.KubeRefreshEnd
	var changed []refreshed
	for _, c := range containers {
		end.Images = append(end.Images, protocol.KubeRefreshedImage{Container: c.name, Image: c.image.name,
			Before: c.before, Digest: c.digest})
		if c.before == nil || *c.before != c.digest {
			changed = append(changed, c)
		}
	}
	if len(containers) == 0 {
		if err := out("%s: no image of it has a tag: nothing to refresh", id); err != nil {
			return fail(err)
		}
		return end, nil
	}
	if len(changed) == 0 {
		if err := out("%s unchanged: each image runs the digest that its tag names", id); err != nil {
			return fail(err)
		}
		return end, nil
	}
	end.Changed = true
	d.opts.Log.Info("refreshing a workload", "resource_id", req.ResourceID, "workload", id.String(), "images", len(changed))
	if _, err := clients.Dynamic.Resource(gvr).Namespace(id.Namespace).Apply(ctx, id.Name, refreshPatch(id, changed),
		metav1.ApplyOptions{FieldManager: protocol.FieldManagerRefresh, Force: true}); err != nil {
		return fail(err)
	}
	for _, c := range changed {
		if err := out("%s: %s pinned to %s@%s", id, c.name, c.image.name, c.digest); err != nil {
			return fail(err)
		}
	}
	if err := d.wait(ctx, clients, []object{{gvr: gvr, id: id}}, out); err != nil {
		return fail(err)
	}
	return end, nil
}

// refreshTarget returns the workload's pod template, once it checked that
// the resource deployed it, by its label: else not_found, as for a
// workload that the cluster hasn't, so that no other is told apart.
func (d *Driver) refreshTarget(ctx context.Context, c *Clients, gvr schema.GroupVersionResource, id protocol.KubeObjectID,
	resourceID string) (corev1.PodTemplateSpec, error) {
	gctx, cancel := context.WithTimeout(ctx, d.opts.Timeout)
	defer cancel()
	var (
		tmpl   corev1.PodTemplateSpec
		labels map[string]string
		err    error
	)
	switch id.Kind {
	case "Deployment":
		dep, gerr := c.Typed.AppsV1().Deployments(id.Namespace).Get(gctx, id.Name, metav1.GetOptions{})
		if gerr == nil {
			tmpl, labels = dep.Spec.Template, dep.Labels
		}
		err = gerr
	case "StatefulSet":
		sts, gerr := c.Typed.AppsV1().StatefulSets(id.Namespace).Get(gctx, id.Name, metav1.GetOptions{})
		if gerr == nil {
			tmpl, labels = sts.Spec.Template, sts.Labels
		}
		err = gerr
	case "DaemonSet":
		ds, gerr := c.Typed.AppsV1().DaemonSets(id.Namespace).Get(gctx, id.Name, metav1.GetOptions{})
		if gerr == nil {
			tmpl, labels = ds.Spec.Template, ds.Labels
		}
		err = gerr
	}
	if apierrors.IsNotFound(err) || (err == nil && labels[protocol.LabelResourceID] != resourceID) {
		return corev1.PodTemplateSpec{}, protocol.Errorf(protocol.CodeNotFound, "the cluster has no %s of the resource", id)
	}
	return tmpl, err
}

// resolveImages resolves the digest of each container's image that has a
// tag, init containers' first, with the digest that it ran before: the
// one that the template pins, or the one that every current pod runs.
func (d *Driver) resolveImages(ctx context.Context, c *Clients, id protocol.KubeObjectID, tmpl corev1.PodTemplateSpec,
	registries []protocol.KubeRegistry, out func(string, ...any) error) ([]refreshed, error) {
	running, err := runningDigests(ctx, c, id)
	if err != nil {
		return nil, err
	}
	r := &resolver{client: registryClient, registries: registries}
	var res []refreshed
	add := func(init bool, cs []corev1.Container) error {
		for _, ct := range cs {
			image, pinned := imageref.Split(ct.Image)
			t, ok := parseTagged(image)
			if !ok || (pinned != "" && !strings.Contains(image[strings.LastIndex(image, "/")+1:], ":")) {
				// Pinned by its digest alone, or not a reference: no tag to
				// resolve.
				continue
			}
			digest, err := r.resolve(ctx, t)
			if err != nil {
				return err
			}
			rc := refreshed{init: init, name: ct.Name, image: t, digest: digest}
			switch {
			case pinned != "":
				rc.before = new(pinned)
			case running[ct.Name] != "":
				rc.before = new(running[ct.Name])
			}
			if err := out("%s: %s: %s names %s", id, ct.Name, t.name, digest); err != nil {
				return err
			}
			res = append(res, rc)
		}
		return nil
	}
	if err := add(true, tmpl.Spec.InitContainers); err != nil {
		return nil, err
	}
	if err := add(false, tmpl.Spec.Containers); err != nil {
		return nil, err
	}
	return res, nil
}

// runningDigests returns, for each container of the workload's current
// pods, the digest that every one of them runs, by its image ID; a
// container whose pods run different ones, or none, has none.
func runningDigests(ctx context.Context, c *Clients, id protocol.KubeObjectID) (map[string]string, error) {
	_, _, sel, err := status(ctx, c, id)
	if err != nil || sel == nil {
		return map[string]string{}, err
	}
	pods, err := c.Typed.CoreV1().Pods(id.Namespace).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return nil, err
	}
	digests := map[string]string{}
	mixed := map[string]bool{}
	for _, p := range pods.Items {
		if p.DeletionTimestamp != nil {
			continue
		}
		for _, st := range append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...) {
			_, digest := imageref.Split(st.ImageID)
			switch prev, seen := digests[st.Name]; {
			case digest == "" || (seen && prev != digest):
				mixed[st.Name] = true
			case !seen:
				digests[st.Name] = digest
			}
		}
	}
	for name := range mixed {
		delete(digests, name)
	}
	return digests, nil
}

// refreshPatch is a refresh's server-side apply: the workload's identity,
// and each changed container's name and pinned image, nothing else, so
// that FieldManagerRefresh owns those images alone.
func refreshPatch(id protocol.KubeObjectID, changed []refreshed) *unstructured.Unstructured {
	var containers, inits []any
	for _, c := range changed {
		ct := map[string]any{"name": c.name, "image": c.image.name + "@" + c.digest}
		if c.init {
			inits = append(inits, ct)
		} else {
			containers = append(containers, ct)
		}
	}
	podSpec := map[string]any{}
	if len(containers) > 0 {
		podSpec["containers"] = containers
	}
	if len(inits) > 0 {
		podSpec["initContainers"] = inits
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       id.Kind,
		"metadata":   map[string]any{"name": id.Name, "namespace": id.Namespace},
		"spec":       map[string]any{"template": map[string]any{"spec": podSpec}},
	}}
}
