package workers

import (
	"context"
	"errors"
	"fmt"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// ConnectDescription describes the join tokens that ConnectCluster mints.
const ConnectDescription = "labctl cluster connect"

// ErrClusterNotConnected is an operation of a connected cluster in a
// project whose cluster myLab forms (K8S-11).
var ErrClusterNotConnected = apperr.New(apperr.Validation, CodeClusterNotConnected,
	"the project's cluster isn't connected: myLab forms it, with its built-in, and runs no worker inside it")

// ConnectCluster mints the join token of labctl cluster connect, with which
// the workers inside the project's connected Kubernetes cluster register
// (K8S-11): it works for DefaultTokenTTL, for as many workers as use it,
// and the next connect or a disconnect revokes it. The token that the
// cluster held so far, replaces, if any, is revoked in the same
// transaction's wake: one that's gone already is fine. The caller needs
// join_tokens.manage; a project whose cluster isn't connected is
// ErrClusterNotConnected.
func (s *Service) ConnectCluster(ctx context.Context, projectID, replaces string) (JoinToken, secret.Value, error) {
	if err := s.rbac.CheckProject(ctx, rbac.JoinTokensManage, projectID); err != nil {
		return JoinToken{}, secret.Value{}, err
	}
	if err := s.checkConnected(ctx, projectID); err != nil {
		return JoinToken{}, secret.Value{}, err
	}
	jt, tok, err := s.CreateJoinToken(ctx, projectID, NewJoinToken{Description: ConnectDescription})
	if err != nil {
		return JoinToken{}, secret.Value{}, err
	}
	if replaces != "" && replaces != jt.ID {
		if err := s.RevokeJoinToken(ctx, projectID, replaces); err != nil && !errors.Is(err, ErrJoinTokenNotFound) {
			tok.Wipe()
			return JoinToken{}, secret.Value{}, err
		}
	}
	return jt, tok, nil
}

// DisconnectCluster revokes the project's workers inside its connected
// cluster, as disconnected, and returns their IDs (K8S-11): labctl cluster
// disconnect then removes them from the cluster. The caller needs
// workers.manage; a project whose cluster isn't connected is
// ErrClusterNotConnected.
func (s *Service) DisconnectCluster(ctx context.Context, projectID string) ([]string, error) {
	if err := s.rbac.CheckProject(ctx, rbac.WorkersManage, projectID); err != nil {
		return nil, err
	}
	if err := s.checkConnected(ctx, projectID); err != nil {
		return nil, err
	}
	by := request.FromContext(ctx).Principal.ID
	var revoked []string
	err := s.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		ids, err := q.InClusterWorkersOfProject(ctx, projectID)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := s.revoke(ctx, q, projectID, id, ReasonDisconnected, by, audit.Actor{}); err != nil {
				return err
			}
		}
		revoked = ids
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("workers: disconnect the cluster of the project %s: %w", projectID, err)
	}
	return revoked, nil
}

// checkConnected returns ErrClusterNotConnected unless the project's
// cluster is a connected Kubernetes cluster.
func (s *Service) checkConnected(ctx context.Context, projectID string) error {
	p, err := s.db.Read().GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	if p.ClusterType != "kubernetes" || p.ClusterSource != "connected" {
		return ErrClusterNotConnected
	}
	return nil
}
