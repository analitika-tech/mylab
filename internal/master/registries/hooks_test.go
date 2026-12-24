package registries_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/testworld"
)

// The change hooks run in the order of their addition, once each change to
// a project's registries has committed: a registry created, updated or
// deleted. The attempts that change nothing don't run them.
func TestChangeHooks(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer := w.User(t), w.User(t)
	p, other := w.Project(t, owner), w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	ctx, asViewer := testworld.As(t.Context(), owner), testworld.As(t.Context(), viewer)

	// Each hook records the project's registries as it finds them, which
	// shows that the change has committed.
	hooks := []string{"first", "second"}
	var calls []string
	for _, hook := range hooks {
		s.AddChangeHook(func(projectID string) {
			list, err := s.List(ctx, projectID, "", 10)
			if err != nil {
				t.Errorf("listing the registries in the %s hook: %v", hook, err)
			}
			var names []string
			for _, r := range list {
				names = append(names, r.Name)
			}
			calls = append(calls, fmt.Sprintf("%s %s [%s]", hook, projectID, strings.Join(names, " ")))
		})
	}

	var lab registries.Registry
	for _, step := range []struct {
		what string
		do   func() error
		// refused is whether the step fails.
		refused bool
		// project is the project whose registries the step changes, and
		// names the names of its registries then, or "" when it changes
		// nothing.
		project, names string
	}{
		{"a new registry", func() (err error) {
			lab, err = s.Create(ctx, p, registries.NewRegistry{
				Name: "lab", URL: "http://registry:5000", Username: "lab", Password: password("password one"),
			})
			return err
		}, false, p, "lab"},
		{"a new name", func() error {
			_, err := s.Update(ctx, p, lab.ID, registries.Update{Name: ptr("lab-2")})
			return err
		}, false, p, "lab-2"},
		{"a new password", func() error {
			_, err := s.Update(ctx, p, lab.ID, registries.Update{Password: password("password two")})
			return err
		}, false, p, "lab-2"},
		{"a registry of another project", func() error {
			_, err := s.Create(ctx, other, registries.NewRegistry{
				Name: "hub", URL: "docker.io", Username: "lab", Password: password("password three"),
			})
			return err
		}, false, other, "hub"},
		{"an update that changes nothing", func() error {
			_, err := s.Update(ctx, p, lab.ID, registries.Update{
				Name: ptr("lab-2"), Description: ptr(""), Username: ptr("lab"),
			})
			return err
		}, false, "", ""},
		{"an invalid update", func() error {
			_, err := s.Update(ctx, p, lab.ID, registries.Update{Name: ptr(" ")})
			return err
		}, true, "", ""},
		{"a viewer's update", func() error {
			_, err := s.Update(asViewer, p, lab.ID, registries.Update{Name: ptr("lab-3")})
			return err
		}, true, "", ""},
		{"a registry whose name is taken", func() error {
			_, err := s.Create(ctx, p, registries.NewRegistry{
				Name: "lab-2", URL: "ghcr.io", Username: "lab", Password: password("password four"),
			})
			return err
		}, true, "", ""},
		{"the deletion of a missing registry", func() error { return s.Delete(ctx, p, ids.New()) }, true, "", ""},
		{"a viewer's deletion", func() error { return s.Delete(asViewer, p, lab.ID) }, true, "", ""},
		{"a deletion", func() error { return s.Delete(ctx, p, lab.ID) }, false, p, ""},
	} {
		calls = nil
		if err := step.do(); (err != nil) != step.refused {
			t.Errorf("%s: %v, want it refused %t", step.what, err, step.refused)
		}
		want := []string{}
		if step.project != "" {
			for _, hook := range hooks {
				want = append(want, fmt.Sprintf("%s %s [%s]", hook, step.project, step.names))
			}
		}
		if calls == nil {
			calls = []string{}
		}
		if !slices.Equal(calls, want) {
			t.Errorf("after %s, the hooks ran with %q, want %q", step.what, calls, want)
		}
	}
}
