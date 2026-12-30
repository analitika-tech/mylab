package labctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/analitika-tech/mylab/internal/labctl/api"
	"github.com/analitika-tech/mylab/internal/labctl/client"
)

// ref is a kind of resource that people name, and that the API's paths and
// bodies take the ID of.
type ref struct {
	// what is what it's called, such as "SSH key".
	what string
	// op lists the resources, id is the field of their ID, and names are
	// the fields that name them.
	op    string
	id    string
	names []string
	query url.Values
	// where, when it's set, keeps only the items whose fields have these
	// values, as an active token: a name is unique among those only.
	where map[string]string
}

// The kinds of resources that commands take by name or ID.
var refs = map[string]ref{
	"project":           {what: "project", op: "list-projects", id: "id", names: []string{"name"}},
	"ssh-key":           {what: "SSH key", op: "list-ssh-keys", id: "id", names: []string{"name"}},
	"server":            {what: "server", op: "list-servers", id: "id", names: []string{"name"}},
	"registry":          {what: "registry", op: "list-registries", id: "id", names: []string{"name", "host"}},
	"playbook":          {what: "playbook", op: "list-playbooks", id: "id", names: []string{"name"}},
	"platform-playbook": {what: "platform playbook", op: "list-platform-playbooks", id: "id", names: []string{"name"}},
	"ci-connection":     {what: "CI connection", op: "list-ci-connections", id: "id", names: []string{"name"}},
	"git-repository":    {what: "git repository", op: "list-git-repositories", id: "id", names: []string{"name"}},
	"stack":             {what: "stack", op: "list-stacks", id: "id", names: []string{"name"}},
	"check":             {what: "check", op: "list-alert-checks", id: "id", names: []string{"name"}},
	"job":               {what: "job", op: "list-jobs", id: "id", names: []string{"name"}},
	"namespace":         {what: "namespace", op: "list-namespaces", id: "id", names: []string{"name"}},
	"resource":          {what: "resource", op: "list-resources", id: "id", names: []string{"name"}},
	"role":              {what: "role", op: "list-roles", id: "id", names: []string{"name"}},
	"user":              {what: "user", op: "list-users", id: "id", names: []string{"email"}},
	"token":             {what: "active token", op: "list-my-tokens", id: "id", names: []string{"name"}, where: map[string]string{"status": "active"}},
	"variable":          {what: "variable", op: "list-variables", id: "id", names: []string{"name"}},
	"oidc-provider":     {what: "OpenID Connect provider", op: "list-oidc-providers", id: "id", names: []string{"name"}},
	"platform-variable": {what: "platform variable", op: "list-platform-variables", id: "id", names: []string{"name"}},
	"join-token":        {what: "join token", op: "list-join-tokens", id: "id", names: []string{"description"}},
	"webhook":           {what: "webhook", op: "list-webhooks", id: "id", names: []string{"service_name", "workload.name"}},
	"member":            {what: "member", op: "list-members", id: "user_id", names: []string{"email"}},
	"invite":            {what: "pending invite", op: "list-invites", id: "id", names: []string{"email"}, query: url.Values{"status": {"pending"}}},
	"worker":            {what: "active worker", op: "list-workers", id: "id", names: []string{"server_name", "hostname"}, query: url.Values{"status": {"active"}}},
	// A service's ID is Swarm's, which isn't a UUID.
	"service": {what: "service", op: "list-cluster-services", id: "id", names: []string{"name"}},
}

var uuid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// resolve returns the ID of the resource of the kind that value names, by its
// name or its ID.
func (a *app) resolve(ctx context.Context, kind, value string) (string, error) {
	r := refs[kind]
	if uuid.MatchString(value) {
		return value, nil
	}
	if value == "" {
		return "", usagef("the %s's name is empty", r.what)
	}
	items, err := a.listAll(ctx, api.ByID(r.op), nil, r.query)
	if err != nil {
		return "", fmt.Errorf("find the %s %q: %w", r.what, value, err)
	}
	var found []string
	for _, it := range items {
		id, _ := lookup(it, r.id).(string)
		if !r.keeps(it) {
			continue
		}
		match := id == value
		for _, n := range r.names {
			s, _ := lookup(it, n).(string)
			match = match || s == value || n == "email" && strings.EqualFold(s, value)
		}
		if match {
			found = append(found, id)
		}
	}
	switch len(found) {
	case 0:
		return "", &notFoundError{what: r.what, value: value}
	case 1:
		return found[0], nil
	}
	return "", fmt.Errorf("%d %ss are called %q: use an ID, one of %s", len(found), r.what, value, strings.Join(found, ", "))
}

// keeps reports whether the item has the values of r.where.
func (r ref) keeps(item any) bool {
	for field, want := range r.where {
		if got, _ := lookup(item, field).(string); got != want {
			return false
		}
	}
	return true
}

// notFoundError is a name that no resource has.
type notFoundError struct{ what, value string }

func (e *notFoundError) Error() string { return fmt.Sprintf("there's no %s %q", e.what, e.value) }

// projectID returns the ID of the command's project: --project's, or the
// context's default.
func (a *app) projectID(ctx context.Context) (string, error) {
	if a.opts.project != "" {
		id, err := a.resolve(ctx, "project", a.opts.project)
		if err == nil {
			// The next lookup is free.
			a.opts.project = id
		}
		return id, err
	}
	_, c, err := a.currentContext()
	if err != nil {
		return "", err
	}
	if c.ProjectID == "" {
		return "", errors.New("no project is given: use --project, or set the context's default with labctl project use <project>")
	}
	return c.ProjectID, nil
}

// params returns the values of the operation's path parameters: those of
// known, and the project's.
func (a *app) params(ctx context.Context, op api.Operation, known map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for _, p := range op.Params() {
		out[p] = known[p]
		if p == "project_id" && out[p] == "" {
			id, err := a.projectID(ctx)
			if err != nil {
				return nil, err
			}
			out[p] = id
		}
	}
	return out, nil
}

// do calls the operation in the command's project, with the other parameters
// of its path.
func (a *app) do(ctx context.Context, id string, known map[string]string, query url.Values, body any, check string) (client.Response, error) {
	op := api.ByID(id)
	c, err := a.api()
	if err != nil {
		return client.Response{}, err
	}
	params, err := a.params(ctx, op, known)
	if err != nil {
		return client.Response{}, err
	}
	return c.Call(ctx, client.Request{Op: op, Params: params, Query: query, Body: body, Check: check})
}

// page is a page of a list, decoded as the tables read it.
type page struct {
	Items      []any  `json:"items"`
	NextCursor string `json:"next_cursor"`
}

func pageOf(body []byte) (page, error) {
	v, err := decode(body)
	if err != nil {
		return page{}, err
	}
	items, _ := lookup(v, "items").([]any)
	next, _ := lookup(v, "next_cursor").(string)
	return page{Items: items, NextCursor: next}, nil
}

// maxPages bounds the pages of a list that labctl reads by itself.
const maxPages = 500

// listAll returns the items of every page of a list.
func (a *app) listAll(ctx context.Context, op api.Operation, known map[string]string, query url.Values) ([]any, error) {
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	if _, ok := op.QueryField("limit"); ok {
		q.Set("limit", "200")
	}
	var items []any
	for range maxPages {
		res, err := a.do(ctx, op.ID, known, q, nil, "")
		if err != nil {
			return nil, err
		}
		p, err := pageOf(res.Body)
		if err != nil {
			return nil, err
		}
		items = append(items, p.Items...)
		if p.NextCursor == "" {
			return items, nil
		}
		q.Set("cursor", p.NextCursor)
	}
	return nil, fmt.Errorf("the list has more than %d pages: narrow it down, or read it with --limit and --cursor", maxPages)
}

// raw is a JSON value that's passed on as it is.
type raw = json.RawMessage
