package swarm_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/mylab/protocol"
)

// The digests of the lab's recorded rec_agent, and another, as when the tag
// was pushed again.
const (
	agentDigest = "sha256:365a051f12e05767b598e643676f14a450fb678a75ccf2beb0052c95d5c73b83"
	movedDigest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	// registryPassword is the registry's password, which no answer may
	// hold.
	registryPassword = "fake-registry-password"
)

// The rec stack's file, as the lab's recorded specs show it: agent, a
// global busybox, and web, whose recorded environment was changed after
// its deploy, so that its order isn't docker/cli's.
const (
	agentFile = "services:\n  agent:\n    image: registry:5000/busybox:1.38.0\n    command: [\"sleep\", \"86400\"]\n" +
		"    deploy:\n      mode: global\n"
	webService = `  web:
    image: registry:5000/whoami:v1.12.0
    environment:
      API_TOKEN: ` + envValue + `
      EXTRA: "1"
      GREETING: hello
    volumes: [data:/data]
    secrets: [{source: pw, target: db_password}]
    configs: [{source: app, target: /etc/app.conf}]
    ports: ["8001:80"]
    deploy:
      replicas: 2
      labels: {team: lab}
      resources: {limits: {cpus: "0.5", memory: 64M}, reservations: {memory: 16M}}
      restart_policy: {condition: on-failure, delay: 5s, max_attempts: 3}
      placement: {constraints: [node.role==worker]}
      update_config: {parallelism: 1, delay: 2s, failure_action: pause, order: start-first}
`
	webObjects = "volumes:\n  data:\nconfigs:\n  app: {external: true, name: rec_app}\nsecrets:\n  pw: {external: true, name: rec_pw}\n"
)

// previewer is a querier whose engine has only rec_agent of the recorded
// services, unless all says otherwise, each placed on the platforms that
// the registry answers, and resolves its tag to its recorded digest.
func previewer(t *testing.T, all bool) *querier {
	t.Helper()
	q := newQuerier(t)
	if all {
		q.engine.SetRecorded("services", q.recordedServices())
	} else {
		q.onlyServices(agentID)
	}
	q.engine.SetDigest("registry:5000/busybox:1.38.0", agentDigest)
	return q
}

// onlyServices keeps the recorded services with the IDs.
func (q *querier) onlyServices(ids ...string) {
	q.t.Helper()
	var keep []map[string]any
	for _, s := range q.recordedServices() {
		if slices.Contains(ids, s["ID"].(string)) {
			keep = append(keep, s)
		}
	}
	q.engine.SetRecorded("services", keep)
}

// recordedServices returns the recorded list of the services, as JSON,
// each placed on linux/arm64, the platform that the engine's registry
// answers for every image, as a deploy places them (#242).
func (q *querier) recordedServices() []map[string]any {
	q.t.Helper()
	b, err := readTestdata("swarmtest/testdata/lab/services.json")
	if err != nil {
		q.t.Fatal(err)
	}
	var out []map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		q.t.Fatal(err)
	}
	for _, s := range out {
		setPlatforms(s, map[string]any{"Architecture": "arm64", "OS": "linux"})
	}
	return out
}

// setPlatforms sets the platforms of a recorded service's placement.
func setPlatforms(service map[string]any, platforms ...map[string]any) {
	tt := service["Spec"].(map[string]any)["TaskTemplate"].(map[string]any)
	p, _ := tt["Placement"].(map[string]any)
	if p == nil {
		p = map[string]any{}
		tt["Placement"] = p
	}
	p["Platforms"] = platforms
}

// preview previews the file as the rec stack's, with a registry's
// credential, and fails the test when the answer holds a secret value.
func (q *querier) preview(file string, objects ...protocol.PreviewObject) protocol.StackPreview {
	q.t.Helper()
	p := get(q, protocol.PreviewStack, protocol.PreviewStackRequest{Stack: "rec", Compose: file, Objects: objects,
		RegistryAuth: []protocol.RegistryAuth{{Host: "registry:5000", Username: "lab", Password: registryPassword}}})
	if b, _ := json.Marshal(p); strings.Contains(string(b), registryPassword) {
		q.t.Errorf("the preview holds the registry's password: %s", b)
	}
	return p
}

// service returns the preview of the service with the name, or fails.
func service(t *testing.T, p protocol.StackPreview, name string) protocol.ServicePreview {
	t.Helper()
	for _, s := range p.Services {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("the preview has no %s: %+v", name, p.Services)
	return protocol.ServicePreview{}
}

// onlyReads fails the test unless the engine got GET requests alone: a
// preview creates, changes and removes nothing.
func onlyReads(t *testing.T, e *swarmtest.Engine) {
	t.Helper()
	for _, r := range e.Requests() {
		if !strings.HasPrefix(r, "GET ") && !strings.HasPrefix(r, "HEAD ") {
			t.Errorf("the preview made the request %s", r)
		}
	}
}

// A file whose services are those that run, as docker stack deploy would
// send them, with the tag's digest the one that runs, previews as
// unchanged: none restarts, and nothing is created.
func TestPreviewUnchanged(t *testing.T) {
	q := previewer(t, false)
	p := q.preview(agentFile)
	a := service(t, p, "rec_agent")
	if a.Action != protocol.PreviewUnchanged || a.Restart != protocol.RestartNo || len(a.Changes) != 0 || len(a.Reasons) != 0 {
		t.Errorf("rec_agent's preview is %+v", a)
	}
	if im := a.Image; im == nil || im.Image != "registry:5000/busybox:1.38.0" || im.RunningDigest == nil ||
		*im.RunningDigest != agentDigest || im.Digest == nil || *im.Digest != agentDigest || im.TagMoved || im.Error != "" {
		t.Errorf("rec_agent's image is %+v", a.Image)
	}
	if len(p.Services) != 1 || len(p.Networks) != 0 || len(p.Configs) != 0 || len(p.Secrets) != 0 {
		t.Errorf("the preview is %+v", p)
	}
	// The querier's worker has no docker CLI.
	if !slices.Equal(p.Warnings, []string{"the host has no docker CLI: a deploy would fail with docker_unavailable"}) {
		t.Errorf("the warnings are %q", p.Warnings)
	}
	onlyReads(t, q.engine)
}

// A service that a restart forced (DEP-12), whose TaskTemplate.ForceUpdate
// counts the restarts, previews as unchanged: a deploy keeps the counter,
// so it doesn't undo the restart, nor restarts the tasks again.
func TestPreviewRestarted(t *testing.T) {
	q := previewer(t, false)
	var services []map[string]any
	for _, s := range q.recordedServices() {
		if s["ID"] == agentID {
			s["Spec"].(map[string]any)["TaskTemplate"].(map[string]any)["ForceUpdate"] = 3
			services = append(services, s)
		}
	}
	q.engine.SetRecorded("services", services)
	if a := service(t, q.preview(agentFile), "rec_agent"); a.Action != protocol.PreviewUnchanged ||
		a.Restart != protocol.RestartNo || len(a.Changes) != 0 {
		t.Errorf("a restarted rec_agent's preview is %+v", a)
	}
}

// A file that pins its images' digests, as the running service does,
// previews as unchanged, and asks the registry only for its platforms, as
// the deploy does.
func TestPreviewPinned(t *testing.T) {
	q := previewer(t, false)
	pinned := "registry:5000/busybox:1.38.0@" + agentDigest
	var services []map[string]any
	for _, s := range q.recordedServices() {
		if s["ID"] == agentID {
			// As a deploy of the pinned file labelled it.
			spec := s["Spec"].(map[string]any)
			spec["Labels"].(map[string]any)["com.docker.stack.image"] = pinned
			services = append(services, s)
		}
	}
	q.engine.SetRecorded("services", services)
	p := q.preview(strings.Replace(agentFile, "busybox:1.38.0", "busybox:1.38.0@"+agentDigest, 1))
	if a := service(t, p, "rec_agent"); a.Action != protocol.PreviewUnchanged || a.Restart != protocol.RestartNo ||
		a.Image.Digest == nil || *a.Image.Digest != agentDigest {
		t.Errorf("rec_agent's preview is %+v, its image %+v", a, a.Image)
	}
	if users := q.engine.DistributionUsers(); !slices.Equal(users, []string{"lab"}) {
		t.Errorf("the registry was asked with %q", users)
	}
}

// A tag that names another digest now shows the digest that runs and the
// one that the deploy would pin, and restarts the tasks.
func TestPreviewMovedTag(t *testing.T) {
	q := previewer(t, false)
	q.engine.SetDigest("registry:5000/busybox:1.38.0", movedDigest)
	a := service(t, q.preview(agentFile), "rec_agent")
	if a.Action != protocol.PreviewUpdate || a.Restart != protocol.RestartYes || a.Image == nil || !a.Image.TagMoved ||
		*a.Image.RunningDigest != agentDigest || *a.Image.Digest != movedDigest {
		t.Fatalf("rec_agent's preview is %+v, its image %+v", a, a.Image)
	}
	want := protocol.FieldChange{Field: "image", Before: []string{"registry:5000/busybox:1.38.0@" + agentDigest},
		After: []string{"registry:5000/busybox:1.38.0@" + movedDigest}}
	if len(a.Changes) != 1 || !equalChange(a.Changes[0], want) {
		t.Errorf("the changes are %+v", a.Changes)
	}
	if len(a.Reasons) == 0 || a.Reasons[0] != "its image's tag names another digest now" {
		t.Errorf("the reasons are %q", a.Reasons)
	}
	if users := q.engine.DistributionUsers(); !slices.Equal(users, []string{"lab"}) {
		t.Errorf("the registry was asked with %q", users)
	}
	onlyReads(t, q.engine)
}

func equalChange(a, b protocol.FieldChange) bool {
	return a.Field == b.Field && slices.Equal(a.Before, b.Before) && slices.Equal(a.After, b.After)
}

// A service of the stack that the file no longer has is removed, by
// --prune; another stack's and one outside any stack aren't the stack's.
func TestPreviewRemoved(t *testing.T) {
	q := previewer(t, true)
	p := q.preview(agentFile)
	if w := service(t, p, "rec_web"); w.Action != protocol.PreviewRemove || w.Restart != protocol.RestartNo || w.Image != nil {
		t.Errorf("rec_web's preview is %+v", w)
	}
	for _, s := range p.Services {
		if s.Name == "plain" {
			t.Errorf("a service outside the stack is in its preview: %+v", s)
		}
	}
	onlyReads(t, q.engine)
}

// Adding a placement constraint restarts the tasks whose nodes don't
// satisfy it, as swarmkit decides; one that every task's node satisfies
// changes the placement, and restarts nothing.
func TestPreviewPlacement(t *testing.T) {
	withConstraint := func(c string) string {
		return agentFile + "      placement:\n        constraints: [\"" + c + "\"]\n"
	}
	q := previewer(t, false)
	a := service(t, q.preview(withConstraint("node.labels.db==true")), "rec_agent")
	if a.Action != protocol.PreviewUpdate || a.Restart != protocol.RestartYes ||
		!strings.Contains(strings.Join(a.Reasons, " "), "doesn't satisfy it") {
		t.Errorf("with a constraint that no node satisfies, rec_agent's preview is %+v", a)
	}
	want := protocol.FieldChange{Field: "placement", Before: []string{"platform linux/arm64"},
		After: []string{"constraint node.labels.db==true", "platform linux/arm64"}}
	if len(a.Changes) != 1 || !equalChange(a.Changes[0], want) {
		t.Errorf("the changes are %+v", a.Changes)
	}

	a = service(t, q.preview(withConstraint("node.platform.os==linux")), "rec_agent")
	if a.Action != protocol.PreviewUpdate || a.Restart != protocol.RestartNo || len(a.Changes) != 1 || a.Changes[0].Field != "placement" {
		t.Errorf("with a constraint that every node satisfies, rec_agent's preview is %+v", a)
	}

	a = service(t, q.preview(withConstraint("node.labels.zone ~ a")), "rec_agent")
	if a.Restart != protocol.RestartMaybe {
		t.Errorf("with a constraint that Swarm doesn't parse, rec_agent's preview is %+v", a)
	}
	onlyReads(t, q.engine)
}

// The environment's values never appear, a changed one is named, and the
// registry's password neither; a service whose environment Swarm holds in
// another order than docker/cli's restarts, which the preview says.
func TestPreviewSecrets(t *testing.T) {
	q := previewer(t, true)
	q.engine.SetDigest("registry:5000/whoami:v1.12.0", recWebDigest)
	file := agentFile + webService + webObjects
	w := service(t, q.preview(file), "rec_web")
	want := protocol.FieldChange{Field: "environment", Before: []string{"API_TOKEN", "GREETING", "EXTRA"},
		After: []string{"API_TOKEN", "EXTRA", "GREETING"}}
	if w.Action != protocol.PreviewUpdate || w.Restart != protocol.RestartYes || len(w.Changes) != 1 || !equalChange(w.Changes[0], want) {
		t.Errorf("rec_web's preview is %+v", w)
	}

	const newValue = "another-secret-token-9c1d"
	p := q.preview(strings.Replace(file, envValue, newValue, 1))
	b, _ := json.Marshal(p)
	if strings.Contains(string(b), newValue) {
		t.Errorf("the preview holds the new value: %s", b)
	}
	w = service(t, p, "rec_web")
	if i := slices.IndexFunc(w.Changes, func(c protocol.FieldChange) bool { return c.Field == "environment_values" }); i < 0 ||
		!slices.Equal(w.Changes[i].After, []string{"API_TOKEN"}) {
		t.Errorf("rec_web's changes are %+v", w.Changes)
	}
	onlyReads(t, q.engine)
}

// A new service, config and network are created; an external network that
// doesn't exist is a warning; and a registry that can't be reached leaves
// the digest unknown, and the restart maybe, never a guess.
func TestPreviewCreatesAndUnknowns(t *testing.T) {
	q := previewer(t, false)
	file := agentFile + "  cache:\n    image: registry:5000/redis:7\n    networks: [back, outside]\n" +
		"    configs: [{source: conf, target: /etc/redis.conf}]\n" +
		"networks:\n  back: {}\n  outside: {external: true, name: nowhere}\n" +
		"configs:\n  conf: {external: true, name: rec_conf_0123456789ab}\n"
	p := q.preview(file, protocol.PreviewObject{Kind: protocol.ObjectConfig, Key: "conf", Name: "rec_conf_0123456789ab"})
	c := service(t, p, "rec_cache")
	if c.Action != protocol.PreviewCreate || c.Restart != protocol.RestartNo || c.Image == nil || c.Image.Digest != nil ||
		!strings.Contains(c.Image.Error, "pull access denied") {
		t.Errorf("rec_cache's preview is %+v, its image %+v", c, c.Image)
	}
	for _, ch := range c.Changes {
		if len(ch.Before) != 0 || len(ch.After) == 0 {
			t.Errorf("a created service's change is %+v", ch)
		}
	}
	if fields := changeFields(c.Changes); !slices.Equal(fields, []string{"image", "configs", "networks", "mode", "labels",
		"container_labels"}) {
		t.Errorf("a created service's changes are %v", fields)
	}
	if !slices.Equal(p.Networks, []protocol.ObjectPreview{{Name: "rec_back", Action: protocol.PreviewCreate}}) ||
		!slices.Equal(p.Configs, []protocol.ObjectPreview{{Name: "rec_conf_0123456789ab", Action: protocol.PreviewCreate}}) {
		t.Errorf("the objects are %+v, %+v", p.Networks, p.Configs)
	}
	if !slices.Contains(p.Warnings, "the external network nowhere doesn't exist: the deploy would fail") {
		t.Errorf("the warnings are %q", p.Warnings)
	}

	// rec_agent's registry can't be reached now.
	q = newQuerier(t)
	q.onlyServices(agentID)
	a := service(t, q.preview(agentFile), "rec_agent")
	if a.Action != protocol.PreviewUpdate || a.Restart != protocol.RestartMaybe || a.Image.Digest != nil || a.Image.TagMoved {
		t.Errorf("without its registry, rec_agent's preview is %+v, its image %+v", a, a.Image)
	}
	// Its platforms are unknown too, and none is listed as removed.
	if fields := changeFields(a.Changes); !slices.Equal(fields, []string{"image"}) {
		t.Errorf("without its registry, rec_agent's changes are %+v", a.Changes)
	}
	onlyReads(t, q.engine)
}

// The deploy places a service on the platforms of its image's index,
// which the registry answers, as the Docker client does: without
// attestations, an arm architecture as none, each os and architecture
// once. A service that runs on them previews as unchanged, and a new one
// shows them (#242).
func TestPreviewPlatforms(t *testing.T) {
	q := previewer(t, false)
	q.engine.SetPlatforms("linux/amd64", "linux/arm64/v8", "linux/arm/v7", "linux/arm/v6", "linux/arm64", "unknown/unknown")
	var services []map[string]any
	for _, s := range q.recordedServices() {
		if s["ID"] == agentID {
			setPlatforms(s, map[string]any{"Architecture": "amd64", "OS": "linux"},
				map[string]any{"Architecture": "arm64", "OS": "linux"}, map[string]any{"OS": "linux"})
			services = append(services, s)
		}
	}
	q.engine.SetRecorded("services", services)
	a := service(t, q.preview(agentFile), "rec_agent")
	if a.Action != protocol.PreviewUnchanged || a.Restart != protocol.RestartNo || len(a.Changes) != 0 {
		t.Errorf("rec_agent on its image's platforms previews as %+v", a)
	}

	q.engine.SetDigest("registry:5000/redis:7", movedDigest)
	c := service(t, q.preview(agentFile+"  cache:\n    image: registry:5000/redis:7\n"), "rec_cache")
	i := slices.IndexFunc(c.Changes, func(ch protocol.FieldChange) bool { return ch.Field == "placement" })
	if c.Action != protocol.PreviewCreate || i < 0 ||
		!slices.Equal(c.Changes[i].After, []string{"platform linux/amd64", "platform linux/arm64", "platform linux"}) {
		t.Errorf("a new service's preview is %+v", c)
	}

	// Platforms that the deploy would change, such as an image's index
	// with fewer of them, change the placement alone, which restarts no
	// task: Swarm's placement check is of the constraints.
	q.engine.SetPlatforms("linux/arm64")
	a = service(t, q.preview(agentFile), "rec_agent")
	want := protocol.FieldChange{Field: "placement",
		Before: []string{"platform linux/amd64", "platform linux/arm64", "platform linux"}, After: []string{"platform linux/arm64"}}
	if a.Action != protocol.PreviewUpdate || a.Restart != protocol.RestartNo || len(a.Changes) != 1 || !equalChange(a.Changes[0], want) {
		t.Errorf("rec_agent on fewer platforms previews as %+v", a)
	}
	onlyReads(t, q.engine)
}

// A request that a deploy would refuse is refused, before the engine is
// asked anything but whether it's a manager.
func TestPreviewRefuses(t *testing.T) {
	q := previewer(t, false)
	for name, req := range map[string]protocol.PreviewStackRequest{
		"a bad stack name":    {Stack: "Rec", Compose: agentFile},
		"a reserved variable": {Stack: "rec", Compose: agentFile, Env: map[string]string{"DOCKER_HOST": "tcp://x"}},
		"another stack's object": {Stack: "rec", Compose: agentFile,
			Objects: []protocol.PreviewObject{{Kind: protocol.ObjectConfig, Key: "app", Name: "other_app_0123456789ab"}}},
		"a file that doesn't load": {Stack: "rec", Compose: "services:\n  web:\n    image: [x]\n"},
	} {
		_, err := call(q, protocol.PreviewStack, req)
		checkCode(t, name, err, protocol.CodeBadRequest)
	}
	onlyReads(t, q.engine)
}

// readTestdata reads a file of the tests' data.
func readTestdata(path string) ([]byte, error) {
	return os.ReadFile(path) //nolint:gosec // G304: the tests' own files.
}

// changeFields returns the fields of the changes, in order.
func changeFields(cs []protocol.FieldChange) []string {
	out := []string{}
	for _, c := range cs {
		out = append(out, c.Field)
	}
	return out
}

// A service that the file gives no replicas runs with 1, which the engine
// fills in: it previews as unchanged, as one with replicas: 1 does; 2 is a
// change of its mode that restarts nothing.
func TestPreviewReplicasDefault(t *testing.T) {
	q := previewer(t, false)
	var services []map[string]any
	for _, s := range q.recordedServices() {
		if s["ID"] == agentID {
			s["Spec"].(map[string]any)["Mode"] = map[string]any{"Replicated": map[string]any{"Replicas": 1}}
			services = append(services, s)
		}
	}
	q.engine.SetRecorded("services", services)
	file := strings.TrimSuffix(agentFile, "    deploy:\n      mode: global\n")
	for _, f := range []string{file, file + "    deploy:\n      replicas: 1\n"} {
		if a := service(t, q.preview(f), "rec_agent"); a.Action != protocol.PreviewUnchanged || len(a.Changes) != 0 {
			t.Errorf("rec_agent's preview of %q is %+v", f, a)
		}
	}
	a := service(t, q.preview(file+"    deploy:\n      replicas: 2\n"), "rec_agent")
	want := protocol.FieldChange{Field: "mode", Before: []string{"replicated, 1 replicas"}, After: []string{"replicated, 2 replicas"}}
	if a.Action != protocol.PreviewUpdate || a.Restart != protocol.RestartNo || len(a.Changes) != 1 || !equalChange(a.Changes[0], want) {
		t.Errorf("with 2 replicas, rec_agent's preview is %+v", a)
	}
}
