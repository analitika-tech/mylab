// Package servers is the master's servers (DESIGN §6.4, §7.3): the hosts
// of a project that the master reaches over SSH, with the project's SSH
// keys, to run its playbooks.
//
// A server's host key is pinned. The probe before a server is saved trusts
// the key that it sees, on first use, or checks it against a fingerprint
// that the caller got from the host; every later connection refuses a
// server that presents another key. That key waits, as the server's
// pending key, until someone with servers.update accepts it. A host key is
// pinned for one server at most, in any project: one host can't be in two
// projects, whose clusters would fight over one Docker engine.
//
// The SSH client offers the strongest host key algorithms first. A probe
// or a ping runs one fixed command, Command, which callers can't change,
// within the limits ConnectTimeout, HandshakeTimeout and CommandTimeout.
//
// Targets gives the servers' connection details and pinned host keys to
// the runs (RUN-01), and Connect a signed-in connection to the commands on
// the project's servers (RUN-07), which run what their callers ask. No API
// operation exposes either, and they check no permission: their callers
// check their own.
package servers

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

// TargetType is the target type of the audit events about servers.
const TargetType = "server"

// The cluster roles of servers: their roles in the project's cluster, which
// the cluster playbook reads (RUN-04), or ClusterRoleDatabase for a server
// that's in no cluster (RES-09).
const (
	ClusterRoleManager = "manager"
	ClusterRoleWorker  = "worker"
	// ClusterRoleDatabase is a database server's: a server of the project
	// that's in no cluster. The cluster's built-ins never target it, and
	// neither the cluster's views nor the inventory expect it to be a node.
	ClusterRoleDatabase = "database"
)

// ClusterRoles are the cluster roles, in the order in which forms offer
// them.
var ClusterRoles = []string{ClusterRoleWorker, ClusterRoleManager, ClusterRoleDatabase}

// InCluster reports whether a server with the cluster role is one of the
// cluster's: a manager or a worker, and not a database server.
func InCluster(role string) bool {
	return role == ClusterRoleManager || role == ClusterRoleWorker
}

// DefaultPort is the SSH port of a server whose port isn't given.
const DefaultPort = 22

// MaxAddressLength is the length of the longest address: the longest DNS
// name.
const MaxAddressLength = 253

// The codes of the errors of probes and pings.
const (
	// ProbeUnreachable is a server that the master can't connect to, or
	// that doesn't answer as an SSH server.
	ProbeUnreachable = "unreachable"
	// ProbeTimeout is a connection, a handshake or a command that took
	// longer than its limit.
	ProbeTimeout = "timeout"
	// ProbeAuthFailed is a server that refused the SSH key for the user.
	ProbeAuthFailed = "auth_failed"
	// ProbeHostKeyChanged is a server that presented another host key than
	// the expected one.
	ProbeHostKeyChanged = "host_key_changed"
	// ProbeCommandFailed is a command that failed, or printed something
	// else than a host name and an architecture.
	ProbeCommandFailed = "command_failed"
)

// The codes of the errors that carry what went wrong in a connection.
const (
	// CodeProbeFailed is a server whose probe failed, on a create or an
	// update. Its details are the probe's error: error.code and
	// error.message.
	CodeProbeFailed = "server_probe_failed"
	// CodeHostKeyMismatch is a server that presented another host key than
	// the one of expected_host_key_fingerprint. Its detail names the key
	// that the server presented.
	CodeHostKeyMismatch = "host_key_mismatch"
)

// Server is a server of a project.
type Server struct {
	ID        string
	ProjectID string
	// Name is a DNS label, unique in the project: the server's host name in
	// Ansible inventories.
	Name string
	// Description says what the server is for, or is "".
	Description string
	Connection
	// ClusterRole is ClusterRoleManager, ClusterRoleWorker or
	// ClusterRoleDatabase.
	ClusterRole string
	// HostKey is the pinned host key.
	HostKey HostKey
	// PendingHostKey is the other host key that a connection saw, which
	// waits to be accepted, or nil.
	PendingHostKey *PendingHostKey
	CreatedAt      time.Time
	CreatedBy      string
	// UpdatedAt is when the server last changed: its fields, or its pinned
	// host key.
	UpdatedAt time.Time
	UpdatedBy string
}

// Connection is how the master reaches a server.
type Connection struct {
	// Address is an IP address, or a DNS name in lower case, without a
	// scheme or a port.
	Address string
	// Port is the SSH port, 1 to 65535. A new server's port is DefaultPort
	// when it's 0.
	Port int
	// SSHUser is the user that the master signs in as.
	SSHUser string
	// SSHKeyID is the ID of the project's SSH key that the master signs in
	// with.
	SSHKeyID string
}

// HostKey is an SSH host key.
type HostKey struct {
	// Type is the key's SSH type: ssh-ed25519, ecdsa-sha2-nistp256,
	// ecdsa-sha2-nistp384, ecdsa-sha2-nistp521 or ssh-rsa.
	Type string
	// Fingerprint is the SHA-256 fingerprint of the key, as ssh-keygen -l
	// prints it.
	Fingerprint string
	// PublicKey is the key in SSH's public key format, as authorized_keys
	// and known_hosts hold it: its type and its base64, without a comment.
	PublicKey string
}

// PendingHostKey is a host key that waits to be accepted.
type PendingHostKey struct {
	HostKey
	// SeenAt is when a connection first saw the key.
	SeenAt time.Time
}

// Result is how a probe or a ping went.
type Result struct {
	// OK reports whether the master connected, signed in and ran Command.
	OK bool
	// Hostname and Arch are what Command printed: the server's host name
	// and its architecture, such as x86_64. They're "" unless OK.
	Hostname string
	Arch     string
	// HostKey is the host key that the server presented, or nil when the
	// connection didn't get that far.
	HostKey *HostKey
	// Latency is how long the probe took, whether it failed or not.
	Latency time.Duration
	// Error is why the probe failed, or nil.
	Error *ProbeError
}

// ProbeError is why a probe or a ping failed.
type ProbeError struct {
	// Code is one of the Probe codes, such as ProbeUnreachable.
	Code string
	// Message is for people. It's the master's own: it never quotes the
	// SSH library or the server, but the first line of the command's
	// standard error, cut and with only its printable characters.
	Message string
}

// NewServer is what Create needs to create a server.
type NewServer struct {
	Name        string
	Description string
	Connection
	// ClusterRole, when it's "", is ClusterRoleDatabase in a database
	// project, and ClusterRoleWorker in any other.
	ClusterRole string
	// ExpectedHostKeyFingerprint is the fingerprint that the server's host
	// key must have, or "" to trust the key on first use.
	ExpectedHostKeyFingerprint string
}

// Update is a change to a server: the fields that are set change, and the
// others stay as they are.
type Update struct {
	Name        *string
	Description *string
	Address     *string
	Port        *int
	SSHUser     *string
	SSHKeyID    *string
	ClusterRole *string
	// ExpectedHostKeyFingerprint is the fingerprint that the server's host
	// key must have after a change of its address or its port, or "" to
	// trust the key on first use. It's invalid without such a change.
	ExpectedHostKeyFingerprint string
}

// Target is what a connection to a server needs, as for a run (RUN-01).
type Target struct {
	ID          string
	Name        string
	ClusterRole string
	Connection
	// HostKey is the pinned host key, the only one to accept.
	HostKey HostKey
	// PendingHostKey is the other host key that a connection saw, which
	// waits to be accepted, or nil: a run refuses a server that has one
	// (RUN-02), since its connections would fail.
	PendingHostKey *PendingHostKey
}

// The errors about servers, besides rbac.ErrProjectNotFound, the
// validation errors, and those with the codes CodeProbeFailed and
// CodeHostKeyMismatch.
var (
	// ErrNotFound is a server that doesn't exist in the project.
	ErrNotFound = apperr.New(apperr.NotFound, "server_not_found", "the server doesn't exist")
	// ErrNameTaken is a name that another server of the project has.
	ErrNameTaken = apperr.New(apperr.Conflict, "server_name_taken", "the project has a server with this name").
			WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"})
	// ErrHostAlreadyRegistered is a host key that another server has
	// pinned, in this project or another one, which it doesn't name.
	ErrHostAlreadyRegistered = apperr.New(apperr.Conflict, "host_already_registered",
		"the host is already registered: another server has its host key pinned, and a host can be one server, "+
			"in one project, at most")
	// ErrNoPendingHostKey is an acceptance of the pending host key of a
	// server that has none.
	ErrNoPendingHostKey = apperr.New(apperr.Conflict, "no_pending_host_key",
		"the server has no pending host key to accept")
	// ErrFingerprintMismatch is an acceptance with another fingerprint than
	// the pending host key's.
	ErrFingerprintMismatch = apperr.New(apperr.Validation, "fingerprint_mismatch",
		"the fingerprint isn't the pending host key's").
		WithDetails(apperr.Detail{Location: "body.fingerprint", Message: "isn't the fingerprint of the pending host key"})
	// ErrChanged is an update during which another request saved a change
	// to the server's connection or its pinned host key: while the update
	// probed the server, or one that the update's fields would undo.
	ErrChanged = apperr.New(apperr.Conflict, "server_changed",
		"the server's connection or host key changed during the update: try again")
	// errKeyNotFound is an ssh_key_id that isn't an SSH key of the
	// project: sshkeys.ErrNotFound, about the field.
	errKeyNotFound = sshkeys.ErrNotFound.WithDetails(
		apperr.Detail{Location: "body.ssh_key_id", Message: "isn't an SSH key of the project"})
)

// serverErrors translates the errors of the servers queries.
var serverErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique: map[string]*apperr.Error{
		"servers.project_id, servers.name": ErrNameTaken,
		"servers.host_key":                 ErrHostAlreadyRegistered,
	},
}

// Service stores servers, and connects to them. It's safe for concurrent
// use.
type Service struct {
	db        *store.DB
	rbac      *rbac.Service
	keys      *sshkeys.Service
	audit     *audit.Recorder
	now       func() time.Time
	connector connector

	mu          sync.Mutex
	deleteHooks []DeleteHook
}

// DeleteHook acts on the deletion of the server with the ID of the project
// with the ID, in the deletion's transaction, through q, before the server
// is deleted, such as by revoking its worker (WRK-01). An error rolls the
// deletion back.
type DeleteHook func(ctx context.Context, q *queries.Queries, projectID, serverID string) error

// AddDeleteHook adds h to the hooks that every deletion of a server runs,
// in the order of their addition. The packages of what a server has add
// theirs at startup.
func (s *Service) AddDeleteHook(h DeleteHook) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deleteHooks = append(s.deleteHooks, h)
}

// New returns a Service of the servers in db, which authorizes with roles,
// signs in to the servers with the SSH keys of keys, and records its events
// with recorder.
func New(db *store.DB, roles *rbac.Service, keys *sshkeys.Service, recorder *audit.Recorder) *Service {
	return &Service{
		db:    db,
		rbac:  roles,
		keys:  keys,
		audit: recorder,
		now:   time.Now,
		connector: connector{
			connectTimeout:   ConnectTimeout,
			handshakeTimeout: HandshakeTimeout,
			commandTimeout:   CommandTimeout,
		},
	}
}

// List returns up to limit of the servers of the project with the ID, in
// the order of their IDs, from the one after the ID after, or from the
// first when it's "": those of the cluster role, or all of them when it's
// "". The caller needs servers.read in the project.
func (s *Service) List(ctx context.Context, projectID, clusterRole, after string, limit int) ([]Server, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ServersRead, projectID); err != nil {
		return nil, err
	}
	var role any
	if clusterRole != "" {
		if err := checkClusterRole(clusterRole, "query.cluster_role"); err != nil {
			return nil, err
		}
		role = clusterRole
	}
	rows, err := s.db.Read().ListServers(ctx, queries.ListServersParams{
		ProjectID:   projectID,
		AfterID:     after,
		ClusterRole: role,
		RowLimit:    int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("servers: list the servers of the project %s: %w", projectID, err)
	}
	servers := make([]Server, len(rows))
	for i, row := range rows {
		servers[i] = serverOf(row)
	}
	return servers, nil
}

// Probe connects to the server that c describes, signs in, and runs
// Command, as Create does first, and returns how it went. It saves
// nothing. The caller needs servers.create in the project. A probe that
// fails is a Result whose Error says why, not an error.
func (s *Service) Probe(ctx context.Context, projectID string, c Connection) (Result, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ServersCreate, projectID); err != nil {
		return Result{}, err
	}
	if c.Port == 0 {
		c.Port = DefaultPort
	}
	c, err := normalizeConnection(c)
	if err != nil {
		return Result{}, err
	}
	signer, err := s.signer(ctx, projectID, c.SSHKeyID)
	if err != nil {
		return Result{}, err
	}
	out, err := s.connector.connect(ctx, dial{Connection: c, signer: signer})
	if err != nil {
		return Result{}, err
	}
	return out.Result, nil
}

// Create creates a server in the project with the ID, and returns it. The
// caller needs servers.create in the project. It probes the server first:
// a probe that fails is a CodeProbeFailed error, and a host key without
// the expected fingerprint, when there's one, a CodeHostKeyMismatch error.
// The key that the probe saw is pinned. In one transaction, it stores the
// server, and records server.created and server.host_key_recorded.
//
// A name that another server of the project has is ErrNameTaken, a host
// key that another server has pinned ErrHostAlreadyRegistered, and an SSH
// key that isn't the project's sshkeys.ErrNotFound. A database project's
// servers are database servers alone (P44): another role is a validation
// error.
func (s *Service) Create(ctx context.Context, projectID string, ns NewServer) (Server, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ServersCreate, projectID); err != nil {
		return Server{}, err
	}
	if ns.Port == 0 {
		ns.Port = DefaultPort
	}
	projectType, err := s.projectType(ctx, projectID)
	if err != nil {
		return Server{}, err
	}
	if ns.ClusterRole == "" {
		ns.ClusterRole = defaultClusterRole(projectType)
	}
	c, err := normalizeConnection(ns.Connection)
	err = apperr.JoinValidation(
		checkName(ns.Name),
		projects.CheckDescription(ns.Description),
		err,
		checkClusterRole(ns.ClusterRole, "body.cluster_role"),
		checkRoleOf(projectType, ns.ClusterRole),
		checkFingerprint(ns.ExpectedHostKeyFingerprint),
	)
	if err != nil {
		return Server{}, err
	}
	if err := s.checkNameFree(ctx, projectID, "", ns.Name); err != nil {
		return Server{}, err
	}
	signer, err := s.signer(ctx, projectID, c.SSHKeyID)
	if err != nil {
		return Server{}, err
	}
	out, err := s.connector.connect(ctx, dial{Connection: c, signer: signer, fingerprint: ns.ExpectedHostKeyFingerprint})
	if err != nil {
		return Server{}, err
	}
	if err := probeError(out, ns.ExpectedHostKeyFingerprint); err != nil {
		return Server{}, err
	}

	id := ids.New()
	creator := request.FromContext(ctx).Principal.ID
	now := store.TimeToDB(s.now())
	key := hostKeyOf(out.presented)
	var row queries.Server
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if err := checkKey(ctx, q, projectID, c.SSHKeyID); err != nil {
			return err
		}
		var err error
		row, err = q.CreateServer(ctx, queries.CreateServerParams{
			ID:                 id,
			ProjectID:          projectID,
			Name:               ns.Name,
			Description:        ns.Description,
			Address:            c.Address,
			Port:               int64(c.Port),
			SSHUser:            c.SSHUser,
			SSHKeyID:           c.SSHKeyID,
			ClusterRole:        ns.ClusterRole,
			HostKeyType:        key.Type,
			HostKey:            key.PublicKey,
			HostKeyFingerprint: key.Fingerprint,
			CreatedAt:          now,
			CreatedBy:          creator,
			UpdatedAt:          now,
			UpdatedBy:          creator,
		})
		if err != nil {
			return serverErrors.Translate(err)
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action:     audit.ServerCreated,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details: audit.Details{
				"name":         ns.Name,
				"address":      c.Address,
				"port":         c.Port,
				"ssh_user":     c.SSHUser,
				"ssh_key_id":   c.SSHKeyID,
				"cluster_role": ns.ClusterRole,
			},
		})
		if err != nil {
			return err
		}
		return s.recordPinned(ctx, q, projectID, id, key, ns.ExpectedHostKeyFingerprint, "")
	})
	if err != nil {
		return Server{}, fmt.Errorf("servers: create a server in the project %s: %w", projectID, err)
	}
	return serverOf(row), nil
}

// Get returns the server with the ID of the project with the ID. The
// caller needs servers.read in the project. A server of another project is
// ErrNotFound.
func (s *Service) Get(ctx context.Context, projectID, id string) (Server, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ServersRead, projectID); err != nil {
		return Server{}, err
	}
	row, err := s.db.Read().GetServer(ctx, queries.GetServerParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Server{}, serverErrors.Translate(err)
	}
	return serverOf(row), nil
}

// Update changes the server with the ID of the project with the ID, and
// returns it. The caller needs servers.update in the project.
//
// A change of the address or the port probes the server again, as Create
// does, and pins the key that the probe saw, which clears the pending key.
// Otherwise, a change of the user or the SSH key probes the server with
// the pinned key, to prove that they work. A probe that fails is a
// CodeProbeFailed error, or a CodeHostKeyMismatch one as on Create, and
// changes nothing, but that a changed host key is recorded as the pending
// key. A change of the cluster role doesn't touch the cluster: it applies
// the next time the cluster playbook runs (RUN-04).
//
// An update that changes nothing writes nothing; another records
// server.updated, with the fields that changed, and server.host_key_recorded
// when it pins a key. A change of the connection or of the pinned key that
// another request saves during the probe, or that the update's fields
// would undo, is ErrChanged.
func (s *Service) Update(ctx context.Context, projectID, id string, upd Update) (Server, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ServersUpdate, projectID); err != nil {
		return Server{}, err
	}
	if err := checkUpdate(&upd); err != nil {
		return Server{}, err
	}
	if upd.ClusterRole != nil {
		projectType, err := s.projectType(ctx, projectID)
		if err != nil {
			return Server{}, err
		}
		if err := checkRoleOf(projectType, *upd.ClusterRole); err != nil {
			return Server{}, err
		}
	}
	row, err := s.db.Read().GetServer(ctx, queries.GetServerParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Server{}, serverErrors.Translate(err)
	}
	old := serverOf(row)
	next := applyUpdate(old, upd)
	moved := next.Address != old.Address || next.Port != old.Port
	if upd.ExpectedHostKeyFingerprint != "" && !moved {
		return Server{}, invalid("expected_host_key_fingerprint goes only with a change of the address or the port",
			"body.expected_host_key_fingerprint", "is given without a change of the address or the port")
	}
	if next.Name != old.Name {
		if err := s.checkNameFree(ctx, projectID, id, next.Name); err != nil {
			return Server{}, err
		}
	}

	// pin is the host key to pin, after a probe of a new address or port.
	var pin *HostKey
	probed := moved || next.SSHUser != old.SSHUser || next.SSHKeyID != old.SSHKeyID
	if probed {
		signer, err := s.signer(ctx, projectID, next.SSHKeyID)
		if err != nil {
			return Server{}, err
		}
		d := dial{Connection: next.Connection, signer: signer, fingerprint: upd.ExpectedHostKeyFingerprint}
		if !moved {
			if d.pinned, err = parsePublicKeyLine(old.HostKey.PublicKey); err != nil {
				return Server{}, err
			}
		}
		out, err := s.connector.connect(ctx, d)
		if err != nil {
			return Server{}, err
		}
		if out.rejected && d.pinned != nil {
			if err := s.recordPending(ctx, row, out.presented); err != nil {
				return Server{}, err
			}
		}
		if err := probeError(out, upd.ExpectedHostKeyFingerprint); err != nil {
			return Server{}, err
		}
		if moved {
			key := hostKeyOf(out.presented)
			pin = &key
		}
	}

	updater := request.FromContext(ctx).Principal.ID
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		fresh, err := q.GetServer(ctx, queries.GetServerParams{ProjectID: projectID, ID: id})
		if err != nil {
			return serverErrors.Translate(err)
		}
		cur := serverOf(fresh)
		if cur.Connection != old.Connection || cur.HostKey != old.HostKey {
			// The probe, or the decision not to probe, was about another
			// connection.
			if probed || applyUpdate(cur, upd).Connection != cur.Connection {
				return ErrChanged
			}
		}
		next := applyUpdate(cur, upd)
		fields := changedFields(cur, next)
		if len(fields) == 0 {
			row = fresh
			return nil
		}
		if next.SSHKeyID != cur.SSHKeyID {
			if err := checkKey(ctx, q, projectID, next.SSHKeyID); err != nil {
				return err
			}
		}
		params := queries.UpdateServerParams{
			ProjectID:                 projectID,
			ID:                        id,
			Name:                      next.Name,
			Description:               next.Description,
			Address:                   next.Address,
			Port:                      int64(next.Port),
			SSHUser:                   next.SSHUser,
			SSHKeyID:                  next.SSHKeyID,
			ClusterRole:               next.ClusterRole,
			HostKeyType:               fresh.HostKeyType,
			HostKey:                   fresh.HostKey,
			HostKeyFingerprint:        fresh.HostKeyFingerprint,
			PendingHostKeyType:        fresh.PendingHostKeyType,
			PendingHostKey:            fresh.PendingHostKey,
			PendingHostKeyFingerprint: fresh.PendingHostKeyFingerprint,
			PendingHostKeySeenAt:      fresh.PendingHostKeySeenAt,
			UpdatedAt:                 store.TimeToDB(s.now()),
			UpdatedBy:                 updater,
		}
		if pin != nil {
			params.HostKeyType, params.HostKey, params.HostKeyFingerprint = pin.Type, pin.PublicKey, pin.Fingerprint
			params.PendingHostKeyType, params.PendingHostKey = nil, nil
			params.PendingHostKeyFingerprint, params.PendingHostKeySeenAt = nil, nil
		}
		if row, err = q.UpdateServer(ctx, params); err != nil {
			return serverErrors.Translate(err)
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action:     audit.ServerUpdated,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"fields": fields},
		})
		if err != nil || pin == nil {
			return err
		}
		return s.recordPinned(ctx, q, projectID, id, *pin, upd.ExpectedHostKeyFingerprint, cur.HostKey.Fingerprint)
	})
	if err != nil {
		return Server{}, fmt.Errorf("servers: update the server %s: %w", id, err)
	}
	return serverOf(row), nil
}

// Delete deletes the server with the ID of the project with the ID. The
// caller needs servers.delete in the project. It leaves the cluster alone:
// a node that's in the project's Swarm stays there until a playbook removes
// it. In one transaction, it runs the delete hooks, such as the one that
// revokes the server's worker, deletes the server and records
// server.deleted, with the server's name and address.
func (s *Service) Delete(ctx context.Context, projectID, id string) error {
	if err := s.rbac.CheckProject(ctx, rbac.ServersDelete, projectID); err != nil {
		return err
	}
	s.mu.Lock()
	hooks := slices.Clone(s.deleteHooks)
	s.mu.Unlock()
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if _, err := q.GetServer(ctx, queries.GetServerParams{ProjectID: projectID, ID: id}); err != nil {
			return serverErrors.Translate(err)
		}
		for _, h := range hooks {
			if err := h(ctx, q, projectID, id); err != nil {
				return err
			}
		}
		row, err := q.DeleteServer(ctx, queries.DeleteServerParams{ProjectID: projectID, ID: id})
		if err != nil {
			return serverErrors.Translate(err)
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.ServerDeleted,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"name": row.Name, "address": row.Address},
		})
	})
	if err != nil {
		return fmt.Errorf("servers: delete the server %s: %w", id, err)
	}
	return nil
}

// Ping connects to the server with the ID of the project with the ID, as
// the master always does after the probe: it accepts only the pinned host
// key. It signs in and runs Command, and returns how it went. The caller
// needs servers.read in the project. A ping that fails is a Result whose
// Error says why, not an error. When the server presents another host key,
// the ping records it as the server's pending key.
func (s *Service) Ping(ctx context.Context, projectID, id string) (Result, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ServersRead, projectID); err != nil {
		return Result{}, err
	}
	row, err := s.db.Read().GetServer(ctx, queries.GetServerParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Result{}, serverErrors.Translate(err)
	}
	pinned, err := parsePublicKeyLine(row.HostKey)
	if err != nil {
		return Result{}, err
	}
	server := serverOf(row)
	signer, err := s.signer(ctx, projectID, server.SSHKeyID)
	if err != nil {
		return Result{}, err
	}
	out, err := s.connector.connect(ctx, dial{Connection: server.Connection, signer: signer, pinned: pinned})
	if err != nil {
		return Result{}, err
	}
	if out.rejected {
		if err := s.recordPending(ctx, row, out.presented); err != nil {
			return Result{}, err
		}
	}
	return out.Result, nil
}

// Conn is a connection to a server, signed in, for the commands on the
// project's servers (RUN-07): an SSH client, whose sessions run them.
type Conn struct {
	*ssh.Client
	open *openConn
}

// Close closes the connection, and its sessions.
func (c *Conn) Close() {
	c.open.close()
}

// Connect connects to the target's server, of the project with the ID, as
// the master does after the probe: it accepts only the pinned host key, and
// signs in with the server's SSH key, all within limit, which bounds the
// TCP connection and the SSH handshake together. It's for the commands on
// the project's servers (RUN-07), and checks no permission: the caller has
// checked its own.
//
// A connection that fails returns a ProbeError that says why, as a ping's
// does, not an error; when the server presents another host key, it's
// recorded as the server's pending key, as a ping records it. The error is
// for the context's end, and for what kept the master from trying. The
// connection closes when ctx ends, or with Close.
func (s *Service) Connect(ctx context.Context, projectID string, t Target, limit time.Duration) (*Conn, *ProbeError, error) {
	pinned, err := parsePublicKeyLine(t.HostKey.PublicKey)
	if err != nil {
		return nil, nil, err
	}
	signer, err := s.signer(ctx, projectID, t.SSHKeyID)
	if err != nil {
		return nil, nil, err
	}
	c := s.connector
	c.connectTimeout, c.handshakeTimeout = limit, limit
	open, out, err := c.open(ctx, dial{Connection: t.Connection, signer: signer, pinned: pinned}, time.Now().Add(limit))
	if err != nil {
		return nil, nil, err
	}
	if open != nil {
		return &Conn{Client: open.client, open: open}, nil, nil
	}
	if out.rejected {
		row, err := s.db.Read().GetServer(ctx, queries.GetServerParams{ProjectID: projectID, ID: t.ID})
		if err != nil {
			return nil, nil, serverErrors.Translate(err)
		}
		if err := s.recordPending(ctx, row, out.presented); err != nil {
			return nil, nil, err
		}
	}
	return nil, out.Error, nil
}

// AcceptHostKey pins the pending host key of the server with the ID of the
// project with the ID, whose fingerprint must be the given one, and returns
// the server. The caller needs servers.update in the project. In one
// transaction, it pins the key, clears the pending key, and records
// server.host_key_accepted.
//
// A server without a pending key is ErrNoPendingHostKey, another
// fingerprint ErrFingerprintMismatch, and a key that another server has
// pinned since ErrHostAlreadyRegistered.
func (s *Service) AcceptHostKey(ctx context.Context, projectID, id, fingerprint string) (Server, error) {
	if err := s.rbac.CheckProject(ctx, rbac.ServersUpdate, projectID); err != nil {
		return Server{}, err
	}
	updater := request.FromContext(ctx).Principal.ID
	var row queries.Server
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if row, err = q.GetServer(ctx, queries.GetServerParams{ProjectID: projectID, ID: id}); err != nil {
			return serverErrors.Translate(err)
		}
		pending := serverOf(row).PendingHostKey
		switch {
		case pending == nil:
			return ErrNoPendingHostKey
		case fingerprint != pending.Fingerprint:
			return ErrFingerprintMismatch
		}
		params := paramsOf(row)
		params.HostKeyType, params.HostKey, params.HostKeyFingerprint = pending.Type, pending.PublicKey, pending.Fingerprint
		params.PendingHostKeyType, params.PendingHostKey = nil, nil
		params.PendingHostKeyFingerprint, params.PendingHostKeySeenAt = nil, nil
		params.UpdatedAt, params.UpdatedBy = store.TimeToDB(s.now()), updater
		old := row.HostKeyFingerprint
		if row, err = q.UpdateServer(ctx, params); err != nil {
			return serverErrors.Translate(err)
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.ServerHostKeyAccepted,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details: audit.Details{
				"key_type":        pending.Type,
				"old_fingerprint": old,
				"new_fingerprint": pending.Fingerprint,
			},
		})
	})
	if err != nil {
		return Server{}, fmt.Errorf("servers: accept the host key of the server %s: %w", id, err)
	}
	return serverOf(row), nil
}

// Targets returns the targets of the servers with the IDs of the project
// with the ID, each once, in the order of their names, as for a run's
// inventory and known_hosts (RUN-01). An ID that isn't a server of the
// project is ErrNotFound. It checks no permission: the caller has checked
// its own.
func (s *Service) Targets(ctx context.Context, projectID string, serverIDs []string) ([]Target, error) {
	unique := slices.Compact(slices.Sorted(slices.Values(serverIDs)))
	rows, err := s.db.Read().ListServersByID(ctx, queries.ListServersByIDParams{ProjectID: projectID, IDs: unique})
	if err != nil {
		return nil, fmt.Errorf("servers: list the targets of the project %s: %w", projectID, err)
	}
	if len(rows) != len(unique) {
		return nil, ErrNotFound
	}
	return targetsOf(rows), nil
}

// ProjectTargets returns the targets of every server of the project with
// the ID, in the order of their names, as for a run's inventory (RUN-02),
// with their pending host keys. It checks no permission: the caller has
// checked its own.
func (s *Service) ProjectTargets(ctx context.Context, projectID string) ([]Target, error) {
	rows, err := s.db.Read().ListProjectServers(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("servers: list the targets of the project %s: %w", projectID, err)
	}
	return targetsOf(rows), nil
}

// targetsOf returns the targets of the servers that the rows store.
func targetsOf(rows []queries.Server) []Target {
	targets := make([]Target, len(rows))
	for i, row := range rows {
		server := serverOf(row)
		targets[i] = Target{
			ID:             server.ID,
			Name:           server.Name,
			ClusterRole:    server.ClusterRole,
			Connection:     server.Connection,
			HostKey:        server.HostKey,
			PendingHostKey: server.PendingHostKey,
		}
	}
	return targets
}

// signer returns the project's SSH key with the ID, ready to sign in. A key
// that isn't the project's is sshkeys.ErrNotFound, about body.ssh_key_id.
func (s *Service) signer(ctx context.Context, projectID, keyID string) (ssh.Signer, error) {
	signer, err := s.keys.Signer(ctx, projectID, keyID)
	if errors.Is(err, sshkeys.ErrNotFound) {
		return nil, errKeyNotFound
	}
	return signer, err
}

// checkKey returns the error of signer when the project has no SSH key with
// the ID, through q, in the transaction that saves a server that uses it:
// the key may have been deleted since the probe. The foreign key would only
// say that something is in use.
func checkKey(ctx context.Context, q *queries.Queries, projectID, keyID string) error {
	ok, err := q.ServerSSHKeyExists(ctx, queries.ServerSSHKeyExistsParams{ProjectID: projectID, ID: keyID})
	switch {
	case err != nil:
		return fmt.Errorf("servers: look up the SSH key %s: %w", keyID, err)
	case !ok:
		return errKeyNotFound
	}
	return nil
}

// checkNameFree returns ErrNameTaken when a server of the project other
// than the one with the ID has the name. The database checks it again when
// the server is saved: this check spares a probe.
func (s *Service) checkNameFree(ctx context.Context, projectID, id, name string) error {
	taken, err := s.db.Read().ServerNameTaken(ctx, queries.ServerNameTakenParams{ProjectID: projectID, Name: name, ID: id})
	switch {
	case err != nil:
		return fmt.Errorf("servers: look up the name %q: %w", name, err)
	case taken:
		return ErrNameTaken
	}
	return nil
}

// recordPinned records server.host_key_recorded through q, for the key
// that a probe pinned for the server with the ID: trusted on first use, or
// with the expected fingerprint when it's not "". old is the fingerprint
// of the key that it replaces, or "" for a new server.
func (s *Service) recordPinned(ctx context.Context, q *queries.Queries, projectID, id string, key HostKey, expected, old string) error {
	details := audit.Details{"state": "pinned", "key_type": key.Type, "fingerprint": key.Fingerprint, "trust": "first_use"}
	if expected != "" {
		details["trust"] = "expected_fingerprint"
	}
	if old != "" {
		details["old_fingerprint"] = old
	}
	return s.audit.Record(ctx, q, audit.Event{
		Action:     audit.ServerHostKeyRecorded,
		ProjectID:  projectID,
		TargetType: TargetType,
		TargetID:   id,
		Details:    details,
	})
}

// recordPending stores key, which a connection to the server that row was
// refused, as the server's pending host key, and records
// server.host_key_recorded, in one transaction. It writes nothing when the
// key is the pending key already, whose seen_at stays when the key was
// first seen, or when the server pins another key than row by now.
func (s *Service) recordPending(ctx context.Context, row queries.Server, key ssh.PublicKey) error {
	pending := hostKeyOf(key)
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		fresh, err := q.GetServer(ctx, queries.GetServerParams{ProjectID: row.ProjectID, ID: row.ID})
		if err != nil {
			return serverErrors.Translate(err)
		}
		// The connection refused the key because it isn't row's pinned key,
		// so it's not fresh's either, unless fresh pins another key.
		if fresh.HostKey != row.HostKey || fresh.PendingHostKey != nil && *fresh.PendingHostKey == pending.PublicKey {
			return nil
		}
		params := paramsOf(fresh)
		seenAt := store.TimeToDB(s.now())
		params.PendingHostKeyType, params.PendingHostKey = &pending.Type, &pending.PublicKey
		params.PendingHostKeyFingerprint, params.PendingHostKeySeenAt = &pending.Fingerprint, &seenAt
		if _, err := q.UpdateServer(ctx, params); err != nil {
			return serverErrors.Translate(err)
		}
		return s.audit.Record(ctx, q, audit.Event{
			Action:     audit.ServerHostKeyRecorded,
			ProjectID:  row.ProjectID,
			TargetType: TargetType,
			TargetID:   row.ID,
			Details: audit.Details{
				"state":           "pending",
				"old_fingerprint": fresh.HostKeyFingerprint,
				"new_fingerprint": pending.Fingerprint,
			},
		})
	})
	if err != nil {
		return fmt.Errorf("servers: record the pending host key of the server %s: %w", row.ID, err)
	}
	return nil
}

// probeError returns the error of a probe that failed before a create or an
// update: CodeHostKeyMismatch for a host key without the expected
// fingerprint, when there's one, and otherwise CodeProbeFailed. It returns
// nil for a probe that succeeded.
func probeError(out outcome, expected string) error {
	switch {
	case out.rejected && expected != "":
		return apperr.New(apperr.Validation, CodeHostKeyMismatch,
			"the server presented another host key than the expected one").
			WithDetails(apperr.Detail{
				Location: "body.expected_host_key_fingerprint",
				Message:  fmt.Sprintf("the server presented the %s key %s", out.HostKey.Type, out.HostKey.Fingerprint),
			})
	case out.Error != nil:
		return apperr.New(apperr.Validation, CodeProbeFailed, "the probe of the server failed: "+out.Error.Message).
			WithDetails(
				apperr.Detail{Location: "error.code", Message: out.Error.Code},
				apperr.Detail{Location: "error.message", Message: out.Error.Message},
			)
	}
	return nil
}

// applyUpdate returns server with the fields of upd that are set.
func applyUpdate(server Server, upd Update) Server {
	set := func(field *string, value *string) {
		if value != nil {
			*field = *value
		}
	}
	set(&server.Name, upd.Name)
	set(&server.Description, upd.Description)
	set(&server.Address, upd.Address)
	set(&server.SSHUser, upd.SSHUser)
	set(&server.SSHKeyID, upd.SSHKeyID)
	set(&server.ClusterRole, upd.ClusterRole)
	if upd.Port != nil {
		server.Port = *upd.Port
	}
	return server
}

// changedFields returns the names of the fields of the API that differ
// between old and next, in the order of the API's server object.
func changedFields(old, next Server) []string {
	var fields []string
	for _, f := range []struct {
		name    string
		changed bool
	}{
		{"name", next.Name != old.Name},
		{"description", next.Description != old.Description},
		{"address", next.Address != old.Address},
		{"port", next.Port != old.Port},
		{"ssh_user", next.SSHUser != old.SSHUser},
		{"ssh_key_id", next.SSHKeyID != old.SSHKeyID},
		{"cluster_role", next.ClusterRole != old.ClusterRole},
	} {
		if f.changed {
			fields = append(fields, f.name)
		}
	}
	return fields
}

// paramsOf returns the parameters of UpdateServer that write row as it is.
func paramsOf(row queries.Server) queries.UpdateServerParams {
	return queries.UpdateServerParams{
		ProjectID:                 row.ProjectID,
		ID:                        row.ID,
		Name:                      row.Name,
		Description:               row.Description,
		Address:                   row.Address,
		Port:                      row.Port,
		SSHUser:                   row.SSHUser,
		SSHKeyID:                  row.SSHKeyID,
		ClusterRole:               row.ClusterRole,
		HostKeyType:               row.HostKeyType,
		HostKey:                   row.HostKey,
		HostKeyFingerprint:        row.HostKeyFingerprint,
		PendingHostKeyType:        row.PendingHostKeyType,
		PendingHostKey:            row.PendingHostKey,
		PendingHostKeyFingerprint: row.PendingHostKeyFingerprint,
		PendingHostKeySeenAt:      row.PendingHostKeySeenAt,
		UpdatedAt:                 row.UpdatedAt,
		UpdatedBy:                 row.UpdatedBy,
	}
}

// serverOf returns the server that a row of the servers table stores.
func serverOf(row queries.Server) Server {
	server := Server{
		ID:          row.ID,
		ProjectID:   row.ProjectID,
		Name:        row.Name,
		Description: row.Description,
		Connection: Connection{
			Address:  row.Address,
			Port:     int(row.Port),
			SSHUser:  row.SSHUser,
			SSHKeyID: row.SSHKeyID,
		},
		ClusterRole: row.ClusterRole,
		HostKey:     HostKey{Type: row.HostKeyType, Fingerprint: row.HostKeyFingerprint, PublicKey: row.HostKey},
		CreatedAt:   store.TimeFromDB(row.CreatedAt),
		CreatedBy:   row.CreatedBy,
		UpdatedAt:   store.TimeFromDB(row.UpdatedAt),
		UpdatedBy:   row.UpdatedBy,
	}
	if row.PendingHostKey != nil && row.PendingHostKeyType != nil && row.PendingHostKeyFingerprint != nil &&
		row.PendingHostKeySeenAt != nil {
		server.PendingHostKey = &PendingHostKey{
			HostKey: HostKey{
				Type:        *row.PendingHostKeyType,
				Fingerprint: *row.PendingHostKeyFingerprint,
				PublicKey:   *row.PendingHostKey,
			},
			SeenAt: store.TimeFromDB(*row.PendingHostKeySeenAt),
		}
	}
	return server
}

// The forms of the fields of a server.
var (
	// dnsLabel is a name, and each label of a DNS name.
	dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// userName is a user name, as useradd accepts it by default, but in
	// lower case only.
	userName = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	// sha256Fingerprint is a SHA-256 fingerprint, as ssh-keygen -l prints
	// it: SHA256: and the unpadded base64 of the hash.
	sha256Fingerprint = regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`)
	// number is a label that's a number, decimal or hexadecimal, which
	// can't end a DNS name: a name that ends with one is an IPv4 address
	// with a typo, or one that inet_aton reads, as OpenSSH does, such as
	// 10.0.0.0x1.
	number = regexp.MustCompile(`^([0-9]+|0x[0-9a-f]*)$`)
)

// checkUpdate checks the fields of upd that are set, and normalizes its
// address. The errors are joined.
func checkUpdate(upd *Update) error {
	var errs []error
	if upd.Name != nil {
		errs = append(errs, checkName(*upd.Name))
	}
	if upd.Description != nil {
		errs = append(errs, projects.CheckDescription(*upd.Description))
	}
	if upd.Address != nil {
		address, err := normalizeAddress(*upd.Address)
		errs = append(errs, err)
		upd.Address = &address
	}
	if upd.Port != nil {
		errs = append(errs, checkPort(*upd.Port))
	}
	if upd.SSHUser != nil {
		errs = append(errs, checkUser(*upd.SSHUser))
	}
	if upd.ClusterRole != nil {
		errs = append(errs, checkClusterRole(*upd.ClusterRole, "body.cluster_role"))
	}
	errs = append(errs, checkFingerprint(upd.ExpectedHostKeyFingerprint))
	return apperr.JoinValidation(errs...)
}

// normalizeConnection checks the address, the port and the user of c, and
// returns c with its address normalized. The errors are joined.
func normalizeConnection(c Connection) (Connection, error) {
	address, err := normalizeAddress(c.Address)
	c.Address = address
	return c, apperr.JoinValidation(err, checkPort(c.Port), checkUser(c.SSHUser))
}

// checkName checks a server's name: a DNS label.
func checkName(name string) error {
	if !dnsLabel.MatchString(name) {
		return invalid("the name isn't a DNS label", "body.name",
			"isn't a DNS label: 1 to 63 lowercase letters, digits and hyphens, without a hyphen first or last")
	}
	return nil
}

// normalizeAddress returns an address in its canonical form: an IP address
// as netip formats it, and a DNS name in lower case. The address is one or
// the other, without a scheme or a port. An IPv6 address has no zone,
// which only means something on one host, and a DNS name is ASCII, and
// doesn't end with a label that's a number.
func normalizeAddress(address string) (string, error) {
	const location = "body.address"
	if ip, err := netip.ParseAddr(address); err == nil {
		if ip.Zone() != "" {
			return "", invalid("the address has an IPv6 zone", location, "has an IPv6 zone")
		}
		return ip.String(), nil
	}
	name := lowerASCII(address)
	labels := strings.Split(name, ".")
	ok := len(name) <= MaxAddressLength && !number.MatchString(labels[len(labels)-1])
	for _, label := range labels {
		ok = ok && dnsLabel.MatchString(label)
	}
	if !ok {
		return "", invalid("the address isn't an IP address or a DNS name", location,
			"isn't an IP address or a DNS name of up to "+strconv.Itoa(MaxAddressLength)+
				" characters, without a scheme or a port")
	}
	return name, nil
}

// lowerASCII returns s with its ASCII letters in lower case, and its other
// characters as they are. strings.ToLower would turn some letters that
// aren't ASCII into ASCII ones, such as the Kelvin sign into a k, and so
// pass them as a DNS name.
func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// checkPort checks an SSH port.
func checkPort(port int) error {
	if port < 1 || port > 65535 {
		return invalid("the port isn't a TCP port", "body.port", "isn't between 1 and 65535")
	}
	return nil
}

// checkUser checks the user that the master signs in as.
func checkUser(user string) error {
	if !userName.MatchString(user) {
		return invalid("the SSH user isn't a user name", "body.ssh_user",
			"isn't a user name: a lowercase letter or _, then up to 31 lowercase letters, digits, _ and -")
	}
	return nil
}

// checkClusterRole checks a cluster role, which the location names.
func checkClusterRole(role, location string) error {
	if !slices.Contains(ClusterRoles, role) {
		return invalid("the cluster role isn't manager, worker or database", location,
			"isn't manager, worker or database")
	}
	return nil
}

// projectType returns the type of the project with the ID, which never
// changes, so that it needn't be read in the transaction that relies on it.
func (s *Service) projectType(ctx context.Context, projectID string) (projects.ClusterType, error) {
	row, err := s.db.Read().GetProject(ctx, projectID)
	if err != nil {
		return "", fmt.Errorf("servers: read the type of the project %s: %w", projectID, err)
	}
	return projects.ClusterType(row.ClusterType), nil
}

// defaultClusterRole is the cluster role of a new server that's given none,
// in a project of the type.
func defaultClusterRole(t projects.ClusterType) string {
	if t == projects.Database {
		return ClusterRoleDatabase
	}
	return ClusterRoleWorker
}

// checkRoleOf checks a known cluster role against the project's type: a
// database project holds database servers alone (P44), and any other takes
// every role. An unknown role is checkClusterRole's to refuse.
func checkRoleOf(t projects.ClusterType, role string) error {
	if t != projects.Database || role == ClusterRoleDatabase || !slices.Contains(ClusterRoles, role) {
		return nil
	}
	return invalid("a database project holds database servers alone: the cluster role is database", "body.cluster_role",
		"must be database in a database project")
}

// checkFingerprint checks an expected host key fingerprint, which may be
// "" for none.
func checkFingerprint(fingerprint string) error {
	if fingerprint != "" && !sha256Fingerprint.MatchString(fingerprint) {
		return invalid("the expected host key fingerprint isn't a SHA-256 fingerprint",
			"body.expected_host_key_fingerprint",
			"isn't a SHA-256 fingerprint as ssh-keygen -l prints it: SHA256: and 43 base64 characters")
	}
	return nil
}

// invalid returns a validation error with the message, whose detail is the
// problem with the field at the location.
func invalid(message, location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", message).
		WithDetails(apperr.Detail{Location: location, Message: problem})
}
