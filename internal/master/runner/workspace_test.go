package runner

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/analitika-tech/myLab/internal/master/servers"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

var update = flag.Bool("update", false, "rewrite the files of testdata/workspace from the runner's")

// goldenJob returns a job with a server of each kind: a manager on SSH's
// port, at an IPv4 address, a worker at an IPv6 address, and a database
// server, in no cluster group, at a DNS name (RES-09), on other ports, which
// share an SSH key.
func goldenJob(t *testing.T) Job {
	t.Helper()
	job := testJob(t, "- hosts: all\n")
	server := func(id, name, address, role string, port int, seed byte) servers.Target {
		w := testTarget(t, id, name, address, testKeyID2, seed)
		w.ClusterRole, w.Port = role, port
		return w
	}
	job.Targets = append(job.Targets,
		server("019ae182-3c00-7a1b-8c2d-0000000000b3", "db-1", "db-1.lab.example.com", servers.ClusterRoleDatabase, 2222, 3),
		server("019ae182-3c00-7a1b-8c2d-0000000000b2", "app-1", "2001:db8::1", servers.ClusterRoleWorker, 2200, 2),
	)
	job.Keys[testKeyID2] = secret.FromString("private key 2\n")
	return job
}

// The workspace of the golden files.
const goldenWorkspace = "/var/lib/mylab-runs/" + testRunID

// TestWorkspaceGolden keeps the files that a run's workspace gets the same
// as those of testdata/workspace, so that a change to them shows in review.
// A change that's intended rewrites them:
//
//	go test ./internal/master/runner -run TestWorkspaceGolden -update
func TestWorkspaceGolden(t *testing.T) {
	files, err := workspaceFiles(goldenWorkspace, goldenJob(t))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.name)
		if strings.HasPrefix(f.name, keysDir+"/") || f.name == playbookFile {
			continue
		}
		golden := filepath.Join("testdata", "workspace", f.name)
		if *update {
			if err := os.WriteFile(golden, f.data, 0o600); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(golden) //nolint:gosec // G304: the test's golden file.
		if err != nil {
			t.Fatal(err)
		}
		if string(f.data) != string(want) {
			t.Errorf("%s isn't %s. If the change is intended, rewrite the file with -update. The file:\n%s", f.name, golden, f.data)
		}
	}
	// The keys, by their IDs, then the other files.
	want := []string{"keys/" + testKeyID, "keys/" + testKeyID2, configFile, inventoryFile, knownHostsFile, playbookFile}
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Errorf("the workspace's files are %q, want %q", names, want)
	}
}

// The extra-vars and limit files exist only for a job with extra variables
// or a limit, and hold them as they are.
func TestWorkspaceOptionalFiles(t *testing.T) {
	job := goldenJob(t)
	job.ExtraVars = secret.FromString("a: 1\n")
	job.Limit = []string{"web-1", "db-1"}
	files, err := workspaceFiles(goldenWorkspace, job)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string)
	for _, f := range files {
		got[f.name] = string(f.data)
	}
	if got[extraVarsFile] != "a: 1\n" || got[limitFile] != "web-1\ndb-1\n" || got["keys/"+testKeyID2] != "private key 2\n" {
		t.Errorf("the workspace's files are %q", got)
	}
}

// Only a playbook that may run on the master gets a temporary directory
// there: the rest of its configuration is every run's.
func TestWorkspaceOnMaster(t *testing.T) {
	every, onMaster := string(ansibleConfig(goldenWorkspace, false)), string(ansibleConfig(goldenWorkspace, true))
	const line = "remote_tmp = $HOME/.ansible/tmp\n"
	if strings.Contains(every, "remote_tmp") || strings.Replace(onMaster, line, "", 1) != every ||
		!strings.Contains(strings.Split(onMaster, "\n\n")[0]+"\n", line) {
		t.Errorf("ansible.cfg of a playbook that may run on the master is:\n%s\nwant every run's, with %q in its "+
			"defaults:\n%s", onMaster, line, every)
	}
}

func TestCheckJob(t *testing.T) {
	tests := []struct {
		name   string
		change func(job *Job)
		// want is in the error, or "" for no error.
		want string
	}{
		{"valid", func(*Job) {}, ""},
		{"no server", func(job *Job) { job.Targets = nil }, ""},
		{"check mode, with a timeout, extra vars and a limit", func(job *Job) {
			job.Mode, job.Timeout, job.ExtraVars, job.Limit = ModeCheck, time.Minute, secret.FromString("a: 1\n"), []string{"web-1"}
		}, ""},
		{"an IPv6 address", func(job *Job) { job.Targets[0].Address = "2001:db8::a" }, ""},
		{"a DNS name", func(job *Job) { job.Targets[0].Address = "web-1.example.com" }, ""},
		{"a single-label DNS name", func(job *Job) { job.Targets[0].Address = "web-1" }, ""},
		{"the highest port", func(job *Job) { job.Targets[0].Port = 65535 }, ""},
		{"a worker", func(job *Job) { job.Targets[0].ClusterRole = servers.ClusterRoleWorker }, ""},
		{"a database server", func(job *Job) { job.Targets[0].ClusterRole = servers.ClusterRoleDatabase }, ""},
		{"an SSH user with digits, _ and -", func(job *Job) { job.Targets[0].SSHUser = "_ci-user_9" }, ""},
		{"a name of 63 characters", func(job *Job) { job.Targets[0].Name = strings.Repeat("a", 63) }, ""},
		{"a DNS name with a label of 63 characters", func(job *Job) {
			job.Targets[0].Address = strings.Repeat("a", 63) + ".example.com"
		}, ""},
		{"an SSH user of 32 characters", func(job *Job) { job.Targets[0].SSHUser = strings.Repeat("a", 32) }, ""},

		{"invalid run ID", func(job *Job) { job.RunID = "../x" }, `runner: invalid run ID "../x"`},
		{"invalid mode", func(job *Job) { job.Mode = "apply" }, `invalid job: invalid mode "apply"`},
		{"negative timeout", func(job *Job) { job.Timeout = -time.Nanosecond }, "negative timeout -1ns"},
		{"invalid server ID", func(job *Job) { job.Targets[0].ID = "1" }, `server "web-1": invalid ID`},
		{"a name that isn't a DNS label", func(job *Job) { job.Targets[0].Name = "web_1" }, "the name isn't a DNS label"},
		{"a name in upper case", func(job *Job) { job.Targets[0].Name = "Web-1" }, "the name isn't a DNS label"},
		{"a name that ends in -", func(job *Job) { job.Targets[0].Name = "web-" }, "the name isn't a DNS label"},
		{"a name of 64 characters", func(job *Job) { job.Targets[0].Name = strings.Repeat("a", 64) }, "the name isn't a DNS label"},
		{"invalid cluster role", func(job *Job) { job.Targets[0].ClusterRole = "Manager" }, `invalid cluster role "Manager"`},
		{"an address with a template", func(job *Job) { job.Targets[0].Address = "{{ x }}" }, "the address isn't"},
		{"an address with a space", func(job *Job) { job.Targets[0].Address = "web-1 -oProxyCommand=x" }, "the address isn't"},
		{"an address with a scheme", func(job *Job) { job.Targets[0].Address = "ssh://web-1" }, "the address isn't"},
		{"an address with a port", func(job *Job) { job.Targets[0].Address = "web-1:22" }, "the address isn't"},
		{"an address in upper case", func(job *Job) { job.Targets[0].Address = "Web-1.example.com" }, "the address isn't"},
		{"an IPv6 address not in canonical form", func(job *Job) { job.Targets[0].Address = "2001:DB8::A" }, "the address isn't"},
		{"an IPv6 address with a zone", func(job *Job) { job.Targets[0].Address = "fe80::1%eth0" }, "the address isn't"},
		{"an IPv4 address with leading zeros", func(job *Job) { job.Targets[0].Address = "192.0.2.010" }, "the address isn't"},
		{"a DNS name that ends in a number", func(job *Job) { job.Targets[0].Address = "web.1" }, "the address isn't"},
		{"a DNS name that ends in a hex number", func(job *Job) { job.Targets[0].Address = "web.0x1f" }, "the address isn't"},
		{"a DNS name with an empty label", func(job *Job) { job.Targets[0].Address = "web..example.com" }, "the address isn't"},
		{"a DNS name that ends in a dot", func(job *Job) { job.Targets[0].Address = "web.example.com." }, "the address isn't"},
		{"a DNS name with a label that ends in -", func(job *Job) { job.Targets[0].Address = "web-.example.com" }, "the address isn't"},
		{"a DNS name with a label of 64 characters", func(job *Job) {
			job.Targets[0].Address = strings.Repeat("a", 64) + ".example.com"
		}, "the address isn't"},
		{"a DNS name that's too long", func(job *Job) {
			job.Targets[0].Address = strings.Repeat("a.", servers.MaxAddressLength/2) + "aa"
		}, "the address isn't"},
		{"an empty address", func(job *Job) { job.Targets[0].Address = "" }, "the address isn't"},
		{"port 0", func(job *Job) { job.Targets[0].Port = 0 }, "invalid port 0"},
		{"port 65536", func(job *Job) { job.Targets[0].Port = 65536 }, "invalid port 65536"},
		{"an SSH user with a space", func(job *Job) { job.Targets[0].SSHUser = "root -oX" }, "invalid SSH user"},
		{"an SSH user with an @", func(job *Job) { job.Targets[0].SSHUser = "a@b" }, "invalid SSH user"},
		{"an SSH user in upper case", func(job *Job) { job.Targets[0].SSHUser = "Deploy" }, "invalid SSH user"},
		{"an SSH user with a .", func(job *Job) { job.Targets[0].SSHUser = "de.ploy" }, "invalid SSH user"},
		{"an SSH user of 33 characters", func(job *Job) { job.Targets[0].SSHUser = strings.Repeat("a", 33) }, "invalid SSH user"},
		{"invalid SSH key ID", func(job *Job) { job.Targets[0].SSHKeyID = "../../x" }, "invalid SSH key ID"},
		{"invalid host key", func(job *Job) { job.Targets[0].HostKey.PublicKey = "ssh-ed25519 AAAA" }, "invalid pinned host key"},
		{"a host key with a comment", func(job *Job) { job.Targets[0].HostKey.PublicKey += " root@web-1" }, `isn't in the form "type base64"`},
		{"a host key with options", func(job *Job) {
			job.Targets[0].HostKey.PublicKey = "cert-authority " + job.Targets[0].HostKey.PublicKey
		}, `isn't in the form "type base64"`},
		{"a host key on two lines", func(job *Job) { job.Targets[0].HostKey.PublicKey += "\nweb-2 ssh-ed25519 AAAA" }, "pinned host key"},
		{"two servers with a name", func(job *Job) { job.Targets = append(job.Targets, job.Targets[0]) }, `two servers are named "web-1"`},
		{"no private key", func(job *Job) { job.Keys = nil }, `server "web-1": no private key for its SSH key ` + testKeyID},
		{"an empty private key", func(job *Job) { job.Keys[testKeyID] = secret.Value{} }, "no private key"},
		{"a limit to the master", func(job *Job) { job.Limit = []string{"web-1", Localhost} }, `the limit names "localhost"`},
		{"a limit to the master, of a playbook that may run there", func(job *Job) {
			job.OnMaster, job.Limit = true, []string{"web-1", Localhost}
		}, ""},
		{"a limit to another server", func(job *Job) { job.Limit = []string{"web-1", "web-2"} }, `the limit names "web-2"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := testJob(t, "")
			tt.change(&job)
			err := checkJob(job)
			switch {
			case tt.want == "" && err != nil:
				t.Errorf("checkJob = %v, want nil", err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("checkJob = %v, want an error with %q", err, tt.want)
			}
		})
	}
}
