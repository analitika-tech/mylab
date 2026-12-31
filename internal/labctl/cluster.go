package labctl

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/analitika-tech/mylab/internal/labctl/api"
	"github.com/analitika-tech/mylab/internal/labctl/client"
)

// ingressURL returns the URL that opens an Ingress's rule in a browser
// (UI-53): https:// when its host is among the Ingress's TLS hosts, a
// wildcard one, *.example.com, covering one label, else http://; or ""
// for a rule that opens nothing: without a host, with a wildcard host, or
// with a path that isn't one, as a default backend's "*".
func ingressURL(host, path string, tlsHosts []string) string {
	if host == "" || strings.HasPrefix(host, "*") || strings.ContainsAny(host, "/?#@ ") || !strings.HasPrefix(path, "/") {
		return ""
	}
	scheme := "http://"
	for _, h := range tlsHosts {
		if h == host || strings.HasPrefix(h, "*.") && strings.Count(host, ".") == strings.Count(h, ".") &&
			strings.HasSuffix(host, h[1:]) {
			scheme = "https://"
			break
		}
	}
	return scheme + host + path
}

// The columns of a Kubernetes cluster's views (K8S-07).
var (
	kubeClusterInfo = cols("Type cluster_type, Version server_version, Supported version_supported, Ready ready.ok, " +
		"Nodes nodes.total, Nodes_ready nodes.ready, Nodes_not_ready nodes.not_ready, Ingress_classes ingress_classes, " +
		"Storage_classes storage_classes, Error error, Seen_by source.server_name, " +
		"Observed observed_at")
	kubeNodeCols = cols("NAME name, READY ready, ROLES roles, CPU metrics.cpu_millicores, MEMORY metrics.memory_bytes, " +
		"SERVER server.name, WORKER worker.connected, VERSION kubelet_version")
	namespaceViewCols = cols("NAME name, MANAGED managed, PHASE phase, WORKLOADS workloads, PODS pods, NOT_READY pods_not_ready")
	podInfo           = cols("Namespace namespace, Name name, Phase phase, Node node, Server node_server.name, IPs ips, " +
		"Resource resource.name, Created created_at")
	podContainerCols = cols("CONTAINER name, IMAGE image, DIGEST image_digest, STATE state, REASON state_reason, " +
		"RESTARTS restarts, LAST_EXIT last_termination.exit_code")
	podEventCols = cols("LAST last, TYPE type, REASON reason, COUNT count, MESSAGE message")
)

// clusterType returns the cluster_type of a view, swarm without one.
func clusterType(v any) string {
	if t, _ := lookup(v, "cluster_type").(string); t != "" {
		return t
	}
	return "swarm"
}

// clusterGetCommand prints the cluster's health, of either cluster type.
func clusterGetCommand() *command {
	return &command{
		name: "get", nargs: 0, summary: "Get the cluster's health", ops: []string{"get-cluster"}, shows: clusterInfo,
		doc: "A Swarm cluster's nodes, managers, leader and quorum, or a Kubernetes cluster's version, readiness and " +
			"nodes, by the project's cluster type.",
		run: func(ctx context.Context, a *app, _ call) error {
			res, err := a.do(ctx, "get-cluster", nil, nil, nil, "")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, nil, func(a *app, v any) error {
				if clusterType(v) == "kubernetes" {
					return a.details(kubeClusterInfo, v)
				}
				return a.details(clusterInfo, v)
			})
		},
	}
}

// nodeListCommand lists the cluster's nodes, of either cluster type.
func nodeListCommand() *command {
	return &command{
		name: "list", nargs: 0, summary: "List the cluster's nodes", ops: []string{"list-cluster-nodes"}, shows: nodeCols,
		doc: "Each with the project's server that its labels name, and the server's worker. A Kubernetes cluster's " +
			"nodes show metrics-server's CPU, in millicores, and memory, in bytes, or why they're missing; -o json has " +
			"each one's addresses, by type, and its pods' ranges, pod_cidrs.",
		run: func(ctx context.Context, a *app, _ call) error {
			res, err := a.do(ctx, "list-cluster-nodes", nil, nil, nil, "")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, nil, func(a *app, v any) error {
				items, _ := lookup(v, "items").([]any)
				if clusterType(v) != "kubernetes" {
					return a.table(nodeCols, items)
				}
				for _, it := range items {
					if m, ok := it.(map[string]any); ok {
						m["ready"] = conditionStatus(m, "Ready")
					}
				}
				if err := a.table(kubeNodeCols, items); err != nil {
					return err
				}
				if why, _ := lookup(v, "metrics_error").(string); why != "" {
					a.notef("No metrics: %s.", why)
				}
				return nil
			})
		},
	}
}

// conditionStatus returns the status of an object's condition of the type,
// or "".
func conditionStatus(v any, typ string) string {
	cs, _ := lookup(v, "conditions").([]any)
	for _, c := range cs {
		if lookup(c, "type") == typ {
			s, _ := lookup(c, "status").(string)
			return s
		}
	}
	return ""
}

// namespacesCommand lists every namespace of a Kubernetes cluster.
func namespacesCommand() *command {
	return spec{name: "namespaces", op: "list-cluster-namespaces", cols: namespaceViewCols,
		summary: "List every namespace of the Kubernetes cluster, managed by myLab or not"}.command()
}

// treeCommand prints a namespace's tree, or every namespace's.
func treeCommand() *command {
	var namespace string
	return &command{
		name: "tree", nargs: 0, summary: "Print a namespace's tree of objects and pods, or every namespace's",
		ops: []string{"get-cluster-namespace", "list-cluster-namespaces"},
		doc: `Each namespace, then its workloads, each with every one of its pods and
their IPs, its Services, each with its cluster IP, or None for a headless
one, its DNS name in the cluster with each of its ports, which works only
inside the cluster, and the pods that it selects, its Ingresses, each rule
as the URL that opens it, https:// for a host that the Ingress's TLS
serves, else http://, or as it is for a rule without a host or with a
wildcard one, every other object but Secrets, and the pods that no workload
owns, indented. An object that a resource deployed names it. With -o json, the API's tree, with the
cluster's DNS domain, cluster_domain, or, for every namespace,
{"items": [tree, …]}.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&namespace, "namespace", "", "only this `namespace`'s tree")
		},
		run: func(ctx context.Context, a *app, _ call) error {
			names := []string{namespace}
			if namespace == "" {
				res, err := a.do(ctx, "list-cluster-namespaces", nil, nil, nil, "")
				if err != nil {
					return err
				}
				var l struct {
					Items []struct {
						Name string `json:"name"`
					} `json:"items"`
				}
				if err := res.Decode(&l); err != nil {
					return err
				}
				names = names[:0]
				for _, n := range l.Items {
					names = append(names, n.Name)
				}
			}
			var trees []json.RawMessage
			for _, ns := range names {
				res, err := a.do(ctx, "get-cluster-namespace", map[string]string{"namespace": ns}, nil, nil, "")
				if err != nil {
					return err
				}
				trees = append(trees, res.Body)
			}
			if namespace != "" {
				return a.printResource(trees[0], nil, func(a *app, v any) error { return printTree(a.Stdout, v) })
			}
			body, err := json.Marshal(map[string]any{"items": trees})
			if err != nil {
				return err
			}
			if done, err := a.printJSON(body); done || err != nil {
				return err
			}
			for _, t := range trees {
				v, err := decode(t)
				if err != nil {
					return err
				}
				if err := printTree(a.Stdout, v); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// printTree prints a namespace's tree, indented.
func printTree(w io.Writer, t any) error {
	var b strings.Builder
	str := func(v any, path string) string { return plain(fmt.Sprint(orEmpty(lookup(v, path)))) }
	res := func(v any) string {
		if name, _ := lookup(v, "resource.name").(string); name != "" {
			return "  [resource " + plain(name) + "]"
		}
		if id, _ := lookup(v, "resource.id").(string); id != "" {
			return "  [resource " + plain(id) + "]"
		}
		return ""
	}
	pod := func(indent string, p any) {
		fmt.Fprintf(&b, "%spod %s  %s  %s/%s ready  %s  %s\n", indent, str(p, "name"), str(p, "phase"), str(p, "ready"),
			str(p, "containers"), str(p, "node"), str(p, "ip"))
	}
	managed := "not managed by myLab"
	if lookup(t, "managed") == true {
		managed = "managed by myLab"
	}
	fmt.Fprintf(&b, "%s (%s)\n", str(t, "namespace"), managed)
	var workload func(indent string, wl any)
	workload = func(indent string, wl any) {
		fmt.Fprintf(&b, "%s%s %s  %s/%s%s\n", indent, str(wl, "kind"), str(wl, "name"), str(wl, "ready"), str(wl, "desired"), res(wl))
		pods, _ := lookup(wl, "pods").([]any)
		for _, p := range pods {
			pod(indent+"  ", p)
		}
		jobs, _ := lookup(wl, "jobs").([]any)
		for _, j := range jobs {
			workload(indent+"  ", j)
		}
	}
	workloads, _ := lookup(t, "workloads").([]any)
	for _, wl := range workloads {
		workload("  ", wl)
	}
	services, _ := lookup(t, "services").([]any)
	for _, s := range services {
		var ports []string
		ps, _ := lookup(s, "ports").([]any)
		for _, p := range ps {
			ports = append(ports, str(p, "port")+"/"+str(p, "protocol"))
		}
		ip := str(s, "cluster_ip")
		if ip == "" {
			ip = "None"
		}
		fmt.Fprintf(&b, "  Service %s  %s %s  %s%s\n", str(s, "name"), str(s, "type"), ip, strings.Join(ports, ","), res(s))
		for _, name := range kubeDNSNames(t, s) {
			fmt.Fprintf(&b, "    dns %s\n", plain(name))
		}
		pods, _ := lookup(s, "pods").([]any)
		for _, p := range pods {
			fmt.Fprintf(&b, "    pod %s\n", plain(fmt.Sprint(p)))
		}
	}
	ingresses, _ := lookup(t, "ingresses").([]any)
	for _, in := range ingresses {
		fmt.Fprintf(&b, "  Ingress %s%s\n", str(in, "name"), res(in))
		var tls []string
		known := false
		if hosts, ok := lookup(in, "tls_hosts").([]any); ok {
			known = true
			for _, h := range hosts {
				tls = append(tls, fmt.Sprint(h))
			}
		}
		paths, _ := lookup(in, "paths").([]any)
		for _, p := range paths {
			target := str(p, "host") + str(p, "path")
			if known {
				if u := ingressURL(str(p, "host"), str(p, "path"), tls); u != "" {
					target = u
				}
			}
			fmt.Fprintf(&b, "    %s -> %s:%s\n", target, str(p, "service"), str(p, "port"))
		}
	}
	objects, _ := lookup(t, "objects").([]any)
	for _, o := range objects {
		fmt.Fprintf(&b, "  %s %s%s\n", str(o, "kind"), str(o, "name"), res(o))
	}
	standalone, _ := lookup(t, "standalone").([]any)
	for _, p := range standalone {
		pod("  ", p)
	}
	if lookup(t, "truncated") == true {
		b.WriteString("  (truncated: pods or objects were left out)\n")
	}
	unlisted, _ := lookup(t, "unlisted").([]any)
	for _, u := range unlisted {
		fmt.Fprintf(&b, "  (not listed: %s)\n", plain(fmt.Sprint(u)))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// defaultClusterDomain is Kubernetes' default DNS domain, which a tree
// without the cluster's has: a worker older than UI-54's, or one that
// can't read CoreDNS's configuration.
const defaultClusterDomain = "cluster.local"

// kubeDNSNames returns a Service's names in the cluster of the tree t,
// <service>.<namespace>.svc.<domain>, one with each of its ports, or the
// name alone without ports (UI-54). A headless Service's name resolves to
// its pods' IPs, which kube-proxy doesn't translate, so its ports are their
// target ports, where they're numbers.
func kubeDNSNames(t, s any) []string {
	domain, _ := lookup(t, "cluster_domain").(string)
	if domain == "" {
		domain = defaultClusterDomain
	}
	name := fmt.Sprint(orEmpty(lookup(s, "name"))) + "." + fmt.Sprint(orEmpty(lookup(t, "namespace"))) + ".svc." + domain
	ports, _ := lookup(s, "ports").([]any)
	if len(ports) == 0 {
		return []string{name}
	}
	headless := lookup(s, "cluster_ip") == "None"
	var names []string
	for _, p := range ports {
		port := fmt.Sprint(orEmpty(lookup(p, "port")))
		if target, _ := lookup(p, "target_port").(string); headless && target != "" && strings.Trim(target, "0123456789") == "" {
			port = target
		}
		if n := name + ":" + port; !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return names
}

// orEmpty returns "" for nil.
func orEmpty(v any) any {
	if v == nil {
		return ""
	}
	return v
}

// watchCommand prints the project's overview, as it comes (K8S-07).
func watchCommand() *command {
	var count int
	return &command{
		name: "watch", nargs: 0, summary: "Print the project's overview, every 5 seconds, until Ctrl-C",
		ops: []string{"stream-project-overview"},
		doc: `Each snapshot is a line: when it was taken, the cluster's type, whether it
answers, and its nodes, and a Kubernetes cluster's namespaces and pods, or a
Swarm cluster's services, by health. In a project without a cluster, bare
metal or database, it's the servers' workers that are connected, and their
cores and memory. With -o json, each line is the
snapshot's JSON. --count stops after that many snapshots.`,
		flags: func(fs *flag.FlagSet) {
			fs.IntVar(&count, "count", 0, "stop after this `number` of snapshots; never without it")
		},
		run: func(ctx context.Context, a *app, _ call) error {
			if count < 0 {
				return usagef("--count is a number of snapshots, from 1")
			}
			id, err := a.projectID(ctx)
			if err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			seen := 0
			return c.Stream(ctx, client.Request{Op: api.ByID("stream-project-overview"), Params: map[string]string{"project_id": id}},
				func(e client.Event) error {
					if e.Name != "snapshot" {
						return nil
					}
					if done, err := a.printJSON(e.Data); err != nil {
						return err
					} else if !done {
						v, err := decode(e.Data)
						if err != nil {
							return err
						}
						if _, err := fmt.Fprintln(a.Stdout, snapshotLine(v)); err != nil {
							return err
						}
					}
					seen++
					if count > 0 && seen >= count {
						return client.ErrStop
					}
					return nil
				})
		},
	}
}

// snapshotLine summarizes an overview's snapshot.
func snapshotLine(v any) string {
	at := fmt.Sprint(orEmpty(lookup(v, "observed_at")))
	typ := clusterType(v)
	if typ == "bare-metal" || typ == "database" {
		workers, ok := lookup(v, "workers").([]any)
		if !ok {
			return plain(fmt.Sprintf("%s %s: the workers take workers.read", at, typ))
		}
		connected := 0
		for _, w := range workers {
			if lookup(w, "connected") == true {
				connected++
			}
		}
		return plain(fmt.Sprintf("%s %s: %d of %d workers connected, %d cores, memory %d of %d MiB used", at, typ, connected,
			len(workers), int(number(lookup(v, "capacity.cpu_cores"))), int(number(lookup(v, "capacity.memory_used"))/(1<<20)),
			int(number(lookup(v, "capacity.memory_total"))/(1<<20))))
	}
	if lookup(v, "cluster.status") != "available" {
		return plain(fmt.Sprintf("%s %s unavailable: %v: %v", at, typ, orEmpty(lookup(v, "cluster.error.code")),
			orEmpty(lookup(v, "cluster.error.message"))))
	}
	nodes := fmt.Sprintf("%v of %v nodes ready", orEmpty(lookup(v, "cluster.health.nodes.ready")),
		orEmpty(lookup(v, "cluster.health.nodes.total")))
	if typ != "kubernetes" {
		return plain(fmt.Sprintf("%s swarm available: %s, services %v", at, nodes, orEmpty(lookup(v, "services"))))
	}
	namespaces, _ := lookup(v, "namespaces").([]any)
	pods, notReady := 0.0, 0.0
	for _, n := range namespaces {
		pods += number(lookup(n, "pods"))
		notReady += number(lookup(n, "pods_not_ready"))
	}
	return plain(fmt.Sprintf("%s kubernetes available: %s, %d namespaces, %d pods, %d not ready", at, nodes, len(namespaces),
		int(pods), int(notReady)))
}

// podGetCommand prints a pod of a Kubernetes cluster.
func podGetCommand() *command {
	return &command{
		name: "get", args: "<namespace/pod>", nargs: 1, summary: "Get a pod: its containers, conditions, owners and events",
		ops: []string{"get-cluster-pod"}, shows: podInfo,
		run: func(ctx context.Context, a *app, in call) error {
			ns, pod, ok := strings.Cut(in.args[0], "/")
			if !ok || ns == "" || pod == "" {
				return usagef("name the pod as <namespace>/<pod>, such as shop/whoami-7c9d8f6b5-x2k4p")
			}
			res, err := a.do(ctx, "get-cluster-pod", map[string]string{"namespace": ns, "pod": pod}, nil, nil, "")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, nil, func(a *app, v any) error {
				if err := a.details(podInfo, v); err != nil {
					return err
				}
				containers, _ := lookup(v, "containers").([]any)
				inits, _ := lookup(v, "init_containers").([]any)
				if _, err := fmt.Fprintln(a.Stdout); err != nil {
					return err
				}
				if err := a.table(podContainerCols, append(inits, containers...)); err != nil {
					return err
				}
				events, _ := lookup(v, "events").([]any)
				if len(events) == 0 {
					return nil
				}
				if _, err := fmt.Fprintln(a.Stdout); err != nil {
					return err
				}
				return a.table(podEventCols, events)
			})
		},
	}
}

// objectGetCommand prints an object of a Kubernetes cluster as YAML.
func objectGetCommand() *command {
	var namespace, version string
	return &command{
		name: "get", args: "<Kind.group> <name>", nargs: 2, summary: "Print an object of a namespace as YAML",
		ops: []string{"get-cluster-object"},
		doc: `The kind is Kind.group, such as Deployment.apps or Ingress.networking.k8s.io,
or Kind alone for the core group, such as Service. The YAML is the API
server's, without managedFields, as it comes. A Secret is not_found: myLab
never reads one.`,
		flags: func(fs *flag.FlagSet) {
			fs.StringVar(&namespace, "namespace", "", "the object's `namespace` (required)")
			fs.StringVar(&version, "version", "", "the API `version` to read it at; the cluster's preferred one without it")
		},
		run: func(ctx context.Context, a *app, in call) error {
			if namespace == "" {
				return usagef("--namespace is required")
			}
			q := map[string][]string{}
			if version != "" {
				q["version"] = []string{version}
			}
			res, err := a.do(ctx, "get-cluster-object", map[string]string{"namespace": namespace, "kind": in.args[0],
				"name": in.args[1]}, q, nil, "")
			if err != nil {
				return err
			}
			if done, err := a.printJSON(res.Body); done || err != nil {
				return err
			}
			var o struct {
				YAML string `json:"yaml"`
			}
			if err := res.Decode(&o); err != nil {
				return err
			}
			_, err = io.WriteString(a.Stdout, o.YAML)
			return err
		},
	}
}

func podCommands() *command {
	return group("pod", "The pods of a Kubernetes project's cluster", podGetCommand())
}

func objectCommands() *command {
	return group("object", "The objects of a Kubernetes project's cluster, as YAML", objectGetCommand())
}

// number returns a decoded JSON number, or 0.
func number(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case json.Number:
		f, _ := n.Float64()
		return f
	}
	return 0
}
