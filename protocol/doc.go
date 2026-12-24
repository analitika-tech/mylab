// Package protocol is the master↔worker protocol v1 (DESIGN §9, P11): its
// version and subprotocol, the frames of its envelope and their validation,
// the error and close codes, the names of its commands and events, and the
// handshake's messages, hello and welcome, with the host's facts and the
// connection's limits. Package mux, below it, carries requests, streams and
// events over one connection, for both sides.
//
// Each command declares its payloads in one place, beside its name, as
// README.md explains, and each payload has golden files.
//
// It imports only the standard library and its own packages, so that it
// can't tie the master and the worker together. depguard enforces this.
package protocol
