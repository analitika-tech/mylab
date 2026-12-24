package webhooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime"
	"net/url"
	"strings"
)

// The sources of the events that a trigger's body may be: the registries
// whose push payloads the master knows, and none, for any other body.
const (
	sourceHarbor    = "Harbor"
	sourceDockerHub = "Docker Hub"
	sourceGitHub    = "GitHub"
)

// event is what a trigger's body says (DEP-07). Its digest, if it has one,
// is never used: Docker resolves the tag itself, so a replayed or forged
// body can't roll a service back to an older image.
type event struct {
	// source is the registry whose payload the body is, or "" for any
	// other body, an empty one included, which refreshes.
	source string
	// ignore, when it's set, is why the event refreshes no service, such
	// as Harbor's events other than a push, or GitHub's ping.
	ignore string
	// images are the images, with their tags, that a push of a known
	// source names.
	images []string
}

// parseEvent reads the trigger's body, with GitHub's X-GitHub-Event header
// and the body's content type, which a form-encoded GitHub delivery has.
func parseEvent(githubEvent, contentType string, body []byte) event {
	if githubEvent != "" {
		return gitHubEvent(githubEvent, contentType, body)
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return event{}
	}
	switch {
	case has(top, "push_data") && has(top, "repository"):
		return dockerHubEvent(body)
	case has(top, "specversion") && strings.HasPrefix(stringField(top, "type"), "harbor."):
		return harborCloudEvent(top)
	case has(top, "event_data") && has(top, "type") && has(top, "occur_at"):
		return harborEvent(top)
	}
	return event{}
}

func has(m map[string]json.RawMessage, key string) bool {
	_, ok := m[key]
	return ok
}

// stringField returns the JSON string m[key], or "".
func stringField(m map[string]json.RawMessage, key string) string {
	var s string
	_ = json.Unmarshal(m[key], &s)
	return s
}

// harborData is the event data of Harbor's events, in both formats.
type harborData struct {
	Resources []struct {
		Tag         string `json:"tag"`
		ResourceURL string `json:"resource_url"`
	} `json:"resources"`
}

// harborEvent reads Harbor's default format: a push, PUSH_ARTIFACT, names
// its artifacts' URLs; another event is ignored.
func harborEvent(top map[string]json.RawMessage) event {
	typ := stringField(top, "type")
	if typ != "PUSH_ARTIFACT" {
		return event{source: sourceHarbor, ignore: fmt.Sprintf("Harbor's %s event isn't a push", typ)}
	}
	var data harborData
	_ = json.Unmarshal(top["event_data"], &data)
	return harborPush(data)
}

// harborCloudEvent reads Harbor's CloudEvents format: a push,
// harbor.artifact.pushed, names its artifacts' URLs; another event is
// ignored.
func harborCloudEvent(top map[string]json.RawMessage) event {
	typ := stringField(top, "type")
	if typ != "harbor.artifact.pushed" {
		return event{source: sourceHarbor, ignore: fmt.Sprintf("Harbor's %s event isn't a push", typ)}
	}
	var data harborData
	_ = json.Unmarshal(top["data"], &data)
	return harborPush(data)
}

// harborPush returns the push's images: its resources' URLs, such as
// harbor.example.com/library/nginx:latest, or, for an artifact pushed by
// its digest, which names no tag, @sha256:….
func harborPush(data harborData) event {
	e := event{source: sourceHarbor}
	for _, r := range data.Resources {
		if r.ResourceURL != "" {
			e.images = append(e.images, r.ResourceURL)
		}
	}
	return e
}

// dockerHubEvent reads Docker Hub's push: its repository's repo_name and
// its push_data's tag, on docker.io.
func dockerHubEvent(body []byte) event {
	var p struct {
		PushData struct {
			Tag string `json:"tag"`
		} `json:"push_data"`
		Repository struct {
			RepoName string `json:"repo_name"`
		} `json:"repository"`
	}
	_ = json.Unmarshal(body, &p)
	e := event{source: sourceDockerHub}
	if p.Repository.RepoName != "" && p.PushData.Tag != "" {
		e.images = []string{"docker.io/" + p.Repository.RepoName + ":" + p.PushData.Tag}
	}
	return e
}

// gitHubPackage is the package of GitHub's package and registry_package
// events.
type gitHubPackage struct {
	Name        string `json:"name"`
	Ecosystem   string `json:"ecosystem"`
	PackageType string `json:"package_type"`
	Owner       struct {
		Login string `json:"login"`
	} `json:"owner"`
	PackageVersion struct {
		ContainerMetadata struct {
			Tag struct {
				Name string `json:"name"`
			} `json:"tag"`
		} `json:"container_metadata"`
	} `json:"package_version"`
	Registry struct {
		Type string `json:"type"`
	} `json:"registry"`
}

// container reports whether the package is a container image, as its
// ecosystem, its type or its registry's type say, in whatever case.
func (p gitHubPackage) container() bool {
	for _, v := range []string{p.Ecosystem, p.PackageType, p.Registry.Type} {
		if strings.EqualFold(v, "container") || strings.EqualFold(v, "docker") {
			return true
		}
	}
	return false
}

// gitHubEvent reads GitHub's event of the X-GitHub-Event header, from a
// JSON body or a form-encoded one, whose payload field holds the JSON: a
// package or registry_package event, published, of a container's version
// with a tag, names ghcr.io/<owner>/<name>:<tag>. A ping, and a version
// without a tag, are ignored; another event is any other body.
func gitHubEvent(name, contentType string, body []byte) event {
	if mt, _, err := mime.ParseMediaType(contentType); err == nil && mt == "application/x-www-form-urlencoded" {
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return event{}
		}
		body = []byte(form.Get("payload"))
	}
	switch name {
	case "ping":
		return event{source: sourceGitHub, ignore: "GitHub's ping isn't a push"}
	case "package", "registry_package":
	default:
		return event{}
	}
	var p struct {
		Action          string         `json:"action"`
		Package         *gitHubPackage `json:"package"`
		RegistryPackage *gitHubPackage `json:"registry_package"`
	}
	if json.Unmarshal(bytes.TrimSpace(body), &p) != nil {
		return event{}
	}
	pkg := p.Package
	if name == "registry_package" {
		pkg = p.RegistryPackage
	}
	switch {
	case pkg == nil:
		return event{}
	case p.Action != "published":
		return event{source: sourceGitHub, ignore: fmt.Sprintf("GitHub's %s event with the action %q isn't a publication",
			name, p.Action)}
	case !pkg.container():
		return event{source: sourceGitHub, ignore: fmt.Sprintf("the package %s isn't a container image", pkg.Name)}
	case pkg.PackageVersion.ContainerMetadata.Tag.Name == "":
		return event{source: sourceGitHub, ignore: fmt.Sprintf("the version of the package %s has no tag", pkg.Name)}
	case pkg.Owner.Login == "" || pkg.Name == "":
		return event{}
	}
	return event{source: sourceGitHub, images: []string{
		"ghcr.io/" + pkg.Owner.Login + "/" + pkg.Name + ":" + pkg.PackageVersion.ContainerMetadata.Tag.Name,
	}}
}
