package gitops

import (
	"context"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
)

// RenameProject renames the project with the ID, as the tests' projects
// are "Project <n>".
func RenameProject(t *testing.T, db *store.DB, id, name string) {
	t.Helper()
	err := db.WriteTx(t.Context(), func(ctx context.Context, q *queries.Queries) error {
		p, err := q.GetProject(ctx, id)
		if err != nil {
			return err
		}
		_, err = q.UpdateProject(ctx, queries.UpdateProjectParams{
			ID: id, Name: name, Description: p.Description, ServerExec: &p.ServerExec, UpdatedAt: p.UpdatedAt, UpdatedBy: p.UpdatedBy,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// DeploySigner returns the repository's SSH key, as its syncs sign in.
func DeploySigner(t *testing.T, s *Service, id string) (ssh.Signer, error) {
	t.Helper()
	row, err := s.DB.Read().GetGitRepository(t.Context(), id)
	if err != nil {
		return nil, err
	}
	c, err := s.credentials(t.Context(), row)
	return c.Signer, err
}
