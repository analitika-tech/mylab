package protocol

import "fmt"

// Version is the protocol's major version, which a frame's v carries.
const Version = 1

// Subprotocol is the WebSocket subprotocol of version 1, which both sides
// require (DESIGN §9.1).
const Subprotocol = "mylab.worker.v1"

// The close codes of a connection (DESIGN §9.1).
const (
	// CloseNormal ends a connection that's done.
	CloseNormal = 1000
	// CloseShuttingDown: the side that closes is shutting down.
	CloseShuttingDown = 1001
	// CloseProtocolError: the peer sent a frame that isn't valid, or
	// broke the protocol's rules, such as a stream frame without credit.
	CloseProtocolError = 1002
	// CloseUnsupportedData: the peer sent a binary message.
	CloseUnsupportedData = 1003
	// CloseUnauthorized: the worker's credential isn't valid.
	CloseUnauthorized = 4001
	// CloseRevoked: the worker was revoked.
	CloseRevoked = 4003
	// CloseReplaced: a new connection of the same worker replaced this
	// one.
	CloseReplaced = 4009
	// CloseIncompatibleVersion: the worker's version, or its protocol
	// version, isn't one that the master supports: re-run worker-install.
	CloseIncompatibleVersion = 4400
	// CloseForeignHost: the worker's host, by its Docker engine ID,
	// belongs to a worker of another project.
	CloseForeignHost = 4403
	// CloseInternalError: the side that closes failed.
	CloseInternalError = 4500
)

// The error codes of a response or a stream's end (DESIGN §9.3).
const (
	CodeBadRequest         = "bad_request"
	CodeUnsupportedCommand = "unsupported_command"
	CodeUnauthorized       = "unauthorized"
	CodeNotManager         = "not_manager"
	CodeNotFound           = "not_found"
	CodeConflict           = "conflict"
	CodeBusy               = "busy"
	CodeDeadlineExceeded   = "deadline_exceeded"
	CodeCancelled          = "cancelled"
	CodeDockerUnavailable  = "docker_unavailable"
	CodeDockerError        = "docker_error"
	// CodeDockerAccessDenied is a Docker engine whose socket refuses the
	// worker's user, which isn't in the group docker.
	CodeDockerAccessDenied = "docker_access_denied"
	CodeLimitExceeded      = "limit_exceeded"
	CodeInternal           = "internal"
	// CodeClusterUnavailable is a Kubernetes API server that doesn't
	// answer, or caches that haven't loaded yet (K8S-03).
	CodeClusterUnavailable = "cluster_unavailable"
	// CodeClusterForbidden is a request that the worker's Kubernetes
	// credentials may not make (K8S-03).
	CodeClusterForbidden = "cluster_forbidden"
	// CodeRolloutFailed is a deploy whose workload didn't come up, with
	// the pod's reason, such as ImagePullBackOff (K8S-06), or a stack's
	// deploy whose service's tasks keep failing (DEP-10).
	CodeRolloutFailed = "rollout_failed"
	// CodeRegistryError is an image's registry that refused, or couldn't
	// answer, the digest of a tag that a refresh resolves (K8S-09).
	CodeRegistryError = "registry_error"
	// CodeWorkerDisconnected fails the master's requests in flight when
	// the connection drops. Only the master makes it, locally: it's never
	// sent.
	CodeWorkerDisconnected = "worker_disconnected"
	// CodeWorkerUnavailable fails the master's calls to a worker that
	// isn't connected, at once. Only the master makes it, locally: it's
	// never sent.
	CodeWorkerUnavailable = "worker_unavailable"
)

// Error is the error of a response or a stream's end, and the error that
// the multiplexer returns for one.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Retryable reports whether the same request may succeed if it's sent
	// again, such as after busy.
	Retryable bool `json:"retryable"`
}

// Errorf returns an Error with the code, and the message that format and
// args make.
func Errorf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func (e *Error) Error() string {
	return e.Code + ": " + e.Message
}

// Is reports whether target is an *Error with the same code, so that
// errors.Is(err, &protocol.Error{Code: protocol.CodeBusy}) matches any busy
// error.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code
}
