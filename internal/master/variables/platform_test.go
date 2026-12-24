package variables_test

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/platformvariables"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/platform/redact"
)

// platform is the platform's variables of a world, and an admin's context.
type platform struct {
	t     *testing.T
	s     *platformvariables.Service
	admin context.Context
}

func newPlatform(t *testing.T, s *variables.Service, w *testworld.World) platform {
	t.Helper()
	return platform{
		t: t, s: platformvariables.New(w.DB, w.RBAC, w.Keyring, w.Audit, s),
		admin: testworld.As(t.Context(), w.User(t, rbac.AdminRole)),
	}
}

// create creates a platform variable called name, with the value v, that
// every project may use.
func (p platform) create(name, v string, isSecret bool) variables.Variable {
	p.t.Helper()
	return p.createScoped(name, v, isSecret, variables.EveryProject)
}

// createScoped creates a platform variable called name, with the value v and
// the scope.
func (p platform) createScoped(name, v string, isSecret bool, scope variables.PlatformScope) variables.Variable {
	p.t.Helper()
	created, err := p.s.Create(p.admin, platformvariables.NewVariable{
		NewVariable: variables.NewVariable{Name: name, Secret: isSecret, Value: value(v)}, Scope: scope,
	})
	if err != nil {
		p.t.Fatalf("creating the platform variable %s: %v", name, err)
	}
	return created
}

// A name is the project's own variable when it has one, and otherwise the
// platform's, for each of the lookups: the value, whether it's secret, and
// whether it's missing are the winning variable's.
func TestPlatformLookups(t *testing.T) {
	s, w, _ := newService(t)
	pl := newPlatform(t, s, w)
	owner := w.User(t)
	a, b := w.Project(t, owner), w.Project(t, owner)
	ctx := testworld.As(t.Context(), owner)
	host := pl.create("SMTP_HOST", "smtp.platform.test", false)
	token := pl.create("API_TOKEN", "the platform's token", true)
	plain := pl.create("COLOR", "platform blue", false)
	// The project a has its own API_TOKEN, plain, and COLOR, secret, and a
	// variable that the platform has none of.
	ownToken := create(t, s, owner, a, "API_TOKEN", "a's plain token", false)
	ownColor := create(t, s, owner, a, "COLOR", "a's secret color", true)
	only := create(t, s, owner, a, "ONLY_A", "a's alone", false)

	all := []string{"API_TOKEN", "COLOR", "ONLY_A", "SMTP_HOST"}
	got, err := s.Resolve(t.Context(), a, all, nil)
	checkResolved(t, "Resolve in the project that overrides two", got, err, resolved(ownToken, "a's plain token"),
		resolved(ownColor, "a's secret color"), resolved(only, "a's alone"), resolved(host, "smtp.platform.test"))
	got, err = s.Resolve(t.Context(), b, []string{"API_TOKEN", "SMTP_HOST"}, []string{"COLOR", "ONLY_A", "NOWHERE"})
	checkResolved(t, "Resolve in the project that has none", got, err, resolved(token, "the platform's token"),
		resolved(plain, "platform blue"), resolved(host, "smtp.platform.test"))

	_, err = s.Resolve(t.Context(), b, []string{"SMTP_HOST", "ONLY_A", "NOWHERE"}, nil)
	checkError(t, "names that neither has", err, apperr.Validation, variables.CodeMissing,
		"variables[0].name: NOWHERE", "variables[1].name: ONLY_A")
	checkMessage(t, "names that neither has", err, "neither the project nor the platform has the variables NOWHERE, ONLY_A")

	for _, tc := range []struct {
		project string
		kinds   map[string]bool
		missing []string
	}{
		{a, map[string]bool{"API_TOKEN": false, "COLOR": true, "ONLY_A": false, "SMTP_HOST": false}, []string{"NOWHERE"}},
		{b, map[string]bool{"API_TOKEN": true, "COLOR": false, "SMTP_HOST": false}, []string{"NOWHERE", "ONLY_A"}},
	} {
		names := append([]string{"NOWHERE", "NOWHERE"}, all...)
		if kinds, err := s.Kinds(t.Context(), tc.project, names); err != nil || !maps.Equal(kinds, tc.kinds) {
			t.Errorf("Kinds = %v, %v, want %v", kinds, err, tc.kinds)
		}
		if missing, err := s.Missing(t.Context(), tc.project, names); err != nil || !slices.Equal(missing, tc.missing) {
			t.Errorf("Missing = %q, %v, want %q", missing, err, tc.missing)
		}
	}

	// Once its own is deleted, the project gets the platform's. Once the
	// platform's is deleted too, it's missing.
	if err := s.Delete(ctx, a, "API_TOKEN"); err != nil {
		t.Fatal(err)
	}
	got, err = s.Resolve(t.Context(), a, []string{"API_TOKEN"}, nil)
	checkResolved(t, "Resolve once the project's own is deleted", got, err, resolved(token, "the platform's token"))
	if err := pl.s.Delete(pl.admin, "API_TOKEN"); err != nil {
		t.Fatal(err)
	}
	_, err = s.Resolve(t.Context(), a, []string{"API_TOKEN"}, nil)
	checkError(t, "Resolve once both are deleted", err, apperr.Validation, variables.CodeMissing,
		"variables[0].name: API_TOKEN")

	// The batches, whose names the query has twice, find both, in order.
	var names []string
	for i := range 1500 {
		names = append(names, fmt.Sprintf("B%04d", i))
	}
	want := []variables.Resolved{
		resolved(create(t, s, owner, b, "B0000", "b's", false), "b's"),
		resolved(pl.create("B0499", "the platform's", false), "the platform's"),
		resolved(create(t, s, owner, b, "B0500", "b's own", false), "b's own"),
		resolved(pl.create("B1499", "the platform's last", false), "the platform's last"),
	}
	pl.create("B0500", "overridden", false)
	got, err = s.Resolve(t.Context(), b, nil, names)
	checkResolved(t, "Resolve of 1,500 names", got, err, want...)
}

// A variable of the platform playbooks doesn't exist for a project (RES-10):
// neither Resolve nor Kinds finds it, Missing names it, and the project's
// own of the same name is what its playbooks, stacks and commands get. A
// platform playbook's run gets it only when the playbook declares it. In
// the run of a playbook that declares any, every name is the platform's
// alone, or nothing: never the project's (the user's decision of
// 2026-12-24). A platform playbook that declares nothing resolves names as
// a project does.
func TestPlatformOnlyVariables(t *testing.T) {
	s, w, _ := newService(t)
	pl := newPlatform(t, s, w)
	owner := w.User(t)
	a, b := w.Project(t, owner), w.Project(t, owner)
	token := pl.createScoped("PP_TOKEN", "the platform playbooks' token", true, variables.PlatformPlaybooks)
	host := pl.create("SMTP_HOST", "smtp.platform.test", false)
	// The project a has its own PP_TOKEN and SMTP_HOST, and b neither.
	ownToken := create(t, s, owner, a, "PP_TOKEN", "a's own token", true)
	ownHost := create(t, s, owner, a, "SMTP_HOST", "smtp.a.test", false)
	all := []string{"PP_TOKEN", "SMTP_HOST"}

	// The project's own lookups.
	_, err := s.Resolve(t.Context(), b, all, nil)
	checkError(t, "Resolve of a platform playbooks' variable in a project", err, apperr.Validation, variables.CodeMissing,
		"variables[0].name: PP_TOKEN")
	checkMessage(t, "Resolve of a platform playbooks' variable in a project", err,
		"neither the project nor the platform has the variable PP_TOKEN")
	got, err := s.Resolve(t.Context(), b, nil, all)
	checkResolved(t, "Resolve of it as an optional name", got, err, resolved(host, "smtp.platform.test"))
	got, err = s.Resolve(t.Context(), a, all, nil)
	checkResolved(t, "Resolve in the project that has its own", got, err, resolved(ownToken, "a's own token"),
		resolved(ownHost, "smtp.a.test"))
	for _, tc := range []struct {
		project string
		kinds   map[string]bool
		missing []string
	}{
		{a, map[string]bool{"PP_TOKEN": true, "SMTP_HOST": false}, nil},
		{b, map[string]bool{"SMTP_HOST": false}, []string{"PP_TOKEN"}},
	} {
		if kinds, err := s.Kinds(t.Context(), tc.project, all); err != nil || !maps.Equal(kinds, tc.kinds) {
			t.Errorf("Kinds = %v, %v, want %v", kinds, err, tc.kinds)
		}
		if missing, err := s.Missing(t.Context(), tc.project, all); err != nil || !slices.Equal(missing, tc.missing) {
			t.Errorf("Missing = %q, %v, want %q", missing, err, tc.missing)
		}
	}
	// A project's list of the platform's variables doesn't show it.
	listed, err := pl.s.ListInProject(testworld.As(t.Context(), owner), b, "", 100, true)
	if err != nil || len(listed) != 1 || listed[0].Name != "SMTP_HOST" {
		t.Errorf("ListInProject = %+v, %v, want SMTP_HOST alone", listed, err)
	}

	// A platform playbook that doesn't declare it doesn't get it either.
	undeclared := variables.ForPlatformPlaybook(nil)
	_, err = s.ResolveFor(t.Context(), b, undeclared, all, nil)
	checkError(t, "ResolveFor of a platform playbook that doesn't declare it", err, apperr.Validation,
		variables.CodeMissing, "variables[0].name: PP_TOKEN")
	got, err = s.ResolveFor(t.Context(), a, undeclared, all, nil)
	checkResolved(t, "ResolveFor of it in the project that has its own", got, err, resolved(ownToken, "a's own token"),
		resolved(ownHost, "smtp.a.test"))

	// One that declares it gets the platform's, which the project's own
	// never replaces; and the platform's SMTP_HOST, which every project may
	// use, though the project a has its own.
	declared := variables.ForPlatformPlaybook([]string{"PP_TOKEN", "PP_TOKEN"})
	for _, p := range []string{a, b} {
		got, err = s.ResolveFor(t.Context(), p, declared, all, nil)
		checkResolved(t, "ResolveFor of a platform playbook that declares them", got, err,
			resolved(token, "the platform playbooks' token"), resolved(host, "smtp.platform.test"))
	}
	// A name that the platform hasn't is missing, though the project has
	// one, whether the playbook declares it or not: a project's own never
	// applies in such a run, as its PROXMOX_HOST would redirect the token.
	own := create(t, s, owner, a, "OWN", "a's own", false)
	declared = variables.ForPlatformPlaybook([]string{"NOT_YET", "PP_TOKEN"})
	_, err = s.ResolveFor(t.Context(), a, declared, []string{"OWN", "NOT_YET", "NOWHERE", "PP_TOKEN", "SMTP_HOST"}, nil)
	checkError(t, "ResolveFor of names that the platform hasn't", err, apperr.Validation, variables.CodeMissing,
		"variables[0].name: NOT_YET", "variables[1].name: NOWHERE", "variables[2].name: OWN")
	checkMessage(t, "ResolveFor of names that the platform hasn't", err,
		"the platform has no variables NOT_YET, NOWHERE, OWN for the platform playbook: one that names platform-only "+
			"variables takes all of its variables from the platform alone, the platform's that every project may use "+
			"and those of the platform playbooks that it names, never the project's")
	got, err = s.ResolveFor(t.Context(), a, declared, []string{"SMTP_HOST"}, []string{"OWN", "PP_TOKEN"})
	checkResolved(t, "ResolveFor of an optional name that the platform hasn't", got, err,
		resolved(token, "the platform playbooks' token"), resolved(host, "smtp.platform.test"))
	// A variable of the platform playbooks that it doesn't declare isn't
	// its either, and the project's of that name doesn't apply.
	pl.createScoped("PP_OTHER", "another platform playbooks' token", true, variables.PlatformPlaybooks)
	create(t, s, owner, a, "PP_OTHER", "a's other", true)
	_, err = s.ResolveFor(t.Context(), a, declared, []string{"PP_OTHER"}, nil)
	checkError(t, "ResolveFor of a variable of the platform playbooks that it doesn't declare", err, apperr.Validation,
		variables.CodeMissing, "variables[0].name: PP_OTHER")
	// A platform playbook that declares nothing resolves as a project does.
	got, err = s.ResolveFor(t.Context(), a, variables.ForPlatformPlaybook(nil), []string{"OWN", "SMTP_HOST"}, nil)
	checkResolved(t, "ResolveFor of a platform playbook that declares nothing", got, err, resolved(own, "a's own"),
		resolved(ownHost, "smtp.a.test"))

	// Once its scope is every project's, projects get it, and theirs win.
	if _, err := pl.s.Update(pl.admin, "PP_TOKEN", platformvariables.Update{Scope: new(variables.EveryProject)}); err != nil {
		t.Fatal(err)
	}
	token.Scope = variables.EveryProject
	got, err = s.Resolve(t.Context(), b, []string{"PP_TOKEN"}, nil)
	checkResolved(t, "Resolve once every project may use it", got, err, resolved(token, "the platform playbooks' token"))
	got, err = s.Resolve(t.Context(), a, []string{"PP_TOKEN"}, nil)
	checkResolved(t, "Resolve of it in the project that has its own", got, err, resolved(ownToken, "a's own token"))
}

// Every project's mask set holds the values of the platform's secret
// variables that every project may use, each under its name, even one that
// the project overrides, but none of the platform playbooks' (RES-10). The
// project's own variables come first, then the platform's, then the
// registries' passwords, whose label masks a value that they share.
func TestPlatformMaskSet(t *testing.T) {
	s, w, _, o := newServices(t)
	pl := newPlatform(t, s, w)
	owner := w.User(t)
	p, empty := w.Project(t, owner), w.Project(t, owner)
	pl.create("API_TOKEN", "the platform's token", true)
	pl.create("SMTP_HOST", "smtp.platform.test, in the clear", false)
	pl.create("A_SHARED", "shared with the project", true)
	pl.create("SHARED", "shared with a registry", true)
	pl.createScoped("PP_TOKEN", "the platform playbooks' token", true, variables.PlatformPlaybooks)
	create(t, s, owner, p, "API_TOKEN", "the project's own token", true)
	create(t, s, owner, p, "Z_SHARED", "shared with the project", true)
	if _, err := o.registries.Create(testworld.As(t.Context(), owner), p, registries.NewRegistry{
		Name: "lab", URL: "ghcr.io", Username: "lab", Password: value("shared with a registry"),
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ project, in, want string }{
		{p, "the platform's token", "[masked:API_TOKEN]"},
		{p, "the project's own token", "[masked:API_TOKEN]"},
		{p, "shared with the project", "[masked:Z_SHARED]"},
		{p, "shared with a registry", "[masked:SHARED]"},
		{p, "smtp.platform.test, in the clear", "smtp.platform.test, in the clear"},
		{empty, "the platform's token", "[masked:API_TOKEN]"},
		{empty, "the project's own token", "the project's own token"},
		{empty, "shared with the project", "[masked:A_SHARED]"},
		// Not a variable of the platform playbooks, which no project's
		// stream may print, and whose set would tell its writer how much of
		// a guess is right (RES-10).
		{p, "the platform playbooks' token", "the platform playbooks' token"},
		{empty, "the platform playbooks' token", "the platform playbooks' token"},
	} {
		if got := maskSet(t, s, tc.project).MaskString(tc.in); got != tc.want {
			t.Errorf("%q is masked as %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Every committed change to a platform variable drops the mask set of every
// project, once it has committed, one that's being built included. A set
// from before stays as it was, for the stream that started with it.
func TestPlatformMaskSetCache(t *testing.T) {
	s, w, _ := newService(t)
	pl := newPlatform(t, s, w)
	owner := w.User(t)
	projects := []string{w.Project(t, owner), w.Project(t, owner)}

	// sets are the sets that were built as a change dropped them.
	var sets []*redact.Set
	variables.OnInvalidate(s, func(projectID string) {
		if projectID != "" {
			t.Errorf("a change to a platform variable dropped the set of the project %s alone", projectID)
		}
		for _, p := range projects {
			if variables.Cached(s, p) {
				t.Errorf("the set of the project %s is still cached", p)
			}
			sets = append(sets, maskSet(t, s, p))
		}
	})
	update := func(upd variables.Update) func() error {
		return func() error {
			_, err := pl.s.Update(pl.admin, "API_TOKEN", platformvariables.Update{Update: upd})
			return err
		}
	}
	for _, step := range []struct {
		what             string
		change           func() error
		masked, unmasked []string
	}{
		{"a new plain variable", func() error { pl.create("API_TOKEN", "the first token", false); return nil },
			nil, []string{"the first token"}},
		{"the secret flag", update(variables.Update{Secret: ptr(true)}), []string{"the first token"}, nil},
		{"a new value", update(variables.Update{Value: value("the second token")}),
			[]string{"the second token"}, []string{"the first token"}},
		{"a new description", update(variables.Update{Description: ptr("For the provider.")}),
			[]string{"the second token"}, nil},
		{"the deletion", func() error { return pl.s.Delete(pl.admin, "API_TOKEN") }, nil, []string{"the second token"}},
	} {
		var before []*redact.Set
		for _, p := range projects {
			before = append(before, maskSet(t, s, p))
		}
		sets = nil
		if err := step.change(); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
		if len(sets) != len(projects) {
			t.Fatalf("%s dropped the sets %d times, want once", step.what, len(sets)/len(projects))
		}
		for i, set := range sets {
			checkMasks(t, "the set built as "+step.what+" dropped it", set, step.masked, step.unmasked)
			if set == before[i] {
				t.Errorf("%s left the set of the project %d", step.what, i)
			}
		}
	}
	// An update that changes nothing drops nothing.
	pl.create("API_TOKEN", "the third token", true)
	sets = nil
	if err := update(variables.Update{Value: value("the third token"), Secret: ptr(true)})(); err != nil || sets != nil {
		t.Errorf("an update that changes nothing: %v, and it dropped the sets %d times", err, len(sets))
	}

	// A change that commits while a set is built keeps it from being cached,
	// for every project whose set is. The sets are dropped first, so that
	// they're built.
	variables.OnInvalidate(s, nil)
	s.InvalidateAll()
	changed := false
	built, err := variables.MaskSetThen(t.Context(), s, projects[0], func() {
		other, err := variables.MaskSetThen(t.Context(), s, projects[1], func() {
			if err := update(variables.Update{Value: value("the fourth token")})(); err != nil {
				t.Fatal(err)
			}
			changed = true
		})
		if err != nil {
			t.Fatal(err)
		}
		checkMasks(t, "the second set that was being built", other, []string{"the third token"}, nil)
	})
	if err != nil || !changed {
		t.Fatalf("building the sets: %v, with the change %t", err, changed)
	}
	checkMasks(t, "the set that was being built", built, []string{"the third token"}, nil)
	for _, p := range projects {
		if variables.Cached(s, p) {
			t.Errorf("the set of the project %s, built before the change, is cached", p)
		}
		checkMasks(t, "the next set", maskSet(t, s, p), []string{"the fourth token"}, []string{"the third token"})
	}
}

// A secret of the platform playbooks is in the mask set of the run of a
// platform playbook that declares it alone (RES-10): MaskSetFor adds it to
// the project's set for that Reach, under its name, and for no other. No
// streaming redactor of another set holds back a prefix of it, which would
// tell whoever writes to the stream how much of a guess is right.
func TestPlatformOnlyMaskSet(t *testing.T) {
	s, w, _ := newService(t)
	pl := newPlatform(t, s, w)
	owner := w.User(t)
	p := w.Project(t, owner)
	const token, other = "pp-0123456789abcdef-token", "pp-other-fedcba9876543210"
	pl.createScoped("PP_TOKEN", token, true, variables.PlatformPlaybooks)
	pl.createScoped("PP_OTHER", other, true, variables.PlatformPlaybooks)
	pl.createScoped("PP_PLAIN", "a plain one of theirs", false, variables.PlatformPlaybooks)
	pl.create("API_TOKEN", "the platform's token", true)
	create(t, s, owner, p, "OWN", "the project's own secret", true)

	for _, tc := range []struct {
		what     string
		reach    variables.Reach
		masked   []string
		unmasked []string
	}{
		{"a project's", variables.Reach{}, []string{"the platform's token", "the project's own secret"},
			[]string{token, other, "a plain one of theirs"}},
		{"a platform playbook that declares nothing", variables.ForPlatformPlaybook(nil),
			[]string{"the platform's token"}, []string{token, other}},
		{"a platform playbook that declares PP_TOKEN", variables.ForPlatformPlaybook([]string{"PP_TOKEN", "API_TOKEN", "NOWHERE"}),
			[]string{token, "the platform's token", "the project's own secret"}, []string{other, "a plain one of theirs"}},
	} {
		set, err := s.MaskSetFor(t.Context(), p, tc.reach)
		if err != nil {
			t.Fatal(err)
		}
		checkMasks(t, tc.what, set, tc.masked, tc.unmasked)
		// A prefix of a value that the set doesn't mask passes at once.
		var b bytes.Buffer
		rw := redact.NewWriter(&b, set)
		if _, err := rw.Write([]byte("filler " + token[:10])); err != nil {
			t.Fatal(err)
		}
		held := b.String() != "filler "+token[:10]
		if declares := slices.Contains(tc.masked, token); held != declares {
			t.Errorf("%s: the redactor holds back a prefix of PP_TOKEN: %t, want %t", tc.what, held, declares)
		}
	}
	got := maskSet(t, s, p).MaskString("x " + token + " y")
	if got != "x "+token+" y" {
		t.Errorf("the project's set masks PP_TOKEN: %q", got)
	}
	set, err := s.MaskSetFor(t.Context(), p, variables.ForPlatformPlaybook([]string{"PP_TOKEN"}))
	if err != nil {
		t.Fatal(err)
	}
	if got := set.MaskString("x " + token + " y"); got != "x [masked:PP_TOKEN] y" {
		t.Errorf("the declaring run's set masks PP_TOKEN as %q", got)
	}
}

// Which variable a name resolves to doesn't depend on the order of the rows,
// which SQL doesn't promise: each name is chosen once, whether the
// project's row or the platform's comes first (#247's review).
func TestChooseOrder(t *testing.T) {
	declared := variables.ForPlatformPlaybook([]string{"PP"})
	for _, tc := range []struct {
		rows  []string
		reach variables.Reach
		want  []string
	}{
		{[]string{"PP project", "PP platform_playbooks"}, variables.Reach{}, []string{"PP project"}},
		{[]string{"PP platform_playbooks", "PP project"}, variables.Reach{}, []string{"PP project"}},
		{[]string{"PP platform_playbooks", "PP project"}, declared, []string{"PP platform_playbooks"}},
		{[]string{"PP project", "PP platform_playbooks"}, declared, []string{"PP platform_playbooks"}},
		{[]string{"A every_project", "A project", "B project", "PP platform_playbooks"}, variables.Reach{},
			[]string{"A project", "B project"}},
		{[]string{"A project", "A every_project", "PP platform_playbooks"}, variables.ForPlatformPlaybook([]string{"A"}),
			[]string{"A every_project"}},
		// In a declaring run, every name is the platform's alone.
		{[]string{"A project", "A every_project", "B project", "PP platform_playbooks", "Q platform_playbooks"}, declared,
			[]string{"A every_project", "PP platform_playbooks"}},
		{[]string{"B project"}, variables.ForPlatformPlaybook(nil), []string{"B project"}},
	} {
		if got := variables.Chosen(tc.rows, tc.reach); !slices.Equal(got, tc.want) {
			t.Errorf("choose(%q) = %q, want %q", tc.rows, got, tc.want)
		}
	}
}
