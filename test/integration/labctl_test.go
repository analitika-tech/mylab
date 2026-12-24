package integration_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/analitika-tech/mylab/internal/labctl"
	"github.com/analitika-tech/mylab/internal/labctl/config"
	"github.com/analitika-tech/mylab/internal/master/deployments/deploymentsapi"
)

// lossyProxy returns the URL of a proxy to the lab's master, which forwards
// everything, but loses the answer to the first request that lose picks: the
// master got it, and the client's connection drops.
func lossyProxy(l *lab, lose func(*http.Request) bool) (string, *atomic.Int64) {
	l.t.Helper()
	target, err := url.Parse("http://" + l.addr)
	if err != nil {
		l.t.Fatal(err)
	}
	var picked atomic.Int64
	rp := httputil.NewSingleHostReverseProxy(target)
	rp.FlushInterval = -1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !lose(r) || picked.Add(1) > 1 {
			rp.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		rp.ServeHTTP(rec, r)
		if rec.Code/100 != 2 {
			l.t.Errorf("the request whose answer gets lost got %d %s", rec.Code, rec.Body)
		}
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	l.t.Cleanup(srv.Close)
	return srv.URL, &picked
}

// runLabctl runs labctl as the project's owner, against the master at the URL,
// and returns its exit code and its output.
func runLabctl(l *lab, masterURL string, args ...string) (code int, stdout, stderr string) {
	l.t.Helper()
	path := filepath.Join(l.t.TempDir(), "labctl", "config.json")
	f, err := config.Load(path)
	if err != nil {
		l.t.Fatal(err)
	}
	f.Current = "lab"
	f.Contexts["lab"] = &config.Context{URL: masterURL, Token: config.Token(l.session), ProjectID: l.project}
	if err := f.Save(); err != nil {
		l.t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code = labctl.Run(l.t.Context(), args, labctl.Env{
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut, Getenv: func(string) string { return "" }, ConfigPath: path,
		Hostname: os.Hostname, OpenBrowser: func(string) error { return nil }, Version: "0.0.0-dev",
	})
	if s := out.String() + errOut.String(); strings.Contains(s, l.session) || strings.Contains(s, dbPassword) {
		l.t.Errorf("labctl %s prints the token or a secret: %s", strings.Join(args, " "), s)
	}
	return code, out.String(), errOut.String()
}

// listDeployments returns the stack's deployments, newest first.
func (l *lab) listDeployments() []deploymentsapi.Deployment {
	l.t.Helper()
	_, body := l.call(http.MethodGet, "/stacks/"+l.stackID+"/deployments", nil)
	var p struct {
		Items []deploymentsapi.Deployment `json:"items"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		l.t.Fatal(err)
	}
	return p.Items
}

// labctl saves a revision with the source cli, and deploys it with the
// trigger cli, in one request (#244), and follows it. When the answer to that
// request is lost, it sends it again with the same Idempotency-Key, and
// there's still one revision, and one deployment.
func TestLabctlDeploys(t *testing.T) {
	l, _, _ := deployLab(t, script{Lines: []string{"Creating service hello_web"}})
	isSave := func(r *http.Request) bool {
		return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/revisions")
	}
	proxy, sent := lossyProxy(l, isSave)
	file := filepath.Join(t.TempDir(), "compose.yaml")
	if err := os.WriteFile(file, []byte(stackFile+"# from the CLI\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runLabctl(l, proxy, "stack", "apply", "-f", file, "--stack", "hello", "--deploy", "--follow", "--debug")
	if code != 0 || !strings.Contains(out, "Creating service hello_web") || !strings.Contains(errOut, "Revision 2") {
		t.Fatalf("labctl stack apply exits with %d:\n%s%s", code, out, errOut)
	}
	if n := sent.Load(); n != 2 {
		t.Errorf("the save, which deploys too, was sent %d times, want twice", n)
	}
	ds := l.listDeployments()
	if len(ds) != 1 || ds[0].Trigger != "cli" || ds[0].Status != "succeeded" || ds[0].RevisionNumber == nil || *ds[0].RevisionNumber != 2 {
		t.Errorf("the deployments are %+v, want one, of revision 2, by the CLI", ds)
	}
	if _, body := l.call(http.MethodGet, "/stacks/"+l.stackID+"/revisions/2", nil); !bytes.Contains(body, []byte(`"source":"cli"`)) {
		t.Errorf("revision 2 is %s, want the source cli", body)
	}

	// -o json is the API's own answer.
	resp := l.do(http.MethodGet, "/deployments/"+ds[0].ID, nil)
	want, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if _, out, _ := runLabctl(l, proxy, "deployment", "get", ds[0].ID, "-o", "json"); out != string(want) {
		t.Errorf("labctl prints %q, and the API answers %q", out, want)
	}

	// A file with an error says where it is.
	if err := os.WriteFile(file, []byte("services:\n  web:\n    build: .\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = runLabctl(l, proxy, "stack", "apply", "-f", file, "--stack", "hello")
	if code != 3 || !strings.Contains(errOut, file+":") || !strings.Contains(errOut, "labctl: stack_invalid: ") {
		t.Errorf("an invalid file exits with %d: %s", code, errOut)
	}
}

// A deployment that fails is the exit code 1.
func TestLabctlDeployFails(t *testing.T) {
	l, _, _ := deployLab(t, script{Lines: []string{"no such image"}, Exit: 1})
	code, out, errOut := runLabctl(l, "http://"+l.addr, "deploy", "hello", "--follow")
	if code != 1 || !strings.Contains(out, "deploy_failed") || !strings.Contains(errOut, "failed") {
		t.Errorf("labctl deploy exits with %d:\n%s%s", code, out, errOut)
	}
}
