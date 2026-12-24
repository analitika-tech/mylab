package labctl

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/analitika-tech/mylab/internal/platform/tokenpresets"
)

// The columns of the personal access tokens (LATER-01).
var (
	tokenCols = cols("NAME name, STATUS status, PERMISSIONS permissions, PROJECTS project_ids, EXPIRES expires_at, " +
		"LAST_USED last_used_at, ID id")
	tokenInfo = cols("ID id, Name name, Status status, Permissions permissions, Projects project_ids, Expires expires_at, " +
		"Created created_at, Last_used last_used_at, Last_used_IP last_used_ip, Revoked revoked_at, " +
		"Revoked_reason revoked_reason, Revoked_by revoked_by")
)

// tokenPrefix starts every personal access token.
const tokenPrefix = "mlp_"

func tokenCommands() *command {
	token := []arg{{"token", "token_id", "token"}}
	return group("token", "Your personal access tokens, for scripts and CI",
		spec{name: "list", op: "list-my-tokens", cols: tokenCols,
			doc: "The active tokens, and those that were revoked or expired in the last 30 days."}.command(),
		spec{name: "get", op: "get-my-token", args: token, cols: tokenInfo}.command(),
		tokenCreateCommand(),
		spec{name: "revoke", op: "revoke-my-token", args: token, done: "Token revoked.",
			doc: "From the next request on, it gets a 401. The runs and deployments that it started go on."}.command(),
		tokenPresetsCommand(),
	)
}

// tokenCreateCommand creates a token, and prints it once.
func tokenCreateCommand() *command {
	var (
		permissions, projects stringList
		presets               stringList
		expiresIn             string
	)
	return &command{
		name: "create", args: "<name>", nargs: 1, summary: "Create a personal access token, which it prints once",
		ops: []string{"create-my-token"}, shows: tokenInfo,
		doc: `A token authenticates as you, as a session does, but works per project: it
may do only what both its permissions and yours allow, and only in the
projects of --limit-project, at least one. Its permissions are project
permissions, each of which you hold in each of its projects. It can't
manage your account, your sessions or your tokens. --preset adds a
preset's permissions, which labctl token presets lists, such as
provisioning. Once it's revoked or expired, it does nothing more: what it
set up, such as a git binding or a check, stops with it.

It prints the token alone on stdout, once: the master keeps only its hash.
Keep it as a CI job's secret, and use it as MYLAB_TOKEN, with MYLAB_URL,
or with labctl login --token-file. Seven days before it expires, you get an
email. Only a session may create a token: run labctl login first.`,
		flags: func(fs *flag.FlagSet) {
			fs.Var(&permissions, "permission", "a `permission` of the catalog that the token may use, such as servers.read; repeat it for more")
			fs.Var(&presets, "preset", "add the permissions of this `preset`, such as provisioning; repeat it for more")
			fs.Var(&projects, "limit-project", "the `project` in which the token works, by its name or ID (required); repeat it for more")
			fs.StringVar(&expiresIn, "expires-in", "", "when the token expires, from 1d to 366d, or a duration such as 36h (required)")
		},
		run: func(ctx context.Context, a *app, in call) error {
			perms := slices.Clone([]string(permissions))
			for _, name := range presets {
				p, ok := tokenpresets.Lookup(name)
				if !ok {
					return usagef("there's no preset %q: the presets are %s", name, strings.Join(tokenpresets.Names(), ", "))
				}
				perms = append(perms, p.Permissions...)
			}
			if len(perms) == 0 {
				return usagef("give the token's permissions with --permission, --preset, or both")
			}
			if len(projects) == 0 {
				return usagef("give the token's projects with --limit-project: a token works per project")
			}
			slices.Sort(perms)
			perms = slices.Compact(perms)
			if expiresIn == "" {
				return usagef("give --expires-in, such as 90d: no token lives forever")
			}
			life, err := parseLifetime(expiresIn)
			if err != nil {
				return usagef("--expires-in: %v", err)
			}
			body := map[string]any{
				"name": in.args[0], "permissions": perms,
				"expires_at": a.Now().Add(life).UTC().Format(time.RFC3339),
			}
			ids := make([]string, len(projects))
			for i, p := range projects {
				if ids[i], err = a.resolve(ctx, "project", p); err != nil {
					return err
				}
			}
			body["project_ids"] = ids
			res, err := a.do(ctx, "create-my-token", nil, nil, body, "labctl token list")
			if err != nil {
				return err
			}
			if a.opts.output != "table" {
				_, err := a.printJSON(res.Body)
				return err
			}
			var t struct {
				Token     string    `json:"token"`
				Name      string    `json:"name"`
				ExpiresAt time.Time `json:"expires_at"`
			}
			if err := res.Decode(&t); err != nil {
				return err
			}
			if _, err := fmt.Fprintln(a.Stdout, t.Token); err != nil {
				return err
			}
			a.notef("Created the token %s, which expires at %s. It's shown only now: keep it secret.", t.Name,
				t.ExpiresAt.UTC().Format(time.RFC3339))
			return nil
		},
	}
}

// parseLifetime returns how long a token lives: a number of days, such as
// 90d, or a duration of Go's form, such as 36h.
func parseLifetime(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("%q isn't a number of days, such as 90d", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%q is neither a number of days, such as 90d, nor a duration, such as 36h", s)
	}
	return d, nil
}

// tokenPresetsCommand lists the presets of --preset.
func tokenPresetsCommand() *command {
	return &command{
		name: "presets", nargs: 0, summary: "List the presets of token create's --preset, with their permissions",
		run: func(_ context.Context, a *app, _ call) error {
			all := tokenpresets.All()
			if a.opts.output != "table" {
				items := make([]map[string]any, len(all))
				for i, p := range all {
					items[i] = map[string]any{"name": p.Name, "description": p.Description, "permissions": p.Permissions}
				}
				b, err := json.Marshal(map[string]any{"items": items})
				if err != nil {
					return err
				}
				_, err = a.printJSON(b)
				return err
			}
			for _, p := range all {
				if _, err := fmt.Fprintf(a.Stdout, "%s: %s.\n  %s\n", p.Name, p.Description, strings.Join(p.Permissions, " ")); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// userTokenCommands are an admin's commands of a user's tokens.
func userTokenCommands() *command {
	user := []arg{{"user", "user_id", "user"}}
	return group("token", "A user's personal access tokens",
		spec{name: "list", op: "list-user-tokens", args: user, cols: tokenCols}.command(),
		spec{name: "revoke", op: "revoke-user-token", args: append(slices.Clip(user), arg{"token", "token_id", ""}),
			done: "Token revoked.", doc: "The token is given by its ID, which labctl user token list shows."}.command(),
	)
}

// isToken reports whether the context's credential is a personal access
// token, rather than a session.
func isToken(tok string) bool { return strings.HasPrefix(tok, tokenPrefix) }

// envToken is the context that MYLAB_TOKEN and MYLAB_URL make, without a
// config file, for CI: its name, which no saved context may have.
const envToken = "MYLAB_TOKEN"

// envContext returns the context of MYLAB_TOKEN, with MYLAB_URL, or "" when
// MYLAB_TOKEN isn't set, or --context names a context.
func (a *app) envContext() (string, error) {
	if a.opts.context != "" {
		return "", nil
	}
	tok := a.Getenv(envToken)
	if tok == "" {
		return "", nil
	}
	if a.Getenv("MYLAB_URL") == "" {
		return "", usagef("MYLAB_TOKEN needs MYLAB_URL: the URL of the master that issued it")
	}
	if !isToken(tok) {
		return "", usagef("MYLAB_TOKEN isn't a personal access token, which starts with %s", tokenPrefix)
	}
	return tok, nil
}

// usesToken reports whether the command's context authenticates with a
// personal access token.
func (a *app) usesToken() bool {
	if a.contextName == envToken {
		return true
	}
	f, err := a.load()
	if err != nil || a.contextName == "" || f.Contexts[a.contextName] == nil {
		return false
	}
	return isToken(f.Contexts[a.contextName].Token.Reveal())
}

// tokenEnded is the message of a personal access token that no longer
// authenticates.
func (a *app) tokenEnded() string {
	if a.contextName == envToken {
		return "the token in MYLAB_TOKEN has expired, or was revoked: create another with labctl token create"
	}
	return "your personal access token has expired, or was revoked: create another with labctl token create, " +
		"and run labctl login --token-file"
}
