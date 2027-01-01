package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const root = "../../.."

func loadMap(t *testing.T) *areaMap {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "test", "e2e", "areas.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := parseMap(b)
	if err != nil {
		t.Fatalf("areas.yaml: %v", err)
	}
	return m
}

// The map has the scenario's areas after the setup, and no others.
func TestMapHasEveryArea(t *testing.T) {
	m := loadMap(t)
	b, err := os.ReadFile(filepath.Join(root, "test", "e2e", "e2e_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	position := map[int]int{}
	for i, line := range regexp.MustCompile(`(?m)^\t\t\{"(\d\d)-[a-z0-9-]+", area\w+\},$`).FindAllSubmatch(b, -1) {
		n, err := strconv.Atoi(string(line[1]))
		if err != nil {
			t.Fatal(err)
		}
		position[n] = i
		if n > lastSetup && m.Areas[n] == nil {
			t.Errorf("area %d of e2e_test.go's scenario isn't in areas.yaml: add its seconds, and the areas that it needs", n)
		}
		if n <= lastSetup && i != n-1 {
			t.Errorf("area %d isn't the scenario's %dth: the setup areas come first, in order", n, n)
		}
	}
	if len(position) < 40 {
		t.Fatalf("found %d areas in e2e_test.go: has the scenario's form changed?", len(position))
	}
	for n, a := range m.Areas {
		if _, ok := position[n]; !ok {
			t.Errorf("areas.yaml has area %d, which e2e_test.go's scenario hasn't", n)
		}
		for _, need := range a.Needs {
			if position[need] > position[n] {
				t.Errorf("area %d needs area %d, which the scenario runs after it", n, need)
			}
		}
	}
}

// A path of the map matches some file of every package, so that a new
// package gets one: without, its changes run the core areas, and none of its
// own.
func TestMapHasEveryPackage(t *testing.T) {
	m := loadMap(t)
	matched := map[string]bool{}
	for _, top := range []string{"cmd", "internal", "protocol"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return fs.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			file = filepath.ToSlash(file)
			dir := filepath.ToSlash(filepath.Dir(file))
			matched[dir] = matched[dir] || m.match(file) != nil
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(matched) < 50 {
		t.Fatalf("found %d packages", len(matched))
	}
	for dir, ok := range matched {
		if !ok {
			t.Errorf("no path of areas.yaml matches the package %s: add the areas that test it, or run: shared", dir)
		}
	}
}

func TestParseMapRefuses(t *testing.T) {
	const head = "minutes: 15\nareas_seconds: 480\nsetup_seconds: 275\nreserve_seconds: 60\nsnapshot_seconds: 120\n"
	for _, c := range []struct{ name, yaml, want string }{
		{"no times", "areas: {15: {seconds: 1}}", "must be set"},
		{"an unknown field", head + "aeras: {}", "aeras"},
		{"an unknown area", head + "areas: {15: {seconds: 1}}\npaths: [{match: x, areas: [16]}]", "area 16"},
		{"an unknown need", head + "areas: {15: {seconds: 1, needs: [16]}}", "area 16"},
		{"a circle", head + "areas: {15: {seconds: 1, needs: [16]}, 16: {seconds: 1, needs: [15]}}", "needs itself"},
		{"no seconds", head + "areas: {15: {}}", "area 15: want seconds"},
		{"a setup area", head + "areas: {9: {seconds: 1}}", "area 9"},
		{"a bad expression", head + "paths: [{match: '(', run: none}]", "missing closing"},
		{"an unknown run", head + "paths: [{match: x, run: all}]", "want areas, or run"},
		{"areas and run", head + "areas: {15: {seconds: 1}}\npaths: [{match: x, run: none, areas: [15]}]", "want areas, or run"},
	} {
		if _, err := parseMap([]byte(c.yaml)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error with %q", c.name, err, c.want)
		}
	}
}

// What changes choose, with the repository's own map. The seconds are the
// test's, not the map's, so that a new measurement of an area breaks none.
func TestChoose(t *testing.T) {
	m := loadMap(t)
	for n, a := range m.Areas {
		a.Seconds = 30
		if slices.Contains([]int{15, 29, 30, 31}, n) {
			a.Seconds = 200
		}
	}
	docs := []string{"docs/DESIGN.md", "docs/site/monitoring/alerts.md", "README.md", "CONTRIBUTING.md", ".github/workflows/nightly.yml"}
	for _, c := range []struct {
		name    string
		files   []string
		o       options
		none    bool
		two     bool
		run     []int
		skipped []int
	}{
		{name: "nothing", none: true},
		{name: "docs alone", files: docs, none: true},
		{name: "unit tests and generated files alone", files: []string{"internal/master/notes/notes_test.go",
			"internal/web/notes_templ.go", "internal/master/store/queries/notes.sql.go", "api/openapi.json"}, none: true},
		{name: "one feature", files: append([]string{"internal/master/companydocs/companydocs.go"}, docs...), run: []int{37}},
		{name: "a feature's query", files: []string{"internal/master/store/queries/company_docs.sql"}, run: []int{37}},
		{name: "a feature that only the setup tests", files: []string{"internal/master/invites/invites.go"}},
		{name: "a setup area's test", files: []string{"test/e2e/area08_10_test.go"}},
		{name: "an area's own test, and what it needs", files: []string{"test/e2e/area18_test.go"}, run: []int{15, 25, 26, 18}},
		{name: "a test of several areas", files: []string{"test/e2e/area16_17_test.go"}, run: []int{15, 16, 17}},
		{name: "an unmapped file", files: []string{"something/new.go"}, run: []int{15, 25, 26}},
		{name: "a migration", files: []string{"internal/master/store/migrations/00099_x.sql"}, run: []int{15, 25, 26}},
		{name: "the order: own test, core first, direct, core last", files: []string{"go.mod", "internal/master/companydocs/companydocs.go",
			"test/e2e/area44_test.go"}, run: []int{44, 15, 25, 37, 26}},
		{name: "what doesn't fit is skipped, and what does still runs", files: []string{"go.mod", "internal/master/companydocs/companydocs.go",
			"test/e2e/area29_test.go", "test/e2e/area31_test.go"}, run: []int{29, 31, 25, 37}, skipped: []int{15, 26}},
		{name: "the alerts' engine alone", files: append([]string{"internal/master/alerts/engine.go"}, docs...), two: true,
			run: []int{32, 51, 25, 26, 29, 30, 31}},
		{name: "the alerts' engine, the first runner", files: []string{"internal/master/alerts/engine.go"}, o: options{runner: 1}, two: true,
			run: []int{32, 25, 26, 51, 29}},
		{name: "the alerts' engine, the second runner", files: []string{"internal/master/alerts/engine.go"}, o: options{runner: 2}, two: true,
			run: []int{30, 31}},
		{name: "the alerts' engine with shared code", files: []string{"internal/master/alerts/engine.go", "go.mod"},
			run: []int{15, 25, 32, 26, 51}, skipped: []int{29, 30, 31}},
		{name: "no time", files: []string{"go.mod"}, o: options{seconds: 10}, skipped: []int{15, 25, 26}},
		{name: "no worker image", files: []string{"internal/kubeconnect/kubeconnect.go"}, o: options{noWorkerImage: true}, skipped: []int{27, 40}},
		{name: "the worker's image", files: []string{"internal/kubeconnect/kubeconnect.go"}, run: []int{27, 25, 40}},
		{name: "an area of the whole suite", files: []string{"test/e2e/area24_test.go"}, skipped: []int{24}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.o.seconds == 0 {
				c.o.seconds = 480
			}
			got := m.choose(c.files, c.o)
			if got.any == c.none || got.two != c.two {
				t.Errorf("any %t, two %t; want %t, %t", got.any, got.two, !c.none, c.two)
			}
			slices.Sort(c.run)
			if run := slices.Sorted(slices.Values(got.run)); !slices.Equal(run, c.run) {
				t.Errorf("runs %v, want %v", run, c.run)
			}
			var skipped []int
			for _, s := range got.skipped {
				skipped = append(skipped, s.area)
			}
			slices.Sort(skipped)
			if !slices.Equal(skipped, c.skipped) {
				t.Errorf("skips %v, want %v", got.skipped, c.skipped)
			}
			if got.seconds > c.o.seconds && (!got.two || c.o.runner != 0) {
				t.Errorf("takes %d s of %d", got.seconds, c.o.seconds)
			}
			for _, n := range got.run {
				if got.why[n] == "" {
					t.Errorf("area %d runs for no reason", n)
				}
			}
		})
	}
}

// The order in which areas get the time: TestChoose has what runs, sorted.
func TestChooseOrder(t *testing.T) {
	m := loadMap(t)
	got := m.choose([]string{"go.mod", "internal/master/companydocs/companydocs.go", "test/e2e/area45_test.go"}, options{seconds: 9999})
	if want := []int{45, 15, 25, 37, 26}; !slices.Equal(got.run, want) {
		t.Errorf("chose in the order %v, want %v", got.run, want)
	}
}

// What the workflow reads, and the summary.
func TestRun(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, c := range []struct {
		name, files string
		args        []string
		out         string
		summary     []string
	}{
		{"none", "docs/DESIGN.md\x00", nil, "runners=[]\nworker_image=false\nafter_setup=false\nsnapshot=false\nsetup=\nrun=\n", []string{"None: no area tests"}},
		{"one feature", "internal/master/companydocs/companydocs.go\x00", nil,
			"runners=[1]\nworker_image=false\nafter_setup=true\nsnapshot=true\nsetup=^(01|02|03|04|05|06|07|08|09|10|11|12|13|14)-\nrun=^(37)-\n",
			[]string{"| 37 |", "| `internal/master/companydocs/companydocs.go` |"}},
		{"the worker's image", "internal/kubeconnect/kubeconnect.go\x00", nil,
			"runners=[1]\nworker_image=true\nafter_setup=true\nsnapshot=true\nsetup=^(01|02|03|04|05|06|07|08|09|10|11|12|13|14)-\nrun=^(25|27|40)-\n", []string{"| 40 |"}},
		{"two runners", "internal/master/alerts/engine.go\x00", []string{"--runner", "2"},
			"runners=[1,2]\nworker_image=false\nafter_setup=true\nsnapshot=false\nsetup=^(01|02|03|04|05|06|07|08|09|10|11|12|13|14)-\nrun=^(30|31)-\n", []string{"runner 2 of 2"}},
		{"a job with no time left for an area", "internal/master/companydocs/companydocs.go\x00",
			[]string{"--started", strconv.FormatInt(now.Unix()-14*60, 10)},
			"runners=[1]\nworker_image=false\nafter_setup=true\nsnapshot=false\nsetup=^(01|02|03|04|05|06|07|08|09|10|11|12|13|14)-\nrun=\n",
			[]string{"**Skipped:**", "| 37 | no time:", "and 0 s are left |"}},
		{"a restored environment", "internal/master/companydocs/companydocs.go\x00", []string{"--restored"},
			"runners=[1]\nworker_image=false\nafter_setup=true\nsnapshot=false\nsetup=\nrun=^(37)-\n",
			[]string{"| 1 to 14, the setup | | from this runner's snapshot"}},
		{"a file whose name would break the summary", "odd/`|\n::error::x\x00", nil,
			"runners=[1]\nworker_image=false\nafter_setup=false\nsnapshot=false\nsetup=^(01|02|03|04|05|06|07|08|09|10|11|12|13|14)-\nrun=^(15|25)-\n", []string{"`odd/???::error::x`"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "output")
			var stdout bytes.Buffer
			args := append([]string{"--map", filepath.Join(root, "test", "e2e", "areas.yaml"), "--output", output}, c.args...)
			if err := run(args, strings.NewReader(c.files), &stdout, now); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(output) //nolint:gosec // G304: the test's own file.
			if err != nil {
				t.Fatal(err)
			}
			if out, notice, _ := strings.Cut(string(got), "notice="); out != c.out || strings.Count(notice, "\n") != 1 {
				t.Errorf("the outputs:\n%swant, before the notice:\n%s", got, c.out)
			}
			for _, want := range c.summary {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("the summary lacks %q:\n%s", want, stdout.String())
				}
			}
		})
	}
}

func TestNotice(t *testing.T) {
	c := choice{any: true, run: []int{40, 15}, skipped: []skip{{area: 26}, {area: 18}}}
	for _, tc := range []struct {
		c    choice
		want string
	}{
		{choice{}, "No end-to-end area runs"},
		{choice{any: true}, "End-to-end areas: 1 to 14, the setup"},
		{c, "End-to-end areas: 1 to 14, the setup, and 15, 40. Skipped, left to the nightly run: 18, 26"},
	} {
		if got := tc.c.notice(); got != tc.want {
			t.Errorf("%q, want %q", got, tc.want)
		}
	}
}

// The snapshot's key changes with what the setup areas use, and with nothing
// else. What a pull request may start from a snapshot is what the key leaves
// out.
func TestKey(t *testing.T) {
	m := loadMap(t)
	tree := func(files ...string) []byte {
		var b bytes.Buffer
		for _, f := range files {
			b.WriteString("100644 blob " + f + "\x00")
		}
		return b.Bytes()
	}
	base := []string{"aaaa\tgo.mod", "aaaa\tinternal/master/invites/invites.go", "aaaa\tinternal/master/notes/notes.go", "aaaa\tdocs/DESIGN.md",
		"aaaa\ttest/e2e/area14_test.go", "aaaa\ttest/e2e/area33_test.go", "aaaa\tsomething/new.go"}
	want, err := m.key(tree(base...))
	if err != nil {
		t.Fatal(err)
	}
	for i, changes := range []bool{true, true, false, false, true, false, true} {
		files := slices.Clone(base)
		files[i] = "bbbb" + files[i][4:]
		got, err := m.key(tree(files...))
		if err != nil {
			t.Fatal(err)
		}
		if (got != want) != changes {
			t.Errorf("a change to %s: the key changes: %t, want %t", files[i][5:], got != want, changes)
		}
		if c := m.choose([]string{files[i][5:]}, options{seconds: 480}); c.any && c.afterSetup == changes {
			t.Errorf("a change to %s: may start from a snapshot: %t, and the key changes: %t", files[i][5:], c.afterSetup, changes)
		}
	}
	if _, err := m.key(nil); err == nil {
		t.Error("no files have a key")
	}
	if _, err := m.key([]byte("go.mod\x00")); err == nil {
		t.Error("a list of names has a key")
	}
}
