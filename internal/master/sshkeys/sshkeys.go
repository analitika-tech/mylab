// Package sshkeys is the master's SSH keys (DESIGN §6.1, §7.3): the keys
// with which the master reaches a project's servers. A key is generated, as
// an Ed25519 key, or imported from a PEM block in the OpenSSH, PKCS #1,
// PKCS #8 or SEC 1 format. Its private key is converted to OpenSSH's
// format, which OpenSSH, and so Ansible, always reads, and sealed with the
// project's DEK for the key's own row (DESIGN §6.2): it's never stored in
// the clear, and no API operation returns it. The key material never
// changes: only a key's name and description do.
//
// The services that use the keys get their material from Signer,
// PrivateKey and ProjectPrivateKeys, which no API operation exposes: the
// servers' probes and pings (RES-02), the runs' workspaces (RUN-01) and the
// projects' mask sets (RES-04). Their callers have passed their own
// permission checks, so these check none.
package sshkeys

import (
	"context"
	"fmt"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/encryption"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// TargetType is the target type of the audit events about SSH keys.
const TargetType = "ssh_key"

// The table and the column of the sealed private keys.
const (
	table  = "ssh_keys"
	column = "private_key"
)

// Key is an SSH key, without its private key.
type Key struct {
	ID        string
	ProjectID string
	// Name is trimmed, 1 to projects.MaxNameLength characters, and unique
	// in the project.
	Name string
	// Description says what the key is for, or is "".
	Description string
	// Type is the key's SSH type, one of the Type constants.
	Type string
	// PublicKey is the public key, as one authorized_keys line, whose
	// comment is mylab:<ID>.
	PublicKey string
	// Fingerprint is the SHA-256 fingerprint of the public key, as
	// ssh-keygen -l prints it: SHA256: and the unpadded base64 of the hash.
	Fingerprint string
	CreatedAt   time.Time
	// CreatedBy is the ID of the user who created the key, by generating or
	// importing it.
	CreatedBy string
	// UpdatedAt is when the key's name or description last changed.
	UpdatedAt time.Time
	// UpdatedBy is the ID of the user who last changed them.
	UpdatedBy string
}

// NewKey is what Create needs to create a key: its name, its description,
// and either Generate or a PrivateKey to import.
type NewKey struct {
	Name        string
	Description string
	// Generate asks for a new Ed25519 key.
	Generate bool
	// PrivateKey is the private key to import: a PEM block of a private key
	// in the OpenSSH, PKCS #1, PKCS #8 or SEC 1 format, without a
	// passphrase, of up to MaxPrivateKeyBytes. Create reads it and doesn't
	// keep it: the caller wipes it.
	PrivateKey secret.Value
}

// Update is a change to a key: the fields that are set change, and the
// others stay as they are. The key material never changes.
type Update struct {
	Name        *string
	Description *string
}

// CodeInUse is the code of the error of a key that servers use, which
// can't be deleted: a 409, whose details list the servers, in the order of
// their names, as servers[0].id, servers[0].name, servers[1].id, and so on.
const CodeInUse = "ssh_key_in_use"

// The errors about SSH keys, besides those of their private keys,
// rbac.ErrProjectNotFound, and the one with the code CodeInUse.
var (
	// ErrNotFound is a key that doesn't exist in the project.
	ErrNotFound = apperr.New(apperr.NotFound, "ssh_key_not_found", "the SSH key doesn't exist")
	// ErrNameTaken is a name that another key of the project has.
	ErrNameTaken = apperr.New(apperr.Conflict, "ssh_key_name_taken", "the project has an SSH key with this name").
			WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"})
	// ErrNoSource is a new key that neither generate nor private_key
	// gives.
	ErrNoSource = apperr.New(apperr.Validation, "validation_failed",
		"a new SSH key needs generate: true, or a private_key to import").
		WithDetails(apperr.Detail{Location: "body", Message: "has neither generate: true nor a private_key"})
	// ErrTwoSources is a new key that both generate and private_key give.
	ErrTwoSources = apperr.New(apperr.Validation, "validation_failed",
		"a new SSH key is either generated or imported: send generate: true or a private_key, not both").
		WithDetails(apperr.Detail{Location: "body", Message: "has both generate: true and a private_key"})
	// ErrPrivateKeyTooLong is a private key of more than
	// MaxPrivateKeyBytes.
	ErrPrivateKeyTooLong = apperr.New(apperr.Validation, "validation_failed", "the private key is too long").
				WithDetails(apperr.Detail{
			Location: "body.private_key",
			Message:  fmt.Sprintf("is longer than %d bytes", MaxPrivateKeyBytes),
		})
)

// keyErrors translates the errors of the SSH keys queries.
var keyErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique:   map[string]*apperr.Error{"ssh_keys.project_id, ssh_keys.name": ErrNameTaken},
}

// ChangeHook acts on a change to the SSH keys of the project with the ID,
// once it has committed, such as by dropping the project's mask set, which
// holds their private keys (RES-04). It runs before the call that made the
// change returns, so it must be quick and must not block.
type ChangeHook func(projectID string)

// Service stores SSH keys. It's safe for concurrent use.
type Service struct {
	db      *store.DB
	rbac    *rbac.Service
	keyring *encryption.Keyring
	audit   *audit.Recorder
	now     func() time.Time

	mu    sync.Mutex
	hooks []ChangeHook
}

// New returns a Service of the SSH keys in db, which authorizes with roles,
// seals the private keys with the projects' DEKs in keyring, and records
// its events with recorder.
func New(db *store.DB, roles *rbac.Service, keyring *encryption.Keyring, recorder *audit.Recorder) *Service {
	return &Service{db: db, rbac: roles, keyring: keyring, audit: recorder, now: time.Now}
}

// AddChangeHook adds h to the hooks that run after every change to a
// project's keys: a key created, updated or deleted. They run in the order
// of their addition. The packages that act on the keys add theirs at
// startup.
func (s *Service) AddChangeHook(h ChangeHook) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks = append(s.hooks, h)
}

// changed has the change hooks run with the project's ID once the write
// transaction of ctx commits.
func (s *Service) changed(ctx context.Context, projectID string) error {
	s.mu.Lock()
	hooks := s.hooks
	s.mu.Unlock()
	return store.AfterCommit(ctx, func() {
		for _, h := range hooks {
			h(projectID)
		}
	})
}

// List returns up to limit of the keys of the project with the ID, in the
// order of their IDs, from the one after the ID after, or from the first
// when it's "". The caller needs ssh_keys.read in the project.
func (s *Service) List(ctx context.Context, projectID, after string, limit int) ([]Key, error) {
	if err := s.rbac.CheckProject(ctx, rbac.SSHKeysRead, projectID); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().ListSSHKeys(ctx, queries.ListSSHKeysParams{
		ProjectID: projectID,
		AfterID:   after,
		RowLimit:  int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("sshkeys: list the SSH keys of the project %s: %w", projectID, err)
	}
	keys := make([]Key, len(rows))
	for i, row := range rows {
		keys[i] = keyOf(row)
	}
	return keys, nil
}

// Create creates a key in the project with the ID, and returns it. The
// caller needs ssh_keys.create in the project. A generated key is a new
// Ed25519 key, from crypto/rand; an imported one must be of a type that
// the master accepts: Ed25519, ECDSA on P-256, P-384 or P-521, or RSA of
// at least MinRSABits. Either way, the key's comment, in its public key
// and in its private key, is mylab:<ID>, and its private key is converted
// to OpenSSH's format and sealed for its row. In one transaction, it stores
// the key and records ssh_key.created, with the key's type and fingerprint
// and whether it was generated. Once that commits, it runs the change
// hooks.
//
// Both or neither of Generate and PrivateKey is ErrTwoSources or
// ErrNoSource. A private key of another type is ssh_key_unsupported, one
// that a passphrase protects ErrPassphraseProtected, and one that isn't a
// private key ssh_key_invalid.
func (s *Service) Create(ctx context.Context, projectID string, nk NewKey) (Key, error) {
	if err := s.rbac.CheckProject(ctx, rbac.SSHKeysCreate, projectID); err != nil {
		return Key{}, err
	}
	name, err := projects.NormalizeName(nk.Name)
	if err != nil {
		return Key{}, err
	}
	if err := projects.CheckDescription(nk.Description); err != nil {
		return Key{}, err
	}
	imported := nk.PrivateKey.Reveal()
	switch {
	case nk.Generate && len(imported) > 0:
		return Key{}, ErrTwoSources
	case !nk.Generate && len(imported) == 0:
		return Key{}, ErrNoSource
	case len(imported) > MaxPrivateKeyBytes:
		return Key{}, ErrPrivateKeyTooLong
	}

	id := ids.New()
	comment := "mylab:" + id
	var m material
	if nk.Generate {
		m, err = generateKey(comment)
	} else {
		m, err = importKey(imported, comment)
	}
	if err != nil {
		return Key{}, err
	}
	defer m.privateKey.Wipe()
	// The keyring reads the project's DEK outside the transaction.
	sealed, err := s.keyring.Seal(ctx, field(projectID, id), m.privateKey.Reveal())
	if err != nil {
		return Key{}, fmt.Errorf("sshkeys: seal the private key: %w", err)
	}

	creator := request.FromContext(ctx).Principal.ID
	now := store.TimeToDB(s.now())
	var row queries.SSHKey
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		row, err = q.CreateSSHKey(ctx, queries.CreateSSHKeyParams{
			ID:          id,
			ProjectID:   projectID,
			Name:        name,
			Description: nk.Description,
			KeyType:     m.keyType,
			PublicKey:   m.publicKey,
			Fingerprint: m.fingerprint,
			PrivateKey:  sealed,
			CreatedAt:   now,
			CreatedBy:   creator,
			UpdatedAt:   now,
			UpdatedBy:   creator,
		})
		if err != nil {
			return keyErrors.Translate(err)
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action:     audit.SSHKeyCreated,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"key_type": m.keyType, "fingerprint": m.fingerprint, "generated": nk.Generate},
		})
		if err != nil {
			return err
		}
		return s.changed(ctx, projectID)
	})
	if err != nil {
		return Key{}, fmt.Errorf("sshkeys: create an SSH key in the project %s: %w", projectID, err)
	}
	return keyOf(row), nil
}

// Get returns the key with the ID of the project with the ID. The caller
// needs ssh_keys.read in the project. A key of another project is
// ErrNotFound.
func (s *Service) Get(ctx context.Context, projectID, id string) (Key, error) {
	if err := s.rbac.CheckProject(ctx, rbac.SSHKeysRead, projectID); err != nil {
		return Key{}, err
	}
	row, err := s.db.Read().GetSSHKey(ctx, queries.GetSSHKeyParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Key{}, keyErrors.Translate(err)
	}
	return keyOf(row), nil
}

// Update changes the name and the description of the key with the ID of
// the project with the ID, and returns it. The caller needs
// ssh_keys.update in the project. An update that changes nothing writes
// nothing; another records ssh_key.updated, with the fields that changed.
// Once that commits, it runs the change hooks.
func (s *Service) Update(ctx context.Context, projectID, id string, upd Update) (Key, error) {
	if err := s.rbac.CheckProject(ctx, rbac.SSHKeysUpdate, projectID); err != nil {
		return Key{}, err
	}
	if upd.Name != nil {
		name, err := projects.NormalizeName(*upd.Name)
		if err != nil {
			return Key{}, err
		}
		upd.Name = &name
	}
	if upd.Description != nil {
		if err := projects.CheckDescription(*upd.Description); err != nil {
			return Key{}, err
		}
	}
	updater := request.FromContext(ctx).Principal.ID
	var row queries.SSHKey
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if row, err = q.GetSSHKey(ctx, queries.GetSSHKeyParams{ProjectID: projectID, ID: id}); err != nil {
			return keyErrors.Translate(err)
		}
		params := queries.UpdateSSHKeyParams{
			ProjectID:   projectID,
			ID:          id,
			Name:        row.Name,
			Description: row.Description,
			UpdatedAt:   store.TimeToDB(s.now()),
			UpdatedBy:   updater,
		}
		var fields []string
		if upd.Name != nil && *upd.Name != row.Name {
			params.Name = *upd.Name
			fields = append(fields, "name")
		}
		if upd.Description != nil && *upd.Description != row.Description {
			params.Description = *upd.Description
			fields = append(fields, "description")
		}
		if len(fields) == 0 {
			return nil
		}
		if row, err = q.UpdateSSHKey(ctx, params); err != nil {
			return keyErrors.Translate(err)
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action:     audit.SSHKeyUpdated,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"fields": fields},
		})
		if err != nil {
			return err
		}
		return s.changed(ctx, projectID)
	})
	if err != nil {
		return Key{}, fmt.Errorf("sshkeys: update the SSH key %s: %w", id, err)
	}
	return keyOf(row), nil
}

// Delete deletes the key with the ID of the project with the ID, with its
// sealed private key. The caller needs ssh_keys.delete in the project. In
// one transaction, it deletes the key and records ssh_key.deleted, with the
// key's name and fingerprint. Once that commits, it runs the change hooks.
// A key that servers use is a CodeInUse error, whose details list them.
func (s *Service) Delete(ctx context.Context, projectID, id string) error {
	if err := s.rbac.CheckProject(ctx, rbac.SSHKeysDelete, projectID); err != nil {
		return err
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		servers, err := q.ListSSHKeyServers(ctx, queries.ListSSHKeyServersParams{ProjectID: projectID, SSHKeyID: id})
		if err != nil {
			return fmt.Errorf("list the servers that use the SSH key: %w", err)
		}
		if len(servers) > 0 {
			return keyInUse(servers)
		}
		row, err := q.DeleteSSHKey(ctx, queries.DeleteSSHKeyParams{ProjectID: projectID, ID: id})
		if err != nil {
			return keyErrors.Translate(err)
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action:     audit.SSHKeyDeleted,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"name": row.Name, "fingerprint": row.Fingerprint},
		})
		if err != nil {
			return err
		}
		return s.changed(ctx, projectID)
	})
	if err != nil {
		return fmt.Errorf("sshkeys: delete the SSH key %s: %w", id, err)
	}
	return nil
}

// keyInUse returns the CodeInUse error of a key that the servers use.
func keyInUse(servers []queries.ListSSHKeyServersRow) error {
	noun := "servers"
	if len(servers) == 1 {
		noun = "server"
	}
	details := make([]apperr.Detail, 0, 2*len(servers))
	for i, server := range servers {
		details = append(details,
			apperr.Detail{Location: fmt.Sprintf("servers[%d].id", i), Message: server.ID},
			apperr.Detail{Location: fmt.Sprintf("servers[%d].name", i), Message: server.Name},
		)
	}
	return apperr.New(apperr.Conflict, CodeInUse, fmt.Sprintf(
		"the SSH key is used by %d %s, which the details list: give them another SSH key, or delete them, first",
		len(servers), noun)).WithDetails(details...)
}

// Signer returns the key with the ID of the project with the ID, ready for
// SSH authentication, as for a server's probe or ping (RES-02). A key of
// another project is ErrNotFound. It checks no permission: the caller has
// checked its own.
func (s *Service) Signer(ctx context.Context, projectID, id string) (ssh.Signer, error) {
	pk, err := s.PrivateKey(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	defer pk.Wipe()
	signer, err := ssh.ParsePrivateKey(pk.Reveal())
	if err != nil {
		return nil, fmt.Errorf("sshkeys: read the private key of the SSH key %s: %w", id, err)
	}
	return signer, nil
}

// PrivateKey returns the private key of the key with the ID of the project
// with the ID, in OpenSSH's format, as PEM, as for a run's workspace
// (RUN-01). The caller wipes it. A key of another project is ErrNotFound.
// It checks no permission: the caller has checked its own.
func (s *Service) PrivateKey(ctx context.Context, projectID, id string) (secret.Value, error) {
	row, err := s.db.Read().GetSSHKey(ctx, queries.GetSSHKeyParams{ProjectID: projectID, ID: id})
	if err != nil {
		return secret.Value{}, keyErrors.Translate(err)
	}
	return s.open(ctx, projectID, row.ID, row.PrivateKey)
}

// ProjectPrivateKeys returns the private keys of every key of the project
// with the ID, in the order of the keys' IDs, as PrivateKey does, as for
// the project's mask set (RES-04). The caller wipes them. It checks no
// permission: the caller has checked its own.
func (s *Service) ProjectPrivateKeys(ctx context.Context, projectID string) ([]secret.Value, error) {
	rows, err := s.db.Read().ListSSHKeyPrivateKeys(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("sshkeys: list the private keys of the project %s: %w", projectID, err)
	}
	keys := make([]secret.Value, 0, len(rows))
	for _, row := range rows {
		pk, err := s.open(ctx, projectID, row.ID, row.PrivateKey)
		if err != nil {
			for _, k := range keys {
				k.Wipe()
			}
			return nil, err
		}
		keys = append(keys, pk)
	}
	return keys, nil
}

// open opens the sealed private key of the key with the ID of the project
// with the ID.
func (s *Service) open(ctx context.Context, projectID, id string, sealed []byte) (secret.Value, error) {
	pk, err := s.keyring.Open(ctx, field(projectID, id), sealed)
	if err != nil {
		return secret.Value{}, fmt.Errorf("sshkeys: open the private key of the SSH key %s: %w", id, err)
	}
	return pk, nil
}

// field returns the field of the sealed private key of the key with the ID
// of the project with the ID.
func field(projectID, id string) encryption.Field {
	return encryption.Field{Table: table, Column: column, RowID: id, ProjectID: projectID}
}

// keyOf returns the key that a row of the ssh_keys table stores.
func keyOf(row queries.SSHKey) Key {
	return Key{
		ID:          row.ID,
		ProjectID:   row.ProjectID,
		Name:        row.Name,
		Description: row.Description,
		Type:        row.KeyType,
		PublicKey:   row.PublicKey,
		Fingerprint: row.Fingerprint,
		CreatedAt:   store.TimeFromDB(row.CreatedAt),
		CreatedBy:   row.CreatedBy,
		UpdatedAt:   store.TimeFromDB(row.UpdatedAt),
		UpdatedBy:   row.UpdatedBy,
	}
}
