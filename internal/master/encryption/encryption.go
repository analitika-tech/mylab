// Package encryption protects the secrets that the master must use later,
// such as SSH private keys and registry passwords, with field encryption
// (DESIGN §6.2).
//
// A value is sealed with AES-256-GCM under a data-encryption key (DEK): the
// platform DEK, or the DEK of the value's project. The database stores each
// DEK only wrapped, sealed with AES-256-GCM under the key-encryption key
// (KEK), which comes from the configuration and never touches the database.
// Unwrapped DEKs live only in memory, in the Keyring.
//
// A ciphertext is bound to its field: its table, column, row and project.
// Copied to another field, it fails to open, as a wrapped DEK copied to
// another project fails to unwrap. Every failure to open a field is the same
// opaque ErrCannotOpen.
//
// The KEK is named by an ID derived from its hash, never by its value.
// Rotating it means restarting the master with a new KEK, and the old one as
// a previous KEK, then running keys rotate, which re-wraps every DEK under
// the new KEK.
//
// # Byte layouts
//
// A KEK's ID is the first 8 bytes, in lowercase hex, of the SHA-256 of
// "mylab/kek-id/v1", a zero byte, and the KEK's 32 bytes.
//
// The associated data of a wrapping or a ciphertext is a sequence of
// strings, each preceded by its length as a 2-byte big-endian unsigned
// integer.
//
// A wrapped DEK is 61 bytes:
//
//	version (1 byte, 1) | nonce (12) | AES-256-GCM of the DEK (32) | tag (16)
//
// sealed under the KEK with the associated data "mylab/dek/v1", the DEK's
// ID, its scope (platform or project), and its project's ID, empty for the
// platform DEK.
//
// A field's ciphertext is the plaintext's length plus 45 bytes:
//
//	version (1 byte, 1) | DEK ID (16, the UUID's bytes) | nonce (12) | AES-256-GCM of the plaintext | tag (16)
//
// sealed under the DEK with the associated data "mylab/field/v1", the DEK's
// ID, the field's table, column and row ID, and its project's ID, empty for
// a field of the platform.
package encryption

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// KeyLen is the length of KEKs and DEKs in bytes: they're AES-256 keys.
const KeyLen = 32

// The byte layouts.
const (
	// formatVersion is the first byte of wrapped DEKs and ciphertexts.
	formatVersion = 1
	nonceLen      = 12
	tagLen        = 16
	dekIDLen      = 16
	// wrappedLen is the length of a wrapped DEK.
	wrappedLen = 1 + nonceLen + KeyLen + tagLen
	// headerLen is the length of a ciphertext's header, before the
	// sealed plaintext.
	headerLen = 1 + dekIDLen + nonceLen
	// Overhead is how many bytes longer a ciphertext is than its
	// plaintext.
	Overhead = headerLen + tagLen
)

// The labels that start the hashed or associated data, which keep any of
// them from passing for another.
const (
	kekIDLabel = "mylab/kek-id/v1"
	dekLabel   = "mylab/dek/v1"
	fieldLabel = "mylab/field/v1"
)

// The scopes of DEKs.
const (
	scopePlatform = "platform"
	scopeProject  = "project"
)

// ErrCannotOpen is the error of every failure to open a field, whatever
// went wrong: a ciphertext that was changed, or sealed for another field,
// or whose DEK is gone or can't be unwrapped. It says no more, so that it
// reveals nothing about the ciphertext.
var ErrCannotOpen = errors.New("cannot open field")

// Field names the field that a value is sealed for: a column of a row.
type Field struct {
	// Table and Column name the column, such as ssh_keys and private_key.
	Table, Column string
	// RowID is the row's ID.
	RowID string
	// ProjectID is the row's project. It's empty for a row of the
	// platform, whose fields the platform DEK seals.
	ProjectID string
}

// check returns an error when f doesn't name a field.
func (f Field) check() error {
	if f.Table == "" || f.Column == "" || f.RowID == "" {
		return fmt.Errorf("encryption: the field %s.%s of row %q isn't complete", f.Table, f.Column, f.RowID)
	}
	for _, s := range []string{f.Table, f.Column, f.RowID, f.ProjectID} {
		if len(s) > math.MaxUint16 {
			return errors.New("encryption: a field's name or ID is too long")
		}
	}
	return nil
}

// associatedData returns the associated data of a ciphertext of f sealed
// under the DEK dekID.
func (f Field) associatedData(dekID string) []byte {
	return associatedData(fieldLabel, dekID, f.Table, f.Column, f.RowID, f.ProjectID)
}

// associatedData returns the strings, each preceded by its length as a
// 2-byte big-endian unsigned integer. Each must be at most math.MaxUint16
// bytes long.
func associatedData(parts ...string) []byte {
	n := 0
	for _, p := range parts {
		n += 2 + len(p)
	}
	b := make([]byte, 0, n)
	for _, p := range parts {
		b = binary.BigEndian.AppendUint16(b, uint16(len(p))) //nolint:gosec // G115: Field.check and the IDs keep the lengths in range.
		b = append(b, p...)
	}
	return b
}

// KEKID returns the ID of the KEK key: derived from its hash, so that logs
// and the database can name the KEK without revealing it.
func KEKID(key []byte) string {
	b := make([]byte, 0, len(kekIDLabel)+1+len(key))
	b = append(append(append(b, kekIDLabel...), 0), key...)
	sum := sha256.Sum256(b)
	clear(b)
	return hex.EncodeToString(sum[:8])
}

// newAEAD returns AES-256-GCM with the key.
func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != KeyLen {
		return nil, fmt.Errorf("encryption: a key is %d bytes, not %d", len(key), KeyLen)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// kek is a key-encryption key.
type kek struct {
	id   string
	aead cipher.AEAD
}

func newKEK(key []byte) (*kek, error) {
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	return &kek{id: KEKID(key), aead: aead}, nil
}

// wrap returns the DEK key wrapped under k, bound to the DEK's ID, scope and
// project.
func (k *kek) wrap(key []byte, dekID, scope, projectID string) []byte {
	out := make([]byte, 1+nonceLen, wrappedLen)
	out[0] = formatVersion
	_, _ = rand.Read(out[1:]) // crypto/rand.Read never returns an error
	return k.aead.Seal(out, out[1:], key, associatedData(dekLabel, dekID, scope, projectID))
}

var errInvalidWrapping = errors.New("the wrapped DEK is invalid")

// unwrap returns the DEK that wrapped holds, which must have been wrapped
// under k for the DEK's ID, scope and project.
func (k *kek) unwrap(wrapped []byte, dekID, scope, projectID string) ([]byte, error) {
	if len(wrapped) != wrappedLen || wrapped[0] != formatVersion {
		return nil, errInvalidWrapping
	}
	key, err := k.aead.Open(nil, wrapped[1:1+nonceLen], wrapped[1+nonceLen:], associatedData(dekLabel, dekID, scope, projectID))
	if err != nil {
		return nil, errInvalidWrapping
	}
	return key, nil
}

// dek is an unwrapped data-encryption key.
type dek struct {
	id   string
	uuid uuid.UUID
	// projectID is the DEK's project, or "" for the platform DEK.
	projectID string
	aead      cipher.AEAD
}

// MissingKEKsError is the error about DEKs that are wrapped by KEKs that
// aren't loaded.
type MissingKEKsError struct {
	// IDs are the IDs of the missing KEKs, sorted.
	IDs []string
}

// Error names the missing KEKs, and says how to load them.
func (e *MissingKEKsError) Error() string {
	return "DEKs are wrapped by KEKs that aren't loaded: " + strings.Join(e.IDs, ", ") +
		"; give the current KEK in MYLAB_KEK and the old ones in MYLAB_KEK_PREVIOUS_FILES"
}

// Keyring holds the KEKs, and the DEKs that it unwraps from the database.
// It seals and opens fields. It's safe for concurrent use.
type Keyring struct {
	db      *store.DB
	log     *slog.Logger
	current *kek
	// keks are the loaded KEKs by ID: the current one and the previous
	// ones.
	keks map[string]*kek
	now  func() time.Time

	mu sync.Mutex
	// byID holds the unwrapped DEKs by ID, and byProject the same by
	// project, with the platform DEK under "".
	byID      map[string]*dek
	byProject map[string]*dek
}

// New returns a Keyring of the DEKs in db, which current, the current KEK,
// wraps, or previous, the KEKs that it replaced. It fails when a KEK isn't
// KeyLen bytes. It doesn't keep the Values, which the caller may wipe.
//
// Before it seals or opens fields, Init must have created the platform DEK.
func New(db *store.DB, log *slog.Logger, current secret.Value, previous []secret.Value) (*Keyring, error) {
	cur, err := newKEK(current.Reveal())
	if err != nil {
		return nil, fmt.Errorf("the current KEK: %w", err)
	}
	k := &Keyring{
		db:        db,
		log:       log,
		current:   cur,
		keks:      map[string]*kek{cur.id: cur},
		now:       time.Now,
		byID:      map[string]*dek{},
		byProject: map[string]*dek{},
	}
	for i, p := range previous {
		prev, err := newKEK(p.Reveal())
		if err != nil {
			return nil, fmt.Errorf("previous KEK %d: %w", i+1, err)
		}
		if _, ok := k.keks[prev.id]; !ok {
			k.keks[prev.id] = prev
		}
	}
	return k, nil
}

// KEKID returns the ID of the current KEK.
func (k *Keyring) KEKID() string {
	return k.current.id
}

// Init prepares the keyring at startup (DESIGN §4): it creates the platform
// DEK when it's missing, and checks that the loaded KEKs wrap every DEK. It
// logs the IDs of the missing KEKs, which make the readiness check fail,
// but goes on: the fields that the other DEKs seal still open.
func (k *Keyring) Init(ctx context.Context) error {
	created := false
	err := k.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		_, err := q.GetPlatformEncryptionKey(ctx)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		created = true
		return k.create(ctx, q, scopePlatform, "")
	})
	if err != nil {
		return fmt.Errorf("creating the platform DEK: %w", err)
	}
	if created {
		k.log.InfoContext(ctx, "created the platform DEK", "kek_id", k.current.id)
	}

	kekIDs, err := k.db.Read().ListEncryptionKeyKEKs(ctx)
	if err != nil {
		return err
	}
	var missing, previous []string
	for _, id := range kekIDs {
		switch _, loaded := k.keks[id]; {
		case !loaded:
			missing = append(missing, id)
		case id != k.current.id:
			previous = append(previous, id)
		}
	}
	if len(previous) > 0 {
		k.log.WarnContext(ctx, "DEKs are wrapped by previous KEKs; run mylab-master keys rotate to re-wrap them under the current one",
			"previous_kek_ids", previous)
	}
	if len(missing) > 0 {
		k.log.ErrorContext(ctx, "DEKs are wrapped by KEKs that aren't loaded, so the fields they seal can't be opened; "+
			"give the current KEK in MYLAB_KEK and the old ones in MYLAB_KEK_PREVIOUS_FILES",
			"missing_kek_ids", missing, "kek_id", k.current.id)
		return nil
	}
	k.log.InfoContext(ctx, "encryption keys ready", "kek_id", k.current.id, "previous_keks", len(k.keks)-1)
	return nil
}

// Ready is the kek readiness check (DESIGN §4): every DEK is wrapped by a
// loaded KEK. Otherwise its error is a *MissingKEKsError.
func (k *Keyring) Ready(ctx context.Context) error {
	kekIDs, err := k.db.Read().ListEncryptionKeyKEKs(ctx)
	if err != nil {
		return err
	}
	var missing []string
	for _, id := range kekIDs {
		if _, ok := k.keks[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return &MissingKEKsError{IDs: missing}
	}
	return nil
}

// create creates a DEK of the scope with q, wrapped under the current KEK.
func (k *Keyring) create(ctx context.Context, q *queries.Queries, scope, projectID string) error {
	key := make([]byte, KeyLen)
	_, _ = rand.Read(key) // crypto/rand.Read never returns an error
	defer clear(key)
	id := ids.New()
	return q.CreateEncryptionKey(ctx, queries.CreateEncryptionKeyParams{
		ID:         id,
		Scope:      scope,
		ProjectID:  nullString(projectID),
		KekID:      k.current.id,
		WrappedKey: k.current.wrap(key, id, scope, projectID),
		CreatedAt:  store.TimeToDB(k.now()),
	})
}

// EnsureProjectKey makes sure that the project has a DEK, and creates one
// with q, the queries of the caller's write transaction, when it doesn't,
// so that the DEK comes and goes with the caller's changes. Seal sees the
// DEK only once the transaction commits.
func (k *Keyring) EnsureProjectKey(ctx context.Context, q *queries.Queries, projectID string) error {
	if projectID == "" {
		return errors.New("encryption: a project DEK needs a project")
	}
	_, err := q.GetProjectEncryptionKey(ctx, &projectID)
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return k.create(ctx, q, scopeProject, projectID)
}

// DeleteProjectKey deletes the project's DEK, if it has one, with q, the
// queries of the caller's write transaction, and forgets it. The fields that
// it sealed can't be opened anymore.
func (k *Keyring) DeleteProjectKey(ctx context.Context, q *queries.Queries, projectID string) error {
	if projectID == "" {
		return errors.New("encryption: a project DEK needs a project")
	}
	if _, err := q.DeleteProjectEncryptionKey(ctx, &projectID); err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if d, ok := k.byProject[projectID]; ok {
		delete(k.byProject, projectID)
		delete(k.byID, d.id)
	}
	return nil
}

// Seal seals plaintext for the field f, under the DEK of f's project or
// the platform DEK, and returns the ciphertext to store in the field. Two
// seals of the same plaintext differ. It fails when f's project has no
// DEK.
func (k *Keyring) Seal(ctx context.Context, f Field, plaintext []byte) ([]byte, error) {
	if err := f.check(); err != nil {
		return nil, err
	}
	d, err := k.scopeKey(ctx, f.ProjectID)
	if err != nil {
		return nil, err
	}
	out := make([]byte, headerLen, headerLen+len(plaintext)+tagLen)
	out[0] = formatVersion
	copy(out[1:], d.uuid[:])
	nonce := out[1+dekIDLen : headerLen]
	_, _ = rand.Read(nonce) // crypto/rand.Read never returns an error
	return d.aead.Seal(out, nonce, plaintext, f.associatedData(d.id)), nil
}

// Open opens ciphertext, which Seal sealed for the field f, and returns the
// plaintext. Every failure is ErrCannotOpen; the log gets the cause at
// debug level.
func (k *Keyring) Open(ctx context.Context, f Field, ciphertext []byte) (secret.Value, error) {
	v, err := k.open(ctx, f, ciphertext)
	if err != nil {
		k.log.DebugContext(ctx, "can't open a field",
			"table", f.Table, "column", f.Column, "row_id", f.RowID, "project_id", f.ProjectID, "error", err.Error())
		return secret.Value{}, ErrCannotOpen
	}
	return v, nil
}

func (k *Keyring) open(ctx context.Context, f Field, ciphertext []byte) (secret.Value, error) {
	if err := f.check(); err != nil {
		return secret.Value{}, err
	}
	if len(ciphertext) < Overhead || ciphertext[0] != formatVersion {
		return secret.Value{}, errors.New("not a ciphertext of a known format")
	}
	id, err := uuid.FromBytes(ciphertext[1 : 1+dekIDLen])
	if err != nil {
		return secret.Value{}, err
	}
	d, err := k.key(ctx, id.String())
	if err != nil {
		return secret.Value{}, err
	}
	if d.projectID != f.ProjectID {
		return secret.Value{}, fmt.Errorf("the DEK %s isn't the field's project's", d.id)
	}
	plaintext, err := d.aead.Open(nil, ciphertext[1+dekIDLen:headerLen], ciphertext[headerLen:], f.associatedData(d.id))
	if err != nil {
		return secret.Value{}, err
	}
	return secret.New(plaintext), nil
}

// scopeKey returns the DEK of the project, or the platform DEK for "".
func (k *Keyring) scopeKey(ctx context.Context, projectID string) (*dek, error) {
	k.mu.Lock()
	d, ok := k.byProject[projectID]
	k.mu.Unlock()
	if ok {
		return d, nil
	}
	var row queries.EncryptionKey
	var err error
	if projectID == "" {
		row, err = k.db.Read().GetPlatformEncryptionKey(ctx)
	} else {
		row, err = k.db.Read().GetProjectEncryptionKey(ctx, &projectID)
	}
	switch {
	case errors.Is(err, sql.ErrNoRows) && projectID == "":
		return nil, errors.New("encryption: there's no platform DEK")
	case errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("encryption: the project %s has no DEK", projectID)
	case err != nil:
		return nil, err
	}
	return k.add(row)
}

// key returns the DEK with the ID.
func (k *Keyring) key(ctx context.Context, id string) (*dek, error) {
	k.mu.Lock()
	d, ok := k.byID[id]
	k.mu.Unlock()
	if ok {
		return d, nil
	}
	row, err := k.db.Read().GetEncryptionKey(ctx, id)
	if err != nil {
		return nil, err
	}
	return k.add(row)
}

// add unwraps the DEK of row, and adds it to the cache, unless the cache has
// it already.
func (k *Keyring) add(row queries.EncryptionKey) (*dek, error) {
	d, err := k.unwrap(row)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if cached, ok := k.byID[d.id]; ok {
		return cached, nil
	}
	k.byID[d.id] = d
	k.byProject[d.projectID] = d
	return d, nil
}

// unwrap returns the DEK of row, unwrapped with the KEK that wraps it.
func (k *Keyring) unwrap(row queries.EncryptionKey) (*dek, error) {
	kk, ok := k.keks[row.KekID]
	if !ok {
		return nil, fmt.Errorf("the DEK %s is wrapped by the KEK %s, which isn't loaded", row.ID, row.KekID)
	}
	projectID := deref(row.ProjectID)
	key, err := kk.unwrap(row.WrappedKey, row.ID, row.Scope, projectID)
	if err != nil {
		return nil, fmt.Errorf("the DEK %s: %w", row.ID, err)
	}
	defer clear(key)
	u, err := uuid.Parse(row.ID)
	if err != nil {
		return nil, fmt.Errorf("the DEK %s: %w", row.ID, err)
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	return &dek{id: row.ID, uuid: u, projectID: projectID, aead: aead}, nil
}

// Rotation counts what Rotate did.
type Rotation struct {
	// Rewrapped is the number of DEKs that Rotate re-wrapped under the
	// current KEK.
	Rewrapped int
	// Unchanged is the number of DEKs that the current KEK wrapped
	// already.
	Unchanged int
}

// Rotate re-wraps every DEK that the current KEK doesn't wrap under it,
// unwrapping it with the previous KEK that does. It runs in one
// transaction, and changes nothing when it fails, as when a KEK that wraps a
// DEK isn't loaded, which is a *MissingKEKsError. Running it again re-wraps
// nothing.
func (k *Keyring) Rotate(ctx context.Context) (Rotation, error) {
	var r Rotation
	err := k.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		r = Rotation{}
		rows, err := q.ListEncryptionKeys(ctx)
		if err != nil {
			return err
		}
		missing := map[string]bool{}
		for _, row := range rows {
			if _, ok := k.keks[row.KekID]; !ok {
				missing[row.KekID] = true
			}
		}
		if len(missing) > 0 {
			return &MissingKEKsError{IDs: slices.Sorted(maps.Keys(missing))}
		}
		now := store.TimeToDB(k.now())
		for _, row := range rows {
			if row.KekID == k.current.id {
				r.Unchanged++
				continue
			}
			projectID := deref(row.ProjectID)
			key, err := k.keks[row.KekID].unwrap(row.WrappedKey, row.ID, row.Scope, projectID)
			if err != nil {
				return fmt.Errorf("the DEK %s: %w", row.ID, err)
			}
			wrapped := k.current.wrap(key, row.ID, row.Scope, projectID)
			clear(key)
			n, err := q.RewrapEncryptionKey(ctx, queries.RewrapEncryptionKeyParams{
				ID:         row.ID,
				OldKekID:   row.KekID,
				NewKekID:   k.current.id,
				WrappedKey: wrapped,
				RotatedAt:  &now,
			})
			if err != nil {
				return err
			}
			if n != 1 {
				return fmt.Errorf("the DEK %s changed while it was re-wrapped", row.ID)
			}
			r.Rewrapped++
		}
		return nil
	})
	if err != nil {
		return Rotation{}, err
	}
	return r, nil
}

// nullString returns s for a nullable column: "" is NULL.
func nullString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// deref returns *s, or "" for nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
