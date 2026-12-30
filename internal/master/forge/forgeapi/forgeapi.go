// Package forgeapi is the input of the API's operations that receive a
// forge's webhook: the headers that name its event and sign it, and its
// body as it came (package forge).
package forgeapi

import (
	"fmt"
	"io"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/forge"
)

// MaxBytes bounds a delivery's body: a push of many commits is larger than
// the API's 1 MiB.
const MaxBytes = 4 << 20

// Delivery is the part of an operation's input that is the delivery. Its
// operation declares MaxBytes and RequestBody.
type Delivery struct {
	ContentType     string `header:"Content-Type" doc:"The body's type: a form-encoded delivery holds its JSON in payload."`
	GitHubEvent     string `header:"X-GitHub-Event" doc:"GitHub's event."`
	GitHubDelivery  string `header:"X-GitHub-Delivery" doc:"GitHub's delivery ID."`
	HubSignature    string `header:"X-Hub-Signature-256" doc:"GitHub's signature: sha256=, then the HMAC-SHA256 of the body with the secret, in hexadecimal."`
	GiteaEvent      string `header:"X-Gitea-Event" doc:"Gitea's event."`
	GiteaDelivery   string `header:"X-Gitea-Delivery" doc:"Gitea's delivery ID."`
	GiteaSignature  string `header:"X-Gitea-Signature" doc:"Gitea's signature: the HMAC-SHA256 of the body with the secret, in hexadecimal."`
	ForgejoEvent    string `header:"X-Forgejo-Event" doc:"Forgejo's event."`
	ForgejoDelivery string `header:"X-Forgejo-Delivery" doc:"Forgejo's delivery ID."`
	ForgejoSig      string `header:"X-Forgejo-Signature" doc:"Forgejo's signature, as Gitea's."`
	GitLabEvent     string `header:"X-Gitlab-Event" doc:"GitLab's event, such as Push Hook."`
	GitLabToken     string `header:"X-Gitlab-Token" doc:"GitLab's secret token: the webhook's secret itself."`
	GitLabUUID      string `header:"X-Gitlab-Event-UUID" doc:"GitLab's delivery ID."`
	Payload         Body
}

// Body is a delivery's body, as it came, which the signature covers, up to
// MaxBytes.
type Body struct {
	body []byte
	err  error
}

// Resolve reads the request's body: a larger one than MaxBytes is a 413.
func (b *Body) Resolve(ctx huma.Context) []error {
	r := ctx.BodyReader()
	if r == nil {
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	switch {
	case err != nil:
		b.err = huma.Error400BadRequest("the body can't be read: " + err.Error())
	case len(body) > MaxBytes:
		b.err = huma.Error413RequestEntityTooLarge(fmt.Sprintf("the body is larger than %d bytes", MaxBytes))
	default:
		b.body = body
	}
	return nil
}

// Read returns the delivery, or the problem of a body that couldn't be
// read. The input no longer holds GitLab's token, which is the secret.
func (d *Delivery) Read() (forge.Delivery, error) {
	if d.Payload.err != nil {
		return forge.Delivery{}, d.Payload.err
	}
	out := forge.Delivery{
		ContentType: d.ContentType, Body: d.Payload.body,
		Headers: map[string]string{
			forge.HeaderGitHubEvent: d.GitHubEvent, forge.HeaderGitHubDelivery: d.GitHubDelivery,
			forge.HeaderHubSignature: d.HubSignature, forge.HeaderGiteaEvent: d.GiteaEvent,
			forge.HeaderGiteaDelivery: d.GiteaDelivery, forge.HeaderGiteaSignature: d.GiteaSignature,
			forge.HeaderForgejoEvent: d.ForgejoEvent, forge.HeaderForgejoDelivery: d.ForgejoDelivery,
			forge.HeaderForgejoSig: d.ForgejoSig, forge.HeaderGitLabEvent: d.GitLabEvent,
			forge.HeaderGitLabToken: d.GitLabToken, forge.HeaderGitLabUUID: d.GitLabUUID,
		},
	}
	d.GitLabToken = ""
	return out, nil
}

// RequestBody documents the operation's body, without schemas: Body reads
// it as it came, which the signature covers.
func RequestBody() *huma.RequestBody {
	return &huma.RequestBody{
		Description: "The forge's delivery, as it sent it.",
		Content:     map[string]*huma.MediaType{"application/json": {}, "application/x-www-form-urlencoded": {}},
	}
}
