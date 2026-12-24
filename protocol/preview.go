package protocol

// PreviewStack says what a deploy of a stack's file would do to the stack's
// services, networks, configs and secrets, and changes nothing (DEP-09): a
// query, on a manager with control available. The worker builds the
// services' specs that docker stack deploy would send, from the same file
// and variables as a deploy's, resolves each image's tag to the digest that
// its registry has now, and its platforms, which place the service, as the
// deploy would, and compares them with the services that run.
var PreviewStack = Unary[PreviewStackRequest, StackPreview]{Name: CmdSwarmPreviewStack}

// PreviewStackRequest is the request of swarm.preview_stack: a deploy's,
// without the data of its configs and secrets, which a preview needs only
// the names of.
type PreviewStackRequest struct {
	// Stack is the stack's name, as a deploy's.
	Stack string `json:"stack"`
	// Compose is the file, as the planner rewrote it for a deploy: its
	// configs and secrets are external, by their names.
	Compose string `json:"compose"`
	// Env are the values of the variables that the file interpolates, as a
	// deploy's: never a secret variable's.
	Env map[string]string `json:"env,omitempty"`
	// Objects are the configs and secrets that a deploy would create unless
	// they exist.
	Objects []PreviewObject `json:"objects,omitempty"`
	// RegistryAuth are the credentials of the images' registries, which
	// resolve their tags, as a deploy's do.
	RegistryAuth []RegistryAuth `json:"registry_auth,omitempty"`
}

// PreviewObject is a config or a secret that a deploy would create, by its
// name.
type PreviewObject struct {
	// Kind is config or secret.
	Kind string `json:"kind"`
	// Key is its key in the file, and Name its name in the Swarm.
	Key  string `json:"key"`
	Name string `json:"name"`
}

// The actions of a preview: what a deploy would do to a service, a network,
// a config or a secret.
const (
	PreviewCreate    = "create"
	PreviewUpdate    = "update"
	PreviewRemove    = "remove"
	PreviewUnchanged = "unchanged"
	// PreviewKeep is an object of an older revision that a deploy keeps,
	// since a service's previous spec uses it (DEP-08).
	PreviewKeep = "keep"
)

// Whether a service's tasks restart: Swarm replaces a task whose task
// template or endpoint changes, unless only its placement changed and its
// node still satisfies it.
const (
	RestartYes   = "yes"
	RestartNo    = "no"
	RestartMaybe = "maybe"
)

// StackPreview is the answer of swarm.preview_stack.
type StackPreview struct {
	// Services are the file's services, and the stack's that the file no
	// longer has, which --prune removes, by name.
	Services []ServicePreview `json:"services"`
	// Networks, Configs and Secrets are those that a deploy would create
	// or remove, or keep, by name.
	Networks []ObjectPreview `json:"networks"`
	Configs  []ObjectPreview `json:"configs"`
	Secrets  []ObjectPreview `json:"secrets"`
	// Warnings are what may make the deploy do something else, or fail,
	// such as an external network that doesn't exist, or a docker CLI of
	// another version than the worker's conversion; and each replicated
	// service with more than one replica that would update without
	// protection against a bad version (DEP-13).
	Warnings []string `json:"warnings"`
}

// ServicePreview is what a deploy would do to a service.
type ServicePreview struct {
	// Name is the service's name in the Swarm, <stack>_<service>.
	Name string `json:"name"`
	// Action is create, update, remove or unchanged.
	Action string `json:"action"`
	// Restart is whether its running tasks would be replaced: yes, no, or
	// maybe, where the worker can't tell.
	Restart string `json:"restart"`
	// Reasons say why they would, or may, restart.
	Reasons []string `json:"reasons"`
	// Changes are the fields that change, before and after, never a
	// value of the environment.
	Changes []FieldChange `json:"changes"`
	// Image is the service's image now and after, null for a service that
	// would be removed.
	Image *ImagePreview `json:"image"`
}

// FieldChange is a field of a service's spec that a deploy would change:
// image, environment (the names), environment_values (the names whose
// values change), mounts, configs, secrets, placement, ports, networks,
// resources, mode, labels, container_labels, update_config,
// rollback_config, or task_template for the rest of it. Before and After
// are its items, each as a line of text.
type FieldChange struct {
	Field  string   `json:"field"`
	Before []string `json:"before"`
	After  []string `json:"after"`
}

// ImagePreview is a service's image: the one that runs, and the one that
// the file's tag names now.
type ImagePreview struct {
	// Image is the file's image, interpolated, as written.
	Image string `json:"image"`
	// Running is the running spec's image, without its digest, and
	// RunningDigest the digest that it pins: null for a service that would
	// be created, and the digest null when it isn't pinned.
	Running       *string `json:"running"`
	RunningDigest *string `json:"running_digest"`
	// Digest is the digest that the registry has for the tag now, which the
	// deploy would pin; null when it couldn't be resolved, which Error says
	// why, or when the file pins one itself.
	Digest *string `json:"digest"`
	// TagMoved is whether the tag, the same as the running one, names
	// another digest now than the one that runs.
	TagMoved bool   `json:"tag_moved"`
	Error    string `json:"error,omitempty"`
}

// ObjectPreview is a network, a config or a secret that a deploy would
// create, remove, or keep.
type ObjectPreview struct {
	Name   string `json:"name"`
	Action string `json:"action"`
	// Reason says why, when that isn't plain, such as a config that a
	// service's previous spec uses.
	Reason string `json:"reason,omitempty"`
}
