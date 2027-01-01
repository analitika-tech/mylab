// Command e2e-areas says which areas of the end-to-end suite a change runs,
// from the map test/e2e/areas.yaml (REL-05): ci.yml's job areas asks it
// whether the pull request needs an end-to-end job, or two, and each such
// job asks it again, once its environment is up, what fits in the time that
// its 15 minutes have left. "make e2e-affected" asks it about your branch.
//
//	git diff -z --no-renames --name-only BASE | go run ./dev/tools/e2e-areas \
//	  [--runner 1|2] [--started UNIX-TIME] [--no-worker-image] [--restored] [--output FILE]
//	git ls-tree -r -z HEAD | go run ./dev/tools/e2e-areas --key
//
// It reads the changed files from stdin, each ended by a NUL, and prints
// the choice as Markdown, for a job's summary. --output appends what the
// workflow reads, as NAME=VALUE lines: runners, a JSON list, empty when no
// area runs; worker_image, whether an area needs that image; after_setup,
// whether the environment may come from a snapshot of it after the setup
// areas (test/e2e/snapshot.sh), and snapshot, whether there's time to take
// one; setup and run, regular expressions for E2E_RUN, of the setup areas,
// none when --restored says that the snapshot has them, and of the others,
// each empty for no areas, which E2E_RUN would take for all;
// and notice, the choice in one line.
//
// --key prints the snapshot's key for a commit: a hash of its files that the
// setup areas may depend on.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "e2e-areas:", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout io.Writer, now time.Time) error {
	fs := flag.NewFlagSet("e2e-areas", flag.ContinueOnError)
	mapFile := fs.String("map", "test/e2e/areas.yaml", "the map of the areas")
	runner := fs.Int("runner", 0, "which of two runners the job is, when the change needs two: 1 or 2")
	started := fs.Int64("started", 0, "when the job started, as a Unix time: only what fits in the time left runs")
	noWorkerImage := fs.Bool("no-worker-image", false, "the job has no worker image: no area that needs it runs")
	restored := fs.Bool("restored", false, "the environment comes from a snapshot: the setup areas don't run")
	key := fs.Bool("key", false, "print the snapshot's key for the output of git ls-tree -r -z on stdin")
	output := fs.String("output", "", "a file to append the outputs to, as NAME=VALUE lines")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *runner < 0 || *runner > 2 || fs.NArg() > 0 {
		return fmt.Errorf("want --runner 1 or 2, and no arguments")
	}
	b, err := os.ReadFile(*mapFile)
	if err != nil {
		return err
	}
	m, err := parseMap(b)
	if err != nil {
		return fmt.Errorf("%s: %w", *mapFile, err)
	}
	in, err := io.ReadAll(stdin)
	if err != nil {
		return err
	}
	if *key {
		k, err := m.key(in)
		if err == nil {
			_, err = fmt.Fprintln(stdout, k)
		}
		return err
	}
	var files []string
	for f := range bytes.SplitSeq(in, []byte{0}) {
		if len(f) > 0 {
			files = append(files, string(f))
		}
	}

	o := options{runner: *runner, seconds: m.AreasSeconds, noWorkerImage: *noWorkerImage, restored: *restored}
	if *restored {
		o.seconds += m.SetupSeconds
	}
	if *started > 0 {
		o.seconds = m.Minutes*60 - int(now.Unix()-*started) - m.ReserveSeconds
		if !*restored {
			o.seconds -= m.SetupSeconds
		}
		o.seconds = max(0, o.seconds)
	}
	c := m.choose(files, o)
	if _, err := io.WriteString(stdout, m.markdown(c, o, len(files))); err != nil {
		return err
	}
	if *output == "" {
		return nil
	}
	runners := []int{}
	switch {
	case c.any && c.two:
		runners = []int{1, 2}
	case c.any:
		runners = []int{1}
	}
	list, err := json.Marshal(runners)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(*output, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	setup := []int{}
	if c.any && !c.restored {
		setup = setupAreas()
	}
	// Only numbers, and the words of this program: never a file's name.
	_, err = fmt.Fprintf(f, "runners=%s\nworker_image=%t\nafter_setup=%t\nsnapshot=%t\nsetup=%s\nrun=%s\nnotice=%s\n",
		list, m.needsWorkerImage(c), c.afterSetup, c.snapshot, pattern(setup), pattern(c.run), c.notice())
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// notice is the choice in one line, of numbers alone.
func (c choice) notice() string {
	if !c.any {
		return "No end-to-end area runs"
	}
	list := func(areas []int) string {
		s := make([]string, 0, len(areas))
		for _, n := range slices.Sorted(slices.Values(areas)) {
			s = append(s, strconv.Itoa(n))
		}
		return strings.Join(s, ", ")
	}
	out := fmt.Sprintf("End-to-end areas: 1 to %d, the setup", lastSetup)
	if c.restored {
		out += " (from a snapshot)"
	}
	if len(c.run) > 0 {
		out += ", and " + list(c.run)
	}
	if len(c.skipped) > 0 {
		skipped := make([]int, 0, len(c.skipped))
		for _, s := range c.skipped {
			skipped = append(skipped, s.area)
		}
		out += ". Skipped, left to the nightly run: " + list(skipped)
	}
	return out
}

// markdown is the choice, for people.
func (m *areaMap) markdown(c choice, o options, files int) string {
	var b strings.Builder
	title := "End-to-end areas"
	if c.two && o.runner > 0 {
		title += fmt.Sprintf(", runner %d of 2", o.runner)
	}
	fmt.Fprintf(&b, "### %s\n\n", title)
	if !c.any {
		fmt.Fprintf(&b, "None: no area tests what the change holds (changed files: %d).\n", files)
		return b.String()
	}
	if c.two && o.runner == 0 {
		b.WriteString("Two runners share them, since the change affects nothing but the alerts' engine.\n\n")
	}
	b.WriteString("| Runs | Takes | Because of |\n| --- | --- | --- |\n")
	why := "every run starts with them"
	if len(c.setupFiles) > 0 {
		why = fileList(c.setupFiles)
	}
	if c.restored {
		fmt.Fprintf(&b, "| 1 to %d, the setup | | from this runner's snapshot, which the change doesn't affect |\n", lastSetup)
	} else {
		fmt.Fprintf(&b, "| 1 to %d, the setup | %s | %s |\n", lastSetup, minutes(m.SetupSeconds), why)
	}
	for _, n := range slices.Sorted(slices.Values(c.run)) {
		fmt.Fprintf(&b, "| %d | %s | %s |\n", n, minutes(m.Areas[n].Seconds), c.why[n])
	}
	if len(c.skipped) > 0 {
		b.WriteString("\n**Skipped:** the change affects these areas too. The nightly run and a release's run them.\n\n| Area | Why it's skipped |\n| --- | --- |\n")
		for _, s := range c.skipped {
			fmt.Fprintf(&b, "| %d | %s |\n", s.area, s.reason)
		}
	}
	b.WriteString("\n")
	return b.String()
}
