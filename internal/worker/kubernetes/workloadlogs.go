package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/analitika-tech/mylab/internal/worker/logbatch"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// workloadLogsEvery is how often a following workload's logs look at the
// pod cache for the pods that started.
var workloadLogsEvery = 2 * time.Second

// workloadKinds are the kinds whose pods k8s.workload_logs follows, by
// their lower-case names.
var workloadKinds = map[string]string{"deployment": "Deployment", "statefulset": "StatefulSet", "daemonset": "DaemonSet",
	"replicaset": "ReplicaSet", "job": "Job", "cronjob": "CronJob"}

// workloadLogs serves k8s.workload_logs: every pod's log lines of a
// workload, each with its pod and container, as k8s.logs streams one
// pod's, and, following, those of the pods that start, which it finds by
// looking at the pod cache every workloadLogsEvery: no list of the API
// server per pod. Without a container, it streams the app containers' lines,
// as kubectl does; an init container is only read by its name (#29), and a
// name that neither a pod nor the workload's template has is bad_request, as
// the API server answers k8s.logs. It follows at most
// protocol.MaxWorkloadLogPods pods, and counts as one of the worker's
// logbatch.MaxStreams.
func (d *Driver) workloadLogs(ctx context.Context, req protocol.KubeWorkloadLogsRequest,
	items mux.Items[protocol.LogBatch]) (protocol.LogsEnd, error) {
	clients, c, _, mask, err := d.current()
	if err != nil {
		return protocol.LogsEnd{}, err
	}
	if err := c.ready(); err != nil {
		return protocol.LogsEnd{}, err
	}
	if err := checkNames(req.Namespace, req.Name, req.Container); err != nil {
		return protocol.LogsEnd{}, err
	}
	kind, ok := workloadKinds[strings.ToLower(req.Kind)]
	if !ok || req.Name == "" {
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeBadRequest,
			"a workload is a Deployment, StatefulSet, DaemonSet, ReplicaSet, Job or CronJob, by its name")
	}
	if req.Tail != nil && *req.Tail < 0 {
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeBadRequest, "the tail is negative")
	}
	uid, tmpl, err := findWorkload(c, kind, req.Namespace, req.Name)
	if err != nil {
		return protocol.LogsEnd{}, err
	}
	if err := checkContainer(workloadPods(c, kind, uid), tmpl, req.Container); err != nil {
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeBadRequest, "%s %s/%s: %s", kind, req.Namespace, req.Name, err)
	}
	if n := d.logStreams.Add(1); n > logbatch.MaxStreams {
		d.logStreams.Add(-1)
		return protocol.LogsEnd{}, protocol.Errorf(protocol.CodeBusy, "the worker streams %d logs already", logbatch.MaxStreams)
	}
	defer d.logStreams.Add(-1)
	// The checks passed: the master knows that the stream started.
	if err := items.Send(protocol.LogBatch{Lines: []protocol.LogLine{}}); err != nil {
		return protocol.LogsEnd{}, err
	}
	b := logbatch.New(func(batch protocol.LogBatch) error { return items.Send(batch) })
	defer b.Stop()

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var (
		wg      sync.WaitGroup
		started = map[string]bool{}
		pods    = map[string]bool{}
	)
	follow := func(p *corev1.Pod, container string) {
		defer wg.Done()
		opts := &corev1.PodLogOptions{Container: container, Follow: req.Follow, Timestamps: req.Timestamps}
		if req.Tail != nil {
			opts.TailLines = new(int64(*req.Tail))
		}
		if req.Since != nil {
			opts.SinceTime = new(metav1.NewTime(*req.Since))
		}
		rc, err := clients.Typed.CoreV1().Pods(p.Namespace).GetLogs(p.Name, opts).Stream(ctx)
		if err != nil {
			// A pod that went, or a container that can't be read yet: the
			// others go on.
			d.opts.Log.Debug("a workload's pod's log can't be read", "pod", p.Name, "container", container,
				"error", mask.MaskString(err.Error()))
			return
		}
		defer func() { _ = rc.Close() }()
		// A line that can't be sent ends the whole stream; a pod's log that
		// ends, or fails, ends that pod's alone.
		_ = readLog(rc, req.Timestamps, func(l protocol.LogLine) error {
			l.Pod, l.Container = p.Name, container
			if err := b.Add(l); err != nil {
				cancel(err)
				return err
			}
			return nil
		})
	}
	start := func() {
		for _, p := range workloadPods(c, kind, uid) {
			if !pods[p.Name] && len(pods) >= protocol.MaxWorkloadLogPods {
				continue
			}
			for _, name := range containerNames(&p.Spec, req.Container) {
				key := p.Name + "/" + name
				if started[key] || !containerStarted(p, name) {
					continue
				}
				started[key], pods[p.Name] = true, true
				wg.Add(1)
				go follow(p, name)
			}
		}
	}
	start()
	if req.Follow {
		t := time.NewTicker(workloadLogsEvery)
	loop:
		for {
			select {
			case <-ctx.Done():
				break loop
			case <-t.C:
				start()
			}
		}
		t.Stop()
	}
	wg.Wait()
	ferr := b.Flush()
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return protocol.LogsEnd{}, cause
	}
	if err := ctx.Err(); err != nil && req.Follow {
		return protocol.LogsEnd{}, err
	}
	if ferr != nil {
		return protocol.LogsEnd{}, ferr
	}
	return b.Totals(), nil
}

// findWorkload returns the UID of the workload of the kind, and its pod
// template's spec, from the caches, or not_found.
func findWorkload(c *cache, kind, ns, name string) (types.UID, *corev1.PodSpec, error) {
	var (
		uid  types.UID
		tmpl *corev1.PodSpec
		err  error
	)
	switch kind {
	case "Deployment":
		var o *appsv1.Deployment
		if o, err = c.deployments.Deployments(ns).Get(name); err == nil {
			uid, tmpl = o.UID, &o.Spec.Template.Spec
		}
	case "StatefulSet":
		var o *appsv1.StatefulSet
		if o, err = c.statefulSets.StatefulSets(ns).Get(name); err == nil {
			uid, tmpl = o.UID, &o.Spec.Template.Spec
		}
	case "DaemonSet":
		var o *appsv1.DaemonSet
		if o, err = c.daemonSets.DaemonSets(ns).Get(name); err == nil {
			uid, tmpl = o.UID, &o.Spec.Template.Spec
		}
	case "ReplicaSet":
		var o *appsv1.ReplicaSet
		if o, err = c.replicaSets.ReplicaSets(ns).Get(name); err == nil {
			uid, tmpl = o.UID, &o.Spec.Template.Spec
		}
	case "Job":
		var o *batchv1.Job
		if o, err = c.jobs.Jobs(ns).Get(name); err == nil {
			uid, tmpl = o.UID, &o.Spec.Template.Spec
		}
	case "CronJob":
		var o *batchv1.CronJob
		if o, err = c.cronJobs.CronJobs(ns).Get(name); err == nil {
			uid, tmpl = o.UID, &o.Spec.JobTemplate.Spec.Template.Spec
		}
	}
	if err != nil || tmpl == nil {
		return "", nil, protocol.Errorf(protocol.CodeNotFound, "the cluster has no %s %s/%s", kind, ns, name)
	}
	return uid, tmpl, nil
}

// checkContainer returns an error when a container is named that none of the
// workload's pods has, nor its template, whose pods may still come, as those
// of a workload scaled to 0 or of a rollout that starts. A pod may have one
// that the template hasn't: an older revision's, or one that an admission
// webhook or kubectl debug added.
func checkContainer(pods []*corev1.Pod, tmpl *corev1.PodSpec, name string) error {
	if name == "" || len(containerNames(tmpl, name)) > 0 ||
		slices.ContainsFunc(pods, func(p *corev1.Pod) bool { return len(containerNames(&p.Spec, name)) > 0 }) {
		return nil
	}
	has := containerNames(tmpl, "")
	for _, ct := range tmpl.InitContainers {
		has = append(has, ct.Name)
	}
	return fmt.Errorf("no pod has a container %q; the template's are %s", name, strings.Join(has, ", "))
}

// workloadPods returns the workload's pods, from the caches' owner
// indexes, sorted by name: a Deployment's ReplicaSets', a CronJob's Jobs'.
func workloadPods(c *cache, kind string, uid types.UID) []*corev1.Pod {
	var out []*corev1.Pod
	switch kind {
	case "Deployment":
		for _, rs := range owned[*appsv1.ReplicaSet](c.replicaSetIndex, string(uid)) {
			out = append(out, owned[*corev1.Pod](c.podIndex, string(rs.UID))...)
		}
	case "CronJob":
		for _, j := range owned[*batchv1.Job](c.jobIndex, string(uid)) {
			out = append(out, owned[*corev1.Pod](c.podIndex, string(j.UID))...)
		}
	default:
		out = owned[*corev1.Pod](c.podIndex, string(uid))
	}
	slices.SortFunc(out, func(a, b *corev1.Pod) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// containerNames returns the names of the pod's app containers, or only the
// one named, when the pod has it: an init container, native sidecars
// included, and an ephemeral one too.
func containerNames(spec *corev1.PodSpec, only string) []string {
	var out []string
	for _, ct := range spec.Containers {
		if only == "" || ct.Name == only {
			out = append(out, ct.Name)
		}
	}
	if only == "" || len(out) > 0 {
		return out
	}
	if slices.ContainsFunc(spec.InitContainers, func(ct corev1.Container) bool { return ct.Name == only }) ||
		slices.ContainsFunc(spec.EphemeralContainers, func(ct corev1.EphemeralContainer) bool { return ct.Name == only }) {
		return []string{only}
	}
	return nil
}

// containerStarted reports whether the pod's container, of any kind, has a
// log to read: it runs, or ran.
func containerStarted(p *corev1.Pod, name string) bool {
	for _, st := range slices.Concat(p.Status.ContainerStatuses, p.Status.InitContainerStatuses,
		p.Status.EphemeralContainerStatuses) {
		if st.Name == name {
			return st.State.Running != nil || st.State.Terminated != nil || st.LastTerminationState.Terminated != nil
		}
	}
	return false
}
