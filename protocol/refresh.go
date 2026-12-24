package protocol

// RefreshService updates a service of a stack to the image that its tag
// names now, through the Engine API's service update, which resolves the
// tag to its digest as docker service update --image means to, and
// streams its progress (DEP-07). The worker takes the image from the
// service's com.docker.stack.image label, never from the request. Its
// items are a deploy's; its end says the service's image digest before
// and after, and whether it changed: unchanged when the tag still names
// the running image, and Swarm restarted nothing. An update that pauses
// or rolls back is docker_error.
var RefreshService = Streaming[RefreshServiceRequest, DeployOutput, RefreshServiceEnd]{Name: CmdSwarmRefreshService}

// RefreshServiceRequest is the request of swarm.refresh_service.
type RefreshServiceRequest struct {
	// ServiceID names the service by its ID, 25 lower-case letters and
	// digits, which the master resolved from its exact name.
	ServiceID string `json:"service_id"`
	// RegistryAuth are the credentials of the image's registry, as a
	// deploy's, which the update hands to the Swarm, as
	// --with-registry-auth does.
	RegistryAuth []RegistryAuth `json:"registry_auth,omitempty"`
}

// RefreshServiceEnd is the end of swarm.refresh_service.
type RefreshServiceEnd struct {
	// Image is the label's image, which the update set.
	Image string `json:"image"`
	// DigestBefore and DigestAfter are the digests that the service's
	// spec pinned before and after the update, as MON-04's image_digest:
	// null when it wasn't pinned.
	DigestBefore *string `json:"digest_before"`
	DigestAfter  *string `json:"digest_after"`
	// Changed is whether the digest changed.
	Changed bool `json:"changed"`
}
