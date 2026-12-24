package compose_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/docker/cli/cli/compose/loader"
	"github.com/docker/cli/cli/compose/template"

	"github.com/analitika-tech/myLab/internal/master/stacks/compose"
)

// project is a fake project's variables: their names, and whether each is
// secret.
func project(vars map[string]bool) func([]string) (map[string]bool, error) {
	return func(names []string) (map[string]bool, error) {
		out := map[string]bool{}
		for _, n := range names {
			if secret, ok := vars[n]; ok {
				out[n] = secret
			}
		}
		return out, nil
	}
}

func validate(t *testing.T, content string, opts compose.Options) compose.Report {
	t.Helper()
	r, err := compose.Validate(content, opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // G304: a fixture of the test's.
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Each error of the master's rules, and the loader's schema error, fails
// its fixture at its line and column, with an actionable message.
func TestErrors(t *testing.T) {
	for file, want := range map[string]struct {
		location     string
		line, column int
		message      string
	}{
		"no-image.yml":         {"services.web", 2, 3, "has no image"},
		"build.yml":            {"services.web.build", 4, 5, "build and push the image, then set image"},
		"env-file.yml":         {"services.web.env_file", 4, 5, "use environment: with variables"},
		"config-file.yml":      {"configs.nginx.file", 6, 5, "use content: for configs and environment: for secrets"},
		"secret-file.yml":      {"secrets.db.file", 6, 5, "use content: for configs and environment: for secrets"},
		"bind-relative.yml":    {"services.web.volumes.1", 6, 9, "use a named volume or an absolute path"},
		"bind-home.yml":        {"services.web.volumes.0", 6, 17, "use a named volume or an absolute path"},
		"config-no-source.yml": {"configs.app", 5, 3, "give it content:, or external: true"},
		"secret-content.yml":   {"secrets.db.content", 6, 5, "environment: NAME"},
		"secret-env-name.yml":  {"secrets.db.environment", 6, 18, "isn't a variable's name"},
		"service-name.yml":     {"services.-web", 2, 3, "isn't letters and digits"},
		"schema-error.yml":     {"services.web.ports.0.target", 4, 22, "must be an integer"},
	} {
		r := validate(t, fixture(t, file), compose.Options{})
		if r.Valid {
			t.Errorf("%s: valid", file)
			continue
		}
		i := slices.IndexFunc(r.Errors, func(p compose.Problem) bool { return p.Location == want.location })
		if i < 0 {
			t.Errorf("%s: no error at %s: %+v", file, want.location, r.Errors)
			continue
		}
		if p := r.Errors[i]; p.Line != want.line || p.Column != want.column || !strings.Contains(p.Message, want.message) {
			t.Errorf("%s: the error is %+v, want line %d, column %d, with %q", file, p, want.line, want.column, want.message)
		}
		// One error each: the loader doesn't add its own for the same.
		if len(r.Errors) != 1 {
			t.Errorf("%s: the errors are %+v, want one", file, r.Errors)
		}
	}
}

// A file with content configs and environment secrets, anchors and merge
// keys, validates: container_name is a warning; the references are each
// reported once, with their usage, $$ escapes aren't references, and a
// reference with a default isn't required.
func TestValid(t *testing.T) {
	content := fixture(t, "valid.yml")
	r := validate(t, content, compose.Options{
		StackName: "hello",
		Kinds:     project(map[string]bool{"GREETING": false, "DB_PASSWORD": true}),
	})
	if !r.Valid {
		t.Fatalf("errors: %+v", r.Errors)
	}
	if len(r.Warnings) != 1 || r.Warnings[0].Location != "services.web.container_name" || r.Warnings[0].Line != 10 {
		t.Errorf("the warnings are %+v, want container_name's", r.Warnings)
	}
	want := []compose.Reference{
		{Name: "DB_PASSWORD", Usage: compose.UsageSecret, Required: true},
		{Name: "GREETING", Usage: compose.UsageConfig, Required: true},
		{Name: "GREETING", Usage: compose.UsageInterpolation, Required: true},
		{Name: "LEVEL", Usage: compose.UsageInterpolation, Required: false},
	}
	if !slices.Equal(r.References, want) || len(r.Missing) != 0 {
		t.Errorf("the references are %+v, missing %v; want %+v", r.References, r.Missing, want)
	}
	if !slices.Equal(r.Services, []string{"web"}) || !slices.Equal(r.Images, []string{"registry:5000/whoami"}) {
		t.Errorf("services %v, images %v", r.Services, r.Images)
	}

	// The references are those that docker/cli's interpolation looks up.
	dict, err := loader.ParseYAML([]byte(content))
	if err != nil {
		t.Fatal(err)
	}
	theirs := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			_, _ = template.Substitute(v, func(name string) (string, bool) {
				theirs[name] = true
				return "", false
			})
		case map[string]any:
			for _, e := range v {
				walk(e)
			}
		case []any:
			for _, e := range v {
				walk(e)
			}
		}
	}
	walk(dict["services"])
	ours := map[string]bool{}
	for _, ref := range r.References {
		if ref.Usage == compose.UsageInterpolation {
			ours[ref.Name] = true
		}
	}
	if len(theirs) == 0 || !maps.Equal(theirs, ours) {
		t.Errorf("docker/cli's interpolation looks up %v, the validation finds %v", theirs, ours)
	}
}

// A secret variable can't be interpolated, in a value or a config's
// content; a variable that isn't secret can.
func TestSecretVariables(t *testing.T) {
	file := "services:\n  web:\n    image: app\n    environment:\n      DB: ${DB_PASSWORD}\n"
	inConfig := "services:\n  web:\n    image: app\nconfigs:\n  c:\n    content: \"password=${DB_PASSWORD}\"\n"
	for name, content := range map[string]string{"a value": file, "a config's content": inConfig} {
		r := validate(t, content, compose.Options{Kinds: project(map[string]bool{"DB_PASSWORD": true})})
		if r.Valid || !strings.Contains(r.Errors[0].Message, "secrets: {db_password: {environment: DB_PASSWORD}}") {
			t.Errorf("%s with a secret variable: %+v", name, r.Errors)
		}
		r = validate(t, content, compose.Options{Kinds: project(map[string]bool{"DB_PASSWORD": false})})
		if !r.Valid {
			t.Errorf("%s with a variable that isn't secret: %+v", name, r.Errors)
		}
	}
}

// $$HOME is an escape; ${HOME} and the other reserved names are errors.
func TestReserved(t *testing.T) {
	r := validate(t, "services:\n  web:\n    image: app\n    command: echo $$HOME\n", compose.Options{})
	if !r.Valid || len(r.References) != 0 {
		t.Errorf("$$HOME: %+v, references %+v", r.Errors, r.References)
	}
	for _, ref := range []string{"${HOME}", "$PATH", "${MYLAB_TOKEN}", "${DOCKER_HOST:-x}"} {
		r := validate(t, "services:\n  web:\n    image: app\n    command: echo "+ref+"\n", compose.Options{})
		if r.Valid || !strings.Contains(r.Errors[0].Message, "reserved name") || r.Errors[0].Line != 4 {
			t.Errorf("%s: %+v", ref, r.Errors)
		}
	}
}

// A required variable that the project doesn't have is a warning; an
// optional one isn't.
func TestMissing(t *testing.T) {
	r := validate(t, "services:\n  web:\n    image: app:${TAG}\n    environment: [\"A=${A:-1}\", \"B=${B?set B}\"]\n",
		compose.Options{Kinds: project(nil)})
	if !r.Valid || !slices.Equal(r.Missing, []string{"B", "TAG"}) || len(r.Warnings) != 2 {
		t.Errorf("missing %v, warnings %+v, errors %+v", r.Missing, r.Warnings, r.Errors)
	}
}

// With the stack's name, the names that Swarm derives are checked.
func TestNameLengths(t *testing.T) {
	svc := strings.Repeat("s", 58)
	r := validate(t, "services:\n  "+svc+":\n    image: app\n", compose.Options{StackName: "hello"})
	if r.Valid || !strings.Contains(r.Errors[0].Message, "Swarm's limit of 63") || !strings.Contains(r.Errors[0].Message, "at most 57") {
		t.Errorf("a 58-character service: %+v", r.Errors)
	}
	if r := validate(t, "services:\n  "+svc+":\n    image: app\n", compose.Options{}); !r.Valid {
		t.Errorf("without the stack's name: %+v", r.Errors)
	}
	key := strings.Repeat("k", 46)
	r = validate(t, "services:\n  web:\n    image: app\nconfigs:\n  "+key+":\n    content: x\n", compose.Options{StackName: "hello"})
	if r.Valid || !strings.Contains(r.Errors[0].Message, "at most 45 characters") {
		t.Errorf("a 46-character config key: %+v", r.Errors)
	}
}

// The file is a mapping with services; YAML errors have a line.
func TestStructure(t *testing.T) {
	for content, want := range map[string]string{
		"":                      "isn't a YAML mapping",
		"- a\n":                 "isn't a YAML mapping",
		"services: {}\n":        "has no services",
		"version: '3'\n":        "has no services",
		"services:\n  web: [\n": "isn't valid YAML",
	} {
		r := validate(t, content, compose.Options{})
		if r.Valid || !strings.Contains(r.Errors[0].Message, want) {
			t.Errorf("%q: %+v, want %q", content, r.Errors, want)
		}
	}
}
