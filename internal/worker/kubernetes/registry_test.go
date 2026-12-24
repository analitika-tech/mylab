package kubernetes

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/analitika-tech/mylab/protocol"
)

// fakeRegistry serves web:1's manifest, with Basic authentication, or with
// a Bearer token from its realm when bearer is set; noDigest leaves the
// header out, so that the manifest is hashed.
func fakeRegistry(t *testing.T, bearer, noDigest bool) *httptest.Server {
	t.Helper()
	manifest := `{"schemaVersion":2}`
	sum := sha256.Sum256([]byte(manifest))
	digest := "sha256:" + hex.EncodeToString(sum[:])
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if u, p, ok := r.BasicAuth(); !ok || u != "lab" || p != "secret" ||
				r.URL.Query().Get("scope") != "repository:team/web:pull" || r.URL.Query().Get("service") != "fake" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = fmt.Fprint(w, `{"token":"t0k"}`)
		case "/v2/team/web/manifests/1":
			ok := false
			if bearer {
				ok = r.Header.Get("Authorization") == "Bearer t0k"
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="%s/token",service="fake",scope="repository:team/web:pull"`, srv.URL))
			} else {
				u, p, has := r.BasicAuth()
				ok = has && u == "lab" && p == "secret"
				w.Header().Set("WWW-Authenticate", `Basic realm="fake"`)
			}
			if !ok {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if !strings.Contains(r.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json") {
				t.Errorf("the Accept header is %q", r.Header.Get("Accept"))
			}
			if !noDigest {
				w.Header().Set("Docker-Content-Digest", digest)
			}
			if r.Method == http.MethodGet {
				_, _ = fmt.Fprint(w, manifest)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A tag resolves to its digest with the project's access, by Basic or a
// Bearer token, or by the manifest's hash when the registry doesn't say;
// a tag that the registry hasn't is not_found, and refused access
// registry_error.
func TestResolveDigest(t *testing.T) {
	sum := sha256.Sum256([]byte(`{"schemaVersion":2}`))
	want := "sha256:" + hex.EncodeToString(sum[:])
	for _, c := range []struct {
		name             string
		bearer, noDigest bool
	}{{"basic", false, false}, {"bearer", true, false}, {"no digest header", false, true}} {
		t.Run(c.name, func(t *testing.T) {
			srv := fakeRegistry(t, c.bearer, c.noDigest)
			host := strings.TrimPrefix(srv.URL, "http://")
			r := &resolver{client: srv.Client(), registries: []protocol.KubeRegistry{{Host: host, Insecure: true,
				Username: "lab", Password: "secret"}}}
			tg, ok := parseTagged(host + "/team/web:1")
			if !ok {
				t.Fatal("not a tagged image")
			}
			got, err := r.resolve(t.Context(), tg)
			if err != nil || got != want {
				t.Errorf("resolve = %q, %v, want %q", got, err, want)
			}
			if _, err := r.resolve(t.Context(), tagged{name: "x", domain: host, endpoint: host, path: "team/web", tag: "2"}); code(err) != protocol.CodeNotFound {
				t.Errorf("an unknown tag = %v", err)
			}
			anon := &resolver{client: srv.Client(), registries: []protocol.KubeRegistry{{Host: host, Insecure: true}}}
			if _, err := anon.resolve(t.Context(), tg); code(err) != protocol.CodeRegistryError {
				t.Errorf("without credentials = %v", err)
			}
		})
	}
}

// parseTagged takes a tag, or latest for none, and leaves an image pinned
// by its digest alone out; Docker Hub's images are asked of
// registry-1.docker.io.
func TestParseTagged(t *testing.T) {
	tg, ok := parseTagged("nginx")
	if !ok || tg.endpoint != "registry-1.docker.io" || tg.path != "library/nginx" || tg.tag != "latest" || tg.name != "nginx:latest" {
		t.Errorf("nginx = %+v, %t", tg, ok)
	}
	tg, ok = parseTagged("registry:5000/whoami:v1.12.0")
	if !ok || tg.endpoint != "registry:5000" || tg.path != "whoami" || tg.tag != "v1.12.0" {
		t.Errorf("registry:5000/whoami:v1.12.0 = %+v, %t", tg, ok)
	}
	if _, ok := parseTagged("nginx@sha256:" + strings.Repeat("a", 64)); ok {
		t.Error("an image pinned by its digest has a tag to resolve")
	}
	scheme, params := parseChallenge(`Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/nginx:pull"`)
	if scheme != "Bearer" || params["realm"] != "https://auth.docker.io/token" || params["service"] != "registry.docker.io" ||
		params["scope"] != "repository:library/nginx:pull" {
		t.Errorf("the challenge is %q %v", scheme, params)
	}
}

// A deploy forces over a conflict that's a refresh's alone (K8S-09), and
// never over another manager's.
func TestRefreshConflict(t *testing.T) {
	conflict := func(managers ...string) error {
		var causes []metav1.StatusCause
		for _, m := range managers {
			causes = append(causes, metav1.StatusCause{
				Type: metav1.CauseTypeFieldManagerConflict, Message: fmt.Sprintf("conflict with %q using apps/v1", m),
				Field: `.spec.template.spec.containers[name="web"].image`})
		}
		return apierrors.NewApplyConflict(causes, "conflicts")
	}
	if !refreshConflict(conflict(protocol.FieldManagerRefresh)) {
		t.Error("a refresh's conflict isn't taken back")
	}
	if refreshConflict(conflict(protocol.FieldManagerRefresh, "kubectl-edit")) || refreshConflict(conflict("helm")) {
		t.Error("another manager's conflict is forced over")
	}
}

// refreshPatch holds each changed container's name and pinned image, and
// nothing else of the workload.
func TestRefreshPatch(t *testing.T) {
	tg, _ := parseTagged("registry:5000/web:1")
	u := refreshPatch(protocol.KubeObjectID{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "web"},
		[]refreshed{{name: "web", image: tg, digest: "sha256:abc"}, {init: true, name: "migrate", image: tg, digest: "sha256:abc"}})
	spec := u.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	got := fmt.Sprintf("%v %v %s %s %s", spec["containers"], spec["initContainers"], u.GetName(), u.GetNamespace(), u.GetKind())
	if got != "[map[image:registry:5000/web:1@sha256:abc name:web]] [map[image:registry:5000/web:1@sha256:abc name:migrate]] web shop Deployment" {
		t.Errorf("the patch is %s", got)
	}
}
