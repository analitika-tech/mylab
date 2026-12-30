package web

import (
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The messages of the 403 pages of the servers' pages, which say what each
// takes.
const (
	serversNotAllowed       = "Seeing the project's servers requires the permission servers.read."
	addServerNotAllowed     = "Adding a server requires the permission servers.create."
	addServerNeedsKeys      = "Adding a server requires the permission ssh_keys.read too: its form lists the project's SSH keys, to choose the one that the master signs in with."
	updateServerNotAllowed  = "Changing a server requires the permission servers.update."
	acceptHostKeyNotAllowed = "Accepting a server's new host key requires the permission servers.update."
	deleteServerNotAllowed  = "Deleting a server requires the permission servers.delete."
)

// The cluster roles of a server: in the project's cluster, or a database
// server's, which is in no cluster (RES-09).
const (
	clusterRoleWorker   = "worker"
	clusterRoleManager  = "manager"
	clusterRoleDatabase = "database"
)

// The codes of the errors of a probe or a ping that failed.
const (
	probeUnreachable    = "unreachable"
	probeTimeout        = "timeout"
	probeAuthFailed     = "auth_failed"
	probeHostKeyChanged = "host_key_changed"
	probeCommandFailed  = "command_failed"
)

// deleteServerWarning says what deleting a server does, on its page and on
// the form that deletes it.
const deleteServerWarning = "The master forgets the server and its pinned host key, and no longer manages it. " +
	"Its node stays in the project's cluster until a playbook removes it. It can't be undone."

// deleteWarning is deleteServerWarning, or, in a project without a cluster
// (P44), what deleting a server does there.
func (p apiProject) deleteWarning() string {
	if p.hasCluster() {
		return deleteServerWarning
	}
	return "The master forgets the server and its pinned host key, and no longer manages it. What runs on it " +
		"stays as it is. It can't be undone."
}

// roleTerm labels a server's cluster role: "Role" in a project without a
// cluster.
func (p apiProject) roleTerm() string { return roleTerm(p.ClusterType) }

func roleTerm(clusterType string) string {
	if (apiProject{ClusterType: clusterType}).hasCluster() {
		return "Cluster role"
	}
	return "Role"
}

// The limits of a server's fields that the UI checks or explains itself.
const (
	// defaultSSHPort is the port of a server whose form's Port is empty.
	defaultSSHPort = 22
	// maxServerDescription is the most characters that a server's
	// description may have.
	maxServerDescription = 10000
)

// dnsLabel is a server's name: 1 to 63 lowercase letters, digits and
// hyphens, without a hyphen first or last, as the API takes it.
var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// apiServer is a server of a project, which the master manages over SSH, as
// the API returns it. The UI leaves out who created and last changed it:
// they're user IDs, which only the holders of users.read can look up.
type apiServer struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Description is "" for none.
	Description string `json:"description"`
	// Address is an IP address, in its canonical form, or a DNS name, in
	// lower case, and Port the SSH port.
	Address string `json:"address"`
	Port    int    `json:"port"`
	// SSHUser is the user that the master signs in as, with the project's
	// SSH key whose ID is SSHKeyID.
	SSHUser  string `json:"ssh_user"`
	SSHKeyID string `json:"ssh_key_id"`
	// ClusterRole is manager, worker or database.
	ClusterRole string `json:"cluster_role"`
	// HostKey is the pinned host key: the master refuses a server that
	// presents another one. PendingHostKey is the other one that a
	// connection saw, and refused, which waits for someone to check it and
	// accept it, or nil.
	HostKey        apiHostKey         `json:"host_key"`
	PendingHostKey *apiPendingHostKey `json:"pending_host_key"`
	CreatedAt      time.Time          `json:"created_at"`
	// UpdatedAt is when the server's fields, or its pinned host key, last
	// changed.
	UpdatedAt time.Time `json:"updated_at"`
	// Notes are the notes that reference it, which its get shows (NOTE-03).
	Notes []apiLinkedNote `json:"notes"`
}

// apiHostKey is a server's host key: its type, as SSH names it, such as
// ssh-ed25519, and its SHA-256 fingerprint, as ssh-keygen -l prints it.
type apiHostKey struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
}

// apiPendingHostKey is the host key that a connection to a server saw
// instead of the pinned one, and when it first did.
type apiPendingHostKey struct {
	Type        string    `json:"type"`
	Fingerprint string    `json:"fingerprint"`
	SeenAt      time.Time `json:"seen_at"`
}

// apiProbeResult is how a probe, or a ping, of a server went: the server's
// host name and architecture, which hostname && uname -m printed, and the
// host key that it presented, unless the connection didn't get that far;
// how long it took; and why it failed, or nil. The API answers a probe
// that failed with a 200 too.
type apiProbeResult struct {
	OK bool `json:"ok"`
	// Hostname and Arch are "" unless OK.
	Hostname  string         `json:"hostname"`
	Arch      string         `json:"arch"`
	HostKey   *apiHostKey    `json:"host_key"`
	LatencyMS int64          `json:"latency_ms"`
	Error     *apiProbeError `json:"error"`
}

// apiProbeError is why a probe or a ping failed: its code, such as
// unreachable, and what failed, for people.
type apiProbeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// probeRequest is the body of POST /projects/{id}/servers/probe: how the
// master reaches the server.
type probeRequest struct {
	Address  string `json:"address"`
	Port     int    `json:"port"`
	SSHUser  string `json:"ssh_user"`
	SSHKeyID string `json:"ssh_key_id"`
}

// serverRequest is the body of POST /projects/{id}/servers, which probes
// the server, and pins its host key if it has the fingerprint
// ExpectedHostKeyFingerprint, and of PATCH
// /projects/{id}/servers/{server_id}, which the UI sends whole, without a
// fingerprint: the API probes the server only when its connection changes,
// and pins the key that it sees after a change of its address or port.
type serverRequest struct {
	Name                       string `json:"name"`
	Description                string `json:"description"`
	Address                    string `json:"address"`
	Port                       int    `json:"port"`
	SSHUser                    string `json:"ssh_user"`
	SSHKeyID                   string `json:"ssh_key_id"`
	ClusterRole                string `json:"cluster_role"`
	ExpectedHostKeyFingerprint string `json:"expected_host_key_fingerprint,omitempty"`
}

// acceptHostKeyRequest is the body of POST
// /projects/{id}/servers/{server_id}/host-key/accept: the fingerprint of
// the pending host key, which someone checked on the server.
type acceptHostKeyRequest struct {
	Fingerprint string `json:"fingerprint"`
}

// serversPath returns the path of the project's servers, below which are
// their pages, and serverPath that of the page of the server with id.
func (p apiProject) serversPath() string { return projectPath(p.ID) + "/servers" }
func (p apiProject) serverPath(id string) string {
	return p.serversPath() + "/" + url.PathEscape(id)
}

// probePath returns the path that step 1 of Add server posts to, which
// probes the server.
func (p apiProject) probePath() string { return p.serversPath() + "/probe" }

// newServerPath returns the path of step 1 of Add server, with the fields
// of c that are set, which fill it in.
func (p apiProject) newServerPath(c connection) string {
	q := url.Values{}
	for name, value := range map[string]string{
		"address": c.address, "port": c.port, "ssh_user": c.sshUser, "ssh_key_id": c.sshKeyID,
	} {
		if value != "" {
			q.Set(name, value)
		}
	}
	if len(q) == 0 {
		return p.serversPath() + "/new"
	}
	return p.serversPath() + "/new?" + q.Encode()
}

// apiServersPath returns the path, in the API, of the servers of the
// project with id, and apiServerPath that of its server with serverID.
func apiServersPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/servers"
}

func apiServerPath(projectID, serverID string) string {
	return apiServersPath(projectID) + "/" + url.PathEscape(serverID)
}

// servers returns the servers of the project with id, in the order of
// their IDs, which is the order that they were added in.
func (c *apiClient) servers(projectID string) ([]apiServer, error) {
	return listAll[apiServer](c, apiServersPath(projectID))
}

// server returns the server with serverID of the project with projectID.
// One that doesn't exist, or that's another project's, is a 404
// server_not_found.
func (c *apiClient) server(projectID, serverID string) (apiServer, error) {
	var srv apiServer
	err := c.call(http.MethodGet, apiServerPath(projectID, serverID), nil, &srv)
	return srv, err
}

// probeServer connects to a server, signs in, and runs hostname && uname
// -m, as adding it would, and returns how it went, with the host key that
// the server presented. It saves nothing.
func (c *apiClient) probeServer(projectID string, in probeRequest) (apiProbeResult, error) {
	var res apiProbeResult
	err := c.call(http.MethodPost, apiServersPath(projectID)+"/probe", in, &res)
	return res, err
}

// createServer adds a server to the project with projectID, once a probe
// of it succeeds, with its host key pinned.
func (c *apiClient) createServer(projectID string, in serverRequest) (apiServer, error) {
	var srv apiServer
	err := c.call(http.MethodPost, apiServersPath(projectID), in, &srv)
	return srv, err
}

// updateServer changes the server with serverID of the project with
// projectID.
func (c *apiClient) updateServer(projectID, serverID string, in serverRequest) error {
	return c.call(http.MethodPatch, apiServerPath(projectID, serverID), in, nil)
}

// deleteServer deletes the server with serverID of the project with
// projectID.
func (c *apiClient) deleteServer(projectID, serverID string) error {
	return c.call(http.MethodDelete, apiServerPath(projectID, serverID), nil, nil)
}

// pingServer connects to the server with serverID of the project with
// projectID, accepting only its pinned host key, signs in, and runs
// hostname && uname -m. A server that presents another host key has it
// recorded as its pending key.
func (c *apiClient) pingServer(projectID, serverID string) (apiProbeResult, error) {
	var res apiProbeResult
	err := c.call(http.MethodPost, apiServerPath(projectID, serverID)+"/ping", nil, &res)
	return res, err
}

// acceptHostKey pins the pending host key of the server with serverID of
// the project with projectID, which must have fingerprint.
func (c *apiClient) acceptHostKey(projectID, serverID, fingerprint string) error {
	in := acceptHostKeyRequest{Fingerprint: fingerprint}
	return c.call(http.MethodPost, apiServerPath(projectID, serverID)+"/host-key/accept", in, nil)
}

// clusterRoleLabel names a cluster role in a cluster of the type, such as
// worker: "Worker" in a Docker Swarm, and "Agent" in a Kubernetes cluster,
// whose manager is a "Control plane" node (K8S-01); and a database server's,
// in either, "Database" (RES-09). In a bare-metal project (P44), whose
// servers are in no cluster, a worker is "Standard".
func clusterRoleLabel(clusterType, role string) string {
	switch {
	case role == clusterRoleDatabase:
		return "Database"
	case role == clusterRoleManager && clusterType == clusterKubernetes:
		return "Control plane"
	case role == clusterRoleWorker && clusterType == clusterKubernetes:
		return "Agent"
	case role == clusterRoleWorker && clusterType == typeBareMetal:
		return "Standard"
	case role == clusterRoleManager:
		return "Manager"
	case role == clusterRoleWorker:
		return "Worker"
	}
	return role
}

// hostPort returns where the master connects to: address:port, with an
// IPv6 address in brackets.
func hostPort(address string, port int) string {
	return net.JoinHostPort(address, strconv.Itoa(port))
}

// checkCommand returns the command that prints, on a server, the
// fingerprint of its host key of keyType, from the key's usual file, so
// that someone can check it against the one that the master saw.
func checkCommand(keyType string) string {
	file := "ssh_host_ed25519_key.pub"
	switch keyType {
	case keyTypeECDSAP256, keyTypeECDSAP384, keyTypeECDSAP521:
		file = "ssh_host_ecdsa_key.pub"
	case keyTypeRSA:
		file = "ssh_host_rsa_key.pub"
	}
	return "ssh-keygen -lf /etc/ssh/" + file
}

// nameFromHostname returns the name that step 2 of Add server suggests for
// a server whose host name is hostname: its first label, in lower case, if
// that's a valid name, or "".
func nameFromHostname(hostname string) string {
	label, _, _ := strings.Cut(hostname, ".")
	label = strings.ToLower(label)
	if !dnsLabel.MatchString(label) {
		return ""
	}
	return label
}

// connection is how the master reaches a server, as a form has it: the
// port as it was typed.
type connection struct {
	address, port, sshUser, sshKeyID string
}

// connectionOf returns the connection that form posted, without the
// spaces around the address, the port and the user, which a paste may
// bring.
func connectionOf(form url.Values) connection {
	return connection{
		address:  strings.TrimSpace(form.Get("address")),
		port:     strings.TrimSpace(form.Get("port")),
		sshUser:  strings.TrimSpace(form.Get("ssh_user")),
		sshKeyID: form.Get("ssh_key_id"),
	}
}

// connectionOfServer returns srv's connection.
func connectionOfServer(srv apiServer) connection {
	return connection{address: srv.Address, port: strconv.Itoa(srv.Port), sshUser: srv.SSHUser, sshKeyID: srv.SSHKeyID}
}

// portError is the error of a Port that isn't one.
const portError = "Port must be a number from 1 to 65535."

// portOf returns the port that a form's Port has, defaultSSHPort if it's
// empty, and whether it's a port.
func portOf(s string) (int, bool) {
	if s == "" {
		return defaultSSHPort, true
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0, false
	}
	return n, true
}

// serverForm is the form of a server, or a part of it: step 1 of Add
// server has how the master reaches the server, step 2 what the server is,
// and a server's page has both.
type serverForm struct {
	// action is the path that the form posts to.
	action                 string
	address, port, sshUser formField
	sshKey                 selectField
	// keyFixed says that the viewer can't see the project's SSH keys, to
	// choose from: the form shows the server's key, which it posts as it
	// is.
	keyFixed          bool
	name, description formField
	clusterRole       selectField
	// failed is what the form's post failed with, or nil.
	failed *alert
}

// The names of the fields of a server's form, as the API names them: those
// of how the master reaches the server, and those of what it is.
var (
	connectionFields = []string{"address", "port", "ssh_user", "ssh_key_id"}
	aboutFields      = []string{"name", "description", "cluster_role"}
	serverFields     = slices.Concat(connectionFields, aboutFields)
)

// newServerForm returns the form of a server, which posts to action,
// filled with c and with name, description and role. keys are the
// project's SSH keys, which the SSH key's select offers, or nil for a
// viewer who can't see them.
func newServerForm(clusterType, action string, c connection, keys []apiSSHKey, name, description, role string) serverForm {
	clusterHint := "The server's role in the project's Docker Swarm cluster, which applies the next time the cluster " +
		"playbook runs; or Database, a database server, in no cluster, which the cluster playbook never targets."
	if clusterType == clusterKubernetes {
		clusterHint = "The server's role in the project's Kubernetes cluster, a control-plane node or an agent, which " +
			"applies the next time the cluster playbook runs; or Database, a database server, in no cluster, which " +
			"the cluster playbook never targets."
	}
	roles := []selectOption{
		{value: clusterRoleWorker, label: clusterRoleLabel(clusterType, clusterRoleWorker)},
		{value: clusterRoleManager, label: clusterRoleLabel(clusterType, clusterRoleManager)},
		{value: clusterRoleDatabase, label: "Database: a database server, in no cluster"},
	}
	switch clusterType {
	case typeBareMetal:
		clusterHint = "A standard server runs containers, or anything else. postgres-server runs on a database server alone."
		roles = []selectOption{
			{value: clusterRoleWorker, label: clusterRoleLabel(clusterType, clusterRoleWorker)},
			{value: clusterRoleDatabase, label: "Database: a database server"},
		}
		if role == clusterRoleManager {
			// The API's alone: it means nothing here, but is what it is.
			roles = append(roles, selectOption{value: clusterRoleManager, label: clusterRoleLabel(clusterType, clusterRoleManager)})
		}
	case typeDatabase:
		// The API takes no other role there.
		clusterHint = "A database project holds database servers alone."
		roles, role = nil, clusterRoleDatabase
	}
	f := serverForm{
		action: action,
		address: formField{
			id: "address", name: "address", label: "Address", kind: "text", value: c.address,
			autocomplete: "off", verbatim: true, required: true,
			hint: "An IP address, or a DNS name that the master can resolve, without a scheme or a port.",
		},
		port: formField{
			id: "port", name: "port", label: "Port", kind: "text", value: c.port,
			autocomplete: "off", verbatim: true, inputMode: "numeric",
			hint: "The server's SSH port: 22, unless its SSH listens on another one.",
		},
		sshUser: formField{
			id: "ssh-user", name: "ssh_user", label: "User", kind: "text", value: c.sshUser,
			autocomplete: "off", verbatim: true, required: true,
			hint: "The user that the master signs in as, such as root. Its ~/.ssh/authorized_keys on the server needs the SSH key's public key.",
		},
		sshKey: selectField{
			id: "ssh-key", name: "ssh_key_id", label: "SSH key", value: c.sshKeyID,
			hint: "The project's SSH key that the master signs in with.",
		},
		keyFixed: keys == nil,
		name: formField{
			id: "name", name: "name", label: "Name", kind: "text", value: name,
			autocomplete: "off", verbatim: true, required: true,
			hint: "1 to 63 lowercase letters, digits and hyphens, unique in the project: the server's host name in Ansible inventories.",
		},
		description: newProjectForm("", description).description,
		clusterRole: selectField{
			id: "cluster-role", name: "cluster_role", label: roleTerm(clusterType), value: role, options: roles,
			hint: clusterHint,
		},
	}
	if f.port.value == "" {
		f.port.value = strconv.Itoa(defaultSSHPort)
	}
	if f.clusterRole.value == "" {
		f.clusterRole.value = clusterRoleWorker
	}
	for _, k := range keys {
		f.sshKey.options = append(f.sshKey.options, selectOption{value: k.ID, label: k.Name})
	}
	return f
}

// connection returns how the master reaches the server, as the form has
// it.
func (f serverForm) connection() connection {
	return connection{address: f.address.value, port: f.port.value, sshUser: f.sshUser.value, sshKeyID: f.sshKey.value}
}

// checkPort puts the error of the form's Port under it, and reports
// whether there's one, should Port not be a port; the API isn't called
// then. It returns the port otherwise.
func (f *serverForm) checkPort() (port int, ok bool) {
	port, ok = portOf(f.port.value)
	if !ok {
		f.port.err = portError
	}
	return port, ok
}

// request returns the body of the form's post, with port, which checkPort
// returned.
func (f serverForm) request(port int) serverRequest {
	return serverRequest{
		Name: f.name.value, Description: f.description.value,
		Address: f.address.value, Port: port, SSHUser: f.sshUser.value, SSHKeyID: f.sshKey.value,
		ClusterRole: f.clusterRole.value,
	}
}

// keyGone puts the error of an SSH key that isn't the project's, as one
// that's been deleted since the form loaded, under the form's SSH key.
func (f *serverForm) keyGone() {
	f.sshKey.err = "Choose one of the project's SSH keys."
}

// placeErrors puts errs, the errors of the API's validation of f's post, by
// field, under f's fields, and reports whether it did: if one is of a field
// that names doesn't have, the fields that f shows, it changes nothing. The
// messages of the API's schema are its own, such as "expected string to
// match pattern …", so the form says what the field takes instead: the
// name's, the user's and the port's, their rules; the address's, its rule
// for the schema's messages, and otherwise the API's; the description's,
// its length, unless it's another error, which the API says well.
func (f *serverForm) placeErrors(errs map[string]string, names []string) bool {
	for name := range errs {
		if !slices.Contains(names, name) {
			return false
		}
	}
	for name, msg := range errs {
		switch name {
		case "name":
			f.name.err = "Name must be 1 to 63 lowercase letters, digits and hyphens, without a hyphen first or last."
		case "description":
			f.description.err = fieldError(f.description.label, msg)
			if utf8.RuneCountInString(f.description.value) > maxServerDescription {
				f.description.err = "Description must be at most 10,000 characters."
			}
		case "address":
			f.address.err = fieldError(f.address.label, msg)
			if strings.HasPrefix(msg, "expected ") {
				f.address.err = "Address must be an IP address, or a DNS name of up to 253 characters, without a scheme or a port."
			}
		case "port":
			f.port.err = portError
		case "ssh_user":
			f.sshUser.err = "User must be a lowercase letter or _, then up to 31 lowercase letters, digits, _ and -."
		case "ssh_key_id":
			f.keyGone()
		case "cluster_role":
			f.clusterRole.err = "Choose a cluster role."
		}
	}
	return true
}

// keyOf returns the key of keys whose ID is id, or nil.
func keyOf(keys []apiSSHKey, id string) *apiSSHKey {
	i := slices.IndexFunc(keys, func(k apiSSHKey) bool { return k.ID == id })
	if i < 0 {
		return nil
	}
	return &keys[i]
}

// pageServer is the server that a server's page, or the form that deletes
// it, is about.
type pageServer struct {
	apiServer
	project apiProject
}

// path, pingPath, acceptPath and deletePath return the paths of the
// server's page, of the forms that ping it and accept its pending host
// key, and of the form that deletes it.
func (s pageServer) path() string       { return s.project.serverPath(s.ID) }
func (s pageServer) pingPath() string   { return s.path() + "/ping" }
func (s pageServer) acceptPath() string { return s.path() + "/host-key/accept" }
func (s pageServer) deletePath() string { return s.path() + "/delete" }

// target says where the master signs in to the server, as ssh would take
// it: root@10.0.0.11:22.
func (s pageServer) target() string {
	return s.SSHUser + "@" + hostPort(s.Address, s.Port)
}

// serverListView is the list of a project's servers, with Add server for
// those who may add one.
type serverListView struct {
	project apiProject
	servers []apiServer
	canAdd  bool
	// canExec gives each server's row Run a command, which opens the
	// form of the server commands with it checked (UI-39).
	canExec bool
}

// empty is what the list says when it has no servers.
func (v serverListView) empty() string {
	if v.project.isConnected() {
		return "A connected cluster needs no server: its workers run inside it. Add one only for a node's vitals, " +
			"on a node that the master reaches over SSH."
	}
	if v.canAdd {
		return "The project has no servers yet. Add one once its ~/.ssh/authorized_keys has the public key of one of the project's SSH keys."
	}
	return "The project has no servers yet."
}

// newServerView is step 1 of Add server: the form of how the master
// reaches the server, which the probe checks, or, for a project without
// SSH keys, the way to add one, for those who may.
type newServerView struct {
	project apiProject
	// form is nil for a project without SSH keys.
	form      *serverForm
	canAddKey bool
}

// probeFound is what a probe that succeeded found: the server's host name
// and architecture, the host key that it presented, and how long the probe
// took. Step 2's form posts it in hidden fields, to show it again should
// the post fail.
type probeFound struct {
	hostname, arch string
	hostKey        apiHostKey
	latencyMS      int64
}

// probeFoundOf returns what the probe found, as step 2's form posted it.
func probeFoundOf(form url.Values) probeFound {
	latency, _ := strconv.ParseInt(form.Get("latency_ms"), 10, 64)
	return probeFound{
		hostname: form.Get("hostname"), arch: form.Get("arch"),
		hostKey:   apiHostKey{Type: form.Get("host_key_type"), Fingerprint: form.Get("host_key_fingerprint")},
		latencyMS: latency,
	}
}

// latency says how long the probe took: "12 ms".
func (p probeFound) latency() string {
	return strconv.FormatInt(p.latencyMS, 10) + " ms"
}

// confirmServerView is step 2 of Add server: how the master reaches the
// server, and what the probe found, with the host key to check; and the
// form of what the server is, which adds it, with that key pinned. The
// form posts the connection and what the probe found in hidden fields.
type confirmServerView struct {
	project apiProject
	found   probeFound
	// keyName is the name of the SSH key that the master signs in with,
	// or its ID, should it be gone.
	keyName string
	form    serverForm
}

// back returns the path of step 1, filled with the connection, to change
// it.
func (v confirmServerView) back() string {
	return v.project.newServerPath(v.form.connection())
}

// port returns the connection's port, which the probe checked.
func (v confirmServerView) port() int {
	port, _ := portOf(v.form.port.value)
	return port
}

// newConfirmServerView returns step 2 of Add server, in proj, for the
// connection c, which a probe found, and the fields of what the server is.
func newConfirmServerView(proj apiProject, keys []apiSSHKey, c connection, found probeFound, name, description, role string) confirmServerView {
	cv := confirmServerView{
		project: proj, found: found, keyName: c.sshKeyID,
		form: newServerForm(proj.ClusterType, proj.serversPath(), c, keys, name, description, role),
	}
	if k := keyOf(keys, c.sshKeyID); k != nil {
		cv.keyName = k.Name
	}
	return cv
}

// serverView is a server's page: Ping server, which everyone who sees the
// page may use; what the server is, with its host key, and the new one,
// should the server have presented another one, which those who may
// change the server may accept; the form of the server, for them; and the
// way to delete it, for those who may.
type serverView struct {
	server pageServer
	// key is the server's SSH key, or nil for a viewer who can't see the
	// project's keys.
	key                  *apiSSHKey
	canAccept, canDelete bool
	// form is the server's form, or nil for those who may only see it.
	form *serverForm
	// failed is what a post of Ping server, or of Accept new host key,
	// failed with, or nil.
	failed *alert
	// alerts are its alerts that are pending or firing (UI-44), for
	// holders of alerts.read, or nil.
	alerts *targetAlertsView
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
	// containers are the containers of a bare-metal project's server
	// (P45), or nil.
	containers *containerListView
}

// newServerPageView returns the page of srv, for v, with the project's SSH
// keys, or nil if v can't see them: with its form, filled with c and with
// name, description and role, if v may change it.
func newServerPageView(v *viewer, srv pageServer, keys []apiSSHKey, c connection, name, description, role string) serverView {
	sv := serverView{
		server:    srv,
		key:       keyOf(keys, srv.SSHKeyID),
		canAccept: v.perms.canInProject("servers.update"),
		canDelete: v.perms.canInProject("servers.delete"),
	}
	if v.perms.canInProject("servers.update") {
		f := newServerForm(srv.project.ClusterType, srv.path(), c, keys, name, description, role)
		sv.form = &f
	}
	return sv
}

// newServerPageViewOf returns the page of srv, for v, with its form, if v
// may change it, filled with the server as it is.
func newServerPageViewOf(v *viewer, srv pageServer, keys []apiSSHKey) serverView {
	return newServerPageView(v, srv, keys, connectionOfServer(srv.apiServer), srv.Name, srv.Description, srv.ClusterRole)
}

// deleteServerView is the form that deletes a server, and what its post
// failed with.
type deleteServerView struct {
	server pageServer
	failed *alert
}

// probeTitles are the titles of the notices of a probe or a ping that
// failed, by the error's code.
var probeTitles = map[string]string{
	probeUnreachable:    "Server unreachable.",
	probeTimeout:        "Server timed out.",
	probeAuthFailed:     "Sign-in refused.",
	probeHostKeyChanged: "Host key changed.",
	probeCommandFailed:  "Command failed.",
}

// probeAdvice says what to check after a probe or a ping that failed, by
// the error's code.
var probeAdvice = map[string]string{
	probeUnreachable: "Check the address and the port, and that the master can reach the server.",
	probeTimeout:     "Check the address and the port, and that no firewall drops the master's connections.",
	probeAuthFailed:  "Check the user, and that its ~/.ssh/authorized_keys on the server has the SSH key's public key.",
	probeCommandFailed: "The master signed in, but hostname && uname -m didn't print the server's host name and architecture: " +
		"check the user's shell on the server.",
}

// hostKeyChangedMessage is the message of the notice of a probe that the
// server's new host key failed, on a page that doesn't show the new key.
const hostKeyChangedMessage = "The server presented another host key than the pinned one, so the master refused it. " +
	"Check the new key's fingerprint on the server, and accept the key if the change is expected."

// The notices of a ping, and of a change of a server's user or SSH key,
// that the server's new host key failed. The server's page shows the new
// key then, beside the pinned one, below the page's notices and above its
// form, under a warning that says what a new key means, so these say only
// what failed, and where the key is.
var (
	pingHostKeyChanged = alert{
		kind: noticeWarning, title: "Ping failed.",
		message: "The server's host key changed: check the new key below.",
	}
	saveHostKeyChanged = alert{
		kind: noticeWarning, title: "Server not saved.",
		message: "The server's host key changed: check the new key above, and accept it if the change is expected. " +
			"Then make your change again.",
	}
)

// probeFailed returns the notice of a probe or a ping that failed with e:
// titled by its code, with what failed, and what to check.
func probeFailed(e *apiProbeError) alert {
	if e == nil {
		return alert{kind: noticeError, title: "Server not reached.", message: "The API didn't say why."}
	}
	if e.Code == probeHostKeyChanged {
		return alert{kind: noticeWarning, title: probeTitles[e.Code], message: hostKeyChangedMessage}
	}
	a := alert{kind: noticeError, title: probeTitles[e.Code], message: sentence(e.Message)}
	if a.title == "" {
		a.title = "Server not reached."
	}
	if advice := probeAdvice[e.Code]; advice != "" {
		a.message = strings.TrimSpace(a.message + " " + advice)
	}
	return a
}

// probeErrorOf returns the error of the probe that err, a 422
// server_probe_failed, has among its errors, with the problem's detail
// should they be missing.
func probeErrorOf(err error) *apiProbeError {
	e, _ := asAPIError(err)
	pe := &apiProbeError{}
	for _, f := range e.fields {
		switch f.Location {
		case "error.code":
			pe.Code = f.Message
		case "error.message":
			pe.Message = f.Message
		}
	}
	if pe.Message == "" {
		pe.Message = e.detail
	}
	return pe
}

// pinged returns the notice of a ping of a server that answered with res.
func pinged(res apiProbeResult) alert {
	switch {
	case !res.OK && res.Error != nil && res.Error.Code == probeHostKeyChanged:
		return pingHostKeyChanged
	case !res.OK:
		return probeFailed(res.Error)
	}
	return alert{
		kind: noticeSuccess, title: "Server reached.",
		message: res.Hostname + " (" + res.Arch + ") answered in " + strconv.FormatInt(res.LatencyMS, 10) + " ms.",
	}
}

// serverFailed returns the notice above f, a server's form whose post
// failed with err, titled title, and the status to answer with. It puts the
// errors of the fields that names lists, those that f shows, under them: a
// name that's taken, and the errors of the API's validation (placeErrors).
// The API's other refusals that a post can get, as for a host that another
// server has, get a notice with the API's detail, and any other error
// formFailed's.
func (s *server) serverFailed(w http.ResponseWriter, r *http.Request, err error, title string, f *serverForm, names []string) (*alert, int) {
	if hasCode(err, "server_name_taken") && slices.Contains(names, "name") {
		f.name.err = fieldError(f.name.label, "is taken")
		return &alert{kind: noticeError, title: title, message: fixBelow(1)}, http.StatusConflict
	}
	if errs, others, ok := validationErrors(err); ok && len(others) == 0 && len(errs) > 0 && f.placeErrors(errs, names) {
		return &alert{kind: noticeError, title: title, message: fixBelow(len(errs))}, http.StatusUnprocessableEntity
	}
	if e, ok := asAPIError(err); ok && e.code != "validation_failed" &&
		(e.status == http.StatusConflict || e.status == http.StatusUnprocessableEntity) {
		return &alert{kind: noticeError, title: title, message: sentence(e.detail)}, e.status
	}
	return s.formFailed(w, r, err, title)
}

// mayAddServer reports whether v may add a server, and answers the 403
// page if not: adding one takes servers.create, and ssh_keys.read, since
// its form lists the project's SSH keys.
func (s *server) mayAddServer(w http.ResponseWriter, r *http.Request, v *viewer) bool {
	switch {
	case !v.perms.canInProject("servers.create"):
		s.notAllowed(w, r, v, addServerNotAllowed)
		return false
	case !v.perms.canInProject("ssh_keys.read"):
		s.notAllowed(w, r, v, addServerNeedsKeys)
		return false
	}
	return true
}

// canAddServer reports whether v may add a server, as mayAddServer does.
func canAddServer(v *viewer) bool {
	return v.perms.canInProject("servers.create") && v.perms.canInProject("ssh_keys.read")
}

// loadKeys returns the SSH keys of proj, which a server's form offers, if
// v may see them, or nil. Should the API fail, it answers with failPage,
// and ok is false.
func (s *server) loadKeys(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (keys []apiSSHKey, ok bool) {
	if !v.perms.canInProject("ssh_keys.read") {
		return nil, true
	}
	keys, err := v.api.sshKeys(proj.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return nil, false
	}
	if keys == nil {
		keys = []apiSSHKey{}
	}
	return keys, true
}

// loadServer returns the server of proj whose ID the path has, and the
// project's SSH keys, as loadKeys does. Should the API fail, as for a
// server that doesn't exist, it answers with failPage, and ok is false.
func (s *server) loadServer(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (srv pageServer, keys []apiSSHKey, ok bool) {
	if srv, ok = s.loadServerOnly(w, r, v, proj); !ok {
		return pageServer{}, nil, false
	}
	keys, ok = s.loadKeys(w, r, v, proj)
	return srv, keys, ok
}

// renderNewServer renders nv, step 1 of Add server, with status. A post
// that failed renders it too, at the post's path, which has no page: the
// theme switch sends the browser to step 1, filled in, instead.
func (s *server) renderNewServer(w http.ResponseWriter, r *http.Request, v *viewer, status int, nv newServerView) {
	p := s.newPage(r, v, "Add server")
	if r.Method == http.MethodPost {
		var c connection
		if nv.form != nil {
			c = nv.form.connection()
		}
		p.path = nv.project.newServerPath(c)
	}
	s.render(w, r, status, newServerPage(p, nv))
}

// renderConfirmServer renders cv, step 2 of Add server, with status. Its
// path has no page: the theme switch sends the browser to step 1, filled
// in, instead.
func (s *server) renderConfirmServer(w http.ResponseWriter, r *http.Request, v *viewer, status int, cv confirmServerView) {
	p := s.newPage(r, v, "Add server")
	p.path = cv.back()
	s.render(w, r, status, confirmServerPage(p, cv))
}

// renderServer renders sv, a server's page, with status. A post that
// failed renders it too, at the post's path, which may have no page: the
// theme switch sends the browser back to the server's page instead.
func (s *server) renderServer(w http.ResponseWriter, r *http.Request, v *viewer, status int, sv serverView) {
	sv.notes = projectNotesAbout(v, "server", sv.server.ID, "this server", sv.server.Notes)
	p := s.newPage(r, v, sv.server.Name)
	p.path = sv.server.path()
	p.wide = sv.containers != nil
	if sv.alerts = s.targetAlerts(r, v, *v.project, alertTarget{"server", sv.server.ID}); sv.alerts != nil {
		sv.alerts.next = sv.server.path()
	}
	s.render(w, r, status, serverPage(p, sv))
}

// serverList serves GET /projects/{id}/servers: the project's servers,
// with Add server for those who may add one.
func (s *server) serverList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("servers.read") {
		s.notAllowed(w, r, v, serversNotAllowed)
		return
	}
	list, err := v.api.servers(proj.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv := serverListView{project: proj, servers: list, canAdd: canAddServer(v), canExec: v.perms.canInProject("servers.exec")}
	s.render(w, r, http.StatusOK, serverListPage(s.newPage(r, v, "Servers"), lv))
}

// newServer serves GET /projects/{id}/servers/new: step 1 of Add server,
// the form of how the master reaches the server, filled with the query's
// address, port, ssh_user and ssh_key_id, as step 2's Back sends them.
func (s *server) newServer(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !s.mayAddServer(w, r, v) {
		return
	}
	keys, ok := s.loadKeys(w, r, v, proj)
	if !ok {
		return
	}
	s.renderNewServer(w, r, v, http.StatusOK, newServerViewOf(v, proj, keys, connectionOf(r.URL.Query())))
}

// newServerViewOf returns step 1 of Add server, in proj, for v, filled
// with c: the form, unless the project has no SSH keys, keys.
func newServerViewOf(v *viewer, proj apiProject, keys []apiSSHKey, c connection) newServerView {
	nv := newServerView{project: proj, canAddKey: v.perms.canInProject("ssh_keys.create")}
	if len(keys) > 0 {
		f := newServerForm(proj.ClusterType, proj.probePath(), c, keys, "", "", "")
		nv.form = &f
	}
	return nv
}

// probeServer serves POST /projects/{id}/servers/probe: it probes the
// server that step 1's form posted, and answers step 2 of Add server,
// with what the probe found, and the host key to check. A probe that
// failed answers step 1 again, with a notice that says why.
func (s *server) probeServer(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !s.mayAddServer(w, r, v) {
		return
	}
	keys, ok := s.loadKeys(w, r, v, proj)
	if !ok {
		return
	}
	nv := newServerViewOf(v, proj, keys, connectionOf(form))
	if nv.form == nil {
		s.renderNewServer(w, r, v, http.StatusOK, nv)
		return
	}
	f := nv.form
	port, ok := f.checkPort()
	if !ok {
		f.failed = &alert{kind: noticeError, title: "Server not added.", message: fixBelow(1)}
		s.renderNewServer(w, r, v, http.StatusUnprocessableEntity, nv)
		return
	}
	c := f.connection()
	res, err := v.api.probeServer(proj.ID, probeRequest{Address: c.address, Port: port, SSHUser: c.sshUser, SSHKeyID: c.sshKeyID})
	status := http.StatusUnprocessableEntity
	switch {
	case err == nil && res.OK && res.HostKey != nil:
		c.port = strconv.Itoa(port)
		found := probeFound{hostname: res.Hostname, arch: res.Arch, hostKey: *res.HostKey, latencyMS: res.LatencyMS}
		cv := newConfirmServerView(proj, keys, c, found, nameFromHostname(res.Hostname), "", "")
		s.renderConfirmServer(w, r, v, http.StatusOK, cv)
		return
	case err == nil:
		a := probeFailed(res.Error)
		f.failed = &a
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case hasCode(err, "ssh_key_not_found"):
		f.keyGone()
		f.failed = &alert{kind: noticeError, title: "Server not added.", message: fixBelow(1)}
	case refused(err):
		s.failPage(w, r, v, err)
		return
	default:
		f.failed, status = s.serverFailed(w, r, err, "Server not added.", f, connectionFields)
	}
	s.renderNewServer(w, r, v, status, nv)
}

// createServer serves POST /projects/{id}/servers: it adds the server that
// step 2's form posted, with the host key that its user checked pinned, and
// sends the browser to the server's page. A post that the server's name
// fails answers step 2 again; one that the connection fails, as a probe
// that fails now, or a server that presents another host key, answers
// step 1.
func (s *server) createServer(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !s.mayAddServer(w, r, v) {
		return
	}
	keys, ok := s.loadKeys(w, r, v, proj)
	if !ok {
		return
	}
	c, found := connectionOf(form), probeFoundOf(form)
	cv := newConfirmServerView(proj, keys, c, found,
		form.Get("name"), lineFeeds(form.Get("description")), form.Get("cluster_role"))
	// What fails for the connection answers step 1, filled with it, with
	// failed, what failed, on its form.
	stepOne := func(status int, failed func(f *serverForm)) {
		nv := newServerViewOf(v, proj, keys, c)
		if nv.form != nil {
			failed(nv.form)
		}
		s.renderNewServer(w, r, v, status, nv)
	}
	notAdded := func(f *serverForm) {
		f.failed = &alert{kind: noticeError, title: "Server not added.", message: fixBelow(1)}
	}
	port, ok := portOf(c.port)
	if !ok {
		stepOne(http.StatusUnprocessableEntity, func(f *serverForm) {
			f.port.err = portError
			notAdded(f)
		})
		return
	}
	in := cv.form.request(port)
	in.ExpectedHostKeyFingerprint = found.hostKey.Fingerprint
	srv, err := v.api.createServer(proj.ID, in)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Server added.", message: "The master pinned its host key, and refuses the server should it present another one."})
		http.Redirect(w, r, proj.serverPath(srv.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and serverPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case hasCode(err, "ssh_key_not_found"):
		stepOne(http.StatusUnprocessableEntity, func(f *serverForm) {
			f.keyGone()
			notAdded(f)
		})
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "server_probe_failed"):
		stepOne(http.StatusUnprocessableEntity, func(f *serverForm) {
			a := probeFailed(probeErrorOf(err))
			f.failed = &a
		})
		return
	case hasCode(err, "host_key_mismatch"):
		stepOne(http.StatusUnprocessableEntity, func(f *serverForm) {
			f.failed = &alert{
				kind: noticeWarning, title: "Host key changed.",
				message: "The server presented another host key than the one that you checked, so the master didn't add it. " +
					"Probe the server again, and check the new key's fingerprint on the server.",
			}
		})
		return
	case hasCode(err, "host_already_registered"):
		stepOne(http.StatusConflict, func(f *serverForm) {
			e, _ := asAPIError(err)
			f.failed = &alert{kind: noticeError, title: "Server not added.", message: sentence(e.detail)}
		})
		return
	}
	var status int
	cv.form.failed, status = s.serverFailed(w, r, err, "Server not added.", &cv.form, aboutFields)
	s.renderConfirmServer(w, r, v, status, cv)
}

// showServer serves GET /projects/{id}/servers/{server_id}: what the server
// is, with its host key, and the new one, should it have presented
// another one; Ping server; the form of the server, for the holders of
// servers.update; and the way to delete it, for those of servers.delete.
func (s *server) showServer(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("servers.read") {
		s.notAllowed(w, r, v, serversNotAllowed)
		return
	}
	srv, keys, ok := s.loadServer(w, r, v, proj)
	if !ok {
		return
	}
	sv := newServerPageViewOf(v, srv, keys)
	sv.containers = s.serverContainers(r, v, proj, srv.ID)
	s.renderServer(w, r, v, http.StatusOK, sv)
}

// updateServer serves POST /projects/{id}/servers/{server_id}: it changes
// the server, which probes it should its connection change, and sends the
// browser back to its page.
func (s *server) updateServer(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("servers.update") {
		s.notAllowed(w, r, v, updateServerNotAllowed)
		return
	}
	srv, keys, ok := s.loadServer(w, r, v, proj)
	if !ok {
		return
	}
	sv := newServerPageView(v, srv, keys, connectionOf(form),
		form.Get("name"), lineFeeds(form.Get("description")), form.Get("cluster_role"))
	f := sv.form
	port, ok := f.checkPort()
	if !ok {
		f.failed = &alert{kind: noticeError, title: "Server not saved.", message: fixBelow(1)}
		s.renderServer(w, r, v, http.StatusUnprocessableEntity, sv)
		return
	}
	err := v.api.updateServer(proj.ID, srv.ID, f.request(port))
	status := http.StatusUnprocessableEntity
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Server saved."})
		http.Redirect(w, r, srv.path(), http.StatusSeeOther) //nolint:gosec // G710: projectPath and serverPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case hasCode(err, "ssh_key_not_found"):
		f.keyGone()
		f.failed = &alert{kind: noticeError, title: "Server not saved.", message: fixBelow(1)}
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "server_probe_failed"):
		pe := probeErrorOf(err)
		a := probeFailed(pe)
		if pe.Code == probeHostKeyChanged {
			// The server now has the key that it presented as its
			// pending one, which the page shows.
			if fresh, getErr := v.api.server(proj.ID, srv.ID); getErr == nil {
				sv.server.apiServer = fresh
				if fresh.PendingHostKey != nil {
					a = saveHostKeyChanged
				}
			}
		}
		f.failed = &a
	default:
		f.failed, status = s.serverFailed(w, r, err, "Server not saved.", f, serverFields)
	}
	s.renderServer(w, r, v, status, sv)
}

// pingServer serves POST /projects/{id}/servers/{server_id}/ping: it pings
// the server, and sends the browser back to its page, with a notice of how
// it went. A server that presented another host key has it as its pending
// one then, which the page shows.
func (s *server) pingServer(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("servers.read") {
		s.notAllowed(w, r, v, serversNotAllowed)
		return
	}
	id := r.PathValue("server_id")
	res, err := v.api.pingServer(proj.ID, id)
	switch {
	case err == nil:
		s.setFlash(w, pinged(res))
		http.Redirect(w, r, proj.serverPath(id), http.StatusSeeOther) //nolint:gosec // G710: projectPath and serverPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	a, status := s.failure(r, err)
	passRetryAfter(w, err)
	s.serverPostFailed(w, r, v, proj, status, func(pageServer) alert { return a })
}

// serverPostFailed answers the page of the server of proj whose ID the
// path has, as it is now, with status, after a post of Ping server, or of
// Accept new host key, failed: failed returns what the post failed with,
// for the server.
func (s *server) serverPostFailed(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject, status int, failed func(srv pageServer) alert) {
	srv, keys, ok := s.loadServer(w, r, v, proj)
	if !ok {
		return
	}
	sv := newServerPageViewOf(v, srv, keys)
	a := failed(srv)
	sv.failed = &a
	s.renderServer(w, r, v, status, sv)
}

// acceptHostKey serves POST
// /projects/{id}/servers/{server_id}/host-key/accept: it pins the server's
// pending host key, whose fingerprint the form posts, as the page showed
// it, and sends the browser back to the server's page. Should the pending
// key have changed, or gone, meanwhile, the page shows the server as it is
// now, with a notice that says so.
func (s *server) acceptHostKey(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("servers.update") {
		s.notAllowed(w, r, v, acceptHostKeyNotAllowed)
		return
	}
	id := r.PathValue("server_id")
	err := v.api.acceptHostKey(proj.ID, id, form.Get("fingerprint"))
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Host key accepted.", message: "The master accepts only the new key from now on."})
		http.Redirect(w, r, proj.serverPath(id), http.StatusSeeOther) //nolint:gosec // G710: projectPath and serverPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "fingerprint_mismatch"), hasCode(err, "no_pending_host_key"):
		// The page shows the server's pending key as it is now, if it
		// has one.
		status := http.StatusUnprocessableEntity
		if hasCode(err, "no_pending_host_key") {
			status = http.StatusConflict
		}
		s.serverPostFailed(w, r, v, proj, status, func(srv pageServer) alert {
			a := alert{
				kind: noticeError, title: "Host key not accepted.",
				message: "The server presented yet another host key since the page showed the new one. Check this one's fingerprint on the server.",
			}
			if srv.PendingHostKey == nil {
				a.message = "The server has no new host key to accept anymore: someone accepted it, or changed the server's address or port."
			}
			return a
		})
		return
	case statusOf(err) == http.StatusConflict:
		e, _ := asAPIError(err)
		s.serverPostFailed(w, r, v, proj, http.StatusConflict, func(pageServer) alert {
			return alert{kind: noticeError, title: "Host key not accepted.", message: sentence(e.detail)}
		})
		return
	}
	a, status := s.failure(r, err)
	passRetryAfter(w, err)
	s.serverPostFailed(w, r, v, proj, status, func(pageServer) alert { return a })
}

// deleteServerForm serves GET /projects/{id}/servers/{server_id}/delete:
// the form that deletes the server.
func (s *server) deleteServerForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("servers.delete") {
		s.notAllowed(w, r, v, deleteServerNotAllowed)
		return
	}
	srv, ok := s.loadServerOnly(w, r, v, proj)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, deleteServerPage(s.newPage(r, v, "Delete server"), deleteServerView{server: srv}))
}

// deleteServer serves POST /projects/{id}/servers/{server_id}/delete: it
// deletes the server, and sends the browser to the list of servers.
func (s *server) deleteServer(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("servers.delete") {
		s.notAllowed(w, r, v, deleteServerNotAllowed)
		return
	}
	srv, ok := s.loadServerOnly(w, r, v, proj)
	if !ok {
		return
	}
	err := v.api.deleteServer(proj.ID, srv.ID)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "Server deleted."})
		http.Redirect(w, r, proj.serversPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	dv := deleteServerView{server: srv}
	var status int
	dv.failed, status = s.formFailed(w, r, err, "Server not deleted.")
	s.render(w, r, status, deleteServerPage(s.newPage(r, v, "Delete server"), dv))
}

// loadServerOnly returns the server of proj whose ID the path has, without
// the project's SSH keys, as loadServer does.
func (s *server) loadServerOnly(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (pageServer, bool) {
	got, err := v.api.server(proj.ID, r.PathValue("server_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return pageServer{}, false
	}
	return pageServer{apiServer: got, project: proj}, true
}
