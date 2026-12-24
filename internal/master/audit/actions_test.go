package audit_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/audit"
)

// designAction is an action, or several, in DESIGN §6.5's list, such as
// `user.updated|disabled` or `server.*`.
var designAction = regexp.MustCompile("`([a-z][a-z_]*)\\.([a-z_|*]+)`")

// designActions returns the actions that DESIGN §6.5 lists.
func designActions(t *testing.T) []string {
	t.Helper()
	doc, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "DESIGN.md"))
	if err != nil {
		t.Fatal(err)
	}
	// The list is the paragraph after the line that starts with
	// **Actions**, up to the next one that starts with **.
	_, section, ok := strings.Cut(string(doc), "\n### 6.5 Audit log\n")
	section, _, _ = strings.Cut(section, "\n### ")
	_, list, found := strings.Cut(section, "\n**Actions**")
	_, list, _ = strings.Cut(list, "\n")
	list, _, _ = strings.Cut(list, "\n**")
	if !ok || !found {
		t.Fatal("DESIGN.md has no list of actions in §6.5")
	}
	var actions []string
	for _, m := range designAction.FindAllStringSubmatch(list, -1) {
		object, verbs := m[1], m[2]
		if verbs == "*" {
			verbs = "created|updated|deleted"
		}
		for verb := range strings.SplitSeq(verbs, "|") {
			actions = append(actions, object+"."+verb)
		}
	}
	if len(actions) == 0 {
		t.Fatal("found no actions in DESIGN §6.5")
	}
	return actions
}

func TestActionsMatchDesign(t *testing.T) {
	design := designActions(t)
	var code []string
	for _, a := range audit.Actions() {
		code = append(code, string(a))
		if !a.Valid() {
			t.Errorf("%s isn't valid", a)
		}
	}
	for _, a := range design {
		if !slices.Contains(code, a) {
			t.Errorf("DESIGN §6.5 lists %s, which internal/master/audit doesn't define", a)
		}
	}
	for _, a := range code {
		if !slices.Contains(design, a) {
			t.Errorf("internal/master/audit defines %s, which DESIGN §6.5 doesn't list", a)
		}
	}
	if audit.Action("user.teleported").Valid() {
		t.Error("an action that isn't defined is valid")
	}
}
