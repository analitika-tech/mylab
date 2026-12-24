package swarm_test

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/myLab/protocol"
)

// The stack's objects in the fake engine before a deploy.
func seed(e *swarmtest.Engine) {
	managed := map[string]string{"com.docker.stack.namespace": "hello", "mylab.managed": "true"}
	// The current revision's config, which exists already.
	e.AddObject(swarmtest.Object{Kind: "config", Name: "hello_app_000000000002", Labels: managed, Data: []byte("level: info\n")})
	// An older revision's config and secret, one of them in use.
	e.AddObject(swarmtest.Object{Kind: "config", Name: "hello_app_000000000001", Labels: managed, Data: []byte("level: debug\n")})
	e.AddObject(swarmtest.Object{Kind: "secret", Name: "hello_pw_00000000000a", Labels: managed})
	e.AddObject(swarmtest.Object{Kind: "secret", Name: "hello_pw_00000000000b", Labels: managed})
	e.SetInUse("hello_pw_00000000000b")
	// The stack's objects that mylab doesn't manage, and another stack's.
	e.AddObject(swarmtest.Object{Kind: "config", Name: "hello_by_hand", Labels: map[string]string{
		"com.docker.stack.namespace": "hello",
	}})
	e.AddObject(swarmtest.Object{Kind: "secret", Name: "shared_tls"})
	e.AddObject(swarmtest.Object{Kind: "config", Name: "other_app_000000000001", Labels: map[string]string{
		"com.docker.stack.namespace": "other", "mylab.managed": "true",
	}})
}

func objectNames(objs []swarmtest.Object) []string {
	var out []string
	for _, o := range objs {
		out = append(out, o.Name)
	}
	return out
}

// The deploy's request with a config, a secret and a registry's credential.
func objectsRequest() protocol.DeployStackRequest {
	return protocol.DeployStackRequest{
		Stack: "hello", RevisionNumber: 5, Compose: "services: {}\n",
		Objects: []protocol.DeployObject{
			{Kind: protocol.ObjectConfig, Key: "app", Name: "hello_app_000000000002", Data: []byte("level: info\n")},
			{Kind: protocol.ObjectConfig, Key: "banner", Name: "hello_banner_000000000001", Data: []byte("welcome\n")},
			{Kind: protocol.ObjectSecret, Key: "pw", Name: "hello_pw_00000000000c", Label: "DB_PASSWORD",
				Data: []byte("fake-db-password")},
		},
		RegistryAuth: []protocol.RegistryAuth{
			{Host: "registry:5000", Username: "fake-user", Password: "fake-registry-password"},
			{Host: "docker.io", Username: "fake-hub-user", Password: "fake-hub-password"},
		},
	}
}

// The worker creates only the objects that don't exist, with both labels;
// a successful deploy removes exactly the stack's managed objects of older
// revisions, and says which it couldn't.
func TestObjects(t *testing.T) {
	d := newDeployer(t, script{Lines: []string{"Updating service hello_web"}})
	seed(d.engine)
	out, end, err := drain(d.open(timeout(t), objectsRequest()))
	if err != nil || end.ExitCode != 0 {
		t.Fatalf("the deploy ended with %+v, %v", end, err)
	}
	if got := d.engine.Created(); !slices.Equal(got, []string{"hello_banner_000000000001", "hello_pw_00000000000c"}) {
		t.Errorf("the worker created %v", got)
	}
	for _, kind := range []string{"config", "secret"} {
		for _, o := range d.engine.Objects(kind) {
			if slices.Contains(d.engine.Created(), o.Name) && !maps.Equal(o.Labels, map[string]string{
				"com.docker.stack.namespace": "hello", "mylab.managed": "true",
			}) {
				t.Errorf("the %s %s has the labels %v", kind, o.Name, o.Labels)
			}
		}
	}
	secrets := d.engine.Objects("secret")
	if i := slices.IndexFunc(secrets, func(o swarmtest.Object) bool { return o.Name == "hello_pw_00000000000c" }); i < 0 ||
		string(secrets[i].Data) != "fake-db-password" {
		t.Errorf("the new secret isn't there, with its value: %v", objectNames(secrets))
	}
	wantConfigs := []string{"hello_app_000000000002", "hello_banner_000000000001", "hello_by_hand", "other_app_000000000001"}
	if got := objectNames(d.engine.Objects("config")); !slices.Equal(got, wantConfigs) {
		t.Errorf("the configs left are %v, want %v", got, wantConfigs)
	}
	wantSecrets := []string{"hello_pw_00000000000b", "hello_pw_00000000000c", "shared_tls"}
	if got := objectNames(d.engine.Objects("secret")); !slices.Equal(got, wantSecrets) {
		t.Errorf("the secrets left are %v, want %v", got, wantSecrets)
	}
	want := []protocol.RemovedObject{{Kind: "config", Name: "hello_app_000000000001"}, {Kind: "secret", Name: "hello_pw_00000000000a"}}
	if !slices.Equal(end.RemovedObjects, want) {
		t.Errorf("the end's removed objects are %v, want %v", end.RemovedObjects, want)
	}
	if !strings.Contains(out, "Couldn't remove the secret hello_pw_00000000000b, of an older revision") ||
		!strings.Contains(out, "is in use") || !strings.Contains(out, "Removed the config hello_app_000000000001") {
		t.Errorf("the output is %q", out)
	}
}

// A deploy that fails removes nothing, and its objects stay.
func TestFailedDeployKeepsObjects(t *testing.T) {
	d := newDeployer(t, script{Exit: 1})
	seed(d.engine)
	_, end, err := drain(d.open(timeout(t), objectsRequest()))
	if err != nil || end.ExitCode != 1 || len(end.RemovedObjects) != 0 {
		t.Fatalf("the deploy ended with %+v, %v", end, err)
	}
	if got := objectNames(d.engine.Objects("config")); len(got) != 5 {
		t.Errorf("the configs are %v", got)
	}
}

// config.json, with the registries' credentials, exists only while the
// command runs, 0600, with Docker Hub's key; and the secret's value and
// the registries' passwords are masked in the output.
func TestRegistryConfigAndMasking(t *testing.T) {
	d := newDeployer(t, script{Lines: []string{
		"pulling with fake-registry-password", "secret fake-db-password", "hub fake-hub-password", "config level: info",
	}})
	out, end, err := drain(d.open(timeout(t), objectsRequest()))
	if err != nil || end.ExitCode != 0 {
		t.Fatalf("the deploy ended with %+v, %v", end, err)
	}
	var cfg struct {
		Mode    string `json:"mode"`
		Content string `json:"content"`
	}
	if !d.recorded("config.json", &cfg) || cfg.Mode != "-rw-------" {
		t.Fatalf("the command saw config.json as %+v", cfg)
	}
	var auths struct {
		Auths map[string]struct {
			Auth string `json:"auth"`
		} `json:"auths"`
	}
	if err := json.Unmarshal([]byte(cfg.Content), &auths); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"registry:5000": "fake-user:fake-registry-password", "https://index.docker.io/v1/": "fake-hub-user:fake-hub-password",
	} {
		if got, _ := base64.StdEncoding.DecodeString(auths.Auths[key].Auth); string(got) != want {
			t.Errorf("config.json's %s is %q", key, got)
		}
	}
	if len(auths.Auths) != 2 {
		t.Errorf("config.json has %v", auths.Auths)
	}
	var env []string
	d.recorded("env.json", &env)
	var home string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "DOCKER_CONFIG="); ok {
			home = v
		}
	}
	if _, err := os.Stat(filepath.Join(home, "config.json")); !os.IsNotExist(err) {
		t.Errorf("config.json is still there: %v", err)
	}
	want := "pulling with [masked:registry]\nsecret [masked:DB_PASSWORD]\nhub [masked:registry]\nconfig level: info\n"
	if !strings.HasPrefix(out, want) {
		t.Errorf("the output is %q, want it to start with %q", out, want)
	}
}

// Without credentials, there's no config.json, and the deploy runs.
func TestNoCredentials(t *testing.T) {
	d := newDeployer(t, script{})
	req := objectsRequest()
	req.RegistryAuth = nil
	if _, end, err := drain(d.open(timeout(t), req)); err != nil || end.ExitCode != 0 {
		t.Fatalf("the deploy ended with %+v, %v", end, err)
	}
	var cfg any
	if d.recorded("config.json", &cfg) {
		t.Errorf("the command saw a config.json: %v", cfg)
	}
	var args []string
	if !d.recorded("args.json", &args) {
		t.Error("the command didn't run")
	}
}

// Objects that aren't the stack's, or that aren't configs or secrets, are
// a bad request, and nothing runs or is created.
func TestBadObjects(t *testing.T) {
	for name, mutate := range map[string]func(*protocol.DeployStackRequest){
		"another stack's name": func(r *protocol.DeployStackRequest) { r.Objects[0].Name = "other_app_000000000002" },
		"a kind":               func(r *protocol.DeployStackRequest) { r.Objects[0].Kind = "volume" },
		"a name twice":         func(r *protocol.DeployStackRequest) { r.Objects[1].Name = r.Objects[0].Name },
		"a registry without a host": func(r *protocol.DeployStackRequest) {
			r.RegistryAuth[0].Host = ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDeployer(t, script{})
			req := objectsRequest()
			mutate(&req)
			_, _, err := drain(d.open(timeout(t), req))
			checkCode(t, name, err, protocol.CodeBadRequest)
			if len(d.engine.Created()) != 0 {
				t.Errorf("the worker created %v", d.engine.Created())
			}
		})
	}
}
