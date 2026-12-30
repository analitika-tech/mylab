package labctl

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/coder/websocket"
)

const (
	webContainer  = "3f4d2c1b0a99887766554433221100ffeeddccbbaa99887766554433221100ff"
	proxyVM1      = "aaaa2c1b0a99887766554433221100ffeeddccbbaa99887766554433221100ff"
	proxyVM2      = "bbbb2c1b0a99887766554433221100ffeeddccbbaa99887766554433221100ff"
	bareVM1       = "01a25eb5-0000-7000-8000-000000000021"
	bareVM2       = "01a25eb5-0000-7000-8000-000000000022"
	containerList = `{"items":[
{"id":"` + webContainer + `","name":"shop-web-1","image":"nginx:1.29","server":{"id":"` + bareVM1 + `","name":"vm-1"},"compose":{"project":"shop","service":"web"},
 "state":"running","health":"healthy","ports":[{"host_ip":"0.0.0.0","host_port":8080,"container_port":80,"protocol":"tcp"},{"host_ip":"","host_port":0,"container_port":443,"protocol":"tcp"}],
 "restart_count":2,"started_at":"2026-12-13T13:00:00Z"},
{"id":"` + proxyVM1 + `","name":"proxy","image":"evil\u001b[2J","server":{"id":"` + bareVM1 + `","name":"vm-1"},"compose":null,"state":"exited","ports":[]},
{"id":"` + proxyVM2 + `","name":"proxy","image":"caddy","server":{"id":"` + bareVM2 + `","name":"vm-2"},"compose":null,"state":"running","ports":[]}],
"next_cursor":null,"compose_projects":["shop"],"servers":[{"id":"` + bareVM1 + `","name":"vm-1","containers":2,"truncated":false,"error":null},
{"id":"x","name":"vm-3","containers":0,"truncated":false,"error":{"code":"docker_access_off","message":"run worker-install on it"}}]}`
)

// The list is a table of every server's containers, whose text can't reach
// the terminal's controls; a server that can't answer is named on stderr,
// and when none can, the command fails.
func TestContainerList(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.json("GET /projects/"+projectID+"/containers", containerList)
	u.check(0, []string{"container", "list", "--compose-project", "shop", "--state", "running"},
		"shop-web-1", "0.0.0.0:8080->80/tcp, 443/tcp", "vm-3: docker_access_off: run worker-install on it")
	if strings.Contains(u.out.String(), "\x1b") {
		t.Errorf("the table has a control character: %q", u.out.String())
	}
	if q := m.callsTo("GET /projects/" + projectID + "/containers")[0].query; q != "compose_project=shop&limit=200&state=running" {
		t.Errorf("the list asked for %s", q)
	}
	m.json("GET /projects/"+projectID+"/containers", `{"items":[],"next_cursor":null,"compose_projects":[],"servers":[
{"id":"x","name":"vm-3","containers":0,"truncated":false,"error":{"code":"worker_missing","message":"no worker"}}]}`)
	u.check(3, []string{"container", "list"}, "vm-3: worker_missing: no worker", "no server could say")
	u.check(3, []string{"container", "restart", "shop-web-1"}, "vm-3: worker_missing", "no server could say")
}

// A container is named by its name, or the start of its ID; a name on two
// servers needs --server.
func TestContainerCommands(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.json("GET /projects/"+projectID+"/containers", containerList)
	path := "/projects/" + projectID + "/servers/" + bareVM1 + "/containers/" + webContainer
	m.json("GET "+path, `{"id":"`+webContainer+`","name":"shop-web-1","state":"running"}`)
	m.json("POST "+path+"/restart", `{"id":"`+webContainer+`","name":"shop-web-1","state":"running"}`)
	u.check(0, []string{"container", "get", webContainer[:12]}, "shop-web-1")
	u.check(0, []string{"container", "restart", "shop-web-1"}, "shop-web-1")
	if n := len(m.callsTo("POST " + path + "/restart")); n != 1 {
		t.Errorf("%d restarts", n)
	}
	u.check(3, []string{"container", "restart", "proxy"}, "2 containers are called", "vm-1, vm-2", "--server")
	u.check(3, []string{"container", "restart", "shop"}, `there's no container "shop"`)

	m.handle("GET "+path+"/logs", stream("event: lines\nid: 1\ndata: {\"lines\":[{\"ts\":\"t\",\"stream\":\"stdout\",\"text\":\"ready\"},"+
		"{\"ts\":\"t\",\"stream\":\"stderr\",\"text\":\"oops\"}]}\n\nevent: end\ndata: {\"reason\":\"eof\"}\n\n", nil))
	u.check(0, []string{"container", "logs", "shop-web-1", "--tail", "5"})
	if u.out.String() != "ready\n" || u.err.String() != "oops\n" {
		t.Errorf("the logs printed %q and %q", u.out.String(), u.err.String())
	}
	m.handle("GET "+path+"/logs/download", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "t stdout ready\n") })
	u.check(0, []string{"container", "logs", "shop-web-1", "--download"}, "t stdout ready\n")
	u.check(3, []string{"container", "logs", "shop-web-1", "--download", "--follow"}, "--download has no --follow")

	opened := ""
	m.handle("GET "+path+"/session", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"mylab.session.v1"}})
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.CloseNow() }()
		_, b, _ := conn.Read(r.Context())
		opened = string(b)
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"end","reason":"exited","exit_code":7}`))
		_, _, _ = conn.Read(r.Context())
	})
	u.env.Stdin = strings.NewReader("")
	u.check(7, []string{"container", "exec", "shop-web-1", "--user", "root", "--", "id"})
	if opened != `{"command":["id"],"tty":false,"type":"open","user":"root"}` {
		t.Errorf("the session opened with %s", opened)
	}
}
