// Package registries is the container registries of the projects (DESIGN
// §6.1, §6.4): the credentials with which a project's deploys pull its
// images (DEP-04). A registry's password is sealed with the project's DEK
// for the registry's own row (DESIGN §6.2): it's never stored in the clear,
// and no API operation returns it.
//
// A test signs in to a registry, saved or not, as Docker does, and says how
// it went. Since it sends credentials to a URL that its caller picks, and
// then to the token service that the registry names, its client refuses
// the addresses that a registry never has but the master's own network
// does: loopback, link-local, multicast and unspecified ones, those of
// 0.0.0.0/8, and the clouds' metadata services. It checks the address that
// it connects to, after the DNS lookup, so that a name that resolves
// elsewhere next time can't get past it. Private addresses stay allowed:
// internal registries are normal.
//
// The services that use the credentials get them from Credentials and
// ProjectPasswords, which no API operation exposes: the deploys (DEP-04)
// and the projects' mask sets (RES-04). Their callers have passed their own
// permission checks, so these check none.
package registries

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/egress"
	"github.com/analitika-tech/myLab/internal/master/encryption"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// TargetType is the target type of the audit events about registries.
const TargetType = "registry"

// The table and the column of the sealed passwords.
const (
	table  = "registries"
	column = "password"
)

// The limits of a registry's fields.
const (
	// MaxURLLength is the length of the longest URL, in bytes, as given.
	MaxURLLength = 1024
	// MaxUsernameLength is the length of the longest username, in
	// characters.
	MaxUsernameLength = 256
	// MaxPasswordBytes is the length of the longest password, in bytes.
	MaxPasswordBytes = 4096
)

// Registry is a registry, without its password.
type Registry struct {
	ID        string
	ProjectID string
	// Name is trimmed, 1 to projects.MaxNameLength characters, and unique
	// in the project.
	Name string
	// Description says what the registry is for, or is "".
	Description string
	// URL is the registry's URL, https:// or http://, with its host and
	// its port in lower case, and its path, if any, without a trailing
	// slash.
	URL string
	// Host is the URL's host and port, in lower case, unique in the
	// project, or DockerHub for each of Docker Hub's hosts: what deploys
	// match images' registries with (DEP-04).
	Host string
	// Username is the user that the master signs in to the registry as.
	Username  string
	CreatedAt time.Time
	// CreatedBy is the ID of the user who created the registry.
	CreatedBy string
	// UpdatedAt is when the registry last changed.
	UpdatedAt time.Time
	// UpdatedBy is the ID of the user who last changed it.
	UpdatedBy string
}

// Insecure reports whether the registry's URL is http://, over which its
// credentials go in the clear.
func (r Registry) Insecure() bool {
	return insecureURL(r.URL)
}

// NewRegistry is what Create needs to create a registry.
type NewRegistry struct {
	Name        string
	Description string
	// URL is the registry's URL: host[:port][/path], after https:// or
	// http://, or with no scheme for https://.
	URL      string
	Username string
	// Password is the registry's password, of 1 to MaxPasswordBytes bytes.
	// Create reads it and doesn't keep it: the caller wipes it.
	Password secret.Value
}

// Update is a change to a registry: the fields that are set change, and
// the others stay as they are. A Password whose Reveal is nil keeps the
// stored one.
type Update struct {
	Name        *string
	Description *string
	URL         *string
	Username    *string
	// Password is the new password. Update reads it and doesn't keep it:
	// the caller wipes it.
	Password secret.Value
}

// Credentials are what Test tests: a registry's URL, as NewRegistry has
// it, and the username and the password to sign in with.
type Credentials struct {
	URL      string
	Username string
	// Password is the password. Test reads it and doesn't keep it: the
	// caller wipes it.
	Password secret.Value
}

// Credential is the username and the password with which deploys sign in
// to a registry (DEP-04).
type Credential struct {
	// RegistryID is the ID of the registry whose credential it is.
	RegistryID string
	// Host is the registry's host, as Registry has it.
	Host string
	// URL is the registry's URL, whose scheme says whether it speaks plain
	// HTTP, which a refresh's resolution of a tag needs (K8S-09).
	URL      string
	Username string
	// Password is the registry's password. The caller wipes it.
	Password secret.Value
}

// The errors about registries, besides rbac.ErrProjectNotFound and the
// validation errors.
var (
	// ErrNotFound is a registry that doesn't exist in the project.
	ErrNotFound = apperr.New(apperr.NotFound, "registry_not_found", "the registry doesn't exist")
	// ErrNameTaken is a name that another registry of the project has.
	ErrNameTaken = apperr.New(apperr.Conflict, "registry_name_taken", "the project has a registry with this name").
			WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"})
	// ErrHostTaken is a URL whose host another registry of the project
	// has: a project has one registry, and so one set of credentials, for
	// each host.
	ErrHostTaken = apperr.New(apperr.Conflict, "registry_host_taken", "the project has a registry for this host").
			WithDetails(apperr.Detail{Location: "body.url", Message: "has a host that another registry of the project has"})
	// ErrPasswordRequired is a change of a registry's host, or of its
	// scheme to http://, without a new password: the stored password goes
	// nowhere but where, and how, its registry was meant to be reached.
	ErrPasswordRequired = apperr.New(apperr.Validation, "validation_failed",
		"a change of the registry's host, or of its scheme to http://, needs the password again").
		WithDetails(apperr.Detail{Location: "body.password", Message: "is required when the URL's host, or its scheme to http://, changes"})
)

// registryErrors translates the errors of the registries queries.
var registryErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique: map[string]*apperr.Error{
		"registries.project_id, registries.name": ErrNameTaken,
		"registries.project_id, registries.host": ErrHostTaken,
	},
}

// ChangeHook acts on a change to the registries of the project with the
// ID, once it has committed, such as by dropping the project's mask set,
// which holds their passwords (RES-04). It runs before the call that made
// the change returns, so it must be quick and must not block.
type ChangeHook func(projectID string)

// Service stores registries, and tests them. It's safe for concurrent use.
type Service struct {
	db      *store.DB
	rbac    *rbac.Service
	keyring *encryption.Keyring
	audit   *audit.Recorder
	now     func() time.Time
	checker checker

	mu    sync.Mutex
	hooks []ChangeHook
}

// New returns a Service of the registries in db, which authorizes with
// roles, seals the passwords with the projects' DEKs in keyring, and
// records its events with recorder.
func New(db *store.DB, roles *rbac.Service, keyring *encryption.Keyring, recorder *audit.Recorder) *Service {
	return &Service{
		db:      db,
		rbac:    roles,
		keyring: keyring,
		audit:   recorder,
		now:     time.Now,
		checker: checker{allowed: egress.Allowed, timeout: TestTimeout},
	}
}

// AddChangeHook adds h to the hooks that run after every change to a
// project's registries: a registry created, updated or deleted. They run
// in the order of their addition. The packages that act on the registries
// add theirs at startup.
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

// List returns up to limit of the registries of the project with the ID,
// in the order of their IDs, from the one after the ID after, or from the
// first when it's "". The caller needs registries.read in the project.
func (s *Service) List(ctx context.Context, projectID, after string, limit int) ([]Registry, error) {
	if err := s.rbac.CheckProject(ctx, rbac.RegistriesRead, projectID); err != nil {
		return nil, err
	}
	rows, err := s.db.Read().ListRegistries(ctx, queries.ListRegistriesParams{
		ProjectID: projectID,
		AfterID:   after,
		RowLimit:  int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("registries: list the registries of the project %s: %w", projectID, err)
	}
	registries := make([]Registry, len(rows))
	for i, row := range rows {
		registries[i] = registryOf(row)
	}
	return registries, nil
}

// Create creates a registry in the project with the ID, and returns it.
// The caller needs registries.create in the project. Its password is sealed
// for its row. In one transaction, it stores the registry and records
// registry.created, with its host and whether it's insecure. Once that
// commits, it runs the change hooks.
//
// The fields are checked all at once. A name that another registry of the
// project has is ErrNameTaken, and a host ErrHostTaken.
func (s *Service) Create(ctx context.Context, projectID string, nr NewRegistry) (Registry, error) {
	if err := s.rbac.CheckProject(ctx, rbac.RegistriesCreate, projectID); err != nil {
		return Registry{}, err
	}
	name, nameErr := projects.NormalizeName(nr.Name)
	u, urlErr := parseURL(nr.URL, "body.url")
	password := nr.Password.Reveal()
	err := apperr.JoinValidation(
		nameErr,
		projects.CheckDescription(nr.Description),
		urlErr,
		checkUsername(nr.Username),
		checkPassword(password),
	)
	if err != nil {
		return Registry{}, err
	}

	id := ids.New()
	// The keyring reads the project's DEK outside the transaction.
	sealed, err := s.keyring.Seal(ctx, field(projectID, id), password)
	if err != nil {
		return Registry{}, fmt.Errorf("registries: seal the password: %w", err)
	}
	creator := request.FromContext(ctx).Principal.ID
	now := store.TimeToDB(s.now())
	var row queries.Registry
	err = s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		row, err = q.CreateRegistry(ctx, queries.CreateRegistryParams{
			ID:          id,
			ProjectID:   projectID,
			Name:        name,
			Description: nr.Description,
			Url:         u.url,
			Host:        u.host,
			Username:    nr.Username,
			Password:    sealed,
			CreatedAt:   now,
			CreatedBy:   creator,
			UpdatedAt:   now,
			UpdatedBy:   creator,
		})
		if err != nil {
			return registryErrors.Translate(err)
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action:     audit.RegistryCreated,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"host": u.host, "insecure": u.insecure()},
		})
		if err != nil {
			return err
		}
		return s.changed(ctx, projectID)
	})
	if err != nil {
		return Registry{}, fmt.Errorf("registries: create a registry in the project %s: %w", projectID, err)
	}
	return registryOf(row), nil
}

// Get returns the registry with the ID of the project with the ID. The
// caller needs registries.read in the project. A registry of another
// project is ErrNotFound.
func (s *Service) Get(ctx context.Context, projectID, id string) (Registry, error) {
	if err := s.rbac.CheckProject(ctx, rbac.RegistriesRead, projectID); err != nil {
		return Registry{}, err
	}
	row, err := s.db.Read().GetRegistry(ctx, queries.GetRegistryParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Registry{}, registryErrors.Translate(err)
	}
	return registryOf(row), nil
}

// Update changes the registry with the ID of the project with the ID, and
// returns it. The caller needs registries.update in the project. A new
// password is sealed for the registry's row; without one, the stored one
// stays, unless the URL's host changes, or its scheme to http://, which is
// ErrPasswordRequired. An update that changes nothing writes nothing;
// another records registry.updated, with the fields that changed, a new
// password among them. Once that commits, it runs the change hooks.
//
// The fields are checked all at once. A name that another registry of the
// project has is ErrNameTaken, and a host ErrHostTaken.
func (s *Service) Update(ctx context.Context, projectID, id string, upd Update) (Registry, error) {
	if err := s.rbac.CheckProject(ctx, rbac.RegistriesUpdate, projectID); err != nil {
		return Registry{}, err
	}
	var errs []error
	if upd.Name != nil {
		name, err := projects.NormalizeName(*upd.Name)
		errs = append(errs, err)
		upd.Name = &name
	}
	if upd.Description != nil {
		errs = append(errs, projects.CheckDescription(*upd.Description))
	}
	var u *registryURL
	if upd.URL != nil {
		parsed, err := parseURL(*upd.URL, "body.url")
		errs = append(errs, err)
		u = &parsed
	}
	if upd.Username != nil {
		errs = append(errs, checkUsername(*upd.Username))
	}
	password := upd.Password.Reveal()
	if password != nil {
		errs = append(errs, checkPassword(password))
	}
	if err := apperr.JoinValidation(errs...); err != nil {
		return Registry{}, err
	}
	var sealed []byte
	if password != nil {
		// The keyring reads the project's DEK outside the transaction.
		var err error
		if sealed, err = s.keyring.Seal(ctx, field(projectID, id), password); err != nil {
			return Registry{}, fmt.Errorf("registries: seal the password: %w", err)
		}
	}

	updater := request.FromContext(ctx).Principal.ID
	var row queries.Registry
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		if row, err = q.GetRegistry(ctx, queries.GetRegistryParams{ProjectID: projectID, ID: id}); err != nil {
			return registryErrors.Translate(err)
		}
		params := queries.UpdateRegistryParams{
			ProjectID:   projectID,
			ID:          id,
			Name:        row.Name,
			Description: row.Description,
			Url:         row.Url,
			Host:        row.Host,
			Username:    row.Username,
			Password:    row.Password,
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
		if u != nil && u.url != row.Url {
			if password == nil && (u.host != row.Host || u.insecure() && !insecureURL(row.Url)) {
				return ErrPasswordRequired
			}
			params.Url, params.Host = u.url, u.host
			fields = append(fields, "url")
		}
		if upd.Username != nil && *upd.Username != row.Username {
			params.Username = *upd.Username
			fields = append(fields, "username")
		}
		if password != nil {
			params.Password = sealed
			fields = append(fields, "password")
		}
		if len(fields) == 0 {
			return nil
		}
		if row, err = q.UpdateRegistry(ctx, params); err != nil {
			return registryErrors.Translate(err)
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action:     audit.RegistryUpdated,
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
		return Registry{}, fmt.Errorf("registries: update the registry %s: %w", id, err)
	}
	return registryOf(row), nil
}

// Delete deletes the registry with the ID of the project with the ID, with
// its sealed password. The caller needs registries.delete in the project.
// Nothing stops it: deploys look the credentials up when they start, and
// the services that run keep the credentials that Swarm stored with them.
// In one transaction, it deletes the registry and records
// registry.deleted, with the registry's name and host. Once that commits,
// it runs the change hooks.
func (s *Service) Delete(ctx context.Context, projectID, id string) error {
	if err := s.rbac.CheckProject(ctx, rbac.RegistriesDelete, projectID); err != nil {
		return err
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.DeleteRegistry(ctx, queries.DeleteRegistryParams{ProjectID: projectID, ID: id})
		if err != nil {
			return registryErrors.Translate(err)
		}
		err = s.audit.Record(ctx, q, audit.Event{
			Action:     audit.RegistryDeleted,
			ProjectID:  projectID,
			TargetType: TargetType,
			TargetID:   id,
			Details:    audit.Details{"name": row.Name, "host": row.Host},
		})
		if err != nil {
			return err
		}
		return s.changed(ctx, projectID)
	})
	if err != nil {
		return fmt.Errorf("registries: delete the registry %s: %w", id, err)
	}
	return nil
}

// Test signs in to the registry at c's URL with c's credentials, and
// returns how it went, as a test of a saved registry does. It saves
// nothing. The caller needs registries.create in the project, since the
// test sends credentials where they choose. The fields are checked all at
// once, as Create checks them. It records registry.tested, without a
// target ID, with the registry's host and the result's code.
func (s *Service) Test(ctx context.Context, projectID string, c Credentials) (Result, error) {
	if err := s.rbac.CheckProject(ctx, rbac.RegistriesCreate, projectID); err != nil {
		return Result{}, err
	}
	u, urlErr := parseURL(c.URL, "body.url")
	password := c.Password.Reveal()
	if err := apperr.JoinValidation(urlErr, checkUsername(c.Username), checkPassword(password)); err != nil {
		return Result{}, err
	}
	return s.test(ctx, projectID, "", u, c.Username, password)
}

// TestSaved signs in to the registry with the ID of the project with the
// ID with its saved credentials, and returns how it went. The caller needs
// registries.read in the project. A test that fails is a Result whose Code
// says why, not an error. It records registry.tested, with the registry's
// host and the result's code.
func (s *Service) TestSaved(ctx context.Context, projectID, id string) (Result, error) {
	if err := s.rbac.CheckProject(ctx, rbac.RegistriesRead, projectID); err != nil {
		return Result{}, err
	}
	row, err := s.db.Read().GetRegistry(ctx, queries.GetRegistryParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Result{}, registryErrors.Translate(err)
	}
	u, err := parseURL(row.Url, "url")
	if err != nil {
		return Result{}, fmt.Errorf("registries: read the URL of the registry %s: %w", id, err)
	}
	password, err := s.open(ctx, projectID, id, row.Password)
	if err != nil {
		return Result{}, err
	}
	defer password.Wipe()
	return s.test(ctx, projectID, id, u, row.Username, password.Reveal())
}

// test tests the credentials against the registry at u, and records
// registry.tested about the registry with the ID, or about none when it's
// "": a success when the registry accepted them, and otherwise a failure.
// The error is for the context's end, or a failure to record the event.
func (s *Service) test(ctx context.Context, projectID, id string, u registryURL, username string, password []byte) (Result, error) {
	r, err := s.checker.check(ctx, u, username, password)
	if err != nil {
		return Result{}, err
	}
	outcome := audit.Success
	if !r.OK() {
		outcome = audit.Failed
	}
	err = s.audit.RecordNow(ctx, audit.Event{
		Action:     audit.RegistryTested,
		Outcome:    outcome,
		ProjectID:  projectID,
		TargetType: TargetType,
		TargetID:   id,
		Details:    audit.Details{"host": u.host, "code": r.Code},
	})
	if err != nil {
		return Result{}, fmt.Errorf("registries: record the test of %s: %w", u.host, err)
	}
	return r, nil
}

// Credentials returns the credentials of the registries of the project
// with the ID for the hosts, such as the domains of images' references, by
// the hosts as given, as for a deploy (DEP-04). A host is compared as
// NormalizeHost returns it, so that docker.io and index.docker.io find the
// same registry. A host that no registry of the project has, or that isn't
// a host, has none. The caller wipes the passwords, each of its own. It
// checks no permission: the caller has checked its own.
func (s *Service) Credentials(ctx context.Context, projectID string, hosts []string) (map[string]Credential, error) {
	// The hosts as given, and as registries have them.
	normalized := make(map[string]string, len(hosts))
	for _, h := range hosts {
		if n, ok := NormalizeHost(h); ok {
			normalized[h] = n
		}
	}
	creds := make(map[string]Credential, len(normalized))
	if len(normalized) == 0 {
		return creds, nil
	}
	rows, err := s.db.Read().ListRegistriesByHost(ctx, queries.ListRegistriesByHostParams{
		ProjectID: projectID,
		Hosts:     slices.Sorted(maps.Values(normalized)),
	})
	if err != nil {
		return nil, fmt.Errorf("registries: list the registries of the project %s by host: %w", projectID, err)
	}
	byHost := make(map[string]queries.Registry, len(rows))
	for _, row := range rows {
		byHost[row.Host] = row
	}
	for given, host := range normalized {
		row, ok := byHost[host]
		if !ok {
			continue
		}
		password, err := s.open(ctx, projectID, row.ID, row.Password)
		if err != nil {
			for _, c := range creds {
				c.Password.Wipe()
			}
			return nil, err
		}
		creds[given] = Credential{RegistryID: row.ID, Host: row.Host, URL: row.Url, Username: row.Username, Password: password}
	}
	return creds, nil
}

// ProjectPasswords returns the passwords of every registry of the project
// with the ID, in the order of the registries' IDs, as for the project's
// mask set (RES-04). The caller wipes them. It checks no permission: the
// caller has checked its own.
func (s *Service) ProjectPasswords(ctx context.Context, projectID string) ([]secret.Value, error) {
	rows, err := s.db.Read().ListRegistryPasswords(ctx, projectID)
	if err != nil {
		return nil, fmt.Errorf("registries: list the passwords of the project %s: %w", projectID, err)
	}
	passwords := make([]secret.Value, 0, len(rows))
	for _, row := range rows {
		password, err := s.open(ctx, projectID, row.ID, row.Password)
		if err != nil {
			for _, p := range passwords {
				p.Wipe()
			}
			return nil, err
		}
		passwords = append(passwords, password)
	}
	return passwords, nil
}

// open opens the sealed password of the registry with the ID of the
// project with the ID.
func (s *Service) open(ctx context.Context, projectID, id string, sealed []byte) (secret.Value, error) {
	password, err := s.keyring.Open(ctx, field(projectID, id), sealed)
	if err != nil {
		return secret.Value{}, fmt.Errorf("registries: open the password of the registry %s: %w", id, err)
	}
	return password, nil
}

// field returns the field of the sealed password of the registry with the
// ID of the project with the ID.
func field(projectID, id string) encryption.Field {
	return encryption.Field{Table: table, Column: column, RowID: id, ProjectID: projectID}
}

// checkUsername checks a username: 1 to MaxUsernameLength characters, in
// UTF-8, without control characters, a colon, which basic authentication
// can't send in a username, or whitespace first or last.
func checkUsername(username string) error {
	var problem string
	switch {
	case !utf8.ValidString(username):
		problem = "must be valid UTF-8"
	case username == "":
		problem = "is empty"
	case utf8.RuneCountInString(username) > MaxUsernameLength:
		problem = "is longer than " + strconv.Itoa(MaxUsernameLength) + " characters"
	case strings.ContainsFunc(username, unicode.IsControl):
		problem = "has a control character"
	case strings.Contains(username, ":"):
		problem = "has a colon, which basic authentication can't send in a username"
	case strings.TrimSpace(username) != username:
		problem = "starts or ends with whitespace"
	default:
		return nil
	}
	return invalid("the username is invalid", "body.username", problem)
}

// checkPassword checks a password: 1 to MaxPasswordBytes bytes.
func checkPassword(password []byte) error {
	var problem string
	switch {
	case len(password) == 0:
		problem = "is empty"
	case len(password) > MaxPasswordBytes:
		problem = "is longer than " + strconv.Itoa(MaxPasswordBytes) + " bytes"
	default:
		return nil
	}
	return invalid("the password is invalid", "body.password", problem)
}

// insecureURL reports whether url, as the master stores it, is http://.
func insecureURL(url string) bool {
	return strings.HasPrefix(url, "http://")
}

// registryOf returns the registry that a row of the registries table
// stores.
func registryOf(row queries.Registry) Registry {
	return Registry{
		ID:          row.ID,
		ProjectID:   row.ProjectID,
		Name:        row.Name,
		Description: row.Description,
		URL:         row.Url,
		Host:        row.Host,
		Username:    row.Username,
		CreatedAt:   store.TimeFromDB(row.CreatedAt),
		CreatedBy:   row.CreatedBy,
		UpdatedAt:   store.TimeFromDB(row.UpdatedAt),
		UpdatedBy:   row.UpdatedBy,
	}
}
