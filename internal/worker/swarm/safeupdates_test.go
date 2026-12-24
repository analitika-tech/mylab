package swarm_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/opencontainers/go-digest"

	"github.com/analitika-tech/myLab/internal/worker/swarm"
	"github.com/analitika-tech/myLab/internal/worker/swarm/swarmtest"
	"github.com/analitika-tech/myLab/protocol"
)

// fakeRegistry is a registry's API v2, which serves the manifests and the
// configs that a test puts in it, by their digests, to the credentials of
// the previews' requests: Basic, or a Bearer token from its realm.
type fakeRegistry struct {
	srv    *httptest.Server
	bearer bool
	mu     sync.Mutex
	blobs  map[string][]byte
	// reads are the manifests' and blobs' paths that it served.
	reads []string
}

// fakeToken is the fake registry's Bearer token.
const fakeToken = "fake-bearer-token" //nolint:gosec // G101: the fake's token, not a credential.

func newFakeRegistry(t *testing.T, bearer bool) *fakeRegistry {
	t.Helper()
	r := &fakeRegistry{bearer: bearer, blobs: map[string][]byte{}}
	r.srv = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.srv.Close)
	return r
}

// transport routes every host to the registry, registry:5000 too.
func (r *fakeRegistry) transport() http.RoundTripper {
	return &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", r.srv.Listener.Addr().String())
	}}
}

func (r *fakeRegistry) serve(w http.ResponseWriter, req *http.Request) {
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("lab:"+registryPassword))
	if req.URL.Path == "/token" {
		if req.Header.Get("Authorization") != basic || req.URL.Query().Get("scope") != "repository:app:pull" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"token": fakeToken})
		return
	}
	want, challenge := basic, `Basic realm="registry"`
	if r.bearer {
		want, challenge = "Bearer "+fakeToken, `Bearer realm="http://registry:5000/token",service="registry:5000"`
	}
	if req.Header.Get("Authorization") != want {
		w.Header().Set("WWW-Authenticate", challenge)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	d := req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:]
	r.mu.Lock()
	b, ok := r.blobs[d]
	r.reads = append(r.reads, req.URL.Path)
	r.mu.Unlock()
	if !ok || !strings.HasPrefix(req.URL.Path, "/v2/app/") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	_, _ = w.Write(b)
}

// put stores the JSON of v, and returns its digest.
func (r *fakeRegistry) put(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	d := digest.FromBytes(b).String()
	r.mu.Lock()
	r.blobs[d] = b
	r.mu.Unlock()
	return d
}

// image stores an image whose config has the healthcheck's test, or none,
// as an index of linux/arm64 and an attestation when index, and returns
// the digest that its tag names.
func (r *fakeRegistry) image(t *testing.T, test []string, index bool) string {
	t.Helper()
	config := map[string]any{"architecture": "arm64", "os": "linux", "config": map[string]any{"Cmd": []string{"sleep"}}}
	if test != nil {
		config["config"].(map[string]any)["Healthcheck"] = map[string]any{"Test": test, "Interval": 5000000000}
	}
	manifest := r.put(t, map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": r.put(t, config)}})
	if !index {
		return manifest
	}
	attestation := r.put(t, map[string]any{"schemaVersion": 2, "config": map[string]any{"digest": r.put(t, map[string]any{})}})
	return r.put(t, map[string]any{"schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json",
		"manifests": []map[string]any{
			{"digest": attestation, "platform": map[string]string{"os": "unknown", "architecture": "unknown"}},
			{"digest": manifest, "platform": map[string]string{"os": "linux", "architecture": "arm64"}},
		}})
}

// Reads returns the paths that it served.
func (r *fakeRegistry) Reads() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reads)
}

// appFile is a stack's file whose service app runs registry:5000/app:1,
// with the deploy section's lines.
func appFile(deploy ...string) string {
	return "services:\n  app:\n    image: registry:5000/app:1\n    command: [sleep, \"86400\"]\n" + strings.Join(deploy, "")
}

// The warnings of DEP-13, for rec_app.
const (
	stopFirst = "the service rec_app updates stop-first: a failed update takes one of its 2 replicas away. Set " +
		"update_config's order: start-first, which starts each new task before its old one stops"
	stopFirstHostPorts = "the service rec_app updates stop-first: a failed update takes one of its 2 replicas away. " +
		"Its ports published in host mode allow update_config's order: start-first only where a node is free of them " +
		"for each new task"
	pauses = "the service rec_app pauses a failed update, which leaves the replicas that it updated on the failed " +
		"version (failure_action: pause). Set update_config's failure_action: rollback, with a monitor long enough for " +
		"a bad version to fail, such as 30s, to go back to the version that runs"
	continues = "the service rec_app continues a failed update, which puts the failed version on every replica " +
		"(failure_action: continue). Set update_config's failure_action: rollback, with a monitor long enough for a " +
		"bad version to fail, such as 30s, to go back to the version that runs"
	noHealthcheck = "the service rec_app has no healthcheck, in the file or in its image: Swarm counts a task that " +
		"starts as running, even when its app fails, so a bad version's update doesn't fail. Add a healthcheck"
)

// The preview warns of a replicated service with more than one replica
// that a bad version would hurt: one that updates stop-first, whose failed
// update doesn't roll back, or that has no healthcheck, in the file or in
// its image, which the worker reads from the registry (DEP-13). An image
// with a HEALTHCHECK and none in the file gets no healthcheck warning, and
// an image whose config the worker can't read gets none either.
func TestPreviewUnsafeUpdates(t *testing.T) {
	const (
		safe = "    healthcheck: {test: [CMD, \"true\"]}\n    deploy:\n      replicas: 2\n" +
			"      update_config: {order: start-first, failure_action: rollback, monitor: 30s}\n"
	)
	for _, tc := range []struct {
		name, file string
		// imageTest is the image's healthcheck's test; noImage that the
		// engine can't resolve its tag.
		imageTest       []string
		index, bearer   bool
		noImage, noBlob bool
		want            []string
		// reads is whether the worker reads the image's config.
		reads bool
	}{
		{name: "two replicas, Swarm's defaults, an image without a healthcheck",
			file: appFile("    deploy:\n      replicas: 2\n"), want: []string{stopFirst, pauses, noHealthcheck}, reads: true},
		{name: "an index whose image has a HEALTHCHECK, behind a Bearer token",
			file: appFile("    deploy:\n      replicas: 2\n"), imageTest: []string{"CMD-SHELL", "true"}, index: true, bearer: true,
			want: []string{stopFirst, pauses}, reads: true},
		{name: "start-first, rollback and a healthcheck",
			file: appFile(safe), want: []string{}},
		{name: "a healthcheck that the file disables",
			file:      appFile("    healthcheck: {disable: true}\n    deploy:\n      replicas: 2\n      update_config: {order: start-first, failure_action: rollback}\n"),
			imageTest: []string{"CMD", "true"}, want: []string{noHealthcheck}},
		{name: "a port published in host mode, and continue",
			file: appFile("    ports: [{target: 80, published: 8080, mode: host}]\n    healthcheck: {test: [CMD, \"true\"]}\n" +
				"    deploy:\n      replicas: 2\n      update_config: {failure_action: continue}\n"),
			want: []string{stopFirstHostPorts, continues}},
		{name: "an image whose tag the engine can't resolve",
			file: appFile("    deploy:\n      replicas: 2\n"), noImage: true, want: []string{stopFirst, pauses}},
		{name: "an image whose config the registry doesn't have",
			file: appFile("    deploy:\n      replicas: 2\n"), noBlob: true, want: []string{stopFirst, pauses}, reads: true},
		{name: "one replica",
			file: appFile(), want: []string{}},
		{name: "a global service",
			file: appFile("    deploy:\n      mode: global\n"), want: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := newFakeRegistry(t, tc.bearer)
			q := newQuerierWith(t, swarmtest.Start(t), swarm.Options{RegistryTransport: reg.transport()})
			q.onlyServices()
			if !tc.noImage {
				d := reg.image(t, tc.imageTest, tc.index)
				if tc.noBlob {
					d = digest.FromString("nothing").String()
				}
				q.engine.SetDigest("registry:5000/app:1", d)
			}
			p := q.preview(tc.file)
			got := slices.DeleteFunc(slices.Clone(p.Warnings), func(w string) bool { return strings.Contains(w, "docker CLI") })
			if !slices.Equal(got, tc.want) {
				t.Errorf("the warnings are\n%q\nwant\n%q", got, tc.want)
			}
			if reads := len(reg.Reads()) > 0; reads != tc.reads {
				t.Errorf("the registry served %q", reg.Reads())
			}
			if a := service(t, p, "rec_app"); a.Action != protocol.PreviewCreate {
				t.Errorf("rec_app's preview is %+v", a)
			}
			onlyReads(t, q.engine)
		})
	}
}
