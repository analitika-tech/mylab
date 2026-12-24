// Package client calls the master's API for the worker (DESIGN §5): POST
// /api/v1/worker/register, with a join token, and GET
// /api/v1/worker/whoami, with the worker's credential. HTTPS verifies the
// master's certificate against the system's roots; LATER-08 pins the
// master's CA.
package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/internal/worker/state"
)

// The paths of the worker's operations.
const (
	RegisterPath = "/api/v1/worker/register"
	WhoamiPath   = "/api/v1/worker/whoami"
)

// The problem codes that the worker acts on.
const (
	// CodeJoinTokenInvalid: the join token is unknown, revoked, expired or
	// used up.
	CodeJoinTokenInvalid = "join_token_invalid"
	// CodeUnknownServer: the server isn't the join token's project's.
	CodeUnknownServer = "unknown_server"
	// CodeHostKeyMismatch: none of the host keys is the server's pinned
	// one.
	CodeHostKeyMismatch = "host_key_mismatch"
	// CodeHostInOtherProject: the host's engine has an active worker in
	// another project.
	CodeHostInOtherProject = "host_in_other_project"
	// CodeWorkerRevoked: the worker was revoked; it stops.
	CodeWorkerRevoked = "worker_revoked"
	// CodeUnauthorized: the credential is unknown, which the worker
	// retries, as the master may have been restored from a backup.
	CodeUnauthorized = "unauthorized"
)

// maxBody bounds the answers that the client reads.
const maxBody = 1 << 20

// Error is the master's answer to a request that it refused, from its
// problem details (RFC 9457).
type Error struct {
	Status int
	Code   string
	Detail string
}

func (e *Error) Error() string {
	if e.Detail == "" {
		return fmt.Sprintf("master answered %d %s", e.Status, e.Code)
	}
	return fmt.Sprintf("master answered %d %s: %s", e.Status, e.Code, e.Detail)
}

// Transient reports whether retrying may succeed: a 5xx, a 429 or a 408.
func (e *Error) Transient() bool {
	return e.Status >= 500 || e.Status == http.StatusTooManyRequests || e.Status == http.StatusRequestTimeout
}

// Client calls the master at one base URL.
type Client struct {
	base string
	http *http.Client
	ua   string
}

// New returns a Client of the master at masterURL, which must be https://,
// or http:// with allowInsecure (state.CheckMasterURL).
func New(masterURL string, allowInsecure bool) (*Client, error) {
	if err := state.CheckMasterURL(masterURL, allowInsecure); err != nil {
		return nil, err
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	t.ResponseHeaderTimeout = 30 * time.Second
	return &Client{
		base: strings.TrimSuffix(masterURL, "/"),
		http: &http.Client{
			Transport: t,
			// The API never redirects: following one could send a
			// credential elsewhere, or downgrade https:// to http://.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("the master redirected, which it never does")
			},
		},
		ua: "mylab-worker/" + buildinfo.Get().Version,
	}, nil
}

// Registration is the body of a registration.
type Registration struct {
	ServerID      string   `json:"server_id,omitempty"`
	Hostname      string   `json:"hostname"`
	OS            string   `json:"os"`
	Arch          string   `json:"arch"`
	WorkerVersion string   `json:"worker_version"`
	EngineID      string   `json:"engine_id,omitempty"`
	HostKeys      []string `json:"host_keys,omitempty"`
	// InCluster and MachineID are a worker's inside a connected Kubernetes
	// cluster, which has no server, host keys or engine (K8S-11).
	InCluster bool   `json:"in_cluster,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
}

// Registered is a registered worker, with its credential.
type Registered struct {
	WorkerID   string
	ProjectID  string
	ServerID   string
	Credential secret.Value
}

// Identity is who the master says the worker is.
type Identity struct {
	WorkerID   string `json:"worker_id"`
	ProjectID  string `json:"project_id"`
	ServerID   string `json:"server_id"`
	ServerName string `json:"server_name"`
}

// Register registers a worker with the join token. A refusal is an *Error.
func (c *Client) Register(ctx context.Context, joinToken secret.Value, reg Registration) (Registered, error) {
	body, err := json.Marshal(reg)
	if err != nil {
		return Registered{}, err
	}
	var out struct {
		WorkerID   string `json:"worker_id"`
		ProjectID  string `json:"project_id"`
		ServerID   string `json:"server_id"`
		Credential string `json:"credential"`
	}
	if err := c.do(ctx, http.MethodPost, RegisterPath, joinToken, body, http.StatusCreated, &out); err != nil {
		return Registered{}, err
	}
	r := Registered{
		WorkerID: out.WorkerID, ProjectID: out.ProjectID, ServerID: out.ServerID,
		Credential: secret.FromString(out.Credential),
	}
	if r.WorkerID == "" || r.ProjectID == "" || (r.ServerID == "") != reg.InCluster ||
		!strings.HasPrefix(out.Credential, state.CredentialPrefix) {
		return Registered{}, errors.New("the master's answer to the registration isn't a registered worker")
	}
	return r, nil
}

// Whoami returns the identity of the worker with the credential. A refusal
// is an *Error.
func (c *Client) Whoami(ctx context.Context, credential secret.Value) (Identity, error) {
	var id Identity
	if err := c.do(ctx, http.MethodGet, WhoamiPath, credential, nil, http.StatusOK, &id); err != nil {
		return Identity{}, err
	}
	return id, nil
}

// do sends a request with the bearer token and decodes the answer, of the
// status, into out.
func (c *Client) do(ctx context.Context, method, path string, bearer secret.Value, body []byte, want int, out any) error {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+string(bearer.Reveal()))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.ua)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// The URL is in the error, and holds no secret.
		return fmt.Errorf("%s %s: %w", method, path, unwrapURLError(err))
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("%s %s: reading the answer: %w", method, path, err)
	}
	if resp.StatusCode != want {
		e := &Error{Status: resp.StatusCode}
		var p struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		}
		if json.Unmarshal(b, &p) == nil {
			e.Code, e.Detail = p.Code, p.Detail
		}
		return e
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("%s %s: the answer isn't JSON: %w", method, path, err)
	}
	return nil
}

// unwrapURLError returns the error inside a *url.Error, whose URL the
// caller already names.
func unwrapURLError(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return ue.Err
	}
	return err
}
