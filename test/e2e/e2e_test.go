//go:build e2e

// Package e2e is myLab's end-to-end suite (E2E-03): one ordered scenario that
// drives a fresh deployment of the platform image, as production runs it,
// through labctl, the binary that the master under test serves, the way a
// user does. test/e2e/env.sh starts the environment, from compose.test.yaml,
// and runs TestE2E; make e2e does both.
//
// The suite sees myLab as a user does: it imports no package of the
// repository, which depguard enforces. labctl runs in the client service,
// each user with a HOME of their own. The API is called directly only for
// what a person does in a browser, and the cluster is only read, with docker
// in the VMs.
//
// Every expectation is written here or in testdata/: exit codes, the fields
// of -o json, and the API's error codes. Nothing is random but the secrets
// that the suite makes, and waiting polls for a stated condition with a
// deadline. The recording of every labctl and API call goes to E2E_OUT,
// test/e2e/out by default.
//
// The last area checks coverage.yaml: every labctl command and every
// operation of the API is covered by an area, or excluded with a reason.
// TestCoverageList, which make check runs, checks the list without the
// environment.
package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// area is a part of the scenario: a subtest of TestE2E, in order.
type area struct {
	name string
	run  func(t *testing.T, s *suite)
}

// areas are the scenario's, in the issue's order. Their names are the steps
// that coverage.yaml names. init sets them: the coverage step checks the
// names, which would be an initialization cycle.
var areas []area

func init() { areas = scenario() }

func scenario() []area {
	return []area{
		{"01-install", areaInstall},
		{"02-setup-and-sign-in", areaSetup},
		{"03-account", areaAccount},
		{"04-projects", areaProjects},
		{"05-roles", areaRoles},
		{"06-invites-and-users", areaInvites},
		{"07-members", areaMembers},
		{"08-ssh-keys", areaSSHKeys},
		{"09-servers", areaServers},
		{"10-registries", areaRegistries},
		{"11-variables", areaVariables},
		{"12-playbooks", areaPlaybooks},
		{"13-platform-playbooks", areaPlatformPlaybooks},
		{"14-cluster-and-workers", areaCluster},
		{"25-kubernetes-cluster", areaKubernetesCluster},
		{"26-kubernetes-resources", areaKubernetesResources},
		{"27-connected-cluster", areaConnectedCluster},
		{"40-cluster-scoped-kinds", areaClusterScopedKinds},
		{"15-stacks-and-deployments", areaStacks},
		{"16-services-logs-sessions", areaServices},
		{"17-webhooks", areaWebhooks},
		{"28-server-commands", areaServerCommands},
		{"18-permissions", areaPermissions},
		{"19-inventory-and-audit", areaInventory},
		{"29-alerts", areaAlerts},
		{"51-kubernetes-alerts", areaKubernetesAlerts},
		{"30-silences", areaSilences},
		{"31-notifications", areaNotifications},
		{"32-custom-checks", areaCustomChecks},
		{"33-notes", areaNotes},
		{"34-note-dates", areaNoteDates},
		{"35-note-timeline", areaNoteTimeline},
		{"36-gitops", areaGitOps},
		{"37-company-docs", areaCompanyDocs},
		{"38-playbooks-from-git", areaPlaybooksFromGit},
		{"39-stacks-from-git", areaStacksFromGit},
		{"41-tokens", areaTokens},
		{"42-mfa", areaMFA},
		{"43-database-servers", areaDatabaseServers},
		{"44-jobs", areaJobs},
		{"45-postgres-server", areaPostgresServer},
		{"46-project-types", areaProjectTypes},
		{"47-single-sign-on", areaSSO},
		{"49-ci-jobs", areaCIJobs},
		{"20-isolation", areaIsolation},
		{"21-restart", areaRestart},
		{"50-without-email", areaWithoutEmail},
		{"22-secrets", areaSecrets},
		{"23-clean-up", areaCleanUp},
		{"48-server-containers", areaServerContainers},
		{"24-coverage", areaCoverage},
	}
}

// TestE2E runs the scenario: the areas in order, each a subtest, and it stops
// at the first that fails. E2E_RUN, through go test's -run, picks areas, which
// then continue from the state that the earlier ones left (state.json).
func TestE2E(t *testing.T) {
	s := newSuite(t)
	s.copyTestdata(t)
	for _, a := range areas {
		ok := t.Run(a.name, func(t *testing.T) {
			s.step = a.name
			start := time.Now()
			defer func() { t.Logf("%s took %s", a.name, time.Since(start).Round(time.Second)) }()
			a.run(t, s)
		})
		s.saveState(t)
		if !ok {
			t.Fatalf("%s failed: the scenario stops here", a.name)
		}
	}
}

// config is what env.sh hands the suite in its environment, or the dev
// lab's script, dev/scripts/lab.sh, for make lab-test and lab-seed-data
// (DEV-01).
type config struct {
	work, out    string
	project      string
	composeFiles []string
	// envFile is the environment's .env, if it has one: the dev lab's is
	// optional.
	envFile   string
	httpsPort string
	mailPort  string
	// version is what /version must report for the master, its worker
	// binaries and labctl.
	version string
	image   string
	// masterURL is the master's public URL: https://mylab.test, through
	// Caddy, unless E2E_MASTER_URL names another, such as the dev lab's
	// http://localhost:8080, which the host and the client reach alike.
	masterURL string
	// vmAddresses are the VMs' addresses by number, from E2E_VM_ADDRESSES
	// ("1=10.213.0.11,2=…"), the dev lab's; without it, vmAddress derives
	// them from E2E_NET.
	vmAddresses map[int]string
	// lab is the dev lab (E2E_LAB=1), whose seed stands in for the setup
	// areas.
	lab bool
}

func loadConfig(t *testing.T) config {
	t.Helper()
	get := func(name string) string {
		v := os.Getenv(name)
		if v == "" {
			t.Fatalf("%s isn't set: run the suite with make e2e, or make e2e-up and make e2e-run", name)
		}
		return v
	}
	cfg := config{
		work:         get("E2E_WORK"),
		out:          get("E2E_OUT"),
		project:      get("E2E_COMPOSE_PROJECT"),
		composeFiles: strings.Split(get("E2E_COMPOSE_FILES"), ":"),
		envFile:      os.Getenv("E2E_ENV_FILE"),
		mailPort:     get("E2E_MAIL_PORT"),
		version:      get("E2E_VERSION"),
		image:        get("E2E_IMAGE"),
		masterURL:    os.Getenv("E2E_MASTER_URL"),
		lab:          os.Getenv("E2E_LAB") == "1",
	}
	if cfg.masterURL == "" || strings.HasPrefix(cfg.masterURL, "https://") {
		cfg.httpsPort = get("E2E_HTTPS_PORT")
	}
	if !cfg.lab && cfg.envFile == "" {
		get("E2E_ENV_FILE")
	}
	if v := os.Getenv("E2E_VM_ADDRESSES"); v != "" {
		cfg.vmAddresses = map[int]string{}
		for pair := range strings.SplitSeq(v, ",") {
			n, addr, ok := strings.Cut(pair, "=")
			var i int
			if _, err := fmt.Sscan(n, &i); !ok || err != nil {
				t.Fatalf("E2E_VM_ADDRESSES: %q isn't N=address", pair)
			}
			cfg.vmAddresses[i] = addr
		}
	}
	return cfg
}

// state is what an area leaves for the later ones, kept in the work
// directory, so that make e2e-run can run one area after the others ran.
type state struct {
	// Users are the suite's users, by their short names: admin,
	// maintainer, operator, viewer, auditor, maintainer-b and throwaway.
	Users map[string]*user `json:"users"`
	// Secrets are every secret that the suite set or saw, by a label, which
	// the secrets area looks for where users see things.
	Secrets map[string]string `json:"secrets"`
	// IDs are the IDs of what the scenario created, by kind and name, such
	// as "project e2e".
	IDs map[string]string `json:"ids"`
	// Values are other facts that later areas check, such as a digest.
	Values map[string]string `json:"values"`
}

func (s *suite) statePath() string { return filepath.Join(s.cfg.work, "state.json") }

func (s *suite) loadState(t *testing.T) {
	t.Helper()
	s.st = &state{Users: map[string]*user{}, Secrets: map[string]string{}, IDs: map[string]string{}, Values: map[string]string{}}
	b, err := os.ReadFile(s.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, s.st); err != nil {
		t.Fatalf("%s: %v", s.statePath(), err)
	}
}

func (s *suite) saveState(t *testing.T) {
	t.Helper()
	b, err := json.MarshalIndent(s.st, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.statePath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// secret records a secret under a label, for the secrets area. A label
// that has another value already gets a number: every value is kept.
func (s *suite) secret(label, value string) {
	if value == "" {
		return
	}
	name := label
	for n := 2; s.st.Secrets[name] != "" && s.st.Secrets[name] != value; n++ {
		name = fmt.Sprintf("%s (%d)", label, n)
	}
	s.st.Secrets[name] = value
}

// id returns the ID that the scenario recorded for a kind and a name.
func (s *suite) id(t *testing.T, kind, name string) string {
	t.Helper()
	id := s.st.IDs[kind+" "+name]
	if id == "" {
		t.Fatalf("no %s %q yet: an earlier area creates it", kind, name)
	}
	return id
}

func (s *suite) setID(kind, name, id string) { s.st.IDs[kind+" "+name] = id }
