// Package oidc is single sign-on with OpenID Connect (DESIGN §6.3,
// LATER-06): the providers that admins configure, the sign-ins through
// them, and the links between their identities and the users.
//
// A sign-in is the authorization code flow, with PKCE, a state and a nonce.
// Start keeps an attempt, and returns the provider's page to send the
// browser to; the provider sends the browser back to the frontend's
// callback page with a code and the state, which Callback takes. An attempt
// works once, for 10 minutes, at the provider that it was started at, and
// for the browser that started it, which alone holds its attempt token: so
// no one can make a browser finish a sign-in that it didn't start.
//
// An identity, a subject at a provider, signs in the user that it's linked
// to. One without a link is linked, on its first sign-in, to the active
// user who has its verified email address. A sign-in never creates a user:
// an admin invites them first.
//
// Every request to a provider goes over HTTPS, and through the egress guard
// (package egress). The ID tokens are verified by
// github.com/coreos/go-oidc. A client secret is sealed with the platform's
// DEK, and nothing returns, logs or records it.
package oidc

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/egress"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// TargetType is the target type of the audit events about providers.
const TargetType = "oidc_provider"

// MaxProviders is the most providers that the platform can have: the
// sign-in page shows a button for each.
const MaxProviders = 20

// CallbackPath is the path of the frontend's page that providers send the
// browser back to.
const CallbackPath = "/sign-in/oidc/callback"

// The errors about providers.
var (
	// ErrProviderNotFound is a provider that doesn't exist, or, for a
	// sign-in, that's disabled.
	ErrProviderNotFound = apperr.New(apperr.NotFound, "oidc_provider_not_found", "the OpenID Connect provider doesn't exist")
	// ErrNameTaken is a name that another provider has.
	ErrNameTaken = apperr.New(apperr.Conflict, "oidc_provider_name_taken", "a provider with this name already exists").
			WithDetails(apperr.Detail{Location: "body.name", Message: "is taken"})
	// ErrLimitReached is a provider more than the platform can have.
	ErrLimitReached = apperr.New(apperr.Validation, "oidc_provider_limit_reached",
		fmt.Sprintf("the platform has %d providers, the most that it can have", MaxProviders))
)

// providerErrors translates the errors of the providers' queries.
var providerErrors = store.ErrorMap{
	NotFound: ErrProviderNotFound,
	Unique:   map[string]*apperr.Error{"oidc_providers.name": ErrNameTaken},
}

// Provider is an OpenID Connect provider, without its client secret.
type Provider struct {
	ID string
	// Name is what the sign-in page calls it.
	Name string
	// Issuer is the issuer's https URL, exactly as its discovery document
	// gives it.
	Issuer   string
	ClientID string
	// Scopes are what a sign-in asks for: openid, and others.
	Scopes []string
	// EnforcedDomains are the email domains whose users get no sign-in
	// link while the provider is enabled, sorted.
	EnforcedDomains []string
	Enabled         bool
	CreatedAt       time.Time
	CreatedBy       string
	UpdatedAt       time.Time
	UpdatedBy       string
}

// Deps are what a Service uses.
type Deps struct {
	DB      *store.DB
	RBAC    *rbac.Service
	Keyring *encryption.Keyring
	// Sessions creates the sessions.
	Sessions *auth.Service
	Audit    *audit.Recorder
	// FrontendURL is MYLAB_FRONTEND_URL, whose CallbackPath the providers
	// send the browser back to.
	FrontendURL string
	Log         *slog.Logger
}

// Service keeps the providers and the links, and signs users in. It's safe
// for concurrent use.
type Service struct {
	Deps
	users       *users.Service
	client      *http.Client
	redirectURL string
	now         func() time.Time

	// updates serializes the changes of providers: what Update reads before
	// its transaction is still what the transaction changes.
	updates sync.Mutex

	// discovered caches the providers' discovery documents, by issuer.
	discoveredMu sync.Mutex
	discovered   map[string]discovery
}

// New returns a Service.
func New(d Deps) *Service {
	return &Service{
		Deps:        d,
		users:       users.NewService(),
		client:      guardedClient(egress.Allowed, nil, d.Log),
		redirectURL: strings.TrimSuffix(d.FrontendURL, "/") + CallbackPath,
		now:         time.Now,
		discovered:  map[string]discovery{},
	}
}

// RedirectURL returns the URL that an admin registers at a provider as the
// client's redirect URI.
func (s *Service) RedirectURL() string { return s.redirectURL }

// secretField is the field of a provider's client secret, which the
// platform's DEK seals.
func secretField(id string) encryption.Field {
	return encryption.Field{Table: "oidc_providers", Column: "client_secret", RowID: id}
}

// List returns up to limit of the providers, in the order of their IDs, from
// the one after the ID after, or from the first when it's "". The caller
// needs settings.read.
func (s *Service) List(ctx context.Context, after string, limit int) ([]Provider, error) {
	if err := s.RBAC.CheckPlatform(ctx, rbac.SettingsRead); err != nil {
		return nil, err
	}
	rows, err := s.DB.Read().ListOIDCProviders(ctx, queries.ListOIDCProvidersParams{AfterID: after, RowLimit: int64(limit)})
	if err != nil {
		return nil, fmt.Errorf("oidc: list the providers: %w", err)
	}
	list := make([]Provider, len(rows))
	for i, row := range rows {
		if list[i], err = providerOf(row); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// Get returns the provider with the ID. The caller needs settings.read.
func (s *Service) Get(ctx context.Context, id string) (Provider, error) {
	if err := s.RBAC.CheckPlatform(ctx, rbac.SettingsRead); err != nil {
		return Provider{}, err
	}
	row, err := s.DB.Read().GetOIDCProvider(ctx, id)
	if err != nil {
		return Provider{}, providerErrors.Translate(err)
	}
	return providerOf(row)
}

// ListEnabled returns the ID and the name of each enabled provider, by name,
// for the sign-in page. Anyone may see them.
func (s *Service) ListEnabled(ctx context.Context) ([]auth.Provider, error) {
	rows, err := s.DB.Read().ListEnabledOIDCProviders(ctx)
	if err != nil {
		return nil, fmt.Errorf("oidc: list the enabled providers: %w", err)
	}
	list := make([]auth.Provider, len(rows))
	for i, r := range rows {
		list[i] = auth.Provider{ID: r.ID, Name: r.Name}
	}
	return list, nil
}

// NewProvider is a provider to create.
type NewProvider struct {
	Name, Issuer, ClientID string
	// ClientSecret stays the caller's, who wipes it.
	ClientSecret secret.Value
	// Scopes are DefaultScopes when they're nil.
	Scopes          []string
	EnforcedDomains []string
	Enabled         bool
}

// Create creates a provider, and returns it. The caller needs
// settings.manage, which only admins hold, as it's restricted: a provider
// decides who signs in as whom. It checks the fields, all at once, and then
// the issuer's discovery document, whose problems are an
// oidc_discovery_failed about body.issuer. It records
// oidc_provider.created.
func (s *Service) Create(ctx context.Context, np NewProvider) (Provider, error) {
	if err := s.RBAC.CheckPlatform(ctx, rbac.SettingsManage); err != nil {
		return Provider{}, err
	}
	if np.Scopes == nil {
		np.Scopes = slices.Clone(DefaultScopes)
	}
	p := Provider{
		ID: ids.New(), Name: np.Name, Issuer: np.Issuer, ClientID: np.ClientID, Scopes: np.Scopes,
		EnforcedDomains: np.EnforcedDomains, Enabled: np.Enabled,
	}
	if err := apperr.JoinValidation(p.normalize(), checkSecret(np.ClientSecret)); err != nil {
		return Provider{}, err
	}
	if _, err := s.discover(ctx, p.Issuer); err != nil {
		return Provider{}, discoveryFailed(err)
	}
	sealed, err := s.Keyring.Seal(ctx, secretField(p.ID), np.ClientSecret.Reveal())
	if err != nil {
		return Provider{}, fmt.Errorf("oidc: seal a client secret: %w", err)
	}
	by, now := request.FromContext(ctx).Principal.ID, store.TimeToDB(s.now())
	var row queries.OIDCProvider
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.CountOIDCProviders(ctx)
		if err != nil {
			return err
		}
		if n >= MaxProviders {
			return ErrLimitReached
		}
		row, err = q.CreateOIDCProvider(ctx, queries.CreateOIDCProviderParams{
			ID: p.ID, Name: p.Name, Issuer: p.Issuer, ClientID: p.ClientID, ClientSecret: sealed,
			Scopes: jsonOf(p.Scopes), EnforcedDomains: jsonOf(p.EnforcedDomains), Enabled: flag(p.Enabled),
			CreatedAt: now, CreatedBy: by, UpdatedAt: now, UpdatedBy: by,
		})
		if err != nil {
			return providerErrors.Translate(err)
		}
		return s.record(ctx, q, audit.OIDCProviderCreated, row, nil)
	})
	if err != nil {
		return Provider{}, fmt.Errorf("oidc: create a provider: %w", err)
	}
	return providerOf(row)
}

// Update is a change to a provider: the fields that aren't nil change.
type Update struct {
	Name, Issuer, ClientID *string
	// ClientSecret, when it isn't empty, replaces the client secret. It
	// stays the caller's, who wipes it.
	ClientSecret    secret.Value
	Scopes          *[]string
	EnforcedDomains *[]string
	Enabled         *bool
}

// Update changes the provider with the ID, and returns it. The caller needs
// settings.manage.
//
// It runs discovery as Create does when what the sign-ins need changes, or
// the provider becomes enabled, but not to disable the provider, or to
// rename it, which must work while the provider is down.
//
// A new issuer needs the client secret again, so that no one who may change
// a provider can have the master send the stored secret elsewhere. It also
// deletes the provider's links: a subject means someone else at another
// issuer. The sign-ins under way end when the issuer, the client or its
// secret changes. An update that changes nothing writes nothing; another
// records oidc_provider.updated, with the fields that changed.
func (s *Service) Update(ctx context.Context, id string, upd Update) (Provider, error) {
	if err := s.RBAC.CheckPlatform(ctx, rbac.SettingsManage); err != nil {
		return Provider{}, err
	}
	s.updates.Lock()
	defer s.updates.Unlock()
	row, err := s.DB.Read().GetOIDCProvider(ctx, id)
	if err != nil {
		return Provider{}, providerErrors.Translate(err)
	}
	before, err := providerOf(row)
	if err != nil {
		return Provider{}, err
	}
	p := before
	for _, f := range []struct {
		to   *string
		from *string
	}{{&p.Name, upd.Name}, {&p.Issuer, upd.Issuer}, {&p.ClientID, upd.ClientID}} {
		if f.from != nil {
			*f.to = *f.from
		}
	}
	if upd.Scopes != nil {
		p.Scopes = slices.Clone(*upd.Scopes)
	}
	if upd.EnforcedDomains != nil {
		p.EnforcedDomains = slices.Clone(*upd.EnforcedDomains)
	}
	if upd.Enabled != nil {
		p.Enabled = *upd.Enabled
	}
	newSecret := upd.ClientSecret.Reveal() != nil
	var secretErr error
	normErr := p.normalize()
	movedIssuer := p.Issuer != before.Issuer
	if newSecret {
		secretErr = checkSecret(upd.ClientSecret)
	} else if movedIssuer {
		secretErr = invalid("body.client_secret", "is required again when the issuer changes")
	}
	if err := apperr.JoinValidation(normErr, secretErr); err != nil {
		return Provider{}, err
	}

	var fields []string
	for _, f := range []struct {
		name    string
		changed bool
	}{
		{"name", p.Name != before.Name},
		{"issuer", movedIssuer},
		{"client_id", p.ClientID != before.ClientID},
		{"client_secret", newSecret},
		{"scopes", !slices.Equal(p.Scopes, before.Scopes)},
		{"enforced_domains", !slices.Equal(p.EnforcedDomains, before.EnforcedDomains)},
		{"enabled", p.Enabled != before.Enabled},
	} {
		if f.changed {
			fields = append(fields, f.name)
		}
	}
	if len(fields) == 0 {
		return before, nil
	}
	newClient := movedIssuer || newSecret || p.ClientID != before.ClientID
	if movedIssuer || p.Enabled && (newClient || !before.Enabled || slices.Contains(fields, "scopes")) {
		s.forget(p.Issuer)
		if _, err := s.discover(ctx, p.Issuer); err != nil {
			return Provider{}, discoveryFailed(err)
		}
	}
	sealed := row.ClientSecret
	if newSecret {
		if sealed, err = s.Keyring.Seal(ctx, secretField(id), upd.ClientSecret.Reveal()); err != nil {
			return Provider{}, fmt.Errorf("oidc: seal a client secret: %w", err)
		}
	}
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		row, err = q.UpdateOIDCProvider(ctx, queries.UpdateOIDCProviderParams{
			ID: id, Name: p.Name, Issuer: p.Issuer, ClientID: p.ClientID, ClientSecret: sealed,
			Scopes: jsonOf(p.Scopes), EnforcedDomains: jsonOf(p.EnforcedDomains), Enabled: flag(p.Enabled),
			UpdatedAt: store.TimeToDB(s.now()), UpdatedBy: request.FromContext(ctx).Principal.ID,
		})
		if err != nil {
			return providerErrors.Translate(err)
		}
		details := audit.Details{"fields": fields}
		if newClient {
			if err := q.DeleteOIDCAttemptsOf(ctx, id); err != nil {
				return err
			}
		}
		if movedIssuer {
			unlinked, err := q.DeleteOIDCLinksOf(ctx, id)
			if err != nil {
				return err
			}
			for _, l := range unlinked {
				if err := s.recordLink(ctx, q, audit.UserOIDCUnlinked, audit.Actor{}, l, p.Name); err != nil {
					return err
				}
			}
		}
		if reason := endsSessions(before, p); reason != "" {
			n, err := s.Sessions.EndProviderSessions(ctx, q, id, "", reason)
			if err != nil {
				return err
			}
			details["sessions_revoked"] = n
		}
		return s.record(ctx, q, audit.OIDCProviderUpdated, row, details)
	})
	if err != nil {
		return Provider{}, fmt.Errorf("oidc: update the provider %s: %w", id, err)
	}
	return providerOf(row)
}

// endsSessions returns why the provider's change from before to after ends
// the sessions that it started, or "" when they go on.
func endsSessions(before, after Provider) auth.Reason {
	switch {
	case after.Issuer != before.Issuer:
		return auth.ReasonProviderIssuerChanged
	case before.Enabled && !after.Enabled:
		return auth.ReasonProviderDisabled
	}
	return ""
}

// Delete deletes the provider with the ID, with its client secret, its links
// and the sign-ins under way, and ends the sessions that it started. The
// caller needs settings.manage. Its enforced domains get sign-in links again.
// It records user.oidc_unlinked for each link, and oidc_provider.deleted.
func (s *Service) Delete(ctx context.Context, id string) error {
	if err := s.RBAC.CheckPlatform(ctx, rbac.SettingsManage); err != nil {
		return err
	}
	s.updates.Lock()
	defer s.updates.Unlock()
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		unlinked, err := q.DeleteOIDCLinksOf(ctx, id)
		if err != nil {
			return err
		}
		row, err := q.DeleteOIDCProvider(ctx, id)
		if err != nil {
			return providerErrors.Translate(err)
		}
		for _, l := range unlinked {
			if err := s.recordLink(ctx, q, audit.UserOIDCUnlinked, audit.Actor{}, l, row.Name); err != nil {
				return err
			}
		}
		n, err := s.Sessions.EndProviderSessions(ctx, q, id, "", auth.ReasonProviderDeleted)
		if err != nil {
			return err
		}
		return s.record(ctx, q, audit.OIDCProviderDeleted, row, audit.Details{"sessions_revoked": n})
	})
	if err != nil {
		return fmt.Errorf("oidc: delete the provider %s: %w", id, err)
	}
	return nil
}

// record records the action about the provider that row stores, with its
// name, its issuer, whether it's enabled, and the details.
func (s *Service) record(ctx context.Context, q *queries.Queries, action audit.Action, row queries.OIDCProvider, details audit.Details) error {
	if details == nil {
		details = audit.Details{}
	}
	details["name"], details["issuer"], details["enabled"] = row.Name, row.Issuer, row.Enabled == 1
	return s.Audit.Record(ctx, q, audit.Event{Action: action, TargetType: TargetType, TargetID: row.ID, Details: details})
}

// providerOf returns the provider that the row stores.
func providerOf(row queries.OIDCProvider) (Provider, error) {
	p := Provider{
		ID: row.ID, Name: row.Name, Issuer: row.Issuer, ClientID: row.ClientID, Enabled: row.Enabled == 1,
		CreatedAt: store.TimeFromDB(row.CreatedAt), CreatedBy: row.CreatedBy,
		UpdatedAt: store.TimeFromDB(row.UpdatedAt), UpdatedBy: row.UpdatedBy,
	}
	if err := json.Unmarshal([]byte(row.Scopes), &p.Scopes); err != nil {
		return Provider{}, fmt.Errorf("oidc: read the scopes of the provider %s: %w", row.ID, err)
	}
	if err := json.Unmarshal([]byte(row.EnforcedDomains), &p.EnforcedDomains); err != nil {
		return Provider{}, fmt.Errorf("oidc: read the domains of the provider %s: %w", row.ID, err)
	}
	return p, nil
}

// jsonOf returns the list as the store keeps it.
func jsonOf(list []string) string {
	if list == nil {
		list = []string{}
	}
	b, _ := json.Marshal(list) // strings always marshal
	return string(b)
}

func flag(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
