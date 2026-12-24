package protocol

// DeployStack deploys a stack's Compose file on a manager, with docker
// stack deploy, and streams the command's output (DEP-03, P14). Its end
// comes once the services have converged, or the command has failed. A
// deploy that's cancelled, that reaches its deadline, or whose connection
// drops is stopped, and ends with cancelled or deadline_exceeded: it may
// leave the stack partly updated.
var DeployStack = Streaming[DeployStackRequest, DeployOutput, DeployEnd]{Name: CmdSwarmDeployStack}

// DeployStackRequest is the request of swarm.deploy_stack.
type DeployStackRequest struct {
	// Stack is the stack's name: its namespace in the cluster.
	Stack string `json:"stack"`
	// RevisionNumber and ContentHash name the revision that Compose is,
	// for the worker's logs.
	RevisionNumber int64  `json:"revision_number"`
	ContentHash    string `json:"content_hash"`
	// Compose is the file, at most 256 KiB, which reaches the command on
	// its stdin.
	Compose string `json:"compose"`
	// Env are the variables that Compose references, by name, with their
	// values: the command's environment, besides a few of the worker's
	// own.
	Env map[string]string `json:"env"`
	// Objects are the configs and secrets that Compose names as external,
	// which the worker creates unless they exist (DEP-04).
	Objects []DeployObject `json:"objects,omitempty"`
	// RegistryAuth are the credentials of the registries of the images,
	// which the command hands to the Swarm.
	RegistryAuth []RegistryAuth `json:"registry_auth,omitempty"`
}

// The kinds of a DeployObject.
const (
	ObjectConfig = "config"
	ObjectSecret = "secret"
)

// DeployObject is a Swarm config or secret of a deploy. Its name changes
// with its content, since Swarm's objects can't change: the same name has
// the same data.
type DeployObject struct {
	// Kind is ObjectConfig or ObjectSecret.
	Kind string `json:"kind"`
	// Key is the object's key in the file's configs or secrets.
	Key string `json:"key"`
	// Name is the object's name in the Swarm: <stack>_<key>_ and 12 hex
	// characters.
	Name string `json:"name"`
	// Label is the variable whose value a secret is, which masks it in
	// the output.
	Label string `json:"label,omitempty"`
	// Data is the content.
	Data []byte `json:"data"`
}

// RegistryAuth is the credential of a registry: its host as images name
// it, docker.io for Docker Hub.
type RegistryAuth struct {
	Host     string `json:"host"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// DeployOutput is an item of swarm.deploy_stack's stream: a piece of the
// command's output, stdout and stderr merged.
type DeployOutput struct {
	Text string `json:"text"`
}

// DeployEnd is the end of swarm.deploy_stack's stream: how the command
// exited. A non-zero exit code isn't an error of the command: the master
// decides what it means.
type DeployEnd struct {
	ExitCode int `json:"exit_code"`
	// RemovedObjects are the configs and secrets of older revisions that
	// a successful deploy removed.
	RemovedObjects []RemovedObject `json:"removed_objects,omitempty"`
}

// RemovedObject is a config or a secret that a deploy removed.
type RemovedObject struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// RemoveStack removes a stack from the cluster on a manager: its services,
// then its networks, then its configs and secrets, those with its
// namespace's label, waiting until each is gone, and streams what it does
// (DEP-06). It ends once nothing with the label is left. A removal that
// reaches its deadline ends with deadline_exceeded, which lists what's
// left. Volumes stay, as docker stack rm leaves them.
var RemoveStack = Streaming[RemoveStackRequest, DeployOutput, RemoveStackEnd]{Name: CmdSwarmRemoveStack}

// RemoveStackRequest is the request of swarm.remove_stack.
type RemoveStackRequest struct {
	// Stack is the stack's name: its namespace in the cluster.
	Stack string `json:"stack"`
}

// RemoveStackEnd is the end of swarm.remove_stack's stream: what it
// removed.
type RemoveStackEnd struct {
	Removed Removed `json:"removed"`
}

// Removed are the names of what a removal removed, by kind.
type Removed struct {
	Services []string `json:"services"`
	Networks []string `json:"networks"`
	Configs  []string `json:"configs"`
	Secrets  []string `json:"secrets"`
}
