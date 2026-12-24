package rbac

import (
	"slices"
	"strings"

	"github.com/analitika-tech/myLab/internal/master/apperr"
)

// CodeEscalationDenied is the code of the error for a change to a user's
// roles that would let the actor give or take away more than they hold
// (DESIGN §7.3): granting or revoking a role that holds a permission that
// the actor lacks in the role's scope. A 403, whose details name each such
// role, at the location "role".
const CodeEscalationDenied = "escalation_denied"

// ErrLastOwner is a change that would leave a project without an owner:
// without an owner binding held by a user who isn't removed (DESIGN §7.3).
var ErrLastOwner = apperr.New(apperr.Conflict, "last_owner",
	"the change would leave the project without an owner: make another user an owner first")

// MayBindProject reports whether the user may grant the project role r in
// the project with the ID, or revoke it there, under the escalation rule
// of DESIGN §7.3: whether they hold every permission of r in the project.
// An admin holds them all in every project, and an owner in theirs. The
// rule also asks for members.manage in the project, which the caller
// checks (CheckProject).
func (e Effective) MayBindProject(projectID string, r Role) bool {
	return !slices.ContainsFunc(r.Permissions, func(p Permission) bool { return !e.HasProject(projectID, p) })
}

// MayBindPlatform reports whether the user may grant the platform role r,
// or revoke it, under the escalation rule of DESIGN §7.3: whether they hold
// every permission of r. An admin holds them all, restricted ones
// included, which no other role can hold: so only an admin may grant or
// revoke admin.
func (e Effective) MayBindPlatform(r Role) bool {
	return !slices.ContainsFunc(r.Permissions, func(p Permission) bool { return !e.HasPlatform(p) })
}

// EscalationDenied returns the escalation_denied error about the roles,
// given by name, that the actor may not grant or revoke. Its details name
// each role, in the order given.
func EscalationDenied(roleNames ...string) error {
	details := make([]apperr.Detail, len(roleNames))
	for i, name := range roleNames {
		details[i] = apperr.Detail{Location: "role", Message: name}
	}
	return apperr.New(apperr.Forbidden, CodeEscalationDenied,
		"granting or revoking a role requires every permission that it holds, and the caller lacks some of those of "+
			strings.Join(roleNames, ", ")).
		WithDetails(details...)
}
