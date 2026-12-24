package sshkeys_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// The change hooks run in the order of their addition, once each change to
// a project's keys has committed: a key created, updated or deleted. The
// attempts that change nothing don't run them.
func TestChangeHooks(t *testing.T) {
	s, w, _ := newService(t)
	owner, viewer := w.User(t), w.User(t)
	p, other := w.Project(t, owner), w.Project(t, owner)
	w.Bind(t, p, viewer, rbac.ViewerRole)
	ctx, asViewer := testworld.As(t.Context(), owner), testworld.As(t.Context(), viewer)
	ptr := func(s string) *string { return &s }

	// Each hook records the project's keys as it finds them, which shows
	// that the change has committed.
	hooks := []string{"first", "second"}
	var calls []string
	for _, hook := range hooks {
		s.AddChangeHook(func(projectID string) {
			list, err := s.List(ctx, projectID, "", 10)
			if err != nil {
				t.Errorf("listing the keys in the %s hook: %v", hook, err)
			}
			var names []string
			for _, k := range list {
				names = append(names, k.Name)
			}
			calls = append(calls, fmt.Sprintf("%s %s [%s]", hook, projectID, strings.Join(names, " ")))
		})
	}

	var deploy sshkeys.Key
	for _, step := range []struct {
		what string
		do   func() error
		// refused is whether the step fails.
		refused bool
		// project is the project whose keys the step changes, and names
		// the names of its keys then, or "" when it changes nothing.
		project, names string
	}{
		{"a new key", func() (err error) {
			deploy, err = s.Create(ctx, p, sshkeys.NewKey{Name: "deploy", Generate: true})
			return err
		}, false, p, "deploy"},
		{"a new name", func() error {
			_, err := s.Update(ctx, p, deploy.ID, sshkeys.Update{Name: ptr("deploy-2")})
			return err
		}, false, p, "deploy-2"},
		{"a new description", func() error {
			_, err := s.Update(ctx, p, deploy.ID, sshkeys.Update{Description: ptr("Deploys.")})
			return err
		}, false, p, "deploy-2"},
		{"a key of another project", func() error {
			_, err := s.Create(ctx, other, sshkeys.NewKey{Name: "build", Generate: true})
			return err
		}, false, other, "build"},
		{"an update that changes nothing", func() error {
			_, err := s.Update(ctx, p, deploy.ID, sshkeys.Update{Name: ptr(" deploy-2 "), Description: ptr("Deploys.")})
			return err
		}, false, "", ""},
		{"an invalid update", func() error {
			_, err := s.Update(ctx, p, deploy.ID, sshkeys.Update{Name: ptr(" ")})
			return err
		}, true, "", ""},
		{"a viewer's update", func() error {
			_, err := s.Update(asViewer, p, deploy.ID, sshkeys.Update{Name: ptr("deploy-3")})
			return err
		}, true, "", ""},
		{"a key whose name is taken", func() error {
			_, err := s.Create(ctx, p, sshkeys.NewKey{Name: "deploy-2", Generate: true})
			return err
		}, true, "", ""},
		{"a key with two sources", func() error {
			_, err := s.Create(ctx, p, sshkeys.NewKey{
				Name: "two", Generate: true, PrivateKey: secret.New([]byte("not a key")),
			})
			return err
		}, true, "", ""},
		{"the deletion of a missing key", func() error { return s.Delete(ctx, p, ids.New()) }, true, "", ""},
		{"a viewer's deletion", func() error { return s.Delete(asViewer, p, deploy.ID) }, true, "", ""},
		{"a deletion", func() error { return s.Delete(ctx, p, deploy.ID) }, false, p, ""},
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
