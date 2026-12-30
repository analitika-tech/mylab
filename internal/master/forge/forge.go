// Package forge is what the master's webhooks for forges share: the push
// webhook of a git repository (package gitops) and the CI jobs' of a
// bare-metal project (package cijobs). It tells the forge that sent a
// delivery, verifies its signature on the body as it came, before anything
// reads it, and finds the JSON in it. It knows nothing of what a delivery
// says.
package forge

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"mime"
	"net/url"
	"strings"
)

// The forges whose deliveries the webhooks read.
const (
	GitHub  = "github"
	GitLab  = "gitlab"
	Gitea   = "gitea"
	Forgejo = "forgejo"
	Unknown = "unknown"
)

// Why Verify refuses a delivery.
const (
	MissingSignature = "missing_signature"
	BadSignature     = "bad_signature"
)

// The headers that a webhook reads, as each forge names them.
const (
	HeaderGitHubEvent     = "X-GitHub-Event"
	HeaderGitHubDelivery  = "X-GitHub-Delivery"
	HeaderHubSignature    = "X-Hub-Signature-256"
	HeaderGiteaEvent      = "X-Gitea-Event"
	HeaderGiteaDelivery   = "X-Gitea-Delivery"
	HeaderGiteaSignature  = "X-Gitea-Signature"
	HeaderForgejoEvent    = "X-Forgejo-Event"
	HeaderForgejoDelivery = "X-Forgejo-Delivery"
	HeaderForgejoSig      = "X-Forgejo-Signature"
	HeaderGitLabEvent     = "X-Gitlab-Event"
	HeaderGitLabToken     = "X-Gitlab-Token" //nolint:gosec // G101: a header's name, not a credential.
	HeaderGitLabUUID      = "X-Gitlab-Event-UUID"
)

// Delivery is a webhook's request: its headers, by the names above, and
// its body, as it came.
type Delivery struct {
	Headers     map[string]string
	ContentType string
	Body        []byte
}

// Of tells the forge from the delivery's headers. Forgejo and Gitea
// send GitHub's headers too, so theirs come first.
func Of(h map[string]string) (forge, event, delivery string) {
	switch {
	case h[HeaderForgejoEvent] != "":
		return Forgejo, h[HeaderForgejoEvent], h[HeaderForgejoDelivery]
	case h[HeaderGiteaEvent] != "":
		return Gitea, h[HeaderGiteaEvent], h[HeaderGiteaDelivery]
	case h[HeaderGitLabEvent] != "":
		return GitLab, h[HeaderGitLabEvent], h[HeaderGitLabUUID]
	case h[HeaderGitHubEvent] != "":
		return GitHub, h[HeaderGitHubEvent], h[HeaderGitHubDelivery]
	}
	return Unknown, "", ""
}

// Verify checks the delivery's signature with the secret, as its forge
// signs: GitLab sends the secret itself, and the others an HMAC-SHA256 of
// the body, in hexadecimal, GitHub's after "sha256=". It returns the reason
// of a refusal, or "".
func Verify(forge string, h map[string]string, body, secret []byte) string {
	if forge == GitLab {
		tok := h[HeaderGitLabToken]
		switch {
		case tok == "":
			return MissingSignature
		case !hmac.Equal([]byte(tok), secret):
			return BadSignature
		}
		return ""
	}
	var names []string
	switch forge {
	case Forgejo:
		names = []string{HeaderForgejoSig, HeaderGiteaSignature, HeaderHubSignature}
	case Gitea:
		names = []string{HeaderGiteaSignature, HeaderHubSignature}
	default:
		names = []string{HeaderHubSignature}
	}
	var sig string
	for _, n := range names {
		if sig = h[n]; sig != "" {
			break
		}
	}
	if sig == "" {
		return MissingSignature
	}
	got, err := hex.DecodeString(strings.TrimPrefix(sig, "sha256="))
	if err != nil {
		return BadSignature
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return BadSignature
	}
	return ""
}

// JSON returns the JSON of a delivery's body: the body, or the payload of a
// form, as GitHub and Gitea may send it. It reports whether the body is one
// of these.
func JSON(contentType string, body []byte) ([]byte, bool) {
	if mt, _, _ := mime.ParseMediaType(contentType); mt == "application/x-www-form-urlencoded" {
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, false
		}
		return []byte(form.Get("payload")), true
	}
	return body, true
}

// NewSecret returns a random secret of 32 bytes, as hexadecimal, for a
// webhook.
func NewSecret() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
