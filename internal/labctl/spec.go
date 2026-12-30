package labctl

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/analitika-tech/mylab/internal/labctl/api"
)

// spec declares a command that calls one operation, and prints its answer.
// Its flags are the fields of the operation's query and body, with their
// names in kebab case and the first sentences of their descriptions, so that
// they follow the API.
type spec struct {
	name, op string
	// summary replaces the operation's, and doc adds to it.
	summary, doc string
	// args are the arguments, in order.
	args []arg
	// fixed are the fields of the body that the command sets itself.
	fixed map[string]any
	// hide are the fields that the command has no flag for.
	hide []string
	// cols are the columns of a list, or the lines of a resource.
	cols []column
	// check is the command that shows whether the operation was applied,
	// should its answer be lost.
	check string
	// done is printed once an operation without an answer is done.
	done string
	// print, when it's set, prints the table in place of cols.
	print func(a *app, v any) error
	// platform, when it's set, is the operation that --platform calls in
	// place of op: the platform's own, which takes no project. It must take
	// every query field that op takes.
	platform string
}

// arg is an argument of a command: the parameter of the path, or the field of
// the body or the query, that it fills, and the kind of resource that it
// names, or "" for a value that's passed on as it is.
type arg struct{ name, field, ref string }

// fieldFlag is how a flag fills a field.
type fieldFlag struct {
	// flag is the flag's name, and ref the kind of resource that its value
	// names.
	flag, ref string
	// secret is what a secret field is called: its flag names a file. lines
	// is whether it has several lines.
	secret string
	lines  bool
	// file is whether the flag names a file with the field's content.
	file bool
	// parse, when it's set, turns the flag's value into the field's.
	parse func(string) (any, error)
}

// fieldFlags are the fields whose flags aren't just their names.
var fieldFlags = map[string]fieldFlag{
	"ssh_key_id":           {flag: "ssh-key", ref: "ssh-key"},
	"role_ids":             {flag: "role", ref: "role"},
	"server_id":            {flag: "server", ref: "server"},
	"user_id":              {flag: "user", ref: "user"},
	"actor_id":             {flag: "actor", ref: "user"},
	"playbook_id":          {flag: "playbook", ref: "playbook"},
	"platform_playbook_id": {flag: "platform-playbook", ref: "platform-playbook"},
	"job_id":               {flag: "job", ref: "job"},
	"project_id":           {flag: "of-project", ref: "project"},
	"connection_id":        {flag: "connection", ref: "ci-connection"},
	"repository_id":        {flag: "repo", ref: "git-repository"},
	"https_token":          {flag: "https-token-file", secret: "token"},
	"permissions":          {flag: "permission"},
	"private_key":          {flag: "private-key-file", secret: "private key", lines: true},
	"password":             {flag: "password-file", secret: "password"},
	"client_secret":        {flag: "client-secret-file", secret: "client secret"},
	"scopes":               {flag: "scope"},
	"enforced_domains":     {parse: parseNames},
	"value":                {flag: "value-file", secret: "value"},
	"content":              {flag: "file", file: true},
	"cluster_kinds":        {flag: "cluster-kinds", parse: parseClusterKinds},
	"scope":                {parse: parseKebab},
	// A platform playbook's (RES-10): names separated by commas, "" for
	// none, which a repeated flag couldn't say.
	"platform_only_variables": {parse: parseNames},
	"above":                   {parse: parseNumber},
	"q":                       {flag: "email-prefix"},
}

// parseNumber parses a number that isn't whole, such as a threshold's
// percent (ALR-05).
func parseNumber(s string) (any, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return nil, fmt.Errorf("%q isn't a number", s)
	}
	return f, nil
}

// parseKebab parses a value that the API spells in snake case, such as a
// platform variable's scope, platform_playbooks, which may be given in kebab
// case too, platform-playbooks, as flags are.
func parseKebab(s string) (any, error) {
	return strings.ReplaceAll(s, "-", "_"), nil
}

// parseNames parses names separated by commas, such as a platform playbook's
// platform-only variables; "" for none.
func parseNames(s string) (any, error) {
	out := []string{}
	for name := range strings.SplitSeq(s, ",") {
		if name = strings.TrimSpace(name); name != "" {
			out = append(out, name)
		}
	}
	return out, nil
}

// parseClusterKinds parses a project's cluster-scoped kinds (K8S-14):
// group/Kind, Kind alone for the core group, or * for any group or kind,
// separated by commas; "" for none.
func parseClusterKinds(s string) (any, error) {
	out := []map[string]string{}
	for item := range strings.SplitSeq(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		group, kind, ok := strings.Cut(item, "/")
		if !ok {
			group, kind = "", item
		}
		if kind == "" || strings.Contains(kind, "/") {
			return nil, fmt.Errorf("%q isn't a kind: give group/Kind, such as apiextensions.k8s.io/CustomResourceDefinition, "+
				"or Kind for the core group", item)
		}
		out = append(out, map[string]string{"group": group, "kind": kind})
	}
	return out, nil
}

func flagOf(f api.Field) fieldFlag {
	ff := fieldFlags[f.Name]
	if ff.flag == "" {
		ff.flag = strings.ReplaceAll(f.Name, "_", "-")
	}
	return ff
}

// usageOf returns a field's help.
func usageOf(f api.Field, ff fieldFlag) string {
	doc := strings.ReplaceAll(f.Doc, "`", "'")
	if doc == "" {
		doc = strings.ReplaceAll(f.Name, "_", " ")
	}
	switch {
	case ff.secret != "":
		doc = "read the " + ff.secret + " from this `file`, or from stdin for -, which prompts without echo in a terminal"
		if ff.lines {
			doc = "read the " + ff.secret + " from this `file`, or from stdin for -"
		}
	case ff.file:
		doc = "read the content from this `file`, or from stdin for -"
	case f.Name == "cluster_kinds":
		doc = "the cluster-scoped `kinds` that the project's resources may hold, as group/Kind, separated by commas, " +
			"such as apiextensions.k8s.io/CustomResourceDefinition, Kind alone for the core group, * for any; \"\" for none; an admin's"
	case f.Name == "enforced_domains":
		doc = "the email `domains` whose users must sign in through the provider, separated by commas, such as " +
			"example.com; \"\" for none. While it's enabled, they get no sign-in link"
	case f.Name == "platform_only_variables":
		doc = "the `names` of the platform variables for platform playbooks only that the playbook may use, separated by " +
			"commas, such as HCLOUD_TOKEN; \"\" for none. Such a variable reaches only the playbooks that name it, and a " +
			"playbook that names any takes all of its variables from the platform alone, never a project's"
	case f.Name == "scope" && slices.Contains(f.Enum, "platform_playbooks"):
		doc = "who may use the variable: every-project, the default, or platform-playbooks, only the platform playbooks " +
			"that name it in their --platform-only-variables, which always get the platform's value, and no project's " +
			"playbook, stack, resource or server command"
	case ff.ref != "":
		by := "its name or ID"
		if ff.ref == "user" {
			by = "their email address or ID"
		}
		doc = "the `" + ff.ref + "`, by " + by + ": " + strings.NewReplacer("The IDs of ", "", "The ID of ", "").Replace(doc)
	case len(f.Enum) > 0 && !strings.Contains(doc, f.Enum[0]):
		doc += ": " + strings.Join(f.Enum, ", ")
	}
	if f.Type == api.Strings && ff.parse == nil {
		doc += " (may be given more than once)"
	}
	if f.Required {
		doc += " (required)"
	}
	return doc
}

// hidden are the fields that no declared command has a flag for: the lists'
// pages have flags of their own.
var hidden = []string{"limit", "cursor", "trigger", "source"}

// fields returns the fields of fs that the command has flags for.
func (s spec) fields(fs []api.Field) []api.Field {
	var out []api.Field
	for _, f := range fs {
		_, fixed := s.fixed[f.Name]
		isArg := slices.ContainsFunc(s.args, func(x arg) bool { return x.field == f.Name })
		if !fixed && !isArg && !slices.Contains(hidden, f.Name) && !slices.Contains(s.hide, f.Name) {
			out = append(out, f)
		}
	}
	return out
}

// command returns the command that s declares.
func (s spec) command() *command {
	op := api.ByID(s.op)
	query, body := s.fields(op.Query), s.fields(op.Body)
	var (
		values     = map[string]*string{}
		bools      = map[string]*bool{}
		lists      = map[string]*stringList{}
		limit      int
		cursor     string
		onPlatform bool
	)
	names := make([]string, len(s.args))
	for i, x := range s.args {
		names[i] = "<" + x.name + ">"
	}
	summary := s.summary
	if summary == "" {
		summary = op.Summary
	}
	c := &command{
		name: s.name, summary: summary, doc: s.doc, args: strings.Join(names, " "), nargs: len(s.args), ops: []string{s.op}, shows: s.cols,
	}
	if s.platform != "" {
		c.ops = append(c.ops, s.platform)
	}
	c.flags = func(fs *flag.FlagSet) {
		if s.platform != "" {
			fs.BoolVar(&onPlatform, "platform", false, "use the platform's, of every project, deleted ones too, and of none, rather than the project's; a platform admin's")
		}
		for _, f := range slices.Concat(query, body) {
			ff := flagOf(f)
			usage := usageOf(f, ff)
			switch {
			case f.Type == api.Boolean:
				bools[f.Name] = fs.Bool(ff.flag, false, usage)
			case f.Type == api.Strings && ff.parse == nil:
				lists[f.Name] = &stringList{}
				fs.Var(lists[f.Name], ff.flag, usage)
			default:
				values[f.Name] = fs.String(ff.flag, "", usage)
				if ff.file {
					fs.StringVar(values[f.Name], "f", "", "the same as --"+ff.flag)
				}
			}
		}
		if op.Paged && hasLimit(op) {
			fs.IntVar(&limit, "limit", 0, "print one page, of up to this `number` of items, from 1 to 200; a table has every page without it")
			fs.StringVar(&cursor, "cursor", "", "start after the page whose next_cursor this `cursor` was")
		}
	}
	// value returns the field's value, and whether the command line gave
	// one.
	value := func(ctx context.Context, a *app, in call, f api.Field) (any, bool, error) {
		ff := flagOf(f)
		given := in.set[ff.flag] || ff.file && in.set["f"]
		if ff.secret != "" && f.Required && !given {
			// A secret that must be there is asked for, or piped in.
			*values[f.Name], given = "-", true
		}
		if !given {
			if f.Required {
				return nil, false, usagef("--%s is required", ff.flag)
			}
			return nil, false, nil
		}
		switch {
		case f.Type == api.Boolean:
			return *bools[f.Name], true, nil
		case f.Type == api.Strings && ff.parse == nil:
			out := slices.Clone([]string(*lists[f.Name]))
			for i := range out {
				if ff.ref != "" {
					id, err := a.resolve(ctx, ff.ref, out[i])
					if err != nil {
						return nil, false, err
					}
					out[i] = id
				}
			}
			return out, true, nil
		case f.Type == api.Integer:
			n, err := strconv.ParseInt(*values[f.Name], 10, 64)
			if err != nil {
				return nil, false, usagef("--%s must be a whole number", ff.flag)
			}
			return n, true, nil
		}
		v := *values[f.Name]
		switch {
		case ff.parse != nil:
			out, err := ff.parse(v)
			if err != nil {
				return nil, false, usagef("--%s: %v", ff.flag, err)
			}
			return out, true, nil
		case ff.secret != "":
			v, err := a.readSecret(v, ff.secret, ff.lines)
			return v, true, err
		case ff.file:
			b, err := a.readFile(v)
			return string(b), true, err
		case ff.ref != "":
			id, err := a.resolve(ctx, ff.ref, v)
			return id, true, err
		}
		return v, true, nil
	}
	c.run = func(ctx context.Context, a *app, in call) error {
		op := op
		if onPlatform {
			op = api.ByID(s.platform)
		}
		known, q, b := map[string]string{}, url.Values{}, map[string]any{}
		for k, v := range s.fixed {
			b[k] = v
		}
		// What's missing is said before anything is asked for or looked up.
		for _, f := range slices.Concat(query, body) {
			if ff := flagOf(f); f.Required && ff.secret == "" && !in.set[ff.flag] && (!ff.file || !in.set["f"]) {
				return usagef("--%s is required", ff.flag)
			}
		}
		params := op.Params()
		for i, x := range s.args {
			v := in.args[i]
			if x.ref != "" {
				id, err := a.resolve(ctx, x.ref, v)
				if err != nil {
					return err
				}
				v = id
			}
			if v == "" {
				return usagef("<%s> is empty", x.name)
			}
			if slices.Contains(params, x.field) {
				known[x.field] = v
			} else {
				b[x.field] = v
			}
		}
		for _, f := range query {
			v, ok, err := value(ctx, a, in, f)
			if err != nil {
				return err
			}
			if l, isList := v.([]string); isList {
				q[f.Name] = l
			} else if ok {
				q.Set(f.Name, fmt.Sprint(v))
			}
		}
		for _, f := range body {
			v, ok, err := value(ctx, a, in, f)
			if err != nil {
				return err
			}
			if ok {
				b[f.Name] = v
			}
		}
		if len(body) > 0 && len(b) == 0 && strings.HasPrefix(op.ID, "update-") {
			return usagef("nothing to change: give a flag")
		}
		var payload any
		if len(op.Body) > 0 {
			payload = b
		}
		if op.List {
			return s.list(ctx, a, op, known, q, in, limit, cursor)
		}
		res, err := a.do(ctx, op.ID, known, q, payload, s.check)
		if err != nil {
			return err
		}
		if op.Answer == api.AnswerNone {
			if a.opts.output == "table" && s.done != "" {
				_, err = fmt.Fprintln(a.Stdout, s.done)
			}
			return err
		}
		return a.printResource(res.Body, s.cols, s.print)
	}
	return c
}

func hasLimit(op api.Operation) bool { _, ok := op.QueryField("limit"); return ok }

// list prints a list. A table has every page, unless --limit or --cursor asks
// for one. JSON and YAML are one page, as the API answered it.
func (s spec) list(ctx context.Context, a *app, op api.Operation, known map[string]string, q url.Values, in call, limit int, cursor string) error {
	if a.opts.output == "table" && !in.set["limit"] && !in.set["cursor"] {
		items, err := a.listAll(ctx, op, known, q)
		if err != nil {
			return err
		}
		return a.table(s.cols, items)
	}
	if in.set["limit"] {
		q.Set("limit", strconv.Itoa(limit))
	}
	if in.set["cursor"] {
		q.Set("cursor", cursor)
	}
	res, err := a.do(ctx, op.ID, known, q, nil, "")
	if err != nil {
		return err
	}
	p, err := pageOf(res.Body)
	if err != nil {
		return err
	}
	if done, err := a.printJSON(res.Body); err != nil {
		return err
	} else if !done {
		if err := a.table(s.cols, p.Items); err != nil {
			return err
		}
	}
	if p.NextCursor != "" {
		a.notef("There are more: add --cursor %s for the next page.", p.NextCursor)
	}
	return nil
}

// printResource prints a resource that the API answered.
func (a *app) printResource(body []byte, cs []column, show func(*app, any) error) error {
	if done, err := a.printJSON(body); done || err != nil {
		return err
	}
	v, err := decode(body)
	if err != nil {
		return err
	}
	if show != nil {
		return show(a, v)
	}
	return a.details(cs, v)
}

// group returns a command that holds others.
func group(name, summary string, commands ...*command) *command {
	return &command{name: name, summary: summary, commands: commands}
}

// withDoc sets what c's own usage adds to its summary, and returns c.
func withDoc(doc string, c *command) *command {
	c.doc = doc
	return c
}
