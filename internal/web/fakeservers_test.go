package web

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// fakeHost is a host that the servers' probes and pings reach, at its
// address in fakeAPI.hosts, on port 22: it presents its host key, of
// keyType, whose fingerprint is fingerprint; lets the users of users sign
// in, with any of the project's SSH keys; and runs hostname && uname -m,
// which prints its host name and architecture, unless commandFails.
type fakeHost struct {
	hostname, arch       string
	keyType, fingerprint string
	users                []string
	commandFails         bool
}

// rekey makes the host's host key anew, as ssh-keygen -A does after its
// keys are removed, whose fingerprint is then another.
func (h *fakeHost) rekey() {
	h.fingerprint = fakeFingerprint(h.fingerprint)
}

// fakeServer is a server of a fakeProject.
type fakeServer struct {
	id, name, description string
	// address and port are where the master connects to, and sshUser
	// and sshKeyID how it signs in.
	address           string
	port              int
	sshUser, sshKeyID string
	clusterRole       string
	// keyType and fingerprint are those of the pinned host key, and
	// pending the key that a connection saw instead, or nil.
	keyType, fingerprint string
	pending              *fakePendingKey
	created, updated     time.Time
}

// fakePendingKey is a server's pending host key, which a connection first
// saw at seen.
type fakePendingKey struct {
	keyType, fingerprint string
	seen                 time.Time
}

// fakeSlowAddress is an address whose probes time out.
const fakeSlowAddress = "slow.lab.test"

// fakeLatency is how long, in milliseconds, every probe and ping of the
// fake takes.
const fakeLatency = 12

// fakeSSHUser is what the API takes as a user, which the UI rewrites.
var fakeSSHUser = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// fakeFingerprint returns the SHA-256 fingerprint, as ssh-keygen -l prints
// one, of a host key that seed names.
func fakeFingerprint(seed string) string {
	return "SHA256:" + base64.RawStdEncoding.EncodeToString([]byte("host key of "+seed))
}

// addHost adds a host at address, whose host name is hostname, whose host
// key is of keyType, and that lets root sign in, and returns it.
func (f *fakeAPI) addHost(address, hostname, keyType string) *fakeHost {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := &fakeHost{
		hostname: hostname, arch: "x86_64", keyType: keyType, fingerprint: fakeFingerprint(hostname),
		users: []string{"root"},
	}
	f.hosts[address] = h
	return h
}

// addServer adds to p a server named name, at address, on port 22, which
// the master signs in to as root with key, and whose pinned host key is
// that of the host that addHost added at address, created at fakeCreated,
// and returns it.
func (f *fakeAPI) addServer(p *fakeProject, name, address string, key *fakeSSHKey) *fakeServer {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.hosts[address]
	f.nextID++
	s := &fakeServer{
		id: fmt.Sprintf("srv-%04d", f.nextID), name: name, address: address, port: 22,
		sshUser: "root", sshKeyID: key.id, clusterRole: clusterRoleWorker,
		keyType: h.keyType, fingerprint: h.fingerprint, created: fakeCreated, updated: fakeCreated,
	}
	p.servers = append(p.servers, s)
	return s
}

// json returns s as the API shows a server.
func (s *fakeServer) json() map[string]any {
	var pending any
	if s.pending != nil {
		pending = map[string]any{"type": s.pending.keyType, "fingerprint": s.pending.fingerprint, "seen_at": s.pending.seen}
	}
	return map[string]any{
		"id": s.id, "name": s.name, "description": s.description,
		"address": s.address, "port": s.port, "ssh_user": s.sshUser, "ssh_key_id": s.sshKeyID,
		"cluster_role":     s.clusterRole,
		"host_key":         map[string]any{"type": s.keyType, "fingerprint": s.fingerprint},
		"pending_host_key": pending,
		"created_at":       s.created, "created_by": "u-creator", "updated_at": s.updated, "updated_by": "u-creator",
	}
}

// fakeServerRequest is the body of the servers' operations: POST
// /projects/{id}/servers/probe, POST /projects/{id}/servers, PATCH
// /projects/{id}/servers/{server_id}, whose fields are each nil when
// they're missing, and POST .../host-key/accept.
type fakeServerRequest struct {
	Name                       *string `json:"name"`
	Description                *string `json:"description"`
	Address                    *string `json:"address"`
	Port                       *int    `json:"port"`
	SSHUser                    *string `json:"ssh_user"`
	SSHKeyID                   *string `json:"ssh_key_id"`
	ClusterRole                *string `json:"cluster_role"`
	ExpectedHostKeyFingerprint string  `json:"expected_host_key_fingerprint"`
	Fingerprint                string  `json:"fingerprint"`
}

// serveServers answers the operations of the servers of the project with
// projectID, of the user with email, below /projects/{id}/servers, at
// rest: GET and POST of the list, POST probe, and GET, PATCH and DELETE of
// a server, POST of its ping and of its host-key/accept. As the API does,
// it checks first that the user sees the project, which is a 404
// otherwise, and holds the operation's permission; then that the server
// exists in the project; and then the operation, in the API's order.
func (f *fakeAPI) serveServers(w http.ResponseWriter, r *http.Request, email, projectID, rest string, body []byte) {
	serverID, action, _ := strings.Cut(rest, "/")
	ops := map[string]string{}
	switch {
	case rest == "":
		ops = map[string]string{http.MethodGet: "servers.read", http.MethodPost: "servers.create"}
	case rest == "probe":
		ops = map[string]string{http.MethodPost: "servers.create"}
	case action == "":
		ops = map[string]string{http.MethodGet: "servers.read", http.MethodPatch: "servers.update", http.MethodDelete: "servers.delete"}
	case action == "ping":
		ops = map[string]string{http.MethodPost: "servers.read"}
	case action == "host-key/accept":
		ops = map[string]string{http.MethodPost: "servers.update"}
	}
	need, ok := ops[r.Method]
	if !ok {
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	var in fakeServerRequest
	if len(body) > 0 {
		_ = json.Unmarshal(body, &in)
	}
	p := f.visibleProjectLocked(email, projectID)
	switch {
	case p == nil:
		writeProjectNotFound(w)
		return
	case !slices.Contains(f.projectPermissionsLocked(email, p), need):
		writePermissionDenied(w, need)
		return
	case rest == "" && r.Method == http.MethodGet:
		items := []map[string]any{}
		for _, s := range p.servers {
			items = append(items, s.json())
		}
		writePage(w, r, items)
		return
	case rest == "":
		f.createServer(w, p, in)
		return
	case rest == "probe":
		f.probeServer(w, p, in)
		return
	}
	i := slices.IndexFunc(p.servers, func(s *fakeServer) bool { return s.id == serverID })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "server_not_found", "the server doesn't exist")
		return
	}
	s := p.servers[i]
	switch {
	case action == "ping":
		f.pingServer(w, s)
	case action != "":
		f.acceptHostKey(w, s, in.Fingerprint)
	case r.Method == http.MethodGet:
		j := s.json()
		j["notes"] = f.linkedNotesLocked(email, p.id, "server", s.id)
		writeJSON(w, http.StatusOK, j)
	case r.Method == http.MethodPatch:
		f.updateServer(w, p, s, in)
	default:
		p.servers = slices.DeleteFunc(p.servers, func(other *fakeServer) bool { return other == s })
		w.WriteHeader(http.StatusNoContent)
	}
}

// checkProjectRole answers a 422, should in's role be another than a
// database project's (P44).
func checkProjectRole(w http.ResponseWriter, p *fakeProject, in fakeServerRequest) bool {
	if p.clusterType == typeDatabase && in.ClusterRole != nil && *in.ClusterRole != clusterRoleDatabase {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "a database project holds database servers alone",
			fieldProblem{Location: "body.cluster_role", Message: "must be database in a database project"})
		return false
	}
	return true
}

// checkServerFields answers a 422 validation_failed, with the messages of
// the API's schema, should a field of in that's set be invalid, and then
// one with the API's own, should the address be neither an IP address nor
// a DNS name. It reports whether the fields are valid.
func checkServerFields(w http.ResponseWriter, in fakeServerRequest) bool {
	var errs []fieldProblem
	if in.Name != nil && !dnsLabel.MatchString(*in.Name) {
		errs = append(errs, fieldProblem{Location: "body.name", Message: "expected string to match pattern " + dnsLabel.String()})
	}
	if in.Description != nil && utf8.RuneCountInString(*in.Description) > maxServerDescription {
		errs = append(errs, fieldProblem{Location: "body.description", Message: "expected length <= 10000"})
	}
	if in.Address != nil && (*in.Address == "" || len(*in.Address) > 253) {
		errs = append(errs, fieldProblem{Location: "body.address", Message: "expected length >= 1"})
	}
	if in.Port != nil && (*in.Port < 1 || *in.Port > 65535) {
		errs = append(errs, fieldProblem{Location: "body.port", Message: "expected number <= 65535"})
	}
	if in.SSHUser != nil && !fakeSSHUser.MatchString(*in.SSHUser) {
		errs = append(errs, fieldProblem{Location: "body.ssh_user", Message: "expected string to match pattern " + fakeSSHUser.String()})
	}
	if in.ClusterRole != nil && !slices.Contains([]string{clusterRoleManager, clusterRoleWorker, clusterRoleDatabase}, *in.ClusterRole) {
		errs = append(errs, fieldProblem{Location: "body.cluster_role", Message: `expected value to be one of "manager, worker, database"`})
	}
	if len(errs) == 0 && in.Address != nil && strings.ContainsAny(*in.Address, ":/ ") {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the address isn't an IP address or a DNS name",
			fieldProblem{Location: "body.address", Message: "isn't an IP address or a DNS name of up to 253 characters, without a scheme or a port"})
		return false
	}
	if len(errs) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", errs...)
		return false
	}
	return true
}

// checkServerKey answers the API's 404 should id not be the ID of an SSH
// key of p, and reports whether it is.
func checkServerKey(w http.ResponseWriter, p *fakeProject, id string) bool {
	if !slices.ContainsFunc(p.sshKeys, func(k *fakeSSHKey) bool { return k.id == id }) {
		writeProblem(w, http.StatusNotFound, "ssh_key_not_found", "the SSH key doesn't exist",
			fieldProblem{Location: "body.ssh_key_id", Message: "isn't an SSH key of the project"})
		return false
	}
	return true
}

// fakeOutcome is how a connection to a server went: the host that it
// reached, if it got as far as the host key; whether the host's key was
// rejected, as not the expected one; and the error's code and message, or
// "".
type fakeOutcome struct {
	host          *fakeHost
	rejected      bool
	code, message string
}

// json returns the outcome as the API shows a probe's.
func (o fakeOutcome) json() map[string]any {
	res := map[string]any{"ok": o.code == "", "hostname": nil, "arch": nil, "host_key": nil, "latency_ms": fakeLatency, "error": nil}
	if o.host != nil {
		res["host_key"] = map[string]any{"type": o.host.keyType, "fingerprint": o.host.fingerprint}
	}
	if o.code == "" {
		res["hostname"], res["arch"] = o.host.hostname, o.host.arch
	} else {
		res["error"] = map[string]any{"code": o.code, "message": o.message}
	}
	return res
}

// connectLocked connects to the host at address, on port, as the API's
// connector does, and signs in as user: expected is the fingerprint of the
// host key that the host must present, or "" to trust the one that it
// presents.
func (f *fakeAPI) connectLocked(address string, port int, user, expected string) fakeOutcome {
	h, ok := f.hosts[address]
	switch {
	case address == fakeSlowAddress:
		return fakeOutcome{code: probeTimeout, message: "the server didn't accept the connection within 10s"}
	case !ok:
		return fakeOutcome{code: probeUnreachable, message: "the address doesn't resolve"}
	case port != 22:
		return fakeOutcome{code: probeUnreachable, message: "the server refused the connection: nothing listens on the port"}
	case expected != "" && h.fingerprint != expected:
		return fakeOutcome{host: h, rejected: true, code: probeHostKeyChanged,
			message: "the server presented the host key " + h.fingerprint + ", not the pinned " + expected + ": accept the new key if the change is expected"}
	case !slices.Contains(h.users, user):
		return fakeOutcome{host: h, code: probeAuthFailed, message: "the server refused the SSH key for the user " + user}
	case h.commandFails:
		return fakeOutcome{host: h, code: probeCommandFailed, message: "the command exited with status 127: sh: 1: uname: not found"}
	}
	return fakeOutcome{host: h}
}

// probeFailedProblem answers the API's 422 of a create or an update whose
// probe had out, and reports whether it did: for a host key without the
// expected fingerprint, when there's one, host_key_mismatch, and for any
// other failure server_probe_failed.
func probeFailedProblem(w http.ResponseWriter, out fakeOutcome, expected string) bool {
	switch {
	case out.rejected && expected != "":
		writeProblem(w, http.StatusUnprocessableEntity, "host_key_mismatch", "the server presented another host key than the expected one",
			fieldProblem{Location: "body.expected_host_key_fingerprint", Message: "the server presented the " + out.host.keyType + " key " + out.host.fingerprint})
	case out.code != "":
		writeProblem(w, http.StatusUnprocessableEntity, "server_probe_failed", "the probe of the server failed: "+out.message,
			fieldProblem{Location: "error.code", Message: out.code}, fieldProblem{Location: "error.message", Message: out.message})
	default:
		return false
	}
	return true
}

// pinnedElsewhereLocked reports whether a server other than s, of any
// project, has pinned the host key with fingerprint.
func (f *fakeAPI) pinnedElsewhereLocked(fingerprint string, s *fakeServer) bool {
	for _, p := range f.projects {
		for _, other := range p.servers {
			if other != s && other.fingerprint == fingerprint {
				return true
			}
		}
	}
	return false
}

// writeHostAlreadyRegistered answers the API's 409 of a host key that
// another server has pinned, and writeServerNameTaken that of a name that
// another server of the project has.
func writeHostAlreadyRegistered(w http.ResponseWriter) {
	writeProblem(w, http.StatusConflict, "host_already_registered",
		"the host is already registered: another server has its host key pinned, and a host can be one server, in one project, at most")
}

func writeServerNameTaken(w http.ResponseWriter) {
	writeProblem(w, http.StatusConflict, "server_name_taken", "the project has a server with this name",
		fieldProblem{Location: "body.name", Message: "is taken"})
}

// serverNamedLocked returns p's server named name, other than except, or
// nil if there's none.
func (p *fakeProject) serverNamedLocked(name string, except *fakeServer) *fakeServer {
	for _, s := range p.servers {
		if s.name == name && s != except {
			return s
		}
	}
	return nil
}

// probeServer answers POST /projects/{id}/servers/probe of p: how a
// connection to the server went, with a 200 even when it failed.
func (f *fakeAPI) probeServer(w http.ResponseWriter, p *fakeProject, in fakeServerRequest) {
	if !checkServerFields(w, in) {
		return
	}
	address, port, user, keyID := deref(in.Address), 22, deref(in.SSHUser), deref(in.SSHKeyID)
	if in.Port != nil {
		port = *in.Port
	}
	if !checkServerKey(w, p, keyID) {
		return
	}
	writeJSON(w, http.StatusOK, f.connectLocked(address, port, user, "").json())
}

// createServer answers POST /projects/{id}/servers of p, in the API's
// order: the fields must be valid, and the SSH key the project's; the
// probe must succeed, with a host key of the expected fingerprint, if
// there's one; and then the name must be free, and the host key pinned by
// no other server. A name of brokenName gets a 500.
func (f *fakeAPI) createServer(w http.ResponseWriter, p *fakeProject, in fakeServerRequest) {
	if deref(in.Name) == brokenName {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	if !checkServerFields(w, in) || !checkProjectRole(w, p, in) || !checkServerKey(w, p, deref(in.SSHKeyID)) {
		return
	}
	s := &fakeServer{
		name: deref(in.Name), description: deref(in.Description), address: deref(in.Address), port: 22,
		sshUser: deref(in.SSHUser), sshKeyID: deref(in.SSHKeyID), clusterRole: clusterRoleWorker,
	}
	if in.Port != nil {
		s.port = *in.Port
	}
	if in.ClusterRole != nil {
		s.clusterRole = *in.ClusterRole
	}
	out := f.connectLocked(s.address, s.port, s.sshUser, in.ExpectedHostKeyFingerprint)
	if probeFailedProblem(w, out, in.ExpectedHostKeyFingerprint) {
		return
	}
	s.keyType, s.fingerprint = out.host.keyType, out.host.fingerprint
	switch {
	case p.serverNamedLocked(s.name, nil) != nil:
		writeServerNameTaken(w)
		return
	case f.pinnedElsewhereLocked(s.fingerprint, nil):
		writeHostAlreadyRegistered(w)
		return
	}
	f.nextID++
	s.id = fmt.Sprintf("srv-%04d", f.nextID)
	s.created = time.Now()
	s.updated = s.created
	p.servers = append(p.servers, s)
	writeJSON(w, http.StatusCreated, s.json())
}

// updateServer answers PATCH /projects/{id}/servers/{server_id} of s, a
// server of p: it changes the fields that the request has, which must be
// valid. A change of the address or the port probes the server, and pins
// the host key that it presents, which must have the expected fingerprint,
// if there's one; a change of the user or the SSH key probes it with the
// pinned key, and records another key that it presents as the pending
// one. Then the name must be free, and a new host key pinned by no other
// server. A name of brokenName gets a 500.
func (f *fakeAPI) updateServer(w http.ResponseWriter, p *fakeProject, s *fakeServer, in fakeServerRequest) {
	if deref(in.Name) == brokenName {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	if !checkServerFields(w, in) || !checkProjectRole(w, p, in) {
		return
	}
	next := *s
	for field, value := range map[*string]*string{
		&next.name: in.Name, &next.description: in.Description, &next.address: in.Address,
		&next.sshUser: in.SSHUser, &next.sshKeyID: in.SSHKeyID, &next.clusterRole: in.ClusterRole,
	} {
		if value != nil {
			*field = *value
		}
	}
	if in.Port != nil {
		next.port = *in.Port
	}
	if in.SSHKeyID != nil && !checkServerKey(w, p, next.sshKeyID) {
		return
	}
	moved := next.address != s.address || next.port != s.port
	switch {
	case moved:
		out := f.connectLocked(next.address, next.port, next.sshUser, in.ExpectedHostKeyFingerprint)
		if probeFailedProblem(w, out, in.ExpectedHostKeyFingerprint) {
			return
		}
		next.keyType, next.fingerprint, next.pending = out.host.keyType, out.host.fingerprint, nil
	case next.sshUser != s.sshUser || next.sshKeyID != s.sshKeyID:
		out := f.connectLocked(next.address, next.port, next.sshUser, s.fingerprint)
		if out.rejected {
			recordPending(s, out.host)
		}
		if probeFailedProblem(w, out, "") {
			return
		}
	}
	switch {
	case p.serverNamedLocked(next.name, s) != nil:
		writeServerNameTaken(w)
		return
	case moved && f.pinnedElsewhereLocked(next.fingerprint, s):
		writeHostAlreadyRegistered(w)
		return
	}
	next.updated = time.Now()
	*s = next
	writeJSON(w, http.StatusOK, s.json())
}

// pingServer answers POST /projects/{id}/servers/{server_id}/ping of s:
// how a connection with its pinned host key went, with a 200 even when it
// failed. A host that presents another key has it recorded as the
// server's pending one.
func (f *fakeAPI) pingServer(w http.ResponseWriter, s *fakeServer) {
	out := f.connectLocked(s.address, s.port, s.sshUser, s.fingerprint)
	if out.rejected {
		recordPending(s, out.host)
	}
	writeJSON(w, http.StatusOK, out.json())
}

// fakeSeen is when the fake's connections first see a pending host key.
var fakeSeen = utcTime(2026, time.March, 15, 7, 41)

// recordPending records the host key of h as the pending one of s, seen at
// fakeSeen, should it not be already.
func recordPending(s *fakeServer, h *fakeHost) {
	if s.pending == nil || s.pending.fingerprint != h.fingerprint {
		s.pending = &fakePendingKey{keyType: h.keyType, fingerprint: h.fingerprint, seen: fakeSeen}
	}
}

// acceptHostKey answers POST
// /projects/{id}/servers/{server_id}/host-key/accept of s: it pins the
// pending host key, which must have fingerprint, and isn't pinned by
// another server.
func (f *fakeAPI) acceptHostKey(w http.ResponseWriter, s *fakeServer, fingerprint string) {
	switch {
	case s.pending == nil:
		writeProblem(w, http.StatusConflict, "no_pending_host_key", "the server has no pending host key to accept")
		return
	case s.pending.fingerprint != fingerprint:
		writeProblem(w, http.StatusUnprocessableEntity, "fingerprint_mismatch", "the fingerprint isn't the pending host key's",
			fieldProblem{Location: "body.fingerprint", Message: "isn't the fingerprint of the pending host key"})
		return
	case f.pinnedElsewhereLocked(s.pending.fingerprint, s):
		writeHostAlreadyRegistered(w)
		return
	}
	s.keyType, s.fingerprint, s.pending = s.pending.keyType, s.pending.fingerprint, nil
	s.updated = time.Now()
	writeJSON(w, http.StatusOK, s.json())
}

// deref returns what s points to, or "" if it's nil.
func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
