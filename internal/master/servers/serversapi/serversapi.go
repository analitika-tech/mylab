// Package serversapi is the HTTP API of the servers of the projects (DESIGN
// §5, §6.4): their operations, which package servers serves.
package serversapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/ratelimit"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/servers"
)

// The paths of the operations.
const (
	// ServersPath is the path of a project's servers.
	ServersPath = api.ProjectPath + "/servers"
	// ProbePath is the path of the probe of a server that isn't saved.
	ProbePath = ServersPath + "/probe"
	// ServerPath is the path of a server of a project.
	ServerPath = ServersPath + "/{server_id}"
	// PingPath is the path of the ping of a server.
	PingPath = ServerPath + "/ping"
	// AcceptHostKeyPath is the path of the acceptance of a server's pending
	// host key.
	AcceptHostKeyPath = ServerPath + "/host-key/accept"
)

// The rate limits of the operations that connect to servers, per user: each
// connection takes the master up to 45 seconds, and reaches out to a host.
var (
	// ProbeRateLimit limits the probes.
	ProbeRateLimit = ratelimit.Limit{Count: 20, Per: time.Minute}
	// PingRateLimit limits the pings.
	PingRateLimit = ratelimit.Limit{Count: 30, Per: time.Minute}
)

// Server is a server as the API shows it.
type Server struct {
	ID             string                       `json:"id" doc:"The server's ID."`
	Name           string                       `json:"name" doc:"The server's name, a DNS label, unique in the project: its host name in Ansible inventories."`
	Description    string                       `json:"description" doc:"What the server is for, in markdown, up to 10,000 characters: empty for none."`
	Address        string                       `json:"address" doc:"What the master connects to: an IP address, or a DNS name." example:"10.0.0.11"`
	Port           int                          `json:"port" doc:"The SSH port." example:"22"`
	SSHUser        string                       `json:"ssh_user" doc:"The user that the master signs in as." example:"root"`
	SSHKeyID       string                       `json:"ssh_key_id" doc:"The ID of the project's SSH key that the master signs in with."`
	ClusterRole    string                       `json:"cluster_role" enum:"manager,worker,database" doc:"The server's role in the project's cluster, which the cluster's built-in playbook reads: manager or worker, or database for a database server, in no cluster, which the cluster's built-ins never target."`
	HostKey        HostKey                      `json:"host_key" doc:"The pinned host key: every connection from the master refuses a server that presents another one."`
	PendingHostKey api.Nullable[PendingHostKey] `json:"pending_host_key" doc:"The other host key that a connection from the master saw, and refused, which waits to be accepted; null when there's none."`
	CreatedAt      time.Time                    `json:"created_at" doc:"When the server was created."`
	CreatedBy      string                       `json:"created_by" doc:"The ID of the user who created the server."`
	UpdatedAt      time.Time                    `json:"updated_at" doc:"When the server last changed: its fields, or its pinned host key."`
	UpdatedBy      string                       `json:"updated_by" doc:"The ID of the user who last changed it."`
}

// HostKey is a server's pinned host key.
type HostKey struct {
	Type        string `json:"type" enum:"ssh-ed25519,ecdsa-sha2-nistp256,ecdsa-sha2-nistp384,ecdsa-sha2-nistp521,ssh-rsa" doc:"The key's type, as SSH names it."`
	Fingerprint string `json:"fingerprint" doc:"The SHA-256 fingerprint of the key, as ssh-keygen -l prints it." example:"SHA256:5BLp2A+frSsG2w1CR3QO+naA6PRJ/HGdwAPN07Thcr8"`
}

// PendingHostKey is a host key that waits to be accepted.
type PendingHostKey struct {
	Type        string    `json:"type" enum:"ssh-ed25519,ecdsa-sha2-nistp256,ecdsa-sha2-nistp384,ecdsa-sha2-nistp521,ssh-rsa" doc:"The key's type, as SSH names it."`
	Fingerprint string    `json:"fingerprint" doc:"The SHA-256 fingerprint of the key, as ssh-keygen -l prints it: what POST .../host-key/accept takes, once someone has checked it on the server." example:"SHA256:5BLp2A+frSsG2w1CR3QO+naA6PRJ/HGdwAPN07Thcr8"`
	SeenAt      time.Time `json:"seen_at" doc:"When a connection from the master first saw the key."`
}

// ServerOf returns s as the API shows it.
func ServerOf(s servers.Server) Server {
	out := Server{
		ID:          s.ID,
		Name:        s.Name,
		Description: s.Description,
		Address:     s.Address,
		Port:        s.Port,
		SSHUser:     s.SSHUser,
		SSHKeyID:    s.SSHKeyID,
		ClusterRole: s.ClusterRole,
		HostKey:     HostKey{Type: s.HostKey.Type, Fingerprint: s.HostKey.Fingerprint},
		CreatedAt:   s.CreatedAt.UTC(),
		CreatedBy:   s.CreatedBy,
		UpdatedAt:   s.UpdatedAt.UTC(),
		UpdatedBy:   s.UpdatedBy,
	}
	if p := s.PendingHostKey; p != nil {
		out.PendingHostKey = api.NullableOf(PendingHostKey{
			Type:        p.Type,
			Fingerprint: p.Fingerprint,
			SeenAt:      p.SeenAt.UTC(),
		})
	}
	return out
}

// ProbeResult is how a probe or a ping went.
type ProbeResult struct {
	OK       bool                       `json:"ok" doc:"Whether the master connected, signed in, and ran hostname && uname -m."`
	Hostname *string                    `json:"hostname" doc:"The server's host name, as hostname printed it; null unless ok." example:"vm-1"`
	Arch     *string                    `json:"arch" doc:"The server's architecture, as uname -m printed it; null unless ok." example:"x86_64"`
	HostKey  api.Nullable[ProbeHostKey] `json:"host_key" doc:"The host key that the server presented; null when the connection didn't get that far."`
	// LatencyMS counts whole milliseconds.
	LatencyMS int64                    `json:"latency_ms" doc:"How long the probe took, in milliseconds, whether it failed or not."`
	Error     api.Nullable[ProbeError] `json:"error" doc:"Why the probe failed; null when ok."`
}

// ProbeHostKey is the host key that a server presented.
type ProbeHostKey struct {
	Type        string `json:"type" enum:"ssh-ed25519,ecdsa-sha2-nistp256,ecdsa-sha2-nistp384,ecdsa-sha2-nistp521,ssh-rsa" doc:"The key's type, as SSH names it."`
	Fingerprint string `json:"fingerprint" doc:"The SHA-256 fingerprint of the key, as ssh-keygen -l prints it." example:"SHA256:5BLp2A+frSsG2w1CR3QO+naA6PRJ/HGdwAPN07Thcr8"`
	PublicKey   string `json:"public_key" doc:"The key in SSH's public key format, as known_hosts holds it: its type and its base64." example:"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILzReP93wnv9z6RhbPm9EMEDHgF4+7DrNQN3lv2ymEUh"`
}

// ProbeError is why a probe or a ping failed.
type ProbeError struct {
	Code    string `json:"code" enum:"unreachable,timeout,auth_failed,host_key_changed,command_failed" doc:"What failed: unreachable, the master can't connect, or the server doesn't answer as an SSH server; timeout, the connection (10 s), the SSH handshake (15 s) or the command (20 s) took too long; auth_failed, the server refused the SSH key for the user; host_key_changed, the server presented another host key than the expected one; command_failed, the command failed, or printed something else than a host name and an architecture."`
	Message string `json:"message" doc:"What failed, for people."`
}

// ProbeResultOf returns r as the API shows it.
func ProbeResultOf(r servers.Result) ProbeResult {
	out := ProbeResult{OK: r.OK, LatencyMS: r.Latency.Milliseconds()}
	if r.OK {
		out.Hostname, out.Arch = &r.Hostname, &r.Arch
	}
	if k := r.HostKey; k != nil {
		out.HostKey = api.NullableOf(ProbeHostKey{Type: k.Type, Fingerprint: k.Fingerprint, PublicKey: k.PublicKey})
	}
	if e := r.Error; e != nil {
		out.Error = api.NullableOf(ProbeError{Code: e.Code, Message: e.Message})
	}
	return out
}

// ProbeRequest is the body of POST /api/v1/projects/{project_id}/servers/probe.
type ProbeRequest struct {
	Address  string `json:"address" minLength:"1" maxLength:"253" doc:"What the master connects to: an IP address, or a DNS name of up to 253 characters, without a scheme or a port." example:"10.0.0.11"`
	Port     int    `json:"port,omitempty" required:"false" minimum:"1" maximum:"65535" default:"22" doc:"The SSH port, 1 to 65535." example:"22"`
	SSHUser  string `json:"ssh_user" pattern:"^[a-z_][a-z0-9_-]{0,31}$" doc:"The user that the master signs in as: a lowercase letter or _, then up to 31 lowercase letters, digits, _ and -." example:"root"`
	SSHKeyID string `json:"ssh_key_id" doc:"The ID of the project's SSH key that the master signs in with. A key that isn't the project's is a 404 ssh_key_not_found."`
}

// CreateServerRequest is the body of POST
// /api/v1/projects/{project_id}/servers.
type CreateServerRequest struct {
	Name                       string `json:"name" pattern:"^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$" doc:"The server's name: a DNS label of 1 to 63 lowercase letters, digits and hyphens, without a hyphen first or last, unique in the project. It's the server's host name in Ansible inventories." example:"vm-1"`
	Description                string `json:"description,omitempty" required:"false" doc:"What the server is for, in markdown, up to 10,000 characters."`
	Address                    string `json:"address" minLength:"1" maxLength:"253" doc:"What the master connects to: an IP address, or a DNS name of up to 253 characters, without a scheme or a port. The master stores IP addresses in their canonical form, and DNS names in lower case." example:"10.0.0.11"`
	Port                       int    `json:"port,omitempty" required:"false" minimum:"1" maximum:"65535" default:"22" doc:"The SSH port, 1 to 65535." example:"22"`
	SSHUser                    string `json:"ssh_user" pattern:"^[a-z_][a-z0-9_-]{0,31}$" doc:"The user that the master signs in as: a lowercase letter or _, then up to 31 lowercase letters, digits, _ and -." example:"root"`
	SSHKeyID                   string `json:"ssh_key_id" doc:"The ID of the project's SSH key that the master signs in with. Its public key must be in the user's ~/.ssh/authorized_keys on the server. A key that isn't the project's is a 404 ssh_key_not_found."`
	ClusterRole                string `json:"cluster_role,omitempty" required:"false" enum:"manager,worker,database" doc:"The server's role in the project's cluster, which the cluster's built-in playbook reads: manager or worker, or database for a database server, in no cluster, which the cluster's built-ins never target. By default worker, and database in a database project, where any other is a 422 validation_failed."`
	ExpectedHostKeyFingerprint string `json:"expected_host_key_fingerprint,omitempty" required:"false" doc:"The SHA-256 fingerprint that the server's host key must have, as ssh-keygen -l prints it on the server for the file of its strongest key, such as /etc/ssh/ssh_host_ed25519_key.pub: the master asks for an Ed25519 key first, then ECDSA from P-521 down, then RSA. Without it, the master trusts the key that it sees, on first use. Another key, even another of the server's, is a 422 host_key_mismatch, whose error names the key that the server presented." example:"SHA256:5BLp2A+frSsG2w1CR3QO+naA6PRJ/HGdwAPN07Thcr8"`
}

// UpdateServerRequest is the body of PATCH
// /api/v1/projects/{project_id}/servers/{server_id}: the fields that it
// holds change, and the others stay as they are.
type UpdateServerRequest struct {
	Name                       *string `json:"name,omitempty" required:"false" pattern:"^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$" doc:"The new name: a DNS label, unique in the project." example:"vm-1"`
	Description                *string `json:"description,omitempty" required:"false" doc:"The new description, in markdown, up to 10,000 characters: empty for none."`
	Address                    *string `json:"address,omitempty" required:"false" minLength:"1" maxLength:"253" doc:"The new address: an IP address, or a DNS name. A change of the address probes the server again, and pins the host key that the probe sees." example:"10.0.0.11"`
	Port                       *int    `json:"port,omitempty" required:"false" minimum:"1" maximum:"65535" doc:"The new SSH port. A change of the port probes the server again, and pins the host key that the probe sees." example:"22"`
	SSHUser                    *string `json:"ssh_user,omitempty" required:"false" pattern:"^[a-z_][a-z0-9_-]{0,31}$" doc:"The new user that the master signs in as. A change of the user probes the server, with the pinned host key, to prove that the user can sign in." example:"root"`
	SSHKeyID                   *string `json:"ssh_key_id,omitempty" required:"false" doc:"The ID of the project's SSH key that the master signs in with from now on. A change of the key probes the server, with the pinned host key, to prove that the key can sign in."`
	ClusterRole                *string `json:"cluster_role,omitempty" required:"false" enum:"manager,worker,database" doc:"The server's new role in the project's cluster: manager, worker, or database for a database server, in no cluster. It doesn't touch the cluster: it applies the next time the cluster's built-in playbook runs, which never targets a database server, nor takes a node out of the cluster. In a database project, any but database is a 422 validation_failed."`
	ExpectedHostKeyFingerprint string  `json:"expected_host_key_fingerprint,omitempty" required:"false" doc:"The SHA-256 fingerprint that the server's host key must have at its new address or port, as on create. It goes only with a change of the address or the port." example:"SHA256:5BLp2A+frSsG2w1CR3QO+naA6PRJ/HGdwAPN07Thcr8"`
}

// AcceptHostKeyRequest is the body of POST
// /api/v1/projects/{project_id}/servers/{server_id}/host-key/accept.
type AcceptHostKeyRequest struct {
	Fingerprint string `json:"fingerprint" maxLength:"100" doc:"The SHA-256 fingerprint of the pending host key, as the server shows it, and as ssh-keygen -l prints it on the server: the proof that someone checked the key." example:"SHA256:5BLp2A+frSsG2w1CR3QO+naA6PRJ/HGdwAPN07Thcr8"`
}

type listServersInput struct {
	ProjectID   string `path:"project_id" doc:"The project's ID."`
	ClusterRole string `query:"cluster_role" enum:"manager,worker,database" doc:"Only the servers with this cluster role. Without it, all of them."`
	api.ListParams
}

type listServersOutput struct {
	Body api.Page[Server]
}

type probeInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      ProbeRequest
}

type createServerInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      CreateServerRequest
}

type serverInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	ServerID  string `path:"server_id" doc:"The server's ID."`
}

type updateServerInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	ServerID  string `path:"server_id" doc:"The server's ID."`
	Body      UpdateServerRequest
}

type acceptHostKeyInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	ServerID  string `path:"server_id" doc:"The server's ID."`
	Body      AcceptHostKeyRequest
}

type serverOutput struct {
	Body Server
}

// ServerWithNotes is a server as its get shows it: with the notes that reference it (NOTE-03).
type ServerWithNotes struct {
	Server
	api.Notes
}

type serverWithNotesOutput struct {
	Body ServerWithNotes
}

type probeOutput struct {
	Body ProbeResult
}

// The descriptions that several operations share.
const (
	probeFailedDoc = "A probe that fails is a 422 server_probe_failed, whose errors are the probe's error, as " +
		"error.code and error.message."
	keysDoc = "The SSH client offers the host key algorithms ssh-ed25519, ecdsa-sha2-nistp521, ecdsa-sha2-nistp384, " +
		"ecdsa-sha2-nistp256, rsa-sha2-512 and rsa-sha2-256, in this order, so that the key that the master pins " +
		"is the strongest that the server has. Its connections have a 10 s connect timeout, a 15 s handshake " +
		"deadline, and a 20 s limit for the command, hostname && uname -m, the only one that the master runs."
)

// RegisterServers registers on a the operations of the servers of the
// projects, which s serves. s is nil when a serves no requests, as for the
// OpenAPI document.
func RegisterServers(a *api.API, s *servers.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "probe-server",
			Method:      http.MethodPost,
			Path:        ProbePath,
			Summary:     "Probe a server",
			Description: "Connects to the server, signs in, and runs hostname && uname -m, as creating the server " +
				"would, and returns how it went, with the host key that the server presented: check its fingerprint " +
				"on the server, and pass it to the create as expected_host_key_fingerprint. It saves nothing. A probe " +
				"that fails is still a 200, whose error says why. " + keysDoc,
			Tags:   []string{"Servers"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ServersCreate),
		RateLimits: []api.RateLimit{{Limit: ProbeRateLimit, By: api.PerPrincipal}},
	}, func(ctx context.Context, in *probeInput) (*probeOutput, error) {
		r, err := s.Probe(ctx, in.ProjectID, servers.Connection{
			Address:  in.Body.Address,
			Port:     in.Body.Port,
			SSHUser:  in.Body.SSHUser,
			SSHKeyID: in.Body.SSHKeyID,
		})
		if err != nil {
			return nil, err
		}
		return &probeOutput{Body: ProbeResultOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-servers",
			Method:      http.MethodGet,
			Path:        ServersPath,
			Summary:     "List a project's servers",
			Description: "Lists the project's servers, in the order of their IDs: all of them, or those with the " +
				"cluster_role.",
			Tags:   []string{"Servers"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ServersRead),
	}, func(ctx context.Context, in *listServersInput) (*listServersOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, in.ClusterRole, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Server, len(list))
		for i, server := range list {
			items[i] = ServerOf(server)
		}
		return &listServersOutput{Body: api.NewPage(items, in.Limit, func(s Server) string { return s.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-server",
			Method:      http.MethodPost,
			Path:        ServersPath,
			Summary:     "Create a server",
			Description: "Probes the server, as POST .../servers/probe does, and saves it, with the host key that " +
				"the probe saw pinned: the key with the expected_host_key_fingerprint, or, without one, the key that " +
				"the server presented, trusted on first use. Every later connection from the master refuses a server " +
				"that presents another key. " + probeFailedDoc + " A host key without the expected fingerprint is a " +
				"422 host_key_mismatch, and saves nothing. A name that another server of the project has is a 409 " +
				"server_name_taken. A host key that another server has pinned, in this project or another one, is a " +
				"409 host_already_registered, which doesn't name the other project: a host can be one server, in one " +
				"project, at most, since two clusters would fight over its Docker engine. " + keysDoc,
			Tags:          []string{"Servers"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict},
			DefaultStatus: http.StatusCreated,
		},
		Permission: string(rbac.ServersCreate),
	}, func(ctx context.Context, in *createServerInput) (*serverOutput, error) {
		server, err := s.Create(ctx, in.ProjectID, servers.NewServer{
			Name:        in.Body.Name,
			Description: in.Body.Description,
			Connection: servers.Connection{
				Address:  in.Body.Address,
				Port:     in.Body.Port,
				SSHUser:  in.Body.SSHUser,
				SSHKeyID: in.Body.SSHKeyID,
			},
			ClusterRole:                in.Body.ClusterRole,
			ExpectedHostKeyFingerprint: in.Body.ExpectedHostKeyFingerprint,
		})
		if err != nil {
			return nil, err
		}
		return &serverOutput{Body: ServerOf(server)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-server",
			Method:      http.MethodGet,
			Path:        ServerPath,
			Summary:     "Get a server",
			Description: "Returns the server, with its pinned host key, the pending one, if any, and the notes that " +
				"reference it. A server of another project is a 404 server_not_found, as is one that doesn't exist.",
			Tags:   []string{"Servers"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ServersRead),
	}, func(ctx context.Context, in *serverInput) (*serverWithNotesOutput, error) {
		server, err := s.Get(ctx, in.ProjectID, in.ServerID)
		if err != nil {
			return nil, err
		}
		linked, err := a.LinkedNotes(ctx, in.ProjectID, servers.TargetType, server.ID)
		if err != nil {
			return nil, err
		}
		return &serverWithNotesOutput{Body: ServerWithNotes{Server: ServerOf(server), Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-server",
			Method:      http.MethodPatch,
			Path:        ServerPath,
			Summary:     "Update a server",
			Description: "Changes the fields that the request holds. A change of the address or the port probes the " +
				"server again, and pins the host key that the probe sees, as on create, which clears the pending " +
				"key; only then does expected_host_key_fingerprint go with the request. A change of the user or the " +
				"SSH key probes the server with the pinned host key, to prove that they can sign in. " +
				probeFailedDoc + " Such a probe changes nothing, but a server that presents another host key than " +
				"the pinned one has it recorded as its pending key. A change of the cluster role doesn't touch the " +
				"cluster: it applies the next time the cluster playbook runs. A name that another server of the " +
				"project has is a 409 server_name_taken, and a host key that another server has pinned a 409 " +
				"host_already_registered. A change of the server's connection or host key that another request " +
				"saves during the probe, or that the request's fields would undo, is a 409 server_changed: get " +
				"the server, and try again.",
			Tags:   []string{"Servers"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.ServersUpdate),
	}, func(ctx context.Context, in *updateServerInput) (*serverOutput, error) {
		server, err := s.Update(ctx, in.ProjectID, in.ServerID, servers.Update{
			Name:                       in.Body.Name,
			Description:                in.Body.Description,
			Address:                    in.Body.Address,
			Port:                       in.Body.Port,
			SSHUser:                    in.Body.SSHUser,
			SSHKeyID:                   in.Body.SSHKeyID,
			ClusterRole:                in.Body.ClusterRole,
			ExpectedHostKeyFingerprint: in.Body.ExpectedHostKeyFingerprint,
		})
		if err != nil {
			return nil, err
		}
		return &serverOutput{Body: ServerOf(server)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-server",
			Method:      http.MethodDelete,
			Path:        ServerPath,
			Summary:     "Delete a server",
			Description: "Deletes the server. It leaves the cluster alone: a node that's in the project's Docker " +
				"Swarm stays there until a playbook removes it, so remove it with a playbook first.",
			Tags:   []string{"Servers"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ServersDelete),
	}, func(ctx context.Context, in *serverInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.ProjectID, in.ServerID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "ping-server",
			Method:      http.MethodPost,
			Path:        PingPath,
			Summary:     "Ping a server",
			Description: "Connects to the server, signs in, and runs hostname && uname -m, and returns how it went, " +
				"as a probe does, but accepting only the pinned host key. A ping that fails is still a 200, whose " +
				"error says why. A server that presents another host key is refused, with the error " +
				"host_key_changed, and has the key recorded as its pending key: check its fingerprint on the server, " +
				"and accept it with POST .../host-key/accept if the change is expected.",
			Tags:   []string{"Servers"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.ServersRead),
		RateLimits: []api.RateLimit{{Limit: PingRateLimit, By: api.PerPrincipal}},
	}, func(ctx context.Context, in *serverInput) (*probeOutput, error) {
		r, err := s.Ping(ctx, in.ProjectID, in.ServerID)
		if err != nil {
			return nil, err
		}
		return &probeOutput{Body: ProbeResultOf(r)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "accept-server-host-key",
			Method:      http.MethodPost,
			Path:        AcceptHostKeyPath,
			Summary:     "Accept a server's new host key",
			Description: "Pins the server's pending host key, which a connection from the master saw and refused, " +
				"and clears it. The request must hold the pending key's fingerprint, as the proof that someone " +
				"checked it on the server; another fingerprint is a 422 fingerprint_mismatch. A server without a " +
				"pending key is a 409 no_pending_host_key, and a key that another server has pinned a 409 " +
				"host_already_registered.",
			Tags:   []string{"Servers"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.ServersUpdate),
	}, func(ctx context.Context, in *acceptHostKeyInput) (*serverOutput, error) {
		server, err := s.AcceptHostKey(ctx, in.ProjectID, in.ServerID, in.Body.Fingerprint)
		if err != nil {
			return nil, err
		}
		return &serverOutput{Body: ServerOf(server)}, nil
	})
}
