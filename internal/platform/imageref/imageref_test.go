package imageref_test

import (
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/platform/imageref"
)

// A reference is split at its @, and only a sha256: digest of 64
// lower-case hex characters is one.
func TestSplit(t *testing.T) {
	hex := strings.Repeat("0123456789abcdef", 4)
	for _, c := range []struct{ ref, image, digest string }{
		{"registry:5000/whoami:v1.12.0@sha256:" + hex, "registry:5000/whoami:v1.12.0", "sha256:" + hex},
		{"busybox@sha256:" + hex, "busybox", "sha256:" + hex},
		{"registry:5000/whoami:v1.12.0", "registry:5000/whoami:v1.12.0", ""},
		{"", "", ""},
		{"whoami@", "whoami", ""},
		{"whoami@sha256:" + strings.ToUpper(hex), "whoami", ""},
		{"whoami@sha256:" + hex[:63], "whoami", ""},
		{"whoami@sha256:" + hex + "0", "whoami", ""},
		{"whoami@sha512:" + hex + hex, "whoami", ""},
		{"whoami@sha256:" + hex[:63] + "g", "whoami", ""},
		{"whoami@sha256:" + hex + "@sha256:" + hex, "whoami", ""},
	} {
		image, digest := imageref.Split(c.ref)
		if image != c.image || digest != c.digest {
			t.Errorf("Split(%q) = %q, %q; want %q, %q", c.ref, image, digest, c.image, c.digest)
		}
		if d := imageref.Digest(c.ref); c.digest == "" && d != nil || c.digest != "" && (d == nil || *d != c.digest) {
			t.Errorf("Digest(%q) = %v, want %q", c.ref, d, c.digest)
		}
	}
}

// References of the same image normalize to the same form.
func TestNormalize(t *testing.T) {
	for ref, want := range map[string]string{
		"nginx":                                     "docker.io/library/nginx:latest",
		"nginx:1.27":                                "docker.io/library/nginx:1.27",
		"library/nginx:1.27":                        "docker.io/library/nginx:1.27",
		"docker.io/nginx":                           "docker.io/library/nginx:latest",
		"index.docker.io/library/nginx:latest":      "docker.io/library/nginx:latest",
		"Docker.IO/SvenDowideit/TestHook:latest":    "docker.io/svendowideit/testhook:latest",
		"svendowideit/testhook:Latest":              "docker.io/svendowideit/testhook:Latest",
		"registry:5000/whoami":                      "registry:5000/whoami:latest",
		"REGISTRY:5000/Whoami:v1.12.0":              "registry:5000/whoami:v1.12.0",
		"ghcr.io/Codertocat/hello-world:main":       "ghcr.io/codertocat/hello-world:main",
		"localhost/harbor/alpine:3.8":               "localhost/harbor/alpine:3.8",
		"hub.harbor.com/test-webhook/debian:latest": "hub.harbor.com/test-webhook/debian:latest",
		"harbor.example.com:8443/team/app":          "harbor.example.com:8443/team/app:latest",
	} {
		if got, ok := imageref.Normalize(ref); !ok || got != want {
			t.Errorf("Normalize(%q) = %q, %t; want %q", ref, got, ok, want)
		}
	}
	for _, ref := range []string{"", "nginx@sha256:" + strings.Repeat("ab", 32), "nginx:", "registry:5000/", "a b",
		"localhost/harbor/alpine@sha256:954b378c375d852eb3c63ab88978f640b4348b01c1b3456a024a81536dafbbf4"} {
		if got, ok := imageref.Normalize(ref); ok {
			t.Errorf("Normalize(%q) = %q, want none", ref, got)
		}
	}
	if !imageref.Pinned("nginx@sha256:x") || imageref.Pinned("nginx:1") {
		t.Error("Pinned is wrong")
	}
}

// An image's registry is its first component when it's a host.
func TestDomain(t *testing.T) {
	for ref, want := range map[string]string{
		"nginx": "docker.io", "library/nginx:1": "docker.io", "docker.io/nginx": "docker.io",
		"index.docker.io/library/nginx": "docker.io", "registry:5000/whoami": "registry:5000",
		"Harbor.Example.com/team/app@sha256:x": "harbor.example.com", "localhost/app": "localhost",
		"ghcr.io/owner/app:main": "ghcr.io",
	} {
		if got := imageref.Domain(ref); got != want {
			t.Errorf("Domain(%q) = %q, want %q", ref, got, want)
		}
	}
}
