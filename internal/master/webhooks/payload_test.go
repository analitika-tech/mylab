package webhooks

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fixture returns a documented payload of testdata, with each of the
// replacements made.
func fixture(t *testing.T, name string, replacements ...string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // G304: the tests' own files.
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(replacements); i += 2 {
		if !bytes.Contains(b, []byte(replacements[i])) {
			t.Fatalf("%s has no %q", name, replacements[i])
		}
		b = bytes.ReplaceAll(b, []byte(replacements[i]), []byte(replacements[i+1]))
	}
	return b
}

// The digest that Harbor's examples push by.
const harborDigest = "sha256:954b378c375d852eb3c63ab88978f640b4348b01c1b3456a024a81536dafbbf4"

// The registries' documented payloads say which image they pushed, or why
// they refresh nothing; any other body says nothing.
func TestParseEvent(t *testing.T) {
	// Harbor's examples push localhost/harbor/alpine by its digest; the
	// same push of the tag 3.8, as Harbor's own deletion example names it.
	harborTagged := []string{`"tag": "` + harborDigest + `"`, `"tag": "3.8"`,
		`"resource_url": "localhost/harbor/alpine@` + harborDigest + `"`, `"resource_url": "localhost/harbor/alpine:3.8"`}
	// GitHub's examples publish a version without a tag; the same one
	// tagged main.
	githubTagged := []string{`"tag": {
          "name": "",`, `"tag": {
          "name": "main",`}
	form := func(b []byte) []byte { return []byte("payload=" + url.QueryEscape(string(b))) }
	for name, c := range map[string]struct {
		githubEvent, contentType string
		body                     []byte
		want                     event
	}{
		"Harbor's push by digest": {body: fixture(t, "harbor_push_artifact.json"),
			want: event{source: sourceHarbor, images: []string{"localhost/harbor/alpine@" + harborDigest}}},
		"Harbor's push of a tag": {body: fixture(t, "harbor_push_artifact.json", harborTagged...),
			want: event{source: sourceHarbor, images: []string{"localhost/harbor/alpine:3.8"}}},
		"Harbor's CloudEvent push by digest": {body: fixture(t, "harbor_artifact_pushed_cloudevents.json"),
			want: event{source: sourceHarbor, images: []string{"localhost/harbor/alpine@" + harborDigest}}},
		"Harbor's CloudEvent push of a tag": {body: fixture(t, "harbor_artifact_pushed_cloudevents.json", harborTagged...),
			want: event{source: sourceHarbor, images: []string{"localhost/harbor/alpine:3.8"}}},
		"Harbor's deletion": {body: fixture(t, "harbor_push_artifact.json", "PUSH_ARTIFACT", "DELETE_ARTIFACT"),
			want: event{source: sourceHarbor, ignore: "Harbor's DELETE_ARTIFACT event isn't a push"}},
		"Harbor's CloudEvent pull": {body: fixture(t, "harbor_artifact_pushed_cloudevents.json", "harbor.artifact.pushed",
			"harbor.artifact.pulled"), want: event{source: sourceHarbor, ignore: "Harbor's harbor.artifact.pulled event isn't a push"}},
		"Docker Hub's push": {body: fixture(t, "dockerhub_push.json"),
			want: event{source: sourceDockerHub, images: []string{"docker.io/svendowideit/testhook:latest"}}},
		"GitHub's package without a tag": {githubEvent: "package", body: fixture(t, "github_package_published.json"),
			want: event{source: sourceGitHub, ignore: "the version of the package hello-world-npm has no tag"}},
		"GitHub's registry_package without a tag": {githubEvent: "registry_package",
			body: fixture(t, "github_registry_package_published.json"),
			want: event{source: sourceGitHub, ignore: "the version of the package hello-world-npm has no tag"}},
		"GitHub's package with a tag": {githubEvent: "package", body: fixture(t, "github_package_published.json", githubTagged...),
			want: event{source: sourceGitHub, images: []string{"ghcr.io/Codertocat/hello-world-npm:main"}}},
		"GitHub's registry_package with a tag": {githubEvent: "registry_package",
			body: fixture(t, "github_registry_package_published.json", githubTagged...),
			want: event{source: sourceGitHub, images: []string{"ghcr.io/Codertocat/hello-world-npm:main"}}},
		"GitHub's form-encoded package": {githubEvent: "package", contentType: "application/x-www-form-urlencoded",
			body: form(fixture(t, "github_package_published.json", githubTagged...)),
			want: event{source: sourceGitHub, images: []string{"ghcr.io/Codertocat/hello-world-npm:main"}}},
		"GitHub's package updated": {githubEvent: "package",
			body: fixture(t, "github_package_published.json", `"action": "published"`, `"action": "updated"`),
			want: event{source: sourceGitHub, ignore: `GitHub's package event with the action "updated" isn't a publication`}},
		"GitHub's npm package": {githubEvent: "package", body: fixture(t, "github_package_published.json", githubTagged[0],
			githubTagged[1], `"ecosystem": "docker"`, `"ecosystem": "npm"`, `"type": "CONTAINER"`, `"type": "NPM"`),
			want: event{source: sourceGitHub, ignore: "the package hello-world-npm isn't a container image"}},
		"GitHub's ping":       {githubEvent: "ping", body: []byte(`{"zen":"Design for failure.","hook_id":1}`), want: event{source: sourceGitHub, ignore: "GitHub's ping isn't a push"}},
		"GitHub's push event": {githubEvent: "push", body: []byte(`{"ref":"refs/heads/main"}`), want: event{}},
		"an empty body":       {want: event{}},
		"not JSON":            {body: []byte("refresh, please"), want: event{}},
		"another JSON":        {body: []byte(`{"image":"registry:5000/whoami:latest"}`), want: event{}},
		"a CI's form":         {contentType: "application/x-www-form-urlencoded", body: []byte("a=b"), want: event{}},
	} {
		got := parseEvent(c.githubEvent, c.contentType, c.body)
		if got.source != c.want.source || got.ignore != c.want.ignore || !slices.Equal(got.images, c.want.images) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// A push names the service's image when both normalize to the same
// reference.
func TestNames(t *testing.T) {
	for _, c := range []struct {
		pushed, image string
		want          bool
	}{
		{"docker.io/svendowideit/testhook:latest", "svendowideit/testhook", true},
		{"docker.io/library/nginx:1.27", "nginx:1.27", true},
		{"index.docker.io/library/nginx:1.27", "docker.io/nginx:1.27", true},
		{"ghcr.io/Codertocat/hello-world-npm:main", "ghcr.io/codertocat/hello-world-npm:main", true},
		{"localhost/harbor/alpine:3.8", "localhost/harbor/alpine:3.8", true},
		{"localhost/harbor/alpine:3.8", "localhost/harbor/alpine:3.9", false},
		{"localhost/harbor/alpine@" + harborDigest, "localhost/harbor/alpine", false},
		{"registry:5000/whoami:latest", "registry:5000/whoami", true},
		{"registry:5000/whoami:Latest", "registry:5000/whoami", false},
	} {
		if got := names([]string{c.pushed}, c.image); got != c.want {
			t.Errorf("names(%s, %s) = %t", c.pushed, c.image, got)
		}
	}
	if !strings.Contains(string(fixture(t, "dockerhub_push.json")), `"repo_name": "svendowideit/testhook"`) {
		t.Error("Docker Hub's example changed")
	}
}
