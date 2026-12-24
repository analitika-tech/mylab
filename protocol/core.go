package protocol

// GetCapabilities asks a worker what it serves, and its host's facts, read
// fresh: a core command, which every worker serves (WRK-03).
var GetCapabilities = Unary[GetCapabilitiesRequest, Capabilities]{Name: CmdCoreGetCapabilities}

// GetCapabilitiesRequest is the request of core.get_capabilities: empty.
type GetCapabilitiesRequest struct{}

// Capabilities is the response of core.get_capabilities.
type Capabilities struct {
	WorkerVersion string `json:"worker_version"`
	// Capabilities are the commands that the worker serves, as its hello
	// says.
	Capabilities []string `json:"capabilities"`
	Facts        Facts    `json:"facts"`
}
