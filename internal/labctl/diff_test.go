package labctl

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const previewOp = "POST /projects/" + projectID + "/stacks/" + stackID + "/preview"

// The preview of a moved tag, a removed service, a created config and a
// warning, as the master answers it (DEP-09).
const changedPreview = `{"stack_id":"` + stackID + `","revision_number":3,"observed_at":"2026-12-10T13:00:00Z",
"services":[
 {"name":"hello_web","action":"update","restart":"yes","reasons":["its image's tag names another digest now"],
  "changes":[{"field":"image","before":["whoami:v1@sha256:aaa"],"after":["whoami:v1@sha256:bbb"]},
   {"field":"environment","before":["B","A"],"after":["A","B"]}],
  "image":{"image":"whoami:v1","running":"whoami:v1","running_digest":"sha256:aaa","digest":"sha256:bbb","tag_moved":true,"error":null}},
 {"name":"hello_old","action":"remove","restart":"no","reasons":[],"changes":[],"image":null}],
"networks":[],"configs":[{"name":"hello_app_0123456789ab","action":"create","reason":null}],"secrets":[],
"warnings":["the external network edge doesn't exist: the deploy would fail"]}`

// The preview of a stack that a deploy wouldn't change.
const unchangedPreview = `{"stack_id":"` + stackID + `","revision_number":3,"observed_at":"2026-12-10T13:00:00Z",
"services":[{"name":"hello_web","action":"unchanged","restart":"no","reasons":[],"changes":[],
 "image":{"image":"whoami:v1","running":"whoami:v1","running_digest":"sha256:aaa","digest":"sha256:aaa","tag_moved":false,"error":null}}],
"networks":[],"configs":[{"name":"hello_app_000000000001","action":"keep","reason":"a previous spec uses it"}],"secrets":[],"warnings":[]}`

// stack diff prints a line per service, with its action and restart, then
// each change, before and after, and the objects and the warnings; it exits
// with 2 when something would change, and 0 when nothing would, with -o
// json too. With -f, it previews the file, which it sends as content.
func TestStackDiff(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.json(previewOp, changedPreview)
	u.check(2, []string{"stack", "diff", "hello"},
		"hello_web: update, restart yes (its image's tag names another digest now)\n",
		"  image\n    - whoami:v1@sha256:aaa\n    + whoami:v1@sha256:bbb\n",
		"  environment\n    (the order changes)\n    - B\n    - A\n    + A\n    + B\n",
		"hello_old: remove, restart no\n",
		"config hello_app_0123456789ab: create\n",
		"warning: the external network edge doesn't exist: the deploy would fail\n")
	if cs := m.callsTo(previewOp); len(cs) != 1 || cs[0].body != "{}" {
		t.Errorf("the preview was %+v", cs)
	}
	u.check(2, []string{"stack", "diff", "hello", "-o", "json"}, `"tag_moved":true`)

	m.json(previewOp, unchangedPreview)
	u.check(0, []string{"stack", "diff", "hello"}, "hello_web: unchanged, restart no\n", "A deploy would change nothing.\n")

	u.env.Stdin = strings.NewReader("services:\n  web:\n    image: whoami:v2\n")
	u.check(0, []string{"stack", "diff", "hello", "-f", "-"})
	if cs := m.callsTo(previewOp); len(cs) != 4 || cs[3].body != `{"content":"services:\n  web:\n    image: whoami:v2\n"}` {
		t.Errorf("the preview of the file was %+v", cs[len(cs)-1])
	}

	u.check(3, []string{"stack", "diff", "nothere"}, "nothere")
	m.handle(previewOp, func(w http.ResponseWriter, _ *http.Request) {
		problem(w, http.StatusServiceUnavailable, "cluster_unavailable", "no manager's worker is connected", "")
	})
	u.check(3, []string{"stack", "diff", "hello"}, "cluster_unavailable")
}

// stack apply --dry-run validates and previews the file, saves nothing, and
// exits as stack diff does, or with 1 for a file that isn't valid; a stack
// that the project doesn't have yet is validated, and can't be previewed.
func TestStackApplyDryRun(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	dir := filepath.Join(t.TempDir(), "hello")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "compose.yaml")
	if err := os.WriteFile(file, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.json(previewOp, changedPreview)
	u.check(2, []string{"stack", "apply", "-f", file, "--dry-run"}, "hello_web: update, restart yes", "Nothing was saved.")
	if cs := m.callsTo(previewOp); len(cs) != 1 || cs[0].body != `{"content":"services: {}\n"}` {
		t.Errorf("the preview was %+v", cs)
	}
	m.json(previewOp, unchangedPreview)
	u.check(0, []string{"stack", "apply", "-f", file, "--dry-run"}, "A deploy would change nothing.", "Nothing was saved.")

	m.handle(previewOp, func(w http.ResponseWriter, _ *http.Request) {
		problem(w, 422, "stack_invalid", "the file is invalid", `{"location":"services.web.image","message":"is missing","line":4,"column":7}`)
	})
	u.check(1, []string{"stack", "apply", "-f", file, "--dry-run"}, file+":4:7: services.web.image: is missing\n")

	const validate = "POST /projects/" + projectID + "/stacks/validate"
	m.json(validate, `{"valid":true,"errors":[],"warnings":[]}`)
	u.check(2, []string{"stack", "apply", "-f", file, "--stack", "other", "--dry-run"}, "no stack other",
		"labctl stack diff other", "Nothing was saved.")
	if cs := m.callsTo(validate); len(cs) != 1 || cs[0].body != `{"content":"services: {}\n","stack_name":"other"}` {
		t.Errorf("the validation was %+v", cs)
	}
	m.json(validate, `{"valid":false,"errors":[{"location":"services","message":"is empty","line":1,"column":1}],"warnings":[]}`)
	u.check(1, []string{"stack", "apply", "-f", file, "--stack", "other", "--dry-run"}, file+":1:1: services: is empty")

	u.check(3, []string{"stack", "apply", "-f", file, "--dry-run", "--deploy"}, "--dry-run saves nothing")
	for _, op := range []string{"POST /projects/" + projectID + "/stacks", "POST /projects/" + projectID + "/stacks/" + stackID + "/revisions"} {
		if cs := m.callsTo(op); len(cs) != 0 {
			t.Errorf("a dry run saved something: %+v", cs)
		}
	}
}
