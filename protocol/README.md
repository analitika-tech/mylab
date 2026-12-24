# Protocol v1

The master↔worker protocol ([DESIGN §9](../docs/DESIGN.md#9-worker-protocol-v1)), which both binaries share. It imports only the standard library and its own packages, which depguard enforces.

| Package | What it holds |
| --- | --- |
| `protocol` | the version and the subprotocol, the frames of the envelope and their validation, the error and close codes, the names of the commands and events, `hello`, `welcome`, the facts and the limits |
| `protocol/mux` | the multiplexer: calls, streams with credits, input, events and limits, over any `mux.Transport` |
| `protocol/mux/muxtest` | an in-memory pipe that connects two multiplexers in tests, and drops the connection on demand |

The WebSocket transport is `internal/platform/wsconn`, since it needs `github.com/coder/websocket`.

## Adding a command

A command's ticket (the last column of DESIGN §9.4) adds it in five steps.

1. **Payloads.** In a file of its namespace, such as `protocol/swarm.go`, declare the command's payload types beside its name: the request's, and the response's for a unary command, or the stream item's and the end's for a streaming one. Fields are `snake_case` in JSON, and never hold a Docker type: they're the protocol's own.

   ```go
   // ListNodes lists the swarm's nodes, on a manager.
   var ListNodes = Unary[ListNodesRequest, ListNodesResponse]{Name: CmdSwarmListNodes}

   type ListNodesRequest struct{}

   type ListNodesResponse struct {
       Nodes []Node `json:"nodes"`
   }
   ```

   A streaming command is a `Streaming[Req, Item, End]`. Within v1, a payload only gains optional fields: a receiver ignores fields that it doesn't know (DESIGN §9.6). A field that the master can't tell apart from none when an older worker leaves it out gets a `since` tag with the first worker version that sends it, `0.1.0-dev.N` for `main`'s build N until the first release, and the release's version after: `AddedFields` lists it, and the inventory then says why its value is unknown (INV-03).

2. **Name.** The name is in `commands.go`, namespaced by what serves it (`core.` for any worker, `swarm.` for the Swarm driver, `k8s.` for the Kubernetes driver), and in `Commands`, which a test keeps the same as DESIGN §9.4.

3. **Golden files.** Add a value of each payload to `golden` in `protocol_test.go`, and write its file with `go test ./protocol -run TestGolden -update`. Each file must round-trip: the value marshals to it byte for byte, and it unmarshals back to the value. Commit the files: a change to one is a change to the wire.

4. **Capability.** The worker advertises the command in `hello`'s `capabilities` once its driver serves it, and the master sends it only to a worker that does (DESIGN §11).

5. **Handler.** The worker registers its handler with `mux.Handle`, or `mux.HandleStream` for a streaming command, and the master calls it with `mux.Call`, or `mux.Open`, all with the declaration of step 1, so that both sides use the same types. A handler returns a `*protocol.Error` with the code of DESIGN §9.3 that fits, such as `not_manager`, which the master gets as it is: any other error is `internal`.

## The multiplexer's rules

- A call's `timeout_ms` is its context's deadline, and a call without one is refused. When the context ends first, the call sends `cancel` and returns at once, with `deadline_exceeded` or `cancelled`, which also match `context.DeadlineExceeded` and `context.Canceled`.
- The calling side has at most 64 calls in flight, streams included, the serving side's limit: a call beyond them waits for one to end, within its deadline, so a well-behaved master never makes a worker busy.
- A handler runs under the request's timeout, and is cancelled by `cancel` and when the connection drops. It stops counting toward the 64 before its answer is sent. Each request gets exactly one terminal frame: `deadline_exceeded` at the timeout, `cancelled` after a cancel, `internal` for a panic or a handler that returns nothing, `unsupported_command` for a command without a handler, and `busy`, which may be retried, beyond 64 requests in flight.
- A stream starts with 16 credits. The caller grants 8 more each time that it has read 8 items, and input works the same way the other way round. A stream frame without credit, a gap in `seq`, which counts from 1, more than 1,024 credits outstanding, a frame that isn't valid, and an unknown `type` close the connection with 1002.
- A frame over 1 MiB, and a stream item or input over 64 KiB, fail locally with `limit_exceeded`, and aren't sent.
- Frames for a request that ended, as after a cancel, are dropped. Events without a handler are dropped too, and logged at debug level.
- When the connection drops, every call in flight fails with `worker_disconnected`, which only the master makes, and every handler is cancelled.
- The master's gateway fails a call to a worker that isn't connected with `worker_unavailable`, at once, which only the master makes too, and one for a command that the worker didn't list in its `hello` with `unsupported_command`, without sending it.

## Testing

`go test -race ./protocol/...` runs the golden, validation and multiplexer tests: the multiplexer's run in `testing/synctest` bubbles, so that their timeouts take no time, and a goroutine left behind fails the test. `make fuzz` fuzzes the decoding of frames for 60s, as CI does.
