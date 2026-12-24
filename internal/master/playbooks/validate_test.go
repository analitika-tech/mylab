package playbooks_test

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/playbooks"
)

// The messages of the errors that Validate reports, as the API shows them.
const (
	localConnection = "uses the local connection, which runs tasks on the master itself: plays run only on the " +
		"project's servers"
	localConnectionVar = "sets the local connection, which runs tasks on the master itself: plays run only on " +
		"the project's servers"
	localAction = "runs the action on the master itself: tasks run only on the project's servers"
	varsPrompt  = "prompts for variables, which runs can't answer, since they have no terminal: use the project's " +
		"variables"
	varsFiles = "loads variables from files, which runs don't have: a playbook is a single file, so inline the " +
		"variables, or use the project's variables"
	importPlaybook = "imports another playbook, which runs don't have: a playbook is a single file, so inline the " +
		"plays"
	include      = "includes another file, which runs don't have: a playbook is a single file, so inline the content"
	includeTasks = "includes tasks from another file, which runs don't have: a playbook is a single file, so inline " +
		"the tasks"
	importTasks = "imports tasks from another file, which runs don't have: a playbook is a single file, so inline " +
		"the tasks"
	includeVars = "loads variables from a file, which runs don't have: a playbook is a single file, so inline the " +
		"variables, or use the project's variables"

	empty          = "is empty: a playbook is a list of plays"
	notPlays       = "must be a list of plays"
	noPlays        = "has no plays: a playbook is a list of plays"
	secondDocument = "starts a second YAML document: a playbook is one document, a list of plays"
	notPlay        = "must be a play: a mapping of keywords, such as hosts and tasks"
	noHosts        = "has no hosts: every play needs the hosts, or the groups of the project's servers, that it " +
		"targets"
	hostsEmpty = "is empty: name the hosts, or the groups of the project's servers, that the play targets"
	hostsType  = "must be a host pattern, or a list of them: the names of the project's servers or of their groups"
	notTasks   = "must be a list of tasks"
	notTask    = "must be a task: a mapping of a module and its keywords, or a block"
	notRoles   = "must be a list of roles"

	unsupported = "uses mylab_vars other than to reference a variable: reference one as mylab_vars.NAME, " +
		`mylab_vars['NAME'] or mylab_vars["NAME"]`
	badAttribute = "uses mylab_vars with an attribute that isn't a variable's name: names are 1 to 128 upper-case " +
		"letters, digits and underscores, not starting with a digit"
	badKey = "uses mylab_vars with a key that isn't a variable's name in quotes: reference a variable as " +
		`mylab_vars['NAME'] or mylab_vars["NAME"]`
)

// targets is the message of the error about a play that targets the local
// name.
func targets(name string) string {
	return "targets " + name + ", which is the master itself: plays run only on the project's servers"
}

// delegates is the message of the error about a task that delegates to the
// local name.
func delegates(name string) string {
	return "delegates to " + name + ", which is the master itself: tasks run only on the project's servers"
}

// reserved is the message of the error about a reference to the reserved
// name.
func reserved(name string) string {
	return "references mylab_vars." + name + ", whose name is reserved: no variable can have it"
}

// at is an error, or a reference, as errorsOf and referencesOf give them:
// its line, its column, its location, and its message or the variable's
// name.
func at(line, column int, location, what string) string {
	return fmt.Sprintf("%d:%d %s: %s", line, column, location, what)
}

// errorsOf returns the errors of r, as at gives them.
func errorsOf(r playbooks.Result) []string {
	got := []string{}
	for _, e := range r.Errors {
		got = append(got, at(e.Line, e.Column, e.Location, e.Message))
	}
	return got
}

// referencesOf returns the references of r, as at gives them.
func referencesOf(r playbooks.Result) []string {
	got := []string{}
	for _, ref := range r.References {
		got = append(got, at(ref.Line, ref.Column, ref.Location(), ref.Name))
	}
	return got
}

// checkErrors fails the test unless Validate finds the errors in the
// content, and returns what it found.
func checkErrors(t *testing.T, what, content string, want ...string) playbooks.Result {
	t.Helper()
	r := playbooks.Validate(content)
	if want == nil {
		want = []string{}
	}
	if got := errorsOf(r); !slices.Equal(got, want) {
		t.Errorf("the errors of %s are:\n%s\nwant:\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if r.Valid() != (len(want) == 0) {
		t.Errorf("%s is valid: %t, with %d errors", what, r.Valid(), len(want))
	}
	return r
}

// checkReferences fails the test unless the references of r are want.
func checkReferences(t *testing.T, what string, r playbooks.Result, want ...string) {
	t.Helper()
	if want == nil {
		want = []string{}
	}
	if got := referencesOf(r); !slices.Equal(got, want) {
		t.Errorf("the references of %s are:\n%s\nwant:\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// lines returns the lines as text, each ending with a line feed.
func lines(ls ...string) string {
	return strings.Join(ls, "\n") + "\n"
}

// Each form that DESIGN §6.7 forbids is an error at its line and column,
// wherever it is, in each of its spellings.
func TestForbidden(t *testing.T) {
	for _, tc := range []struct {
		what    string
		content string
		want    []string
	}{
		{"hosts: localhost", lines(
			"- hosts: localhost",
			"  tasks:",
			"    - ansible.builtin.ping:",
		), []string{at(1, 10, "content[0].hosts", targets("localhost"))}},
		{"hosts: 127.0.0.1", "- hosts: 127.0.0.1\n", []string{at(1, 10, "content[0].hosts", targets("127.0.0.1"))}},
		{"hosts: ::1", "- hosts: ::1\n", []string{at(1, 10, "content[0].hosts", targets("::1"))}},
		{"a local name in a list of hosts, in any case", lines(
			"- hosts:",
			"    - web",
			"    - LocalHost",
			`- hosts: [web, "127.0.0.1"]`,
		), []string{
			at(3, 7, "content[0].hosts[1]", targets("localhost")),
			at(4, 16, "content[1].hosts[1]", targets("127.0.0.1")),
		}},
		// A part of a pattern targets its hosts whatever its subscript, the
		// white space around it, the templates of any kind beside it, and a
		// bracket that isn't closed.
		{"a local name in a pattern", lines(
			"- hosts: web:&localhost",
			"- hosts: web,127.0.0.1",
			`- hosts: "web:localhost[0]"`,
			"- hosts: web localhost",
			"- hosts: web:LOCALHOST:!db",
			"- hosts: web,::1",
			"- hosts: ' localhost '",
			`- hosts: "localhost[-1]"`,
			`- hosts: "localhost[0-1]"`,
			`- hosts: "localhost[0:]"`,
			`- hosts: "web\tlocalhost"`,
			`- hosts: "web\u00a0localhost"`,
			`- hosts: "{{ target }}:localhost"`,
			`- hosts: "localhost["`,
			`- hosts: "{% if x %}web{% endif %}:localhost"`,
			`- hosts: "web, &::1"`,
		), []string{
			at(1, 10, "content[0].hosts", targets("localhost")),
			at(2, 10, "content[1].hosts", targets("127.0.0.1")),
			at(3, 10, "content[2].hosts", targets("localhost")),
			at(4, 10, "content[3].hosts", targets("localhost")),
			at(5, 10, "content[4].hosts", targets("localhost")),
			at(6, 10, "content[5].hosts", targets("::1")),
			at(7, 10, "content[6].hosts", targets("localhost")),
			at(8, 10, "content[7].hosts", targets("localhost")),
			at(9, 10, "content[8].hosts", targets("localhost")),
			at(10, 10, "content[9].hosts", targets("localhost")),
			at(11, 10, "content[10].hosts", targets("localhost")),
			at(12, 10, "content[11].hosts", targets("localhost")),
			at(13, 10, "content[12].hosts", targets("localhost")),
			at(14, 10, "content[13].hosts", targets("localhost")),
			at(15, 10, "content[14].hosts", targets("localhost")),
			at(16, 10, "content[15].hosts", targets("::1")),
		}},
		{"connection: local on a play", lines(
			"- hosts: all",
			"  connection: local",
		), []string{at(2, 15, "content[0].connection", localConnection)}},
		{"connection: local on a task, a block and a handler, by any of its names", lines(
			"- hosts: all",
			"  tasks:",
			"    - name: Ping",
			"      ansible.builtin.ping:",
			"      connection: local",
			"    - block:",
			"        - ansible.builtin.ping:",
			"      connection: ansible.builtin.local",
			"  handlers:",
			"    - ansible.builtin.ping:",
			"      connection: ansible.legacy.local",
		), []string{
			at(5, 19, "content[0].tasks[0].connection", localConnection),
			at(8, 19, "content[0].tasks[1].connection", localConnection),
			at(11, 19, "content[0].handlers[0].connection", localConnection),
		}},
		{"ansible_connection: local wherever variables are set", lines(
			"- hosts: all",
			"  vars:",
			"    ansible_connection: local",
			"  tasks:",
			"    - block:",
			"        - ansible.builtin.ping:",
			"          vars:",
			"            ansible_connection: local",
			"      vars:",
			"        ansible_connection: LOCAL",
			"    - ansible.builtin.set_fact:",
			"        ansible_connection: ansible.builtin.local",
		), []string{
			at(3, 25, "content[0].vars.ansible_connection", localConnectionVar),
			at(8, 33, "content[0].tasks[0].block[0].vars.ansible_connection", localConnectionVar),
			at(10, 29, "content[0].tasks[0].vars.ansible_connection", localConnectionVar),
			at(12, 29, `content[0].tasks[1]["ansible.builtin.set_fact"].ansible_connection`, localConnectionVar),
		}},
		{"delegate_to a local name", lines(
			"- hosts: all",
			"  tasks:",
			"    - ansible.builtin.command: id",
			"      delegate_to: localhost",
			"    - ansible.builtin.command: id",
			`      delegate_to: "::1"`,
			"    - ansible.builtin.command: id",
			`      delegate_to: " 127.0.0.1 "`,
		), []string{
			at(4, 20, "content[0].tasks[0].delegate_to", delegates("localhost")),
			at(6, 20, "content[0].tasks[1].delegate_to", delegates("::1")),
			at(8, 20, "content[0].tasks[2].delegate_to", delegates("127.0.0.1")),
		}},
		{"local_action", lines(
			"- hosts: all",
			"  tasks:",
			"    - local_action: ansible.builtin.command id",
			"    - block:",
			"        - local_action:",
			"            module: ansible.builtin.command",
			"            cmd: id",
		), []string{
			at(3, 7, "content[0].tasks[0].local_action", localAction),
			at(5, 11, "content[0].tasks[1].block[0].local_action", localAction),
		}},
		{"vars_prompt", lines(
			"- hosts: all",
			"  vars_prompt:",
			"    - name: password",
		), []string{at(2, 3, "content[0].vars_prompt", varsPrompt)}},
		{"vars_files", lines(
			"- hosts: all",
			"  vars_files:",
			"    - vars.yml",
		), []string{at(2, 3, "content[0].vars_files", varsFiles)}},
		// A play that imports a playbook has no hosts of its own, which
		// isn't another error.
		{"import_playbook", lines(
			"- ansible.builtin.import_playbook: other.yml",
			"- import_playbook: other.yml",
			"- name: Includes",
			"  include: other.yml",
		), []string{
			at(1, 3, `content[0]["ansible.builtin.import_playbook"]`, importPlaybook),
			at(2, 3, "content[1].import_playbook", importPlaybook),
			at(4, 3, "content[2].include", include),
		}},
		{"the modules that read other files, by any of their names, and as actions", lines(
			"- hosts: all",
			"  tasks:",
			"    - include_tasks: other.yml",
			"    - ansible.builtin.import_tasks: other.yml",
			"    - ansible.legacy.include_vars: vars.yml",
			"    - include: other.yml",
			"    - action: include_tasks other.yml",
			"    - action:",
			"        module: ansible.builtin.import_tasks",
			"        file: other.yml",
			"  pre_tasks:",
			"    - ansible.builtin.include_vars:",
			"        file: vars.yml",
		), []string{
			at(3, 7, "content[0].tasks[0].include_tasks", includeTasks),
			at(4, 7, `content[0].tasks[1]["ansible.builtin.import_tasks"]`, importTasks),
			at(5, 7, `content[0].tasks[2]["ansible.legacy.include_vars"]`, includeVars),
			at(6, 7, "content[0].tasks[3].include", include),
			at(7, 15, "content[0].tasks[4].action", includeTasks),
			at(9, 17, "content[0].tasks[5].action.module", importTasks),
			at(12, 7, `content[0].pre_tasks[0]["ansible.builtin.include_vars"]`, includeVars),
		}},
		// As Ansible reads them: an action's module after white space of
		// any kind, and a module's name in white space.
		{"an action's module in white space", lines(
			"- hosts: all",
			"  tasks:",
			`    - action: "\tinclude_tasks other.yml"`,
			"    - action:",
			`        module: " include_tasks "`,
		), []string{
			at(3, 15, "content[0].tasks[0].action", includeTasks),
			at(5, 17, "content[0].tasks[1].action.module", includeTasks),
		}},
		{"a role's connection and delegation", lines(
			"- hosts: all",
			"  roles:",
			"    - role: common",
			"      connection: local",
			"    - role: web",
			"      delegate_to: 127.0.0.1",
		), []string{
			at(4, 19, "content[0].roles[0].connection", localConnection),
			at(6, 20, "content[0].roles[1].delegate_to", delegates("127.0.0.1")),
		}},
		{"the keywords that include_role's apply gives the role's tasks", lines(
			"- hosts: all",
			"  tasks:",
			"    - ansible.builtin.include_role:",
			"        name: common",
			"        apply:",
			"          delegate_to: localhost",
			"          connection: local",
		), []string{
			at(6, 24, `content[0].tasks[0]["ansible.builtin.include_role"].apply.delegate_to`, delegates("localhost")),
			at(7, 23, `content[0].tasks[0]["ansible.builtin.include_role"].apply.connection`, localConnection),
		}},
		{"rescue and always, in post_tasks", lines(
			"- hosts: all",
			"  post_tasks:",
			"    - block:",
			"        - ansible.builtin.ping:",
			"      rescue:",
			"        - ansible.builtin.ping:",
			"          delegate_to: localhost",
			"      always:",
			"        - local_action: ansible.builtin.ping",
		), []string{
			at(7, 24, "content[0].post_tasks[0].rescue[0].delegate_to", delegates("localhost")),
			at(9, 11, "content[0].post_tasks[0].always[0].local_action", localAction),
		}},
	} {
		checkErrors(t, tc.what, tc.content, tc.want...)
	}
}

// What only looks like a forbidden form isn't one: an exclusion, a regular
// expression, a template, closed or not, a Jinja comment, a name that
// merely starts like a local one, a string that mentions one, and the
// modules that don't read files. Nor are the keywords without a value.
func TestAllowed(t *testing.T) {
	r := checkErrors(t, "a playbook of what's allowed", lines(
		"- name: Everything that's allowed",
		`  hosts: "all:!localhost:~^local.*:{{ target }}:localhost_group:web[0]"`,
		"  connection: ssh",
		"  vars:",
		"    ansible_connection: ssh",
		"    hosts: localhost",
		"    connection: local",
		"  tasks:",
		"    - name: localhost",
		"      ansible.builtin.debug:",
		`        msg: "{{ inventory_hostname == 'localhost' }}"`,
		`      delegate_to: "{{ groups['web'][0] }}"`,
		"    - ansible.builtin.command: echo include_tasks local_action",
		"      delegate_to: web1",
		"    - ansible.builtin.include_role:",
		"        name: common",
		"        apply:",
		"          tags: [common]",
		"    - action: ansible.builtin.ping",
		"    - action:",
		"        module: ansible.builtin.ping",
		"    - ansible.builtin.import_role:",
		"        name: common",
		"  roles:",
		"    - common",
		"    - role: web",
		`      delegate_to: "{{ x }}"`,
		`- hosts: [web, ""]`,
		"  tasks: ~",
		"  roles: []",
		"- hosts: '{{ target }}'",
		`- hosts: "!localhost"`,
		`- hosts: "local{{ x }}host"`,
		`- hosts: "{{ x:localhost"`,
		`- hosts: "{# localhost #}web"`,
		`- hosts: "{% set h = localhost %}web"`,
		`- hosts: "web{"`,
		"- hosts: web",
		"  roles: ~",
	))
	checkReferences(t, "a playbook of what's allowed", r)
}

// A platform playbook may run on the master itself, in each of the ways
// that are errors in a project's playbook, and in nothing else does its
// validation differ.
func TestValidatePlatform(t *testing.T) {
	onMaster := lines(
		"- hosts: localhost",
		"  connection: local",
		"  vars:",
		"    ansible_connection: local",
		"  tasks:",
		"    - ansible.builtin.uri:",
		"        url: https://pve.lab.test:8006",
		`        headers: {Authorization: "{{ mylab_vars.PVE_TOKEN }}"}`,
		"    - ansible.builtin.ping:",
		"      delegate_to: 127.0.0.1",
		"    - local_action: ansible.builtin.ping",
		"    - local_action:",
		"        module: ansible.builtin.ping",
		"    - ansible.builtin.include_role:",
		"        name: a.b.c",
		"        apply: {delegate_to: localhost}",
		"  roles:",
		"    - {role: a.b.c, connection: local, delegate_to: '::1'}",
		`- hosts: [web, "::1"]`,
	)
	r := playbooks.ValidatePlatform(onMaster)
	if got := errorsOf(r); len(got) > 0 {
		t.Errorf("a platform playbook that runs on the master has the errors:\n%s", strings.Join(got, "\n"))
	}
	checkReferences(t, "a platform playbook", r, at(8, 38, `content[0].tasks[0]["ansible.builtin.uri"].headers.Authorization`, "PVE_TOKEN"))
	checkErrors(t, "the same content as a project's playbook", onMaster,
		at(1, 10, "content[0].hosts", targets("localhost")),
		at(2, 15, "content[0].connection", localConnection),
		at(4, 25, "content[0].vars.ansible_connection", localConnectionVar),
		at(10, 20, "content[0].tasks[1].delegate_to", delegates("127.0.0.1")),
		at(11, 7, "content[0].tasks[2].local_action", localAction),
		at(12, 7, "content[0].tasks[3].local_action", localAction),
		at(16, 30, "content[0].tasks[4][\"ansible.builtin.include_role\"].apply.delegate_to", delegates("localhost")),
		at(18, 33, "content[0].roles[0].connection", localConnection),
		at(18, 53, "content[0].roles[0].delegate_to", delegates("::1")),
		at(19, 16, "content[1].hosts[1]", targets("::1")),
	)

	// What a run can't do stays an error, in a local_action too.
	got := errorsOf(playbooks.ValidatePlatform(lines(
		"- hosts: localhost",
		"  vars_prompt: []",
		"  vars_files: [x.yml]",
		"  tasks:",
		"    - include_tasks: x.yml",
		"    - local_action: ansible.builtin.include_vars x.yml",
		"    - local_action:",
		"        module: import_tasks",
		"    - ansible.builtin.debug:",
		`        msg: "{{ mylab_vars[x] }}"`,
		"- name: No hosts",
		"- import_playbook: x.yml",
	)))
	want := []string{
		at(2, 3, "content[0].vars_prompt", varsPrompt),
		at(3, 3, "content[0].vars_files", varsFiles),
		at(5, 7, "content[0].tasks[0].include_tasks", includeTasks),
		at(6, 21, "content[0].tasks[1].local_action", includeVars),
		at(8, 17, "content[0].tasks[2].local_action.module", importTasks),
		at(10, 18, `content[0].tasks[3]["ansible.builtin.debug"].msg`, badKey),
		at(11, 3, "content[1]", noHosts),
		at(12, 3, "content[2].import_playbook", importPlaybook),
	}
	if !slices.Equal(got, want) {
		t.Errorf("the errors of a platform playbook are:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A playbook needs no servers when every play targets localhost alone, as
// Ansible reads its hosts.
func TestNeedsServers(t *testing.T) {
	for _, tc := range []struct {
		content string
		needs   bool
	}{
		{"- hosts: localhost\n", false},
		{"- hosts: ' localhost '\n- hosts: 127.0.0.1\n- hosts: '::1'\n", false},
		{"- hosts: [localhost, '', '::1']\n", false},
		{"- hosts: 'localhost, ::1,'\n- hosts: localhost:127.0.0.1\n", false},
		{"- hosts: !unsafe localhost\n", false},
		{"- hosts: all\n", true},
		{"- hosts: localhost\n- hosts: all\n", true},
		{"- hosts: all\n- hosts: localhost\n", true},
		{"- hosts: [localhost, web]\n", true},
		{"- hosts: localhost,web\n", true},
		{"- hosts: localhost:web\n", true},
		{"- hosts: web:!localhost\n", true},
		{"- hosts: localhost:&all\n", true},
		// Ansible knows localhost by this spelling only.
		{"- hosts: LOCALHOST\n", true},
		{"- hosts: '{{ target }}'\n", true},
		{"- hosts: 'localhost:{{ target }}'\n", true},
		// The tasks may well reach servers, as the inventory has them.
		{"- hosts: localhost\n  tasks:\n    - ansible.builtin.ping:\n      delegate_to: web\n", false},
		{"- hosts: all\n  connection: local\n", true},
		// A play's own hosts win over those that it merges, then the last
		// merge key, and the first mapping of a merge key's list.
		{"- &a {hosts: localhost}\n- <<: *a\n  name: Merged\n", false},
		{"- &a {hosts: localhost}\n- <<: *a\n  hosts: all\n", true},
		{"- hosts: localhost\n  vars: {a: &a {hosts: all}}\n- <<: *a\n  hosts: localhost\n", false},
		{"- hosts: localhost\n  vars: {a: &a {hosts: all}, b: &b {hosts: localhost}}\n- <<: [*b, *a]\n", false},
		{"- hosts: localhost\n  vars: {a: &a {hosts: all}, b: &b {hosts: localhost}}\n- <<: [*a, *b]\n", true},
		{"- &a {<<: &b {<<: *a}, hosts: localhost}\n- *b\n", false},
		{"- &self {<<: *self}\n", true},
		// None of these is a playbook.
		{"", true},
		{"[]", true},
		{"- localhost\n", true},
		{"- hosts: []\n", true},
		{"- hosts: ['']\n", true},
		{"- name: No hosts\n", true},
	} {
		if got := playbooks.ValidatePlatform(tc.content).NeedsServers; got != tc.needs {
			t.Errorf("NeedsServers of %q = %v, want %v", tc.content, got, tc.needs)
		}
	}
}

// The old dContainer playbook that forms a swarm is a real playbook, and
// it's valid.
func TestInitSwarmManagers(t *testing.T) {
	content, err := os.ReadFile("testdata/init-swarm-managers.yml")
	if err != nil {
		t.Fatal(err)
	}
	r := checkErrors(t, "init-swarm-managers.yml", string(content))
	checkReferences(t, "init-swarm-managers.yml", r)
	if err := r.Err(); err != nil {
		t.Errorf("the error of init-swarm-managers.yml is %v", err)
	}
}

// A playbook is one YAML document, a non-empty list of plays, each of
// which has hosts.
func TestStructure(t *testing.T) {
	for _, tc := range []struct {
		what, content string
		want          []string
	}{
		{"no content", "", []string{at(1, 1, "content", empty)}},
		{"only a comment", "# a comment\n", []string{at(1, 1, "content", empty)}},
		{"an empty document", "---\n", []string{at(2, 1, "content", empty)}},
		{"a mapping", "hosts: all\n", []string{at(1, 1, "content", notPlays)}},
		{"a string", "all\n", []string{at(1, 1, "content", notPlays)}},
		{"an empty list", "[]\n", []string{at(1, 1, "content", noPlays)}},
		// Only the first document is checked: the second is an error
		// already, and a third isn't read.
		{"a second document", lines(
			"- hosts: all",
			"---",
			"- hosts: localhost",
		), []string{at(2, 1, "content", secondDocument)}},
		{"a third document", lines(
			"- hosts: all",
			"---",
			"- hosts: all",
			"---",
			"- hosts: *undefined",
		), []string{at(2, 1, "content", secondDocument)}},
	} {
		checkErrors(t, tc.what, tc.content, tc.want...)
	}

	checkErrors(t, "plays and their keywords of the wrong kinds", lines(
		"- name: No hosts",
		"- hosts:",
		`- hosts: ""`,
		"- hosts: []",
		"- hosts: 42",
		"- hosts: {web: x}",
		`- hosts: [web, "", 42, [x], ~]`,
		"- hosts: !localhost",
		"- hosts: all",
		"  tasks: web",
		"  handlers: [web, [x]]",
		"  roles: web",
		"- hosts: all",
		"  tasks:",
		"    - block: web",
		"- web",
		`- hosts: "  "`,
		"- hosts: true",
	),
		at(1, 3, "content[0]", noHosts),
		at(2, 9, "content[1].hosts", hostsEmpty),
		at(3, 10, "content[2].hosts", hostsEmpty),
		at(4, 10, "content[3].hosts", hostsEmpty),
		at(5, 10, "content[4].hosts", hostsType),
		at(6, 10, "content[5].hosts", hostsType),
		at(7, 20, "content[6].hosts[2]", hostsType),
		at(7, 24, "content[6].hosts[3]", hostsType),
		at(7, 29, "content[6].hosts[4]", hostsEmpty),
		at(8, 10, "content[7].hosts", hostsEmpty),
		at(10, 10, "content[8].tasks", notTasks),
		at(11, 14, "content[8].handlers[0]", notTask),
		at(11, 19, "content[8].handlers[1]", notTask),
		at(12, 10, "content[8].roles", notRoles),
		at(15, 14, "content[9].tasks[0].block", notTasks),
		at(16, 3, "content[10]", notPlay),
		at(17, 10, "content[11].hosts", hostsEmpty),
		at(18, 10, "content[12].hosts", hostsType),
	)
}

// YAML that the parser refuses is an error at the parser's position, and
// so are the characters that YAML doesn't allow, and text that isn't UTF-8.
func TestSyntax(t *testing.T) {
	longAnchor := strings.Repeat("a", 2000)
	for _, tc := range []struct {
		what, content string
		want          string
	}{
		{"an unclosed quote", lines(
			"- hosts: all",
			"  tasks:",
			`    - name: "unclosed`,
		), at(4, 1, "content", "isn't valid YAML: found unexpected end of stream, while scanning a quoted scalar "+
			"that starts at line 3, column 13")},
		{"a tab as indentation", "- hosts: all\n\ttasks: []\n", at(2, 1, "content", "isn't valid YAML: found a "+
			"tab character that violates indentation, while scanning a plain scalar that starts at line 1, column 10")},
		{"an unknown anchor", "- hosts: all\n  x: *undefined\n", at(2, 6, "content",
			"isn't valid YAML: unknown anchor 'undefined' referenced")},
		{"an unknown anchor on the first line", "- hosts: *undefined\n", at(1, 10, "content",
			"isn't valid YAML: unknown anchor 'undefined' referenced")},
		// The parser's message quotes the anchor, which is cut.
		{"an unknown anchor with a long name", "- hosts: all\n  x: *" + longAnchor + "\n", at(2, 6, "content",
			"isn't valid YAML: unknown anchor '"+longAnchor[:512-len("unknown anchor '")-len("…")]+"…")},
		{"text that isn't UTF-8", "- hosts: all\n  name: caf\xe9\n", at(2, 12, "content", "isn't valid UTF-8")},
		{"a control character", "- hosts: all\x01\n", at(1, 13, "content",
			"has the character U+0001, which YAML doesn't allow")},
		{"the last control character", "- hosts: all\x1f\n", at(1, 13, "content",
			"has the character U+001F, which YAML doesn't allow")},
		{"a control character after a byte order mark", "\ufeff- hosts: all\x01\n", at(1, 13, "content",
			"has the character U+0001, which YAML doesn't allow")},
		{"a NUL", "- hosts: all\n  name: \"a\x00b\"\n", at(2, 11, "content",
			"has the character U+0000, which YAML doesn't allow")},
		{"a noncharacter", "- hosts: all\n  name: é\ufffe\n", at(2, 10, "content",
			"has the character U+FFFE, which YAML doesn't allow")},
		{"a noncharacter after a byte order mark", "\ufeff- hosts: all\n  name: \uffff\n", at(2, 9, "content",
			"has the character U+FFFF, which YAML doesn't allow")},
	} {
		r := checkErrors(t, tc.what, tc.content, tc.want)
		checkReferences(t, tc.what, r)
	}
	// The replacement character is a character like the others.
	checkErrors(t, "the replacement character", "- hosts: all\n  name: \ufffd\n")
}

// The references to variables are where they are, in any string, in each
// of the forms of DESIGN §10, and every other use of mylab_vars is an
// error, but in the strings that Ansible doesn't template.
func TestReferences(t *testing.T) {
	// The acceptance criteria of RES-05.
	r := checkErrors(t, "the references of RES-05", lines(
		"- hosts: all",
		"  tasks:",
		"    - ansible.builtin.debug:",
		`        msg: "{{ mylab_vars.A }} and {{ mylab_vars['B'] }}"`,
		"    - ansible.builtin.debug:",
		`        msg: "{{ mylab_vars[x] }}"`,
		"    - ansible.builtin.debug:",
		`        msg: "{{ mylab_vars | to_json }}"`,
	),
		at(6, 18, `content[0].tasks[1]["ansible.builtin.debug"].msg`, badKey),
		at(8, 18, `content[0].tasks[2]["ansible.builtin.debug"].msg`, unsupported),
	)
	checkReferences(t, "the references of RES-05", r,
		at(4, 18, `content[0].tasks[0]["ansible.builtin.debug"].msg`, "A"),
		at(4, 41, `content[0].tasks[0]["ansible.builtin.debug"].msg`, "B"),
	)
	if got := r.Variables(); !slices.Equal(got, []string{"A", "B"}) {
		t.Errorf("the variables of RES-05's references are %q", got)
	}

	// Every style of string, keys too, after an anchor, a tag and the
	// comments after them, after a block scalar's header too. An alias
	// isn't another reference, a string tagged !unsafe isn't scanned, and
	// mylab_vars in a longer identifier isn't a use.
	r = checkErrors(t, "references in every style", lines(
		"- hosts: all",
		"  vars:",
		`    double: '{{ mylab_vars["C"] }}'`,
		`    spaced: "{{ mylab_vars . D }}{{mylab_vars [ 'E' ] | default('') }}"`,
		`    "{{ mylab_vars.KEY }}": in a key`,
		"    folded: >-",
		"      {{ mylab_vars",
		"      .F }}",
		"    literal: |",
		"      {{ mylab_vars.G }}",
		"      {{ mylab_vars.G }}",
		`    anchored: &a !!str "{{ mylab_vars.H }}"`,
		"    aliased: *a",
		`    unsafe: !unsafe "{{ mylab_vars[x] }}"`,
		`    escaped: "{{ mylab_vars.I }}"`,
		`    reserved: "{{ mylab_vars.PATH }}"`,
		`    lower: "{{ mylab_vars.lower }}"`,
		`    loop: "{% for k in mylab_vars %}{{ k }}{% endfor %}"`,
		"    words: my_mylab_vars mylab_vars_x mylab_vars2 {{ mylab_vars.W }}",
		"    commented: &c # {{ mylab_vars[x] }}",
		"      # mylab_vars",
		`      "{{ mylab_vars.J }}"`,
		"    tagged: !!str # {{ mylab_vars[x] }}",
		`      "{{ mylab_vars.K }}"`,
		"    verbatim: !<tag:yaml.org,2002:str> # mylab_vars",
		`      "{{ mylab_vars.L }}"`,
		"    header: | # mylab_vars",
		"      {{ mylab_vars.M }}",
	),
		at(16, 19, "content[0].vars.reserved", reserved("PATH")),
		at(17, 16, "content[0].vars.lower", badAttribute),
		at(18, 24, "content[0].vars.loop", unsupported),
	)
	checkReferences(t, "references in every style", r,
		at(3, 17, "content[0].vars.double", "C"),
		at(4, 17, "content[0].vars.spaced", "D"),
		at(4, 36, "content[0].vars.spaced", "E"),
		at(5, 9, `content[0].vars["{{ mylab_vars.KEY }}"]`, "KEY"),
		at(7, 10, "content[0].vars.folded", "F"),
		at(10, 10, "content[0].vars.literal", "G"),
		at(11, 10, "content[0].vars.literal", "G"),
		at(12, 28, "content[0].vars.anchored", "H"),
		at(15, 18, "content[0].vars.escaped", "I"),
		at(19, 54, "content[0].vars.words", "W"),
		at(22, 11, "content[0].vars.commented", "J"),
		at(24, 11, "content[0].vars.tagged", "K"),
		at(26, 11, "content[0].vars.verbatim", "L"),
		at(28, 10, "content[0].vars.header", "M"),
	)
	want := []string{"C", "D", "E", "F", "G", "H", "I", "J", "K", "KEY", "L", "M", "W"}
	if got := r.Variables(); !slices.Equal(got, want) {
		t.Errorf("the variables of the references in every style are %q, want %q", got, want)
	}

	// A use whose text the value doesn't show, such as through an escape,
	// is where its string starts, which may be before the uses that the
	// text shows.
	r = checkErrors(t, "a use behind an escape", lines(
		"- hosts: all",
		`  vars: {a: "{{ mylab\x5fvars[x] }}", b: "{{ mylab_vars.B }}", c: "{{ mylab_vars.C }} {{ mylab\x5fvars.D }}"}`,
	), at(2, 13, "content[0].vars.a", badKey))
	checkReferences(t, "a use behind an escape", r,
		at(2, 46, "content[0].vars.b", "B"),
		at(2, 67, "content[0].vars.c", "D"),
		at(2, 71, "content[0].vars.c", "C"),
	)

	// A string's text starts on the line after its anchor, when nothing
	// follows the anchor on its line.
	r = checkErrors(t, "an anchored string as the playbook", "&x\nmylab_vars.A\n", at(1, 1, "content", notPlays))
	checkReferences(t, "an anchored string as the playbook", r, at(2, 1, "content", "A"))

	// A string's text may follow its anchor without white space: a colon
	// ends the anchor, and starts a plain string, in which a comma may
	// follow it.
	r = checkErrors(t, "a string right after its anchor", lines(
		"- hosts: all",
		"  vars:",
		"    x: &a:,mylab_vars.A",
	))
	checkReferences(t, "a string right after its anchor", r, at(3, 12, "content[0].vars.x", "A"))
}

func TestScanReferences(t *testing.T) {
	name128 := strings.Repeat("N", 128)
	for _, tc := range []struct {
		s    string
		want []playbooks.Use
	}{
		{"", nil},
		{"no variables", nil},
		{"mylab_vars.A", []playbooks.Use{{Offset: 0, Name: "A"}}},
		{"{{ mylab_vars.A }}", []playbooks.Use{{Offset: 3, Name: "A"}}},
		{`{{ mylab_vars['B'] }} {{ mylab_vars["C"]}}`, []playbooks.Use{{Offset: 3, Name: "B"}, {Offset: 25, Name: "C"}}},
		{"mylab_vars . A_1", []playbooks.Use{{Offset: 0, Name: "A_1"}}},
		{"mylab_vars\n[\t'_A'\r\f\v]", []playbooks.Use{{Offset: 0, Name: "_A"}}},
		{"mylab_vars.A.b mylab_vars['B']['c'] mylab_vars.C|lower mylab_vars.D-1",
			[]playbooks.Use{{Offset: 0, Name: "A"}, {Offset: 15, Name: "B"}, {Offset: 36, Name: "C"}, {Offset: 55, Name: "D"}}},
		{"mylab_vars." + name128, []playbooks.Use{{Offset: 0, Name: name128}}},
		{"mylab_vars['" + name128 + "']", []playbooks.Use{{Offset: 0, Name: name128}}},
		{"mylab_vars." + name128 + "N", []playbooks.Use{{Offset: 0, Problem: badAttribute}}},
		{"mylab_vars['" + name128 + "N']", []playbooks.Use{{Offset: 0, Problem: badKey}}},
		{"mylab_vars", []playbooks.Use{{Offset: 0, Problem: unsupported}}},
		{"{{ mylab_vars }}", []playbooks.Use{{Offset: 3, Problem: unsupported}}},
		{"mylab_vars | to_json", []playbooks.Use{{Offset: 0, Problem: unsupported}}},
		{"mylab_vars|length", []playbooks.Use{{Offset: 0, Problem: unsupported}}},
		{"mylab_vars()", []playbooks.Use{{Offset: 0, Problem: unsupported}}},
		{"mylab_vars is defined", []playbooks.Use{{Offset: 0, Problem: unsupported}}},
		{"'mylab_vars'", []playbooks.Use{{Offset: 1, Problem: unsupported}}},
		{"mylab_vars.a", []playbooks.Use{{Offset: 0, Problem: badAttribute}}},
		{"mylab_vars.1A", []playbooks.Use{{Offset: 0, Problem: badAttribute}}},
		{"mylab_vars.", []playbooks.Use{{Offset: 0, Problem: badAttribute}}},
		{"mylab_vars.é", []playbooks.Use{{Offset: 0, Problem: badAttribute}}},
		{"mylab_vars[x]", []playbooks.Use{{Offset: 0, Problem: badKey}}},
		{"mylab_vars[", []playbooks.Use{{Offset: 0, Problem: badKey}}},
		{"mylab_vars['A", []playbooks.Use{{Offset: 0, Problem: badKey}}},
		{"mylab_vars['A'", []playbooks.Use{{Offset: 0, Problem: badKey}}},
		{"mylab_vars['A'}", []playbooks.Use{{Offset: 0, Problem: badKey}}},
		{`mylab_vars['A"]`, []playbooks.Use{{Offset: 0, Problem: badKey}}},
		{`mylab_vars['A\'B']`, []playbooks.Use{{Offset: 0, Problem: badKey}}},
		{"mylab_vars['A B']", []playbooks.Use{{Offset: 0, Problem: badKey}}},
		{"mylab_vars[' A']", []playbooks.Use{{Offset: 0, Problem: badKey}}},
		{"mylab_vars['a']", []playbooks.Use{{Offset: 0, Problem: badKey}}},
		{"mylab_vars['']", []playbooks.Use{{Offset: 0, Problem: badKey}}},
		{"mylab_vars.PATH", []playbooks.Use{{Offset: 0, Problem: reserved("PATH")}}},
		{"mylab_vars['MYLAB_TOKEN']", []playbooks.Use{{Offset: 0, Problem: reserved("MYLAB_TOKEN")}}},
		{`mylab_vars["DOCKER_HOST"]`, []playbooks.Use{{Offset: 0, Problem: reserved("DOCKER_HOST")}}},
		// mylab_vars is a whole identifier, or it isn't a use.
		{"my_mylab_vars.A mylab_vars_A.B mylab_vars2 Mylab_vars.A xmylab_varsx zmylab_varsz mylab_varsmylab_vars", nil},
		{"é mylab_vars.A", []playbooks.Use{{Offset: 3, Name: "A"}}},
		{"mylab_vars.A mylab_vars", []playbooks.Use{{Offset: 0, Name: "A"}, {Offset: 13, Problem: unsupported}}},
	} {
		if got := playbooks.ScanReferences(tc.s); !slices.Equal(got, tc.want) {
			t.Errorf("ScanReferences(%q) = %+v, want %+v", tc.s, got, tc.want)
		}
	}
	for _, u := range playbooks.ScanReferences("mylab_vars.A mylab_vars[x]") {
		if u.Reference() != (u.Name != "") || u.Reference() == (u.Problem != "") {
			t.Errorf("%+v is a reference: %t", u, u.Reference())
		}
	}
	if playbooks.CodeUnsupportedReference != "unsupported_variable_reference" {
		t.Errorf("CodeUnsupportedReference is %q", playbooks.CodeUnsupportedReference)
	}
}

// Anchors, aliases and merge keys count as Ansible reads them, and each
// error is reported once, where its node is, however many times aliases
// reach it.
func TestAliases(t *testing.T) {
	checkErrors(t, "aliases and merge keys", lines(
		"- &base",
		"  hosts: localhost",
		"  connection: local",
		"  tasks: &tasks",
		"    - ansible.builtin.ping:",
		"      delegate_to: localhost",
		"- <<: *base",
		"  name: Merged, and overridden",
		"  hosts: all",
		"- name: Merged from a list, which gives the hosts",
		"  <<: [{hosts: web}, *base]",
		"- hosts: all",
		"  tasks: *tasks",
		"  vars:",
		"    conn: &local local",
		"    ansible_connection: *local",
		"  connection: *local",
		"  post_tasks:",
		"    - &defaults {delegate_to: '::1', name: Defaults}",
		"    - <<: *defaults",
		"      ansible.builtin.ping:",
		"    - <<: [{<<: *defaults}]",
		"      include_tasks: x.yml",
	),
		at(2, 10, "content[0].hosts", targets("localhost")),
		at(3, 15, "content[0].connection", localConnection),
		at(6, 20, "content[0].tasks[0].delegate_to", delegates("localhost")),
		at(16, 25, "content[3].vars.ansible_connection", localConnectionVar),
		at(17, 15, "content[3].connection", localConnection),
		at(19, 31, "content[3].post_tasks[0].delegate_to", delegates("::1")),
		at(23, 7, "content[3].post_tasks[2].include_tasks", includeTasks),
	)
	// Merge keys merge however they nest: a play has the hosts that its
	// merge keys reach, through a cycle too, as Ansible merges them.
	checkErrors(t, "merge keys in cycles", lines(
		"- &a",
		"  <<: &b",
		"    <<: *a",
		"    name: Merged in a cycle, which gives the hosts",
		"  hosts: all",
		"- *b",
		"- &c",
		"  <<: &d",
		"    <<: [*c]",
		"    name: Merged in a cycle without hosts",
		"- *d",
	),
		at(7, 3, "content[2]", noHosts),
		at(11, 3, "content[3]", noHosts),
	)
	// A play is checked once, however many times aliases reach it, and a
	// mapping that isn't a play otherwise is one where its alias is. Its
	// merge keys merge what they reach as a play's, wherever that is,
	// while a quoted << is a key like the others.
	checkErrors(t, "aliases of plays, and of mappings that become plays", lines(
		"- &p",
		"  name: No hosts",
		"- *p",
		"- hosts: all",
		"  vars:",
		"    q: &q {name: No hosts either}",
		"    defaults: &defaults {connection: local}",
		"    web: &web {hosts: web}",
		"- *q",
		"- <<: *defaults",
		"  hosts: web",
		`- "<<": *web`,
	),
		at(1, 3, "content[0]", noHosts),
		at(7, 38, "content[4].connection", localConnection),
		at(9, 3, "content[3]", noHosts),
		at(12, 3, "content[5]", noHosts),
	)
	// A mapping is checked as each thing that it is, or that merges it, the
	// first time it's that: a task's hosts are nothing, a play's are not.
	checkErrors(t, "mappings as tasks, then as plays", lines(
		"- hosts: all",
		"  vars:",
		"    d: &d {hosts: localhost}",
		"  tasks:",
		"    - &m {hosts: localhost}",
		"    - <<: *d",
		"- *m",
		"- <<: *d",
	),
		at(3, 19, "content[2].hosts", targets("localhost")),
		at(5, 18, "content[1].hosts", targets("localhost")),
	)
	// A merge's list merges the mappings that its aliases name as what
	// merges them, even where nothing else checks them as that.
	checkErrors(t, "aliases in a merge's list", lines(
		"- hosts: all",
		"  vars:",
		"    c: &c {connection: local}",
		"    d: &d {delegate_to: localhost}",
		"    h: &h {hosts: localhost}",
		"  tasks:",
		"    - <<: [*c, *d]",
		"      ansible.builtin.ping:",
		"- <<: [*h]",
	),
		at(3, 24, "content[0].tasks[0].connection", localConnection),
		at(4, 25, "content[0].tasks[0].delegate_to", delegates("localhost")),
		at(5, 19, "content[1].hosts", targets("localhost")),
	)
	// A merge's list has mappings, but not lists, which Ansible refuses to
	// merge: a list there gives a play no hosts, and isn't checked.
	checkErrors(t, "a list in a merge's list", lines(
		"- hosts: all",
		"  vars:",
		"    inner: &inner [{hosts: web, connection: local}]",
		"    x: {<<: *inner}",
		"- <<: [*inner]",
	), at(5, 3, "content[1]", noHosts))
}

// Tags don't hide a value from the checks: a tagged host, connection or
// delegation is what its value is.
func TestTags(t *testing.T) {
	checkErrors(t, "tagged values", lines(
		"- hosts: !unsafe localhost",
		"  connection: !!str local",
		"  tasks:",
		"    - ansible.builtin.ping:",
		"      delegate_to: !custom 127.0.0.1",
		"      vars:",
		"        ansible_connection: !unsafe local",
		`- hosts: [!unsafe web, !!str "::1"]`,
		"- hosts: !!int 42",
	),
		at(1, 10, "content[0].hosts", targets("localhost")),
		at(2, 15, "content[0].connection", localConnection),
		at(5, 20, "content[0].tasks[0].delegate_to", delegates("127.0.0.1")),
		at(7, 29, "content[0].tasks[0].vars.ansible_connection", localConnectionVar),
		at(8, 24, "content[1].hosts[1]", targets("::1")),
		at(9, 10, "content[2].hosts", hostsType),
	)
}

// Aliases can't make a validation long: cycles end, and each node is
// checked once however many times aliases reach it, as a task, through
// merged keywords and as a string. Without that, the playbook below would
// have 10^29 tasks, plays and strings.
func TestAmplification(t *testing.T) {
	const levels, width = 30, 10
	// aliases returns the aliases of the anchor, width times, in a flow
	// sequence.
	aliases := func(anchor string) string {
		return "[" + strings.TrimSuffix(strings.Repeat("*"+anchor+", ", width), ", ") + "]"
	}
	var b strings.Builder
	b.WriteString(lines(
		"- &play0",
		"  hosts: all",
		"  tasks:",
		"    - &t0",
		"      block:",
		"        - ansible.builtin.ping:",
		"          delegate_to: localhost",
	))
	for i := 1; i < levels; i++ {
		fmt.Fprintf(&b, "    - &t%d\n      block: %s\n", i, aliases(fmt.Sprintf("t%d", i-1)))
	}
	b.WriteString("    - &cycle\n      block: [*cycle]\n")
	b.WriteString("  vars:\n    s0: &s0 [\"{{ mylab_vars[x] }}\", \"{{ mylab_vars.A }}\"]\n")
	for i := 1; i < levels; i++ {
		fmt.Fprintf(&b, "    s%d: &s%d %s\n", i, i, aliases(fmt.Sprintf("s%d", i-1)))
	}
	for i := 1; i < levels; i++ {
		fmt.Fprintf(&b, "- &play%d\n  <<: %s\n", i, aliases(fmt.Sprintf("play%d", i-1)))
	}
	b.WriteString("- &self\n  <<: *self\n  hosts: &hosts [*hosts]\n")
	content := b.String()

	start := time.Now()
	r := playbooks.Validate(content)
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("the validation took %v", elapsed)
	}
	// The strings are on the line after the last task, and the self-merged
	// play's hosts on the last line.
	stringsLine, hostsLine := 2*levels+9, strings.Count(content, "\n")
	want := []string{
		at(7, 24, "content[0].tasks[0].block[0].delegate_to", delegates("localhost")),
		at(stringsLine, 18, "content[0].vars.s0[0]", badKey),
		at(hostsLine, 18, fmt.Sprintf("content[%d].hosts[0]", levels), hostsType),
	}
	if got := errorsOf(r); !slices.Equal(got, want) {
		t.Errorf("the errors of the amplified playbook are:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	checkReferences(t, "the amplified playbook", r, at(stringsLine, 41, "content[0].vars.s0[1]", "A"))
}

// Nor can a node that aliases reach many times make a validation long:
// each node is checked once as what it is, each scalar once for each
// check, and each list that merge keys merge once, however many aliases
// reach them. Without that, each playbook below, half a node and half the
// aliases of it, would take time as the square of its size: on a laptop, a
// tenth of a second would be twenty seconds, or minutes.
func TestAmplificationWide(t *testing.T) {
	// half is about half a playbook, in bytes.
	const half = playbooks.MaxContentBytes/2 - 512
	// list returns as many of the item as half fits, separated by commas.
	list := func(item string) string {
		return strings.TrimSuffix(strings.Repeat(item+",", half/len(item+",")), ",")
	}
	// each returns as many of the line as half fits.
	each := func(line string) string {
		return strings.Repeat(line, half/len(line))
	}
	var keys strings.Builder
	for i := 0; keys.Len() < half-16; i++ {
		fmt.Fprintf(&keys, "k%d,", i)
	}
	mapping := "{" + strings.TrimSuffix(keys.String(), ",") + "}"

	// Each validation may take 20 times as long as that of a playbook as
	// long without aliases: the machine, and the race detector, set both.
	reference := "- hosts: a\n  vars: {l: [" + list("{}") + "]}\n" + each("- {hosts: a, name: b}\n")
	start := time.Now()
	if r := playbooks.Validate(reference); !r.Valid() {
		t.Fatalf("the reference playbook has the errors %q", errorsOf(r))
	}
	bound := 20 * time.Since(start)
	for _, tc := range []struct{ name, content string }{
		{"hosts", "- hosts: &h [" + list("a") + "]\n" + each("- hosts: *h\n")},
		{"host pattern", `- hosts: &h "` + strings.Repeat("a:", half/2) + "a\"\n" + each("- hosts: *h\n")},
		{"tasks", "- hosts: a\n  vars: {x: &x {}}\n  tasks: &t [" + list("*x") + "]\n  handlers: [" +
			list("{block: *t}") + "]\n"},
		{"task", "- hosts: a\n  vars: {t: &t " + mapping + "}\n  tasks: [" + list("*t") + "]\n"},
		{"action", "- hosts: a\n  vars: {a: &a " + mapping + "}\n  tasks: [" + list("{action: *a}") + "]\n"},
		{"include_role", "- hosts: a\n  vars: {r: &r " + mapping + "}\n  tasks: [" + list("{include_role: *r}") + "]\n"},
		{"roles", "- hosts: a\n  roles: &r [" + list("x") + "]\n" + each("- {hosts: a, roles: *r}\n")},
		{"role", "- hosts: a\n  vars: {r: &r " + mapping + "}\n  roles: [" + list("*r") + "]\n"},
		{"action string", "- hosts: a\n  tasks: [{action: &a " + strings.Repeat("a", half) + "}, " +
			list("{action: *a}") + "]\n"},
		{"merged list", "- hosts: a\n  vars: {l: &l [" + list("{}") + "]}\n" + each("- {<<: *l, hosts: a}\n")},
		{"hosts through a merged list", "- hosts: a\n  vars: {l: &l [" + list("{}") + ",{hosts: a}]}\n" +
			each("- {<<: *l}\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			r := playbooks.Validate(tc.content)
			if elapsed := time.Since(start); elapsed > bound {
				t.Errorf("the validation of %d bytes took %v, over %v", len(tc.content), elapsed, bound)
			}
			if got := errorsOf(r); len(got) > 0 {
				t.Errorf("the playbook of %d bytes has %d errors, the first %s", len(tc.content), len(got), got[0])
			}
		})
	}
}

func TestLimits(t *testing.T) {
	if playbooks.MaxContentBytes != 1<<20 || playbooks.MaxProblems != 1000 {
		t.Errorf("the limits are %d bytes a playbook and %d problems, want 1 MiB and 1000",
			playbooks.MaxContentBytes, playbooks.MaxProblems)
	}

	// A playbook of 1 MiB is valid, and one of a byte more isn't.
	play := "- hosts: all\n#"
	largest := play + strings.Repeat("x", playbooks.MaxContentBytes-len(play))
	checkErrors(t, "a playbook of 1 MiB", largest)
	checkErrors(t, "a playbook of 1 MiB and a byte", largest+"x",
		at(1, 1, "content", "is longer than 1048576 bytes"))
	// Nothing else is checked in a playbook that's too long.
	local := "- hosts: localhost\n#"
	checkErrors(t, "a playbook of 1 MiB and a byte that targets localhost",
		local+strings.Repeat("x", playbooks.MaxContentBytes+1-len(local)),
		at(1, 1, "content", "is longer than 1048576 bytes"))

	// The first 1000 errors are reported, sorted by their positions,
	// however many there are, and the references are all reported.
	var b strings.Builder
	for range 1500 {
		b.WriteString("- hosts: localhost\n  vars: {a: '{{ mylab_vars.A }}'}\n")
	}
	r := playbooks.Validate(b.String())
	if len(r.Errors) != playbooks.MaxProblems || len(r.References) != 1500 {
		t.Fatalf("the validation of 1500 plays found %d errors and %d references, want %d and 1500",
			len(r.Errors), len(r.References), playbooks.MaxProblems)
	}
	for i, e := range r.Errors {
		if want := at(2*i+1, 10, fmt.Sprintf("content[%d].hosts", i), targets("localhost")); at(e.Line, e.Column,
			e.Location, e.Message) != want {
			t.Fatalf("error %d is %+v, want %s", i, e, want)
		}
	}
	if err := r.Err(); err == nil {
		t.Error("the playbook of 1500 plays has no error")
	} else if e, ok := errors.AsType[*apperr.Error](err); !ok || len(e.Details) != playbooks.MaxProblems {
		t.Errorf("the error of the playbook of 1500 plays is %v", err)
	}
	// The errors on a line are sorted by their columns, whichever check
	// found them.
	checkErrors(t, "errors on one line", `- {hosts: localhost, vars: {a: "{{ mylab_vars }}"}}`+"\n",
		at(1, 11, "content[0].hosts", targets("localhost")),
		at(1, 36, "content[0].vars.a", unsupported),
	)

	// A key is cut after 128 bytes, between two characters, and a location
	// after 1 KiB, however deep the node is.
	key := strings.Repeat("k", 100) + strings.Repeat("é", 50)
	cutKey := strings.Repeat("k", 100) + strings.Repeat("é", 12) + "…"
	deep := strings.Repeat("[", 600) + `"{{ mylab_vars[x] }}"` + strings.Repeat("]", 600)
	r = checkErrors(t, "a long key and a deep node", lines(
		"- hosts: all",
		"  vars:",
		"    "+key+":",
		"      ansible_connection: local",
		"    deep: "+deep,
	),
		at(4, 27, `content[0].vars["`+cutKey+`"].ansible_connection`, localConnectionVar),
		at(5, 615, "content[0].vars.deep"+strings.Repeat("[0]", 333)+"[0…", badKey),
	)
	if location := r.Errors[1].Location; len(location) != 1024 {
		t.Errorf("the location of the deep node is %d bytes long, want 1024", len(location))
	}
}

// A location names a key that's an identifier as one, and quotes the
// others: a key that starts with a digit, one too long to show whole, and
// a list or a mapping, which shows as [?].
func TestLocations(t *testing.T) {
	long := strings.Repeat("k", 200)
	checkErrors(t, "keys of every kind", lines(
		"- hosts: all",
		"  vars:",
		"    _key_1:",
		"      ansible_connection: local",
		"    1st:",
		"      ansible_connection: local",
		"    "+long+":",
		"      ansible_connection: local",
		"    ? [a, b]",
		"    : {ansible_connection: local}",
	),
		at(4, 27, "content[0].vars._key_1.ansible_connection", localConnectionVar),
		at(6, 27, `content[0].vars["1st"].ansible_connection`, localConnectionVar),
		at(8, 27, `content[0].vars["`+long[:125]+`…"].ansible_connection`, localConnectionVar),
		at(10, 28, "content[0].vars[?].ansible_connection", localConnectionVar),
	)
}

// Result.Err is nil for a valid playbook, and otherwise ErrInvalid, whose
// details are the errors, with their positions.
func TestErr(t *testing.T) {
	if err := playbooks.Validate("- hosts: all\n").Err(); err != nil {
		t.Errorf("the error of a valid playbook is %v", err)
	}
	err := playbooks.Validate("- hosts: localhost\n  connection: local\n").Err()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Kind != apperr.Validation || e.Code != "playbook_invalid" || e.Message != "the playbook is invalid" {
		t.Fatalf("the error of an invalid playbook is %v", err)
	}
	want := []apperr.Detail{
		{Location: "content[0].hosts", Message: targets("localhost"), Line: 1, Column: 10},
		{Location: "content[0].connection", Message: localConnection, Line: 2, Column: 15},
	}
	if !slices.Equal(e.Details, want) {
		t.Errorf("the details of the error are %+v, want %+v", e.Details, want)
	}
	if len(playbooks.ErrInvalid.Details) != 0 {
		t.Errorf("ErrInvalid has the details %+v", playbooks.ErrInvalid.Details)
	}
}

// The line breaks that the positions count.
var lineBreaks = []string{"\n", "\r\n", "\r", "\u0085", "\u2028", "\u2029"}

// positionsTemplate is a playbook with nodes of every kind, in every style,
// after characters of every length, whose lines the test joins with each
// of the line breaks.
var positionsTemplate = []string{
	"# A comment with é, 世 and 😀",
	"- name: é 世 😀",
	"  hosts: [web, 'db', \"é\t😀\", {a: b}]",
	"  vars:",
	"    plain: a plain string",
	"    'quoted key': \"é\t世\ufeff😀 {{ mylab_vars.A }}\"",
	"    anchored: &anchor !!str \"{{ mylab_vars['B'] }}\"",
	"    aliased: *anchor",
	"    tagged: !unsafe '{{ mylab_vars[x] }}'",
	"    literal: |",
	"      {{ mylab_vars.C }}",
	"    folded: >-",
	"      😀 {{",
	"      mylab_vars[\"D\"] }}",
	"    flow: {é: [1, 2, {世: 😀}], \"mylab_vars\": x}",
	"    empty:",
	"    seq:",
	"    - a",
	"    -   - b",
	"        - c",
	"  tasks:",
	"    - ansible.builtin.debug: {msg: \"{{ mylab_vars | to_json }}\"}",
	"      delegate_to: localhost",
}

// The positions of the nodes, which the parser gives, and of the errors and
// the references, which Validate gives, are where their text is, with every
// line break, and after a byte order mark, which isn't a column. Positions
// and offsets map each to the other, in any order.
func TestPositions(t *testing.T) {
	for _, lineBreak := range lineBreaks {
		for _, bom := range []string{"", "\ufeff"} {
			text := bom + strings.Join(positionsTemplate, lineBreak) + lineBreak
			what := fmt.Sprintf("the playbook with the line break %q and the byte order mark %q", lineBreak, bom)
			var root yaml.Node
			if err := yaml.Load([]byte(text), &root); err != nil {
				t.Fatalf("%s: %v", what, err)
			}

			// Each node starts where its text does.
			var nodes []*yaml.Node
			var walk func(n *yaml.Node)
			walk = func(n *yaml.Node) {
				if n.Kind != yaml.DocumentNode {
					nodes = append(nodes, n)
				}
				for _, c := range n.Content {
					walk(c)
				}
			}
			walk(&root)
			positions := make([][2]int, len(nodes))
			for i, n := range nodes {
				positions[i] = [2]int{n.Line, n.Column}
			}
			offsets := playbooks.Offsets(text, positions)
			for i, n := range nodes {
				if start := nodeStart(n); !strings.HasPrefix(text[offsets[i]:], start) {
					t.Errorf("%s: the node %q at %d:%d is at the offset %d, before %q, want %q", what, n.Value,
						n.Line, n.Column, offsets[i], cut(text[offsets[i]:], 12), start)
				}
			}
			if got := playbooks.Positions(text, offsets); !slices.Equal(got, positions) {
				t.Errorf("%s: the positions of the nodes' offsets are %v, want %v", what, got, positions)
			}
			// In another order, which moves the cursors back.
			reversed := slices.Clone(positions)
			slices.Reverse(reversed)
			backwards := playbooks.Offsets(text, reversed)
			slices.Reverse(backwards)
			if !slices.Equal(backwards, offsets) {
				t.Errorf("%s: the offsets of the nodes, backwards, are %v, want %v", what, backwards, offsets)
			}

			// Each character's offset has a position, which is its offset's,
			// but the byte order mark's, and the line feed's of a CRLF.
			var characters []int
			for i := range text {
				if i >= len(bom) && (i == 0 || text[i-1:i+1] != "\r\n") {
					characters = append(characters, i)
				}
			}
			for _, order := range []string{"forwards", "backwards"} {
				query := slices.Clone(characters)
				if order == "backwards" {
					slices.Reverse(query)
				}
				positions := playbooks.Positions(text, query)
				if got := playbooks.Offsets(text, positions); !slices.Equal(got, query) {
					t.Errorf("%s: the offsets of the positions of the characters, %s, aren't theirs", what, order)
				}
			}

			// The errors and the references are where their text is: the
			// node, or mylab_vars in it. The lines and the columns don't
			// depend on the line break, nor on the byte order mark.
			r := checkErrors(t, what, text,
				at(3, 29, "content[0].hosts[3]", hostsType),
				at(15, 32, "content[0].vars.flow.mylab_vars", unsupported),
				at(22, 40, `content[0].tasks[0]["ansible.builtin.debug"].msg`, unsupported),
				at(23, 20, "content[0].tasks[0].delegate_to", delegates("localhost")),
			)
			checkReferences(t, what, r,
				at(6, 29, `content[0].vars["quoted key"]`, "A"),
				at(7, 33, "content[0].vars.anchored", "B"),
				at(11, 10, "content[0].vars.literal", "C"),
				at(14, 7, "content[0].vars.folded", "D"),
			)
			for i, start := range []string{"{", "mylab_vars", "mylab_vars", "localhost"}[:min(4, len(r.Errors))] {
				e := r.Errors[i]
				offset := playbooks.Offsets(text, [][2]int{{e.Line, e.Column}})[0]
				if !strings.HasPrefix(text[offset:], start) {
					t.Errorf("%s: the error %+v is before %q, want %q", what, e, cut(text[offset:], 12), start)
				}
			}
			for _, ref := range r.References {
				offset := playbooks.Offsets(text, [][2]int{{ref.Line, ref.Column}})[0]
				if !strings.HasPrefix(text[offset:], "mylab_vars") {
					t.Errorf("%s: the reference %+v is before %q", what, ref, cut(text[offset:], 12))
				}
			}
		}
	}

	// A column past the end of its line is the line's end, the last line's
	// too, and a line past the last is the end of the text. An offset in
	// the byte order mark is the first character's.
	positions := [][2]int{{1, 5}, {2, 2}, {2, 9}, {3, 1}}
	if got, want := playbooks.Offsets("ab\ncd", positions), []int{2, 4, 5, 5}; !slices.Equal(got, want) {
		t.Errorf("the offsets of %v in %q are %v, want %v", positions, "ab\ncd", got, want)
	}
	if got, want := playbooks.Positions("\ufeffab", []int{0, 4}), [][2]int{{1, 1}, {1, 2}}; !slices.Equal(got, want) {
		t.Errorf("the positions of the offsets 0 and 4 after a byte order mark are %v, want %v", got, want)
	}
}

// nodeStart returns the text with which a node starts: its anchor, its tag,
// or its content's first character.
func nodeStart(n *yaml.Node) string {
	switch {
	case n.Kind == yaml.AliasNode:
		return "*" + n.Value
	case n.Anchor != "":
		return "&" + n.Anchor
	case n.Tag != "" && n.Style&yaml.TaggedStyle != 0:
		return "!"
	case n.Kind == yaml.MappingNode && n.Style&yaml.FlowStyle != 0:
		return "{"
	case n.Kind == yaml.SequenceNode && n.Style&yaml.FlowStyle != 0:
		return "["
	case n.Kind == yaml.SequenceNode:
		return "-"
	case n.Kind == yaml.MappingNode:
		return nodeStart(n.Content[0])
	case n.Style&yaml.DoubleQuotedStyle != 0:
		return `"`
	case n.Style&yaml.SingleQuotedStyle != 0:
		return "'"
	case n.Style&yaml.LiteralStyle != 0:
		return "|"
	case n.Style&yaml.FoldedStyle != 0:
		return ">"
	case n.Value == "":
		return ""
	}
	r, _ := utf8.DecodeRuneInString(n.Value)
	return string(r)
}

// cut returns the first n bytes of s at most.
func cut(s string, n int) string {
	return s[:min(n, len(s))]
}
