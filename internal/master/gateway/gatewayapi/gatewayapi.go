// Package gatewayapi is the HTTP API of the gateway (DESIGN §9.1): the
// WebSocket that a worker connects to, which package gateway serves.
package gatewayapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/myLab/internal/master/api"
	"github.com/analitika-tech/myLab/internal/master/gateway"
	"github.com/analitika-tech/myLab/internal/master/ratelimit"
	"github.com/analitika-tech/myLab/protocol"
)

// ConnectPath is the path of a worker's connection.
const ConnectPath = api.BasePath + "/worker/connect"

// ConnectRateLimit limits the connection attempts of each worker, so that
// a worker that crashes in a loop can't flood the master.
var ConnectRateLimit = ratelimit.Limit{Count: 10, Per: time.Minute}

// RegisterGateway registers on a the operation that a worker connects
// with, which g serves. g is nil when a serves no requests, as for the
// OpenAPI document.
func RegisterGateway(a *api.API, g *gateway.Gateway) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "worker-connect",
			Method:      http.MethodGet,
			Path:        ConnectPath,
			Summary:     "Connect a worker",
			Description: "Upgrades the request, with a worker's credential as the bearer token, to the worker's " +
				"WebSocket, of the subprotocol " + protocol.Subprotocol + " (DESIGN §9): a credential that's " +
				"unknown or revoked never gets one, but a 401. A request with an Origin header, which browsers " +
				"send and workers don't, is a 403 origin_forbidden, and one without the subprotocol a 400 " +
				"subprotocol_required. Each worker may try 10 times a minute.\n\n" +
				"The worker sends hello within 10 s, or the connection closes with 1002. It closes with 4400 when " +
				"the worker doesn't speak protocol version 1, or is older than the oldest version that the master " +
				"accepts, and with 4403 when another active worker, in any project, has the host's Docker engine. " +
				"Otherwise the master answers welcome. A new connection of the worker closes the old one with " +
				"4009, revoking the worker or deleting its project closes it with 4003, and the master's shutdown " +
				"with 1001.",
			Tags: []string{"Worker"},
		},
		Permission: api.Worker,
		RateLimits: []api.RateLimit{{Limit: ConnectRateLimit, By: api.PerPrincipal}},
	}, func(context.Context, *struct{}) (*api.UpgradeOutput, error) {
		return api.Upgrade(protocol.Subprotocol, g.Serve), nil
	})
}
