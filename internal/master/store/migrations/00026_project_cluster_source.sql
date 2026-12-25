-- The source of a project's cluster (DESIGN §8.1, K8S-01): whether mylab
-- forms it on the project's servers, or connects one that exists already.
--
-- projects gains:
--   cluster_source  formed: mylab forms the cluster, with swarm-cluster or
--                   k3s-cluster, every Swarm project's, and the default;
--                   connected: a Kubernetes cluster that exists already,
--                   which K8S-11 connects. Set when the project is
--                   created, and never changed. A check keeps connected to
--                   Kubernetes projects
--
-- Every existing project's is formed: a new column with a default and a
-- check needs no rebuild of the table.

-- +goose Up
ALTER TABLE projects ADD COLUMN cluster_source TEXT NOT NULL DEFAULT 'formed'
    CHECK (cluster_source IN ('formed', 'connected') AND (cluster_source = 'formed' OR cluster_type = 'kubernetes'));
