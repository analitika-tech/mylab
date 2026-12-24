package swarm

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/swarm"

	"github.com/analitika-tech/myLab/internal/platform/imageref"
	"github.com/analitika-tech/myLab/protocol"
)

// The comparison of a service's spec that a deploy would send with the one
// that runs (DEP-09). The engine shows a spec with what Swarm filled in,
// such as network IDs for names, a runtime, an isolation and empty
// structures, which docker/cli's conversion leaves out: both are brought
// to one form before they're compared, where a zero value, null, an empty
// string, list or object, is as good as none.

// normal returns v as JSON values, without its zero values: nil for
// nothing.
func normal(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return prune(out)
}

// prune drops the zero values of a JSON value, nil when nothing's left.
func prune(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if p := prune(e); p == nil {
				delete(x, k)
			} else {
				x[k] = p
			}
		}
		if len(x) == 0 {
			return nil
		}
		return x
	case []any:
		out := make([]any, 0, len(x))
		for _, e := range x {
			// An empty item still counts in a list: it keeps its place.
			p := prune(e)
			if p == nil {
				p = map[string]any{}
			}
			out = append(out, p)
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case string:
		if x == "" {
			return nil
		}
	case float64:
		if x == 0 {
			return nil
		}
	case bool:
		if !x {
			return nil
		}
	case nil:
		return nil
	}
	return v
}

// compact returns a JSON value as compact JSON, with its keys sorted.
func compact(v any) string {
	if v == nil {
		return "none"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// namer names Swarm's objects by their IDs.
type namer struct {
	// networks are the networks' names by their IDs.
	networks map[string]string
}

// network returns the name of a network that a spec attaches to, by ID or
// name.
func (n namer) network(target string) string {
	if name, ok := n.networks[target]; ok {
		return name
	}
	return target
}

// taskForm returns a task template, the spec's or a task's, in the form
// that's compared: the networks by name, the configs and secrets without
// their IDs, without the defaults that Swarm fills in, and without
// ForceUpdate, which a deploy keeps as it is.
func (n namer) taskForm(t swarm.TaskSpec) map[string]any {
	t.ForceUpdate = 0
	if t.Runtime == swarm.RuntimeContainer {
		t.Runtime = ""
	}
	if cs := t.ContainerSpec; cs != nil {
		c := *cs
		if c.Isolation == "default" {
			c.Isolation = ""
		}
		c.Secrets = slices.Clone(c.Secrets)
		for i, s := range c.Secrets {
			s2 := *s
			s2.SecretID = ""
			c.Secrets[i] = &s2
		}
		c.Configs = slices.Clone(c.Configs)
		for i, s := range c.Configs {
			s2 := *s
			s2.ConfigID = ""
			c.Configs[i] = &s2
		}
		t.ContainerSpec = &c
	}
	t.Networks = slices.Clone(t.Networks)
	for i := range t.Networks {
		t.Networks[i].Target = n.network(t.Networks[i].Target)
	}
	slices.SortStableFunc(t.Networks, func(a, b swarm.NetworkAttachmentConfig) int { return cmp.Compare(a.Target, b.Target) })
	m, _ := normal(t).(map[string]any)
	if m == nil {
		m = map[string]any{}
	}
	return m
}

// endpointForm returns an endpoint spec without Swarm's defaults: the vip
// mode, tcp, and the ingress mode of a published port.
func endpointForm(e *swarm.EndpointSpec) any {
	if e == nil {
		return nil
	}
	c := *e
	if c.Mode == swarm.ResolutionModeVIP {
		c.Mode = ""
	}
	c.Ports = slices.Clone(c.Ports)
	for i := range c.Ports {
		if c.Ports[i].Protocol == network.TCP {
			c.Ports[i].Protocol = ""
		}
		if c.Ports[i].PublishMode == swarm.PortConfigPublishModeIngress {
			c.Ports[i].PublishMode = ""
		}
	}
	return normal(c)
}

// specForm returns what a deploy sets of a service, besides its task
// template and endpoint: its labels, mode, and update and rollback
// configs.
func specForm(s swarm.ServiceSpec) any {
	return normal(struct {
		Labels         map[string]string
		Mode           swarm.ServiceMode
		UpdateConfig   *swarm.UpdateConfig
		RollbackConfig *swarm.UpdateConfig
	}{s.Labels, normalMode(s.Mode), s.UpdateConfig, s.RollbackConfig})
}

// normalMode returns the mode as the engine fills it in (moby's
// daemon/cluster/convert/service.go): no mode, or a replicated one without
// replicas, is 1 replica; a replicated job's max_concurrent is 1, and its
// total_completions max_concurrent, when they're left out.
func normalMode(m swarm.ServiceMode) swarm.ServiceMode {
	switch {
	case m.Global != nil, m.GlobalJob != nil:
		return m
	case m.ReplicatedJob != nil:
		j := *m.ReplicatedJob
		if j.MaxConcurrent == nil {
			j.MaxConcurrent = new(uint64(1))
		}
		if j.TotalCompletions == nil {
			j.TotalCompletions = new(*j.MaxConcurrent)
		}
		return swarm.ServiceMode{ReplicatedJob: &j}
	case m.Replicated != nil && m.Replicated.Replicas != nil:
		return m
	}
	return swarm.ServiceMode{Replicated: &swarm.ReplicatedService{Replicas: new(uint64(1))}}
}

// fieldItems returns the items of each compared field of the spec, as lines
// of text, by the field's name: never a value of the environment. The task
// template's other fields are task_template's, as compact JSON.
func (n namer) fieldItems(s swarm.ServiceSpec) map[string][]string {
	out := map[string][]string{}
	tt := s.TaskTemplate
	cs := tt.ContainerSpec
	if cs == nil {
		cs = &swarm.ContainerSpec{}
	}
	out["image"] = []string{cs.Image}
	// The names in the spec's order, which Swarm compares too: docker/cli
	// sorts them, and a service that something else changed may have
	// another order.
	for _, kv := range cs.Env {
		k, _, _ := strings.Cut(kv, "=")
		out["environment"] = append(out["environment"], k)
	}
	for _, m := range cs.Mounts {
		line := string(m.Type) + " " + cmp.Or(m.Source, "(anonymous)") + ":" + m.Target
		if m.ReadOnly {
			line += ":ro"
		}
		rest := m
		rest.Type, rest.Source, rest.Target, rest.ReadOnly = "", "", "", false
		if o := normal(rest); o != nil {
			line += " " + compact(o)
		}
		out["mounts"] = append(out["mounts"], line)
	}
	for _, c := range cs.Configs {
		out["configs"] = append(out["configs"], fileRef(c.ConfigName, c.File, c.Runtime != nil))
	}
	for _, c := range cs.Secrets {
		out["secrets"] = append(out["secrets"], fileRef(c.SecretName, (*swarm.ConfigReferenceFileTarget)(c.File), false))
	}
	if p := tt.Placement; p != nil {
		for _, c := range p.Constraints {
			out["placement"] = append(out["placement"], "constraint "+c)
		}
		for _, pr := range p.Preferences {
			if pr.Spread != nil {
				out["placement"] = append(out["placement"], "spread "+pr.Spread.SpreadDescriptor)
			}
		}
		if p.MaxReplicas > 0 {
			out["placement"] = append(out["placement"], fmt.Sprintf("max_replicas %d", p.MaxReplicas))
		}
		for _, pl := range p.Platforms {
			out["placement"] = append(out["placement"], "platform "+strings.Trim(pl.OS+"/"+pl.Architecture, "/"))
		}
	}
	if s.EndpointSpec != nil {
		for _, p := range s.EndpointSpec.Ports {
			line := fmt.Sprintf("%d:%d/%s", p.PublishedPort, p.TargetPort, cmp.Or(string(p.Protocol), "tcp"))
			if p.PublishMode != "" && p.PublishMode != swarm.PortConfigPublishModeIngress {
				line += " (" + string(p.PublishMode) + ")"
			}
			out["ports"] = append(out["ports"], line)
		}
		if m := s.EndpointSpec.Mode; m != "" && m != swarm.ResolutionModeVIP {
			out["ports"] = append(out["ports"], "endpoint_mode "+string(m))
		}
	}
	for _, nw := range tt.Networks {
		line := n.network(nw.Target)
		if len(nw.Aliases) > 0 {
			line += " aliases " + strings.Join(slices.Sorted(slices.Values(nw.Aliases)), ",")
		}
		out["networks"] = append(out["networks"], line)
	}
	// By name, as docker/cli sorts them, whatever the IDs' order.
	slices.Sort(out["networks"])
	if r := tt.Resources; r != nil {
		if o := normal(r.Limits); o != nil {
			out["resources"] = append(out["resources"], "limits "+compact(o))
		}
		if o := normal(r.Reservations); o != nil {
			out["resources"] = append(out["resources"], "reservations "+compact(o))
		}
	}
	out["mode"] = []string{modeLine(normalMode(s.Mode))}
	for _, k := range slices.Sorted(maps.Keys(s.Labels)) {
		out["labels"] = append(out["labels"], k+"="+s.Labels[k])
	}
	for _, k := range slices.Sorted(maps.Keys(cs.Labels)) {
		out["container_labels"] = append(out["container_labels"], k+"="+cs.Labels[k])
	}
	if o := normal(s.UpdateConfig); o != nil {
		out["update_config"] = []string{compact(o)}
	}
	if o := normal(s.RollbackConfig); o != nil {
		out["rollback_config"] = []string{compact(o)}
	}
	// The rest of the task template.
	rest := n.taskForm(tt)
	if c, ok := rest["ContainerSpec"].(map[string]any); ok {
		for _, k := range []string{"Image", "Env", "Mounts", "Configs", "Secrets", "Labels"} {
			delete(c, k)
		}
		if len(c) == 0 {
			delete(rest, "ContainerSpec")
		}
	}
	for _, k := range []string{"Placement", "Networks", "Resources"} {
		delete(rest, k)
	}
	if len(rest) > 0 {
		out["task_template"] = []string{compact(rest)}
	}
	return out
}

// fileRef is a config's or a secret's reference, as a line of text.
func fileRef(name string, f *swarm.ConfigReferenceFileTarget, runtime bool) string {
	if runtime {
		return name + " (runtime)"
	}
	if f == nil {
		return name
	}
	line := name + " -> " + f.Name
	if f.UID != "0" && f.UID != "" || f.GID != "0" && f.GID != "" || f.Mode != 0o444 && f.Mode != 0 {
		line += fmt.Sprintf(" (uid %s, gid %s, mode %#o)", cmp.Or(f.UID, "0"), cmp.Or(f.GID, "0"), uint32(f.Mode))
	}
	return line
}

// modeLine is a service's mode, as a line of text.
func modeLine(m swarm.ServiceMode) string {
	switch {
	case m.Global != nil:
		return "global"
	case m.ReplicatedJob != nil:
		line := "replicated-job"
		if m.ReplicatedJob.MaxConcurrent != nil {
			line += fmt.Sprintf(", max_concurrent %d", *m.ReplicatedJob.MaxConcurrent)
		}
		if m.ReplicatedJob.TotalCompletions != nil {
			line += fmt.Sprintf(", total_completions %d", *m.ReplicatedJob.TotalCompletions)
		}
		return line
	case m.GlobalJob != nil:
		return "global-job"
	case m.Replicated != nil && m.Replicated.Replicas != nil:
		return fmt.Sprintf("replicated, %d replicas", *m.Replicated.Replicas)
	}
	return "replicated"
}

// fieldOrder is the order of a preview's changes.
var fieldOrder = []string{"image", "environment", "environment_values", "mounts", "configs", "secrets", "placement",
	"ports", "networks", "resources", "mode", "labels", "container_labels", "update_config", "rollback_config",
	"task_template"}

// changes returns the fields that change from before to after, in
// fieldOrder: environment_values names the variables whose values change,
// never the values.
func (n namer) changes(before, after swarm.ServiceSpec) []protocol.FieldChange {
	b, a := n.fieldItems(before), n.fieldItems(after)
	var out []protocol.FieldChange
	for _, f := range fieldOrder {
		if f == "environment_values" {
			if names := changedValues(before, after); len(names) > 0 {
				out = append(out, protocol.FieldChange{Field: f, Before: names, After: names})
			}
			continue
		}
		if !slices.Equal(b[f], a[f]) {
			out = append(out, protocol.FieldChange{Field: f, Before: orNone(b[f]), After: orNone(a[f])})
		}
	}
	return out
}

// otherChange returns the change of the task templates' forms, by the keys
// that differ, for an update whose listed fields don't show it: the
// preview never says that a service changes without saying where.
func (n namer) otherChange(before, after swarm.ServiceSpec) protocol.FieldChange {
	b, a := n.taskForm(before.TaskTemplate), n.taskForm(after.TaskTemplate)
	keys := differingKeys(b, a)
	if len(keys) == 0 {
		keys = []string{"the spec, outside its task template"}
	}
	return protocol.FieldChange{Field: "task_template", Before: keys, After: keys}
}

func orNone(items []string) []string {
	if items == nil {
		return []string{}
	}
	return items
}

// changedValues returns the names of the environment variables that both
// specs have, with other values.
func changedValues(before, after swarm.ServiceSpec) []string {
	env := func(s swarm.ServiceSpec) map[string]string {
		out := map[string]string{}
		if cs := s.TaskTemplate.ContainerSpec; cs != nil {
			for _, kv := range cs.Env {
				k, v, _ := strings.Cut(kv, "=")
				out[k] = v
			}
		}
		return out
	}
	b, a := env(before), env(after)
	var out []string
	for _, k := range slices.Sorted(maps.Keys(a)) {
		if v, ok := b[k]; ok && v != a[k] {
			out = append(out, k)
		}
	}
	return out
}

// restartOf returns whether a deploy of the new spec would replace the
// service's running tasks, and why, as swarmkit's IsTaskDirty decides it
// (manager/orchestrator/task.go): a task whose spec differs from the new
// task template, or whose endpoint differs, is replaced, unless only its
// placement differs, and its node satisfies the new constraints. Where it
// can't tell, it's maybe: a digest that couldn't be resolved, a constraint
// that it can't evaluate, or a task's node that it doesn't know.
func (n namer) restartOf(running swarm.Service, next swarm.ServiceSpec, tasks []swarm.Task, nodes map[string]swarm.Node,
	imageUnknown bool) (string, []string) {
	nextTask := n.taskForm(next.TaskTemplate)
	endpointChanged := !reflect.DeepEqual(endpointForm(running.Spec.EndpointSpec), endpointForm(next.EndpointSpec))
	if jobMode(next.Mode) {
		return protocol.RestartYes, []string{"it's a job: Swarm runs it again on every update of the service, even one that changes nothing"}
	}
	var yes, maybe []string
	if imageUnknown {
		maybe = append(maybe, "its image's digest couldn't be resolved, which the deploy pins if it can")
	}
	for _, t := range tasks {
		current := n.taskForm(t.Spec)
		if imageUnknown {
			// The image is the one thing it can't tell: the rest decides.
			setImage(current, "")
			setImage(nextTask, "")
		}
		// The engine's tasks don't show their endpoint: the service's is the
		// one that its tasks were given.
		if endpointChanged {
			yes = append(yes, "its endpoint changes: published ports or the endpoint mode")
			break
		}
		if reflect.DeepEqual(current, nextTask) {
			continue
		}
		if placementOnly(current, nextTask) {
			node, known := nodes[t.NodeID]
			if !known {
				maybe = append(maybe, "only its placement changes, and the worker doesn't know the node of the task "+t.ID)
				continue
			}
			ok, err := satisfies(next.TaskTemplate.Placement, node)
			switch {
			case err != nil:
				maybe = append(maybe, "only its placement changes, and the worker can't evaluate it: "+err.Error())
			case !ok:
				yes = append(yes, "only its placement changes, and the node "+cmp.Or(node.Description.Hostname, node.ID)+
					" of a task doesn't satisfy it")
			}
			continue
		}
		yes = append(yes, "its task template changes: "+strings.Join(differingKeys(current, nextTask), ", "))
		break
	}
	switch {
	case len(yes) > 0:
		return protocol.RestartYes, compactReasons(yes)
	case len(maybe) > 0:
		return protocol.RestartMaybe, compactReasons(maybe)
	}
	return protocol.RestartNo, []string{}
}

// setImage sets the image of a task template's form.
func setImage(form map[string]any, image string) {
	c, _ := form["ContainerSpec"].(map[string]any)
	if c == nil {
		return
	}
	if image == "" {
		delete(c, "Image")
		return
	}
	c["Image"] = image
}

// compactReasons drops the reasons that repeat.
func compactReasons(rs []string) []string {
	var out []string
	for _, r := range rs {
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

// differingKeys returns the top-level keys of a task template's form, and
// of its container spec, whose values differ, such as ContainerSpec.Image.
func differingKeys(a, b map[string]any) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(union(a, b))) {
		if reflect.DeepEqual(a[k], b[k]) {
			continue
		}
		if k == "ContainerSpec" {
			ac, _ := a[k].(map[string]any)
			bc, _ := b[k].(map[string]any)
			for _, ck := range slices.Sorted(maps.Keys(union(ac, bc))) {
				if !reflect.DeepEqual(ac[ck], bc[ck]) {
					out = append(out, "ContainerSpec."+ck)
				}
			}
			continue
		}
		out = append(out, k)
	}
	return out
}

func union(a, b map[string]any) map[string]any {
	out := map[string]any{}
	maps.Copy(out, a)
	maps.Copy(out, b)
	return out
}

// placementOnly reports whether two task templates' forms differ in their
// placement alone.
func placementOnly(a, b map[string]any) bool {
	if reflect.DeepEqual(a["Placement"], b["Placement"]) {
		return false
	}
	a2, b2 := maps.Clone(a), maps.Clone(b)
	delete(a2, "Placement")
	delete(b2, "Placement")
	return reflect.DeepEqual(a2, b2)
}

// jobMode reports whether the mode is a job's.
func jobMode(m swarm.ServiceMode) bool {
	return m.ReplicatedJob != nil || m.GlobalJob != nil
}

// The forms of swarmkit's placement constraints (manager/constraint).
var (
	constraintKey   = regexp.MustCompile(`^(?i)[a-z_][a-z0-9\-_.]+$`)
	constraintValue = regexp.MustCompile(`^(?i)[a-z0-9:\-_\s\.\*\(\)\?\+\[\]\\\^\$\|\/]+$`)
)

// satisfies reports whether the node satisfies the placement's
// constraints, as swarmkit's constraint.NodeMatches decides it: each
// key==value or key!=value, compared without case, on node.id,
// node.hostname, node.ip, node.role, node.platform.os,
// node.platform.arch, node.labels.<label> and engine.labels.<label>. A
// constraint that swarmkit wouldn't parse is an error.
func satisfies(p *swarm.Placement, node swarm.Node) (bool, error) {
	if p == nil {
		return true, nil
	}
	for _, c := range p.Constraints {
		op, eq := "==", true
		if !strings.Contains(c, "==") {
			op, eq = "!=", false
		}
		key, value, found := strings.Cut(c, op)
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !found || !constraintKey.MatchString(key) || !constraintValue.MatchString(value) {
			return false, fmt.Errorf("the constraint %q isn't one that Swarm parses", c)
		}
		var what string
		lower := strings.ToLower(key)
		switch {
		case lower == "node.id":
			what = node.ID
		case lower == "node.hostname":
			what = node.Description.Hostname
		case lower == "node.ip":
			match, err := ipMatches(value, node.Status.Addr)
			if err != nil {
				return false, err
			}
			if match != eq {
				return false, nil
			}
			continue
		case lower == "node.role":
			what = string(node.Spec.Role)
		case lower == "node.platform.os":
			what = node.Description.Platform.OS
		case lower == "node.platform.arch":
			what = node.Description.Platform.Architecture
		case strings.HasPrefix(lower, "node.labels.") && len(key) > len("node.labels."):
			what = node.Spec.Labels[key[len("node.labels."):]]
		case strings.HasPrefix(lower, "engine.labels.") && len(key) > len("engine.labels."):
			what = node.Description.Engine.Labels[key[len("engine.labels."):]]
		default:
			// Swarm matches no node with a key that it doesn't know.
			return false, nil
		}
		if strings.EqualFold(value, what) != eq {
			return false, nil
		}
	}
	return true, nil
}

// ipMatches reports whether the node's address is the constraint's
// address, or in its subnet.
func ipMatches(value, addr string) (bool, error) {
	ip := net.ParseIP(addr)
	if want := net.ParseIP(value); want != nil {
		return want.Equal(ip), nil
	}
	if _, subnet, err := net.ParseCIDR(value); err == nil {
		return subnet.Contains(ip), nil
	}
	return false, fmt.Errorf("the constraint's address %q isn't an IP address or a subnet", value)
}

// imageParts returns an image reference without its digest, and its
// digest, or nil.
func imageParts(image string) (string, *string) {
	d := imageref.Digest(image)
	if d == nil {
		return image, nil
	}
	return strings.TrimSuffix(image, "@"+*d), d
}
