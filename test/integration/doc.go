// Package integration holds the tests that run the master and the worker in
// one process (DESIGN §12): the master's gateway and API, and the worker's
// connection manager and Swarm driver, against a fake Docker engine. Neither
// binary's packages may import the other's (DESIGN §3), so these tests live
// apart from both. test/e2e runs against the dev lab instead.
package integration
