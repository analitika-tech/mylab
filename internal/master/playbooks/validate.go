package playbooks

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"

	"github.com/analitika-tech/mylab/internal/master/apperr"
)

// The limits of validations.
const (
	// MaxContentBytes is the size of the largest playbook, in bytes.
	MaxContentBytes = 1 << 20
	// MaxProblems is the number of errors, and of warnings, that a
	// validation reports at most: the first that it finds.
	MaxProblems = 1000
)

// The limits of the texts of problems, in bytes, which quote what a
// playbook holds: the keys in locations, and the anchors in the YAML
// parser's messages. A text that's longer is cut, and ends with "…".
const (
	maxKeyBytes      = 128
	maxLocationBytes = 1024
	maxMessageBytes  = 512
)

// rootLocation is the location of the playbook itself.
const rootLocation = "content"

// ErrInvalid is a playbook in which Validate finds errors. Result.Err
// returns it with the errors as its details.
var ErrInvalid = apperr.New(apperr.Validation, "playbook_invalid", "the playbook is invalid")

// Problem is an error or a warning about a playbook, at its position.
type Problem struct {
	// Location is where the problem is: content, the playbook, then the
	// indices of the lists and the keys of the mappings down to it, such
	// as content[0].tasks[2].delegate_to. A key that isn't an identifier
	// is quoted, such as content[0].tasks[1]["ansible.builtin.include_tasks"].
	Location string
	Message  string
	// Line and Column are where the problem is, counting from 1. Columns
	// count characters, a tab as one.
	Line, Column int
}

// Reference is a reference to a variable in a playbook: mylab_vars.NAME,
// mylab_vars['NAME'] or mylab_vars["NAME"].
type Reference struct {
	// Name is the variable's name.
	Name string
	// Line and Column are where mylab_vars is, as in Problem.
	Line, Column int
	// path is where the reference is.
	path *path
}

// Location returns where the reference is, as Problem.Location says.
func (r Reference) Location() string {
	return r.path.String()
}

// Result is what Validate found in a playbook.
type Result struct {
	// Errors are the first MaxProblems errors that Validate found, sorted
	// by their positions.
	Errors []Problem
	// References are the references to variables, sorted by their
	// positions, each where it is. A playbook that isn't YAML has none.
	References []Reference
	// NeedsServers is false when every play targets localhost alone, the
	// master itself, so that a run needs no server: only a platform
	// playbook can be valid then. It's true for a playbook without plays.
	NeedsServers bool
}

// Valid reports whether the playbook has no errors.
func (r Result) Valid() bool {
	return len(r.Errors) == 0
}

// Variables returns the names of the variables that the playbook
// references, sorted, each once.
func (r Result) Variables() []string {
	names := make([]string, len(r.References))
	for i, ref := range r.References {
		names[i] = ref.Name
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// Err returns nil when the playbook is valid, and otherwise ErrInvalid,
// whose details are the errors.
func (r Result) Err() error {
	if r.Valid() {
		return nil
	}
	details := make([]apperr.Detail, len(r.Errors))
	for i, e := range r.Errors {
		details[i] = apperr.Detail{Location: e.Location, Message: e.Message, Line: e.Line, Column: e.Column}
	}
	return ErrInvalid.WithDetails(details...)
}

// The messages of the errors about the structure of a playbook.
const (
	messageEmpty          = "is empty: a playbook is a list of plays"
	messageNotPlays       = "must be a list of plays"
	messageNoPlays        = "has no plays: a playbook is a list of plays"
	messageSecondDocument = "starts a second YAML document: a playbook is one document, a list of plays"
	messageNotPlay        = "must be a play: a mapping of keywords, such as hosts and tasks"
	messageNoHosts        = "has no hosts: every play needs the hosts, or the groups of the project's servers, " +
		"that it targets"
	messageHostsEmpty = "is empty: name the hosts, or the groups of the project's servers, that the play targets"
	messageHostsType  = "must be a host pattern, or a list of them: the names of the project's servers or of " +
		"their groups"
	messageNotTasks = "must be a list of tasks"
	messageNotTask  = "must be a task: a mapping of a module and its keywords, or a block"
	messageNotRoles = "must be a list of roles"
)

// The messages of the errors about what playbooks can't do (DESIGN §6.7).
// The first three are about what runs on the master itself, which platform
// playbooks may do.
const (
	messageConnection    = "uses the local connection, which runs tasks on the master itself: plays run only on the project's servers"
	messageConnectionVar = "sets the local connection, which runs tasks on the master itself: plays run only on the project's servers"
	messageLocalAction   = "runs the action on the master itself: tasks run only on the project's servers"
	messageVarsPrompt    = "prompts for variables, which runs can't answer, since they have no terminal: use the " +
		"project's variables"
	messageVarsFiles = "loads variables from files, which runs don't have: a playbook is a single file, so inline " +
		"the variables, or use the project's variables"
)

// forbiddenModules are the messages of the errors about the modules that
// read other files of the playbook's, which runs don't have: a run's
// workspace holds the playbook alone.
var forbiddenModules = map[string]string{
	"import_playbook": "imports another playbook, which runs don't have: a playbook is a single file, so inline " +
		"the plays",
	"include": "includes another file, which runs don't have: a playbook is a single file, so inline the content",
	"include_tasks": "includes tasks from another file, which runs don't have: a playbook is a single file, so " +
		"inline the tasks",
	"import_tasks": "imports tasks from another file, which runs don't have: a playbook is a single file, so " +
		"inline the tasks",
	"include_vars": "loads variables from a file, which runs don't have: a playbook is a single file, so inline " +
		"the variables, or use the project's variables",
}

// maxModuleBytes is longer than the full name of any of forbiddenModules,
// in bytes.
const maxModuleBytes = 64

// forbiddenModule returns the message of the error about the module with
// the name, or "" when runs may use it.
func forbiddenModule(name string) string {
	if len(name) > maxModuleBytes {
		return ""
	}
	return forbiddenModules[module(name)]
}

// module returns the short name of the module with the name, without the
// ansible.builtin. or ansible.legacy. of its full name.
func module(name string) string {
	if short, ok := strings.CutPrefix(name, "ansible.builtin."); ok {
		return short
	}
	if short, ok := strings.CutPrefix(name, "ansible.legacy."); ok {
		return short
	}
	return name
}

// Validate validates the content of a project's playbook, or of a built-in
// one, statically, as it's saved and before each run (DESIGN §6.7, §10), and
// returns the errors that it finds, with their positions, and the references
// to variables. It reads nothing else: whether the variables exist is the
// caller's question.
//
// The content is a playbook of at most MaxContentBytes: one YAML document,
// a list of plays, each of which has hosts. No play may target the master,
// localhost, 127.0.0.1 or ::1, nor may anything run there: no local
// connection, whether as a keyword or as ansible_connection, nor a
// delegation to the master, nor local_action. Runs have no terminal, and
// no file besides the playbook, so vars_prompt, vars_files and the modules
// that read other files are errors too. Anchors, aliases and merge keys
// count as Ansible reads them, and tags don't hide a value.
//
// Every string of the playbook, the keys of mappings included, is scanned
// for the uses of mylab_vars (ScanReferences): a use that isn't a
// reference is an error. Strings tagged otherwise, such as !unsafe ones,
// which Ansible doesn't template, aren't scanned.
func Validate(content string) Result {
	return validate(content, false)
}

// ValidatePlatform validates the content of a platform playbook as Validate
// does, except that its plays and tasks may run on the master itself
// (DESIGN §6.7): as hosts, with the local connection, as a delegation and
// with local_action. The rest stays an error, in a local_action too.
func ValidatePlatform(content string) Result {
	return validate(content, true)
}

// validate validates the content of a playbook, for Validate, or for
// ValidatePlatform when onMaster is set.
func validate(content string, onMaster bool) Result {
	v := &validator{
		onMaster:    onMaster,
		src:         newSource(content),
		reported:    map[errorID]bool{},
		entered:     map[visit]bool{},
		expanded:    map[visit]bool{},
		mergers:     map[*yaml.Node][]*yaml.Node{},
		hosted:      map[*yaml.Node]bool{},
		matched:     map[visit]string{},
		patterns:    map[*yaml.Node]patternFinding{},
		effective:   map[*yaml.Node]*yaml.Node{},
		masterHosts: map[*yaml.Node]bool{},
	}
	v.validate()
	byPosition := func(aLine, aColumn, bLine, bColumn int) int {
		return cmp.Or(cmp.Compare(aLine, bLine), cmp.Compare(aColumn, bColumn))
	}
	slices.SortStableFunc(v.errors, func(a, b Problem) int {
		return byPosition(a.Line, a.Column, b.Line, b.Column)
	})
	slices.SortStableFunc(v.refs, func(a, b Reference) int {
		return byPosition(a.Line, a.Column, b.Line, b.Column)
	})
	return Result{Errors: v.errors, References: v.refs, NeedsServers: !v.masterOnly}
}

// validator validates a playbook.
type validator struct {
	// onMaster allows what runs on the master itself.
	onMaster bool
	// masterOnly is whether every play targets the master alone.
	masterOnly bool

	src    *source
	errors []Problem
	refs   []Reference
	// reported are the errors reported so far, by their positions and
	// their messages: an error that the walks reach more than once, such
	// as through aliases, is reported once.
	reported map[errorID]bool
	// pending is the last string that the generic walk reached that uses
	// mylab_vars: the start of the node after it ends the text in which
	// the uses are looked for.
	pending *pendingString
	// entered are the nodes that the structural walk entered, as what,
	// and expanded the mappings, and the lists of them, that it checked
	// through merge keys, as what: each once.
	entered, expanded map[visit]bool
	// mergers are, for each mapping or list of mappings that merge keys
	// merge, the mappings and the lists that merge it, and hosted are the
	// mappings and the lists that have hosts: themselves, or through merge
	// keys.
	mergers map[*yaml.Node][]*yaml.Node
	hosted  map[*yaml.Node]bool
	// matched are what the checks of scalars found, by the scalar and
	// the check, and patterns what the host patterns are: aliases may
	// reach a scalar any number of times, and each costs as much as the
	// scalar is long, so each is checked once.
	matched  map[visit]string
	patterns map[*yaml.Node]patternFinding
	// effective are the hosts of the plays, and of what their merge keys
	// merge, as Ansible reads them, and masterHosts whether the hosts are
	// the master alone: each is found once too.
	effective   map[*yaml.Node]*yaml.Node
	masterHosts map[*yaml.Node]bool
}

// patternFinding is what a host pattern is.
type patternFinding struct {
	// blank is a pattern of white space, or of nothing.
	blank bool
	// local is the local name that the pattern targets, or "".
	local string
	// onlyLocal is whether it targets the master alone.
	onlyLocal bool
}

// errorID is an error's position and message.
type errorID struct {
	line, column int
	message      string
}

// visit is a node as what the structural walk reaches it.
type visit struct {
	node *yaml.Node
	as   role
}

// role is what a node is to the structural walk, or which check a scalar
// gets.
type role uint8

// The roles of nodes.
const (
	asPlay role = iota + 1
	asTasks
	asTask
	asRoles
	asRole
	asAction
	asArguments
	asHosts
	// The checks of scalars: a connection, a delegation, an action as a
	// string, and a module's name.
	asConnection
	asDelegation
	asActionString
	asModule
)

// pendingString is a string that uses mylab_vars.
type pendingString struct {
	node *yaml.Node
	path *path
	uses []Use
	// start is the offset of the node's start.
	start int
}

// validate validates the playbook.
func (v *validator) validate() {
	text := v.src.text
	if len(text) > MaxContentBytes {
		v.addError(nil, "is longer than "+strconv.Itoa(MaxContentBytes)+" bytes", 1, 1)
		return
	}
	if offset, problem := prescan(text); problem != "" {
		line, column := v.src.position(offset)
		v.addError(nil, problem, line, column)
		return
	}
	docs, err := load(text)
	if err != nil {
		v.syntaxError(err)
		return
	}
	if len(docs) == 0 || len(docs[0].Content) == 0 {
		v.addError(nil, messageEmpty, 1, 1)
		return
	}
	if len(docs) > 1 {
		v.addError(nil, messageSecondDocument, docs[1].Line, docs[1].Column)
	}
	root := docs[0].Content[0]
	v.walk(root, nil)
	if v.pending != nil {
		v.flush(len(text))
	}
	v.mergeHosts()
	v.plays(root)
}

// prescan returns the offset of the first character of text that YAML
// doesn't allow, and the problem with it, or "" when there's none: the
// YAML parser reports those without a position.
func prescan(text string) (int, string) {
	for i, r := range text {
		switch {
		case r == utf8.RuneError:
			if _, n := utf8.DecodeRuneInString(text[i:]); n == 1 {
				return i, "isn't valid UTF-8"
			}
		case r < 0x20 && r != '\t' && r != '\n' && r != '\r', r == 0xFFFE, r == 0xFFFF:
			return i, fmt.Sprintf("has the character U+%04X, which YAML doesn't allow", r)
		}
	}
	return 0, ""
}

// load parses text, a YAML stream, and returns its first two documents at
// most: a second is an error already.
func load(text string) ([]*yaml.Node, error) {
	l, err := yaml.NewLoader(strings.NewReader(text))
	if err != nil {
		return nil, err
	}
	var docs []*yaml.Node
	for len(docs) < 2 {
		var doc yaml.Node
		err := l.Load(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		docs = append(docs, &doc)
	}
	return docs, nil
}

// syntaxError reports the error of the YAML parser, at its position.
func (v *validator) syntaxError(err error) {
	line, column := 1, 1
	message := "isn't valid YAML"
	if le, ok := errors.AsType[*yaml.LoadError](err); ok {
		if le.Mark.Line > 0 {
			line, column = le.Mark.Line, max(le.Mark.Column, 1)
		}
		problem := le.Message
		if le.ContextMsg != "" {
			problem += ", " + le.ContextMsg
			if le.ContextMark.Line > 0 {
				problem += fmt.Sprintf(" that starts at line %d, column %d", le.ContextMark.Line, le.ContextMark.Column)
			}
		}
		if problem != "" {
			message += ": " + capText(problem, maxMessageBytes)
		}
	}
	v.addError(nil, message, line, column)
}

// addError reports an error at the path, unless it was reported already,
// or MaxProblems were.
func (v *validator) addError(p *path, message string, line, column int) {
	key := errorID{line, column, message}
	if len(v.errors) == MaxProblems || v.reported[key] {
		return
	}
	v.reported[key] = true
	v.errors = append(v.errors, Problem{Location: p.String(), Message: message, Line: line, Column: column})
}

// walk walks the generic walk from n, at the path: it visits each node
// once, in the order of the text, without following aliases. It scans each
// string for the uses of mylab_vars, and checks each mapping for
// ansible_connection: local, which may be set wherever variables are. It
// marks the mappings that have hosts, and notes what merge keys merge, for
// mergeHosts.
func (v *validator) walk(n *yaml.Node, p *path) {
	if v.pending != nil {
		v.flush(v.src.offset(n.Line, n.Column))
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if n.ShortTag() != "!!str" {
			return
		}
		if uses := ScanReferences(n.Value); len(uses) > 0 {
			v.pending = &pendingString{node: n, path: p, uses: uses, start: v.src.offset(n.Line, n.Column)}
		}
	case yaml.SequenceNode:
		for i, item := range n.Content {
			v.walk(item, p.item(i))
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, val := n.Content[i], n.Content[i+1]
			kp := p.field(k)
			v.walk(k, kp)
			v.walk(val, kp)
			if isMerge(k) {
				v.merge(n, val)
				continue
			}
			switch name, _ := keyName(k); name {
			case "hosts":
				v.hosted[n] = true
			case "ansible_connection":
				v.connection(kp, val, messageConnectionVar)
			}
		}
	}
}

// flush reports the uses of mylab_vars of the pending string, whose text
// ends at the offset end, unless that's not after its start: then the
// text runs to the end of the playbook's.
//
// The parser gives a string's value, and where its node starts, but not
// where in the text each part of the value is: escapes and folding change
// them. A use is where the text has the use's mylab_vars, by their order,
// after the node's properties, or where the node starts when the text
// doesn't have as many.
func (v *validator) flush(end int) {
	ps := v.pending
	v.pending = nil
	if end <= ps.start {
		end = len(v.src.text)
	}
	block := ps.node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0
	offsets := occurrences(v.src.text, v.src.contentStart(ps.start, block), end, len(ps.uses))
	for i, u := range ps.uses {
		line, column := ps.node.Line, ps.node.Column
		if i < len(offsets) {
			line, column = v.src.position(offsets[i])
		}
		if u.Reference() {
			v.refs = append(v.refs, Reference{Name: u.Name, Line: line, Column: column, path: ps.path})
		} else {
			v.addError(ps.path, u.Problem, line, column)
		}
	}
}

// occurrences returns the offsets of the first n uses of mylab_vars in the
// text between the offsets from and to.
func occurrences(text string, from, to, n int) []int {
	var found []int
	for i := from; len(found) < n && i < to; {
		j := strings.Index(text[i:to], Identifier)
		if j < 0 {
			break
		}
		start := i + j
		end := start + len(Identifier)
		i = end
		if start > 0 && identifierByte(text[start-1]) || end < len(text) && identifierByte(text[end]) {
			continue
		}
		found = append(found, start)
	}
	return found
}

// plays walks the structural walk from root, the document's root: a list
// of plays.
func (v *validator) plays(root *yaml.Node) {
	r := resolve(root)
	switch {
	case isNull(r):
		v.addError(nil, messageEmpty, root.Line, root.Column)
	case r.Kind != yaml.SequenceNode:
		v.addError(nil, messageNotPlays, root.Line, root.Column)
	case len(r.Content) == 0:
		v.addError(nil, messageNoPlays, root.Line, root.Column)
	default:
		v.masterOnly = true
		for i, item := range r.Content {
			v.play(item, (*path)(nil).item(i))
			v.masterOnly = v.masterOnly && v.targetsMasterOnly(item)
		}
	}
}

// targetsMasterOnly reports whether n, a play, targets the master alone: its
// hosts are a pattern that does, or a list of such patterns, of which the
// empty ones don't count.
func (v *validator) targetsMasterOnly(n *yaml.Node) bool {
	h := v.hostsOf(resolve(n))
	if h == nil {
		return false
	}
	only, ok := v.masterHosts[h]
	if ok {
		return only
	}
	items := []*yaml.Node{h}
	if h.Kind == yaml.SequenceNode {
		items = h.Content
	}
	for _, item := range items {
		item = resolve(item)
		if !stringLike(item) {
			only = false
			break
		}
		found := v.pattern(item)
		if found.blank {
			continue
		}
		if only = found.onlyLocal; !only {
			break
		}
	}
	v.masterHosts[h] = only
	return only
}

// hostsOf returns the hosts of n as Ansible reads them, or nil when it has
// none: n is a play, or what a merge key merges, a mapping or a list of
// them. The last of a mapping's own hosts wins, then the last of its merge
// keys that has them, and of a list, the first mapping that does. Each node
// is searched once, however many plays reach it, which also ends the cycles:
// a node that merges itself may be taken for one without hosts, and its
// playbook then needs servers.
func (v *validator) hostsOf(n *yaml.Node) *yaml.Node {
	if h, ok := v.effective[n]; ok {
		return h
	}
	v.effective[n] = nil
	h := v.findHosts(n)
	v.effective[n] = h
	return h
}

// findHosts finds the hosts of n, for hostsOf.
func (v *validator) findHosts(n *yaml.Node) *yaml.Node {
	switch n.Kind {
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if m := resolve(item); m.Kind == yaml.MappingNode {
				if h := v.hostsOf(m); h != nil {
					return h
				}
			}
		}
	case yaml.MappingNode:
		for i := len(n.Content) - 2; i >= 0; i -= 2 {
			if name, _ := keyName(n.Content[i]); name == "hosts" {
				return resolve(n.Content[i+1])
			}
		}
		for i := len(n.Content) - 2; i >= 0; i -= 2 {
			if isMerge(n.Content[i]) {
				if h := v.hostsOf(resolve(n.Content[i+1])); h != nil {
					return h
				}
			}
		}
	}
	return nil
}

// play checks n, a play, at the path.
func (v *validator) play(n *yaml.Node, p *path) {
	m := resolve(n)
	if m.Kind != yaml.MappingNode {
		v.addError(p, messageNotPlay, n.Line, n.Column)
		return
	}
	if !v.enter(m, asPlay) {
		return
	}
	imports := false
	v.pairs(m, asPlay, func(k, val *yaml.Node) {
		name, ok := keyName(k)
		if !ok {
			return
		}
		kp := p.field(k)
		switch name {
		case "hosts":
			v.hosts(kp, val)
		case "connection":
			v.connection(kp, val, messageConnection)
		case "vars_prompt":
			v.addError(kp, messageVarsPrompt, k.Line, k.Column)
		case "vars_files":
			v.addError(kp, messageVarsFiles, k.Line, k.Column)
		case "tasks", "pre_tasks", "post_tasks", "handlers":
			v.tasks(kp, val)
		case "roles":
			v.roles(kp, val)
		default:
			if message := forbiddenModule(name); message != "" {
				imports = imports || module(name) == "import_playbook" || module(name) == "include"
				v.addError(kp, message, k.Line, k.Column)
			}
		}
	})
	// A play that imports another playbook isn't a play, but the import is
	// the error.
	if !imports && !v.hosted[m] {
		v.addError(p, messageNoHosts, n.Line, n.Column)
	}
}

// hosts checks n, the hosts of a play, at the path: a host pattern, or a
// list of them, none of which targets the master, unless onMaster is set.
func (v *validator) hosts(p *path, n *yaml.Node) {
	h := resolve(n)
	switch h.Kind {
	case yaml.ScalarNode:
		v.hostPattern(p, n, false)
	case yaml.SequenceNode:
		if len(h.Content) == 0 {
			v.addError(p, messageHostsEmpty, n.Line, n.Column)
		}
		// The items are where they are, whichever play's hosts they are.
		if !v.enter(h, asHosts) {
			return
		}
		for i, item := range h.Content {
			v.hostPattern(p.item(i), item, true)
		}
	default:
		v.addError(p, messageHostsType, n.Line, n.Column)
	}
}

// hostPattern checks n, a host pattern, at the path: the hosts of a play,
// or an item of their list, which Ansible lets be empty.
func (v *validator) hostPattern(p *path, n *yaml.Node, item bool) {
	h := resolve(n)
	switch {
	case isNull(h):
		v.addError(p, messageHostsEmpty, n.Line, n.Column)
		return
	case !stringLike(h):
		v.addError(p, messageHostsType, n.Line, n.Column)
		return
	}
	found := v.pattern(h)
	switch {
	case found.blank && !item:
		v.addError(p, messageHostsEmpty, n.Line, n.Column)
	case found.local != "" && !v.onMaster:
		v.addError(p, "targets "+found.local+", which is the master itself: plays run only on the project's servers",
			n.Line, n.Column)
	}
}

// pattern returns what h, a host pattern, is.
func (v *validator) pattern(h *yaml.Node) patternFinding {
	found, ok := v.patterns[h]
	if !ok {
		found = patternFinding{
			blank:     strings.TrimSpace(h.Value) == "",
			local:     targetsLocal(h.Value),
			onlyLocal: onlyLocal(h.Value),
		}
		v.patterns[h] = found
	}
	return found
}

// connection checks n, a connection's name, at the path: an error with the
// message when it's the local connection, unless onMaster is set.
func (v *validator) connection(p *path, n *yaml.Node, message string) {
	if v.onMaster {
		return
	}
	local := v.match(n, asConnection, func(s string) string {
		return matchFold(s, localConnections)
	})
	if local != "" {
		v.addError(p, message, n.Line, n.Column)
	}
}

// tasks checks n, a list of tasks, at the path.
func (v *validator) tasks(p *path, n *yaml.Node) {
	l := resolve(n)
	if isNull(l) {
		return
	}
	if l.Kind != yaml.SequenceNode {
		v.addError(p, messageNotTasks, n.Line, n.Column)
		return
	}
	if !v.enter(l, asTasks) {
		return
	}
	for i, item := range l.Content {
		v.task(item, p.item(i))
	}
}

// task checks n, a task or a block, at the path.
func (v *validator) task(n *yaml.Node, p *path) {
	m := resolve(n)
	if m.Kind != yaml.MappingNode {
		v.addError(p, messageNotTask, n.Line, n.Column)
		return
	}
	if !v.enter(m, asTask) {
		return
	}
	v.pairs(m, asTask, func(k, val *yaml.Node) {
		name, ok := keyName(k)
		if !ok {
			return
		}
		kp := p.field(k)
		switch name {
		case "connection":
			v.connection(kp, val, messageConnection)
		case "delegate_to":
			v.delegation(kp, val)
		case "local_action":
			if !v.onMaster {
				v.addError(kp, messageLocalAction, k.Line, k.Column)
				return
			}
			// It's an action, as one under action is.
			v.action(kp, val)
		case "action":
			v.action(kp, val)
		case "block", "rescue", "always":
			v.tasks(kp, val)
		default:
			if message := forbiddenModule(name); message != "" {
				v.addError(kp, message, k.Line, k.Column)
			} else if module(name) == "include_role" {
				v.includeRole(kp, val)
			}
		}
	})
}

// delegation checks n, the host that a task delegates to, at the path,
// unless onMaster is set. A template, whose host only a run knows, is none
// of the local names.
func (v *validator) delegation(p *path, n *yaml.Node) {
	if v.onMaster {
		return
	}
	local := v.match(n, asDelegation, func(s string) string {
		return matchFold(s, localNames)
	})
	if local != "" {
		v.addError(p, "delegates to "+local+", which is the master itself: tasks run only on the project's servers",
			n.Line, n.Column)
	}
}

// action checks n, the action of a task, at the path: a module and its
// arguments, as a string whose first word is the module, or as a mapping
// whose module says it.
func (v *validator) action(p *path, n *yaml.Node) {
	a := resolve(n)
	switch a.Kind {
	case yaml.ScalarNode:
		message := v.match(n, asActionString, func(s string) string {
			s = strings.TrimLeftFunc(s, unicode.IsSpace)
			if end := strings.IndexFunc(s, unicode.IsSpace); end >= 0 {
				s = s[:end]
			}
			return forbiddenModule(s)
		})
		if message != "" {
			v.addError(p, message, n.Line, n.Column)
		}
	case yaml.MappingNode:
		if !v.enter(a, asAction) {
			return
		}
		v.pairs(a, asAction, func(k, val *yaml.Node) {
			if name, ok := keyName(k); !ok || name != "module" {
				return
			}
			message := v.match(val, asModule, func(s string) string {
				return forbiddenModule(strings.TrimSpace(s))
			})
			if message != "" {
				v.addError(p.field(k), message, val.Line, val.Column)
			}
		})
	}
}

// includeRole checks n, the arguments of include_role, at the path: the
// keywords that its apply gives the role's tasks are a block's.
func (v *validator) includeRole(p *path, n *yaml.Node) {
	args := resolve(n)
	if args.Kind != yaml.MappingNode || !v.enter(args, asArguments) {
		return
	}
	v.pairs(args, asArguments, func(k, val *yaml.Node) {
		if name, ok := keyName(k); ok && name == "apply" && resolve(val).Kind == yaml.MappingNode {
			v.task(val, p.field(k))
		}
	})
}

// roles checks n, the roles of a play, at the path: the roles given as
// mappings may not run on the master, unless onMaster is set.
func (v *validator) roles(p *path, n *yaml.Node) {
	l := resolve(n)
	if isNull(l) {
		return
	}
	if l.Kind != yaml.SequenceNode {
		v.addError(p, messageNotRoles, n.Line, n.Column)
		return
	}
	if !v.enter(l, asRoles) {
		return
	}
	for i, item := range l.Content {
		m := resolve(item)
		if m.Kind != yaml.MappingNode || !v.enter(m, asRole) {
			continue
		}
		ip := p.item(i)
		v.pairs(m, asRole, func(k, val *yaml.Node) {
			name, _ := keyName(k)
			switch name {
			case "connection":
				v.connection(ip.field(k), val, messageConnection)
			case "delegate_to":
				v.delegation(ip.field(k), val)
			}
		})
	}
}

// match returns what f finds in the value of n, a scalar or an alias of
// one, for the check: "" when n isn't one. It calls f once for each
// scalar, which aliases may reach any number of times.
func (v *validator) match(n *yaml.Node, check role, f func(string) string) string {
	s := resolve(n)
	if s.Kind != yaml.ScalarNode {
		return ""
	}
	key := visit{s, check}
	found, ok := v.matched[key]
	if !ok {
		found = f(s.Value)
		v.matched[key] = found
	}
	return found
}

// enter reports whether the structural walk enters n as what it is for the
// first time, and marks it entered.
func (v *validator) enter(n *yaml.Node, as role) bool {
	key := visit{n, as}
	if v.entered[key] {
		return false
	}
	v.entered[key] = true
	return true
}

// pairs calls f with each pair of m, a mapping, as what it is: its own, and
// those of the mappings that its merge keys merge, which the walk checks
// once as what they are, with the path of the first mapping that merges
// them. Every pair counts, even one that another overrides.
func (v *validator) pairs(m *yaml.Node, as role, f func(k, val *yaml.Node)) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, val := m.Content[i], m.Content[i+1]
		if isMerge(k) {
			v.merged(resolve(val), as, f)
		} else {
			f(k, val)
		}
	}
}

// merged calls f, for pairs, with each pair of n, the value of a merge key,
// as what it is, unless the walk checked n as that already: the pairs of a
// mapping, or of each mapping in a list. A list is checked once too, however
// many mappings merge it.
func (v *validator) merged(n *yaml.Node, as role, f func(k, val *yaml.Node)) {
	key := visit{n, as}
	if v.expanded[key] {
		return
	}
	v.expanded[key] = true
	switch n.Kind {
	case yaml.MappingNode:
		v.pairs(n, as, f)
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if m := resolve(item); m.Kind == yaml.MappingNode {
				v.merged(m, as, f)
			}
		}
	}
}

// merge notes, for mergeHosts, that m, a mapping, merges n, the value of a
// merge key: a mapping, or a list of them, whose items it notes once,
// however many mappings merge the list.
func (v *validator) merge(m, n *yaml.Node) {
	src := resolve(n)
	switch src.Kind {
	case yaml.MappingNode:
	case yaml.SequenceNode:
		if _, ok := v.mergers[src]; !ok {
			for _, item := range src.Content {
				if s := resolve(item); s.Kind == yaml.MappingNode {
					v.mergers[s] = append(v.mergers[s], src)
				}
			}
		}
	default:
		return
	}
	v.mergers[src] = append(v.mergers[src], m)
}

// mergeHosts marks the mappings, and the lists of them, that have hosts
// through merge keys, once the generic walk marked the mappings that have
// them themselves and noted what merges what: a mapping has the hosts of
// each mapping that its merge keys reach, however they nest, cycles
// included. It costs as much as the playbook is long.
func (v *validator) mergeHosts() {
	queue := make([]*yaml.Node, 0, len(v.hosted))
	for n := range v.hosted {
		queue = append(queue, n)
	}
	for len(queue) > 0 {
		n := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, m := range v.mergers[n] {
			if !v.hosted[m] {
				v.hosted[m] = true
				queue = append(queue, m)
			}
		}
	}
}

// resolve returns the node that n is an alias of, or n when it isn't one.
func resolve(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		return n.Alias
	}
	return n
}

// keyName returns the name of k, a mapping's key, when it's a scalar.
func keyName(k *yaml.Node) (string, bool) {
	k = resolve(k)
	if k.Kind != yaml.ScalarNode {
		return "", false
	}
	return k.Value, true
}

// isMerge reports whether k, a mapping's key, is a merge key, <<.
func isMerge(k *yaml.Node) bool {
	k = resolve(k)
	return k.Kind == yaml.ScalarNode && k.ShortTag() == "!!merge"
}

// isNull reports whether n is null, such as a key without a value.
func isNull(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null"
}

// stringLike reports whether n is a string to Ansible: a scalar that's a
// string, or that has a tag of an application's, such as !unsafe.
func stringLike(n *yaml.Node) bool {
	if n.Kind != yaml.ScalarNode {
		return false
	}
	switch n.ShortTag() {
	case "!!null", "!!bool", "!!int", "!!float", "!!timestamp", "!!binary", "!!merge":
		return false
	}
	return true
}

// path is where a node is in a playbook: an item of a list, or the value
// of a key of a mapping, under the path of the list or of the mapping. The
// nil path is the playbook's root. It's rendered only when it's needed.
type path struct {
	parent *path
	// key is the key of a mapping's value, or nil for a list's item.
	key   *yaml.Node
	index int
	// size is at most the length of the location, in bytes. A path whose
	// location is longer than maxLocationBytes gets no more segments,
	// which its location's cut would hide: the paths stay short however
	// deep aliases nest.
	size int
}

// length returns at most the length of the location of p, in bytes.
func (p *path) length() int {
	if p == nil {
		return len(rootLocation)
	}
	return p.size
}

// item returns the path of the item of the list at p with the index.
func (p *path) item(i int) *path {
	if p.length() > maxLocationBytes {
		return p
	}
	return &path{parent: p, index: i, size: p.length() + len("[0]")}
}

// field returns the path of the value of the mapping at p with the key k.
func (p *path) field(k *yaml.Node) *path {
	if p.length() > maxLocationBytes {
		return p
	}
	// A segment is .key, or the key quoted in brackets, cut after
	// maxKeyBytes and a character at most: the cut key is longer than
	// maxKeyBytes-utf8.UTFMax bytes.
	size := len("[?]")
	if r := resolve(k); r.Kind == yaml.ScalarNode {
		size = len(".") + min(len(r.Value), maxKeyBytes-utf8.UTFMax)
	}
	return &path{parent: p, key: k, size: p.length() + size}
}

// String returns the path as a location, as Problem.Location says, cut
// after maxLocationBytes.
func (p *path) String() string {
	var segments []*path
	for q := p; q != nil; q = q.parent {
		segments = append(segments, q)
	}
	var b strings.Builder
	b.WriteString(rootLocation)
	for i := len(segments) - 1; i >= 0 && b.Len() <= maxLocationBytes; i-- {
		s := segments[i]
		if s.key == nil {
			b.WriteString("[" + strconv.Itoa(s.index) + "]")
			continue
		}
		b.WriteString(keySegment(s.key))
	}
	return capText(b.String(), maxLocationBytes)
}

// keySegment returns the segment of a location of the value of the key k:
// .key for an identifier, the key in quotes and brackets for another
// scalar, cut after maxKeyBytes, and [?] for a list or a mapping.
func keySegment(k *yaml.Node) string {
	k = resolve(k)
	if k.Kind != yaml.ScalarNode {
		return "[?]"
	}
	if len(k.Value) <= maxKeyBytes && isIdentifier(k.Value) {
		return "." + k.Value
	}
	return "[" + strconv.Quote(capText(k.Value, maxKeyBytes)) + "]"
}

// isIdentifier reports whether s is an identifier: an ASCII letter or an
// underscore, then letters, digits and underscores.
func isIdentifier(s string) bool {
	if s == "" || '0' <= s[0] && s[0] <= '9' {
		return false
	}
	for i := range len(s) {
		if !identifierByte(s[i]) {
			return false
		}
	}
	return true
}

// capText returns s, or when it's longer than max bytes, as much of it as
// fits before a "…" in max bytes, cut between two characters.
func capText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
