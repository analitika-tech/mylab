package swarmtest

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Update is a service update that the engine got (DEP-07): the service,
// its version, the spec's image, and the X-Registry-Auth header's
// username, decoded, and its TaskTemplate.ForceUpdate (DEP-12).
type Update struct {
	ServiceID, Version, Image, AuthUsername string
	ForceUpdate                             float64
}

// refreshes are the engine's registry and the updates that it got.
type refreshes struct {
	// digests are the digests that the registry has for images, by
	// reference, and authUsers the usernames of the distribution inspects'
	// credentials.
	digests   map[string]string
	authUsers []string
	// platforms are the platforms that a distribution inspect answers,
	// as os/architecture[/variant]: nil for linux/arm64 and an
	// attestation's unknown/unknown.
	platforms []string
	updates   []Update
	// state and message are how the updates end: completed when it's "".
	state, message string
}

// SetDigest makes the registry answer the image, with its tag, with the
// digest, as a multi-platform index's: a distribution inspect of an image
// that it doesn't have fails as a registry that refuses the credentials.
func (e *Engine) SetDigest(image, digest string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.rf.digests == nil {
		e.rf.digests = map[string]string{}
	}
	e.rf.digests[image] = digest
}

// SetPlatforms makes the registry answer each image with the platforms,
// each os/architecture or os/architecture/variant, as its index's.
func (e *Engine) SetPlatforms(platforms ...string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rf.platforms = platforms
}

// SetUpdateEnd makes the services' updates end in the state, such as
// paused, with the message.
func (e *Engine) SetUpdateEnd(state, message string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.rf.state, e.rf.message = state, message
}

// Updates returns the service updates that the engine got, in order.
func (e *Engine) Updates() []Update {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Update(nil), e.rf.updates...)
}

// DistributionUsers returns the usernames of the distribution inspects'
// credentials, in order, "" for none.
func (e *Engine) DistributionUsers() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.rf.authUsers...)
}

// authUsername returns the username of the request's X-Registry-Auth.
func authUsername(r *http.Request) string {
	b, err := base64.URLEncoding.DecodeString(r.Header.Get("X-Registry-Auth"))
	if err != nil {
		return ""
	}
	var a struct {
		Username string `json:"username"`
	}
	_ = json.Unmarshal(b, &a)
	return a.Username
}

// serveRefresh serves distribution inspects and service updates, and
// reports whether it did. An update replaces the recorded service's spec,
// keeps the previous one, and, when the image or the TaskTemplate's
// ForceUpdate changed, records an update that ends at once.
func (e *Engine) serveRefresh(w http.ResponseWriter, r *http.Request, path string) bool {
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/distribution/") && strings.HasSuffix(path, "/json"):
		name, _ := url.PathUnescape(strings.TrimSuffix(strings.TrimPrefix(path, "/distribution/"), "/json"))
		e.mu.Lock()
		e.rf.authUsers = append(e.rf.authUsers, authUsername(r))
		digest, ok := e.rf.digests[name]
		if tagged, pinned, found := strings.Cut(name, "@"); found && !ok {
			// A digest of an image that it has, which a registry answers
			// as it is.
			_, ok = e.rf.digests[tagged]
			digest = pinned
		}
		platforms := []map[string]any{{"architecture": "arm64", "os": "linux"}, {"architecture": "unknown", "os": "unknown"}}
		if e.rf.platforms != nil {
			platforms = nil
			for _, p := range e.rf.platforms {
				parts := strings.SplitN(p, "/", 3)
				pl := map[string]any{"os": parts[0], "architecture": parts[1]}
				if len(parts) == 3 {
					pl["variant"] = parts[2]
				}
				platforms = append(platforms, pl)
			}
		}
		e.mu.Unlock()
		if !ok {
			apiError(w, http.StatusUnauthorized, "pull access denied, repository does not exist or may require authorization")
			return true
		}
		writeJSON(w, map[string]any{
			"Descriptor": map[string]any{"mediaType": "application/vnd.oci.image.index.v1+json", "digest": digest,
				"size": 1609},
			"Platforms": platforms,
		})
		return true
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/services/") && strings.HasSuffix(path, "/update"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/services/"), "/update")
		body, _ := io.ReadAll(r.Body)
		var spec map[string]any
		if err := json.Unmarshal(body, &spec); err != nil {
			apiError(w, http.StatusBadRequest, "bad spec")
			return true
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		svc := findService(e.recorded, id)
		if svc == nil {
			apiError(w, http.StatusNotFound, "service "+id+" not found")
			return true
		}
		svc = clone(svc)
		image := func(spec map[string]any) string {
			tt, _ := spec["TaskTemplate"].(map[string]any)
			cs, _ := tt["ContainerSpec"].(map[string]any)
			return str(cs, "Image")
		}
		force := func(spec map[string]any) float64 {
			tt, _ := spec["TaskTemplate"].(map[string]any)
			f, _ := tt["ForceUpdate"].(float64)
			return f
		}
		old, _ := svc["Spec"].(map[string]any)
		e.rf.updates = append(e.rf.updates, Update{ServiceID: id, Version: r.URL.Query().Get("version"), Image: image(spec),
			AuthUsername: authUsername(r), ForceUpdate: force(spec)})
		if image(old) != image(spec) || force(old) != force(spec) {
			now := time.Now().UTC().Format(time.RFC3339Nano)
			state := e.rf.state
			if state == "" {
				state = "completed"
			}
			svc["UpdateStatus"] = map[string]any{"State": state, "StartedAt": now, "CompletedAt": now,
				"Message": e.rf.message}
		}
		svc["PreviousSpec"], svc["Spec"] = old, spec
		e.recorded.services[id] = svc
		writeJSON(w, map[string]any{"Warnings": nil})
		return true
	}
	return false
}
