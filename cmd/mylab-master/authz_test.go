package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/alerts"
	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/audit"
	"github.com/analitika-tech/mylab/internal/master/auditlog"
	"github.com/analitika-tech/mylab/internal/master/auth"
	"github.com/analitika-tech/mylab/internal/master/builtins"
	"github.com/analitika-tech/mylab/internal/master/cijobs"
	"github.com/analitika-tech/mylab/internal/master/cijobs/cijobsapi"
	"github.com/analitika-tech/mylab/internal/master/clibin"
	"github.com/analitika-tech/mylab/internal/master/clibin/clibintest"
	"github.com/analitika-tech/mylab/internal/master/companydocs"
	"github.com/analitika-tech/mylab/internal/master/containers"
	"github.com/analitika-tech/mylab/internal/master/containersessions"
	"github.com/analitika-tech/mylab/internal/master/containersessions/containersessionsapi"
	"github.com/analitika-tech/mylab/internal/master/deployments"
	"github.com/analitika-tech/mylab/internal/master/deployments/deploymentsapi"
	"github.com/analitika-tech/mylab/internal/master/encryption"
	"github.com/analitika-tech/mylab/internal/master/events"
	"github.com/analitika-tech/mylab/internal/master/forge"
	"github.com/analitika-tech/mylab/internal/master/gateway"
	"github.com/analitika-tech/mylab/internal/master/gitops"
	"github.com/analitika-tech/mylab/internal/master/gitops/gitfetch"
	"github.com/analitika-tech/mylab/internal/master/idempotency"
	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/inventory"
	"github.com/analitika-tech/mylab/internal/master/invites"
	"github.com/analitika-tech/mylab/internal/master/jobs"
	"github.com/analitika-tech/mylab/internal/master/mail"
	"github.com/analitika-tech/mylab/internal/master/mail/mailtest"
	"github.com/analitika-tech/mylab/internal/master/members"
	"github.com/analitika-tech/mylab/internal/master/monitoring"
	"github.com/analitika-tech/mylab/internal/master/namespaces"
	"github.com/analitika-tech/mylab/internal/master/namespaces/namespacesapi"
	"github.com/analitika-tech/mylab/internal/master/notes"
	"github.com/analitika-tech/mylab/internal/master/oidc"
	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/pats"
	"github.com/analitika-tech/mylab/internal/master/platformplaybooks"
	"github.com/analitika-tech/mylab/internal/master/platformvariables"
	"github.com/analitika-tech/mylab/internal/master/playbookruns"
	"github.com/analitika-tech/mylab/internal/master/playbookruns/playbookrunsapi"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/resources"
	resplan "github.com/analitika-tech/mylab/internal/master/resources/plan"
	"github.com/analitika-tech/mylab/internal/master/resources/resourcesapi"
	"github.com/analitika-tech/mylab/internal/master/runner"
	"github.com/analitika-tech/mylab/internal/master/serverexecs"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/internal/master/servers/sshtest"
	"github.com/analitika-tech/mylab/internal/master/servicelogs"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/stacks"
	"github.com/analitika-tech/mylab/internal/master/stacks/plan"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/master/streams"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/token"
	"github.com/analitika-tech/mylab/internal/master/useradmin"
	"github.com/analitika-tech/mylab/internal/master/users"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/master/webhooks"
	"github.com/analitika-tech/mylab/internal/master/workerbin"
	"github.com/analitika-tech/mylab/internal/master/workerbin/workerbintest"
	"github.com/analitika-tech/mylab/internal/master/workers"
	"github.com/analitika-tech/mylab/internal/master/workers/workersapi"
	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
	sitedocs "github.com/analitika-tech/mylab/internal/platform/docs"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/internal/platform/totp"
	"github.com/analitika-tech/mylab/protocol"
)

// The authorization matrix (DESIGN §12) calls every operation of the API as
// every kind of principal, and checks each outcome against the operation's
// x-permission: no operation is unguarded, and none guards with a
// permission other than the one it declares. Each operation needs a
// fixture in authzFixtures, which builds a valid request for it; an
// operation without one fails the test, as does a fixture of an operation
// that doesn't exist.
//
// The expected outcomes are derived from x-permission and the principals'
// roles, as the roles define them, and never written by hand:
//
//   - a disabled user gets a 401 everywhere, as a revoked session does, and
//     so do a revoked worker (worker_revoked) and an expired join token
//     (join_token_invalid);
//   - a public operation admits everyone else;
//   - an anonymous caller gets a 401 from every other operation;
//   - worker admits workers, of either project, and join_token join
//     tokens, and both refuse every other principal with a 403 forbidden;
//   - authenticated admits users, and so does
//     join_token_or_authenticated, which admits join tokens too; workers
//     and join tokens get a 403 forbidden from every operation of a
//     permission of the catalog;
//   - a platform permission admits the users who hold it, and the others
//     get a 403 permission_denied that names it;
//   - a project permission is a 404 project_not_found for the users who
//     don't see the project, and otherwise admits those who hold it there,
//     while the others get the 403.
//
// Besides the principals of the world, the holder of an operation's
// permission, whose only role holds that permission alone, calls it too.
//
// So do personal access tokens (LATER-01), which work per project and hold
// project permissions alone, as tokenCallers makes them for each
// operation: admins' that allow the operation's permission, with those
// that its service checks too, or another one, or the permission in the
// other project of the call only, which is a 404 in the call's home; and
// A's viewer's, whose role limits what the token allows. A session-only
// operation gets a 403 session_required from every token, one of a
// platform permission a 403, and the others what the token's limits allow
// of what its user may do. Expired and revoked tokens are a 401
// everywhere.
//
// An admitted call must succeed: a 2xx, or the status that its fixture
// declares, such as the 409 of setup, which is closed. Each operation under
// api.ProjectPath is called in project A and in project B, so that A's
// members get 404s from all of B's routes, and with a resource of B in
// place of A's, which is a 404 for everyone whom A's route admits. Each
// call records authz.denied exactly when it's refused a sensitive
// permission.
//
// Both projects have SSH keys from the start, and no response of any
// operation holds a private key: none says PRIVATE KEY, as every PEM
// block of one does. The servers of the matrix sign in with those keys,
// on SSH servers of package sshtest. No response holds a registry's
// password either: each registry of the matrix, and each request with a
// registry's credentials, has matrixRegistryPassword. Each principal tests
// registries 5 times at most, under the limit that the two operations
// share. Nor does a response hold a secret variable's value: each variable
// of the matrix is secret, with matrixVariableValue. No call asks for
// include_values, which needs variables.read_values besides the
// variables.read of its operation.

// matrixPassword is the password of every user of the matrix.
const matrixPassword = "the matrix password"

// matrixRegistryPassword is the password of every registry of the matrix,
// and of every request with a registry's credentials.
const matrixRegistryPassword = "the matrix registry password"

// matrixPlaybook is the content of every playbook of the matrix, and of
// every request with a playbook: a valid one, which references the secret
// variable MATRIX_PLAYBOOK, which A and B have, so that their runs resolve
// it.
const matrixPlaybook = "- hosts: servers\n  tasks:\n    - ansible.builtin.debug:\n" +
	"        msg: \"{{ mylab_vars.MATRIX_PLAYBOOK }}\"\n"

// matrixPlatformPlaybook is the content of every platform playbook of the
// matrix, and of every request with one: it runs on the master, as no
// project's playbook may.
const matrixPlatformPlaybook = "- hosts: localhost\n  tasks:\n    - ansible.builtin.ping:\n"

// matrixVariableValue is the value of every variable of the matrix, each
// of which is secret, and of every request that creates one.
const matrixVariableValue = "the matrix variable value"

// authzFixtures are the fixtures of the matrix, by "METHOD path", as the
// OpenAPI document shows them. CONTRIBUTING.md says how to add one.
var authzFixtures = map[string]fixture{
	// The API itself.
	"GET /api/v1/ping":         {},
	"GET /api/v1/openapi.json": {},

	// Setup, which is closed: the master has an admin.
	"GET /api/v1/setup": {},
	"POST /api/v1/setup/admin": {
		status: http.StatusConflict, code: "setup_closed",
		build: func(c *authzCall) authzRequest {
			return authzRequest{body: map[string]any{
				"setup_token":  "mlb_" + strings.Repeat("a", 52),
				"email":        c.email(),
				"display_name": "Second Admin",
				"password":     matrixPassword,
			}}
		},
	},

	// Signing in and out.
	"POST /api/v1/auth/password": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"email": c.m.bystander.Email, "password": matrixPassword}}
	}},
	"POST /api/v1/auth/sign-in-links": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"email": c.email()}}
	}},
	"POST /api/v1/auth/sign-in-links/redeem": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"token": c.link()}}
	}},
	"POST /api/v1/auth/device-logins": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"client_name": "labctl on matrix"}}
	}},
	"POST /api/v1/auth/device-logins/redeem": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"device_code": c.approvedDeviceLogin()}}
	}},
	"POST /api/v1/auth/device-logins/preview": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"user_code": c.deviceLogin().UserCode}}
	}},
	"POST /api/v1/auth/device-logins/approve": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"user_code": c.deviceLogin().UserCode}}
	}},
	"POST /api/v1/auth/device-logins/deny": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"user_code": c.deviceLogin().UserCode}}
	}},
	"POST /api/v1/auth/sign-out": {},

	// The caller's account.
	"GET /api/v1/me": {},
	"PATCH /api/v1/me": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"display_name": "Renamed"}}
	}},
	"PUT /api/v1/me/password": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{
			"current_password": matrixPassword,
			"new_password":     "a new matrix password",
		}}
	}},
	"GET /api/v1/me/permissions": {},
	"GET /api/v1/me/sessions":    {},
	"DELETE /api/v1/me/sessions/{session_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"session_id": c.session()}}
	}},
	"GET /api/v1/permissions": {},
	// MFA (LATER-05). The caller never turns MFA on: a confirmation finds no
	// pending enrollment, and the others no MFA.
	"POST /api/v1/auth/mfa": {build: func(c *authzCall) authzRequest {
		tok, code := c.mfaChallenge()
		return authzRequest{body: map[string]any{"challenge_token": tok, "code": code}}
	}},
	// Single sign-on (LATER-06). No provider answers the matrix, so an
	// admitted sign-in is refused by its service.
	"GET /api/v1/auth/oidc/providers": {},
	"POST /api/v1/auth/oidc/{provider_id}/start": {build: func(*authzCall) authzRequest {
		return authzRequest{params: map[string]string{"provider_id": ids.New()}}
	}, status: http.StatusNotFound, code: "oidc_provider_not_found"},
	"POST /api/v1/auth/oidc/{provider_id}/callback": {build: func(c *authzCall) authzRequest {
		return authzRequest{
			params: map[string]string{"provider_id": c.oidcProvider()},
			body:   map[string]any{"code": "code", "state": "state", "attempt_token": "token"},
		}
	}, status: http.StatusUnauthorized, code: "invalid_or_expired_oidc_attempt"},
	"GET /api/v1/settings/oidc-providers": {},
	"POST /api/v1/settings/oidc-providers": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{
			"name": fmt.Sprintf("matrix-new-%d", c.m.next()), "issuer": "https://127.0.0.1", "client_id": "mylab",
			"client_secret": "matrix client secret",
		}}
	}, status: http.StatusUnprocessableEntity, code: "oidc_discovery_failed"},
	"GET /api/v1/settings/oidc-providers/{provider_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"provider_id": c.oidcProvider()}}
	}},
	"PATCH /api/v1/settings/oidc-providers/{provider_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{
			params: map[string]string{"provider_id": c.oidcProvider()},
			body:   map[string]any{"enabled": false},
		}
	}},
	"DELETE /api/v1/settings/oidc-providers/{provider_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"provider_id": c.oidcProvider()}}
	}},
	"POST /api/v1/me/mfa/totp": {},
	"POST /api/v1/me/mfa/totp/confirm": {build: func(c *authzCall) authzRequest {
		c.dropEnrollment()
		return authzRequest{body: map[string]any{"code": "000000"}}
	}, status: http.StatusConflict, code: "mfa_enrollment_not_started"},
	"DELETE /api/v1/me/mfa/totp": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"code": "000000"}}
	}, status: http.StatusConflict, code: "mfa_not_enabled"},
	"POST /api/v1/me/mfa/recovery-codes": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"code": "000000"}}
	}, status: http.StatusConflict, code: "mfa_not_enabled"},
	// The caller's personal access tokens (LATER-01), session only.
	"GET /api/v1/me/tokens": {},
	"POST /api/v1/me/tokens": {build: func(c *authzCall) authzRequest {
		perm, project := c.heldPermission()
		return authzRequest{body: map[string]any{
			"name":        fmt.Sprintf("matrix-%d", c.m.next()),
			"permissions": []string{perm},
			"project_ids": []string{project},
			"expires_at":  time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339),
		}}
	}},
	"GET /api/v1/me/tokens/{token_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"token_id": c.ownToken()}}
	}},
	"DELETE /api/v1/me/tokens/{token_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"token_id": c.ownToken()}}
	}},

	// Roles.
	"GET /api/v1/roles": {},
	"POST /api/v1/roles": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{
			"name":        c.roleName(),
			"scope":       string(rbac.ScopeProject),
			"permissions": []string{string(rbac.ProjectRead)},
		}}
	}},
	"GET /api/v1/roles/{role_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"role_id": c.m.roleIDs[rbac.ViewerRole]}}
	}},
	"PUT /api/v1/roles/{role_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{
			params: map[string]string{"role_id": c.role()},
			body: map[string]any{
				"name":        c.roleName(),
				"permissions": []string{string(rbac.ProjectRead), string(rbac.MembersRead)},
			},
		}
	}},
	"DELETE /api/v1/roles/{role_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"role_id": c.role()}}
	}},

	// Projects.
	"GET /api/v1/projects": {},
	"POST /api/v1/projects": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"name": "Matrix"}}
	}},
	"GET /api/v1/projects/{project_id}": {},
	"PATCH /api/v1/projects/{project_id}": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"description": "Changed by the authorization matrix."}}
	}},
	"DELETE /api/v1/projects/{project_id}": {build: func(c *authzCall) authzRequest {
		id, name := c.clone()
		return authzRequest{params: map[string]string{"project_id": id}, query: url.Values{"confirm": {name}}}
	}},

	// Members. Under the escalation rule (DESIGN §7.3), granting a role or
	// revoking it takes every permission that it holds: the roles that
	// these fixtures grant and revoke hold members.manage alone, which
	// every caller whom the operations admit holds.
	"GET /api/v1/projects/{project_id}/members": {},
	"PUT /api/v1/projects/{project_id}/members/{user_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{
				params: map[string]string{"user_id": c.user().ID},
				body:   map[string]any{"role_ids": []string{c.alone(rbac.MembersManage)}},
			}
		},
		global: "users belong to no project: setting the roles of a member of B in A makes them a member of A",
	},
	"DELETE /api/v1/projects/{project_id}/members/{user_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"user_id": c.member(c.project).ID}}
		},
		foreign: func(c *authzCall) (map[string]string, string) {
			return map[string]string{"user_id": c.member(c.m.b).ID}, "member_not_found"
		},
	},

	// The audit log.
	"GET /api/v1/audit-events":                       {},
	"GET /api/v1/projects/{project_id}/audit-events": {},

	// Invites. An invite grants a role that its inviter may grant: one that
	// holds users.invite alone.
	"GET /api/v1/invites": {},
	"POST /api/v1/invites": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{
			"email":  c.email(),
			"grants": []map[string]string{{"role_id": c.alone(rbac.UsersInvite)}},
		}}
	}},
	"DELETE /api/v1/invites/{invite_id}": {build: func(c *authzCall) authzRequest {
		id, _ := c.invite()
		return authzRequest{params: map[string]string{"invite_id": id}}
	}},
	"POST /api/v1/invites/{invite_id}/resend": {build: func(c *authzCall) authzRequest {
		id, _ := c.invite()
		return authzRequest{params: map[string]string{"invite_id": id}}
	}},
	"POST /api/v1/invites/preview": {build: func(c *authzCall) authzRequest {
		_, tok := c.invite()
		return authzRequest{body: map[string]any{"token": tok}}
	}},
	"POST /api/v1/invites/accept": {build: func(c *authzCall) authzRequest {
		_, tok := c.invite()
		return authzRequest{body: map[string]any{"token": tok, "display_name": "Invitee"}}
	}},

	// SSH keys.
	"GET /api/v1/projects/{project_id}/ssh-keys": {},
	"POST /api/v1/projects/{project_id}/ssh-keys": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"name": c.sshKeyName(), "generate": true}}
	}},
	"GET /api/v1/projects/{project_id}/ssh-keys/{ssh_key_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"ssh_key_id": c.sshKey(c.project)}}
		},
		foreign: foreignSSHKey,
	},
	"PATCH /api/v1/projects/{project_id}/ssh-keys/{ssh_key_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{
				params: map[string]string{"ssh_key_id": c.sshKey(c.project)},
				body:   map[string]any{"description": "Changed by the authorization matrix."},
			}
		},
		foreign: foreignSSHKey,
	},
	"DELETE /api/v1/projects/{project_id}/ssh-keys/{ssh_key_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"ssh_key_id": c.sshKey(c.project)}}
		},
		foreign: foreignSSHKey,
	},

	// Servers. A request that connects to a server connects to a host of
	// its own, since a host is one server at most.
	"GET /api/v1/projects/{project_id}/servers": {},
	"POST /api/v1/projects/{project_id}/servers/probe": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: c.connection()}
	}},
	"POST /api/v1/projects/{project_id}/servers": {build: func(c *authzCall) authzRequest {
		body := c.connection()
		body["name"] = c.serverName()
		return authzRequest{body: body}
	}},
	"GET /api/v1/projects/{project_id}/servers/{server_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"server_id": c.server(c.project)}}
		},
		foreign: foreignServer,
	},
	"PATCH /api/v1/projects/{project_id}/servers/{server_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{
				params: map[string]string{"server_id": c.server(c.project)},
				body:   map[string]any{"description": "Changed by the authorization matrix."},
			}
		},
		foreign: foreignServer,
	},
	"DELETE /api/v1/projects/{project_id}/servers/{server_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"server_id": c.server(c.project)}}
		},
		foreign: foreignServer,
	},
	"POST /api/v1/projects/{project_id}/servers/{server_id}/ping": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"server_id": c.server(c.project)}}
		},
		foreign: foreignServer,
	},
	"POST /api/v1/projects/{project_id}/servers/{server_id}/host-key/accept": {
		build: func(c *authzCall) authzRequest {
			id, fingerprint := c.pendingHostKey()
			return authzRequest{
				params: map[string]string{"server_id": id},
				body:   map[string]any{"fingerprint": fingerprint},
			}
		},
		foreign: foreignServer,
	},

	// Registries, which are on loopback addresses: a test that the matrix
	// allows connects to none, and answers address_not_allowed, a 200.
	"GET /api/v1/projects/{project_id}/registries": {},
	"POST /api/v1/projects/{project_id}/registries": {build: func(c *authzCall) authzRequest {
		body := c.credentials()
		body["name"] = c.registryName()
		return authzRequest{body: body}
	}},
	"POST /api/v1/projects/{project_id}/registries/test": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: c.credentials()}
	}},
	"GET /api/v1/projects/{project_id}/registries/{registry_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"registry_id": c.registry(c.project)}}
		},
		foreign: foreignRegistry,
	},
	"PATCH /api/v1/projects/{project_id}/registries/{registry_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{
				params: map[string]string{"registry_id": c.registry(c.project)},
				body:   map[string]any{"description": "Changed by the authorization matrix."},
			}
		},
		foreign: foreignRegistry,
	},
	"DELETE /api/v1/projects/{project_id}/registries/{registry_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"registry_id": c.registry(c.project)}}
		},
		foreign: foreignRegistry,
	},
	"POST /api/v1/projects/{project_id}/registries/{registry_id}/test": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"registry_id": c.registry(c.project)}}
		},
		foreign: foreignRegistry,
	},

	// Variables, by name: the foreign of an operation on a variable is a
	// variable of B, whose name no variable of A has.
	"GET /api/v1/projects/{project_id}/variables": {},
	"POST /api/v1/projects/{project_id}/variables": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{
			"name":   c.variableName(),
			"value":  matrixVariableValue,
			"secret": true,
		}}
	}},
	"GET /api/v1/projects/{project_id}/variables/{name}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"name": c.variable(c.project)}}
		},
		foreign: foreignVariable,
	},
	"PATCH /api/v1/projects/{project_id}/variables/{name}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{
				params: map[string]string{"name": c.variable(c.project)},
				body:   map[string]any{"description": "Changed by the authorization matrix."},
			}
		},
		foreign: foreignVariable,
	},
	"DELETE /api/v1/projects/{project_id}/variables/{name}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"name": c.variable(c.project)}}
		},
		foreign: foreignVariable,
	},

	// Playbooks.
	"GET /api/v1/projects/{project_id}/playbooks": {},
	"POST /api/v1/projects/{project_id}/playbooks": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"name": c.playbookName(), "content": matrixPlaybook}}
	}},
	"POST /api/v1/projects/{project_id}/playbooks/validate": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"content": matrixPlaybook}}
	}},
	"GET /api/v1/projects/{project_id}/playbooks/{playbook_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"playbook_id": c.playbook(c.project)}}
		},
		foreign: foreignPlaybook,
	},
	"PATCH /api/v1/projects/{project_id}/playbooks/{playbook_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{
				params: map[string]string{"playbook_id": c.playbook(c.project)},
				body:   map[string]any{"content": matrixPlaybook + "# Changed by the authorization matrix.\n"},
			}
		},
		foreign: foreignPlaybook,
	},
	"DELETE /api/v1/projects/{project_id}/playbooks/{playbook_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"playbook_id": c.playbook(c.project)}}
		},
		foreign: foreignPlaybook,
	},
	// Each call detaches a new playbook that git manages, or attaches a new
	// detached one again (GIT-02).
	"POST /api/v1/projects/{project_id}/playbooks/{playbook_id}/detach": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"playbook_id": c.gitPlaybook(c.project, false)}}
		},
		foreign: foreignPlaybook,
	},
	"POST /api/v1/projects/{project_id}/playbooks/{playbook_id}/attach": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"playbook_id": c.gitPlaybook(c.project, true)}}
		},
		foreign: foreignPlaybook,
	},

	// Playbook runs. The matrix's runner runs each run until it's
	// cancelled, and a project runs one at a time: a call that starts or
	// needs one first cancels the project's run in flight, if any.
	"GET /api/v1/projects/{project_id}/playbook-runs": {},
	"POST /api/v1/projects/{project_id}/playbook-runs": {build: func(c *authzCall) authzRequest {
		c.m.idle(c.t, c.project)
		return authzRequest{body: map[string]any{"playbook_id": c.playbook(c.project)}}
	}},
	"GET /api/v1/projects/{project_id}/playbook-runs/{run_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"run_id": c.run(c.project)}}
		},
		foreign: foreignRun,
	},
	"GET /api/v1/projects/{project_id}/playbook-runs/{run_id}/output": {
		stream: true,
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"run_id": c.run(c.project)}}
		},
		foreign: foreignRun,
	},
	"POST /api/v1/projects/{project_id}/playbook-runs/{run_id}/cancel": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"run_id": c.m.newRun(c.t, c.project)}}
		},
		foreign: foreignRun,
	},

	// Jobs (RUN-10): a creation, a change and a resume run the start's
	// checks as the caller, who needs playbook_runs.execute too. A creation
	// approves its project's playbook, which needs playbooks.read (#231); the
	// change and the resume below approve nothing. Run now runs as the
	// caller, under playbook_runs.execute alone.
	"GET /api/v1/projects/{project_id}/jobs": {},
	"POST /api/v1/projects/{project_id}/jobs": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{body: map[string]any{"name": c.jobName(), "playbook_id": c.playbook(c.project),
				"schedule": "0 2 * * *", "time_zone": "Europe/Sarajevo", "extra_vars": map[string]any{"retain": 7}}}
		},
		also: []rbac.Permission{rbac.PlaybookRunsExecute, rbac.PlaybooksRead},
	},
	"GET /api/v1/projects/{project_id}/jobs/schedule-preview": {
		build: func(*authzCall) authzRequest {
			return authzRequest{query: url.Values{"schedule": {"0 2 * * 1-5"}, "time_zone": {"Europe/Sarajevo"}}}
		},
	},
	"GET /api/v1/projects/{project_id}/jobs/{job_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"job_id": c.job(c.project)}}
		},
		foreign: foreignJob,
	},
	"PATCH /api/v1/projects/{project_id}/jobs/{job_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"job_id": c.job(c.project)}, body: map[string]any{"description": "changed"}}
		},
		also:    []rbac.Permission{rbac.PlaybookRunsExecute},
		foreign: foreignJob,
	},
	"DELETE /api/v1/projects/{project_id}/jobs/{job_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"job_id": c.job(c.project)}}
		},
		foreign: foreignJob,
	},
	"POST /api/v1/projects/{project_id}/jobs/{job_id}/pause": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"job_id": c.job(c.project)}}
		},
		foreign: foreignJob,
	},
	"POST /api/v1/projects/{project_id}/jobs/{job_id}/resume": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"job_id": c.job(c.project)}}
		},
		also:    []rbac.Permission{rbac.PlaybookRunsExecute},
		foreign: foreignJob,
	},
	"POST /api/v1/projects/{project_id}/jobs/{job_id}/run": {
		build: func(c *authzCall) authzRequest {
			c.m.idle(c.t, c.project)
			return authzRequest{params: map[string]string{"job_id": c.job(c.project)}}
		},
		foreign: foreignJob,
	},

	// Join tokens and workers.
	"GET /api/v1/projects/{project_id}/join-tokens": {},
	"POST /api/v1/projects/{project_id}/join-tokens": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"description": "from the matrix", "max_uses": 1}}
	}},
	"DELETE /api/v1/projects/{project_id}/join-tokens/{join_token_id}": {
		build: func(c *authzCall) authzRequest {
			id, _ := c.m.newJoinToken(c.t, c.project)
			return authzRequest{params: map[string]string{"join_token_id": id}}
		},
		foreign: func(c *authzCall) (map[string]string, string) {
			id, _ := c.m.newJoinToken(c.t, c.m.b)
			return map[string]string{"join_token_id": id}, "join_token_not_found"
		},
	},
	"GET /api/v1/projects/{project_id}/workers": {},
	"GET /api/v1/projects/{project_id}/workers/{worker_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"worker_id": c.worker(c.project)}}
		},
		foreign: foreignWorker,
	},
	// The matrix's workers don't connect: an admitted call gets the 503.
	"GET /api/v1/projects/{project_id}/workers/{worker_id}/vitals": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"worker_id": c.worker(c.project)}}
		},
		foreign: foreignWorker,
		status:  http.StatusServiceUnavailable,
		code:    "worker_unavailable",
	},
	"DELETE /api/v1/projects/{project_id}/workers/{worker_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"worker_id": c.worker(c.project)}}
		},
		foreign: foreignWorker,
	},
	// A connected cluster's workers (K8S-11), in KA and KB, whose clusters
	// myLab forms: an admitted call gets the 422.
	"POST /api/v1/projects/{project_id}/cluster/connect": {
		status: http.StatusUnprocessableEntity, code: "cluster_not_connected",
	},
	"POST /api/v1/projects/{project_id}/cluster/disconnect": {
		status: http.StatusUnprocessableEntity, code: "cluster_not_connected",
	},
	// A worker for a new server of A, the project of the join token that
	// may register it.
	"POST /api/v1/worker/register": {build: func(c *authzCall) authzRequest {
		s, _ := c.m.newServer(c.t, c.m.a)
		r := registration(s)
		return authzRequest{body: map[string]any{
			"server_id": r.ServerID, "hostname": r.Hostname, "os": r.OS, "arch": r.Arch,
			"worker_version": r.WorkerVersion, "host_keys": r.HostKeys,
		}}
	}},
	"GET /api/v1/worker/whoami": {},
	"GET /api/v1/worker/downloads/{os}/{arch}": {build: func(*authzCall) authzRequest {
		return authzRequest{params: map[string]string{"os": "linux", "arch": "amd64"}}
	}},
	"GET /api/v1/worker/downloads/{os}/{arch}/sha256": {build: func(*authzCall) authzRequest {
		return authzRequest{params: map[string]string{"os": "linux", "arch": "arm64"}}
	}},
	"GET /api/v1/cli/downloads/{os}/{arch}": {build: func(*authzCall) authzRequest {
		return authzRequest{params: map[string]string{"os": "darwin", "arch": "arm64"}}
	}},
	"GET /api/v1/cli/downloads/{os}/{arch}/sha256": {build: func(*authzCall) authzRequest {
		return authzRequest{params: map[string]string{"os": "windows", "arch": "amd64"}}
	}},
	// The docs, which are public.
	"GET /api/v1/docs/versions": {},
	"GET /api/v1/docs/{version}/nav": {build: func(*authzCall) authzRequest {
		return authzRequest{params: map[string]string{"version": "current"}}
	}},
	"GET /api/v1/docs/{version}/pages/{path}": {build: func(*authzCall) authzRequest {
		return authzRequest{params: map[string]string{"version": "0.1", "path": "guides/deploy-a-stack"}}
	}},
	"GET /api/v1/docs/{version}/files/{path}": {build: func(*authzCall) authzRequest {
		return authzRequest{params: map[string]string{"version": "current", "path": "images/deploy-flow.svg"}}
	}},
	"GET /api/v1/docs/{version}/search": {build: func(*authzCall) authzRequest {
		return authzRequest{params: map[string]string{"version": "current"}, query: url.Values{"q": {"deploy"}}}
	}},
	// The matrix doesn't open WebSockets: an admitted worker gets the 400
	// of the subprotocol that it doesn't offer. The gateway's tests
	// connect.
	"GET /api/v1/worker/connect": {status: http.StatusBadRequest, code: api.CodeSubprotocolRequired},

	// Stacks and their revisions.
	"GET /api/v1/projects/{project_id}/stacks": {},
	"POST /api/v1/projects/{project_id}/stacks": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"name": stackName(), "content": stackContent}}
	}},
	"POST /api/v1/projects/{project_id}/stacks/validate": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"content": stackContent, "stack_name": "hello"}}
	}},
	"GET /api/v1/projects/{project_id}/stacks/{stack_id}": stackFixture,
	"PATCH /api/v1/projects/{project_id}/stacks/{stack_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"stack_id": c.stack(c.project, false)},
				body: map[string]any{"description": "from the matrix"}}
		},
		foreign: foreignStack,
	},
	"DELETE /api/v1/projects/{project_id}/stacks/{stack_id}":        stackFixture,
	"GET /api/v1/projects/{project_id}/stacks/{stack_id}/revisions": stackFixture,
	"POST /api/v1/projects/{project_id}/stacks/{stack_id}/revisions": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"stack_id": c.stack(c.project, false)},
				body: map[string]any{"content": "services:\n  web:\n    image: registry:5000/whoami\n"}}
		},
		foreign: foreignStack,
	},
	"GET /api/v1/projects/{project_id}/stacks/{stack_id}/revisions/{number}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"stack_id": c.stack(c.project, false), "number": "1"}}
		},
		foreign: foreignRevision,
	},
	// Revision 1 of a stack whose latest revision is 2.
	"POST /api/v1/projects/{project_id}/stacks/{stack_id}/revisions/{number}/restore": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"stack_id": c.stack(c.project, true), "number": "1"}}
		},
		foreign: foreignRevision,
	},
	// Each call detaches a new stack that git manages, or attaches a new
	// detached one again (GIT-03).
	"POST /api/v1/projects/{project_id}/stacks/{stack_id}/detach": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"stack_id": c.gitStack(c.project, false)}}
		},
		foreign: foreignStack,
	},
	"POST /api/v1/projects/{project_id}/stacks/{stack_id}/attach": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"stack_id": c.gitStack(c.project, true)}}
		},
		foreign: foreignStack,
	},

	// Deployments. With no worker connected, a deploy is a 503.
	"GET /api/v1/projects/{project_id}/stacks/{stack_id}/deployments": stackFixture,
	"POST /api/v1/projects/{project_id}/stacks/{stack_id}/deployments": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"stack_id": c.stack(c.project, false)}}
		},
		status:  http.StatusServiceUnavailable,
		code:    "cluster_unavailable",
		foreign: foreignStack,
	},
	// A preview, which a manager's worker answers, as a deploy needs one
	// (DEP-09).
	"POST /api/v1/projects/{project_id}/stacks/{stack_id}/preview": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"stack_id": c.stack(c.project, false)}}
		},
		status:  http.StatusServiceUnavailable,
		code:    "cluster_unavailable",
		foreign: foreignStack,
	},
	// A removal that forgets the stack, which needs no worker.
	"POST /api/v1/projects/{project_id}/stacks/{stack_id}/undeploy": {
		build: func(c *authzCall) authzRequest {
			id, name := c.namedStack(c.project)
			return authzRequest{params: map[string]string{"stack_id": id},
				body: map[string]any{"confirm": name, "forget": true}}
		},
		foreign: foreignStack,
	},
	"GET /api/v1/projects/{project_id}/deployments/{deployment_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"deployment_id": c.deployment(c.project, stacks.StatusSucceeded)}}
		},
		foreign: foreignDeployment,
	},
	"GET /api/v1/projects/{project_id}/deployments/{deployment_id}/output": {
		stream: true,
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"deployment_id": c.deployment(c.project, stacks.StatusSucceeded)}}
		},
		foreign: foreignDeployment,
	},
	// A queued deployment, which a cancel ends at once.
	"POST /api/v1/projects/{project_id}/deployments/{deployment_id}/cancel": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"deployment_id": c.deployment(c.project, stacks.StatusQueued)}}
		},
		foreign: foreignDeployment,
	},

	// The live views of the cluster, which a fake orchestrator answers.
	"GET /api/v1/projects/{project_id}/cluster":                     {},
	"GET /api/v1/projects/{project_id}/cluster/nodes":               {},
	"GET /api/v1/projects/{project_id}/cluster/stacks":              {},
	"GET /api/v1/projects/{project_id}/stacks/{stack_id}/services":  stackFixture,
	"GET /api/v1/projects/{project_id}/services":                    {},
	"GET /api/v1/projects/{project_id}/services/{service_id}":       serviceFixture,
	"GET /api/v1/projects/{project_id}/services/{service_id}/tasks": serviceFixture,
	"GET /api/v1/projects/{project_id}/monitoring":                  {stream: true},
	// A service's logs, which the fake orchestrator streams.
	"GET /api/v1/projects/{project_id}/services/{service_id}/logs": {
		stream: true, build: serviceFixture.build, foreign: serviceFixture.foreign,
	},
	"GET /api/v1/projects/{project_id}/services/{service_id}/logs/download": serviceFixture,

	// The services' webhooks (DEP-07), whose services the fake orchestrator
	// has, and whose refreshes no worker serves: 503.
	"GET /api/v1/projects/{project_id}/services/{service_name}/webhook": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"service_name": matrixStackService(c.project.id)}}
		},
		global: "a service's name names no resource: B's service's name, read in A, is A's own webhook, which is null",
	},
	"POST /api/v1/projects/{project_id}/services/{service_name}/webhook/token": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"service_name": matrixStackService(c.project.id)}}
		},
		also: []rbac.Permission{rbac.DeploymentsCreate},
		foreign: func(c *authzCall) (map[string]string, string) {
			return map[string]string{"service_name": matrixStackService(c.m.b.id)}, "service_not_found"
		},
	},
	"DELETE /api/v1/projects/{project_id}/services/{service_name}/webhook/token": {
		build: func(c *authzCall) authzRequest {
			c.m.newWebhookToken(c.t, c.project)
			return authzRequest{params: map[string]string{"service_name": matrixStackService(c.project.id)}}
		},
		foreign: func(c *authzCall) (map[string]string, string) {
			c.m.newWebhookToken(c.t, c.m.b)
			return map[string]string{"service_name": matrixStackService(c.m.b.id)}, "webhook_not_found"
		},
	},
	"GET /api/v1/projects/{project_id}/webhooks": {},

	// A Kubernetes workload's refresh and webhook (K8S-09), in KA and KB,
	// which reach no worker: 503, but for a token's own reads and writes.
	"GET /api/v1/projects/{project_id}/cluster/namespaces/{namespace}/workloads/{kind}/{name}/webhook": {
		build:  func(*authzCall) authzRequest { return authzRequest{params: matrixWorkload()} },
		global: "a workload's names name no resource: B's workload, read in A, is A's own webhook, which is null",
	},
	"POST /api/v1/projects/{project_id}/cluster/namespaces/{namespace}/workloads/{kind}/{name}/webhook/token": {
		build:  func(*authzCall) authzRequest { return authzRequest{params: matrixWorkload()} },
		also:   []rbac.Permission{rbac.DeploymentsCreate},
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
		global: "a workload's names name no resource: each project asks its own cluster",
	},
	"DELETE /api/v1/projects/{project_id}/cluster/namespaces/{namespace}/workloads/{kind}/{name}/webhook/token": {
		build: func(c *authzCall) authzRequest {
			c.m.newWorkloadWebhookToken(c.t, c.project)
			return authzRequest{params: matrixWorkload()}
		},
		global: "a workload's names name no resource: B's workload, revoked in A, is A's own webhook",
	},
	"POST /api/v1/projects/{project_id}/cluster/namespaces/{namespace}/workloads/{kind}/{name}/webhook/{token}": {
		build: func(c *authzCall) authzRequest {
			params := matrixWorkload()
			params["token"] = c.m.newWorkloadWebhookToken(c.t, c.project)
			return authzRequest{params: params}
		},
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
		foreign: func(c *authzCall) (map[string]string, string) {
			params := matrixWorkload()
			params["token"] = c.m.newWorkloadWebhookToken(c.t, c.m.kb)
			return params, "webhook_not_found"
		},
	},
	"POST /api/v1/projects/{project_id}/cluster/namespaces/{namespace}/workloads/{kind}/{name}/refresh": {
		build:  func(*authzCall) authzRequest { return authzRequest{params: matrixWorkload()} },
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
		global: "a workload's names name no resource: each project asks its own cluster",
	},
	// A workload's restart (DEP-12), as its refresh.
	"POST /api/v1/projects/{project_id}/cluster/namespaces/{namespace}/workloads/{kind}/{name}/restart": {
		build:  func(*authzCall) authzRequest { return authzRequest{params: matrixWorkload()} },
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
		global: "a workload's names name no resource: each project asks its own cluster",
	},

	// Resources (K8S-05), in KA and KB: each call's own.
	"GET /api/v1/projects/{project_id}/resources": {},
	"POST /api/v1/projects/{project_id}/resources": {build: func(c *authzCall) authzRequest {
		name := fmt.Sprintf("matrix-%d", c.m.next())
		return authzRequest{body: map[string]any{"name": name, "content": configMap(name, "1")}}
	}},
	"POST /api/v1/projects/{project_id}/resources/validate": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"content": configMap(fmt.Sprintf("matrix-%d", c.m.next()), "1")}}
	}},
	"GET /api/v1/projects/{project_id}/resources/{resource_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"resource_id": c.resource(c.project, false)}}
		},
		foreign: foreignResource,
	},
	"PATCH /api/v1/projects/{project_id}/resources/{resource_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"resource_id": c.resource(c.project, false)},
				body: map[string]any{"description": "Changed by the authorization matrix."}}
		},
		foreign: foreignResource,
	},
	"DELETE /api/v1/projects/{project_id}/resources/{resource_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"resource_id": c.resource(c.project, false)}}
		},
		foreign: foreignResource,
	},
	"GET /api/v1/projects/{project_id}/resources/{resource_id}/revisions": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"resource_id": c.resource(c.project, false)}}
		},
		foreign: foreignResource,
	},
	"POST /api/v1/projects/{project_id}/resources/{resource_id}/revisions": {
		build: func(c *authzCall) authzRequest {
			id := c.resource(c.project, false)
			return authzRequest{params: map[string]string{"resource_id": id},
				body: map[string]any{"content": configMap("other-"+id[len(id)-8:], "2"), "base_revision": 1}}
		},
		foreign: foreignResource,
	},
	"GET /api/v1/projects/{project_id}/resources/{resource_id}/revisions/{number}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"resource_id": c.resource(c.project, false), "number": "1"}}
		},
		foreign: foreignResource,
	},
	"POST /api/v1/projects/{project_id}/resources/{resource_id}/revisions/{number}/restore": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"resource_id": c.resource(c.project, true), "number": "1"}}
		},
		foreign: foreignResource,
	},
	// Each call detaches a new resource that git manages, or attaches a new
	// detached one again (GIT-03).
	"POST /api/v1/projects/{project_id}/resources/{resource_id}/detach": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"resource_id": c.gitResource(c.project, false)}}
		},
		foreign: foreignResource,
	},
	"POST /api/v1/projects/{project_id}/resources/{resource_id}/attach": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"resource_id": c.gitResource(c.project, true)}}
		},
		foreign: foreignResource,
	},
	// A resource's deployments (K8S-06). With no worker connected, a deploy
	// and a preview are 503s; a removal that forgets the resource needs
	// none.
	"GET /api/v1/projects/{project_id}/resources/{resource_id}/deployments": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"resource_id": c.resource(c.project, false)}}
		},
		foreign: foreignResource,
	},
	"POST /api/v1/projects/{project_id}/resources/{resource_id}/deployments": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"resource_id": c.resource(c.project, false)}}
		},
		status:  http.StatusServiceUnavailable,
		code:    "cluster_unavailable",
		foreign: foreignResource,
	},
	"POST /api/v1/projects/{project_id}/resources/{resource_id}/preview": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"resource_id": c.resource(c.project, false)}}
		},
		status:  http.StatusServiceUnavailable,
		code:    "cluster_unavailable",
		foreign: foreignResource,
	},
	"POST /api/v1/projects/{project_id}/resources/{resource_id}/undeploy": {
		build: func(c *authzCall) authzRequest {
			id, name := c.namedResource(c.project)
			return authzRequest{params: map[string]string{"resource_id": id},
				body: map[string]any{"confirm": name, "forget": true}}
		},
		foreign: foreignResource,
	},

	// A Kubernetes cluster's views (K8S-07), in KA and KB, which reach no
	// worker: 503.
	"GET /api/v1/projects/{project_id}/cluster/namespaces": {
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
	},
	"GET /api/v1/projects/{project_id}/cluster/namespaces/{namespace}": {
		build: func(*authzCall) authzRequest {
			return authzRequest{params: map[string]string{"namespace": "shop"}}
		},
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
		global: "a namespace, a pod or an object of a cluster is no record of a project's: each project asks its own cluster",
	},
	"GET /api/v1/projects/{project_id}/cluster/namespaces/{namespace}/pods/{pod}": {
		build: func(*authzCall) authzRequest {
			return authzRequest{params: map[string]string{"namespace": "shop", "pod": "web-1"}}
		},
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
		global: "a namespace, a pod or an object of a cluster is no record of a project's: each project asks its own cluster",
	},
	"GET /api/v1/projects/{project_id}/cluster/namespaces/{namespace}/objects/{kind}/{name}": {
		build: func(*authzCall) authzRequest {
			return authzRequest{params: map[string]string{"namespace": "shop", "kind": "Deployment.apps", "name": "web"}}
		},
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
		global: "a namespace, a pod or an object of a cluster is no record of a project's: each project asks its own cluster",
	},

	// A Kubernetes project's logs (K8S-08), which reach no worker: 503,
	// before the stream starts; and its pods' terminals, which, as the
	// Swarm ones, get the subprotocol's 400.
	"GET /api/v1/projects/{project_id}/cluster/namespaces/{namespace}/pods/{pod}/logs": {
		build: func(*authzCall) authzRequest {
			return authzRequest{params: map[string]string{"namespace": "shop", "pod": "web-1"}}
		},
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
		global: "a namespace, a pod or an object of a cluster is no record of a project's: each project asks its own cluster",
	},
	"GET /api/v1/projects/{project_id}/cluster/namespaces/{namespace}/pods/{pod}/logs/download": {
		build: func(*authzCall) authzRequest {
			return authzRequest{params: map[string]string{"namespace": "shop", "pod": "web-1"}}
		},
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
		global: "a namespace, a pod or an object of a cluster is no record of a project's: each project asks its own cluster",
	},
	"GET /api/v1/projects/{project_id}/cluster/namespaces/{namespace}/workloads/{kind}/{name}/logs": {
		build: func(*authzCall) authzRequest {
			return authzRequest{params: map[string]string{"namespace": "shop", "kind": "deployment", "name": "web"}}
		},
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
		global: "a namespace, a pod or an object of a cluster is no record of a project's: each project asks its own cluster",
	},
	"GET /api/v1/projects/{project_id}/cluster/namespaces/{namespace}/pods/{pod}/session": {
		status: http.StatusBadRequest, code: api.CodeSubprotocolRequired,
		build: func(*authzCall) authzRequest {
			return authzRequest{params: map[string]string{"namespace": "shop", "pod": "web-1"}}
		},
		global: "the matrix doesn't open WebSockets: every allowed call gets the subprotocol's 400 before the pod is looked up",
	},

	// The containers of a bare-metal project's servers (P45), in BA and BB:
	// each call's server has no worker, so that it's a 503 of the server's,
	// which the list has in its answer.
	"GET /api/v1/projects/{project_id}/containers":                                                  {},
	"GET /api/v1/projects/{project_id}/servers/{server_id}/containers/{container_id}":               serverContainerFixture,
	"POST /api/v1/projects/{project_id}/servers/{server_id}/containers/{container_id}/restart":      serverContainerFixture,
	"GET /api/v1/projects/{project_id}/servers/{server_id}/containers/{container_id}/logs":          serverContainerFixture,
	"GET /api/v1/projects/{project_id}/servers/{server_id}/containers/{container_id}/logs/download": serverContainerFixture,
	"GET /api/v1/projects/{project_id}/servers/{server_id}/containers/{container_id}/session": {
		status: http.StatusBadRequest, code: api.CodeSubprotocolRequired,
		build:  serverContainerFixture.build,
		global: "the matrix doesn't open WebSockets: every allowed call gets the subprotocol's 400 before the server is looked up",
	},

	// The CI jobs of a bare-metal project (P46), in BA and BB. The hook is
	// public, and refuses a delivery without a signature.
	"GET /api/v1/projects/{project_id}/ci-jobs/runs":               {},
	"GET /api/v1/projects/{project_id}/ci-jobs/runs/{run_id}":      ciRunFixture,
	"GET /api/v1/projects/{project_id}/ci-jobs/runs/{run_id}/jobs": ciRunFixture,
	"GET /api/v1/projects/{project_id}/ci-jobs/connections":        {},
	"POST /api/v1/projects/{project_id}/ci-jobs/connections": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"forge": "github", "name": fmt.Sprintf("ci-%d", c.m.next())}}
	}},
	"GET /api/v1/projects/{project_id}/ci-jobs/connections/{connection_id}":         ciConnectionFixture,
	"PATCH /api/v1/projects/{project_id}/ci-jobs/connections/{connection_id}":       ciConnectionUpdateFixture,
	"POST /api/v1/projects/{project_id}/ci-jobs/connections/{connection_id}/secret": ciConnectionFixture,
	"DELETE /api/v1/projects/{project_id}/ci-jobs/connections/{connection_id}":      ciConnectionFixture,
	"POST /api/v1/ci-jobs/hooks/{connection_id}": {
		build: func(c *authzCall) authzRequest {
			id, _ := c.ciConnection(c.m.ba)
			return authzRequest{params: map[string]string{"connection_id": id}, body: map[string]any{}}
		},
		status: http.StatusUnauthorized, code: "bad_signature",
	},

	// Namespaces (K8S-04), in KA and KB: each call's own.
	"GET /api/v1/projects/{project_id}/namespaces": {},
	"POST /api/v1/projects/{project_id}/namespaces": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"name": fmt.Sprintf("matrix-%d", c.m.next())}}
	}},
	"GET /api/v1/projects/{project_id}/namespaces/{namespace_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"namespace_id": c.namespace(c.project).ID}}
		},
		foreign: foreignNamespace,
	},
	"PATCH /api/v1/projects/{project_id}/namespaces/{namespace_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{
				params: map[string]string{"namespace_id": c.namespace(c.project).ID},
				body:   map[string]any{"description": "Changed by the authorization matrix."},
			}
		},
		foreign: foreignNamespace,
	},
	"DELETE /api/v1/projects/{project_id}/namespaces/{namespace_id}": {
		build: func(c *authzCall) authzRequest {
			ns := c.namespace(c.project)
			return authzRequest{params: map[string]string{"namespace_id": ns.ID}, query: url.Values{"confirm": {ns.Name}}}
		},
		foreign: foreignNamespace,
	},
	// The inventory: a section that a caller may not see doesn't refuse them.
	"GET /api/v1/projects/{project_id}/inventory": {},
	// The trigger: public, with a token of its own for each call.
	"POST /api/v1/projects/{project_id}/services/{service_name}/webhook/{token}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"service_name": matrixStackService(c.project.id),
				"token": c.m.newWebhookToken(c.t, c.project)}}
		},
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
		foreign: func(c *authzCall) (map[string]string, string) {
			return map[string]string{"service_name": matrixStackService(c.m.b.id), "token": c.m.newWebhookToken(c.t, c.m.b)},
				"webhook_not_found"
		},
	},
	"POST /api/v1/projects/{project_id}/services/{service_name}/refresh": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"service_name": matrixStackService(c.project.id)}}
		},
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
		foreign: func(c *authzCall) (map[string]string, string) {
			return map[string]string{"service_name": matrixStackService(c.m.b.id)}, "service_not_found"
		},
	},
	// A service's restart (DEP-12), as its refresh.
	"POST /api/v1/projects/{project_id}/services/{service_name}/restart": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"service_name": matrixStackService(c.project.id)}}
		},
		status: http.StatusServiceUnavailable, code: "cluster_unavailable",
		foreign: func(c *authzCall) (map[string]string, string) {
			return map[string]string{"service_name": matrixStackService(c.m.b.id)}, "service_not_found"
		},
	},

	// Container sessions. The matrix doesn't open WebSockets: an allowed
	// call gets past the permission and the Origin to the subprotocol's
	// 400, which comes before the target's lookup.
	"GET /api/v1/projects/{project_id}/tasks/{task_id}/session": {
		status: http.StatusBadRequest, code: api.CodeSubprotocolRequired,
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"task_id": matrixServiceID(c.project.id)}}
		},
		global: "the matrix doesn't open WebSockets: every allowed call gets the subprotocol's 400 before the task is looked up",
	},
	"GET /api/v1/projects/{project_id}/services/{service_id}/session": {
		status: http.StatusBadRequest, code: api.CodeSubprotocolRequired,
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"service_id": matrixServiceID(c.project.id)}}
		},
		global: "the matrix doesn't open WebSockets: every allowed call gets the subprotocol's 400 before the service is looked up",
	},
	// Commands on the project's servers (RUN-07): one on a new server of
	// the project, whose stream the matrix ends once it starts, which ends
	// the command; and a command of the caller's, which one with only
	// servers.exec may read.
	"POST /api/v1/projects/{project_id}/server-execs": {
		stream: true,
		build: func(c *authzCall) authzRequest {
			return authzRequest{body: map[string]any{"command": "true", "server_ids": []string{c.server(c.project)}}}
		},
	},
	"GET /api/v1/projects/{project_id}/server-execs": {},
	"GET /api/v1/projects/{project_id}/server-execs/{exec_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"exec_id": c.serverExec(c.project, c.caller.user)}}
		},
		foreign: func(c *authzCall) (map[string]string, string) {
			return map[string]string{"exec_id": c.serverExec(c.m.b, nil)}, "server_exec_not_found"
		},
	},
	// A project's custom checks (ALR-04): a URL check, which the matrix's
	// master never runs, with a name of its own.
	// GitOps (GIT-01). The repositories' URLs are on 127.0.0.1, which a
	// sync doesn't connect to, so that each sync ends at once, a 200 that
	// failed with address_not_allowed. Each call that changes a repository
	// or a binding has its own.
	"GET /api/v1/git/repositories": {},
	"POST /api/v1/git/repositories": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"url": fmt.Sprintf("https://127.0.0.1:1/m-%d.git", c.m.next()),
			"poll_interval_seconds": 0}}
	}},
	"GET /api/v1/git/repositories/{repository_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"repository_id": c.gitRepository()}}
	}},
	"PATCH /api/v1/git/repositories/{repository_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"repository_id": c.gitRepository()}, body: map[string]any{"branch": "dev"}}
	}},
	"DELETE /api/v1/git/repositories/{repository_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"repository_id": c.gitRepository()}}
	}},
	"POST /api/v1/git/repositories/{repository_id}/sync": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"repository_id": c.gitRepository()}}
	}},
	// Without a pending host key, an accept is a 409.
	"POST /api/v1/git/repositories/{repository_id}/host-key/accept": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"repository_id": c.gitRepository()},
				body: map[string]any{"fingerprint": "SHA256:matrix"}}
		},
		status: http.StatusConflict, code: "host_key_not_pending",
	},
	"POST /api/v1/git/repositories/{repository_id}/webhook-secret": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"repository_id": c.gitRepository()}}
	}},
	"GET /api/v1/git/repositories/{repository_id}/deliveries": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"repository_id": c.gitRepository()}}
	}},
	// The webhook is public: its signature is the credential, which the
	// matrix doesn't send, so every caller's delivery is refused, and
	// recorded.
	"POST /api/v1/git/hooks/{repository_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"repository_id": c.gitRepository()}, body: map[string]any{}}
		},
		status: http.StatusUnauthorized, code: "missing_signature",
	},
	"GET /api/v1/git/bindings": {},
	"GET /api/v1/projects/{project_id}/git/binding": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.ProjectTarget(c.project.id), false)
		return authzRequest{}
	}},
	"POST /api/v1/projects/{project_id}/git/binding": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"repository_id": c.noGitBinding(gitops.ProjectTarget(c.project.id))}}
	}},
	// An update that turns the auto-deploy off, which needs no more than
	// git_bindings.manage (GIT-03).
	"PATCH /api/v1/projects/{project_id}/git/binding": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.ProjectTarget(c.project.id), false)
		return authzRequest{body: map[string]any{"auto_deploy": false}}
	}},
	"DELETE /api/v1/projects/{project_id}/git/binding": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.ProjectTarget(c.project.id), false)
		return authzRequest{}
	}},
	"POST /api/v1/projects/{project_id}/git/binding/pause": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.ProjectTarget(c.project.id), false)
		return authzRequest{}
	}},
	"POST /api/v1/projects/{project_id}/git/binding/resume": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.ProjectTarget(c.project.id), true)
		return authzRequest{}
	}},
	"GET /api/v1/projects/{project_id}/git/binding/files": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.ProjectTarget(c.project.id), false)
		return authzRequest{}
	}},
	"POST /api/v1/projects/{project_id}/git/binding/sync": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.ProjectTarget(c.project.id), false)
		return authzRequest{}
	}},
	"GET /api/v1/git/platform-bindings/docs": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.PlatformTarget(gitops.KindPlatformDocs), false)
		return authzRequest{}
	}},
	"POST /api/v1/git/platform-bindings/docs": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"repository_id": c.noGitBinding(gitops.PlatformTarget(gitops.KindPlatformDocs))}}
	}},
	"DELETE /api/v1/git/platform-bindings/docs": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.PlatformTarget(gitops.KindPlatformDocs), false)
		return authzRequest{}
	}},
	"POST /api/v1/git/platform-bindings/docs/pause": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.PlatformTarget(gitops.KindPlatformDocs), false)
		return authzRequest{}
	}},
	"POST /api/v1/git/platform-bindings/docs/resume": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.PlatformTarget(gitops.KindPlatformDocs), true)
		return authzRequest{}
	}},
	"GET /api/v1/git/platform-bindings/docs/files": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.PlatformTarget(gitops.KindPlatformDocs), false)
		return authzRequest{}
	}},
	"POST /api/v1/git/platform-bindings/docs/sync": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.PlatformTarget(gitops.KindPlatformDocs), false)
		return authzRequest{}
	}},
	"GET /api/v1/git/platform-bindings/playbooks": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.PlatformTarget(gitops.KindPlatformPlaybooks), false)
		return authzRequest{}
	}},
	"POST /api/v1/git/platform-bindings/playbooks": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"repository_id": c.noGitBinding(gitops.PlatformTarget(gitops.KindPlatformPlaybooks))}}
	}},
	"DELETE /api/v1/git/platform-bindings/playbooks": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.PlatformTarget(gitops.KindPlatformPlaybooks), false)
		return authzRequest{}
	}},
	"POST /api/v1/git/platform-bindings/playbooks/pause": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.PlatformTarget(gitops.KindPlatformPlaybooks), false)
		return authzRequest{}
	}},
	"POST /api/v1/git/platform-bindings/playbooks/resume": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.PlatformTarget(gitops.KindPlatformPlaybooks), true)
		return authzRequest{}
	}},
	"GET /api/v1/git/platform-bindings/playbooks/files": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.PlatformTarget(gitops.KindPlatformPlaybooks), false)
		return authzRequest{}
	}},
	"POST /api/v1/git/platform-bindings/playbooks/sync": {build: func(c *authzCall) authzRequest {
		c.gitBinding(gitops.PlatformTarget(gitops.KindPlatformPlaybooks), false)
		return authzRequest{}
	}},
	// The company docs (DOC-03): every signed-in user reads the
	// platform's, and a project's members its own. Each call's docs are
	// there, as a sync of its binding brings them.
	// The platform's company docs are the platform's own, which a token,
	// working per project, doesn't see (LATER-01).
	"GET /api/v1/company-docs": {build: func(c *authzCall) authzRequest {
		c.companyDocs(gitops.PlatformTarget(gitops.KindPlatformDocs))
		return authzRequest{}
	}, token: &platformDocsNotFound},
	"GET /api/v1/company-docs/{path}": {build: func(c *authzCall) authzRequest {
		c.companyDocs(gitops.PlatformTarget(gitops.KindPlatformDocs))
		return authzRequest{params: map[string]string{"path": "decisions/matrix"}}
	}, token: &platformDocsNotFound},
	"GET /api/v1/company-docs/search": {build: func(c *authzCall) authzRequest {
		c.companyDocs(gitops.PlatformTarget(gitops.KindPlatformDocs))
		return authzRequest{query: url.Values{"q": {"matrix"}}}
	}},
	"GET /api/v1/projects/{project_id}/company-docs": {build: func(c *authzCall) authzRequest {
		c.companyDocs(gitops.ProjectTarget(c.project.id))
		return authzRequest{}
	}},
	"GET /api/v1/projects/{project_id}/company-docs/{path}": {
		build: func(c *authzCall) authzRequest {
			c.companyDocs(gitops.ProjectTarget(c.project.id))
			return authzRequest{params: map[string]string{"path": "decisions/matrix"}}
		},
		global: "a page's path is a folder of the project's docs, which names no resource: B's path, read in A, is A's page",
	},
	"POST /api/v1/projects/{project_id}/alert-checks": {
		build: func(*authzCall) authzRequest {
			return authzRequest{body: map[string]any{"name": "m-" + strings.ReplaceAll(ids.New()[24:], "-", ""),
				"kind": "url", "url": "http://10.255.255.1/health"}}
		},
	},
	"GET /api/v1/projects/{project_id}/alert-checks": {},
	"GET /api/v1/projects/{project_id}/alert-checks/{check_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"check_id": c.alertCheck(c.project)}}
		},
		foreign: func(c *authzCall) (map[string]string, string) {
			return map[string]string{"check_id": c.alertCheck(c.m.b)}, "alert_check_not_found"
		},
	},
	"DELETE /api/v1/projects/{project_id}/alert-checks/{check_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"check_id": c.alertCheck(c.project)}}
		},
		foreign: func(c *authzCall) (map[string]string, string) {
			return map[string]string{"check_id": c.alertCheck(c.m.b)}, "alert_check_not_found"
		},
	},
	// A change of a URL check (UI-43), its description, and its Run now.
	"PATCH /api/v1/projects/{project_id}/alert-checks/{check_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"check_id": c.alertCheck(c.project)},
				body: map[string]any{"description": "changed"}}
		},
		foreign: func(c *authzCall) (map[string]string, string) {
			return map[string]string{"check_id": c.alertCheck(c.m.b)}, "alert_check_not_found"
		},
	},
	"POST /api/v1/projects/{project_id}/alert-checks/{check_id}/run": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"check_id": c.alertCheck(c.project)}}
		},
		foreign: func(c *authzCall) (map[string]string, string) {
			return map[string]string{"check_id": c.alertCheck(c.m.b)}, "alert_check_not_found"
		},
	},
	"GET /api/v1/projects/{project_id}/container-sessions": {},
	// A session of the caller, which one with only
	// container_sessions.create may end.
	"DELETE /api/v1/projects/{project_id}/container-sessions/{session_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"session_id": c.containerSession(c.project, c.caller.user)}}
		},
		foreign: func(c *authzCall) (map[string]string, string) {
			return map[string]string{"session_id": c.containerSession(c.m.b, nil)}, "container_session_not_found"
		},
	},

	// Platform playbooks. Only admins change them, and everyone reads them.
	"GET /api/v1/platform-playbooks": {},
	"POST /api/v1/platform-playbooks": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{"name": c.playbookName(), "content": matrixPlatformPlaybook}}
	}},
	"POST /api/v1/platform-playbooks/validate": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"content": matrixPlatformPlaybook}}
	}},
	"GET /api/v1/platform-playbooks/{platform_playbook_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"platform_playbook_id": c.platformPlaybook()}}
	}},
	"PATCH /api/v1/platform-playbooks/{platform_playbook_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{
			params: map[string]string{"platform_playbook_id": c.platformPlaybook()},
			body:   map[string]any{"content": matrixPlatformPlaybook + "# Changed by the authorization matrix.\n"},
		}
	}},
	"DELETE /api/v1/platform-playbooks/{platform_playbook_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"platform_playbook_id": c.platformPlaybook()}}
	}},
	"POST /api/v1/platform-playbooks/{platform_playbook_id}/detach": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"platform_playbook_id": c.gitPlatformPlaybook(false)}}
	}},
	"POST /api/v1/platform-playbooks/{platform_playbook_id}/attach": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"platform_playbook_id": c.gitPlatformPlaybook(true)}}
	}},

	// Platform variables. Only admins read and change them, and a project's
	// variable readers see them in the project.
	"GET /api/v1/platform-variables": {},
	"POST /api/v1/platform-variables": {build: func(c *authzCall) authzRequest {
		return authzRequest{body: map[string]any{
			"name":   c.variableName(),
			"value":  matrixVariableValue,
			"secret": true,
		}}
	}},
	"GET /api/v1/platform-variables/{name}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"name": c.platformVariable()}}
	}},
	"PATCH /api/v1/platform-variables/{name}": {build: func(c *authzCall) authzRequest {
		return authzRequest{
			params: map[string]string{"name": c.platformVariable()},
			body:   map[string]any{"description": "Changed by the authorization matrix."},
		}
	}},
	"DELETE /api/v1/platform-variables/{name}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"name": c.platformVariable()}}
	}},
	"GET /api/v1/projects/{project_id}/platform-variables": {},

	// Built-in playbooks.
	"GET /api/v1/builtin-playbooks": {},
	"GET /api/v1/builtin-playbooks/{key}": {build: func(*authzCall) authzRequest {
		return authzRequest{params: map[string]string{"key": "swarm-cluster"}}
	}},

	// Users.
	"GET /api/v1/users": {},
	"GET /api/v1/users/{user_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"user_id": c.m.bystander.ID}}
	}},
	"PATCH /api/v1/users/{user_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{
			params: map[string]string{"user_id": c.user().ID},
			body:   map[string]any{"display_name": "Renamed by an admin"},
		}
	}},
	"DELETE /api/v1/users/{user_id}": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"user_id": c.user().ID}}
	}},
	"PUT /api/v1/users/{user_id}/platform-roles": {build: func(c *authzCall) authzRequest {
		// A role that the caller may grant, as for members.
		return authzRequest{
			params: map[string]string{"user_id": c.user().ID},
			body:   map[string]any{"role_ids": []string{c.alone(rbac.UsersManage)}},
		}
	}},
	"DELETE /api/v1/users/{user_id}/sessions": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"user_id": c.user().ID}}
	}},
	"DELETE /api/v1/users/{user_id}/mfa": {build: func(c *authzCall) authzRequest {
		u := c.user()
		c.m.enableMFA(c.t, u.ID)
		return authzRequest{params: map[string]string{"user_id": u.ID}}
	}},
	"GET /api/v1/users/{user_id}/tokens": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"user_id": c.m.bystander.ID}}
	}},
	"DELETE /api/v1/users/{user_id}/tokens/{token_id}": {build: func(c *authzCall) authzRequest {
		u := c.user()
		id, _ := c.m.newToken(c.t, u, []rbac.Permission{rbac.ProjectRead}, []*matrixProject{c.m.a})
		return authzRequest{params: map[string]string{"user_id": u.ID, "token_id": id}}
	}},
	"GET /api/v1/users/{user_id}/oidc-links": {build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"user_id": c.m.bystander.ID}}
	}},
	"DELETE /api/v1/users/{user_id}/oidc-links/{link_id}": {build: func(c *authzCall) authzRequest {
		u, link, now := c.user(), ids.New(), store.TimeToDB(time.Now())
		provider := c.oidcProvider()
		c.m.write(c.t, func(ctx context.Context, q *queries.Queries) error {
			_, err := q.CreateOIDCLink(ctx, queries.CreateOIDCLinkParams{
				ID: link, ProviderID: provider, UserID: u.ID, Subject: u.ID, Email: u.Email, CreatedAt: now, LastSignInAt: now,
			})
			return err
		})
		return authzRequest{params: map[string]string{"user_id": u.ID, "link_id": link}}
	}},

	// Events.
	"GET /api/v1/events": {stream: true},

	// Alerts (ALR-01): every signed-in user lists the alerts of the projects
	// that they may read, which the service filters, so an alert that the
	// caller can't see is a 404 for everyone.
	"GET /api/v1/alert-rules":   {},
	"GET /api/v1/alerts":        {},
	"GET /api/v1/alerts/stream": {stream: true},
	"GET /api/v1/alerts/{alert_id}": {
		build: func(*authzCall) authzRequest {
			return authzRequest{params: map[string]string{"alert_id": ids.New()}}
		},
		status: http.StatusNotFound, code: "alert_not_found",
	},

	// The caller's own silences and saved view (ALR-02): every signed-in
	// user has theirs, so a silence that isn't theirs is a 404 for
	// everyone.
	"GET /api/v1/me/alert-silences": {},
	"POST /api/v1/me/alert-silences": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"rule": "cpu", "comment": "the matrix"}}
	}},
	"GET /api/v1/me/alert-silences/{silence_id}": {
		build:  func(*authzCall) authzRequest { return authzRequest{params: map[string]string{"silence_id": ids.New()}} },
		status: http.StatusNotFound, code: "alert_silence_not_found",
	},
	"PATCH /api/v1/me/alert-silences/{silence_id}": {
		build: func(*authzCall) authzRequest {
			return authzRequest{params: map[string]string{"silence_id": ids.New()}, body: map[string]any{"comment": "x"}}
		},
		status: http.StatusNotFound, code: "alert_silence_not_found",
	},
	"DELETE /api/v1/me/alert-silences/{silence_id}": {
		build:  func(*authzCall) authzRequest { return authzRequest{params: map[string]string{"silence_id": ids.New()}} },
		status: http.StatusNotFound, code: "alert_silence_not_found",
	},
	// The caller's own thresholds (ALR-05), as their silences: a threshold
	// that isn't theirs is a 404 for everyone.
	"GET /api/v1/me/alert-thresholds": {},
	"POST /api/v1/me/alert-thresholds": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"rule": "cpu", "above": 100}}
	}},
	"DELETE /api/v1/me/alert-thresholds/{threshold_id}": {
		build: func(*authzCall) authzRequest {
			return authzRequest{params: map[string]string{"threshold_id": ids.New()}}
		},
		status: http.StatusNotFound, code: "alert_threshold_not_found",
	},
	// Notes (NOTE-01): the board lists what the caller may read, and a
	// project's notes, and the platform's, are under their permissions:
	// each call's own note.
	"GET /api/v1/notes":                       {},
	"GET /api/v1/projects/{project_id}/notes": {},
	"POST /api/v1/projects/{project_id}/notes": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"title": "From the matrix", "labels": []string{"matrix"}}}
	}},
	"GET /api/v1/projects/{project_id}/notes/{note_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(c.project, false)}}
		},
		foreign: foreignNote,
	},
	"PATCH /api/v1/projects/{project_id}/notes/{note_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(c.project, false)},
				body: map[string]any{"title": "Changed by the matrix"}}
		},
		foreign: foreignNote,
	},
	"DELETE /api/v1/projects/{project_id}/notes/{note_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(c.project, false)}}
		},
		foreign: foreignNote,
	},
	"POST /api/v1/projects/{project_id}/notes/{note_id}/done": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(c.project, false)},
				body: map[string]any{"comment": "Done by the matrix"}}
		},
		foreign: foreignNote,
	},
	"POST /api/v1/projects/{project_id}/notes/{note_id}/archive": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(c.project, false)}}
		},
		foreign: foreignNote,
	},
	"POST /api/v1/projects/{project_id}/notes/{note_id}/reopen": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(c.project, true)}}
		},
		foreign: foreignNote,
	},
	"GET /api/v1/platform-notes": {},
	"POST /api/v1/platform-notes": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"title": "From the matrix"}}
	}},
	"GET /api/v1/platform-notes/{note_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(nil, false)}}
		},
	},
	"PATCH /api/v1/platform-notes/{note_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(nil, false)},
				body: map[string]any{"title": "Changed by the matrix"}}
		},
	},
	"DELETE /api/v1/platform-notes/{note_id}": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(nil, false)}}
		},
	},
	"POST /api/v1/platform-notes/{note_id}/done": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(nil, false)}}
		},
	},
	"POST /api/v1/platform-notes/{note_id}/archive": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(nil, false)}}
		},
	},
	"POST /api/v1/platform-notes/{note_id}/reopen": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(nil, true)}}
		},
	},
	// A note's timeline (NOTE-03): its own events, and the resources' for
	// those who read the audit log.
	"GET /api/v1/projects/{project_id}/notes/{note_id}/timeline": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(c.project, false)}}
		},
		foreign: foreignNote,
	},
	"GET /api/v1/platform-notes/{note_id}/timeline": {
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"note_id": c.note(nil, false)}}
		},
	},
	"GET /api/v1/me/alert-view": {},
	"PUT /api/v1/me/alert-view": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"severity": "critical"}}
	}},

	// The caller's own notification rules (ALR-03), as their silences:
	// a rule that isn't theirs is a 404 for everyone.
	"GET /api/v1/me/alert-notifications": {},
	"POST /api/v1/me/alert-notifications": {build: func(*authzCall) authzRequest {
		return authzRequest{body: map[string]any{"channel": "email", "on": []string{"fired"}}}
	}},
	"GET /api/v1/me/alert-notifications/{notification_id}": {
		build: func(*authzCall) authzRequest {
			return authzRequest{params: map[string]string{"notification_id": ids.New()}}
		},
		status: http.StatusNotFound, code: "alert_notification_not_found",
	},
	"DELETE /api/v1/me/alert-notifications/{notification_id}": {
		build: func(*authzCall) authzRequest {
			return authzRequest{params: map[string]string{"notification_id": ids.New()}}
		},
		status: http.StatusNotFound, code: "alert_notification_not_found",
	},
	"POST /api/v1/me/alert-notifications/{notification_id}/test": {
		build: func(*authzCall) authzRequest {
			return authzRequest{params: map[string]string{"notification_id": ids.New()}}
		},
		status: http.StatusNotFound, code: "alert_notification_not_found",
	},
}

// foreignResource is the foreign of the operations on a resource: a
// resource of KB.
func foreignResource(c *authzCall) (map[string]string, string) {
	return map[string]string{"resource_id": c.resource(c.m.kb, false)}, "resource_not_found"
}

// configMap is a resource's file: a ConfigMap of the namespace matrix, with
// its name and a value.
func configMap(name, value string) string {
	return "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: " + name + "\n  namespace: matrix\ndata:\n  value: " +
		strconv.Quote(value) + "\n"
}

// foreignNote is the foreign of the operations on a project's note: a note
// of B.
func foreignNote(c *authzCall) (map[string]string, string) {
	return map[string]string{"note_id": c.note(c.m.b, false)}, "note_not_found"
}

// foreignNamespace is the foreign of the operations on a namespace: a
// namespace of KB.
func foreignNamespace(c *authzCall) (map[string]string, string) {
	return map[string]string{"namespace_id": c.namespace(c.m.kb).ID}, "namespace_not_found"
}

// foreignSSHKey is the foreign of the operations on an SSH key: a key of
// B.
func foreignSSHKey(c *authzCall) (map[string]string, string) {
	return map[string]string{"ssh_key_id": c.sshKey(c.m.b)}, "ssh_key_not_found"
}

// foreignServer is the foreign of the operations on a server: a server of
// B.
func foreignServer(c *authzCall) (map[string]string, string) {
	return map[string]string{"server_id": c.server(c.m.b)}, "server_not_found"
}

// serverContainerFixture is the fixture of the operations on a container of
// a bare-metal project's server (P45): of a new server of the project, which
// has no worker, and of one of B, which is a 404 in A.
var serverContainerFixture = fixture{
	status: http.StatusServiceUnavailable, code: "worker_missing",
	build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"server_id": c.server(c.project), "container_id": strings.Repeat("a", 64)}}
	},
	foreign: func(c *authzCall) (map[string]string, string) {
		return map[string]string{"server_id": c.server(c.m.bb), "container_id": strings.Repeat("a", 64)}, "server_not_found"
	},
}

// The fixtures of the operations on a CI connection and on a CI run (P46):
// ones of the call's project, and those of BB, which are a 404 in BA.
var (
	ciConnectionFixture = fixture{
		build: func(c *authzCall) authzRequest {
			id, _ := c.ciConnection(c.project)
			return authzRequest{params: map[string]string{"connection_id": id}}
		},
		foreign: func(c *authzCall) (map[string]string, string) {
			id, _ := c.ciConnection(c.m.bb)
			return map[string]string{"connection_id": id}, "ci_connection_not_found"
		},
	}
	ciConnectionUpdateFixture = fixture{
		build: func(c *authzCall) authzRequest {
			r := ciConnectionFixture.build(c)
			r.body = map[string]any{"forge_url": "https://github.example.com"}
			return r
		},
		foreign: ciConnectionFixture.foreign,
	}
	ciRunFixture = fixture{
		build: func(c *authzCall) authzRequest {
			return authzRequest{params: map[string]string{"run_id": c.ciRun(c.project)}}
		},
		foreign: func(c *authzCall) (map[string]string, string) {
			return map[string]string{"run_id": c.ciRun(c.m.bb)}, "ci_run_not_found"
		},
	}
)

// foreignRegistry is the foreign of the operations on a registry: a
// registry of B.
func foreignRegistry(c *authzCall) (map[string]string, string) {
	return map[string]string{"registry_id": c.registry(c.m.b)}, "registry_not_found"
}

// foreignVariable is the foreign of the operations on a variable: a
// variable of B, whose name no variable of A has.
func foreignVariable(c *authzCall) (map[string]string, string) {
	return map[string]string{"name": c.variable(c.m.b)}, "variable_not_found"
}

// foreignPlaybook is the foreign of the operations on a playbook: a
// playbook of B.
func foreignPlaybook(c *authzCall) (map[string]string, string) {
	return map[string]string{"playbook_id": c.playbook(c.m.b)}, "playbook_not_found"
}

// stackContent is the content of the matrix's stacks' first revisions.
const stackContent = "services:\n  web:\n    image: nginx\n"

// stackName returns a new stack's name.
func stackName() string {
	id := ids.New()
	return "s-" + id[len(id)-12:]
}

// stackFixture is the fixture of the operations on a stack: a new stack
// of the project, and one of B, which is a 404 in A.
var stackFixture = fixture{
	build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"stack_id": c.stack(c.project, false)}}
	},
	foreign: foreignStack,
}

// foreignStack is the foreign of the operations on a stack: a stack of B.
func foreignStack(c *authzCall) (map[string]string, string) {
	return map[string]string{"stack_id": c.stack(c.m.b, false)}, "stack_not_found"
}

// foreignRevision is the foreign of the operations on a revision: revision
// 1 of a stack of B.
func foreignRevision(c *authzCall) (map[string]string, string) {
	return map[string]string{"stack_id": c.stack(c.m.b, false), "number": "1"}, "stack_not_found"
}

// serviceFixture is the fixture of the operations on a service of the
// cluster: the project's service, which the fake orchestrator has, and B's,
// which A's cluster doesn't.
var serviceFixture = fixture{
	build: func(c *authzCall) authzRequest {
		return authzRequest{params: map[string]string{"service_id": matrixServiceID(c.project.id)}}
	},
	foreign: func(c *authzCall) (map[string]string, string) {
		return map[string]string{"service_id": matrixServiceID(c.m.b.id)}, "service_not_found"
	},
}

// matrixServiceID is the ID of the project's one service, in Swarm's
// format.
func matrixServiceID(projectID string) string {
	sum := sha256.Sum256([]byte(projectID))
	return hex.EncodeToString(sum[:])[:25]
}

// matrixOrchestrator answers the views of each project's cluster with one
// service, whose ID is the project's. It deploys nothing.
type matrixOrchestrator struct {
	orchestrator.Orchestrator
}

func (matrixOrchestrator) ClusterHealth(context.Context, string) (orchestrator.ClusterHealth, error) {
	return orchestrator.ClusterHealth{Quorum: true}, nil
}

func (matrixOrchestrator) Nodes(context.Context, string) (orchestrator.NodeList, error) {
	return orchestrator.NodeList{}, nil
}

func (matrixOrchestrator) Stacks(context.Context, string) (orchestrator.StackList, error) {
	return orchestrator.StackList{}, nil
}

func (matrixOrchestrator) Services(_ context.Context, projectID, _ string) (orchestrator.ServiceList, error) {
	return orchestrator.ServiceList{Items: []orchestrator.Service{
		{ID: matrixServiceID(projectID), Name: "web", Mode: "replicated"},
		{ID: matrixStackServiceID(projectID), Name: matrixStackService(projectID), Mode: "replicated"},
	}}, nil
}

func (matrixOrchestrator) Service(_ context.Context, projectID, id string) (orchestrator.ServiceDetail, error) {
	switch id {
	case matrixServiceID(projectID):
		return orchestrator.ServiceDetail{Service: orchestrator.Service{ID: id, Name: "web", Mode: "replicated"}}, nil
	case matrixStackServiceID(projectID):
		return orchestrator.ServiceDetail{
			Service: orchestrator.Service{ID: id, Name: matrixStackService(projectID), Mode: "replicated", Desired: 1},
			Labels: map[string]string{"com.docker.stack.namespace": matrixStack(projectID),
				"com.docker.stack.image": "registry:5000/whoami"},
		}, nil
	}
	return orchestrator.ServiceDetail{}, orchestrator.ErrServiceNotFound
}

// matrixStack is the name of the project's stack that its service with a
// webhook is of (DEP-07), which the matrix creates in A and B.
func matrixStack(projectID string) string {
	return "mx" + matrixServiceID(projectID)[:10]
}

// matrixStackService is the name of the project's service of the stack
// matrixStack, and matrixStackServiceID its ID.
func matrixStackService(projectID string) string {
	return matrixStack(projectID) + "_web"
}

func matrixStackServiceID(projectID string) string {
	return matrixServiceID(projectID + "/stack")
}

func (matrixOrchestrator) Logs(_ context.Context, projectID, id string, _ orchestrator.LogOptions, _ *redact.Set,
	started func(), each func([]orchestrator.LogLine) error) (orchestrator.LogTotals, error) {
	if id != matrixServiceID(projectID) {
		return orchestrator.LogTotals{}, orchestrator.ErrServiceNotFound
	}
	started()
	return orchestrator.LogTotals{Lines: 1}, each([]orchestrator.LogLine{{Stream: "stdout", TaskID: "t1", Text: "hello"}})
}

func (matrixOrchestrator) Tasks(_ context.Context, projectID, id string, _ bool) (orchestrator.TaskList, error) {
	if id != matrixServiceID(projectID) {
		return orchestrator.TaskList{}, orchestrator.ErrServiceNotFound
	}
	return orchestrator.TaskList{}, nil
}

// foreignDeployment is the foreign of the operations on a deployment: a
// deployment of B.
func foreignDeployment(c *authzCall) (map[string]string, string) {
	return map[string]string{"deployment_id": c.deployment(c.m.b, stacks.StatusSucceeded)}, "deployment_not_found"
}

// foreignWorker is the foreign of the operations on a worker: a worker of
// B.
func foreignWorker(c *authzCall) (map[string]string, string) {
	return map[string]string{"worker_id": c.worker(c.m.b)}, "worker_not_found"
}

// foreignRun is the foreign of the operations on a playbook run: a
// finished run of B.
func foreignJob(c *authzCall) (map[string]string, string) {
	return map[string]string{"job_id": c.job(c.m.b)}, "job_not_found"
}

func foreignRun(c *authzCall) (map[string]string, string) {
	return map[string]string{"run_id": c.run(c.m.b)}, "run_not_found"
}

// fixture builds the requests of an operation for the matrix.
type fixture struct {
	// build returns a valid request for the call: one that the operation
	// serves when its caller is allowed to make it. It creates what a
	// request uses up, such as a user to remove or an invite to accept,
	// so that each call has its own. The matrix sets the path parameter
	// project_id to the call's project, unless build sets it. A nil build
	// is a request without parameters, query or body.
	build func(c *authzCall) authzRequest
	// status and code are the status, and the problem's code, of an
	// allowed call that doesn't get a 2xx: a 409 setup_closed for setup.
	// A zero status is any 2xx. A call with a resource of B gets the 404
	// of foreign instead.
	status int
	code   string
	// foreign, for an operation under api.ProjectPath whose path names a
	// resource of the project, returns the path parameters that name a
	// resource of project B in place of the one of A that build names,
	// and the code of the 404 that the call gets in A.
	foreign func(c *authzCall) (params map[string]string, code string)
	// global says why an operation under api.ProjectPath whose path has
	// parameters other than project_id has no foreign: they name
	// resources that belong to no project.
	global string
	// stream says that the operation answers with a stream, which the
	// matrix ends once it starts: an allowed call gets its headers, and
	// what it sends first.
	stream bool
	// also are the project permissions that the operation's service
	// checks besides its x-permission, in order: a caller whom
	// x-permission admits, but who doesn't hold one of them, is refused
	// it, as creating a service's webhook needs deployments.create too.
	also []rbac.Permission
	// token, when it's set, is the outcome of an allowed call by a
	// personal access token: the platform's own, which a token works per
	// project and doesn't see (LATER-01).
	token *outcome
}

// authzRequest is what a fixture builds: a request's path parameters, its
// query and its body, which is sent as JSON unless it's nil.
type authzRequest struct {
	params map[string]string
	query  url.Values
	body   any
}

// operation is an operation of the API, as its OpenAPI document shows it,
// with its x-cluster-type, if it has one (K8S-01).
type operation struct {
	method, path, id, permission, clusterType string
	// sessionOnly is the operation's x-session-only: a personal access
	// token gets a 403 session_required from it (LATER-01).
	sessionOnly bool
}

// key returns the operation's key in the fixtures.
func (o operation) key() string { return o.method + " " + o.path }

// inProject reports whether the operation is a project's, under
// api.ProjectPath.
func (o operation) inProject() bool {
	return o.path == api.ProjectPath || strings.HasPrefix(o.path, api.ProjectPath+"/")
}

// operations returns the operations of doc, by path and then method.
func operations(doc *huma.OpenAPI) []operation {
	var ops []operation
	for _, path := range slices.Sorted(maps.Keys(doc.Paths)) {
		item := doc.Paths[path]
		for _, mo := range []struct {
			method string
			op     *huma.Operation
		}{
			{http.MethodGet, item.Get},
			{http.MethodPut, item.Put},
			{http.MethodPost, item.Post},
			{http.MethodDelete, item.Delete},
			{http.MethodOptions, item.Options},
			{http.MethodHead, item.Head},
			{http.MethodPatch, item.Patch},
			{http.MethodTrace, item.Trace},
		} {
			if mo.op == nil {
				continue
			}
			p, _ := mo.op.Extensions["x-permission"].(string)
			ct, _ := mo.op.Extensions["x-cluster-type"].(string)
			ops = append(ops, operation{method: mo.method, path: path, id: mo.op.OperationID, permission: p, clusterType: ct,
				sessionOnly: api.SessionOnly(mo.op)})
		}
	}
	return ops
}

// pathParam matches a parameter in a path, such as {project_id}.
var pathParam = regexp.MustCompile(`\{([^{}]*)\}`)

// fixtureProblems returns what's wrong with the fixtures of the
// operations: the operations without one, the fixtures of no operation,
// and the project operations whose paths name other resources without
// foreign or global.
func fixtureProblems(ops []operation, fixtures map[string]fixture) []string {
	var problems []string
	keys := map[string]bool{}
	for _, op := range ops {
		keys[op.key()] = true
		f, ok := fixtures[op.key()]
		if !ok {
			problems = append(problems, "missing authz fixture for "+op.key())
			continue
		}
		others := 0
		for _, m := range pathParam.FindAllStringSubmatch(op.path, -1) {
			if m[1] != "project_id" {
				others++
			}
		}
		if op.inProject() && others > 0 && f.foreign == nil && f.global == "" {
			problems = append(problems, "the authz fixture for "+op.key()+
				" needs foreign, a resource of project B in place of A's, or global, why it names none")
		}
	}
	for _, key := range slices.Sorted(maps.Keys(fixtures)) {
		if !keys[key] {
			problems = append(problems, "the authz fixture for "+key+" matches no operation")
		}
	}
	return problems
}

// expand returns path with its parameters replaced by their values.
func expand(path string, params map[string]string) (string, error) {
	var missing []string
	expanded := pathParam.ReplaceAllStringFunc(path, func(p string) string {
		name := p[1 : len(p)-1]
		v := params[name]
		if v == "" {
			missing = append(missing, name)
		}
		return url.PathEscape(v)
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("no value for %s", strings.Join(missing, ", "))
	}
	return expanded, nil
}

// principal is someone who calls the API in the matrix.
type principal struct {
	name string
	// user is the principal's account, or nil for an anonymous caller,
	// a worker or a join token.
	user *users.User
	// kind is a worker's or a join token's, and bearer its credential or
	// its token, which it calls with.
	kind   request.Kind
	bearer string
	// invalid, for a revoked worker or an expired join token, is the
	// code of the 401 that its every call gets.
	invalid string
	// disabled is a user whose account is disabled.
	disabled bool
	// platform are the names of the principal's platform roles. Its
	// project roles are those of the projects' bindings.
	platform []string
	// token, for a personal access token of the admin, is its limits: it
	// calls with bearer, the token (LATER-01).
	token *matrixToken
}

// matrixToken is what a personal access token of the matrix allows: its
// project permissions, in its projects (LATER-01).
type matrixToken struct {
	id          string
	permissions []rbac.Permission
	projects    []*matrixProject
}

// inProject reports whether the token works in the project with the ID.
func (t *matrixToken) inProject(id string) bool {
	return slices.ContainsFunc(t.projects, func(p *matrixProject) bool { return p.id == id })
}

// allows reports whether the token allows the permission in the project.
func (t *matrixToken) allows(p rbac.Permission, project *matrixProject) bool {
	return t.inProject(project.id) && slices.Contains(t.permissions, p)
}

// binding is a project role of a user.
type binding struct {
	user users.User
	role string
}

// matrixProject is a project of the matrix: A or B.
type matrixProject struct {
	label    string
	id, name string
	// bindings are the project's roles, the first one its creator's,
	// owner.
	bindings []binding
	// sshKey is the ID of the project's SSH key that the matrix's servers
	// sign in with.
	sshKey string
}

// rolesOf returns the names of the user's roles in the project.
func (p *matrixProject) rolesOf(u *users.User) []string {
	var roles []string
	for _, b := range p.bindings {
		if u != nil && b.user.ID == u.ID {
			roles = append(roles, b.role)
		}
	}
	return roles
}

// matrix is the world of the authorization matrix, and the API that serves
// it, with the master's services.
type matrix struct {
	w                 *testworld.World
	api               http.Handler
	mfa               *auth.MFA
	oidc              *oidc.Service
	sessions          *auth.Service
	tokens            *pats.Service
	devices           *auth.DeviceLogins
	sshKeys           *sshkeys.Service
	servers           *servers.Service
	registries        *registries.Service
	variables         *variables.Service
	playbooks         *playbooks.Service
	platformPlaybooks *platformplaybooks.Service
	platformVariables *platformvariables.Service
	runs              *playbookruns.Service
	jobs              *jobs.Service
	workers           *workers.Service
	stacks            *stacks.Service
	deployments       *deployments.Service
	monitoring        *monitoring.Service
	webhooks          *webhooks.Service
	namespaces        *namespaces.Service
	resources         *resources.Service
	gitops            *gitops.Service
	ciJobs            *cijobs.Service
	companyDocs       *companydocs.Service
	notes             *notes.Service
	// authenticators are the API's.
	authenticators map[string]api.Authenticator
	// principals are the callers, in the order that they call.
	principals []*principal
	admin      *principal
	// a and b are the projects, of Swarm. A has a member of each default
	// role, and B a second owner, who isn't a principal. ka and kb are
	// Kubernetes projects with A's and B's members: the operations of
	// Kubernetes are called in them, those of Swarm refused in KA, and those
	// of Kubernetes refused in A (K8S-01, K8S-04). ba and bb are the
	// bare-metal ones, for the operations of a server's containers (P45)
	// and of the CI jobs (P46).
	a, b, ka, kb, ba, bb *matrixProject
	// bystander is a user who isn't a principal: the one who signs in,
	// with the password or with a link.
	bystander users.User
	// roleIDs are the IDs of the default roles, by name.
	roleIDs map[string]string
	// held are the permissions of the seeded roles, and of the custom
	// ones that the matrix creates, by name. A built-in role holds every
	// permission of its scope.
	held map[string][]rbac.Permission
	// alone are the custom roles that hold a single permission, by that
	// permission, and holders the users who hold them, the principals
	// called "only <permission>": in A, for a project permission.
	alone   map[rbac.Permission]rbac.Role
	holders map[rbac.Permission]*principal
	// n counts what the matrix names, so that each name, email address
	// and client IP address is new.
	n int
	// calls counts the calls.
	calls int
	// tokens holds the token principals of the matrix, by their names.
	tokenPrincipals map[string]*principal
	// viewer is A's viewer, whose tokens call each operation too: a user
	// who isn't an admin, so that a token's limits meet a role's.
	viewer *principal
}

// newMatrix returns the matrix's world, with the API of newAPI, its
// services built as serve builds them. Passwords are hashed by
// plainHasher.
// enableMFA turns MFA on for the user with the ID, with a new secret, sealed
// as the master seals it, and returns the secret (LATER-05).
func (m *matrix) enableMFA(t *testing.T, userID string) []byte {
	t.Helper()
	seed := totp.NewSecret()
	sealed, err := m.w.Keyring.Seal(t.Context(), encryption.Field{Table: "user_mfa", Column: "seed", RowID: userID}, seed)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	m.write(t, func(ctx context.Context, q *queries.Queries) error {
		if _, err := q.StartMFAEnrollment(ctx, queries.StartMFAEnrollmentParams{
			UserID: userID, PendingSeed: []byte("pending"), PendingExpiresAt: new(store.TimeToDB(now.Add(time.Minute))),
		}); err != nil {
			return err
		}
		_, err := q.ConfirmMFA(ctx, queries.ConfirmMFAParams{
			Seed: sealed, Now: new(store.TimeToDB(now)), Step: totp.Step(now) - 2, UserID: userID,
		})
		return err
	})
	return seed
}

// userAdmin returns the user administration of the matrix, which resets
// users' MFA with m.mfa.
func (m *matrix) userAdmin(sessions *auth.Service, tokens *pats.Service) *useradmin.Service {
	s := useradmin.New(m.w.DB, m.w.RBAC, sessions, tokens, m.w.Audit)
	s.SetMFA(m.mfa)
	s.SetSSO(m.oidc)
	return s
}

func newMatrix(t *testing.T) *matrix {
	t.Helper()
	w := testworld.New(t)
	log := slog.New(slog.DiscardHandler)
	outbox, _ := mailtest.NewOutbox(t, w.DB, w.Keyring, w.Audit)
	renderer, err := mail.NewRenderer("https://lab.example.com")
	if err != nil {
		t.Fatal(err)
	}
	hasher := plainHasher{}
	sessions := auth.New(w.DB, w.Users, w.Audit, hasher, log, auth.Config{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour})
	tokens := pats.New(w.DB, w.RBAC, w.Audit, outbox, renderer, log)
	m := &matrix{
		w:               w,
		mfa:             auth.NewMFA(sessions, w.Keyring, outbox, renderer),
		sessions:        sessions,
		tokens:          tokens,
		tokenPrincipals: map[string]*principal{},
		devices:         auth.NewDeviceLogins(sessions, "https://mylab.example.com"),
		sshKeys:         sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit),
		registries:      registries.New(w.DB, w.RBAC, w.Keyring, w.Audit),
		authenticators:  map[string]api.Authenticator{string(token.Session): sessions, string(token.PAT): tokens},
		roleIDs:         map[string]string{},
		held:            map[string][]rbac.Permission{},
		alone:           map[rbac.Permission]rbac.Role{},
		holders:         map[rbac.Permission]*principal{},
	}
	m.oidc = oidc.New(oidc.Deps{
		DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Sessions: sessions, Audit: w.Audit,
		FrontendURL: "https://mylab.example.com", Log: log,
	})
	m.servers = servers.New(w.DB, w.RBAC, m.sshKeys, w.Audit)
	m.workers = workers.New(w.DB, w.RBAC, m.servers, w.Audit, log)
	m.authenticators[string(token.Join)] = api.AuthenticatorFunc(m.workers.AuthenticateJoinToken)
	m.authenticators[string(token.Worker)] = api.AuthenticatorFunc(m.workers.AuthenticateWorker)
	projectStore := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	m.stacks = stacks.New(w.DB, w.RBAC, projectStore, nil, w.Audit, log, stacks.Config{Retention: time.Hour})
	guards := streams.New(sessions, w.RBAC, nil, log)
	guards.SetTokens(tokens)
	projectStore.AddDeletionHook(guards.ProjectDeleted)
	m.variables = variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, projectStore, m.registries, m.sshKeys)
	m.playbooks = playbooks.New(w.DB, w.RBAC, m.variables, w.Audit)
	m.platformPlaybooks = platformplaybooks.New(w.DB, w.RBAC, w.Audit)
	m.platformVariables = platformvariables.New(w.DB, w.RBAC, w.Keyring, w.Audit, m.variables)
	broker := events.New()
	workerGateway := gateway.New(m.workers, workersapi.NewPublisher(broker), log, gateway.Options{})
	docker := orchestrator.NewDocker(workerGateway, m.servers, buildinfo.Get().Version, log)
	m.resources = resources.New(w.DB, w.RBAC, m.variables, w.Audit, resourcesapi.NewPublisher(broker))
	m.deployments = deployments.New(deployments.Deps{
		DB:            w.DB,
		RBAC:          w.RBAC,
		Projects:      projectStore,
		Stacks:        m.stacks,
		MaskSets:      m.variables,
		Planner:       plan.New(m.variables, m.registries, 0),
		Orchestrators: orchestrator.New(orchestrator.NewSwarm(workerGateway, m.servers, log)),
		// A resource's deploys reach no worker: 503.
		Resources:       m.resources,
		ResourcePlanner: resplan.New(m.resources, m.variables, m.registries, 0),
		Kubernetes:      orchestrator.NewKubernetes(workerGateway, m.servers, log),
		Audit:           w.Audit,
		Publisher:       deploymentsapi.NewPublisher(broker),
		Log:             log,
	})
	m.namespaces = namespaces.New(w.DB, w.RBAC, projectStore, w.Audit, matrixCluster{}, namespacesapi.NewPublisher(broker))
	m.monitoring = monitoring.New(monitoring.Deps{
		RBAC: w.RBAC, Projects: projectStore, Orchestrators: orchestrator.New(matrixOrchestrator{}), Servers: m.servers,
		Workers: m.workers, Connections: workerGateway, StackNames: m.stacks, MaskSets: m.variables,
		// A Kubernetes project's views reach no worker: 503.
		Kubernetes: orchestrator.NewKubernetes(workerGateway, m.servers, log), Namespaces: m.namespaces, Resources: m.resources,
		Log: log,
	})
	// The webhooks find services in the fake orchestrator, and refresh
	// them through the deployments, which no worker serves: 503.
	// The namespaces reach a fake cluster, which does as it's asked: the
	// matrix checks who may ask.
	m.webhooks = webhooks.New(webhooks.Deps{
		DB: w.DB, RBAC: w.RBAC, Projects: projectStore, Stacks: m.stacks, Orchestrators: orchestrator.New(matrixOrchestrator{}),
		Deployments: m.deployments, Audit: w.Audit, PublicURL: &url.URL{Scheme: "https", Host: "mylab.example.com"}, Log: log,
		// A Kubernetes project's workloads reach no worker: 503.
		Kubernetes: orchestrator.NewKubernetes(workerGateway, m.servers, log), Resources: m.resources,
	})
	m.runs = playbookruns.New(playbookruns.Deps{
		DB:                w.DB,
		RBAC:              w.RBAC,
		Projects:          projectStore,
		Playbooks:         m.playbooks,
		PlatformPlaybooks: m.platformPlaybooks,
		Servers:           m.servers,
		SSHKeys:           m.sshKeys,
		Variables:         m.variables,
		Audit:             w.Audit,
		Builtins:          builtins.Default(),
		Executor:          untilCancelled{},
		Publisher:         playbookrunsapi.NewPublisher(broker),
		Log:               log,
	}, playbookruns.Config{MaxDuration: time.Hour, Retention: time.Hour})
	// Before the database closes: the runs in flight end.
	t.Cleanup(func() {
		if err := m.runs.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	// GitOps' syncs run, and end at once (GIT-01).
	m.gitops = gitops.New(gitops.Deps{DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Audit: w.Audit, Log: log}, gitops.Config{})
	m.playbooks.FollowGit(m.gitops)
	m.platformPlaybooks.FollowGit(m.gitops)
	if err := m.gitops.Syncer().Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.gitops.Syncer().Stop(context.Background()) })
	// The company docs (DOC-03), GitOps' handler.
	m.companyDocs = companydocs.New(companydocs.Deps{DB: w.DB, RBAC: w.RBAC, MaskSets: m.variables, Log: log})
	m.companyDocs.Register(m.gitops)
	projectStore.AddDeletionHook(m.companyDocs.ProjectDeleted)
	t.Cleanup(func() { _ = m.companyDocs.Stop(context.Background()) })
	m.notes = notes.New(w.DB, w.RBAC, w.Audit)
	// The jobs (RUN-10), whose loop doesn't run: the matrix calls their
	// operations.
	m.jobs = jobs.New(jobs.Deps{DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Runs: m.runs, Builtins: builtins.Default(),
		Audit: w.Audit, Log: log})
	m.playbooks.AddDeleteGuard(jobs.PlaybookGuard)
	m.platformPlaybooks.AddDeleteGuard(jobs.PlatformPlaybookGuard)
	m.ciJobs = cijobs.New(cijobs.Deps{DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Audit: w.Audit,
		PublicURL: &url.URL{Scheme: "https", Host: "mylab.example.com"}, Publisher: cijobsapi.NewPublisher(broker), Log: log})
	m.api = newAPI(api.Config{
		Version:        "matrix",
		Idempotency:    idempotency.NewStore(w.DB),
		Authenticators: m.authenticators,
	}, log, services{
		setup:             auth.NewSetup(w.DB, w.Users, w.RBAC, w.Audit, hasher),
		auth:              sessions,
		tokens:            tokens,
		links:             auth.NewSignInLinks(sessions, outbox, renderer),
		devices:           m.devices,
		rbac:              w.RBAC,
		projects:          projectStore,
		members:           members.New(w.DB, w.RBAC, w.Audit),
		invites:           invites.New(w.DB, w.RBAC, sessions, w.Audit, outbox, renderer, log),
		users:             m.userAdmin(sessions, tokens),
		mfa:               m.mfa,
		oidc:              m.oidc,
		audit:             auditlog.New(w.Audit, w.RBAC),
		sshKeys:           m.sshKeys,
		servers:           m.servers,
		registries:        m.registries,
		variables:         m.variables,
		playbooks:         m.playbooks,
		platformPlaybooks: m.platformPlaybooks,
		platformVariables: m.platformVariables,
		runs:              m.runs,
		jobs:              m.jobs,
		builtins:          builtins.Default(),
		workers:           m.workers,
		gateway:           workerGateway,
		stacks:            m.stacks,
		deployments:       m.deployments,
		monitoring:        m.monitoring,
		overviews:         m.monitoring.NewOverviews(workerGateway),
		sessions: containersessions.New(containersessions.Deps{
			DB: w.DB, RBAC: w.RBAC, Projects: projectStore, Orchestrators: orchestrator.New(matrixOrchestrator{}),
			NodeWorkers: m.monitoring, Streams: guards, Audit: w.Audit,
			Kubernetes: orchestrator.NewKubernetes(workerGateway, m.servers, log), Namespaces: m.namespaces, Docker: docker,
			Publisher: containersessionsapi.NewPublisher(broker), Log: log,
		}, containersessions.Config{IdleTimeout: time.Minute, MaxDuration: time.Hour, Retention: time.Hour}),
		serverExecs: serverexecs.New(serverexecs.Deps{
			DB: w.DB, RBAC: w.RBAC, Projects: projectStore, Servers: m.servers, Variables: m.variables, Streams: guards,
			Audit: w.Audit, Log: log,
		}, serverexecs.Config{Timeout: time.Minute, Retention: time.Hour}),
		logs: servicelogs.New(servicelogs.Deps{
			RBAC: w.RBAC, Projects: projectStore, Orchestrators: orchestrator.New(matrixOrchestrator{}),
			MaskSets: m.variables, Streams: guards, DownloadMaxBytes: 1 << 20,
			Kubernetes: orchestrator.NewKubernetes(workerGateway, m.servers, log), Docker: docker, Log: log,
		}),
		containers: containers.New(containers.Deps{DB: w.DB, RBAC: w.RBAC, Projects: projectStore, Docker: docker, Audit: w.Audit, Log: log}),
		workerBins: workerbin.New(workerbintest.Dir(t, buildinfo.Get().Version), buildinfo.Get().Version, true, log),
		cliBins:    clibin.New(clibintest.Dir(t, buildinfo.Get().Version), buildinfo.Get().Version, true, log),
		docs:       sitedocs.NewLibrary(log, sitedocs.Values{PublicURL: "https://mylab.example.com", Version: buildinfo.Get().Version}, sitedocs.FixtureSources(buildinfo.Get().Version)...),
		webhooks:   m.webhooks,
		namespaces: m.namespaces,
		resources:  m.resources,
		inventory: inventory.New(inventory.Deps{
			RBAC: w.RBAC, Projects: projectStore, Servers: m.servers, SSHKeys: m.sshKeys, Workers: m.workers,
			Connections: workerGateway, Registries: m.registries, Variables: m.variables, PlatformVariables: m.platformVariables,
			Playbooks: m.playbooks, PlatformPlaybooks: m.platformPlaybooks, Builtins: builtins.Default(), Runs: m.runs,
			Stacks: m.stacks, Deployments: m.deployments, Monitoring: m.monitoring, Webhooks: m.webhooks, Resources: m.resources, Log: log,
		}),
		alerts: alerts.New(alerts.Deps{DB: w.DB, RBAC: w.RBAC, Keyring: w.Keyring, Renderer: renderer, Outbox: outbox,
			Audit: w.Audit, Log: log}, alerts.Config{}),
		gitops:      m.gitops,
		ciJobs:      m.ciJobs,
		companyDocs: m.companyDocs,
		notes:       m.notes,
		broker:      broker,
		streams:     guards,
	})

	for _, name := range []string{
		rbac.AdminRole, rbac.ProjectCreatorRole, rbac.OwnerRole,
		rbac.MaintainerRole, rbac.OperatorRole, rbac.ViewerRole,
	} {
		role, err := w.RBAC.RoleByName(t.Context(), w.DB.Read(), name)
		if err != nil {
			t.Fatal(err)
		}
		m.roleIDs[name] = role.ID
		if role.Kind == rbac.Seeded {
			m.held[name] = role.Permissions
		}
	}

	user := func(name string, platformRoles ...string) *principal {
		u := m.newUser(t, platformRoles...)
		p := &principal{name: name, user: &u, platform: platformRoles}
		m.principals = append(m.principals, p)
		return p
	}
	m.admin = user("admin", rbac.AdminRole)
	user("creator", rbac.ProjectCreatorRole)
	ownerA, maintainerA := user("owner_a"), user("maintainer_a")
	operatorA, viewerA := user("operator_a"), user("viewer_a")
	m.viewer = viewerA
	user("outsider")
	disabled := user("disabled", rbac.AdminRole)
	disabled.disabled = true
	w.SetStatus(t, *disabled.user, users.Disabled)
	m.principals = append(m.principals, &principal{name: "anonymous"})

	m.a = &matrixProject{label: "A", bindings: []binding{
		{*ownerA.user, rbac.OwnerRole},
		{*maintainerA.user, rbac.MaintainerRole},
		{*operatorA.user, rbac.OperatorRole},
		{*viewerA.user, rbac.ViewerRole},
	}}
	m.a.id, m.a.name = m.newProject(t, m.a.bindings)
	m.b = &matrixProject{label: "B", bindings: []binding{{m.newUser(t), rbac.OwnerRole}}}
	m.b.id, m.b.name = m.newProject(t, m.b.bindings)
	m.bystander = m.newUser(t)
	m.a.sshKey = m.newSSHKey(t, m.a)
	// The stacks of the projects' services that have webhooks.
	for _, p := range []*matrixProject{m.a, m.b} {
		if _, _, err := m.stacks.Create(testworld.As(t.Context(), p.bindings[0].user), p.id,
			stacks.NewStack{Name: matrixStack(p.id), Content: stackContent}); err != nil {
			t.Fatal(err)
		}
	}
	m.b.sshKey = m.newSSHKey(t, m.b)
	// Runs target the projects' servers, and resolve the variable that
	// matrixPlaybook references.
	for _, p := range []*matrixProject{m.a, m.b} {
		m.newServer(t, p)
		if _, err := m.variables.Create(testworld.As(t.Context(), p.bindings[0].user), p.id, variables.NewVariable{
			Name: "MATRIX_PLAYBOOK", Secret: true, Value: secret.FromString(matrixVariableValue),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// The workers and the join tokens.
	_, credA := m.newWorker(t, m.a)
	_, credB := m.newWorker(t, m.b)
	revokedID, revokedCred := m.newWorker(t, m.a)
	if err := m.workers.Revoke(testworld.As(t.Context(), m.a.bindings[0].user), m.a.id, revokedID); err != nil {
		t.Fatal(err)
	}
	_, tokA := m.newJoinToken(t, m.a)
	expired, hash := token.New(token.Join)
	m.write(t, func(ctx context.Context, q *queries.Queries) error {
		now := time.Now()
		_, err := q.CreateJoinToken(ctx, queries.CreateJoinTokenParams{
			ID: ids.New(), ProjectID: m.a.id, TokenHash: hash, ExpiresAt: store.TimeToDB(now.Add(-time.Minute)),
			CreatedAt: store.TimeToDB(now.Add(-time.Hour)), CreatedBy: m.a.bindings[0].user.ID,
		})
		return err
	})
	m.principals = append(m.principals,
		&principal{name: "worker_a", kind: request.Worker, bearer: credA},
		&principal{name: "worker_b", kind: request.Worker, bearer: credB},
		&principal{name: "revoked_worker", kind: request.Worker, bearer: revokedCred, invalid: workers.ErrWorkerRevoked.Code},
		&principal{name: "join_token_a", kind: request.JoinToken, bearer: tokA},
		&principal{name: "expired_join_token", kind: request.JoinToken, bearer: string(expired.Reveal()),
			invalid: workers.ErrJoinTokenInvalid.Code},
		// A service's webhook token is a credential of its URL only: as a
		// bearer token, it's a 401 everywhere (DEP-07).
		&principal{name: "webhook_token_a", bearer: m.newWebhookToken(t, m.a), invalid: "unauthenticated"},
	)
	// Personal access tokens that ended are a 401 everywhere (LATER-01):
	// an expired one with token_expired, and a revoked one as any invalid
	// bearer token.
	_, expiredPAT := m.newTokenUntil(t, *m.admin.user, []rbac.Permission{rbac.ProjectRead}, []*matrixProject{m.a},
		time.Now().Add(-time.Minute))
	revokedID, revokedPAT := m.newToken(t, *m.admin.user, []rbac.Permission{rbac.ProjectRead}, []*matrixProject{m.a})
	m.write(t, func(ctx context.Context, q *queries.Queries) error {
		_, err := q.RevokePersonalAccessToken(ctx, queries.RevokePersonalAccessTokenParams{
			Now: store.TimeToDB(time.Now()), Reason: string(pats.ReasonRevokedByUser), ID: revokedID, UserID: m.admin.user.ID,
		})
		return err
	})
	m.principals = append(m.principals,
		&principal{name: "expired_token", bearer: expiredPAT, invalid: "token_expired"},
		&principal{name: "revoked_token", bearer: revokedPAT, invalid: "unauthenticated"},
	)
	return m
}

// newJoinToken creates a join token in the project, as its creator, and
// returns its ID and its token.
func (m *matrix) newJoinToken(t *testing.T, p *matrixProject) (id, tok string) {
	t.Helper()
	jt, v, err := m.workers.CreateJoinToken(testworld.As(t.Context(), p.bindings[0].user), p.id, workers.NewJoinToken{
		Description: "matrix",
	})
	if err != nil {
		t.Fatal(err)
	}
	return jt.ID, string(v.Reveal())
}

// registration returns the registration of a worker for the server.
func registration(s servers.Server) workers.Registration {
	return workers.Registration{
		ServerID: s.ID, Hostname: s.Name, OS: "linux", Arch: "amd64", WorkerVersion: "1.0.0",
		HostKeys: []string{s.HostKey.PublicKey + " root@" + s.Name},
	}
}

// newWorker registers a worker for a new server of the project, with a new
// join token, and returns the worker's ID and its credential.
func (m *matrix) newWorker(t *testing.T, p *matrixProject) (id, cred string) {
	t.Helper()
	s, _ := m.newServer(t, p)
	tokID, _ := m.newJoinToken(t, p)
	ctx := testworld.AsPrincipal(t.Context(), request.Principal{Kind: request.JoinToken, ID: tokID, ProjectID: p.id})
	w, v, err := m.workers.Register(ctx, registration(s))
	if err != nil {
		t.Fatal(err)
	}
	return w.ID, string(v.Reveal())
}

// untilCancelled is the matrix's runner: it runs each run until it's
// cancelled, and writes no output.
type untilCancelled struct{}

func (untilCancelled) Check() error { return nil }

func (untilCancelled) Run(ctx context.Context, job runner.Job, _ io.Writer) runner.Result {
	if job.Started != nil {
		job.Started()
	}
	<-ctx.Done()
	return runner.Result{ExitCode: -1, Cancelled: true}
}

// newRun starts a run of a new playbook in the project, as its creator,
// once the project's run in flight, if any, is cancelled, and returns its
// ID. The run is running until someone cancels it.
func (m *matrix) newRun(t *testing.T, p *matrixProject) string {
	t.Helper()
	m.idle(t, p)
	r, err := m.runs.Create(testworld.As(t.Context(), p.bindings[0].user), p.id, playbookruns.NewRun{
		PlaybookID: m.newPlaybook(t, p),
	})
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// idle cancels the project's run that's queued or running, if any, as the
// project's creator, and waits until it has finished.
func (m *matrix) idle(t *testing.T, p *matrixProject) {
	t.Helper()
	active, err := m.w.DB.Read().ActivePlaybookRunIDs(t.Context(), p.id)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range active {
		// A run that a call cancelled may finish between the list and
		// this cancel: it's idle then.
		if _, err := m.runs.Cancel(testworld.As(t.Context(), p.bindings[0].user), p.id, id); err != nil &&
			!errors.Is(err, playbookruns.ErrFinished) {
			t.Fatal(err)
		}
		for start := time.Now(); ; time.Sleep(time.Millisecond) {
			st, err := m.w.DB.Read().GetPlaybookRunState(t.Context(),
				queries.GetPlaybookRunStateParams{ProjectID: p.id, ID: id})
			if err != nil {
				t.Fatal(err)
			}
			if playbookruns.Status(st.Status).Finished() {
				break
			}
			if time.Since(start) > 10*time.Second {
				t.Fatalf("the run %s is still %s, 10s after it was cancelled", id, st.Status)
			}
		}
	}
}

// newUser returns a new active user, whose password is matrixPassword, who
// holds the platform roles.
func (m *matrix) newUser(t *testing.T, platformRoles ...string) users.User {
	t.Helper()
	u := m.w.User(t, platformRoles...)
	hash, err := plainHasher{}.Hash(t.Context(), secret.FromString(matrixPassword))
	if err != nil {
		t.Fatal(err)
	}
	m.write(t, func(ctx context.Context, q *queries.Queries) error {
		return m.w.Users.SetPassword(ctx, q, u.ID, hash)
	})
	return u
}

// newProject creates a project with the bindings, the first one its
// creator's, owner, and returns its ID and name.
func (m *matrix) newProject(t *testing.T, bindings []binding) (id, name string) {
	t.Helper()
	id = m.w.Project(t, bindings[0].user)
	for _, b := range bindings[1:] {
		m.w.Bind(t, id, b.user, b.role)
	}
	p, err := m.w.DB.Read().GetProject(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return id, p.Name
}

// newWebhookToken creates, or rotates, the webhook of the project's
// service of matrixStack, as its creator, and returns its token, from its
// URL.
func (m *matrix) newWebhookToken(t *testing.T, p *matrixProject) string {
	t.Helper()
	c, err := m.webhooks.Create(testworld.As(t.Context(), p.bindings[0].user), p.id, webhooks.Target{Service: matrixStackService(p.id)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.URL.Wipe()
	u := string(c.URL.Reveal())
	return u[strings.LastIndexByte(u, '/')+1:]
}

// matrixWorkload names the workload of the matrix's Kubernetes calls,
// which no cluster has.
func matrixWorkload() map[string]string {
	return map[string]string{"namespace": "shop", "kind": "deployment", "name": "web"}
}

// newWorkloadWebhookToken stores a webhook token of the matrix's workload
// in the project, replacing its last one, as no cluster can be asked for
// the workload, and returns the token.
func (m *matrix) newWorkloadWebhookToken(t *testing.T, p *matrixProject) string {
	t.Helper()
	tok, hash := token.New(token.Webhook)
	defer tok.Wipe()
	err := m.w.DB.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		w := matrixWorkload()
		ns, kind, name := w["namespace"], w["kind"], w["name"]
		_, err := q.DeleteWorkloadWebhookToken(ctx, queries.DeleteWorkloadWebhookTokenParams{ProjectID: p.id,
			Namespace: &ns, WorkloadKind: &kind, WorkloadName: &name})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = q.CreateWebhookToken(ctx, queries.CreateWebhookTokenParams{ID: ids.New(), ProjectID: p.id,
			Namespace: &ns, WorkloadKind: &kind, WorkloadName: &name, TokenHash: hash,
			CreatedAt: store.TimeToDB(time.Now()), CreatedBy: p.bindings[0].user.ID})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(tok.Reveal())
}

// newSSHKey generates an SSH key in the project, as its creator, and returns
// its ID.
func (m *matrix) newSSHKey(t *testing.T, p *matrixProject) string {
	t.Helper()
	k, err := m.sshKeys.Create(testworld.As(t.Context(), p.bindings[0].user), p.id, sshkeys.NewKey{
		Name:     fmt.Sprintf("matrix-%d", m.next()),
		Generate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return k.ID
}

// newHost starts an SSH server, which lets every key sign in as any user,
// until the test ends.
func newHost(t *testing.T) *sshtest.Server {
	t.Helper()
	h := sshtest.Start(t)
	h.AuthorizeAny()
	return h
}

// newServer creates a server in the project, as its creator, on a new
// host, which runs until the test ends, and returns the server and its
// host.
func (m *matrix) newServer(t *testing.T, p *matrixProject) (servers.Server, *sshtest.Server) {
	t.Helper()
	h := newHost(t)
	s, err := m.servers.Create(testworld.As(t.Context(), p.bindings[0].user), p.id, servers.NewServer{
		Name: fmt.Sprintf("matrix-%d", m.next()),
		Connection: servers.Connection{
			Address: h.Address(), Port: h.Port(), SSHUser: "root", SSHKeyID: p.sshKey,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, h
}

// registryURL returns the http:// URL of a registry on a new loopback
// address, which no registry of the matrix has: a test of the registry
// connects to none.
func (m *matrix) registryURL() string {
	n := m.next()
	return fmt.Sprintf("http://127.%d.%d.%d:5000", n>>16&0xff, n>>8&0xff, n&0xff)
}

// newRegistry creates a registry in the project, as its creator, on a new
// loopback address, and returns its ID.
func (m *matrix) newRegistry(t *testing.T, p *matrixProject) string {
	t.Helper()
	r, err := m.registries.Create(testworld.As(t.Context(), p.bindings[0].user), p.id, registries.NewRegistry{
		Name:     fmt.Sprintf("matrix-%d", m.next()),
		URL:      m.registryURL(),
		Username: "matrix",
		Password: secret.FromString(matrixRegistryPassword),
	})
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// newVariable creates a secret variable in the project, as its creator,
// whose value is matrixVariableValue, and returns its name, which no other
// variable has.
func (m *matrix) newVariable(t *testing.T, p *matrixProject) string {
	t.Helper()
	v, err := m.variables.Create(testworld.As(t.Context(), p.bindings[0].user), p.id, variables.NewVariable{
		Name:   fmt.Sprintf("MATRIX_%d", m.next()),
		Secret: true,
		Value:  secret.FromString(matrixVariableValue),
	})
	if err != nil {
		t.Fatal(err)
	}
	return v.Name
}

// newPlaybook creates a playbook in the project, as its creator, whose
// content is matrixPlaybook, and returns its ID.
func (m *matrix) newPlaybook(t *testing.T, p *matrixProject) string {
	t.Helper()
	pb, err := m.playbooks.Create(testworld.As(t.Context(), p.bindings[0].user), p.id, playbooks.NewPlaybook{
		Name:    fmt.Sprintf("matrix-%d", m.next()),
		Content: matrixPlaybook,
	})
	if err != nil {
		t.Fatal(err)
	}
	return pb.ID
}

// newPlatformPlaybook creates a platform playbook, as the admin, whose
// content is matrixPlatformPlaybook, and returns its ID.
func (m *matrix) newPlatformPlaybook(t *testing.T) string {
	t.Helper()
	pb, err := m.platformPlaybooks.Create(testworld.As(t.Context(), *m.admin.user), platformplaybooks.NewPlaybook{
		Name:    fmt.Sprintf("matrix-%d", m.next()),
		Content: matrixPlatformPlaybook,
	})
	if err != nil {
		t.Fatal(err)
	}
	return pb.ID
}

// newPlatformVariable creates a secret platform variable, as the admin,
// whose value is matrixVariableValue, and returns its name, which no other
// variable has.
func (m *matrix) newPlatformVariable(t *testing.T) string {
	t.Helper()
	v, err := m.platformVariables.Create(testworld.As(t.Context(), *m.admin.user), platformvariables.NewVariable{
		NewVariable: variables.NewVariable{
			Name:   fmt.Sprintf("MATRIX_%d", m.next()),
			Secret: true,
			Value:  secret.FromString(matrixVariableValue),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return v.Name
}

// write runs fn in a write transaction, and fails the test when it fails.
func (m *matrix) write(t *testing.T, fn func(ctx context.Context, q *queries.Queries) error) {
	t.Helper()
	if err := m.w.DB.WriteTx(t.Context(), fn); err != nil {
		t.Fatal(err)
	}
	m.w.RBAC.Invalidate()
}

// newSession returns the token and the ID of a new session of the user.
func (m *matrix) newSession(t *testing.T, u users.User) (tok, id string) {
	t.Helper()
	m.write(t, func(ctx context.Context, q *queries.Queries) error {
		v, s, err := m.sessions.CreateSession(ctx, q, u.ID, auth.MethodPassword)
		tok, id = string(v.Reveal()), s.ID
		return err
	})
	return tok, id
}

// newToken creates a personal access token of the user that allows the
// permissions in the projects, and expires in a day: in the database, past
// the limit of active tokens, which the matrix exceeds. It returns the
// token's ID and the token.
func (m *matrix) newToken(t *testing.T, u users.User, perms []rbac.Permission, projects []*matrixProject) (id, tok string) {
	t.Helper()
	return m.newTokenUntil(t, u, perms, projects, time.Now().Add(24*time.Hour))
}

// newTokenUntil is newToken, of a token that expires at the time.
func (m *matrix) newTokenUntil(t *testing.T, u users.User, perms []rbac.Permission, projects []*matrixProject,
	expires time.Time) (id, tok string) {
	t.Helper()
	names := make([]string, len(perms))
	for i, p := range perms {
		names[i] = string(p)
	}
	slices.Sort(names)
	permsJSON, err := json.Marshal(slices.Compact(names))
	if err != nil {
		t.Fatal(err)
	}
	projectIDs := make([]string, len(projects))
	for i, p := range projects {
		projectIDs[i] = p.id
	}
	slices.Sort(projectIDs)
	projectsJSON, err := json.Marshal(projectIDs)
	if err != nil {
		t.Fatal(err)
	}
	v, hash := token.New(token.PAT)
	id = ids.New()
	now := time.Now()
	m.write(t, func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreatePersonalAccessToken(ctx, queries.CreatePersonalAccessTokenParams{
			ID: id, UserID: u.ID, Name: fmt.Sprintf("matrix-%d", m.next()), TokenHash: hash, Permissions: string(permsJSON),
			ProjectIDs: string(projectsJSON), ExpiresAt: store.TimeToDB(expires), CreatedAt: store.TimeToDB(now.Add(-time.Hour)),
		})
		return err
	})
	return id, string(v.Reveal())
}

// tokenCallers returns the personal access tokens that call the operation
// besides the other principals (LATER-01). Each works per project, in some
// of the matrix's projects, and holds project permissions alone. For a
// project permission: an admin's that allows it, with those that the
// operation's service checks too, in every project; an admin's that allows
// another permission of the project scope; an admin's that allows it in
// the other project of the call only, which is a 404 in its home; and A's
// viewer's that allows it in A and KA, so that a token's limits meet a
// role's. Any other operation gets an admin's and the viewer's tokens of
// project.read: a platform permission is a 403 for every token.
func (m *matrix) tokenCallers(t *testing.T, op operation, f fixture) []*principal {
	t.Helper()
	all := []*matrixProject{m.a, m.b, m.ka, m.kb, m.ba, m.bb}
	viewerProjects := []*matrixProject{m.a, m.ka, m.ba}
	def, ok := rbac.Lookup(rbac.Permission(op.permission))
	if !ok || def.Scope == rbac.ScopePlatform {
		read := []rbac.Permission{rbac.ProjectRead}
		return []*principal{
			m.tokenPrincipal(t, "a token of project.read", m.admin, read, all),
			m.tokenPrincipal(t, "viewer_a's token of project.read", m.viewer, read, viewerProjects),
		}
	}
	with := append([]rbac.Permission{def.Name}, f.also...)
	var other rbac.Permission
	for _, p := range rbac.InScope(rbac.ScopeProject) {
		if !slices.Contains(with, p) {
			other = p
			break
		}
	}
	away := m.b
	switch op.clusterType {
	case api.ClusterKubernetes:
		away = m.kb
	case api.ClusterBareMetal:
		away = m.bb
	}
	return []*principal{
		m.tokenPrincipal(t, "a token of "+string(def.Name), m.admin, with, all),
		m.tokenPrincipal(t, "a token of "+string(other)+" alone", m.admin, []rbac.Permission{other}, all),
		m.tokenPrincipal(t, "a token of "+string(def.Name)+" in "+away.label, m.admin, with, []*matrixProject{away}),
		m.tokenPrincipal(t, "viewer_a's token of "+string(def.Name), m.viewer, with, viewerProjects),
	}
}

// tokenPrincipal returns the principal called name, a personal access token
// of a user like owner, an admin or A's viewer, that allows the permissions
// in the projects, creating it the first time.
func (m *matrix) tokenPrincipal(t *testing.T, name string, owner *principal, perms []rbac.Permission,
	projects []*matrixProject) *principal {
	t.Helper()
	if p, ok := m.tokenPrincipals[name]; ok {
		return p
	}
	// A user of its own, as its owner is: the rate limits of a principal
	// are its user's, which their tokens share.
	u, platform := *owner.user, owner.platform
	switch {
	case slices.Contains(platform, rbac.AdminRole):
		u = m.newUser(t, rbac.AdminRole)
	case owner == m.viewer:
		u = m.newUser(t)
		for _, project := range []*matrixProject{m.a, m.ka, m.ba} {
			m.w.Bind(t, project.id, u, rbac.ViewerRole)
			project.bindings = append(project.bindings, binding{u, rbac.ViewerRole})
		}
	}
	id, tok := m.newToken(t, u, perms, projects)
	p := &principal{name: name, user: &u, platform: platform, bearer: tok,
		token: &matrixToken{id: id, permissions: perms, projects: projects}}
	m.tokenPrincipals[name] = p
	return p
}

// next returns a number that the matrix didn't return before.
func (m *matrix) next() int {
	m.n++
	return m.n
}

// roleAlone returns the custom role, of the permission's scope, that holds
// the permission and no other.
func (m *matrix) roleAlone(t *testing.T, p rbac.Permission) rbac.Role {
	t.Helper()
	if r, ok := m.alone[p]; ok {
		return r
	}
	def, ok := rbac.Lookup(p)
	if !ok {
		t.Fatalf("no permission %q in the catalog", p)
	}
	r := m.w.Role(t, def.Scope, p)
	m.alone[p], m.held[r.Name] = r, r.Permissions
	return r
}

// holder returns the principal who holds the permission and no other,
// called "only <permission>", with the role of roleAlone: as a platform
// role, or in A. A restricted permission has none, since no role but
// admin may hold it.
//
// The holder of an operation's permission calls it besides the other
// principals. That the call succeeds shows that the operation checks that
// permission and no other one, even where every other principal who holds
// the one holds the other too.
func (m *matrix) holder(t *testing.T, p rbac.Permission) *principal {
	t.Helper()
	if h, ok := m.holders[p]; ok {
		return h
	}
	def, ok := rbac.Lookup(p)
	if !ok || def.Restricted {
		m.holders[p] = nil
		return nil
	}
	r := m.roleAlone(t, p)
	h := &principal{name: "only " + string(p)}
	if def.Scope == rbac.ScopePlatform {
		u := m.newUser(t, r.Name)
		h.user, h.platform = &u, []string{r.Name}
	} else {
		u := m.newUser(t)
		m.w.Bind(t, m.a.id, u, r.Name)
		m.a.bindings = append(m.a.bindings, binding{u, r.Name})
		h.user = &u
	}
	m.holders[p] = h
	return h
}

// authzCall is a call of the matrix, for which a fixture builds a request.
type authzCall struct {
	t *testing.T
	m *matrix
	// caller is the principal who makes the call.
	caller *principal
	// project is the project whose path the call takes, A or B.
	project *matrixProject
}

// email returns a new email address, which no user has.
func (c *authzCall) email() string {
	return fmt.Sprintf("matrix%d@mylab.test", c.m.next())
}

// roleName returns a new role name, which no role has.
func (c *authzCall) roleName() string {
	return fmt.Sprintf("matrix-%d", c.m.next())
}

// user returns a new user.
func (c *authzCall) user() users.User {
	return c.m.newUser(c.t)
}

// member returns a new user who is a member of the project, with the role
// that holds members.manage alone.
func (c *authzCall) member(p *matrixProject) users.User {
	u := c.m.newUser(c.t)
	c.m.w.Bind(c.t, p.id, u, c.m.roleAlone(c.t, rbac.MembersManage).Name)
	return u
}

// alone returns the ID of the custom role that holds the permission and no
// other: a role that every caller who holds the permission may grant and
// revoke (DESIGN §7.3).
func (c *authzCall) alone(p rbac.Permission) string {
	return c.m.roleAlone(c.t, p).ID
}

// clone creates a project with the bindings of the call's project, and
// returns its ID and name.
func (c *authzCall) clone() (id, name string) {
	return c.m.newProject(c.t, c.project.bindings)
}

// sshKeyName returns a new SSH key name, which no key has.
func (c *authzCall) sshKeyName() string {
	return fmt.Sprintf("matrix-%d", c.m.next())
}

// namespace returns a new namespace of the project, which its owner
// creates.
func (c *authzCall) namespace(p *matrixProject) namespaces.Namespace {
	c.t.Helper()
	ns, err := c.m.namespaces.Create(testworld.As(c.t.Context(), p.bindings[0].user), p.id,
		namespaces.NewNamespace{Name: fmt.Sprintf("matrix-%d", c.m.next())})
	if err != nil {
		c.t.Fatal(err)
	}
	return ns
}

// resource returns the ID of a new resource of the project, which its
// owner creates, with a second revision when twice is true.
func (c *authzCall) resource(p *matrixProject, twice bool) string {
	c.t.Helper()
	id, _ := c.newResource(p, twice)
	return id
}

// namedResource returns the ID and the name of a new resource of the
// project.
func (c *authzCall) namedResource(p *matrixProject) (string, string) {
	c.t.Helper()
	return c.newResource(p, false)
}

// newResource returns the ID and the name of a new resource of the
// project, with a second revision when twice is set.
func (c *authzCall) newResource(p *matrixProject, twice bool) (string, string) {
	c.t.Helper()
	name := fmt.Sprintf("matrix-%d", c.m.next())
	owner := testworld.As(c.t.Context(), p.bindings[0].user)
	r, _, _, err := c.m.resources.Create(owner, p.id, resources.NewResource{Name: name, Content: configMap(name, "1")})
	if err != nil {
		c.t.Fatal(err)
	}
	if twice {
		if _, err := c.m.resources.AddRevision(owner, p.id, r.ID, resources.NewRevision{Content: configMap(name, "2"),
			BaseRevision: 1}); err != nil {
			c.t.Fatal(err)
		}
	}
	return r.ID, name
}

// matrixCluster is the namespaces' fake cluster, which does as it's asked.
type matrixCluster struct{}

func (matrixCluster) Create(context.Context, string, protocol.KubeNamespaceSpec) (bool, error) {
	return true, nil
}
func (matrixCluster) Delete(context.Context, string, protocol.KubeNamespaceSpec) (bool, error) {
	return true, nil
}
func (matrixCluster) Namespaces(context.Context, string) (map[string]string, error) { return nil, nil }

// sshKey returns the ID of a new SSH key of the project.
func (c *authzCall) sshKey(p *matrixProject) string {
	return c.m.newSSHKey(c.t, p)
}

// connection returns the fields of a request that connects to a new host,
// as root, with the SSH key of the call's project.
func (c *authzCall) connection() map[string]any {
	h := newHost(c.t)
	return map[string]any{"address": h.Address(), "port": h.Port(), "ssh_user": "root", "ssh_key_id": c.project.sshKey}
}

// serverName returns a new server name, which no server has.
func (c *authzCall) serverName() string {
	return fmt.Sprintf("matrix-%d", c.m.next())
}

// server returns the ID of a new server of the project.
func (c *authzCall) server(p *matrixProject) string {
	s, _ := c.m.newServer(c.t, p)
	return s.ID
}

// pendingHostKey returns the ID of a new server of the call's project,
// whose host presented a new host key to a ping, and the fingerprint of
// that key, which waits to be accepted.
func (c *authzCall) pendingHostKey() (id, fingerprint string) {
	s, h := c.m.newServer(c.t, c.project)
	key := sshtest.NewHostKey(c.t, ssh.KeyAlgoED25519)
	h.SetHostKeys(key)
	r, err := c.m.servers.Ping(testworld.As(c.t.Context(), c.project.bindings[0].user), c.project.id, s.ID)
	if err != nil || r.Error == nil || r.Error.Code != servers.ProbeHostKeyChanged {
		c.t.Fatalf("pinging the server once its host key changed = %+v, %v; want %s", r, err, servers.ProbeHostKeyChanged)
	}
	return s.ID, ssh.FingerprintSHA256(key.PublicKey())
}

// registryName returns a new registry name, which no registry has.
func (c *authzCall) registryName() string {
	return fmt.Sprintf("matrix-%d", c.m.next())
}

// credentials returns the fields of a request with the credentials of a
// registry on a new loopback address.
func (c *authzCall) credentials() map[string]any {
	return map[string]any{"url": c.m.registryURL(), "username": "matrix", "password": matrixRegistryPassword}
}

// registry returns the ID of a new registry of the project.
func (c *authzCall) registry(p *matrixProject) string {
	return c.m.newRegistry(c.t, p)
}

// variableName returns a new variable name, which no variable has.
func (c *authzCall) variableName() string {
	return fmt.Sprintf("MATRIX_%d", c.m.next())
}

// variable returns the name of a new variable of the project.
func (c *authzCall) variable(p *matrixProject) string {
	return c.m.newVariable(c.t, p)
}

// playbookName returns a new playbook name, which no playbook has.
func (c *authzCall) playbookName() string {
	return fmt.Sprintf("matrix-%d", c.m.next())
}

// playbook returns the ID of a new playbook of the project.
func (c *authzCall) playbook(p *matrixProject) string {
	return c.m.newPlaybook(c.t, p)
}

// platformVariable returns the name of a new platform variable.
func (c *authzCall) platformVariable() string {
	return c.m.newPlatformVariable(c.t)
}

// platformPlaybook returns the ID of a new platform playbook.
func (c *authzCall) platformPlaybook() string {
	return c.m.newPlatformPlaybook(c.t)
}

// run returns the ID of a new run of the project, which finished: it was
// cancelled.
func (c *authzCall) run(p *matrixProject) string {
	id := c.m.newRun(c.t, p)
	c.m.idle(c.t, p)
	return id
}

// stack returns the ID of a new stack of the project, created by its
// owner, with a second revision when second is set.
func (c *authzCall) stack(p *matrixProject, second bool) string {
	c.t.Helper()
	ctx := testworld.As(c.t.Context(), p.bindings[0].user)
	st, _, err := c.m.stacks.Create(ctx, p.id, stacks.NewStack{Name: stackName(), Content: stackContent})
	if err != nil {
		c.t.Fatal(err)
	}
	if second {
		if _, err := c.m.stacks.AddRevision(ctx, p.id, st.ID, stacks.NewRevision{Content: stackContent + "# 2\n"}); err != nil {
			c.t.Fatal(err)
		}
	}
	return st.ID
}

// namedStack returns the ID and the name of a new stack of the project,
// created by its owner.
func (c *authzCall) namedStack(p *matrixProject) (string, string) {
	c.t.Helper()
	ctx := testworld.As(c.t.Context(), p.bindings[0].user)
	name := stackName()
	st, _, err := c.m.stacks.Create(ctx, p.id, stacks.NewStack{Name: name, Content: stackContent})
	if err != nil {
		c.t.Fatal(err)
	}
	return st.ID, name
}

// deployment returns the ID of a deployment of a new stack of the project,
// queued, or finished with the status, which the matrix stores as the
// deployments' service would.
func (c *authzCall) deployment(p *matrixProject, status string) string {
	c.t.Helper()
	stackID := c.stack(p, false)
	id := ids.New()
	err := c.m.w.DB.WriteTx(c.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		latest, err := q.LatestStackRevision(ctx, queries.LatestStackRevisionParams{ProjectID: p.id, StackID: stackID})
		if err != nil {
			return err
		}
		now := store.TimeToDB(time.Now())
		_, err = q.CreateStackDeployment(ctx, queries.CreateStackDeploymentParams{
			ID: id, ProjectID: p.id, StackID: &stackID, Action: stacks.ActionDeploy, RevisionID: &latest.ID,
			Trigger: deployments.TriggerAPI, VariablesUsed: "[]", TimeoutSeconds: 900, CreatedAt: now,
			CreatedBy: &p.bindings[0].user.ID,
		})
		if err != nil || status == stacks.StatusQueued {
			return err
		}
		_, err = q.FinishStackDeployment(ctx, queries.FinishStackDeploymentParams{
			ProjectID: p.id, ID: id, Status: status, FinishedAt: &now,
		})
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

// containerSession returns the ID of a new ended session of the project,
// of the user, or of the project's first member.
func (c *authzCall) containerSession(p *matrixProject, u *users.User) string {
	c.t.Helper()
	userID := p.bindings[0].user.ID
	if u != nil {
		userID = u.ID
	}
	id := ids.New()
	err := c.m.w.DB.WriteTx(c.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		now := store.TimeToDB(time.Now())
		err := q.InsertContainerSession(ctx, queries.InsertContainerSessionParams{
			ID: id, ProjectID: p.id, UserID: userID, ServiceID: new(matrixServiceID(p.id)), ServiceName: new("web"),
			TaskID: new(matrixServiceID(p.id)), NodeID: new("node"), ContainerID: new(strings.Repeat("a", 64)),
			Program: "sh", Tty: 1, StartedAt: now,
		})
		if err != nil {
			return err
		}
		_, err = q.EndContainerSession(ctx, queries.EndContainerSessionParams{
			ProjectID: p.id, ID: id, EndedAt: &now, EndReason: new("exited"), ExitCode: new(int64(0)),
		})
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

// serverExec returns the ID of a new command that ended on the servers of
// the project, run by the user, or by the project's creator when u is nil.
func (c *authzCall) serverExec(p *matrixProject, u *users.User) string {
	c.t.Helper()
	userID := p.bindings[0].user.ID
	if u != nil {
		userID = u.ID
	}
	id := ids.New()
	err := c.m.w.DB.WriteTx(c.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		now := store.TimeToDB(time.Now())
		err := q.InsertServerExec(ctx, queries.InsertServerExecParams{
			ID: id, ProjectID: p.id, UserID: userID, Command: "true", TimeoutSeconds: 300, StartedAt: now,
		})
		if err != nil {
			return err
		}
		_, err = q.EndServerExec(ctx, queries.EndServerExecParams{ProjectID: p.id, ID: id, EndedAt: &now, EndReason: new("finished")})
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

// alertCheck returns the ID of a new URL check of the project (ALR-04).
func (c *authzCall) alertCheck(p *matrixProject) string {
	c.t.Helper()
	id := ids.New()
	err := c.m.w.DB.WriteTx(c.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		now := store.TimeToDB(time.Now())
		return q.CreateAlertCheck(ctx, queries.CreateAlertCheckParams{
			ID: id, ProjectID: p.id, Name: "c-" + strings.ReplaceAll(id[24:], "-", ""), Kind: "url", Method: new("GET"),
			Url: new("http://10.255.255.1/health"), ExpectedStatus: new(int64(200)), TimeoutSeconds: 10,
			IntervalSeconds: 60, Severity: "warning", NextRunAt: now + int64(time.Hour/time.Millisecond),
			CreatedBy: p.bindings[0].user.ID, CreatedAt: now,
		})
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

// jobName returns a new job name, which no job has.
func (c *authzCall) jobName() string {
	return fmt.Sprintf("matrix-%d", c.m.next())
}

// job returns the ID of a new job of the project (RUN-10), which runs a
// new playbook of the project, owned by the project's creator, paused, so
// that it never fires.
func (c *authzCall) job(p *matrixProject) string {
	c.t.Helper()
	id, owner, playbookID := ids.New(), p.bindings[0].user.ID, c.playbook(p)
	err := c.m.w.DB.WriteTx(c.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		now := store.TimeToDB(time.Now())
		pin, err := q.GetPlaybookPin(ctx, queries.GetPlaybookPinParams{ProjectID: p.id, ID: playbookID})
		if err != nil {
			return err
		}
		return q.CreateJob(ctx, queries.CreateJobParams{
			ID: id, ProjectID: p.id, Name: c.jobName(), PlaybookID: &playbookID, PlaybookContentHash: pin.ContentHash,
			PlaybookVersion: &pin.Version, ServerIDs: "[]", Mode: "run",
			ExtraVarKeys: "[]", Schedule: "0 2 * * *", TimeZone: "UTC", OwnerID: owner, PausedAt: &now, PausedBy: &owner,
			PausedReason: new("user"), CreatedAt: now, CreatedBy: owner,
		})
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

// note returns the ID of a new note of the project, which its owner
// creates, or of the platform for nil, which an admin creates; marked done
// when done is true.
func (c *authzCall) note(p *matrixProject, done bool) string {
	c.t.Helper()
	ctx, projectID := testworld.As(c.t.Context(), *c.m.admin.user), ""
	if p != nil {
		ctx, projectID = testworld.As(c.t.Context(), p.bindings[0].user), p.id
	}
	n, err := c.m.notes.Create(ctx, projectID, notes.NewNote{Title: fmt.Sprintf("Matrix %d", c.m.next())})
	if err == nil && done {
		_, err = c.m.notes.MarkDone(ctx, projectID, n.ID, "")
	}
	if err != nil {
		c.t.Fatal(err)
	}
	return n.ID
}

// ciConnection returns the ID of a new CI connection of the project, and its
// secret (P46).
func (c *authzCall) ciConnection(p *matrixProject) (id, secret string) {
	c.t.Helper()
	conn, secret, err := c.m.ciJobs.Connect(testworld.As(c.t.Context(), p.bindings[0].user), p.id,
		cijobs.NewConnection{Forge: forge.GitHub, Name: fmt.Sprintf("ci-%d", c.m.next())})
	if err != nil {
		c.t.Fatal(err)
	}
	return conn.ID, secret
}

// ciRun returns the ID of a new CI run of the project, with a job, which a
// signed delivery told of.
func (c *authzCall) ciRun(p *matrixProject) string {
	c.t.Helper()
	id, secret := c.ciConnection(p)
	body := []byte(`{"workflow_job": {"id": 1, "run_id": 1, "run_attempt": 1, "name": "test", "status": "queued"},
		"repository": {"full_name": "acme/shop"}}`)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	if _, err := c.m.ciJobs.Receive(c.t.Context(), id, forge.Delivery{ContentType: "application/json", Body: body, Headers: map[string]string{
		forge.HeaderGitHubEvent: "workflow_job", forge.HeaderHubSignature: "sha256=" + hex.EncodeToString(mac.Sum(nil)),
	}}); err != nil {
		c.t.Fatal(err)
	}
	runs, err := c.m.ciJobs.Runs(testworld.As(c.t.Context(), p.bindings[0].user), p.id, cijobs.Filter{ConnectionID: id}, "", 1)
	if err != nil || len(runs) != 1 {
		c.t.Fatalf("the CI run: %v, %v", runs, err)
	}
	return runs[0].ID
}

// gitRepository returns the ID of a new git repository, an admin's, which
// syncs only when asked, and fail at once: 127.0.0.1 is refused.
func (c *authzCall) gitRepository() string {
	c.t.Helper()
	r, err := c.m.gitops.Create(testworld.As(c.t.Context(), *c.m.admin.user), gitops.NewRepository{
		URL: fmt.Sprintf("https://127.0.0.1:1/m-%d.git", c.m.next()), PollInterval: new(time.Duration(0)),
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return r.ID
}

// gitBinding makes sure that the target has a binding, an admin's, of a
// repository of its own, paused when paused is set, and not otherwise.
func (c *authzCall) gitBinding(t gitops.Target, paused bool) {
	c.t.Helper()
	ctx := testworld.As(c.t.Context(), *c.m.admin.user)
	b, err := c.m.gitops.GetBinding(ctx, t)
	if apperr.Is(err, apperr.NotFound) {
		b, err = c.m.gitops.CreateBinding(ctx, t, gitops.NewBinding{RepositoryID: c.gitRepository()})
	}
	if err != nil {
		c.t.Fatal(err)
	}
	switch {
	case paused && b.Status != gitops.StatusPaused:
		_, err = c.m.gitops.PauseBinding(ctx, t)
	case !paused && b.Status == gitops.StatusPaused:
		_, err = c.m.gitops.ResumeBinding(ctx, t)
	}
	if err != nil {
		c.t.Fatal(err)
	}
}

// companyDocs makes sure that the target has a binding, as gitBinding does,
// and gives it the docs that a sync would bring: a home page, and the page
// decisions/matrix.
func (c *authzCall) companyDocs(t gitops.Target) {
	c.t.Helper()
	c.gitBinding(t, false)
	ctx := testworld.As(c.t.Context(), *c.m.admin.user)
	b, err := c.m.gitops.GetBinding(ctx, t)
	if err != nil {
		c.t.Fatal(err)
	}
	root := companydocs.Root(b)
	if _, err := c.m.companyDocs.Apply(ctx, b, gitops.SyncedCommit{Commit: strings.Repeat("a", 40)}, gitops.Changes{
		Added: []gitfetch.File{
			{Path: root + "README.md", Content: []byte("# Matrix\n")},
			{Path: root + "decisions/matrix/README.md", Content: []byte("# The matrix\n\nmatrix\n")},
		},
	}); err != nil {
		c.t.Fatal(err)
	}
}

// matrixCommit is the commit that the matrix's playbooks from git came
// from.
const matrixCommit = "9fceb02d0ae598e95dc970b74767f19372d61af8"

// gitPlaybook returns the ID of a new playbook of the project that came
// from git, from the project's binding, which it makes sure of: managed by
// git, or detached from it when detached is set (GIT-02).
func (c *authzCall) gitPlaybook(p *matrixProject, detached bool) string {
	c.t.Helper()
	t := gitops.ProjectTarget(p.id)
	c.gitBinding(t, false)
	b, err := c.m.gitops.GetBinding(testworld.As(c.t.Context(), *c.m.admin.user), t)
	if err != nil {
		c.t.Fatal(err)
	}
	id := c.m.newPlaybook(c.t, p)
	err = c.m.w.DB.WriteTx(c.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetPlaybook(ctx, queries.GetPlaybookParams{ProjectID: p.id, ID: id})
		if err != nil {
			return err
		}
		if _, err := q.ApplyGitPlaybook(ctx, queries.ApplyGitPlaybookParams{
			ProjectID: p.id, ID: id, Content: row.Content, ContentHash: row.ContentHash, Version: row.Version,
			GitBindingID: &b.ID, GitPath: new(b.Path + "playbooks/" + row.Name + ".yml"), GitCommit: new(matrixCommit),
			GitSubject: new("Add a playbook"), UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy,
		}); err != nil {
			return err
		}
		if !detached {
			return nil
		}
		_, err = q.SetPlaybookGitDetached(ctx, queries.SetPlaybookGitDetachedParams{
			ProjectID: p.id, ID: id, GitDetached: 1, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy,
		})
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

// gitStack returns the ID of a new stack of the project that came from
// git, from the project's binding, which it makes sure of: managed by git,
// or detached from it when detached is set (GIT-03).
func (c *authzCall) gitStack(p *matrixProject, detached bool) string {
	c.t.Helper()
	b := c.projectBinding(p)
	id := c.stack(p, false)
	err := c.m.w.DB.WriteTx(c.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetStack(ctx, queries.GetStackParams{ProjectID: p.id, ID: id})
		if err != nil {
			return err
		}
		if _, err := q.ApplyGitStack(ctx, queries.ApplyGitStackParams{
			ProjectID: p.id, ID: id, GitBindingID: &b.ID, GitPath: new(b.Path + row.Name + "/compose.yaml"),
			GitCommit: new(matrixCommit), GitSubject: new("Add a stack"), GitHash: new(strings.Repeat("0", 64)),
			UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy,
		}); err != nil {
			return err
		}
		if !detached {
			return nil
		}
		_, err = q.SetStackGitDetached(ctx, queries.SetStackGitDetachedParams{
			ProjectID: p.id, ID: id, GitDetached: 1, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy,
		})
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

// gitResource returns the ID of a new resource of the project that came
// from git, as gitStack does a stack's (GIT-03).
func (c *authzCall) gitResource(p *matrixProject, detached bool) string {
	c.t.Helper()
	b := c.projectBinding(p)
	id, name := c.newResource(p, false)
	err := c.m.w.DB.WriteTx(c.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetResource(ctx, queries.GetResourceParams{ProjectID: p.id, ID: id})
		if err != nil {
			return err
		}
		if _, err := q.ApplyGitResource(ctx, queries.ApplyGitResourceParams{
			ProjectID: p.id, ID: id, Namespace: row.Namespace, GitBindingID: &b.ID,
			GitPath: new(b.Path + "matrix/" + name + ".yaml"), GitCommit: new(matrixCommit), GitSubject: new("Add a resource"),
			GitHash: new(strings.Repeat("0", 64)), UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy,
		}); err != nil {
			return err
		}
		if !detached {
			return nil
		}
		_, err = q.SetResourceGitDetached(ctx, queries.SetResourceGitDetachedParams{
			ProjectID: p.id, ID: id, GitDetached: 1, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy,
		})
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

// projectBinding makes sure that the project has a binding, as gitBinding
// does, and returns it.
func (c *authzCall) projectBinding(p *matrixProject) gitops.Binding {
	c.t.Helper()
	t := gitops.ProjectTarget(p.id)
	c.gitBinding(t, false)
	b, err := c.m.gitops.GetBinding(testworld.As(c.t.Context(), *c.m.admin.user), t)
	if err != nil {
		c.t.Fatal(err)
	}
	return b
}

// gitPlatformPlaybook returns the ID of a new platform playbook that came
// from git, from the binding of the platform's playbooks, which it makes
// sure of: managed by git, or detached from it when detached is set.
func (c *authzCall) gitPlatformPlaybook(detached bool) string {
	c.t.Helper()
	t := gitops.PlatformTarget(gitops.KindPlatformPlaybooks)
	c.gitBinding(t, false)
	b, err := c.m.gitops.GetBinding(testworld.As(c.t.Context(), *c.m.admin.user), t)
	if err != nil {
		c.t.Fatal(err)
	}
	id := c.m.newPlatformPlaybook(c.t)
	err = c.m.w.DB.WriteTx(c.t.Context(), func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetPlatformPlaybook(ctx, id)
		if err != nil {
			return err
		}
		if _, err := q.ApplyGitPlatformPlaybook(ctx, queries.ApplyGitPlatformPlaybookParams{
			ID: id, Content: row.Content, ContentHash: row.ContentHash, Version: row.Version,
			GitBindingID: &b.ID, GitPath: new(b.Path + row.Name + ".yml"), GitCommit: new(matrixCommit),
			GitSubject: new("Add a playbook"), UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy,
		}); err != nil {
			return err
		}
		if !detached {
			return nil
		}
		_, err = q.SetPlatformPlaybookGitDetached(ctx, queries.SetPlatformPlaybookGitDetachedParams{
			ID: id, GitDetached: 1, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedBy,
		})
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

// noGitBinding deletes the target's binding, if it has one, and returns the
// ID of a new repository to bind.
func (c *authzCall) noGitBinding(t gitops.Target) string {
	c.t.Helper()
	err := c.m.gitops.DeleteBinding(testworld.As(c.t.Context(), *c.m.admin.user), t)
	if err != nil && !apperr.Is(err, apperr.NotFound) {
		c.t.Fatal(err)
	}
	return c.gitRepository()
}

// worker returns the ID of a new worker of the project, for a new server.
func (c *authzCall) worker(p *matrixProject) string {
	id, _ := c.m.newWorker(c.t, p)
	return id
}

// role returns the ID of a new custom project role.
func (c *authzCall) role() string {
	return c.m.w.Role(c.t, rbac.ScopeProject, rbac.ProjectRead).ID
}

// session returns the ID of a new session of the caller, or of the
// bystander for an anonymous caller.
func (c *authzCall) session() string {
	u := c.m.bystander
	if c.caller.user != nil {
		u = *c.caller.user
	}
	_, id := c.m.newSession(c.t, u)
	return id
}

// mfaChallenge returns the token of a new second step of a sign-in of a new
// user with MFA on, and the code of their authenticator now (LATER-05).
func (c *authzCall) mfaChallenge() (tok, code string) {
	u := c.user()
	seed := c.m.enableMFA(c.t, u.ID)
	v, hash := token.New(token.Challenge)
	now := time.Now()
	c.m.write(c.t, func(ctx context.Context, q *queries.Queries) error {
		return q.CreateMFAChallenge(ctx, queries.CreateMFAChallengeParams{
			ID: ids.New(), UserID: u.ID, TokenHash: hash, Method: "password",
			CreatedAt: store.TimeToDB(now), ExpiresAt: store.TimeToDB(now.Add(5 * time.Minute)),
		})
	})
	return string(v.Reveal()), totp.Code(seed, totp.Step(now))
}

// oidcProvider returns the ID of a new OpenID Connect provider, enabled,
// whose issuer never answers (LATER-06).
func (c *authzCall) oidcProvider() string {
	id, now := ids.New(), store.TimeToDB(time.Now())
	c.m.write(c.t, func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreateOIDCProvider(ctx, queries.CreateOIDCProviderParams{
			ID: id, Name: fmt.Sprintf("matrix-%d", c.m.next()), Issuer: "https://id.example.com", ClientID: "mylab",
			ClientSecret: []byte("sealed"), Scopes: `["openid","email"]`, EnforcedDomains: "[]", Enabled: 1,
			CreatedAt: now, CreatedBy: c.m.bystander.ID, UpdatedAt: now, UpdatedBy: c.m.bystander.ID,
		})
		return err
	})
	return id
}

// dropEnrollment deletes the caller's pending enrollment, if they have one,
// which the matrix's start of an enrollment may have left.
func (c *authzCall) dropEnrollment() {
	if c.caller.user == nil {
		return
	}
	c.m.write(c.t, func(ctx context.Context, q *queries.Queries) error {
		_, err := q.DeleteUserMFA(ctx, c.caller.user.ID)
		return err
	})
}

// ownToken returns the ID of a new personal access token of the caller, or
// of the bystander for a caller who isn't a user.
func (c *authzCall) ownToken() string {
	u := c.m.bystander
	if c.caller.user != nil {
		u = *c.caller.user
	}
	id, _ := c.m.newToken(c.t, u, []rbac.Permission{rbac.ProjectRead}, []*matrixProject{c.m.a})
	return id
}

// heldPermission returns a project permission that the calling user holds,
// and a project where they hold it, which a token that they create may
// name (LATER-01): a token works per project. A caller who holds none, such
// as the outsider and the project creator, gets a project of their own
// first.
func (c *authzCall) heldPermission() (perm, projectID string) {
	c.t.Helper()
	if c.caller.user == nil {
		return string(rbac.ProjectRead), c.m.a.id
	}
	e, err := c.m.w.RBAC.Resolve(c.t.Context(), c.caller.user.ID)
	if err != nil {
		c.t.Fatal(err)
	}
	if e.Admin {
		return string(rbac.ProjectRead), c.m.a.id
	}
	for _, p := range rbac.InScope(rbac.ScopeProject) {
		if ids := e.ProjectsWith(p); len(ids) > 0 {
			return string(p), ids[0]
		}
	}
	return string(rbac.ProjectRead), c.m.w.Project(c.t, *c.caller.user)
}

// link returns the token of a new sign-in link of the bystander.
func (c *authzCall) link() string {
	v, hash := token.New(token.SignInLink)
	now := time.Now()
	c.m.write(c.t, func(ctx context.Context, q *queries.Queries) error {
		return q.CreateSignInToken(ctx, queries.CreateSignInTokenParams{
			ID:        ids.New(),
			UserID:    c.m.bystander.ID,
			TokenHash: hash,
			CreatedAt: store.TimeToDB(now),
			ExpiresAt: store.TimeToDB(now.Add(15 * time.Minute)),
		})
	})
	return string(v.Reveal())
}

// deviceLogin returns a new device login, which waits for a decision.
func (c *authzCall) deviceLogin() auth.StartedDeviceLogin {
	l, err := c.m.devices.Start(testworld.Anonymous(c.t.Context()), "labctl on matrix")
	if err != nil {
		c.t.Fatal(err)
	}
	return l
}

// approvedDeviceLogin returns the device code of a new device login, which
// the bystander approved.
func (c *authzCall) approvedDeviceLogin() string {
	l := c.deviceLogin()
	_, sessionID := c.m.newSession(c.t, c.m.bystander)
	if err := c.m.devices.Approve(testworld.AsSession(c.t.Context(), c.m.bystander, sessionID), l.UserCode); err != nil {
		c.t.Fatal(err)
	}
	return string(l.DeviceCode.Reveal())
}

// invite returns the ID and the token of a new pending invite, from the
// admin, to be a viewer in A.
func (c *authzCall) invite() (id, tok string) {
	v, hash := token.New(token.Invite)
	now := time.Now()
	id = ids.New()
	email := c.email()
	c.m.write(c.t, func(ctx context.Context, q *queries.Queries) error {
		_, err := q.CreateInvite(ctx, queries.CreateInviteParams{
			ID:        id,
			Email:     email,
			TokenHash: hash,
			ExpiresAt: store.TimeToDB(now.Add(time.Hour)),
			CreatedAt: store.TimeToDB(now),
			CreatedBy: c.m.admin.user.ID,
		})
		if err != nil {
			return err
		}
		return q.AddInviteGrant(ctx, queries.AddInviteGrantParams{
			InviteID:  id,
			ProjectID: &c.m.a.id,
			RoleID:    c.m.roleIDs[rbac.ViewerRole],
			RoleScope: string(rbac.ScopeProject),
		})
	})
	return id, string(v.Reveal())
}

// outcome is how the matrix expects a call to end.
type outcome struct {
	// status is the response's status, or 0 for any 2xx.
	status int
	// code is the code of the problem that the response is, unless
	// status is 0.
	code string
	// permission is the permission that a permission_denied problem
	// names.
	permission rbac.Permission
}

func (o outcome) String() string {
	switch {
	case o.status == 0:
		return "a 2xx"
	case o.permission != "":
		return fmt.Sprintf("a %d %s naming %s", o.status, o.code, o.permission)
	default:
		return fmt.Sprintf("a %d %s", o.status, o.code)
	}
}

// The outcomes of the calls that the API refuses.
var (
	unauthenticated = outcome{status: http.StatusUnauthorized, code: "unauthenticated"}
	forbidden       = outcome{status: http.StatusForbidden, code: "forbidden"}
	projectNotFound = outcome{status: http.StatusNotFound, code: "project_not_found"}
	sessionRequired = outcome{status: http.StatusForbidden, code: api.CodeSessionRequired}
	// platformDocsNotFound is what a token gets of the platform's company
	// docs (LATER-01).
	platformDocsNotFound = outcome{status: http.StatusNotFound, code: "company_docs_not_found"}
)

// denied is the outcome of a call by a user who lacks the permission.
func denied(p rbac.Permission) outcome {
	return outcome{status: http.StatusForbidden, code: rbac.CodePermissionDenied, permission: p}
}

// expect returns the outcome of a call of the operation by the principal,
// in the project for a project operation, from the operation's
// x-permission and the principal's roles.
func (m *matrix) expect(op operation, p *principal, project *matrixProject) (outcome, error) {
	switch {
	case p.disabled:
		return unauthenticated, nil
	case p.invalid != "":
		return outcome{status: http.StatusUnauthorized, code: p.invalid}, nil
	case op.permission == api.Public:
		return outcome{}, nil
	case p.kind == request.Worker:
		if op.permission == api.Worker {
			return outcome{}, nil
		}
		return forbidden, nil
	case p.kind == request.JoinToken:
		if op.permission == api.JoinToken || op.permission == api.JoinTokenOrAuthenticated {
			return outcome{}, nil
		}
		return forbidden, nil
	case p.user == nil:
		return unauthenticated, nil
	case p.token != nil:
		return m.expectToken(op, p, project)
	}
	switch op.permission {
	case api.Authenticated, api.JoinTokenOrAuthenticated:
		return outcome{}, nil
	case api.Worker, api.JoinToken:
		return forbidden, nil
	}
	def, ok := rbac.Lookup(rbac.Permission(op.permission))
	if !ok {
		return outcome{}, fmt.Errorf("unknown x-permission %q", op.permission)
	}
	if def.Scope == rbac.ScopePlatform {
		for _, role := range p.platform {
			if m.roleHolds(role, def.Name) {
				return outcome{}, nil
			}
		}
		return denied(def.Name), nil
	}
	roles := project.rolesOf(p.user)
	if slices.Contains(p.platform, rbac.AdminRole) {
		// Admins see every project, and own each.
		roles = []string{rbac.OwnerRole}
	}
	if len(roles) == 0 {
		return projectNotFound, nil
	}
	for _, role := range roles {
		if m.roleHolds(role, def.Name) {
			return outcome{}, nil
		}
	}
	return denied(def.Name), nil
}

// expectToken returns the outcome of a call of the operation by the token
// principal (LATER-01): a 403 session_required from a session-only
// operation; a 403 from any operation of a platform permission, which no
// token holds; a 404 in a project that the token doesn't work in; and
// otherwise what its user may do there, as expect finds it, limited to the
// token's permissions.
func (m *matrix) expectToken(op operation, p *principal, project *matrixProject) (outcome, error) {
	if op.sessionOnly {
		return sessionRequired, nil
	}
	switch op.permission {
	case api.Authenticated, api.JoinTokenOrAuthenticated:
		return outcome{}, nil
	case api.Worker, api.JoinToken:
		return forbidden, nil
	}
	def, ok := rbac.Lookup(rbac.Permission(op.permission))
	if !ok {
		return outcome{}, fmt.Errorf("unknown x-permission %q", op.permission)
	}
	if def.Scope == rbac.ScopePlatform {
		return denied(def.Name), nil
	}
	if !p.token.inProject(project.id) {
		return projectNotFound, nil
	}
	user := *p
	user.token = nil
	base, err := m.expect(op, &user, project)
	if err != nil || base != (outcome{}) {
		return base, err
	}
	if !p.token.allows(def.Name, project) {
		return denied(def.Name), nil
	}
	return outcome{}, nil
}

// holds reports whether the user principal holds the project permission
// in the project, through its roles, as expect finds them, within its
// token's limits for a token principal.
func (m *matrix) holds(p *principal, project *matrixProject, perm rbac.Permission) bool {
	if p.token != nil && !p.token.allows(perm, project) {
		return false
	}
	roles := project.rolesOf(p.user)
	if slices.Contains(p.platform, rbac.AdminRole) {
		roles = []string{rbac.OwnerRole}
	}
	return slices.ContainsFunc(roles, func(role string) bool { return m.roleHolds(role, perm) })
}

// roleHolds reports whether the role called name holds the permission, as
// the role is defined: a built-in role holds every permission of its
// scope, a seeded one those that seeding gave it, and a custom one those
// that the matrix gave it.
func (m *matrix) roleHolds(name string, p rbac.Permission) bool {
	switch name {
	case rbac.AdminRole:
		return slices.Contains(rbac.InScope(rbac.ScopePlatform), p)
	case rbac.OwnerRole:
		return slices.Contains(rbac.InScope(rbac.ScopeProject), p)
	}
	return slices.Contains(m.held[name], p)
}

// run runs the matrix on the operations of a, with the fixtures.
func (m *matrix) run(t *testing.T, a *api.API, fixtures map[string]fixture) {
	t.Helper()
	ops := operations(a.OpenAPI())
	for _, p := range fixtureProblems(ops, fixtures) {
		t.Error(p)
	}
	m.api = a
	// The holders of the operations' permissions join A before any call,
	// so that its clones have them too.
	for _, op := range ops {
		m.holder(t, rbac.Permission(op.permission))
	}
	m.ka = &matrixProject{label: "KA", bindings: slices.Clone(m.a.bindings)}
	m.ka.id = m.w.ProjectOf(t, m.a.bindings[0].user, string(projects.Kubernetes))
	for _, b := range m.a.bindings[1:] {
		m.w.Bind(t, m.ka.id, b.user, b.role)
	}
	m.kb = &matrixProject{label: "KB", bindings: slices.Clone(m.b.bindings)}
	m.kb.id = m.w.ProjectOf(t, m.b.bindings[0].user, string(projects.Kubernetes))
	m.ba = &matrixProject{label: "BA", bindings: slices.Clone(m.a.bindings)}
	m.ba.id = m.w.ProjectOf(t, m.a.bindings[0].user, string(projects.BareMetal))
	for _, b := range m.a.bindings[1:] {
		m.w.Bind(t, m.ba.id, b.user, b.role)
	}
	m.bb = &matrixProject{label: "BB", bindings: slices.Clone(m.b.bindings)}
	m.bb.id = m.w.ProjectOf(t, m.b.bindings[0].user, string(projects.BareMetal))
	m.ba.sshKey, m.bb.sshKey = m.newSSHKey(t, m.ba), m.newSSHKey(t, m.bb)
	// The resources' objects go in the namespace matrix (K8S-05).
	for _, p := range []*matrixProject{m.ka, m.kb} {
		if _, err := m.namespaces.Create(testworld.As(t.Context(), p.bindings[0].user), p.id,
			namespaces.NewNamespace{Name: "matrix"}); err != nil {
			t.Fatal(err)
		}
	}
	start, calls := time.Now(), m.calls
	for _, op := range ops {
		f, ok := fixtures[op.key()]
		if !ok {
			continue
		}
		callers := m.principals
		if h := m.holders[rbac.Permission(op.permission)]; h != nil {
			callers = append(slices.Clip(callers), h)
		}
		callers = append(slices.Clip(callers), m.tokenCallers(t, op, f)...)
		t.Run(op.id, func(t *testing.T) {
			if !op.inProject() {
				for _, p := range callers {
					t.Run(p.name, func(t *testing.T) { m.check(t, op, f, p, m.a, false) })
				}
				return
			}
			// A Kubernetes operation is called in KA and KB, and refused
			// in A; a Swarm one is called in A and B, and refused in KA;
			// and a bare-metal one in BA and BB, and refused in A.
			home, other, mismatch := m.a, m.b, m.ka
			switch op.clusterType {
			case api.ClusterKubernetes:
				home, other, mismatch = m.ka, m.kb, m.a
			case api.ClusterBareMetal:
				home, other, mismatch = m.ba, m.bb, m.a
			}
			for _, project := range []*matrixProject{home, other} {
				for _, p := range callers {
					t.Run(p.name+" in "+project.label, func(t *testing.T) { m.check(t, op, f, p, project, false) })
				}
			}
			if f.foreign != nil {
				for _, p := range callers {
					t.Run(p.name+" with a resource of "+other.label, func(t *testing.T) { m.check(t, op, f, p, home, true) })
				}
			}
			if op.clusterType != "" && op.permission != api.Public {
				for _, p := range callers {
					t.Run(p.name+" in "+mismatch.label, func(t *testing.T) { m.checkMismatch(t, op, p, mismatch) })
				}
			}
		})
	}
	t.Logf("%d operations, %d calls, in %v", len(ops), m.calls-calls, time.Since(start).Round(time.Millisecond))
}

// checkMismatch calls an operation of one cluster type as the principal in
// a project of the other (K8S-01): a caller who sees the project, whom the
// matrix would admit or deny the permission, gets 422
// cluster_type_mismatch before anything else of the operation, without an
// authz.denied, so the request needs no fixture; the callers whom the API
// refuses before, such as workers and anonymous ones, get those refusals.
// One who doesn't see the project gets its 404 from the operation, which
// the calls in A and B check, with valid requests.
func (m *matrix) checkMismatch(t *testing.T, op operation, p *principal, project *matrixProject) {
	t.Helper()
	want, err := m.expect(op, p, project)
	if err != nil {
		t.Fatalf("%s: %v", op.key(), err)
	}
	switch {
	case want == projectNotFound:
		t.Skip("doesn't see the project: its 404 needs a valid request, which the calls in A and B make")
	case want.status == 0 || want.code == rbac.CodePermissionDenied:
		want = outcome{status: http.StatusUnprocessableEntity, code: api.CodeClusterTypeMismatch}
	}
	params := map[string]string{"project_id": project.id}
	for _, match := range pathParam.FindAllStringSubmatch(op.path, -1) {
		if match[1] != "project_id" {
			params[match[1]] = "x"
		}
	}
	path, err := expand(op.path, params)
	if err != nil {
		t.Fatal(err)
	}
	before := m.denials(t)
	n := m.next()
	r := httptest.NewRequestWithContext(t.Context(), op.method, path, nil)
	r.RemoteAddr = fmt.Sprintf("198.18.%d.%d:40000", n/256%256, n%256)
	r.Header.Set("User-Agent", fmt.Sprintf("authz-matrix/%d", n))
	switch {
	case p.token != nil:
		r.Header.Set("Authorization", "Bearer "+p.bearer)
	case p.user != nil:
		tok, _ := m.newSession(t, *p.user)
		r.Header.Set("Authorization", "Bearer "+tok)
	case p.bearer != "":
		r.Header.Set("Authorization", "Bearer "+p.bearer)
	}
	rec := httptest.NewRecorder()
	m.api.ServeHTTP(rec, r)
	m.calls++
	what := fmt.Sprintf("%s %s as %s", op.method, path, p.name)
	t.Logf("%s = %d, want %v", what, rec.Code, want)
	checkOutcome(t, what, rec, want)
	if events := m.denials(t); len(events) != len(before) && want.code == api.CodeClusterTypeMismatch {
		t.Errorf("%s recorded authz.denied: a refusal of the cluster type isn't one of the permission", what)
	}
}

// check makes a call of the operation as the principal, in the project, or
// with a resource of B in place of A's when foreign is set, and checks
// its outcome and the authz.denied events that it records.
func (m *matrix) check(t *testing.T, op operation, f fixture, p *principal, project *matrixProject, foreign bool) {
	t.Helper()
	want, err := m.expect(op, p, project)
	if err != nil {
		t.Fatalf("%s: %v", op.key(), err)
	}
	if want.status == 0 && p.user != nil {
		for _, also := range f.also {
			if !m.holds(p, project, also) {
				want = denied(also)
				break
			}
		}
	}
	// A call with a resource of B gets its 404 before anything else.
	if want.status == 0 && f.status != 0 && !foreign {
		want = outcome{status: f.status, code: f.code}
	}
	if want.status == 0 && p.token != nil && f.token != nil {
		want = *f.token
	}

	c := &authzCall{t: t, m: m, caller: p, project: project}
	var req authzRequest
	if f.build != nil {
		req = f.build(c)
	}
	params := map[string]string{"project_id": project.id}
	maps.Copy(params, req.params)
	// A token limited to a project gets a 404 from another one that the
	// request names, such as a clone of its project to delete.
	if p.token != nil && op.inProject() && !p.token.inProject(params["project_id"]) &&
		(want.status == 0 || want.code == rbac.CodePermissionDenied) {
		want = projectNotFound
	}
	if foreign {
		fp, code := f.foreign(c)
		maps.Copy(params, fp)
		if want.status == 0 {
			want = outcome{status: http.StatusNotFound, code: code}
		}
	}
	path, err := expand(op.path, params)
	if err != nil {
		t.Fatalf("the authz fixture for %s: %v", op.key(), err)
	}
	if len(req.query) > 0 {
		path += "?" + req.query.Encode()
	}
	var body io.Reader
	if req.body != nil {
		b, err := json.Marshal(req.body)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(b)
	}

	// Each call has a client IP address and a User-Agent of its own, so
	// that no rate limit of the API is reached, and so that its audit
	// events tell from it.
	before := m.denials(t)
	n := m.next()
	ip, ua := fmt.Sprintf("198.18.%d.%d", n/256%256, n%256), fmt.Sprintf("authz-matrix/%d", n)
	r := httptest.NewRequestWithContext(t.Context(), op.method, path, body)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	r.RemoteAddr = ip + ":40000"
	r.Header.Set("User-Agent", ua)
	switch {
	case p.token != nil:
		r.Header.Set("Authorization", "Bearer "+p.bearer)
	case p.user != nil:
		// A session of its own too, which no earlier call revoked.
		tok, _ := m.newSession(t, *p.user)
		r.Header.Set("Authorization", "Bearer "+tok)
	case p.bearer != "":
		r.Header.Set("Authorization", "Bearer "+p.bearer)
	}
	rec := httptest.NewRecorder()
	if f.stream {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		m.api.ServeHTTP(&streamRecorder{ResponseRecorder: rec, started: cancel}, r.WithContext(ctx))
	} else {
		m.api.ServeHTTP(rec, r)
	}
	m.calls++

	what := fmt.Sprintf("%s %s as %s", op.method, path, p.name)
	t.Logf("%s = %d, want %v", what, rec.Code, want)
	if want.status == 0 {
		if rec.Code < 200 || rec.Code > 299 {
			t.Errorf("%s = %d %s, want %v", what, rec.Code, bytes.TrimSpace(rec.Body.Bytes()), want)
		}
	} else {
		checkOutcome(t, what, rec, want)
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("PRIVATE KEY")) {
		t.Errorf("%s answered with a private key: PRIVATE KEY is in the response", what)
	}
	if bytes.Contains(rec.Body.Bytes(), []byte(matrixRegistryPassword)) {
		t.Errorf("%s answered with a registry's password", what)
	}
	if bytes.Contains(rec.Body.Bytes(), []byte(matrixVariableValue)) {
		t.Errorf("%s answered with a secret variable's value", what)
	}

	// The call records authz.denied when it's refused a sensitive
	// permission, and only then.
	events := m.denials(t)
	events = events[:len(events)-len(before)]
	def, _ := rbac.Lookup(want.permission)
	if !def.Sensitive {
		if len(events) > 0 {
			t.Errorf("%s recorded %d authz.denied events, want none", what, len(events))
		}
		return
	}
	if len(events) != 1 {
		t.Fatalf("%s recorded %d authz.denied events, want 1", what, len(events))
	}
	e := events[0]
	wantActor := audit.Actor{Type: audit.ActorUser, ID: p.user.ID, Email: p.user.Email}
	if p.token != nil {
		wantActor.TokenID = p.token.id
	}
	// The denial of a platform permission is the platform's event.
	wantProject := ""
	if def.Scope == rbac.ScopeProject {
		wantProject = params["project_id"]
	}
	if e.Actor != wantActor || e.ProjectID != wantProject || e.Outcome != audit.Denied ||
		e.IP != ip || e.UserAgent != ua || string(e.Details) != `{"permission":"`+string(want.permission)+`"}` {
		t.Errorf("%s recorded %+v, want the denial of %s to %+v in the project %q, from %s with %s",
			what, e, want.permission, wantActor, wantProject, ip, ua)
	}
}

// streamRecorder records the response of a stream, which it ends once the
// stream starts: when it first flushes, it cancels the request's context.
// Its write deadlines do nothing.
type streamRecorder struct {
	*httptest.ResponseRecorder
	started context.CancelFunc
}

func (r *streamRecorder) Flush() {
	r.ResponseRecorder.Flush()
	r.started()
}

func (r *streamRecorder) SetWriteDeadline(time.Time) error {
	return nil
}

// checkOutcome fails the test unless the response is a problem of the
// outcome: its status and code, and the permission that a
// permission_denied problem names.
func checkOutcome(t *testing.T, what string, rec *httptest.ResponseRecorder, want outcome) {
	t.Helper()
	var p api.Problem
	if rec.Code != want.status || rec.Header().Get("Content-Type") != "application/problem+json" ||
		json.Unmarshal(rec.Body.Bytes(), &p) != nil || p.Code != want.code {
		t.Errorf("%s = %d %s, want %v", what, rec.Code, bytes.TrimSpace(rec.Body.Bytes()), want)
		return
	}
	if want.permission == "" {
		return
	}
	if len(p.Errors) != 1 || p.Errors[0].Location != "permission" || p.Errors[0].Message != string(want.permission) {
		t.Errorf("%s = %s, want %v", what, bytes.TrimSpace(rec.Body.Bytes()), want)
	}
}

// denials returns the authz.denied events of the audit log, newest first.
func (m *matrix) denials(t *testing.T) []audit.Entry {
	t.Helper()
	events, err := m.w.Audit.List(t.Context(), audit.Filter{ActionPrefix: string(audit.AuthzDenied)}, "", 10000)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// plainHasher is an auth.Hasher that keeps passwords as they are, behind a
// prefix. The matrix checks who may call each operation, not how passwords
// are hashed, and argon2id would make it slow: under the race detector, a
// hash takes most of a second.
type plainHasher struct{}

// plainPrefix starts the hashes of plainHasher.
const plainPrefix = "plain$"

func (plainHasher) Hash(_ context.Context, pw secret.Value) (secret.Value, error) {
	return secret.New(append([]byte(plainPrefix), pw.Reveal()...)), nil
}

func (plainHasher) Verify(_ context.Context, pw, hash secret.Value) (match, rehash bool, err error) {
	return bytes.Equal(append([]byte(plainPrefix), pw.Reveal()...), hash.Reveal()), false, nil
}

func (plainHasher) VerifyDummy(context.Context, secret.Value) error { return nil }

// TestAuthorizationMatrix runs the authorization matrix on the master's
// API.
func TestAuthorizationMatrix(t *testing.T) {
	m := newMatrix(t)
	m.run(t, m.api.(*api.API), authzFixtures)
}

// The special x-permission values, on operations of a test API, with the
// matrix's principals, as on the master's API.
func TestAuthorizationMatrixSpecialValues(t *testing.T) {
	m := newMatrix(t)
	a := api.New(api.Config{Authenticators: m.authenticators}, slog.New(slog.DiscardHandler))
	// Every API serves the ping and its OpenAPI document.
	fixtures := map[string]fixture{}
	for _, key := range []string{"GET /api/v1/ping", "GET /api/v1/openapi.json"} {
		fixtures[key] = authzFixtures[key]
	}
	for _, p := range []string{api.Worker, api.JoinToken, api.JoinTokenOrAuthenticated} {
		id := "matrix-" + strings.ReplaceAll(p, "_", "-")
		path := api.BasePath + "/" + id
		api.Register(a, api.Operation{
			Operation:  huma.Operation{OperationID: id, Method: http.MethodPost, Path: path},
			Permission: p,
		}, func(context.Context, *struct{}) (*struct{}, error) { return nil, nil })
		fixtures[http.MethodPost+" "+path] = fixture{}
	}
	m.run(t, a, fixtures)
}

// The matrix fails when an operation has no fixture, naming it, when a
// fixture is of no operation, and when a project operation that names
// another resource says nothing about resources of B.
func TestFixtureProblems(t *testing.T) {
	ops := []operation{
		{method: http.MethodGet, path: "/api/v1/things"},
		{method: http.MethodDelete, path: "/api/v1/things/{thing_id}"},
		{method: http.MethodGet, path: api.ProjectPath + "/servers/{server_id}"},
		{method: http.MethodDelete, path: api.ProjectPath + "/servers/{server_id}"},
		{method: http.MethodPut, path: api.ProjectPath + "/members/{user_id}"},
		{method: http.MethodGet, path: api.ProjectPath},
	}
	got := fixtureProblems(ops, map[string]fixture{
		"GET /api/v1/things": {},
		"GET " + api.ProjectPath + "/servers/{server_id}": {
			foreign: func(*authzCall) (map[string]string, string) { return nil, "" },
		},
		"DELETE " + api.ProjectPath + "/servers/{server_id}": {},
		"PUT " + api.ProjectPath + "/members/{user_id}":      {global: "users belong to no project"},
		"GET " + api.ProjectPath:                             {},
		"POST /api/v1/gone":                                  {},
	})
	want := []string{
		"missing authz fixture for DELETE /api/v1/things/{thing_id}",
		"the authz fixture for DELETE /api/v1/projects/{project_id}/servers/{server_id} needs foreign, " +
			"a resource of project B in place of A's, or global, why it names none",
		"the authz fixture for POST /api/v1/gone matches no operation",
	}
	if !slices.Equal(got, want) {
		t.Errorf("fixtureProblems = %q, want %q", got, want)
	}
}
