package kubernetes

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/distribution/reference"

	"github.com/analitika-tech/mylab/protocol"
)

// manifestTypes are the manifests that a tag may name: an index or a list,
// for several platforms, which a node resolves to its own, or one image's.
var manifestTypes = strings.Join([]string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

// registryTimeout bounds each request of a tag's resolution.
const registryTimeout = 30 * time.Second

// maxManifestBytes is the most of a manifest that a registry that doesn't
// say its digest is read for, to hash it.
const maxManifestBytes = 4 << 20

// resolver resolves images' tags to their digests now, through their
// registries' API v2, with the project's registries' access (K8S-09).
type resolver struct {
	client     *http.Client
	registries []protocol.KubeRegistry
}

// tagged is an image's reference with a tag: its registry's host, as its
// name has it, the host to ask, its repository's path and its tag.
type tagged struct {
	name, domain, endpoint, path, tag string
}

// parseTagged parses an image that has a tag, or none, which means latest,
// and no digest: ok is false for one pinned by digest, or one that isn't a
// reference.
func parseTagged(image string) (tagged, bool) {
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return tagged{}, false
	}
	if _, pinned := named.(reference.Digested); pinned {
		return tagged{}, false
	}
	named = reference.TagNameOnly(named)
	t := tagged{name: reference.FamiliarString(named), domain: reference.Domain(named), path: reference.Path(named),
		tag: named.(reference.Tagged).Tag()}
	t.endpoint = t.domain
	if t.domain == "docker.io" {
		t.endpoint = "registry-1.docker.io"
	}
	return t, true
}

// access returns the project's access to the image's registry, by its
// host, or none.
func (r *resolver) access(domain string) protocol.KubeRegistry {
	for _, reg := range r.registries {
		host := reg.Host
		if host == "index.docker.io" || host == "registry-1.docker.io" {
			host = "docker.io"
		}
		if strings.EqualFold(host, domain) {
			return reg
		}
	}
	return protocol.KubeRegistry{Host: domain}
}

// resolve returns the digest that the image's tag names now: the
// registry's Docker-Content-Digest, or the manifest's SHA-256 for one that
// doesn't say. A tag that the registry hasn't is not_found; a refusal, or
// a registry that can't answer, registry_error.
func (r *resolver) resolve(ctx context.Context, t tagged) (string, error) {
	reg := r.access(t.domain)
	scheme := "https"
	if reg.Insecure {
		scheme = "http"
	}
	u := scheme + "://" + t.endpoint + "/v2/" + t.path + "/manifests/" + url.PathEscape(t.tag)
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		res, err := r.authorized(ctx, method, u, t, reg) //nolint:bodyclose // digestOf closes it.
		if err != nil {
			return "", err
		}
		digest, err := digestOf(res, method)
		if pe, ok := errors.AsType[*protocol.Error](err); ok {
			return "", protocol.Errorf(pe.Code, "%s: %s", t.name, pe.Message)
		}
		if err != nil {
			return "", err
		}
		if digest != "" {
			return digest, nil
		}
	}
	return "", protocol.Errorf(protocol.CodeRegistryError, "the registry of %s doesn't say the digest of its tag", t.name)
}

// digestOf reads a manifest's answer: its digest, "" when a HEAD's doesn't
// say it, or the error that its status means.
func digestOf(res *http.Response, method string) (string, error) {
	defer func() { _ = res.Body.Close() }()
	switch {
	case res.StatusCode == http.StatusNotFound:
		return "", protocol.Errorf(protocol.CodeNotFound, "the registry has no such tag")
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return "", protocol.Errorf(protocol.CodeRegistryError, "the registry refused the project's access to it (%s): "+
			"check the registry's credentials in the project", res.Status)
	case res.StatusCode != http.StatusOK:
		return "", protocol.Errorf(protocol.CodeRegistryError, "the registry answered %s", res.Status)
	}
	if d := res.Header.Get("Docker-Content-Digest"); d != "" {
		return d, nil
	}
	if method == http.MethodHead {
		return "", nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(res.Body, maxManifestBytes)); err != nil {
		return "", protocol.Errorf(protocol.CodeRegistryError, "the manifest can't be read: %v", err)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// authorized sends the request, and again with the registry's credentials
// when it challenges: Basic, or a Bearer token from its realm, for pulling
// the repository.
func (r *resolver) authorized(ctx context.Context, method, u string, t tagged, reg protocol.KubeRegistry) (*http.Response, error) {
	res, err := r.send(ctx, method, u, "")
	if err != nil || res.StatusCode != http.StatusUnauthorized {
		return res, err
	}
	challenge := res.Header.Get("WWW-Authenticate")
	_ = res.Body.Close()
	scheme, params := parseChallenge(challenge)
	switch strings.ToLower(scheme) {
	case "basic":
		if reg.Username == "" {
			return nil, protocol.Errorf(protocol.CodeRegistryError, "the registry of %s needs credentials, which the "+
				"project has none of: add the registry to the project", t.name)
		}
		return r.send(ctx, method, u, "Basic "+basic(reg.Username, reg.Password))
	case "bearer":
		token, err := r.token(ctx, params, t, reg)
		if err != nil {
			return nil, err
		}
		return r.send(ctx, method, u, "Bearer "+token)
	}
	return nil, protocol.Errorf(protocol.CodeRegistryError, "the registry of %s asks for an authentication that the "+
		"worker doesn't speak: %q", t.name, scheme)
}

// token gets a Bearer token from the challenge's realm, for pulling the
// repository, with the registry's credentials when the project has them.
func (r *resolver) token(ctx context.Context, params map[string]string, t tagged, reg protocol.KubeRegistry) (string, error) {
	realm, err := url.Parse(params["realm"])
	if err != nil || (realm.Scheme != "https" && realm.Scheme != "http") || realm.Host == "" {
		return "", protocol.Errorf(protocol.CodeRegistryError, "the registry of %s gave no token realm", t.name)
	}
	q := realm.Query()
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	q.Set("scope", "repository:"+t.path+":pull")
	realm.RawQuery = q.Encode()
	auth := ""
	if reg.Username != "" {
		auth = "Basic " + basic(reg.Username, reg.Password)
	}
	res, err := r.send(ctx, http.MethodGet, realm.String(), auth)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return "", protocol.Errorf(protocol.CodeRegistryError, "the token service of %s's registry answered %s: check "+
			"the registry's credentials in the project", t.name, res.Status)
	}
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&body); err != nil {
		return "", protocol.Errorf(protocol.CodeRegistryError, "the token service of %s's registry answered no token",
			t.name)
	}
	if body.Token != "" {
		return body.Token, nil
	}
	return body.AccessToken, nil
}

// send sends a request, with the authorization when it's given; a registry
// that can't be reached is registry_error.
func (r *resolver) send(parent context.Context, method, u, authorization string) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(parent, registryTimeout)
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		cancel()
		return nil, protocol.Errorf(protocol.CodeRegistryError, "a registry's URL: %v", err)
	}
	req.Header.Set("Accept", manifestTypes)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	res, err := r.client.Do(req)
	if err != nil {
		cancel()
		if perr := parent.Err(); perr != nil {
			return nil, perr
		}
		return nil, protocol.Errorf(protocol.CodeRegistryError, "the registry %s can't be reached: %v", req.URL.Host, err)
	}
	res.Body = &cancelBody{ReadCloser: res.Body, cancel: cancel}
	return res, nil
}

// cancelBody cancels its request's context once it's closed.
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// basic is Basic authentication's credentials.
func basic(user, password string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
}

// parseChallenge parses a WWW-Authenticate header: its scheme and its
// parameters, such as Bearer realm="…",service="…".
func parseChallenge(h string) (string, map[string]string) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(h), " ")
	params := map[string]string{}
	for rest = strings.TrimSpace(rest); rest != ""; {
		key, after, ok := strings.Cut(rest, "=")
		if !ok {
			break
		}
		key, after = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(after)
		var value string
		if strings.HasPrefix(after, `"`) {
			end := strings.Index(after[1:], `"`)
			if end < 0 {
				value, after = after[1:], ""
			} else {
				value, after = after[1:end+1], after[end+2:]
			}
		} else {
			value, after, _ = strings.Cut(after, ",")
			value = strings.TrimSpace(value)
			after = "," + after
		}
		params[key] = value
		rest = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(after), ","))
	}
	return scheme, params
}
