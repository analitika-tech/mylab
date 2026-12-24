// Package membersapi is the HTTP API of the members of the projects
// (DESIGN §5, §7.3): their operations, which package members serves.
package membersapi

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/members"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/users"
)

// The paths of the operations.
const (
	// MembersPath is the path of a project's members.
	MembersPath = api.ProjectPath + "/members"
	// MemberPath is the path of a member of a project.
	MemberPath = MembersPath + "/{user_id}"
)

// Member is a member of a project as the API shows it.
type Member struct {
	UserID      string       `json:"user_id" doc:"The user's ID."`
	Email       string       `json:"email" doc:"The user's email address."`
	DisplayName string       `json:"display_name" doc:"The user's display name."`
	Status      users.Status `json:"status" enum:"active,disabled,removed" doc:"The user's status: active, disabled, who can't sign in until they're enabled again, or removed."`
	Roles       []MemberRole `json:"roles" nullable:"false" doc:"The roles that the user holds in the project, sorted by name."`
}

// MemberRole is a role that a member holds.
type MemberRole struct {
	ID   string `json:"id" doc:"The role's ID."`
	Name string `json:"name" doc:"The role's name."`
}

// MemberOf returns m as the API shows it.
func MemberOf(m members.Member) Member {
	roles := make([]MemberRole, len(m.Roles))
	for i, r := range m.Roles {
		roles[i] = MemberRole(r)
	}
	return Member{UserID: m.UserID, Email: m.Email, DisplayName: m.DisplayName, Status: m.Status, Roles: roles}
}

// SetMemberRolesRequest is the body of PUT
// /api/v1/projects/{project_id}/members/{user_id}.
type SetMemberRolesRequest struct {
	RoleIDs []string `json:"role_ids" nullable:"false" minItems:"1" maxItems:"100" uniqueItems:"true" doc:"The IDs of the project roles that the user holds in the project from now on, each once: 1 to 100. A platform role is a 422 role_scope_mismatch, and an ID that isn't a role's a 404 role_not_found."`
}

type listMembersInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	api.ListParams
}

type listMembersOutput struct {
	Body api.Page[Member]
}

type setMemberRolesInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	UserID    string `path:"user_id" doc:"The user's ID."`
	Body      SetMemberRolesRequest
}

type memberOutput struct {
	Body Member
}

type removeMemberInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	UserID    string `path:"user_id" doc:"The user's ID."`
}

// rules is what the descriptions of the changes say about their rules.
const rules = "The signed-in user must hold, in the project, every permission of each role that the change grants " +
	"or revokes, or the change is a 403 escalation_denied, whose errors name those roles. A change that would " +
	"leave the project without an owner is a 409 last_owner. Users change their own roles under the same rules. " +
	"The change applies from the user's next request."

// RegisterMembers registers on a the operations of the members of the
// projects, which s serves. s is nil when a serves no requests, as for the
// OpenAPI document.
func RegisterMembers(a *api.API, s *members.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-members",
			Method:      http.MethodGet,
			Path:        MembersPath,
			Summary:     "List a project's members",
			Description: "Lists the users who hold a role in the project, with those roles, in the order of their IDs.",
			Tags:        []string{"Members"},
			Errors:      []int{http.StatusNotFound},
		},
		Permission: string(rbac.MembersRead),
	}, func(ctx context.Context, in *listMembersInput) (*listMembersOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]Member, len(list))
		for i, m := range list {
			items[i] = MemberOf(m)
		}
		return &listMembersOutput{Body: api.NewPage(items, in.Limit, func(m Member) string { return m.UserID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "set-member-roles",
			Method:      http.MethodPut,
			Path:        MemberPath,
			Summary:     "Set a member's roles",
			Description: "Sets the roles that the user holds in the project, which makes a user who holds none a " +
				"member. The user must be active: a disabled one is a 409 user_not_active, and one who doesn't " +
				"exist, or was removed, a 404 user_not_found. " + rules,
			Tags:   []string{"Members"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.MembersManage),
	}, func(ctx context.Context, in *setMemberRolesInput) (*memberOutput, error) {
		m, err := s.SetRoles(ctx, in.ProjectID, in.UserID, in.Body.RoleIDs)
		if err != nil {
			return nil, err
		}
		return &memberOutput{Body: MemberOf(m)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "remove-member",
			Method:      http.MethodDelete,
			Path:        MemberPath,
			Summary:     "Remove a member",
			Description: "Revokes every role that the user holds in the project. A user who holds none there is a 404 " +
				"member_not_found. " + rules,
			Tags:   []string{"Members"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.MembersManage),
	}, func(ctx context.Context, in *removeMemberInput) (*struct{}, error) {
		if err := s.Remove(ctx, in.ProjectID, in.UserID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
}
