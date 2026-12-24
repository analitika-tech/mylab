package labctl

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const (
	vm1 = "01a25eb5-0000-7000-8000-0000000000a1"
	vm2 = "01a25eb5-0000-7000-8000-0000000000a2"
)

// serverExecStream answers a command with its stream: started, the lines,
// a result each, and ended with the exit codes.
func serverExecStream(m *fakeMaster, codes ...string) {
	m.json("GET /projects/"+projectID+"/servers", `{"items":[{"id":"`+vm1+`","name":"vm-1"},{"id":"`+vm2+`","name":"vm-22"}],"next_cursor":null}`)
	m.handle("POST /projects/"+projectID+"/server-execs", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		servers := fmt.Sprintf(`[{"server_id":%q,"name":"vm-1","exit_code":%s,"error":null,"message":null},`+
			`{"server_id":%q,"name":"vm-22","exit_code":%s,"error":%s,"message":%s}]`, vm1, codes[0], vm2, codes[1], codes[2], codes[3])
		events := []string{
			`event: started` + "\n" + `data: {"id":"x1","command":"df -h /","status":"running","servers":[{"name":"vm-1"},{"name":"vm-22"}]}`,
			`event: output` + "\n" + `data: {"server_id":"` + vm1 + `","name":"vm-1","stream":"stdout","line":"/dev/sda1 50%"}`,
			`event: output` + "\n" + `data: {"server_id":"` + vm2 + `","name":"vm-22","stream":"stderr","line":"df: warning"}`,
			`event: ended` + "\n" + `data: {"id":"x1","command":"df -h /","status":"ended","end_reason":"finished","servers":` + servers + `}`,
		}
		_, _ = io.WriteString(w, "retry: 3000\n\n")
		for i, e := range events {
			_, _ = fmt.Fprintf(w, "id: %d\n%s\n\n", i+1, e)
		}
	})
}

// labctl server exec sends the command and the servers, prints each line
// after its server's name, then the results, and exits with 0 only when
// every server exited with 0.
func TestServerExec(t *testing.T) {
	m := newFakeMaster(t)
	serverExecStream(m, "0", "0", "null", "null")
	u := loggedIn(t, m)
	u.check(0, []string{"server", "exec", "vm-1", "vm-22", "--no-root", "--timeout", "30s", "--", "df", "-h", "/"},
		"vm-1  | /dev/sda1 50%", "vm-22 | df: warning", "SERVER  EXIT  ERROR  MESSAGE")
	if !strings.Contains(u.out.String(), "vm-1  | /dev/sda1") || strings.Contains(u.out.String(), "df: warning") {
		t.Errorf("stdout = %q, want the stdout lines alone", u.out.String())
	}
	calls := m.callsTo("POST /projects/" + projectID + "/server-execs")
	var body map[string]any
	if len(calls) != 1 || json.Unmarshal([]byte(calls[0].body), &body) != nil {
		t.Fatalf("the calls = %+v", calls)
	}
	if body["command"] != "df -h /" || body["no_root"] != true || body["timeout_seconds"] != float64(30) ||
		fmt.Sprint(body["server_ids"]) != "["+vm1+" "+vm2+"]" || body["all"] != nil {
		t.Errorf("the body = %v", body)
	}

	// A server that exited otherwise, or failed, is exit 1; -o json prints
	// the record alone on stdout.
	serverExecStream(m, "0", "null", `"unreachable"`, `"the server refused the connection"`)
	u.check(1, []string{"server", "exec", "--all", "-o", "json", "--", "sh", "-c", "echo ${TOKEN}; exit 3"})
	var rec struct {
		ID      string `json:"id"`
		Servers []struct {
			Name     string `json:"name"`
			ExitCode *int   `json:"exit_code"`
			Error    string `json:"error"`
		} `json:"servers"`
	}
	if err := json.Unmarshal(u.out.Bytes(), &rec); err != nil || rec.ID != "x1" || rec.Servers[1].Error != "unreachable" {
		t.Errorf("-o json = %q, %v", u.out.String(), err)
	}
	if !strings.Contains(u.err.String(), "vm-1  | /dev/sda1") {
		t.Errorf("with -o json, the output isn't on stderr: %q", u.err.String())
	}
	calls = m.callsTo("POST /projects/" + projectID + "/server-execs")
	if err := json.Unmarshal([]byte(calls[len(calls)-1].body), &body); err != nil || body["all"] != true ||
		body["command"] != `sh -c 'echo ${TOKEN}; exit 3'` {
		t.Errorf("the body = %v, %v", body, err)
	}

	for _, args := range [][]string{
		{"server", "exec", "vm-1"},
		{"server", "exec", "--", "true"},
		{"server", "exec", "vm-1", "--all", "--", "true"},
		{"server", "exec", "vm-1", "--timeout", "1.5s", "--", "true"},
	} {
		u.check(3, args)
	}
}

// A refusal is labctl's error, with the API's code.
func TestServerExecRefused(t *testing.T) {
	m := newFakeMaster(t)
	m.handle("POST /projects/"+projectID+"/server-execs", func(w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusConflict, "server_exec_disabled", "the project's server_exec setting is off",
			`{"location":"server_exec","message":"off"}`)
	})
	u := loggedIn(t, m)
	u.check(3, []string{"server", "exec", "--all", "--", "true"}, "server_exec_disabled: ", "server_exec: off")
}

// A stream that drops before the end names the command to check.
func TestServerExecDropped(t *testing.T) {
	m := newFakeMaster(t)
	m.handle("POST /projects/"+projectID+"/server-execs", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "retry: 3000\n\nid: 1\nevent: started\ndata: {\"id\":\"x9\",\"servers\":[]}\n\n")
	})
	u := loggedIn(t, m)
	u.check(3, []string{"server", "exec", "--all", "--", "true"}, "labctl server-exec get x9")
}

func TestShellLine(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"df -h / && free -m"}, "df -h / && free -m"},
		{[]string{"df", "-h", "/"}, "df -h /"},
		{[]string{"sh", "-c", "echo ${TOKEN}"}, "sh -c 'echo ${TOKEN}'"},
		{[]string{"echo", "it's"}, `echo 'it'\''s'`},
		{[]string{"printf", ""}, "printf ''"},
	} {
		if got := shellLine(tt.args); got != tt.want {
			t.Errorf("shellLine(%q) = %q, want %q", tt.args, got, tt.want)
		}
	}
}
