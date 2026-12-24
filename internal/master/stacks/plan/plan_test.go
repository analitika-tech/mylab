package plan_test

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	composetypes "github.com/docker/cli/cli/compose/types"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/platformvariables"
	"github.com/analitika-tech/myLab/internal/master/projects"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/registries"
	"github.com/analitika-tech/myLab/internal/master/sshkeys"
	"github.com/analitika-tech/myLab/internal/master/stacks"
	"github.com/analitika-tech/myLab/internal/master/stacks/compose"
	"github.com/analitika-tech/myLab/internal/master/stacks/plan"
	"github.com/analitika-tech/myLab/internal/master/testworld"
	"github.com/analitika-tech/myLab/internal/master/variables"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// variable is a fake project variable.
type variable struct {
	id      string
	version int64
	secret  bool
	value   string
}

// fakeVars are a project's variables.
type fakeVars map[string]variable

func (f fakeVars) Kinds(_ context.Context, _ string, names []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, n := range names {
		if v, ok := f[n]; ok {
			out[n] = v.secret
		}
	}
	return out, nil
}

func (f fakeVars) Resolve(_ context.Context, _ string, required, optional []string) ([]variables.Resolved, error) {
	var out []variables.Resolved
	var missing []string
	for _, n := range slices.Sorted(slices.Values(slices.Concat(required, optional))) {
		v, ok := f[n]
		if !ok {
			if slices.Contains(required, n) {
				missing = append(missing, n)
			}
			continue
		}
		if len(out) > 0 && out[len(out)-1].Name == n {
			continue
		}
		out = append(out, variables.Resolved{ID: v.id, Name: n, Version: v.version, Secret: v.secret,
			Value: secret.FromString(v.value)})
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing %v", missing)
	}
	return out, nil
}

// fakeRegs are a project's registries' credentials, by host.
type fakeRegs map[string]string

func (f fakeRegs) Credentials(_ context.Context, _ string, hosts []string) (map[string]registries.Credential, error) {
	out := map[string]registries.Credential{}
	for _, h := range hosts {
		if pw, ok := f[h]; ok {
			out[h] = registries.Credential{Host: h, Username: "fake-user-" + h, Password: secret.FromString(pw)}
		}
	}
	return out, nil
}

// project is the fixtures' project.
func project() (fakeVars, fakeRegs) {
	vars := fakeVars{
		"TAG":         {id: "01a24bdc-0000-7000-8000-000000000001", version: 3, value: "1.10"},
		"LEVEL":       {id: "01a24bdc-0000-7000-8000-000000000002", version: 1, value: "debug"},
		"DB_PASSWORD": {id: "01a24bdc-0000-7000-8000-000000000003", version: 2, secret: true, value: "fake-db-password"},
		"API_TOKEN":   {id: "01a24bdc-0000-7000-8000-000000000004", version: 1, secret: true, value: "fake-api-token"},
	}
	regs := fakeRegs{
		"registry:5000": "fake-lab-password",
		"docker.io":     "fake-hub-password",
	}
	return vars, regs
}

func planOf(t *testing.T, vars fakeVars, regs fakeRegs, stack, content string) *plan.Plan {
	t.Helper()
	p, err := plan.New(vars, regs, 0).Plan(t.Context(), "p1", stack, stacks.Revision{
		Number: 4, Content: content, ContentHash: strings.Repeat("c", 64),
	})
	if err != nil {
		t.Fatalf("Plan = %v", err)
	}
	t.Cleanup(p.Wipe)
	return p
}

// render is a plan, as its golden file shows it.
func render(p *plan.Plan) string {
	var b strings.Builder
	b.WriteString("# The rewritten file\n" + p.Compose + "\n# env\n")
	for _, v := range p.Env {
		fmt.Fprintf(&b, "%s=%s\n", v.Name, v.Value.Reveal())
	}
	b.WriteString("\n# Objects\n")
	for _, o := range p.Objects {
		fmt.Fprintf(&b, "%s %s: %s", o.Kind, o.Key, o.Name)
		if o.Label != "" {
			fmt.Fprintf(&b, ", label %s", o.Label)
		}
		fmt.Fprintf(&b, ", data %q\n", o.Data.Reveal())
	}
	b.WriteString("\n# Registry hosts\n")
	for _, h := range p.Hosts {
		b.WriteString(h)
		for _, a := range p.Auth {
			if a.Host == h {
				fmt.Fprintf(&b, ", credentials of %s", a.Username)
			}
		}
		b.WriteString("\n")
	}
	b.WriteString("\n# Variables used\n")
	for _, u := range p.VariablesUsed {
		fmt.Fprintf(&b, "%s, version %d, secret %t\n", u.Name, u.Version, u.Secret)
	}
	return b.String()
}

// The planner's output for each fixture is its golden file's: the
// rewritten file, the objects with their names and labels, the env, and
// the registry hosts.
func TestGolden(t *testing.T) {
	files, err := filepath.Glob("testdata/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	vars, regs := project()
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			content, err := os.ReadFile(file) //nolint:gosec // G304: a fixture.
			if err != nil {
				t.Fatal(err)
			}
			got := render(planOf(t, vars, regs, "hello", string(content)))
			golden := strings.TrimSuffix(file, ".yml") + ".golden"
			if *update {
				if err := os.WriteFile(golden, []byte(got), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden) //nolint:gosec // G304: a fixture.
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("the plan of %s is\n%s\nwant\n%s", file, got, want)
			}
		})
	}
}

// docker/cli's loader gives the same services for the original file and
// the rewritten one: only the definitions of configs and secrets differ.
func TestRewriteKeepsServices(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.yml")
	vars, regs := project()
	for _, file := range files {
		content, err := os.ReadFile(file) //nolint:gosec // G304: a fixture.
		if err != nil {
			t.Fatal(err)
		}
		p := planOf(t, vars, regs, "hello", string(content))
		env := map[string]string{}
		for _, v := range p.Env {
			env[v.Name] = string(v.Value.Reveal())
		}
		before, err := compose.Load(string(content), env)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		after, err := compose.Load(p.Compose, env)
		if err != nil {
			t.Fatalf("%s, rewritten: %v", file, err)
		}
		// The loader's services come in a map's order.
		byName := func(a, b composetypes.ServiceConfig) int { return strings.Compare(a.Name, b.Name) }
		slices.SortFunc(before.Services, byName)
		slices.SortFunc(after.Services, byName)
		if !reflect.DeepEqual(before.Services, after.Services) {
			t.Errorf("%s: the services differ:\n%+v\n%+v", file, before.Services, after.Services)
		}
		for key, c := range after.Configs {
			if _, ok := before.Configs[key]; !ok {
				t.Errorf("%s: the rewritten file has a config %s more", file, key)
			}
			if bool(c.External.External) != (c.Name != "") {
				t.Errorf("%s: the config %s is %+v", file, key, c)
			}
		}
		if len(after.Configs) != len(before.Configs) || len(after.Secrets) != len(before.Secrets) {
			t.Errorf("%s: the configs or secrets differ in number", file)
		}
	}
}

// names returns the objects' names, by key.
func names(p *plan.Plan) map[string]string {
	out := map[string]string{}
	for _, o := range p.Objects {
		out[o.Kind+" "+o.Key] = o.Name
	}
	return out
}

const named = `services:
  web:
    image: registry:5000/whoami
    configs: [app]
    secrets: [pw]
configs:
  app:
    content: "level: ${LEVEL}\n"
secrets:
  pw:
    environment: DB_PASSWORD
`

// An object's name changes with its content, a config's or its variable's
// version, and with nothing else.
func TestNames(t *testing.T) {
	vars, regs := project()
	base := names(planOf(t, vars, regs, "hello", named))
	if again := names(planOf(t, vars, regs, "hello", named)); !reflect.DeepEqual(again, base) {
		t.Errorf("the same plan names %v, then %v", base, again)
	}
	if other := names(planOf(t, vars, regs, "hello", strings.Replace(named, "configs: [app]",
		"configs: [app]\n    deploy: {replicas: 3}", 1))); !reflect.DeepEqual(other, base) {
		t.Errorf("a change elsewhere in the file renamed %v to %v", base, other)
	}
	changed := names(planOf(t, vars, regs, "hello", strings.Replace(named, "level:", "verbosity:", 1)))
	if changed["config app"] == base["config app"] || changed["secret pw"] != base["secret pw"] {
		t.Errorf("a config's change named %v, then %v", base, changed)
	}
	// LEVEL's new value changes the config's content.
	level := vars["LEVEL"]
	level.value, level.version = "info", level.version+1
	vars["LEVEL"] = level
	changed = names(planOf(t, vars, regs, "hello", named))
	if changed["config app"] == base["config app"] {
		t.Errorf("a variable's change in a config's content kept %v", changed)
	}
	pw := vars["DB_PASSWORD"]
	pw.value, pw.version = "another-fake-password", pw.version+1
	vars["DB_PASSWORD"] = pw
	if changed = names(planOf(t, vars, regs, "hello", named)); changed["secret pw"] == base["secret pw"] {
		t.Errorf("a secret variable's new value kept %v", changed)
	}
}

// A secret's name doesn't depend on the value: two variables with the same
// value name two secrets.
func TestSecretNamesNotValues(t *testing.T) {
	vars, regs := project()
	api := vars["API_TOKEN"]
	api.value = vars["DB_PASSWORD"].value
	vars["API_TOKEN"] = api
	p := planOf(t, vars, regs, "hello", `services:
  web:
    image: registry:5000/whoami
    secrets: [a, b]
secrets:
  a:
    environment: DB_PASSWORD
  b:
    environment: API_TOKEN
`)
	n := names(p)
	if strings.TrimPrefix(n["secret a"], "hello_a_") == strings.TrimPrefix(n["secret b"], "hello_b_") {
		t.Errorf("two variables with the same value name %v", n)
	}
}

// A file that a variable's becoming secret made invalid is stack_invalid.
func TestBecameSecret(t *testing.T) {
	vars, regs := project()
	tag := vars["TAG"]
	tag.secret = true
	vars["TAG"] = tag
	_, err := plan.New(vars, regs, 0).Plan(t.Context(), "p1", "hello", stacks.Revision{
		Content: "services:\n  web:\n    image: registry:5000/whoami:${TAG}\n",
	})
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != "stack_invalid" {
		t.Errorf("a secret variable interpolated = %v", err)
	}
}

// A request that doesn't fit a message is deploy_payload_too_large, which
// names the largest objects first.
func TestTooLarge(t *testing.T) {
	vars, regs := project()
	content := `services:
  web:
    image: registry:5000/whoami
    configs: [small, big]
configs:
  small:
    content: "a"
  big:
    content: "` + strings.Repeat("b", 4096) + `"
`
	_, err := plan.New(vars, regs, 2048).Plan(t.Context(), "p1", "hello", stacks.Revision{Content: content})
	ae, ok := errors.AsType[*apperr.Error](err)
	if !ok || ae.Code != "deploy_payload_too_large" || len(ae.Details) != 3 || ae.Details[1].Location != "configs.big" ||
		ae.Details[1].Message != "4096 bytes" || ae.Details[2].Location != "configs.small" {
		t.Errorf("a request over the limit = %v, %+v", err, ae)
	}
	if _, err := plan.New(vars, regs, 0).Plan(t.Context(), "p1", "hello", stacks.Revision{Content: content}); err != nil {
		t.Errorf("the same request under the protocol's limit = %v", err)
	}
}

// With the project's variables, a deploy that lacks required variables is
// variables_missing, listing them all; one whose optional variables are
// missing has their defaults.
func TestMissingVariables(t *testing.T) {
	w := testworld.New(t)
	prj := projects.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	keys := sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, prj, regs, keys)
	owner := w.User(t)
	p := w.Project(t, owner)
	if _, err := vars.Create(testworld.As(t.Context(), owner), p, variables.NewVariable{Name: "TAG",
		Value: secret.FromString("1.10")}); err != nil {
		t.Fatal(err)
	}
	pl := plan.New(vars, regs, 0)
	_, err := pl.Plan(t.Context(), p, "hello", stacks.Revision{
		Content: "services:\n  web:\n    image: registry:5000/whoami:${TAG}\n    environment:\n" +
			"      A: ${ZETA}\n      B: ${ALPHA}\n      C: ${OPTIONAL:-x}\n",
	})
	ae, ok := errors.AsType[*apperr.Error](err)
	if !ok || ae.Code != "variables_missing" || len(ae.Details) != 2 || ae.Details[0].Message != "ALPHA" ||
		ae.Details[1].Message != "ZETA" {
		t.Errorf("a deploy without two variables = %v, %+v", err, ae)
	}
	got, err := pl.Plan(t.Context(), p, "hello", stacks.Revision{
		Content: "services:\n  web:\n    image: registry:5000/whoami:${TAG}\n    environment:\n      C: ${OPTIONAL:-x}\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer got.Wipe()
	if len(got.Env) != 1 || got.Env[0].Name != "TAG" || string(got.Env[0].Value.Reveal()) != "1.10" ||
		len(got.VariablesUsed) != 1 || got.VariablesUsed[0] != (plan.Used{Name: "TAG", Version: 1, Scope: variables.ScopeProject}) {
		t.Errorf("the plan's env is %v, and its variables %+v", got.Env, got.VariablesUsed)
	}
}

// A deploy gets the platform's variables that its project has none of its own
// for. Each change of the variable that wins, to another version or to the
// other variable, names the Swarm secret anew, so that the services get the
// new value. Whether a name is secret is the winning variable's.
func TestPlatformVariables(t *testing.T) {
	w := testworld.New(t)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, projects.New(w.DB, w.RBAC, w.Keyring, w.Audit), regs,
		sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit))
	platform := platformvariables.New(w.DB, w.RBAC, w.Keyring, w.Audit, vars)
	owner := w.User(t)
	p := w.Project(t, owner)
	ctx, admin := testworld.As(t.Context(), owner), testworld.As(t.Context(), w.User(t, rbac.AdminRole))
	pl := plan.New(vars, regs, 0)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	createPlatform := func(name, v string, isSecret bool) {
		t.Helper()
		_, err := platform.Create(admin, platformvariables.NewVariable{NewVariable: variables.NewVariable{Name: name, Secret: isSecret, Value: secret.FromString(v)}})
		must(err)
	}
	createOwn := func(name, v string, isSecret bool) {
		t.Helper()
		_, err := vars.Create(ctx, p, variables.NewVariable{Name: name, Secret: isSecret, Value: secret.FromString(v)})
		must(err)
	}
	createPlatform("GREETING", "platform", false)
	createPlatform("TOKEN", "the platform's token", true)

	const file = "services:\n  web:\n    image: whoami\n    environment:\n      GREETING: ${GREETING:-default}\n" +
		"    secrets: [token]\nsecrets:\n  token: {environment: TOKEN}\n"
	names := map[string]string{}
	check := func(what, greeting, token string, used ...plan.Used) {
		t.Helper()
		got, err := pl.Plan(t.Context(), p, "hello", stacks.Revision{Content: file})
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		defer got.Wipe()
		env := "default"
		if len(got.Env) == 1 {
			env = string(got.Env[0].Value.Reveal())
		}
		if env != greeting || len(got.Objects) != 1 || string(got.Objects[0].Data.Reveal()) != token ||
			!slices.Equal(got.VariablesUsed, used) {
			t.Errorf("%s: the greeting is %q, the objects %d, and the variables %+v; want %q, the token %q, and %+v", what, env,
				len(got.Objects), got.VariablesUsed, greeting, token, used)
		}
		name := got.Objects[0].Name
		if before, ok := names[name]; ok && before != token {
			t.Errorf("%s: the Swarm secret %s had another value before", what, name)
		}
		names[name] = token
	}
	greeting := plan.Used{Name: "GREETING", Version: 1, Scope: variables.ScopePlatform}
	token := plan.Used{Name: "TOKEN", Version: 1, Secret: true, Scope: variables.ScopePlatform}
	check("the platform's", "platform", "the platform's token", greeting, token)

	_, err := platform.Update(admin, "TOKEN", platformvariables.Update{Update: variables.Update{Value: secret.FromString("the platform's new token")}})
	must(err)
	token.Version = 2
	check("the platform's new value", "platform", "the platform's new token", greeting, token)

	createOwn("TOKEN", "the project's token", true)
	createOwn("GREETING", "project", false)
	own := func(u plan.Used) plan.Used { u.Version, u.Scope = 1, variables.ScopeProject; return u }
	check("the project's own", "project", "the project's token", own(greeting), own(token))
	must(vars.Delete(ctx, p, "TOKEN"))
	must(vars.Delete(ctx, p, "GREETING"))
	check("the platform's again", "platform", "the platform's new token", greeting, token)
	if len(names) != 3 {
		t.Errorf("the Swarm secrets are %v, want one name for each value", names)
	}

	// The default applies once neither has the variable.
	must(platform.Delete(admin, "GREETING"))
	check("the default", "default", "the platform's new token", token)
	must(platform.Delete(admin, "TOKEN"))
	_, err = pl.Plan(t.Context(), p, "hello", stacks.Revision{Content: file})
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != "variables_missing" || len(ae.Details) != 1 ||
		ae.Details[0].Message != "TOKEN" {
		t.Errorf("a deploy without the token = %v", err)
	}

	// The platform's secret can't be interpolated, and the project's plain
	// variable with its name can.
	createPlatform("COLOR", "the platform's secret color", true)
	color := stacks.Revision{Content: "services:\n  web:\n    image: whoami\n    environment:\n      COLOR: ${COLOR}\n"}
	_, err = pl.Plan(t.Context(), p, "hello", color)
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != stacks.ErrInvalid.Code {
		t.Errorf("interpolating the platform's secret = %v, want %v", err, stacks.ErrInvalid)
	}
	createOwn("COLOR", "blue", false)
	got, err := pl.Plan(t.Context(), p, "hello", color)
	if err != nil || len(got.Env) != 1 || string(got.Env[0].Value.Reveal()) != "blue" {
		t.Errorf("interpolating the project's plain variable = %+v, %v", got, err)
	}
}

// The plan's values never print.
func TestPlanDoesNotPrint(t *testing.T) {
	vars, regs := project()
	p := planOf(t, vars, regs, "hello", named)
	if s := fmt.Sprintf("%+v %v", *p, p.Objects); strings.Contains(s, "fake-db-password") || strings.Contains(s, "debug") {
		t.Errorf("a plan prints %s", s)
	}
}

// A platform variable of the platform playbooks (RES-10) doesn't exist for a
// deploy: as an environment variable, a default's, or a Swarm secret's, it's
// missing, or the project's own of the same name, and the validation, which
// previews and diffs share, finds it missing too.
func TestPlatformOnlyVariables(t *testing.T) {
	w := testworld.New(t)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, projects.New(w.DB, w.RBAC, w.Keyring, w.Audit), regs,
		sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit))
	platform := platformvariables.New(w.DB, w.RBAC, w.Keyring, w.Audit, vars)
	owner := w.User(t)
	p := w.Project(t, owner)
	ctx, admin := testworld.As(t.Context(), owner), testworld.As(t.Context(), w.User(t, rbac.AdminRole))
	for name, v := range map[string]string{"PP_TOKEN": "the platform playbooks' token", "PP_PLAIN": "the platform playbooks' plain"} {
		if _, err := platform.Create(admin, platformvariables.NewVariable{
			NewVariable: variables.NewVariable{Name: name, Secret: name == "PP_TOKEN", Value: secret.FromString(v)},
			Scope:       variables.PlatformPlaybooks,
		}); err != nil {
			t.Fatal(err)
		}
	}
	pl := plan.New(vars, regs, 0)
	const file = "services:\n  web:\n    image: whoami\n    environment:\n      PLAIN: ${PP_PLAIN:-default}\n" +
		"    secrets: [token]\nsecrets:\n  token: {environment: PP_TOKEN}\n"
	_, err := pl.Plan(t.Context(), p, "hello", stacks.Revision{Content: file})
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != "variables_missing" || len(ae.Details) != 1 ||
		ae.Details[0].Message != "PP_TOKEN" {
		t.Errorf("a deploy that uses the platform playbooks' token = %v, want variables_missing for PP_TOKEN", err)
	}
	_, err = pl.Plan(t.Context(), p, "hello", stacks.Revision{Content: "services:\n  web:\n    image: whoami\n" +
		"    environment:\n      PLAIN: ${PP_PLAIN}\n"})
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != "variables_missing" {
		t.Errorf("a deploy that interpolates the platform playbooks' plain variable = %v, want variables_missing", err)
	}
	if kinds, err := vars.Kinds(t.Context(), p, []string{"PP_TOKEN", "PP_PLAIN"}); err != nil || len(kinds) != 0 {
		t.Errorf("the kinds that a validation reads = %v, %v, want none", kinds, err)
	}

	// The project's own of the same names are what the deploy gets.
	for name, v := range map[string]string{"PP_TOKEN": "the project's token", "PP_PLAIN": "the project's plain"} {
		if _, err := vars.Create(ctx, p, variables.NewVariable{Name: name, Secret: name == "PP_TOKEN", Value: secret.FromString(v)}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := pl.Plan(t.Context(), p, "hello", stacks.Revision{Content: file})
	if err != nil {
		t.Fatal(err)
	}
	defer got.Wipe()
	if len(got.Env) != 1 || string(got.Env[0].Value.Reveal()) != "the project's plain" || len(got.Objects) != 1 ||
		string(got.Objects[0].Data.Reveal()) != "the project's token" {
		t.Errorf("the deploy with the project's own got %+v", got)
	}
	for _, u := range got.VariablesUsed {
		if u.Scope != variables.ScopeProject {
			t.Errorf("the deploy used %+v, want the project's", u)
		}
	}
}
