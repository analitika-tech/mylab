package labctl

import (
	"strings"
	"testing"
)

// platform-variable create --scope takes platform-playbooks or
// platform_playbooks, and get shows the scope; platform-playbook update
// --platform-only-variables sends the names, separated by commas, and ""
// clears them (RES-10).
func TestPlatformOnlyFlags(t *testing.T) {
	m := newFakeMaster(t)
	u := loggedIn(t, m)
	m.json("POST /platform-variables", `{"id":"v1","name":"PP_TOKEN","secret":true,"scope":"platform_playbooks","version":1}`)
	u.env.Stdin = strings.NewReader("the platform playbooks' token\n")
	u.check(0, []string{"platform-variable", "create", "PP_TOKEN", "--secret", "--scope", "platform-playbooks"},
		"Scope:", "platform_playbooks")
	u.env.Stdin = strings.NewReader("the platform playbooks' token\n")
	u.check(0, []string{"platform-variable", "create", "PP_TOKEN", "--secret", "--scope", "platform_playbooks"})
	cs := m.callsTo("POST /platform-variables")
	if len(cs) != 2 {
		t.Fatalf("the creates were %+v", cs)
	}
	for _, c := range cs {
		if !strings.Contains(c.body, `"scope":"platform_playbooks"`) {
			t.Errorf("the create was %+v", c)
		}
	}

	const id = "0192d6c5-8f3a-7b1e-9c2d-4e5f6a7b8c9d"
	m.json("GET /platform-playbooks", `{"items":[{"id":"`+id+`","name":"create-vm"}],"next_cursor":null}`)
	m.json("PATCH /platform-playbooks/"+id, `{"id":"`+id+`","name":"create-vm","platform_only_variables":["HCLOUD_TOKEN","PP_TOKEN"]}`)
	u.check(0, []string{"platform-playbook", "update", "create-vm", "--platform-only-variables", "PP_TOKEN, HCLOUD_TOKEN"},
		"Platform-only variables:", "HCLOUD_TOKEN, PP_TOKEN")
	u.check(0, []string{"platform-playbook", "update", "create-vm", "--platform-only-variables", ""})
	cs = m.callsTo("PATCH /platform-playbooks/" + id)
	if len(cs) != 2 || cs[0].body != `{"platform_only_variables":["PP_TOKEN","HCLOUD_TOKEN"]}` ||
		cs[1].body != `{"platform_only_variables":[]}` {
		t.Errorf("the updates were %+v", cs)
	}
}
