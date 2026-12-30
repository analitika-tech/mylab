package oidc

import (
	"bytes"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	goidc "github.com/coreos/go-oidc/v3/oidc"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// DefaultScopes are the scopes of a provider that gives none: what a
// sign-in needs, the subject and the verified email address.
var DefaultScopes = []string{goidc.ScopeOpenID, goidc.ScopeEmail}

// The limits of a provider's fields.
const (
	maxNameLength   = 100
	maxIssuerLength = 1024
	maxClientID     = 255
	maxSecretLength = 4096
	maxScopes       = 20
	maxDomains      = 100
)

var (
	// scopeForm is RFC 6749's scope-token, of at most 128 characters.
	scopeForm = regexp.MustCompile(`^[\x21\x23-\x5B\x5D-\x7E]{1,128}$`)
	// domainForm is a DNS name of at least two labels, in lowercase.
	domainForm = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// invalid returns a validation error about the field at the location.
func invalid(location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", "the OpenID Connect provider is invalid").
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// normalize trims p's fields, lowercases, sorts and deduplicates its
// domains, and checks them all: the error has the problems of each.
func (p *Provider) normalize() error {
	p.Name, p.Issuer, p.ClientID = strings.TrimSpace(p.Name), strings.TrimSpace(p.Issuer), strings.TrimSpace(p.ClientID)
	var errs []error
	switch {
	case p.Name == "" || utf8.RuneCountInString(p.Name) > maxNameLength:
		errs = append(errs, invalid("body.name", fmt.Sprintf("must be 1 to %d characters", maxNameLength)))
	case !utf8.ValidString(p.Name) || strings.ContainsFunc(p.Name, unicode.IsControl):
		errs = append(errs, invalid("body.name", "must be one line of text"))
	}
	if problem := issuerProblem(p.Issuer); problem != "" {
		errs = append(errs, invalid("body.issuer", problem))
	}
	if p.ClientID == "" || len(p.ClientID) > maxClientID || strings.ContainsFunc(p.ClientID, unicode.IsControl) {
		errs = append(errs, invalid("body.client_id", fmt.Sprintf("must be 1 to %d characters, on one line", maxClientID)))
	}
	switch {
	case len(p.Scopes) > maxScopes:
		errs = append(errs, invalid("body.scopes", fmt.Sprintf("has more than %d scopes", maxScopes)))
	case !slices.Contains(p.Scopes, goidc.ScopeOpenID):
		errs = append(errs, invalid("body.scopes", "must have openid"))
	}
	for i, sc := range p.Scopes {
		if !scopeForm.MatchString(sc) || slices.Contains(p.Scopes[:i], sc) {
			errs = append(errs, invalid(fmt.Sprintf("body.scopes[%d]", i), "isn't a scope, or is there twice"))
		}
	}
	if len(p.EnforcedDomains) > maxDomains {
		errs = append(errs, invalid("body.enforced_domains", fmt.Sprintf("has more than %d domains", maxDomains)))
	}
	domains := make([]string, len(p.EnforcedDomains))
	for i, d := range p.EnforcedDomains {
		domains[i] = strings.ToLower(strings.TrimSpace(d))
		if len(domains[i]) > 253 || !domainForm.MatchString(domains[i]) {
			errs = append(errs, invalid(fmt.Sprintf("body.enforced_domains[%d]", i), "isn't an email domain, such as example.com"))
		}
	}
	slices.Sort(domains)
	p.EnforcedDomains = slices.Compact(domains)
	return apperr.JoinValidation(errs...)
}

// issuerProblem returns what's wrong with the issuer's URL, or "".
func issuerProblem(issuer string) string {
	u, err := url.Parse(issuer)
	switch {
	case err != nil || len(issuer) > maxIssuerLength || u.Host == "" || u.Hostname() == "":
		return "isn't an https URL, such as https://id.example.com"
	case u.Scheme != "https" || !strings.HasPrefix(issuer, "https://"):
		return "must be an https URL: the master trusts what the issuer answers"
	case u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(issuer, "#"):
		return "must have no user, query or fragment"
	}
	return ""
}

// checkSecret checks a client secret, without quoting it.
func checkSecret(s secret.Value) error {
	b := s.Reveal()
	if len(b) == 0 || len(b) > maxSecretLength || !utf8.Valid(b) || bytes.ContainsFunc(b, unicode.IsControl) {
		return invalid("body.client_secret", fmt.Sprintf("must be 1 to %d characters, on one line", maxSecretLength))
	}
	return nil
}
