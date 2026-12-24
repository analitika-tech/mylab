// Package worker is the root of the worker's packages (DESIGN §3): its
// configuration, stored credential and identity, registration, the
// connection to the master, command dispatch, the driver seam with its Swarm
// driver, and telemetry. Later tickets add them, and record each one in
// DESIGN §3.
//
// Nothing under it imports internal/master. depguard enforces this.
package worker
