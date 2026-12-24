package web

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// The messages of the 403 pages of the SSH keys' pages, which say what each
// takes.
const (
	sshKeysNotAllowed      = "Seeing the project's SSH keys requires the permission ssh_keys.read."
	addSSHKeyNotAllowed    = "Adding an SSH key requires the permission ssh_keys.create."
	updateSSHKeyNotAllowed = "Changing an SSH key requires the permission ssh_keys.update."
	deleteSSHKeyNotAllowed = "Deleting an SSH key requires the permission ssh_keys.delete."
)

// The sources of a new SSH key, which Add SSH key's switch chooses: the
// master generates it, or the user pastes a private key that they have.
const (
	sourceGenerate = "generate"
	sourcePaste    = "paste"
)

// The SSH keys' types, as SSH names them.
const (
	keyTypeEd25519   = "ssh-ed25519"
	keyTypeECDSAP256 = "ecdsa-sha2-nistp256"
	keyTypeECDSAP384 = "ecdsa-sha2-nistp384"
	keyTypeECDSAP521 = "ecdsa-sha2-nistp521"
	keyTypeRSA       = "ssh-rsa"
)

// apiSSHKey is an SSH key of a project, with which the master signs in to
// its servers, as the API returns it: never with its private key, which no
// page shows. The UI leaves out who created and last changed it: they're
// user IDs, which only the holders of users.read can look up.
type apiSSHKey struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Description is "" for none.
	Description string `json:"description"`
	// KeyType is the key's type, as SSH names it, such as ssh-ed25519.
	KeyType string `json:"key_type"`
	// PublicKey is the line that a server's ~/.ssh/authorized_keys needs
	// for the master to sign in with the key, and Fingerprint its SHA-256
	// fingerprint, as ssh-keygen -l prints it.
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
	// The key material never changes: UpdatedAt is when the key's name or
	// description last did.
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Notes are the notes that reference it, which its get shows (NOTE-03).
	Notes []apiLinkedNote `json:"notes"`
}

// sshKeyRequest is the body of POST /projects/{id}/ssh-keys, which either
// generates a key or imports PrivateKey, and of PATCH
// /projects/{id}/ssh-keys/{ssh_key_id}, which takes neither: the key
// material never changes.
type sshKeyRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Generate    bool   `json:"generate,omitempty"`
	PrivateKey  string `json:"private_key,omitempty"`
}

// sshKeysPath returns the path of the project's SSH keys, below which are
// their pages, and sshKeyPath that of the page of the key with id.
func (p apiProject) sshKeysPath() string { return projectPath(p.ID) + "/ssh-keys" }
func (p apiProject) sshKeyPath(id string) string {
	return p.sshKeysPath() + "/" + url.PathEscape(id)
}

// newSSHKeyPath returns the path of Add SSH key's form, for a key from
// source.
func (p apiProject) newSSHKeyPath(source string) string {
	return p.sshKeysPath() + "/new?" + url.Values{"source": {source}}.Encode()
}

// apiSSHKeysPath returns the path, in the API, of the SSH keys of the
// project with id, and apiSSHKeyPath that of its key with keyID.
func apiSSHKeysPath(projectID string) string {
	return "/projects/" + url.PathEscape(projectID) + "/ssh-keys"
}

func apiSSHKeyPath(projectID, keyID string) string {
	return apiSSHKeysPath(projectID) + "/" + url.PathEscape(keyID)
}

// sshKeys returns the SSH keys of the project with id, in the order of
// their IDs, which is the order that they were added in.
func (c *apiClient) sshKeys(projectID string) ([]apiSSHKey, error) {
	return listAll[apiSSHKey](c, apiSSHKeysPath(projectID))
}

// sshKey returns the SSH key with keyID of the project with projectID. One
// that doesn't exist, or that's another project's, is a 404
// ssh_key_not_found.
func (c *apiClient) sshKey(projectID, keyID string) (apiSSHKey, error) {
	var k apiSSHKey
	err := c.call(http.MethodGet, apiSSHKeyPath(projectID, keyID), nil, &k)
	return k, err
}

// createSSHKey adds an SSH key to the project with projectID: one that the
// master generates, or one that it imports from a private key.
func (c *apiClient) createSSHKey(projectID string, in sshKeyRequest) (apiSSHKey, error) {
	var k apiSSHKey
	err := c.call(http.MethodPost, apiSSHKeysPath(projectID), in, &k)
	return k, err
}

// updateSSHKey changes the name and the description of the SSH key with
// keyID of the project with projectID.
func (c *apiClient) updateSSHKey(projectID, keyID, name, description string) error {
	in := sshKeyRequest{Name: name, Description: description}
	return c.call(http.MethodPatch, apiSSHKeyPath(projectID, keyID), in, nil)
}

// deleteSSHKey deletes the SSH key with keyID of the project with
// projectID, which no server may use.
func (c *apiClient) deleteSSHKey(projectID, keyID string) error {
	return c.call(http.MethodDelete, apiSSHKeyPath(projectID, keyID), nil, nil)
}

// keyTypeLabel names an SSH key's type, such as ssh-ed25519: "Ed25519".
func keyTypeLabel(keyType string) string {
	switch keyType {
	case keyTypeEd25519:
		return "Ed25519"
	case keyTypeECDSAP256:
		return "ECDSA, P-256"
	case keyTypeECDSAP384:
		return "ECDSA, P-384"
	case keyTypeECDSAP521:
		return "ECDSA, P-521"
	case keyTypeRSA:
		return "RSA"
	}
	return keyType
}

// pageSSHKey is the SSH key that a key's page, or the form that deletes
// it, is about.
type pageSSHKey struct {
	apiSSHKey
	project apiProject
}

// path and deletePath return the paths of the key's page and of the form
// that deletes it.
func (k pageSSHKey) path() string       { return k.project.sshKeyPath(k.ID) }
func (k pageSSHKey) deletePath() string { return k.path() + "/delete" }

// summary says what the key is, under its name on the form that deletes
// it: "Ed25519, SHA256:…".
func (k pageSSHKey) summary() string {
	return keyTypeLabel(k.KeyType) + ", " + k.Fingerprint
}

// sshKeyListView is the list of a project's SSH keys, with Add SSH key for
// those who may add one.
type sshKeyListView struct {
	project apiProject
	keys    []apiSSHKey
	canAdd  bool
}

// empty is what the list says when it has no keys.
func (v sshKeyListView) empty() string {
	if v.canAdd {
		return "The project has no SSH keys yet. Add one, then add its public key to the servers that the master manages."
	}
	return "The project has no SSH keys yet."
}

// sshKeyForm is the form of an SSH key: Add SSH key's, which generates a
// key or imports a private key, and a key's page's, which changes its name
// and description, for those who may.
type sshKeyForm struct {
	// action is the path that the form posts to: its page's, with the
	// source of the key that Add SSH key adds.
	action string
	// source is the new key's, which Add SSH key's switch chooses, or ""
	// for a key's page: the key material never changes.
	source            string
	name, description formField
	// privateKey is the private key to import, for a key that the user
	// pastes, or nil. The form never shows one: should its post fail, the
	// field is empty again, and its hint says to paste the key again.
	privateKey *formField
	// failed is what the form's post failed with, or nil.
	failed *alert
}

// newSSHKeyForm returns the form of a key, which posts to action, with name
// and description, and a field for a private key if source is paste.
func newSSHKeyForm(action, source, name, description string) sshKeyForm {
	f := sshKeyForm{action: action, source: source}
	pf := newProjectForm(name, description)
	f.name, f.description = pf.name, pf.description
	if source == sourcePaste {
		f.privateKey = &formField{
			id: "private-key", name: "private_key", label: "Private key", autocomplete: "off", required: true,
			rows: 8, code: true,
			hint: "One private key, without a passphrase, as ssh-keygen or openssl writes it: Ed25519, ECDSA on P-256, P-384 or P-521, " +
				"or RSA of at least 2,048 bits. Up to 16 KiB.",
		}
	}
	return f
}

// newSSHKeySource returns the source that Add SSH key's ?source= names:
// generate, unless it's paste.
func newSSHKeySource(r *http.Request) string {
	if r.URL.Query().Get("source") == sourcePaste {
		return sourcePaste
	}
	return sourceGenerate
}

// sourceHint is the hint of Add SSH key's source switch.
const sourceHint = "The master generates an Ed25519 key, or imports one that you paste. " +
	"Either way, it stores the private key encrypted, and no page shows it. Switching clears the form."

// sourceChoices returns the links of the source switch of f, Add SSH
// key's form, in proj.
func (f sshKeyForm) sourceChoices(proj apiProject) []switchLink {
	return []switchLink{
		{label: "Generate", href: proj.newSSHKeyPath(sourceGenerate), current: f.source == sourceGenerate},
		{label: "Paste", href: proj.newSSHKeyPath(sourcePaste), current: f.source == sourcePaste},
	}
}

// pasteAgain empties the form's private key, if it has one, after its post
// failed: the page never shows a private key, so the user pastes it again.
func (f *sshKeyForm) pasteAgain() {
	if f.privateKey == nil {
		return
	}
	f.privateKey.value = ""
	f.privateKey.hint = "Paste the private key again: no page shows one, not even the one that you just pasted."
}

// newSSHKeyView is Add SSH key's form, in its project.
type newSSHKeyView struct {
	project apiProject
	form    sshKeyForm
}

// sshKeyView is an SSH key's page: its public key and fingerprint, to copy;
// the form of its name and description, for those who may change them; and
// the way to delete it, for those who may.
type sshKeyView struct {
	key pageSSHKey
	// form is the key's form, or nil for those who may only see it.
	form      *sshKeyForm
	canDelete bool
	// notes are the notes about it (UI-41), or nil.
	notes *notesBoxView
}

// newSSHKeyPageView returns the page of k, for v: with its form, filled
// with name and description, if v may change it.
func newSSHKeyPageView(v *viewer, k pageSSHKey, name, description string) sshKeyView {
	kv := sshKeyView{key: k, canDelete: v.perms.canInProject("ssh_keys.delete")}
	if v.perms.canInProject("ssh_keys.update") {
		f := newSSHKeyForm(k.path(), "", name, description)
		kv.form = &f
	}
	return kv
}

// deleteSSHKeyView is the form that deletes an SSH key, and what its post
// failed with.
type deleteSSHKeyView struct {
	key    pageSSHKey
	failed *alert
}

// privateKeyProblems are the codes of the API's errors about a private key
// that it can't import: of a type that it doesn't support, protected by a
// passphrase, or not a private key at all.
var privateKeyProblems = []string{"ssh_key_unsupported", "ssh_key_passphrase_protected", "ssh_key_invalid"}

// sshKeyFailed returns the notice above f, an SSH key's form whose post
// failed with err, titled title, and the status to answer with. It puts
// the errors of the form's fields under them: a name that's taken, a
// private key that the API can't import, or none, and the errors of the
// API's validation. The API's other refusals, which the form can't cause,
// get a notice with the API's detail, and any other error formFailed's.
func (s *server) sshKeyFailed(w http.ResponseWriter, r *http.Request, err error, title string, f *sshKeyForm) (*alert, int) {
	e, ok := asAPIError(err)
	switch {
	case !ok:
	case e.code == "ssh_key_name_taken":
		f.name.err = fieldError(f.name.label, "is taken")
		return &alert{kind: noticeError, title: title, message: fixBelow(1)}, http.StatusConflict
	case f.privateKey != nil && slices.Contains(privateKeyProblems, e.code):
		f.privateKey.err = privateKeyError(e, f.privateKey.label)
		return &alert{kind: noticeError, title: title, message: fixBelow(1)}, e.status
	case f.privateKey != nil && e.code == "validation_failed" && hasLocation(e, "body"):
		// The form posted no private key: the API has neither it nor
		// generate: true.
		f.privateKey.err = "Paste a private key."
		return &alert{kind: noticeError, title: title, message: fixBelow(1)}, e.status
	case e.code != "validation_failed" && (e.status == http.StatusConflict || e.status == http.StatusUnprocessableEntity):
		return &alert{kind: noticeError, title: title, message: sentence(e.detail)}, e.status
	}
	fields := []*formField{&f.name, &f.description}
	if f.privateKey != nil {
		fields = append(fields, f.privateKey)
	}
	return s.formFailed(w, r, err, title, fields...)
}

// privateKeyError returns the error of the private key field, labeled
// label, that the API couldn't import, e: its field's message, as the
// field's error, with what to do about it.
func privateKeyError(e *apiError, label string) string {
	msg := ""
	for _, f := range e.fields {
		if f.Location == "body.private_key" {
			msg = f.Message
			break
		}
	}
	if msg == "" {
		return sentence(e.detail)
	}
	switch e.code {
	case "ssh_key_unsupported":
		return fieldError(label, msg) +
			" Paste an Ed25519 key, an ECDSA key on P-256, P-384 or P-521, or an RSA key of at least 2,048 bits."
	case "ssh_key_passphrase_protected":
		return fieldError(label, msg) +
			" The master uses its keys unattended: remove the passphrase from a copy of the key, as with ssh-keygen -p, and paste that."
	}
	return fieldError(label, msg)
}

// hasLocation reports whether one of e's errors is at location.
func hasLocation(e *apiError, location string) bool {
	return slices.ContainsFunc(e.fields, func(f fieldProblem) bool { return f.Location == location })
}

// sshKeyInUse returns the message of the notice of a key that the API won't
// delete, err, a 409 ssh_key_in_use, whose errors name the servers that use
// it. It's the problem's detail should they be missing.
func sshKeyInUse(err error) string {
	e, _ := asAPIError(err)
	var servers []string
	for _, f := range e.fields {
		if strings.HasPrefix(f.Location, "servers[") && strings.HasSuffix(f.Location, "].name") {
			servers = append(servers, f.Message)
		}
	}
	switch len(servers) {
	case 0:
		return sentence(e.detail)
	case 1:
		return "The server " + servers[0] + " uses it. Give the server another SSH key, or delete it, first."
	}
	return "The servers " + andList(servers) + " use it. Give them another SSH key, or delete them, first."
}

// loadSSHKey returns the SSH key of proj whose ID the path has. Should the
// API fail, as for a key that doesn't exist, it answers with failPage, and
// ok is false.
func (s *server) loadSSHKey(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) (k pageSSHKey, ok bool) {
	key, err := v.api.sshKey(proj.ID, r.PathValue("key_id"))
	if err != nil {
		s.failPage(w, r, v, err)
		return pageSSHKey{}, false
	}
	return pageSSHKey{apiSSHKey: key, project: proj}, true
}

// sshKeyList serves GET /projects/{id}/ssh-keys: the project's SSH keys,
// with Add SSH key for those who may add one.
func (s *server) sshKeyList(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("ssh_keys.read") {
		s.notAllowed(w, r, v, sshKeysNotAllowed)
		return
	}
	keys, err := v.api.sshKeys(proj.ID)
	if err != nil {
		s.failPage(w, r, v, err)
		return
	}
	lv := sshKeyListView{project: proj, keys: keys, canAdd: v.perms.canInProject("ssh_keys.create")}
	s.render(w, r, http.StatusOK, sshKeyListPage(s.newPage(r, v, "SSH keys"), lv))
}

// newSSHKey serves GET /projects/{id}/ssh-keys/new: the form that adds an
// SSH key from the source that ?source= names, generate unless it's
// paste.
func (s *server) newSSHKey(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("ssh_keys.create") {
		s.notAllowed(w, r, v, addSSHKeyNotAllowed)
		return
	}
	source := newSSHKeySource(r)
	f := newSSHKeyForm(proj.newSSHKeyPath(source), source, "", "")
	s.render(w, r, http.StatusOK, newSSHKeyPage(s.newPage(r, v, "Add SSH key"), newSSHKeyView{project: proj, form: f}))
}

// createSSHKey serves POST /projects/{id}/ssh-keys/new: it adds an SSH key,
// which the master generates, or which imports the private key that the
// form posted, from the source that ?source= names, and sends the browser
// to the key's page, which shows its public key. The private key goes to
// the API, and nowhere else: should the post fail, the form is without
// it.
func (s *server) createSSHKey(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("ssh_keys.create") {
		s.notAllowed(w, r, v, addSSHKeyNotAllowed)
		return
	}
	source := newSSHKeySource(r)
	f := newSSHKeyForm(proj.newSSHKeyPath(source), source, form.Get("name"), lineFeeds(form.Get("description")))
	in := sshKeyRequest{Name: f.name.value, Description: f.description.value, Generate: source == sourceGenerate}
	if source == sourcePaste {
		in.PrivateKey = lineFeeds(form.Get("private_key"))
	}
	key, err := v.api.createSSHKey(proj.ID, in)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "SSH key added."})
		http.Redirect(w, r, proj.sshKeyPath(key.ID), http.StatusSeeOther) //nolint:gosec // G710: projectPath and sshKeyPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	f.pasteAgain()
	var status int
	f.failed, status = s.sshKeyFailed(w, r, err, "SSH key not added.", &f)
	s.render(w, r, status, newSSHKeyPage(s.newPage(r, v, "Add SSH key"), newSSHKeyView{project: proj, form: f}))
}

// showSSHKey serves GET /projects/{id}/ssh-keys/{key_id}: the key's public
// key and fingerprint, with buttons that copy them; the form of its name
// and description, for the holders of ssh_keys.update; and the way to
// delete it, for those of ssh_keys.delete.
func (s *server) showSSHKey(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("ssh_keys.read") {
		s.notAllowed(w, r, v, sshKeysNotAllowed)
		return
	}
	k, ok := s.loadSSHKey(w, r, v, proj)
	if !ok {
		return
	}
	kv := newSSHKeyPageView(v, k, k.Name, k.Description)
	kv.notes = projectNotesAbout(v, "ssh_key", k.ID, "this key", k.Notes)
	s.render(w, r, http.StatusOK, sshKeyPage(s.newPage(r, v, k.Name), kv))
}

// updateSSHKey serves POST /projects/{id}/ssh-keys/{key_id}: it changes the
// key's name and description, and sends the browser back to its page.
func (s *server) updateSSHKey(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	form, ok := readForm(w, r)
	if !ok {
		return
	}
	if !v.perms.canInProject("ssh_keys.update") {
		s.notAllowed(w, r, v, updateSSHKeyNotAllowed)
		return
	}
	k, ok := s.loadSSHKey(w, r, v, proj)
	if !ok {
		return
	}
	kv := newSSHKeyPageView(v, k, form.Get("name"), lineFeeds(form.Get("description")))
	err := v.api.updateSSHKey(proj.ID, k.ID, kv.form.name.value, kv.form.description.value)
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "SSH key saved."})
		http.Redirect(w, r, k.path(), http.StatusSeeOther) //nolint:gosec // G710: projectPath and sshKeyPath escape the IDs, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	}
	var status int
	kv.form.failed, status = s.sshKeyFailed(w, r, err, "SSH key not saved.", kv.form)
	kv.notes = projectNotesAbout(v, "ssh_key", k.ID, "this key", k.Notes)
	s.render(w, r, status, sshKeyPage(s.newPage(r, v, k.Name), kv))
}

// deleteSSHKeyForm serves GET /projects/{id}/ssh-keys/{key_id}/delete: the
// form that deletes the key.
func (s *server) deleteSSHKeyForm(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if !v.perms.canInProject("ssh_keys.delete") {
		s.notAllowed(w, r, v, deleteSSHKeyNotAllowed)
		return
	}
	k, ok := s.loadSSHKey(w, r, v, proj)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, deleteSSHKeyPage(s.newPage(r, v, "Delete SSH key"), deleteSSHKeyView{key: k}))
}

// deleteSSHKey serves POST /projects/{id}/ssh-keys/{key_id}/delete: it
// deletes the key, and sends the browser to the list of keys. A key that
// servers use stays, with a 409 that names them.
func (s *server) deleteSSHKey(w http.ResponseWriter, r *http.Request, v *viewer, proj apiProject) {
	if _, ok := readForm(w, r); !ok {
		return
	}
	if !v.perms.canInProject("ssh_keys.delete") {
		s.notAllowed(w, r, v, deleteSSHKeyNotAllowed)
		return
	}
	k, ok := s.loadSSHKey(w, r, v, proj)
	if !ok {
		return
	}
	dv := deleteSSHKeyView{key: k}
	err := v.api.deleteSSHKey(proj.ID, k.ID)
	status := http.StatusConflict
	switch {
	case err == nil:
		s.setFlash(w, alert{kind: noticeSuccess, title: "SSH key deleted."})
		http.Redirect(w, r, proj.sshKeysPath(), http.StatusSeeOther) //nolint:gosec // G710: projectPath escapes the ID, so the path stays below /projects/ on this site.
		return
	case isUnauthenticated(err):
		s.toSignIn(w, r, true)
		return
	case refused(err):
		s.failPage(w, r, v, err)
		return
	case hasCode(err, "ssh_key_in_use"):
		dv.failed = &alert{kind: noticeError, title: "SSH key not deleted.", message: sshKeyInUse(err)}
	case statusOf(err) == http.StatusConflict:
		e, _ := asAPIError(err)
		dv.failed = &alert{kind: noticeError, title: "SSH key not deleted.", message: sentence(e.detail)}
	default:
		dv.failed, status = s.formFailed(w, r, err, "SSH key not deleted.")
	}
	s.render(w, r, status, deleteSSHKeyPage(s.newPage(r, v, "Delete SSH key"), dv))
}
