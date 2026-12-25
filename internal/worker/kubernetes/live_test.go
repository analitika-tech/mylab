package kubernetes

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// TestLive runs the driver's commands against a real cluster, with the
// kubeconfig that MYLAB_K8S_LIVE_KUBECONFIG names, such as the worker's on
// a node that k3s-cluster formed: the reads, the logs of a kube-system pod,
// and, in the namespace MYLAB_K8S_LIVE_EXEC_NS, where the worker's role
// mylab-worker-manage is bound, an exec in the pod MYLAB_K8S_LIVE_EXEC_POD,
// with a TTY and without. MYLAB_K8S_LIVE_SERVER_ID names the worker's
// server. It skips without the kubeconfig: dev/README.md says how to run it
// on a lab VM.
func TestLive(t *testing.T) {
	kubeconfig := os.Getenv("MYLAB_K8S_LIVE_KUBECONFIG")
	if kubeconfig == "" {
		t.Skip("MYLAB_K8S_LIVE_KUBECONFIG names no kubeconfig")
	}
	var log syncBuffer
	d := New(Options{StateDir: filepath.Dir(kubeconfig), ServerID: os.Getenv("MYLAB_K8S_LIVE_SERVER_ID"),
		UserAgent: "mylab-worker/live-test",
		Log:       slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	if filepath.Base(kubeconfig) != KubeconfigName {
		t.Fatalf("the kubeconfig must be named %s", KubeconfigName)
	}
	t.Cleanup(d.Close)
	if !d.Active(t.Context()) {
		t.Fatalf("the driver isn't active:\n%s", log.String())
	}
	synced(t, d)
	var f protocol.Facts
	d.Facts(t.Context(), &f)
	t.Logf("facts: %+v", f.Kubernetes)
	m := connect(t, d)
	show := func(what string, v any) {
		b, _ := json.Marshal(v)
		s := string(b)
		if len(s) > 600 {
			s = s[:600] + "…"
		}
		t.Logf("%s: %s", what, s)
	}

	h, err := mux.Call(ctx(t), m, protocol.K8sClusterHealth, protocol.Empty{})
	if err != nil || !h.Ready.OK {
		t.Fatalf("cluster_health = %+v, %v", h, err)
	}
	show("cluster_health", h)
	nodes, err := mux.Call(ctx(t), m, protocol.K8sListNodes, protocol.Empty{})
	if err != nil || len(nodes.Items) == 0 {
		t.Fatalf("list_nodes = %+v, %v", nodes, err)
	}
	t.Logf("list_nodes: %d nodes, the first %s with metrics %+v, metrics_error %q", len(nodes.Items), nodes.Items[0].Name,
		nodes.Items[0].Metrics, nodes.MetricsError)
	nss, err := mux.Call(ctx(t), m, protocol.K8sListNamespaces, protocol.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	show("list_namespaces", nss)
	tree, err := mux.Call(ctx(t), m, protocol.K8sNamespaceTree, protocol.KubeNamespaceRequest{Namespace: "kube-system"})
	if err != nil {
		t.Fatal(err)
	}
	var pod string
	for _, w := range tree.Workloads {
		t.Logf("kube-system: %s %s, %d/%d, pods %d, jobs %d", w.Kind, w.Name, w.Ready, w.Desired, len(w.Pods), len(w.Jobs))
		if w.Name == "coredns" && len(w.Pods) > 0 {
			pod = w.Pods[0].Name
		}
	}
	var kinds []string
	for _, o := range tree.Objects {
		if o.Kind == "Secret" {
			t.Errorf("the tree lists the Secret %s", o.Name)
		}
		kinds = append(kinds, o.Kind+"/"+o.Name)
	}
	t.Logf("kube-system: %d services, %d other objects (%s), unlisted %q, truncated %v", len(tree.Services), len(tree.Objects),
		strings.Join(kinds[:min(len(kinds), 12)], " "), tree.Unlisted, tree.Truncated)
	if pod == "" {
		t.Fatal("no pod of coredns in kube-system")
	}
	p, err := mux.Call(ctx(t), m, protocol.K8sGetPod, protocol.KubePodRequest{Namespace: "kube-system", Name: pod})
	if err != nil {
		t.Fatal(err)
	}
	show("get_pod", p)
	obj, err := mux.Call(ctx(t), m, protocol.K8sGetObject, protocol.KubeObjectRequest{Group: "apps", Version: "v1",
		Kind: "Deployment", Namespace: "kube-system", Name: "coredns"})
	if err != nil || !strings.Contains(obj.YAML, "kind: Deployment") || strings.Contains(obj.YAML, "managedFields") {
		t.Errorf("get_object of coredns = %v, %.300s", err, obj.YAML)
	}
	if _, err := mux.Call(ctx(t), m, protocol.K8sGetObject, protocol.KubeObjectRequest{Version: "v1", Kind: "Secret",
		Namespace: "kube-system", Name: "k3s-serving"}); code(err) != protocol.CodeBadRequest {
		t.Errorf("get_object of a Secret = %v", err)
	}

	st, err := mux.Open(ctx(t), m, protocol.K8sLogs, protocol.KubeLogsRequest{Namespace: "kube-system", Pod: pod,
		Tail: new(3), Timestamps: true})
	if err != nil {
		t.Fatal(err)
	}
	var lines []protocol.LogLine
	for {
		b, err := st.Recv()
		if err != nil {
			break
		}
		lines = append(lines, b.Lines...)
	}
	end, err := st.End()
	if err != nil || end.Lines != int64(len(lines)) {
		t.Errorf("logs' end %+v, %v, after %d lines", end, err, len(lines))
	}
	show("logs", lines)

	// The worker may exec only where myLab binds its manage role.
	if _, _, err := runExec(t, m, protocol.KubeExecRequest{Namespace: "kube-system", Pod: pod, Container: "coredns",
		Command: []string{"true"}}); code(err) != protocol.CodeClusterForbidden {
		t.Errorf("exec in kube-system = %v, want cluster_forbidden", err)
	} else {
		t.Logf("exec in kube-system: %v", err)
	}
	ns, execPod := os.Getenv("MYLAB_K8S_LIVE_EXEC_NS"), os.Getenv("MYLAB_K8S_LIVE_EXEC_POD")
	if ns == "" || execPod == "" {
		t.Log("MYLAB_K8S_LIVE_EXEC_NS and MYLAB_K8S_LIVE_EXEC_POD name no pod to exec in")
		return
	}
	out, end2, err := runExec(t, m, protocol.KubeExecRequest{Namespace: ns, Pod: execPod, Container: "main",
		Command: []string{"sh", "-c", "read x; echo got:$x; echo oops >&2; exit 7"}},
		protocol.SessionInput{Data: []byte("ping\n")}, protocol.SessionInput{EOF: true})
	if err != nil || out[protocol.SessionStdout] != "got:ping\n" || out[protocol.SessionStderr] != "oops\n" || end2.ExitCode != 7 {
		t.Errorf("exec without a TTY = %q, %+v, %v", out, end2, err)
	}
	out, end2, err = runExec(t, m, protocol.KubeExecRequest{Namespace: ns, Pod: execPod, Container: "main",
		Command: []string{"sh", "-c", "ttysize; tty; exit 3"}, TTY: true, Size: &protocol.TermSize{Cols: 132, Rows: 43}})
	if err != nil || !strings.Contains(out[protocol.SessionStdout], "132 43") || !strings.Contains(out[protocol.SessionStdout], "/dev/pts/") ||
		end2.ExitCode != 3 {
		t.Errorf("exec with a TTY = %q, %+v, %v", out, end2, err)
	}
	for _, l := range strings.Split(log.String(), "\n") {
		if strings.Contains(l, "protocol=") {
			t.Log(l)
		}
	}
}

// TestLiveDeploy deploys a resource's objects to a real cluster, with the
// kubeconfig of TestLive, in the namespace MYLAB_K8S_LIVE_DEPLOY_NS, where
// the worker's manage role is bound (K8S-06): a dry run, an apply that
// waits for its rollout, a change, pruning that keeps a PVC, a broken
// image, and an undeploy, without and with the volumes. No answer may hold
// the Secret's value.
func TestLiveDeploy(t *testing.T) {
	kubeconfig, ns := os.Getenv("MYLAB_K8S_LIVE_KUBECONFIG"), os.Getenv("MYLAB_K8S_LIVE_DEPLOY_NS")
	if kubeconfig == "" || ns == "" {
		t.Skip("MYLAB_K8S_LIVE_KUBECONFIG and MYLAB_K8S_LIVE_DEPLOY_NS name no cluster to deploy to")
	}
	var log syncBuffer
	d := New(Options{StateDir: filepath.Dir(kubeconfig), Log: slog.New(slog.NewTextHandler(&log, nil))})
	t.Cleanup(d.Close)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the driver's log:\n%s", log.String())
		}
	})
	if !d.Active(t.Context()) {
		t.Fatalf("the driver isn't active:\n%s", log.String())
	}
	m := connect(t, d)
	const secretValue = "live-deploy-secret-value" //nolint:gosec // G101: a test's value.
	label := map[string]any{protocol.LabelResourceID: "live-res", protocol.LabelManagedBy: protocol.ManagedByMyLab}
	obj := func(apiVersion, kind, name string, rest map[string]any) json.RawMessage {
		o := map[string]any{"apiVersion": apiVersion, "kind": kind,
			"metadata": map[string]any{"name": name, "namespace": ns, "labels": label}}
		for k, v := range rest {
			o[k] = v
		}
		b, _ := json.Marshal(o)
		return b
	}
	deployment := func(image string, replicas int) json.RawMessage {
		return obj("apps/v1", "Deployment", "web", map[string]any{"spec": map[string]any{
			"replicas": replicas, "selector": map[string]any{"matchLabels": map[string]any{"app": "web"}},
			"template": map[string]any{"metadata": map[string]any{"labels": map[string]any{"app": "web", protocol.LabelResourceID: "live-res"}},
				"spec": map[string]any{"containers": []any{map[string]any{"name": "web", "image": image, "command": []any{"sleep", "3600"},
					"env": []any{map[string]any{"name": "PW", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "sec", "key": "pw"}}}}}}}}}})
	}
	cm := obj("v1", "ConfigMap", "cfg", map[string]any{"data": map[string]any{"greeting": "hello"}})
	sec := obj("v1", "Secret", "sec", map[string]any{"stringData": map[string]any{"pw": secretValue}})
	svc := obj("v1", "Service", "web", map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "web"},
		"ports": []any{map[string]any{"port": 80}}}})
	pvc := obj("v1", "PersistentVolumeClaim", "data", map[string]any{"spec": map[string]any{"accessModes": []any{"ReadWriteOnce"},
		"resources": map[string]any{"requests": map[string]any{"storage": "16Mi"}}}})
	kinds := []protocol.KubeGroupKind{{Kind: "ConfigMap"}, {Kind: "Secret"}, {Kind: "PersistentVolumeClaim"}, {Kind: "Service"},
		{Group: "apps", Kind: "Deployment"}}
	req := func(objs ...json.RawMessage) protocol.KubeApplyRequest {
		return protocol.KubeApplyRequest{ProjectID: "live", ResourceID: "live-res", RevisionNumber: 1, Namespaces: []string{ns},
			Kinds: kinds, Objects: objs}
	}
	actions := func(p protocol.KubePreview) string {
		var out []string
		for _, o := range p.Objects {
			out = append(out, o.Kind+"="+o.Action)
		}
		return strings.Join(out, " ")
	}
	var everything strings.Builder
	noSecret := func(what string, v any) {
		b, _ := json.Marshal(v)
		everything.Write(b)
		if strings.Contains(string(b), secretValue) {
			t.Errorf("%s holds the Secret's value: %s", what, b)
		}
	}
	apply := func(r protocol.KubeApplyRequest, within time.Duration) (string, protocol.KubeApplyEnd, error) {
		c, cancel := context.WithTimeout(t.Context(), within)
		defer cancel()
		st, err := mux.Open(c, m, protocol.K8sApply, r)
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		for {
			item, err := st.Recv()
			if err != nil {
				end, endErr := st.End()
				if err.Error() != "EOF" {
					endErr = err
				}
				noSecret("the apply's output", out.String())
				noSecret("the apply's end", end)
				if endErr != nil {
					noSecret("the apply's error", endErr.Error())
				}
				return out.String(), end, endErr
			}
			out.WriteString(item.Text)
		}
	}

	pre, err := mux.Call(ctx(t), m, protocol.K8sDryRun, req(cm, sec, deployment("busybox:1.38.0", 1), svc, pvc))
	if err != nil {
		t.Fatal(err)
	}
	noSecret("the first preview", pre)
	t.Logf("first preview: %s", actions(pre))
	if actions(pre) != "ConfigMap=created Secret=created PersistentVolumeClaim=created Service=created Deployment=created" {
		t.Errorf("the first preview = %s", actions(pre))
	}
	out, end, err := apply(req(cm, sec, deployment("busybox:1.38.0", 1), svc, pvc), 4*time.Minute)
	t.Logf("first apply:\n%s", out)
	if err != nil || len(end.Applied) != 5 {
		t.Fatalf("the first apply = %+v, %v", end, err)
	}
	pre, err = mux.Call(ctx(t), m, protocol.K8sDryRun, req(cm, sec, deployment("busybox:1.38.0", 2), svc, pvc))
	noSecret("the second preview", pre)
	b, _ := json.Marshal(pre)
	t.Logf("second preview: %s, %v", b, err)
	if actions(pre) != "ConfigMap=unchanged Secret=unchanged PersistentVolumeClaim=unchanged Service=unchanged Deployment=changed" ||
		len(pre.Objects[4].Changes) != 1 || pre.Objects[4].Changes[0].Path != "spec.replicas" {
		t.Errorf("the second preview = %s", b)
	}
	out, end, err = apply(req(cm, sec, deployment("busybox:1.38.0", 2)), 4*time.Minute)
	t.Logf("second apply, without the Service and the PVC:\n%s", out)
	if err != nil || len(end.Pruned) != 1 || end.Pruned[0].Kind != "Service" || len(end.Kept) != 1 || end.Kept[0].Kind != "PersistentVolumeClaim" {
		t.Errorf("the second apply = %+v, %v", end, err)
	}
	out, _, err = apply(req(cm, sec, deployment("registry.invalid/nope:1", 2)), 3*time.Minute)
	t.Logf("a broken image:\n%s\n%v", out, err)
	if code(err) != protocol.CodeRolloutFailed || !strings.Contains(err.Error(), "ImagePullBackOff") {
		t.Errorf("a broken image's apply = %v", err)
	}
	for _, del := range []bool{false, true} {
		c, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		st, err := mux.Open(c, m, protocol.K8sRemove, protocol.KubeRemoveRequest{ProjectID: "live", ResourceID: "live-res",
			Namespaces: []string{ns}, Kinds: kinds, DeleteVolumes: del})
		if err != nil {
			t.Fatal(err)
		}
		var text strings.Builder
		for {
			item, err := st.Recv()
			if err != nil {
				break
			}
			text.WriteString(item.Text)
		}
		rend, rerr := st.End()
		cancel()
		t.Logf("remove, delete volumes %v:\n%s%+v %v", del, text.String(), rend, rerr)
	}
	noSecret("the log", log.String())
}
