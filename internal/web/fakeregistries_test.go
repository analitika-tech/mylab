package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// fakeRegistry is a registry of a fakeProject. The fake keeps its
// password, which the API keeps encrypted, for the registry's tests, and
// shows it in no answer, as the API doesn't.
type fakeRegistry struct {
	id, name, description string
	// url is the URL as the API stores it, and host its host, with its
	// port if it has one.
	url, host          string
	username, password string
	created, updated   time.Time
}

// insecure reports whether the registry's URL is http://.
func (g *fakeRegistry) insecure() bool { return strings.HasPrefix(g.url, "http://") }

// json returns g as the API shows a registry: without its password, but
// with whether it has one, which every registry that the API saves has,
// unless a test takes it away.
func (g *fakeRegistry) json() map[string]any {
	return map[string]any{
		"id": g.id, "name": g.name, "description": g.description, "url": g.url, "host": g.host,
		"username": g.username, "has_password": g.password != "", "insecure": g.insecure(),
		"created_at": g.created, "created_by": "u-creator", "updated_at": g.updated, "updated_by": "u-creator",
	}
}

// The host of the dev lab's registry, with its port, and the password of
// its user lab; and the access token of deploy-bot, a user of GitHub's
// registry, at ghcr.io.
const (
	fakeLabRegistry = "registry:5000"
	fakeLabPassword = "lab-registry-secret-5e1d"
	fakeGHCRToken   = "ghcr-registry-token-5e1d"
)

// fakeRegistryServers are the registries that the fake's tests of
// credentials reach, by their hosts, with their ports: the dev lab's, at
// fakeLabRegistry, which serves http:// only, and GitHub's, which serves
// https:// only; each with the passwords of its users. A test of any other
// host, but localhost, 127.x.x.x and fakeSlowAddress, finds that it
// doesn't resolve.
var fakeRegistryServers = map[string]struct {
	plain     bool
	passwords map[string]string
}{
	fakeLabRegistry: {plain: true, passwords: map[string]string{"lab": fakeLabPassword}},
	"ghcr.io":       {passwords: map[string]string{"deploy-bot": fakeGHCRToken}},
}

// fakeRegistryURL is a registry's URL, as the API parses it: url, as the
// API stores it, its scheme, and host, its host with its port.
type fakeRegistryURL struct {
	url, scheme, host string
}

// parseRegistryURL parses s, a registry's URL, as the API does, with its
// messages, but without the checks of its host, its port and its path: a
// URL without a scheme is https://; its scheme, host and port go to lower
// case; and its path loses its trailing slashes. It returns the problem
// with s, or "".
func parseRegistryURL(s string) (fakeRegistryURL, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return fakeRegistryURL{}, "is empty"
	}
	scheme, rest, found := strings.Cut(s, "://")
	if !found {
		scheme, rest = "https", s
	}
	scheme = strings.ToLower(scheme)
	switch {
	case scheme != "https" && scheme != "http":
		return fakeRegistryURL{}, "has a scheme other than https:// and http://"
	case strings.Contains(rest, "@"):
		return fakeRegistryURL{}, "has user info: give the username and the password apart"
	case strings.Contains(rest, "?"):
		return fakeRegistryURL{}, "has a query"
	case strings.Contains(rest, "#"):
		return fakeRegistryURL{}, "has a fragment"
	}
	authority, path, _ := strings.Cut(rest, "/")
	if authority == "" || strings.ContainsFunc(authority, unicode.IsSpace) {
		return fakeRegistryURL{}, "has a host that isn't a DNS name of up to 253 characters, an IPv4 address or an IPv6 address in brackets"
	}
	host := strings.ToLower(authority)
	if path = strings.TrimRight(path, "/"); path != "" {
		path = "/" + path
	}
	return fakeRegistryURL{url: scheme + "://" + host + path, scheme: scheme, host: host}, ""
}

// addRegistry adds to p a registry named name, at rawURL, which the master
// signs in to as username with password, created at fakeCreated, and
// returns it.
func (f *fakeAPI) addRegistry(p *fakeProject, name, rawURL, username, password string) *fakeRegistry {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, _ := parseRegistryURL(rawURL)
	f.nextID++
	g := &fakeRegistry{
		id: fmt.Sprintf("reg-%04d", f.nextID), name: name, url: u.url, host: u.host,
		username: username, password: password, created: fakeCreated, updated: fakeCreated,
	}
	p.registries = append(p.registries, g)
	return g
}

// fakeRegistryRequest is the body of the registries' operations: POST
// /projects/{id}/registries, POST .../registries/test and PATCH
// .../registries/{registry_id}, whose fields are each nil when they're
// missing.
type fakeRegistryRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	URL         *string `json:"url"`
	Username    *string `json:"username"`
	Password    *string `json:"password"`
}

// serveRegistries answers the operations of the registries of the project
// with projectID, of the user with email, below /projects/{id}/registries,
// at rest: GET and POST of the list, POST test, and GET, PATCH and DELETE
// of a registry, and POST of its test. As the API does, it checks first
// that the user sees the project, which is a 404 otherwise, and holds the
// operation's permission; then that the registry exists in the project;
// and then the operation, in the API's order.
func (f *fakeAPI) serveRegistries(w http.ResponseWriter, r *http.Request, email, projectID, rest string, body []byte) {
	registryID, action, _ := strings.Cut(rest, "/")
	ops := map[string]string{}
	switch {
	case rest == "":
		ops = map[string]string{http.MethodGet: "registries.read", http.MethodPost: "registries.create"}
	case rest == "test":
		ops = map[string]string{http.MethodPost: "registries.create"}
	case action == "":
		ops = map[string]string{http.MethodGet: "registries.read", http.MethodPatch: "registries.update", http.MethodDelete: "registries.delete"}
	case action == "test":
		ops = map[string]string{http.MethodPost: "registries.read"}
	}
	need, ok := ops[r.Method]
	if !ok {
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	var in fakeRegistryRequest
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
		for _, g := range p.registries {
			items = append(items, g.json())
		}
		writePage(w, r, items)
		return
	case rest == "":
		f.createRegistry(w, p, in)
		return
	case rest == "test":
		f.testCredentials(w, in)
		return
	}
	i := slices.IndexFunc(p.registries, func(g *fakeRegistry) bool { return g.id == registryID })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "registry_not_found", "the registry doesn't exist")
		return
	}
	g := p.registries[i]
	switch {
	case action != "":
		scheme := "https"
		if g.insecure() {
			scheme = "http"
		}
		writeJSON(w, http.StatusOK, registryTest(scheme, g.host, g.username, g.password))
	case r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, g.json())
	case r.Method == http.MethodPatch:
		f.updateRegistry(w, p, g, in)
	default:
		p.registries = slices.DeleteFunc(p.registries, func(other *fakeRegistry) bool { return other == g })
		w.WriteHeader(http.StatusNoContent)
	}
}

// require sets each of fields, the required fields of a request, that's
// missing to "". The UI sends each, so the fake checks one that's missing
// as empty, rather than with the API's own problem.
func require(fields ...**string) {
	for _, field := range fields {
		if *field == nil {
			*field = new(string)
		}
	}
}

// checkRegistryFields checks the fields of in that are set, as the API
// does, all at once, and answers a 422 validation_failed with the problem
// of each that's invalid. It returns in's URL, parsed, if it has one, and
// reports whether the fields are valid.
func checkRegistryFields(w http.ResponseWriter, in fakeRegistryRequest) (fakeRegistryURL, bool) {
	var errs []fieldProblem
	problem := func(field, message string) {
		errs = append(errs, fieldProblem{Location: "body." + field, Message: message})
	}
	if in.Name != nil {
		switch name := strings.TrimSpace(*in.Name); {
		case name == "":
			problem("name", "is empty")
		case utf8.RuneCountInString(name) > 100:
			problem("name", "is longer than 100 characters")
		case strings.ContainsFunc(name, unicode.IsControl):
			problem("name", "has a control character")
		}
	}
	if in.Description != nil && utf8.RuneCountInString(*in.Description) > 10000 {
		problem("description", "is longer than 10000 characters")
	}
	var u fakeRegistryURL
	if in.URL != nil {
		var p string
		if u, p = parseRegistryURL(*in.URL); p != "" {
			problem("url", p)
		}
	}
	if in.Username != nil {
		switch username := *in.Username; {
		case username == "":
			problem("username", "is empty")
		case strings.Contains(username, ":"):
			problem("username", "has a colon, which basic authentication can't send in a username")
		case strings.TrimSpace(username) != username:
			problem("username", "starts or ends with whitespace")
		}
	}
	if in.Password != nil {
		switch {
		case *in.Password == "":
			problem("password", "is empty")
		case len(*in.Password) > 4096:
			problem("password", "is longer than 4096 bytes")
		}
	}
	if len(errs) > 0 {
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the request is invalid", errs...)
		return u, false
	}
	return u, true
}

// registryTest returns how a test of the registry at host, over scheme,
// went, as the API shows it, with username and password: the
// registry at host must be one of fakeRegistryServers, reached over the
// scheme that it serves, and accept the credentials.
func registryTest(scheme, host, username, password string) map[string]any {
	subject := "the registry at " + host
	hostname, _, _ := strings.Cut(host, ":")
	srv, known := fakeRegistryServers[host]
	code, message := registryTestOK, subject+" accepted the credentials"
	switch {
	case hostname == "localhost" || strings.HasPrefix(hostname, "127."):
		code, message = registryTestAddressNotAllowed, subject+" is at an address that tests don't connect to: "+
			"a loopback, link-local, multicast or unspecified address, one of 0.0.0.0/8, or a cloud's metadata service"
	case hostname == fakeSlowAddress:
		code, message = registryTestTimeout, "the test didn't finish within 10s: "+subject+" didn't answer in time"
	case !known:
		code, message = registryTestUnreachable, "the host of "+subject+" doesn't resolve"
	case srv.plain && scheme == "https":
		code, message = registryTestTLSError, subject+" didn't answer with TLS: it may serve http:// only"
	case !srv.plain && scheme == "http":
		code, message = registryTestUnreachable, subject+" refused the connection: nothing listens on the port"
	case srv.passwords[username] != password:
		code, message = registryTestAuthFailed, subject+" refused the credentials"
	}
	return map[string]any{"ok": code == registryTestOK, "code": code, "message": message, "insecure": scheme == "http"}
}

// testCredentials answers POST /projects/{id}/registries/test: how a test
// of in's credentials went, with a 200 even when it failed. It saves
// nothing.
func (f *fakeAPI) testCredentials(w http.ResponseWriter, in fakeRegistryRequest) {
	in = fakeRegistryRequest{URL: in.URL, Username: in.Username, Password: in.Password}
	require(&in.URL, &in.Username, &in.Password)
	u, ok := checkRegistryFields(w, in)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, registryTest(u.scheme, u.host, *in.Username, *in.Password))
}

// writeRegistryTakenLocked answers the API's 409 should a registry of p
// other than except have next's name, or else its host, and reports
// whether one does.
func writeRegistryTakenLocked(w http.ResponseWriter, p *fakeProject, next, except *fakeRegistry) bool {
	others := slices.DeleteFunc(slices.Clone(p.registries), func(g *fakeRegistry) bool { return g == except })
	switch {
	case slices.ContainsFunc(others, func(g *fakeRegistry) bool { return g.name == next.name }):
		writeProblem(w, http.StatusConflict, "registry_name_taken", "the project has a registry with this name",
			fieldProblem{Location: "body.name", Message: "is taken"})
	case slices.ContainsFunc(others, func(g *fakeRegistry) bool { return g.host == next.host }):
		writeProblem(w, http.StatusConflict, "registry_host_taken", "the project has a registry for this host",
			fieldProblem{Location: "body.url", Message: "has a host that another registry of the project has"})
	default:
		return false
	}
	return true
}

// createRegistry answers POST /projects/{id}/registries of p, in the API's
// order: the fields must be valid, and then the name and the host free. It
// doesn't test the credentials. A name of brokenName gets a 500.
func (f *fakeAPI) createRegistry(w http.ResponseWriter, p *fakeProject, in fakeRegistryRequest) {
	if deref(in.Name) == brokenName {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	require(&in.Name, &in.Description, &in.URL, &in.Username, &in.Password)
	u, ok := checkRegistryFields(w, in)
	if !ok {
		return
	}
	g := &fakeRegistry{
		name: strings.TrimSpace(*in.Name), description: *in.Description, url: u.url, host: u.host,
		username: *in.Username, password: *in.Password,
	}
	if writeRegistryTakenLocked(w, p, g, nil) {
		return
	}
	f.nextID++
	g.id = fmt.Sprintf("reg-%04d", f.nextID)
	g.created = time.Now()
	g.updated = g.created
	p.registries = append(p.registries, g)
	writeJSON(w, http.StatusCreated, g.json())
}

// updateRegistry answers PATCH /projects/{id}/registries/{registry_id} of
// g, a registry of p, in the API's order: the fields that the request has
// must be valid; a change of the URL's host, or of its scheme to http://,
// needs the password; and then the name and the host must be free. A
// request that changes nothing leaves the registry as it is, when it was
// updated too. A name of brokenName gets a 500.
func (f *fakeAPI) updateRegistry(w http.ResponseWriter, p *fakeProject, g *fakeRegistry, in fakeRegistryRequest) {
	if deref(in.Name) == brokenName {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	u, ok := checkRegistryFields(w, in)
	if !ok {
		return
	}
	next := *g
	if in.Name != nil {
		next.name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		next.description = *in.Description
	}
	if in.URL != nil && u.url != g.url {
		if in.Password == nil && (u.host != g.host || u.scheme == "http" && !g.insecure()) {
			writeProblem(w, http.StatusUnprocessableEntity, "validation_failed",
				"a change of the registry's host, or of its scheme to http://, needs the password again",
				fieldProblem{Location: "body.password", Message: "is required when the URL's host, or its scheme to http://, changes"})
			return
		}
		next.url, next.host = u.url, u.host
	}
	if in.Username != nil {
		next.username = *in.Username
	}
	if in.Password != nil {
		next.password = *in.Password
	}
	if next == *g && in.Password == nil {
		writeJSON(w, http.StatusOK, g.json())
		return
	}
	if writeRegistryTakenLocked(w, p, &next, g) {
		return
	}
	next.updated = time.Now()
	*g = next
	writeJSON(w, http.StatusOK, g.json())
}
