package api

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/analitika-tech/myLab/internal/master/httpserver"
)

// The codes of the problems that refuse an upgrade.
const (
	// CodeOriginForbidden refuses a request with an Origin header, which
	// browsers send: the operations that upgrade serve programs, which
	// don't, and a browser's page must not reach them with its user's
	// cookies or the network's trust.
	CodeOriginForbidden = "origin_forbidden"
	// CodeSubprotocolRequired refuses a request that doesn't offer the
	// operation's WebSocket subprotocol.
	CodeSubprotocolRequired = "subprotocol_required"
)

// UpgradeOutput is the output of an operation that switches the
// connection to the WebSocket protocol, which Upgrade makes. Register
// documents its response as a 101.
type UpgradeOutput struct {
	Body func(huma.Context)
}

// Upgrade returns the output that hands the request to serve, which
// upgrades its connection to a WebSocket of the subprotocol, such as with
// wsconn.Accept, and serves it until it ends. Before that, it answers a
// request with an Origin header with a 403 origin_forbidden, and one that
// doesn't offer the subprotocol in Sec-WebSocket-Protocol with a 400
// subprotocol_required.
//
// serve's context is the request's, with its principal, and ends when the
// master shuts down (httpserver.StreamContext). The handler checks the rest
// of what the request needs before it returns the output.
func Upgrade(subprotocol string, serve func(ctx context.Context, w http.ResponseWriter, r *http.Request)) *UpgradeOutput {
	return &UpgradeOutput{Body: func(hctx huma.Context) {
		r, w := humago.Unwrap(hctx)
		switch {
		case r.Header.Get("Origin") != "":
			writeHumaProblem(hctx, newProblem(http.StatusForbidden, CodeOriginForbidden,
				"a request with an Origin header, as browsers send, can't connect", ""))
			return
		case !offers(r.Header, subprotocol):
			writeHumaProblem(hctx, newProblem(http.StatusBadRequest, CodeSubprotocolRequired,
				"the WebSocket subprotocol "+subprotocol+" is required, in Sec-WebSocket-Protocol", ""))
			return
		}
		ctx, release := httpserver.StreamContext(r)
		defer release()
		serve(ctx, w, r.WithContext(ctx))
	}}
}

// UpgradeChecked returns the output that hands the request to serve, as
// Upgrade does, for an operation that browsers may open, such as a
// container session (SES-02): its handler has checked the request's Origin
// against the master's own and the allowed ones, and that the request
// offers the subprotocol (CheckSubprotocol), in the order that it needs.
func UpgradeChecked(serve func(ctx context.Context, w http.ResponseWriter, r *http.Request)) *UpgradeOutput {
	return &UpgradeOutput{Body: func(hctx huma.Context) {
		r, w := humago.Unwrap(hctx)
		ctx, release := httpserver.StreamContext(r)
		defer release()
		serve(ctx, w, r.WithContext(ctx))
	}}
}

// CheckSubprotocol returns the 400 subprotocol_required of a request whose
// Sec-WebSocket-Protocol header, protocols, doesn't offer the subprotocol,
// for an operation whose output is UpgradeChecked's.
func CheckSubprotocol(protocols, subprotocol string) error {
	for p := range strings.SplitSeq(protocols, ",") {
		if strings.TrimSpace(p) == subprotocol {
			return nil
		}
	}
	return newProblem(http.StatusBadRequest, CodeSubprotocolRequired,
		"the WebSocket subprotocol "+subprotocol+" is required, in Sec-WebSocket-Protocol", "")
}

// offers reports whether the request offers the subprotocol, in any of its
// Sec-WebSocket-Protocol headers.
func offers(h http.Header, subprotocol string) bool {
	for _, v := range h.Values("Sec-WebSocket-Protocol") {
		for p := range strings.SplitSeq(v, ",") {
			if strings.TrimSpace(p) == subprotocol {
				return true
			}
		}
	}
	return false
}

// documentUpgrade documents an upgrade operation's response as a 101, and
// the 400 and the 403 that Upgrade may answer with.
func documentUpgrade(op *huma.Operation) {
	op.DefaultStatus = http.StatusSwitchingProtocols
	op.Responses = maps.Clone(op.Responses)
	if op.Responses == nil {
		op.Responses = map[string]*huma.Response{}
	}
	op.Responses[strconv.Itoa(http.StatusSwitchingProtocols)] = &huma.Response{
		Description: "Switching Protocols: the connection is a WebSocket of the subprotocol that the operation's " +
			"description names, from now on.",
	}
	op.Errors = append(slices.Clip(op.Errors), http.StatusBadRequest, http.StatusForbidden)
}
