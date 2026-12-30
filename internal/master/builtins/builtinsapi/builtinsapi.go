// Package builtinsapi is the HTTP API of the built-in playbooks (DESIGN §5,
// §11): the list of the built-ins, and each with its content, which every
// signed-in user may read. Runs of them start through the runs' API, with
// {"builtin": "<key>"} (RUN-04).
package builtinsapi

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/builtins"
)

// The paths of the operations.
const (
	// BuiltinsPath is the path of the built-in playbooks.
	BuiltinsPath = api.BasePath + "/builtin-playbooks"
	// BuiltinPath is the path of a built-in playbook.
	BuiltinPath = BuiltinsPath + "/{key}"
)

// BuiltinParameter is a parameter of a built-in, as the API shows it: a
// field of an object, and the type of a list's or a map's items, are too.
type BuiltinParameter struct {
	Name     string `json:"name" doc:"The extra var's name, or the object's field's; empty for the type of a list's or a map's items." example:"install_docker"`
	Type     string `json:"type" enum:"bool,string,int,enum,secret,object,list,map" doc:"The type of its value: bool, string or int; enum, a string of values; secret, a reference to a secret variable of the project or the platform, by its name, such as DB_PASSWORD, or as {{ mylab_vars.DB_PASSWORD }}, which the run resolves and masks; object, of fields; list, of items; map, an object whose names match key_pattern, of items."`
	Default  any    `json:"default" doc:"Its value when a run doesn't set it, of its type; null when it has none." example:"true"`
	Required bool   `json:"required" doc:"Whether a run must set it: it has no default, and isn't optional. A field with a condition, when, is required only while the condition holds."`
	// Description says what it does.
	Description  string             `json:"description" doc:"What it does, for people."`
	ClusterTypes []string           `json:"cluster_types,omitempty" doc:"The types of the projects whose runs have the parameter: in another type's project, setting it is a 422 unknown_parameter. Every type's when it's missing."`
	Values       []string           `json:"values,omitempty" doc:"An enum's values."`
	Fields       []BuiltinParameter `json:"fields,omitempty" doc:"An object's fields, in order."`
	Items        *BuiltinParameter  `json:"items,omitempty" doc:"The type of a list's or a map's items."`
	Pattern      string             `json:"pattern,omitempty" doc:"A regular expression that a string matches whole."`
	Format       string             `json:"format,omitempty" enum:"ipv4_cidr,ipv4_cidr_or_any,dns_name,https_url" doc:"What a string is: ipv4_cidr, an IPv4 address or an IPv4 network with its prefix; ipv4_cidr_or_any, the same or any; dns_name; https_url."`
	KeyPattern   string             `json:"key_pattern,omitempty" doc:"A regular expression that a map's names match whole."`
	Minimum      *int               `json:"minimum,omitempty" doc:"An int's least value."`
	Maximum      *int               `json:"maximum,omitempty" doc:"An int's greatest value."`
	MinLength    int                `json:"min_length,omitempty" doc:"The fewest characters of a secret variable's value, without the white space around it, which the run checks once it has resolved it."`
	MaxLength    int                `json:"max_length,omitempty" doc:"A string's longest length, in bytes: 1024 when it's missing."`
	MaxItems     int                `json:"max_items,omitempty" doc:"A list's or a map's most items."`
	Charset      string             `json:"charset,omitempty" enum:"line,printable" doc:"What a secret variable's value, without the white space around it, must be of, which the run checks once it has resolved it: line, one line without a control character, as for a value written into a file of settings; printable, printable ASCII without spaces."`
	Text         bool               `json:"text,omitempty" doc:"Whether a string takes a number or a boolean, as its text."`
	When         *BuiltinCondition  `json:"when,omitempty" doc:"The condition of an object's field: it applies only while the object's field of the name, an enum, has one of the values, and a run may not set it otherwise."`
}

// BuiltinCondition is the condition of an object's field.
type BuiltinCondition struct {
	Field  string   `json:"field" doc:"The object's field, an enum."`
	Values []string `json:"values" doc:"The values for which the field applies."`
}

// BuiltinParameterOf returns p as the API shows it.
func BuiltinParameterOf(p builtins.Parameter) BuiltinParameter {
	out := BuiltinParameter{
		Name: p.Name, Type: p.Type, Default: p.Default, Required: p.Required(), Description: p.Description,
		Values: p.Values, Pattern: p.Pattern, Format: p.Format, KeyPattern: p.KeyPattern, Minimum: p.Min, Maximum: p.Max,
		MinLength: p.MinLength, MaxLength: p.MaxLength, MaxItems: p.MaxItems, Text: p.Text, Charset: p.Charset,
	}
	for _, t := range p.ClusterTypes {
		out.ClusterTypes = append(out.ClusterTypes, string(t))
	}
	for _, f := range p.Fields {
		out.Fields = append(out.Fields, BuiltinParameterOf(f))
	}
	if p.Items != nil {
		out.Items = new(BuiltinParameterOf(*p.Items))
	}
	if p.When != nil {
		out.When = &BuiltinCondition{Field: p.When.Field, Values: p.When.Values}
	}
	return out
}

// BuiltinPlaybook is a built-in playbook as the API lists it: without its
// content.
type BuiltinPlaybook struct {
	Key              string             `json:"key" doc:"The built-in's key, which a run names as builtin." example:"swarm-cluster"`
	Name             string             `json:"name" doc:"Its name, for people." example:"Swarm cluster"`
	Description      string             `json:"description" doc:"What it does, for people."`
	ClusterType      *string            `json:"cluster_type" enum:"swarm,kubernetes" doc:"The type of the projects that may run it: a project of another, one without a cluster included, refuses it with 422 builtin_cluster_type_mismatch. Null for every project."`
	FormsCluster     bool               `json:"forms_cluster" doc:"Whether it forms, joins or upgrades the project's cluster's nodes, which a connected cluster's never are: a connected project's run of it is a 422 builtin_cluster_source_mismatch. Its runs target the cluster's servers alone, never a database server: a run that names one, or in a project whose servers are all database servers, is a 422 database_server."`
	ContentHash      string             `json:"content_hash" doc:"The SHA-256 of its content, in lower-case hex, which its runs record."`
	Parameters       []BuiltinParameter `json:"parameters" nullable:"false" doc:"Its parameters: the extra vars that a run may set, and nothing else, each of its type, which the master checks before the run starts."`
	ExtraPermissions []string           `json:"extra_permissions" nullable:"false" doc:"The project permissions that a run needs besides playbook_runs.execute."`
}

// BuiltinPlaybookOf returns b as the API lists it.
func BuiltinPlaybookOf(b builtins.Builtin) BuiltinPlaybook {
	out := BuiltinPlaybook{
		Key:              b.Key,
		Name:             b.Name,
		Description:      b.Description,
		FormsCluster:     b.FormsCluster,
		ContentHash:      b.ContentHash,
		Parameters:       make([]BuiltinParameter, len(b.Parameters)),
		ExtraPermissions: make([]string, len(b.ExtraPermissions)),
	}
	if b.ClusterType != "" {
		ct := string(b.ClusterType)
		out.ClusterType = &ct
	}
	for i, p := range b.Parameters {
		out.Parameters[i] = BuiltinParameterOf(p)
	}
	for i, p := range b.ExtraPermissions {
		out.ExtraPermissions[i] = string(p)
	}
	return out
}

// BuiltinPlaybookDetail is a built-in playbook as the API shows it alone:
// with its content.
type BuiltinPlaybookDetail struct {
	BuiltinPlaybook
	Content string `json:"content" doc:"The playbook, which a run copies, as it does a saved playbook's."`
}

type listBuiltinsOutput struct {
	Body api.Page[BuiltinPlaybook]
}

type builtinInput struct {
	Key string `path:"key" doc:"The built-in's key." example:"swarm-cluster"`
}

type builtinOutput struct {
	Body BuiltinPlaybookDetail
}

// RegisterBuiltins registers on a the operations of the built-in
// playbooks of r, which is nil when a serves no requests, as for the
// OpenAPI document.
func RegisterBuiltins(a *api.API, r *builtins.Registry) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-builtin-playbooks",
			Method:      http.MethodGet,
			Path:        BuiltinsPath,
			Summary:     "List the built-in playbooks",
			Description: "Lists the playbooks that come with the master, in the order of their keys, without their " +
				"content, in one page. A project runs one with POST /api/v1/projects/{project_id}/playbook-runs and " +
				"{\"builtin\": \"<key>\"}.",
			Tags: []string{"Playbook runs"},
		},
		Permission: api.Authenticated,
	}, func(context.Context, *struct{}) (*listBuiltinsOutput, error) {
		list := r.List()
		items := make([]BuiltinPlaybook, len(list))
		for i, b := range list {
			items[i] = BuiltinPlaybookOf(b)
		}
		return &listBuiltinsOutput{Body: api.Page[BuiltinPlaybook]{Items: items}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-builtin-playbook",
			Method:      http.MethodGet,
			Path:        BuiltinPath,
			Summary:     "Get a built-in playbook",
			Description: "Returns the built-in playbook, with its content. An unknown key is a 404 " +
				"builtin_playbook_not_found.",
			Tags:   []string{"Playbook runs"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: api.Authenticated,
	}, func(_ context.Context, in *builtinInput) (*builtinOutput, error) {
		b, err := r.Get(in.Key)
		if err != nil {
			return nil, err
		}
		return &builtinOutput{Body: BuiltinPlaybookDetail{BuiltinPlaybook: BuiltinPlaybookOf(b), Content: b.Content}}, nil
	})
}
