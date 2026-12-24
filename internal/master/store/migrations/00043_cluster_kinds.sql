-- Cluster-scoped objects and CRDs (DESIGN §8.1, K8S-14, P41): a Kubernetes
-- project may deploy the cluster-scoped kinds that an admin allows it, as
-- an Argo CD AppProject's clusterResourceWhitelist, and a resource keeps
-- the CustomResourceDefinitions that its deploys left in the cluster, which
-- no deploy deletes, once its file no longer has them.
--
-- projects gains:
--   cluster_kinds  the cluster-scoped kinds that the project's resources
--                  may hold, as a JSON array of {group, kind}, sorted,
--                  each once, "*" matching any group or kind: empty, the
--                  default, allows none. Only an admin changes it
--
-- resource_objects gains:
--   missing        1 for a cluster-scoped object that the resource's
--                  deploys left in the cluster, which its latest revision
--                  no longer has, and no deploy deletes: a
--                  CustomResourceDefinition, whose deletion deletes every
--                  object of its kind. 0 for the latest revision's objects.
--                  The unique key keeps a missing object the resource's,
--                  until another resource of the project saves it, which
--                  takes it, or the resource's own revision has it again
-- A cluster-scoped object's namespace is ''.

-- +goose Up
ALTER TABLE projects ADD COLUMN cluster_kinds TEXT NOT NULL DEFAULT '[]'
    CHECK (json_valid(cluster_kinds) AND json_type(cluster_kinds) = 'array');

ALTER TABLE resource_objects ADD COLUMN missing INTEGER NOT NULL DEFAULT 0 CHECK (missing IN (0, 1));
