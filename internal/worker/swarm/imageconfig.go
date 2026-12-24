package swarm

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"runtime"
	"strings"

	"github.com/distribution/reference"
	"github.com/moby/moby/api/types/system"
	"github.com/opencontainers/go-digest"

	"github.com/analitika-tech/myLab/protocol"
)

// The image's config, which a preview reads for its healthcheck (DEP-13):
// the engine's API resolves a tag's digest and its platforms, but has no
// call that reads an image's config without pulling it, which a preview
// mustn't do. The worker reads it from the registry's API v2 itself, as the
// engine would pull it: the manifest that the digest names, a platform's of
// an index, then the config's blob. Whatever it can't read, it doesn't
// know: a preview then warns of nothing.

// manifestAccept are the manifests that a digest may name: an index or a
// list, for several platforms, or one image's.
var manifestAccept = strings.Join([]string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

// maxRegistryBytes is the most of a manifest, a config or a token's answer
// that the worker reads.
const maxRegistryBytes = 4 << 20

// imageRepo is an image pinned by its digest, as its registry serves it.
type imageRepo struct {
	// base is the API's root, such as https://registry-1.docker.io/v2/,
	// path the repository's, and digest the manifest's.
	base, path, digest string
	// host is the registry's, as images name it, docker.io for Docker
	// Hub, and insecure whether the engine reaches it over HTTP.
	host     string
	insecure bool
}

// repoOf returns where the pinned image is served, as the engine reaches
// it: over HTTP for a registry that its configuration calls insecure, or
// one on the loopback, and over HTTPS otherwise; Docker Hub's at
// registry-1.docker.io.
func repoOf(image string, info system.Info) (imageRepo, bool) {
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return imageRepo{}, false
	}
	c, ok := named.(reference.Canonical)
	if !ok {
		return imageRepo{}, false
	}
	r := imageRepo{host: reference.Domain(named), path: reference.Path(named), digest: c.Digest().String()}
	endpoint := r.host
	if r.host == "docker.io" {
		endpoint = "registry-1.docker.io"
	}
	r.insecure = insecureRegistry(r.host, info)
	scheme := "https"
	if r.insecure {
		scheme = "http"
	}
	r.base = scheme + "://" + endpoint + "/v2/"
	return r, true
}

// insecureRegistry reports whether the engine reaches the registry over
// HTTP: its configuration says so, by name or by an address's range, or
// the registry is on the loopback, which Docker always calls insecure.
func insecureRegistry(host string, info system.Info) bool {
	if rc := info.RegistryConfig; rc != nil {
		if ic, ok := rc.IndexConfigs[host]; ok && ic != nil {
			return !ic.Secure
		}
	}
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	if name == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(name)
	if err != nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	if rc := info.RegistryConfig; rc != nil {
		for _, p := range rc.InsecureRegistryCIDRs {
			if p.Contains(ip.Unmap()) {
				return true
			}
		}
	}
	return false
}

// imageHealthcheck returns whether the image, pinned by its digest, has a
// healthcheck in its config, and whether the worker could tell: not when
// the registry can't be reached, refuses the credentials, or answers what
// isn't an image's.
func (d *Driver) imageHealthcheck(ctx context.Context, image string, auths []protocol.RegistryAuth,
	info system.Info) (has, known bool) {
	repo, ok := repoOf(image, info)
	if !ok {
		return false, false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*timeout)
	defer cancel()
	r := &registryReader{client: d.registryClient(), repo: repo}
	for _, a := range auths {
		if strings.EqualFold(a.Host, repo.host) {
			r.cred = a
		}
	}
	has, err := r.healthcheck(ctx)
	if err != nil {
		d.opts.Log.Debug("the image's config is unknown", "image", image, "error", err.Error())
		return false, false
	}
	return has, true
}

// registryClient is the client that reads images' configs: the driver's
// transport, and no redirect from HTTPS to HTTP, which would send the
// credentials in the clear.
func (d *Driver) registryClient() *http.Client {
	return &http.Client{Transport: d.opts.RegistryTransport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
			return errors.New("a redirect from https to http")
		}
		return nil
	}}
}

// registryReader reads an image's manifests and config from its registry,
// with its credentials when it asks for them.
type registryReader struct {
	client *http.Client
	repo   imageRepo
	cred   protocol.RegistryAuth
	// authorization is what the registry's challenge asked for, once.
	authorization string
}

// imageManifest is what the reader reads of a manifest: an image's config,
// or an index's manifests, each with its platform.
type imageManifest struct {
	Config struct {
		Digest string `json:"digest"`
	} `json:"config"`
	Manifests []struct {
		Digest   string `json:"digest"`
		Platform *struct {
			OS           string `json:"os"`
			Architecture string `json:"architecture"`
		} `json:"platform"`
	} `json:"manifests"`
}

// healthcheck reads the image's config, through its manifest, an index's
// for the worker's platform, or the first platform's, whose healthcheck an
// image's platforms share; an attestation's is none's.
func (r *registryReader) healthcheck(ctx context.Context) (bool, error) {
	var m imageManifest
	if err := r.getJSON(ctx, "manifests", r.repo.digest, manifestAccept, &m); err != nil {
		return false, err
	}
	if len(m.Manifests) > 0 {
		pick := ""
		for _, e := range m.Manifests {
			p := e.Platform
			if p != nil && (p.OS == "unknown" || p.Architecture == "unknown") {
				continue
			}
			if pick == "" || p != nil && p.OS == runtime.GOOS && p.Architecture == runtime.GOARCH {
				pick = e.Digest
			}
		}
		if pick == "" {
			return false, errors.New("the index has no platform's image")
		}
		m = imageManifest{}
		if err := r.getJSON(ctx, "manifests", pick, manifestAccept, &m); err != nil {
			return false, err
		}
	}
	if m.Config.Digest == "" {
		return false, errors.New("the manifest names no config")
	}
	var cfg struct {
		Config struct {
			Healthcheck *struct {
				Test []string `json:"Test"`
			} `json:"Healthcheck"`
		} `json:"config"`
	}
	if err := r.getJSON(ctx, "blobs", m.Config.Digest, "application/json, */*", &cfg); err != nil {
		return false, err
	}
	hc := cfg.Config.Healthcheck
	return hc != nil && len(hc.Test) > 0 && hc.Test[0] != "NONE", nil
}

// getJSON reads the repository's manifest or blob that the digest names,
// checks that it's what the digest says, and decodes it.
func (r *registryReader) getJSON(ctx context.Context, kind, dgst, accept string, v any) error {
	want, err := digest.Parse(dgst)
	if err != nil {
		return err
	}
	body, err := r.get(ctx, r.repo.base+r.repo.path+"/"+kind+"/"+want.String(), accept)
	if err != nil {
		return err
	}
	if want.Algorithm().FromBytes(body) != want {
		return fmt.Errorf("the registry's %s isn't the digest's", kind)
	}
	return json.Unmarshal(body, v)
}

// get reads what the URL serves, at most maxRegistryBytes, again with the
// registry's credentials when it challenges.
func (r *registryReader) get(ctx context.Context, u, accept string) ([]byte, error) {
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", accept)
		if r.authorization != "" {
			req.Header.Set("Authorization", r.authorization)
		}
		res, err := r.client.Do(req)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, maxRegistryBytes+1))
		_ = res.Body.Close()
		switch {
		case err != nil:
			return nil, err
		case res.StatusCode == http.StatusUnauthorized && r.authorization == "":
			if err := r.authorize(ctx, res.Header.Get("WWW-Authenticate")); err != nil {
				return nil, err
			}
			continue
		case res.StatusCode != http.StatusOK:
			return nil, fmt.Errorf("the registry answered %s", res.Status)
		case len(body) > maxRegistryBytes:
			return nil, errors.New("the registry's answer is too large")
		}
		return body, nil
	}
}

// authorize answers the registry's challenge: Basic with its credentials,
// or a Bearer token from its realm, for pulling the repository.
func (r *registryReader) authorize(ctx context.Context, challenge string) error {
	scheme, params := parseChallenge(challenge)
	switch strings.ToLower(scheme) {
	case "basic":
		if r.cred.Username == "" {
			return errors.New("the registry needs credentials")
		}
		r.authorization = "Basic " + basicAuth(r.cred)
		return nil
	case "bearer":
		token, err := r.token(ctx, params)
		if err != nil {
			return err
		}
		r.authorization = "Bearer " + token
		return nil
	}
	return fmt.Errorf("the registry asks for %q, which the worker doesn't speak", scheme)
}

// token gets a Bearer token for pulling the repository from the
// challenge's realm, with the registry's credentials when it has them: over
// HTTPS, or over HTTP to an insecure registry's realm, which the engine
// would reach the same way.
func (r *registryReader) token(ctx context.Context, params map[string]string) (string, error) {
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Host == "" || realm.Scheme != "https" && (realm.Scheme != "http" || !r.repo.insecure) {
		return "", errors.New("the registry's token realm isn't one to ask")
	}
	q := realm.Query()
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	q.Set("scope", "repository:"+r.repo.path+":pull")
	realm.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	if r.cred.Username != "" {
		req.Header.Set("Authorization", "Basic "+basicAuth(r.cred))
	}
	res, err := r.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the registry's token service answered %s", res.Status)
	}
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxRegistryBytes)).Decode(&body); err != nil {
		return "", err
	}
	if t := cmp.Or(body.Token, body.AccessToken); t != "" {
		return t, nil
	}
	return "", errors.New("the registry's token service gave no token")
}

// challengeParam is a parameter of a WWW-Authenticate challenge, such as
// realm="https://auth.docker.io/token".
var challengeParam = regexp.MustCompile(`([A-Za-z]+)="([^"]*)"`)

// parseChallenge parses a WWW-Authenticate header: its scheme and its
// quoted parameters.
func parseChallenge(h string) (string, map[string]string) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(h), " ")
	params := map[string]string{}
	for _, m := range challengeParam.FindAllStringSubmatch(rest, -1) {
		params[strings.ToLower(m[1])] = m[2]
	}
	return scheme, params
}

// basicAuth is Basic authentication's credentials.
func basicAuth(a protocol.RegistryAuth) string {
	return base64.StdEncoding.EncodeToString([]byte(a.Username + ":" + a.Password))
}
