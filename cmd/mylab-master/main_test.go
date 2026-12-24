package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	tests := []struct {
		args     []string
		wantCode int
		// The output must contain these; an empty one must stay empty.
		wantStdout, wantStderr string
	}{
		{[]string{"version"}, exitOK, "version: 0.0.0-dev\ncommit: unknown\nbuilt_at: unknown\n", ""},
		{[]string{"help"}, exitOK, "Usage: mylab-master [command]", ""},
		{[]string{"-h"}, exitOK, "Usage: mylab-master [command]", ""},
		{[]string{"--help"}, exitOK, "Usage: mylab-master [command]", ""},
		// Without a command it runs serve, which the empty environment
		// fails to configure.
		{nil, exitUsage, "", "mylab-master: invalid configuration:\n  - MYLAB_PUBLIC_URL: required"},
		{[]string{"bogus"}, exitUsage, "", "mylab-master: unknown command \"bogus\"\n\nUsage: mylab-master [command]"},
		{[]string{"version", "extra"}, exitUsage, "", "mylab-master version: unexpected argument \"extra\"\n\nUsage: mylab-master version"},
		// openapi needs no configuration.
		{[]string{"openapi"}, exitOK, "\"openapi\": \"3.1.0\"", ""},
		{[]string{"openapi", "-h"}, exitOK, "Usage: mylab-master openapi [--out FILE]", ""},
		{[]string{"openapi", "extra"}, exitUsage, "", "mylab-master openapi: unexpected argument \"extra\""},
		// internal holds the kill helper, which the master runs itself. The
		// tests never run the helper: it would drop the test's privileges.
		{[]string{"internal"}, exitUsage, "", "mylab-master internal: no command given"},
		{[]string{"internal", "kill-uid"}, exitUsage, "",
			"mylab-master internal kill-uid: no --workspace given\n\nUsage: mylab-master internal kill-uid --workspace DIR"},
		{[]string{"internal", "kill-uid", "--workspace", "/var/lib/mylab-runs/x", "extra"}, exitUsage, "",
			"mylab-master internal kill-uid: unexpected argument \"extra\""},
	}
	for _, tt := range tests {
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), tt.args, environment{stdout: &stdout, stderr: &stderr, lookup: noEnv})
		if code != tt.wantCode {
			t.Errorf("run(%q) = %d, want %d", tt.args, code, tt.wantCode)
		}
		for _, out := range []struct {
			name, got, want string
		}{
			{"stdout", stdout.String(), tt.wantStdout},
			{"stderr", stderr.String(), tt.wantStderr},
		} {
			if out.want == "" && out.got != "" || !strings.Contains(out.got, out.want) {
				t.Errorf("run(%q) %s = %q, want %q", tt.args, out.name, out.got, out.want)
			}
		}
	}
}

// noEnv is an empty environment.
func noEnv(string) (string, bool) { return "", false }

// The usage doesn't list internal, whose commands only the master runs.
func TestRunHidesInternal(t *testing.T) {
	var stdout bytes.Buffer
	code := run(t.Context(), []string{"help"}, environment{stdout: &stdout, stderr: &stdout, lookup: noEnv})
	if code != exitOK || !strings.Contains(stdout.String(), "  help ") || strings.Contains(stdout.String(), "internal") {
		t.Errorf("run(help) = %d, with the output %q; want the usage without internal", code, stdout.String())
	}
}
