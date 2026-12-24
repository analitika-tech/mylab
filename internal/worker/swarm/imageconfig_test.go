package swarm

import (
	"net/netip"
	"testing"

	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/api/types/system"
)

// A pinned image is read where the engine reaches it: Docker Hub's at
// registry-1.docker.io, over HTTP when the engine calls its registry
// insecure, by name or by an address's range, or the registry is on the
// loopback, and over HTTPS otherwise (DEP-13).
func TestRepoOf(t *testing.T) {
	const d = "sha256:365a051f12e05767b598e643676f14a450fb678a75ccf2beb0052c95d5c73b83"
	info := system.Info{RegistryConfig: &registry.ServiceConfig{
		InsecureRegistryCIDRs: []netip.Prefix{netip.MustParsePrefix("10.20.0.0/16")},
		IndexConfigs: map[string]*registry.IndexInfo{
			"docker.io":     {Name: "docker.io", Secure: true},
			"registry:5000": {Name: "registry:5000", Secure: false},
		},
	}}
	for image, want := range map[string]string{
		"busybox:1.38.0@" + d:                     "https://registry-1.docker.io/v2/ library/busybox",
		"registry:5000/team/app:1@" + d:           "http://registry:5000/v2/ team/app",
		"forge.example.test/app@" + d:             "https://forge.example.test/v2/ app",
		"10.20.1.5:5000/app:1@" + d:               "http://10.20.1.5:5000/v2/ app",
		"localhost:5000/app@" + d:                 "http://localhost:5000/v2/ app",
		"127.0.0.1:5000/app@" + d:                 "http://127.0.0.1:5000/v2/ app",
		"[::1]:5000/app@" + d:                     "http://[::1]:5000/v2/ app",
		"10.30.1.5:5000/app@" + d:                 "https://10.30.1.5:5000/v2/ app",
		"registry:5000/app:1":                     "",
		"sha256:" + d[len("sha256:"):]:            "",
		"registry:5000/app:1@sha256:not-a-digest": "",
	} {
		r, ok := repoOf(image, info)
		got := ""
		if ok {
			got = r.base + " " + r.path
			if r.digest != d {
				t.Errorf("%s's digest is %q", image, r.digest)
			}
		}
		if got != want {
			t.Errorf("repoOf(%q) = %q, want %q", image, got, want)
		}
	}
}

// A WWW-Authenticate challenge's scheme and its quoted parameters.
func TestParseChallenge(t *testing.T) {
	scheme, params := parseChallenge(`Bearer realm="https://auth.docker.io/token",service="registry.docker.io",` +
		`scope="repository:library/busybox:pull"`)
	if scheme != "Bearer" || params["realm"] != "https://auth.docker.io/token" || params["service"] != "registry.docker.io" ||
		params["scope"] != "repository:library/busybox:pull" {
		t.Errorf("parseChallenge = %q, %q", scheme, params)
	}
	if scheme, params := parseChallenge(`Basic realm="Registry Realm"`); scheme != "Basic" || params["realm"] != "Registry Realm" {
		t.Errorf("parseChallenge of Basic = %q, %q", scheme, params)
	}
}
