package api

import (
	"context"
	"fmt"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/apperr"
)

// The cluster types that an operation may declare in x-cluster-type (K8S-01,
// DESIGN §5): the project endpoints that belong to one cluster type, which a
// project of any other type refuses. A bare-metal project's are its servers'
// containers (P45) and its CI jobs (P46); a database project has none of its
// own (P44), so an operation can't declare it. An operation
// that declares none is for every type, unless its service refuses a
// project without a cluster, as the cluster's health does.
const (
	ClusterSwarm      = "swarm"
	ClusterKubernetes = "kubernetes"
	ClusterBareMetal  = "bare-metal"
)

// clusterTypeExtension is the OpenAPI extension that declares the cluster
// type of the projects whose endpoint an operation is.
const clusterTypeExtension = "x-cluster-type"

// CodeClusterTypeMismatch is the code of a request to an endpoint of one
// cluster type in a project of another.
const CodeClusterTypeMismatch = "cluster_type_mismatch"

// ClusterTypes tell the API a project's cluster type, for the request's
// principal: the projects service's.
type ClusterTypes interface {
	// ProjectClusterType returns the cluster type of the project with the
	// ID, and whether the request's principal sees it. A project that
	// they don't see, or that doesn't exist, isn't an error: sees is
	// false, and the operation's own check answers its 404.
	ProjectClusterType(ctx context.Context, projectID string) (clusterType string, sees bool, err error)
}

// checkClusterType returns an error unless t is a cluster type that an
// operation on the path may declare: none, or one of the three for a project
// endpoint.
func checkClusterType(path, t string) error {
	switch t {
	case "":
		return nil
	case ClusterSwarm, ClusterKubernetes, ClusterBareMetal:
	default:
		return fmt.Errorf("the cluster type %q isn't %s, %s or %s", t, ClusterSwarm, ClusterKubernetes, ClusterBareMetal)
	}
	if !inProject(path) {
		return fmt.Errorf("only the operations under %s declare a cluster type", ProjectPath)
	}
	return nil
}

// errClusterTypeMismatch is the refusal of an endpoint of the cluster type
// want in a project of the cluster type got.
func errClusterTypeMismatch(want, got string) error {
	return apperr.New(apperr.Validation, CodeClusterTypeMismatch,
		fmt.Sprintf("the project's type is %s, and this endpoint is for %s projects", got, want)).
		WithDetails(apperr.Detail{Location: "path.project_id", Message: "is a " + got + " project, not a " + want + " one"})
}

// clusterType is the middleware that refuses an operation that declares a
// cluster type in a project of another one, with 422
// cluster_type_mismatch, before anything else of the operation runs. It
// asks only for a signed-in principal who sees the project: for anyone
// else, the operation's own checks answer, so that the refusal never tells
// who doesn't see a project that it exists, nor of what type it is. A
// public operation, whose token is its check, isn't refused here.
func (a *API) clusterType(ctx huma.Context, next func(huma.Context)) {
	oc := opConfigOf(ctx.Operation())
	if oc == nil || oc.clusterType == "" || a.cfg.ClusterTypes == nil || oc.permission == Public {
		next(ctx)
		return
	}
	projectID := ctx.Param("project_id")
	if projectID == "" {
		next(ctx)
		return
	}
	got, sees, err := a.cfg.ClusterTypes.ProjectClusterType(ctx.Context(), projectID)
	if err != nil {
		writeHumaProblem(ctx, toProblem(err))
		return
	}
	if sees && got != oc.clusterType {
		writeHumaProblem(ctx, toProblem(errClusterTypeMismatch(oc.clusterType, got)))
		return
	}
	next(ctx)
}
