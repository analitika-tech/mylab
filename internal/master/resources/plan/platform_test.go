package plan_test

import (
	"context"
	"errors"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/platformvariables"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/resources/manifest"
	"github.com/analitika-tech/mylab/internal/master/resources/plan"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/protocol"
)

// projectFiles validates as the resources do, with the project's variables
// as the variables service finds them.
type projectFiles struct{ vars *variables.Service }

func (f projectFiles) Check(ctx context.Context, projectID, _, namespace, content string) (manifest.Report, error) {
	return manifest.Validate(content, manifest.Options{
		DefaultNamespace: namespace,
		Namespaces:       func() ([]string, error) { return []string{"shop"}, nil },
		Kinds:            func(names []string) (map[string]bool, error) { return f.vars.Kinds(ctx, projectID, names) },
	})
}

func (projectFiles) Namespaces(context.Context, string) ([]string, error) {
	return []string{"shop"}, nil
}

func (projectFiles) ClusterKinds(context.Context, string) ([]protocol.KubeGroupKind, error) {
	return nil, nil
}

// A platform variable of the platform playbooks (RES-10) doesn't exist for a
// Kubernetes resource: its deploy, which its preview and diff plan as well,
// is refused with variables_missing, and gets the project's own of the same
// name once the project has one.
func TestPlatformOnlyVariables(t *testing.T) {
	w := testworld.New(t)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, projects.New(w.DB, w.RBAC, w.Keyring, w.Audit), regs,
		sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit))
	platform := platformvariables.New(w.DB, w.RBAC, w.Keyring, w.Audit, vars)
	owner := w.User(t)
	p := w.Project(t, owner)
	if _, err := platform.Create(testworld.As(t.Context(), w.User(t, rbac.AdminRole)), platformvariables.NewVariable{
		NewVariable: variables.NewVariable{Name: "PP_TOKEN", Secret: true, Value: secret.FromString("the platform playbooks' token")},
		Scope:       variables.PlatformPlaybooks,
	}); err != nil {
		t.Fatal(err)
	}
	const content = "apiVersion: v1\nkind: Secret\nmetadata:\n  name: creds\nstringData:\n  token: \"${PP_TOKEN}\"\n"
	pl := plan.New(projectFiles{vars}, vars, regs, 0)
	in := plan.Target{ProjectID: p, ResourceID: "res1", Name: "creds", Namespace: "shop"}
	_, err := pl.Plan(t.Context(), in, 1, "hash", content)
	if ae, ok := errors.AsType[*apperr.Error](err); !ok || ae.Code != "variables_missing" || len(ae.Details) != 1 ||
		ae.Details[0].Message != "PP_TOKEN" {
		t.Errorf("a resource that uses the platform playbooks' token = %v, want variables_missing for PP_TOKEN", err)
	}

	if _, err := vars.Create(testworld.As(t.Context(), owner), p, variables.NewVariable{
		Name: "PP_TOKEN", Secret: true, Value: secret.FromString("the project's own token"),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := pl.Plan(t.Context(), in, 1, "hash", content)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Wipe()
	if len(got.VariablesUsed) != 1 || got.VariablesUsed[0].Scope != variables.ScopeProject {
		t.Errorf("the resource with the project's own used %+v", got.VariablesUsed)
	}
}
