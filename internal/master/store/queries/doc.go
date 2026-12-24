// Package queries holds the master's SQL queries, one file per resource,
// and the code that sqlc generates from them (DESIGN §8). Run "make
// generate" after changing a query or a migration.
//
// A query that touches a project table filters it on project_id, or says
// why it doesn't in a "-- unscoped: <reason>" comment. A test in the store
// package checks every query (DESIGN §3).
//
// The store hands out the queries: DB.Read for reads, and DB.WriteTx for
// writes, which run in a transaction.
package queries
