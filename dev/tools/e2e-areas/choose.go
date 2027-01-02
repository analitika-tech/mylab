package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// What a path in areas.yaml runs, when it names no areas.
const (
	runNone   = "none"
	runSetup  = "setup"
	runShared = "shared"
)

// lastSetup is the last of the setup areas, which every run starts with.
const lastSetup = 14

// areaMap is test/e2e/areas.yaml, which says what its fields mean.
type areaMap struct {
	Minutes        int   `yaml:"minutes"`
	AreasSeconds   int   `yaml:"areas_seconds"`
	SetupSeconds   int   `yaml:"setup_seconds"`
	ReserveSeconds int   `yaml:"reserve_seconds"`
	CoreFirst      []int `yaml:"core_first"`
	CoreLast       []int `yaml:"core_last"`
	SecondRunner   []int `yaml:"second_runner"`
	// SnapshotSeconds is what taking a snapshot after the setup costs.
	SnapshotSeconds int           `yaml:"snapshot_seconds"`
	Areas           map[int]*area `yaml:"areas"`
	Paths           []*pathRule   `yaml:"paths"`
}

type area struct {
	Seconds     int   `yaml:"seconds"`
	Needs       []int `yaml:"needs"`
	WorkerImage bool  `yaml:"worker_image"`
	NightlyOnly bool  `yaml:"nightly_only"`
}

type pathRule struct {
	Match      string `yaml:"match"`
	Areas      []int  `yaml:"areas"`
	Run        string `yaml:"run"`
	TwoRunners bool   `yaml:"two_runners"`
	AfterSetup bool   `yaml:"after_setup"`

	re *regexp.Regexp
}

// parseMap reads areas.yaml, and refuses one that contradicts itself.
func parseMap(b []byte) (*areaMap, error) {
	var m areaMap
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	var errs []error
	known := func(where string, areas []int) {
		for _, n := range areas {
			if m.Areas[n] == nil {
				errs = append(errs, fmt.Errorf("%s names area %d, which areas doesn't have", where, n))
			}
		}
	}
	if m.Minutes <= 0 || m.AreasSeconds <= 0 || m.SetupSeconds <= 0 || m.ReserveSeconds <= 0 || m.SnapshotSeconds <= 0 {
		errs = append(errs, errors.New("minutes, areas_seconds, setup_seconds, reserve_seconds and snapshot_seconds must be set"))
	}
	known("core_first", m.CoreFirst)
	known("core_last", m.CoreLast)
	known("second_runner", m.SecondRunner)
	for _, n := range slices.Sorted(maps.Keys(m.Areas)) {
		if a := m.Areas[n]; a == nil || a.Seconds <= 0 || n <= lastSetup {
			errs = append(errs, fmt.Errorf("area %d: want seconds, of an area after the setup's", n))
			continue
		}
		known(fmt.Sprintf("area %d's needs", n), m.Areas[n].Needs)
	}
	if len(errs) == 0 {
		for n := range m.Areas {
			if m.needsItself(n, n, map[int]bool{}) {
				errs = append(errs, fmt.Errorf("area %d needs itself", n))
			}
		}
	}
	for _, p := range m.Paths {
		re, err := regexp.Compile(p.Match)
		if err != nil || p.Match == "" {
			errs = append(errs, fmt.Errorf("the path %q: %w", p.Match, cmp.Or(err, errors.New("no match"))))
			continue
		}
		p.re = re
		known(fmt.Sprintf("the path %q", p.Match), p.Areas)
		if (len(p.Areas) > 0) == (p.Run != "") || !slices.Contains([]string{"", runNone, runSetup, runShared}, p.Run) {
			errs = append(errs, fmt.Errorf("the path %q: want areas, or run: none, setup or shared", p.Match))
		}
		if p.AfterSetup && len(p.Areas) == 0 {
			errs = append(errs, fmt.Errorf("the path %q: after_setup is for areas", p.Match))
		}
	}
	return &m, errors.Join(errs...)
}

func (m *areaMap) needsItself(n, at int, seen map[int]bool) bool {
	for _, need := range m.Areas[at].Needs {
		if need == n {
			return true
		}
		if !seen[need] {
			seen[need] = true
			if m.needsItself(n, need, seen) {
				return true
			}
		}
	}
	return false
}

// areaTest is the test of one area, or of a few: area29_test.go,
// area16_17_test.go.
var areaTest = regexp.MustCompile(`^test/e2e/area(\d\d)(?:_(\d\d))?_test\.go$`)

// affected is what the changed files affect.
type affected struct {
	// why has the files that chose an area, by the area.
	why map[int][]string
	// edited are the areas whose own test changed, direct the others that
	// a path names.
	edited, direct []int
	// setup and shared are the files that only the setup areas test, and
	// those that are shared code, or that no path matches.
	setup, shared []string
	// other says that a file affects areas, and no path marked it
	// two_runners.
	other bool
	// two says that a path marked two_runners matched.
	two bool
	// usesSetup says that a file affects what the setup areas test.
	usesSetup bool
}

func (m *areaMap) match(file string) *pathRule {
	for _, p := range m.Paths {
		if p.re.MatchString(file) {
			return p
		}
	}
	return nil
}

func (m *areaMap) affectedBy(files []string) affected {
	a := affected{why: map[int][]string{}}
	add := func(list *[]int, n int, file string) {
		if !slices.Contains(*list, n) {
			*list = append(*list, n)
		}
		if !slices.Contains(a.why[n], file) {
			a.why[n] = append(a.why[n], file)
		}
	}
	for _, f := range files {
		if t := areaTest.FindStringSubmatch(f); t != nil {
			first, _ := strconv.Atoi(t[1])
			last, _ := strconv.Atoi(cmp.Or(t[2], t[1]))
			a.other = true
			known := false
			for n := first; n <= last; n++ {
				if m.Areas[n] != nil {
					add(&a.edited, n, f)
					known = true
				}
			}
			if !known {
				a.setup = append(a.setup, f)
				a.usesSetup = true
			}
			continue
		}
		p := m.match(f)
		switch {
		case p == nil || p.Run == runShared:
			a.shared = append(a.shared, f)
			a.other, a.usesSetup = true, true
		case p.Run == runSetup:
			a.setup = append(a.setup, f)
			a.usesSetup = true
		case p.Run == runNone:
		default:
			for _, n := range p.Areas {
				add(&a.direct, n, f)
			}
			a.usesSetup = a.usesSetup || !p.AfterSetup
			if p.TwoRunners {
				a.two = true
			} else {
				a.other = true
			}
		}
	}
	a.direct = slices.DeleteFunc(a.direct, func(n int) bool { return slices.Contains(a.edited, n) })
	return a
}

// options are a job's: which runner of two it is, 0 for both, how many
// seconds its areas have, and whether it has the worker's image.
type options struct {
	runner        int
	seconds       int
	noWorkerImage bool
	// restored says that the environment comes from a snapshot, which has
	// what the setup areas leave: they don't run.
	restored bool
}

// choice is what a pull request's job runs.
type choice struct {
	// any is false when the change affects nothing that the suite tests.
	any bool
	// two says that two runners share the areas.
	two bool
	// afterSetup says that the change affects nothing that the setup areas
	// test, so that the environment may come from a snapshot.
	afterSetup bool
	restored   bool
	// snapshot says that there's time to take one.
	snapshot bool
	// run are the areas after the setup's, in the order of their choice, and
	// why each runs.
	run []int
	why map[int]string
	// skipped are the areas that the change affects, and the job doesn't
	// run.
	skipped []skip
	// setupFiles are the files that only the setup areas test.
	setupFiles []string
	seconds    int
}

type skip struct {
	area   int
	reason string
}

// choose picks the areas: first those whose own test changed, then
// core_first when shared code changed, then the others that the change
// affects, then core_last; the shortest first within each. An area comes with
// those that it needs, and is skipped when they don't fit in the seconds
// that are left, while a later one that fits still runs.
func (m *areaMap) choose(files []string, o options) choice {
	a := m.affectedBy(files)
	c := choice{
		why: map[int]string{}, setupFiles: a.setup,
		any: len(a.edited)+len(a.direct)+len(a.setup)+len(a.shared) > 0,
		two: a.two && !a.other, restored: o.restored,
	}
	c.afterSetup = c.any && !a.usesSetup
	mine := func(n int) bool {
		return !c.two || o.runner == 0 || slices.Contains(m.SecondRunner, n) == (o.runner == 2)
	}
	// Each runner has the seconds, and with both in one choice, each area
	// goes against its own runner's.
	left := map[bool]int{false: o.seconds, true: o.seconds}
	consider := func(areas []int, why func(n int) string) {
		areas = slices.Clone(areas)
		slices.SortStableFunc(areas, func(x, y int) int {
			return cmp.Or(cmp.Compare(m.cost(m.withNeeds(x, c.run)), m.cost(m.withNeeds(y, c.run))), cmp.Compare(x, y))
		})
		for _, n := range areas {
			if slices.Contains(c.run, n) || !mine(n) || slices.ContainsFunc(c.skipped, func(s skip) bool { return s.area == n }) {
				continue
			}
			second := c.two && slices.Contains(m.SecondRunner, n)
			with := m.withNeeds(n, c.run)
			switch cost := m.cost(with); {
			case m.Areas[n].NightlyOnly:
				c.skipped = append(c.skipped, skip{n, "it runs with the whole suite only"})
			case o.noWorkerImage && slices.ContainsFunc(with, func(w int) bool { return m.Areas[w].WorkerImage }):
				c.skipped = append(c.skipped, skip{n, "the job didn't build the worker's image: no time for this area"})
			case cost > left[second]:
				c.skipped = append(c.skipped, skip{n, fmt.Sprintf("no time: it takes %s%s, and %s are left",
					minutes(cost), m.neededText(with, n), minutes(max(0, left[second])))})
			default:
				left[second] -= cost
				c.seconds += cost
				for _, w := range with {
					c.run = append(c.run, w)
					if w != n {
						c.why[w] = fmt.Sprintf("area %d needs it", n)
					}
				}
				c.why[n] = why(n)
			}
		}
	}
	direct := func(n int) string { return fileList(a.why[n]) }
	core := func(int) string { return "shared code: " + fileList(a.shared) }
	consider(a.edited, direct)
	if len(a.shared) > 0 {
		for _, n := range m.CoreFirst {
			consider([]int{n}, core)
		}
	}
	consider(a.direct, direct)
	if len(a.shared) > 0 {
		for _, n := range m.CoreLast {
			consider([]int{n}, core)
		}
	}
	c.snapshot = c.afterSetup && !c.restored && min(left[false], left[true]) >= m.SnapshotSeconds
	// An area skipped for itself, and then run since another needs it.
	c.skipped = slices.DeleteFunc(c.skipped, func(s skip) bool { return slices.Contains(c.run, s.area) })
	return c
}

// withNeeds returns the area after those that it needs, but those in have.
func (m *areaMap) withNeeds(n int, have []int) []int {
	var out []int
	var add func(n int)
	add = func(n int) {
		if slices.Contains(have, n) || slices.Contains(out, n) {
			return
		}
		for _, need := range m.Areas[n].Needs {
			add(need)
		}
		out = append(out, n)
	}
	add(n)
	return out
}

func (m *areaMap) cost(areas []int) int {
	sum := 0
	for _, n := range areas {
		sum += m.Areas[n].Seconds
	}
	return sum
}

func (m *areaMap) neededText(with []int, n int) string {
	var needs []string
	for _, w := range with {
		if w != n {
			needs = append(needs, strconv.Itoa(w))
		}
	}
	if len(needs) == 0 {
		return ""
	}
	return " with the areas that it needs, " + strings.Join(needs, " and ")
}

// needsWorkerImage says whether an area of the choice needs the worker's
// image.
func (m *areaMap) needsWorkerImage(c choice) bool {
	return slices.ContainsFunc(c.run, func(n int) bool { return m.Areas[n].WorkerImage })
}

// setupAreas are the setup areas' numbers.
func setupAreas() []int {
	var out []int
	for n := 1; n <= lastSetup; n++ {
		out = append(out, n)
	}
	return out
}

// pattern is a regular expression of the areas' names, for E2E_RUN, which
// is empty for no areas. TestE2E runs them in the scenario's order.
func pattern(areas []int) string {
	if len(areas) == 0 {
		return ""
	}
	names := make([]string, 0, len(areas))
	for _, n := range slices.Sorted(slices.Values(areas)) {
		names = append(names, fmt.Sprintf("%02d", n))
	}
	return "^(" + strings.Join(names, "|") + ")-"
}

// key hashes the files that a snapshot of the environment after the setup
// depends on, from git ls-tree -r -z: all but those that no area tests, and
// those that only areas after the setup do. Two commits with the same key set
// the environment up alike.
func (m *areaMap) key(tree []byte) (string, error) {
	h := sha256.New()
	n := 0
	for entry := range bytes.SplitSeq(tree, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		_, file, ok := strings.Cut(string(entry), "\t")
		if !ok {
			return "", fmt.Errorf("%q isn't a line of git ls-tree -r -z", entry)
		}
		if a := m.affectedBy([]string{file}); !a.usesSetup {
			continue
		}
		n++
		h.Write(entry)
		h.Write([]byte{0})
	}
	if n == 0 {
		return "", errors.New("git ls-tree's output has no file that the setup areas depend on")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// minutes writes seconds as the summary does: 45 s, 4 min, 4 min 5 s.
func minutes(s int) string {
	switch {
	case s < 60:
		return fmt.Sprintf("%d s", s)
	case s%60 == 0:
		return fmt.Sprintf("%d min", s/60)
	}
	return fmt.Sprintf("%d min %d s", s/60, s%60)
}

// fileList names up to three files, in code spans. The names are a pull
// request's: what would end a span, or a table's cell, is replaced.
func fileList(files []string) string {
	const most = 3
	var out []string
	for i, f := range files {
		if i == most {
			out = append(out, fmt.Sprintf("and %d more", len(files)-most))
			break
		}
		out = append(out, "`"+strings.Map(func(r rune) rune {
			if r < ' ' || r == '`' || r == '|' || r == 0x7f {
				return '?'
			}
			return r
		}, f)+"`")
	}
	return strings.Join(out, ", ")
}
