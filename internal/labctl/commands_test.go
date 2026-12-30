package labctl

import (
	"bytes"
	"flag"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/labctl/api"
)

// withoutCommand are the operations that labctl has no command for, and why.
var withoutCommand = map[string]string{ //nolint:gosec // G101: reasons, not credentials.
	"accept-invite":                 "an invite's email opens the web UI, where it's accepted",
	"preview-invite":                "an invite's email opens the web UI, where it's accepted",
	"approve-device-login":          "only the web UI approves a login, where the user sees who asks",
	"deny-device-login":             "only the web UI decides on a login, where the user sees who asks",
	"preview-device-login":          "only the web UI decides on a login, where the user sees who asks",
	"sign-in-with-password":         "labctl signs in with a device login only (LATER-02)",
	"request-sign-in-link":          "labctl signs in with a device login only (LATER-02)",
	"redeem-sign-in-link":           "labctl signs in with a device login only (LATER-02)",
	"change-my-password":            "labctl takes no password: the web UI's account page changes it",
	"list-sign-in-providers":        "it's for the sign-in page: labctl oidc-provider list lists them for admins",
	"start-oidc-sign-in":            "single sign-on needs a browser: labctl login opens the web UI, which offers it",
	"finish-oidc-sign-in":           "single sign-on needs a browser: labctl login opens the web UI, which offers it",
	"complete-mfa-sign-in":          "labctl signs in with a device login only, which needs no code (LATER-05)",
	"start-mfa-enrollment":          "the web UI's account page adds an authenticator app: it shows a secret to scan",
	"confirm-mfa-enrollment":        "the web UI's account page adds an authenticator app, and shows the recovery codes once",
	"disable-mfa":                   "the web UI's account page turns MFA off, beside where it's turned on",
	"regenerate-mfa-recovery-codes": "the web UI's account page shows new recovery codes once, to save",
	"create-setup-admin":            "setup comes before anyone can log in",
	"get-setup":                     "setup comes before anyone can log in",
	"get-docs-file":                 "a page's images: labctl docs prints Markdown, and the web UI shows them",
	"get-openapi":                   "the document is for tools, and labctl has it built in",
	"ping":                          "it's for checks of the API itself",
	"trigger-service-webhook":       "registries call it, with the webhook's URL",
	"trigger-workload-webhook":      "registries call it, with the webhook's URL",
	"receive-ci-webhook":            "forges call it, signed with the connection's webhook secret",
	"receive-git-webhook":           "forges call it, signed with the repository's webhook secret",
	"download-cli":                  "it's how labctl is installed, before there is one: curl and the web UI call it",
	"download-cli-checksum":         "it's how labctl is installed, before there is one: curl and the web UI call it",
	"download-worker":               "worker-install downloads the worker",
	"download-worker-checksum":      "worker-install downloads the worker",
	"register-worker":               "the worker calls it",
	"worker-connect":                "the worker calls it",
	"worker-whoami":                 "the worker calls it",
}

// walk calls fn with each command that runs, and its full name.
func walk(c *command, path string, fn func(path string, c *command)) {
	if c.run != nil {
		fn(path, c)
	}
	for _, sub := range c.commands {
		walk(sub, path+" "+sub.name, fn)
	}
}

// Every operation of the API has a command, or a reason for having none. A
// new operation fails this test until it has either, so that labctl doesn't
// fall behind the API.
func TestEveryOperationHasACommand(t *testing.T) {
	covered := map[string]string{}
	walk(rootCommand(), name, func(path string, c *command) {
		for _, op := range c.ops {
			api.ByID(op) // panics for one that the API doesn't have
			covered[op] = path
		}
	})
	for _, o := range api.Operations {
		why := withoutCommand[o.ID]
		switch {
		case covered[o.ID] == "" && why == "":
			t.Errorf("%s (%s %s) has no command: add one, or say why in withoutCommand", o.ID, o.Method, o.Path)
		case covered[o.ID] != "" && why != "":
			t.Errorf("%s has the command %q, and a reason for having none", o.ID, covered[o.ID])
		}
	}
	for id := range withoutCommand {
		api.ByID(id)
	}
}

// The names of commands and flags are unique and in one form, and every
// command has a summary and prints its usage.
func TestCommandsAreWellFormed(t *testing.T) {
	seen := map[string]bool{}
	var check func(c *command, path string)
	check = func(c *command, path string) {
		if seen[path] || strings.Trim(c.name, "abcdefghijklmnopqrstuvwxyz-") != "" {
			t.Errorf("%s: a duplicate, or a name that isn't in kebab case", path)
		}
		seen[path] = true
		if path != name && (c.summary == "" || strings.HasSuffix(c.summary, ".")) {
			t.Errorf("%s: the summary is %q, want a phrase without a full stop", path, c.summary)
		}
		if (c.run == nil) != (len(c.commands) > 0) {
			t.Errorf("%s: a command either runs or holds others", path)
		}
		if n := strings.Count(c.args, "<"); c.nargs > 0 && c.name != "exec" && n != c.nargs {
			t.Errorf("%s: %d arguments in %q, want %d", path, n, c.args, c.nargs)
		}
		var b bytes.Buffer
		c.printUsage(&b, path)
		if !strings.HasPrefix(b.String(), "Usage: "+path) {
			t.Errorf("%s: the usage is %q", path, b.String())
		}
		for _, sub := range c.commands {
			check(sub, path+" "+sub.name)
		}
	}
	check(rootCommand(), name)
}

// No flag takes a secret: a secret's flag names a file. The fields that the
// API calls secret are those that no GET returns in a form of their own.
func TestNoFlagTakesASecret(t *testing.T) {
	secretFields := []string{"private_key", "password", "value", "current_password", "new_password", "token", "device_code", "setup_token", "client_secret"}
	n := 0
	walk(rootCommand(), name, func(path string, c *command) {
		c.flagSet(path, &options{}).VisitAll(func(f *flag.Flag) {
			field := strings.ReplaceAll(f.Name, "-", "_")
			if slices.Contains(secretFields, field) {
				t.Errorf("%s: --%s takes a secret on the command line", path, f.Name)
			}
			if slices.Contains(secretFields, strings.TrimSuffix(field, "_file")) {
				n++
			}
		})
		for _, id := range c.ops {
			for _, f := range api.ByID(id).Body {
				ff := flagOf(f)
				if slices.Contains(secretFields, f.Name) && id != "redeem-device-login" && ff.secret == "" {
					t.Errorf("%s: the field %s of %s isn't read as a secret", path, f.Name, id)
				}
			}
		}
	})
	if n == 0 {
		t.Error("no command reads a secret from a file: the test looks for the wrong names")
	}
}

// Each column of a declared command, and each field that a name is looked up
// by, is a field that the API answers with.
func TestColumnsAreTheAPIs(t *testing.T) {
	checked := 0
	check := func(path, id string, cs []column) {
		for _, c := range cs {
			checked++
			if !slices.Contains(api.ByID(id).Response, c.path) {
				t.Errorf("%s: %s shows %s, which %s doesn't answer with", path, c.title, c.path, id)
			}
		}
	}
	walk(rootCommand(), name, func(path string, c *command) {
		if len(c.shows) > 0 {
			check(path, c.ops[0], c.shows)
		}
	})
	if checked < 300 {
		t.Errorf("only %d columns checked: the declared commands don't have theirs", checked)
	}
	for id, cs := range map[string][]column{
		"start-playbook-run": runInfo, "deploy-stack": deploymentInfo, "undeploy-stack": deploymentInfo, "create-invite": inviteInfo,
	} {
		check(id, id, cs)
	}
	for _, c := range webhookInfo {
		if !slices.Contains(api.ByID("get-service-webhook").Response, "token."+c.path) {
			t.Errorf("get-service-webhook: there's no field %s", c.path)
		}
	}
	for kind, r := range refs {
		op := api.ByID(r.op)
		for _, f := range append([]string{r.id}, r.names...) {
			if !slices.Contains(op.Response, f) {
				t.Errorf("a %s is looked up by %s, which %s doesn't answer with", kind, f, r.op)
			}
		}
		for q := range r.query {
			if _, ok := op.QueryField(q); !ok {
				t.Errorf("a %s is looked up with ?%s=, which %s doesn't take", kind, q, r.op)
			}
		}
	}
}

// What the hand-written commands read and send are fields of the API.
func TestFieldsAreTheAPIs(t *testing.T) {
	for id, fields := range map[string]string{
		"start-device-login":       "device_code user_code verification_url verification_url_complete expires_at interval_seconds",
		"redeem-device-login":      "token user.email",
		"list-my-sessions":         "id current client_name expires_at idle_expires_at",
		"get-my-permissions":       "is_admin platform project.roles project.permissions",
		"start-playbook-run":       "id status error.code error.message",
		"deploy-stack":             "id status",
		"undeploy-stack":           "id status",
		"restore-stack-revision":   "revision.number revision.restored_from deployment.id deployment.status",
		"refresh-service":          "outcome deployment_id",
		"list-stack-deployments":   "id created_at service_name action",
		"create-stack":             "id content latest_revision.number deployment.id",
		"create-stack-revision":    "number deployment.id",
		"create-resource":          "id latest_revision.number deployment.id",
		"create-resource-revision": "number deployment.id",
		"get-stack":                "id content latest_revision.number",
		"validate-stack":           "valid errors warnings",
		"validate-playbook":        "valid errors warnings",
		"create-service-webhook":   "url",
		"create-join-token":        "token",
		"get-service-webhook":      "token",
		"get-job": "name playbook.kind playbook.id playbook.platform_playbook_id playbook.builtin_key playbook.name " +
			"playbook.version playbook.content_hash",
		"get-playbook":          "content content_hash version",
		"get-platform-playbook": "content content_hash version",
		"get-builtin-playbook":  "content content_hash",
		"list-playbook-runs":    "id playbook.content_hash",
		"get-playbook-run":      "playbook_content",
	} {
		for f := range strings.FieldsSeq(fields) {
			if !slices.Contains(api.ByID(id).Response, f) {
				t.Errorf("%s doesn't answer with %s", id, f)
			}
		}
	}
	for id, fields := range map[string]string{
		"start-device-login": "client_name", "redeem-device-login": "device_code",
		"start-playbook-run": "builtin platform_playbook_id playbook_id extra_vars mode server_ids timeout_seconds",
		"deploy-stack":       "trigger expected_revision timeout_seconds", "undeploy-stack": "trigger confirm forget timeout_seconds",
		"restore-stack-revision": "description deploy trigger timeout_seconds", "refresh-service": "trigger",
		"create-stack":             "name content source description revision_description deploy trigger timeout_seconds",
		"create-stack-revision":    "content base_revision source description deploy trigger timeout_seconds",
		"create-resource":          "name content namespace description revision_description deploy trigger timeout_seconds adopt",
		"create-resource-revision": "content base_revision description deploy trigger timeout_seconds adopt",
		"validate-stack":           "content stack_name", "create-invite": "email grants",
		"resume-job": "approve_content_hash", "update-job": "approve_content_hash",
	} {
		for f := range strings.FieldsSeq(fields) {
			if _, ok := api.ByID(id).BodyField(f); !ok {
				t.Errorf("%s takes no %s", id, f)
			}
		}
	}
}

// A declared command has no flag for a field that isn't text, a number, a
// switch or a list of texts, unless the flag parses its value into the
// field's: it would send it wrong.
func TestNoFlagForJSON(t *testing.T) {
	walk(rootCommand(), name, func(path string, c *command) {
		flags := map[string]bool{}
		c.flagSet(path, &options{}).VisitAll(func(f *flag.Flag) { flags[f.Name] = true })
		for _, id := range c.ops {
			op := api.ByID(id)
			for _, f := range slices.Concat(op.Query, op.Body) {
				if f.Type == api.JSON && flags[flagOf(f).flag] && flagOf(f).parse == nil {
					t.Errorf("%s: --%s is for %s, which isn't text", path, flagOf(f).flag, f.Name)
				}
			}
		}
	})
}
