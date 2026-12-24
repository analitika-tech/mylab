// Package master is the root of the master's packages (DESIGN §3): storage,
// accounts and authorization, the project resources, playbook runs, the
// workers' gateway, cluster operations and the HTTP API. Later tickets add
// them, and record each one in DESIGN §3.
//
// Nothing under it imports internal/worker or a Docker client library:
// only workers talk to Docker. depguard enforces this.
package master
