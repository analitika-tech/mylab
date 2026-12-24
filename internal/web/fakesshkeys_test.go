package web

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// fakeSSHKey is an SSH key of a fakeProject. The fake keeps no private
// key, as the API returns none.
type fakeSSHKey struct {
	id, name, description string
	// keyType is the key's SSH type, such as ssh-ed25519.
	keyType          string
	created, updated time.Time
	// servers are the names of the servers that use the key, sorted,
	// which keep it from being deleted.
	servers []string
}

// The private keys that the fake imports, which are PEM blocks only in
// form: an Ed25519 key in OpenSSH's format, an RSA key in PKCS #1's, an
// ECDSA key in SEC 1's, one that a passphrase protects, and a DSA key,
// whose type the API doesn't support. fakeKeyMaterial is in each, and in
// no page.
const (
	fakeKeyMaterial    = "b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQ-fake-secret"
	fakeEd25519PEM     = "-----BEGIN OPENSSH PRIVATE KEY-----\n" + fakeKeyMaterial + "\n-----END OPENSSH PRIVATE KEY-----\n"
	fakeRSAPEM         = "-----BEGIN RSA PRIVATE KEY-----\n" + fakeKeyMaterial + "\n-----END RSA PRIVATE KEY-----\n"
	fakeECDSAPEM       = "-----BEGIN EC PRIVATE KEY-----\n" + fakeKeyMaterial + "\n-----END EC PRIVATE KEY-----\n"
	fakeEncryptedPEM   = "-----BEGIN OPENSSH PRIVATE KEY-----\nENCRYPTED " + fakeKeyMaterial + "\n-----END OPENSSH PRIVATE KEY-----\n"
	fakeDSAPEM         = "-----BEGIN DSA PRIVATE KEY-----\n" + fakeKeyMaterial + "\n-----END DSA PRIVATE KEY-----\n"
	fakeMaxPrivateKey  = 16 << 10
	fakeNotPEMProblem  = "isn't a PEM block, such as the private key file that ssh-keygen writes"
	fakeKeyInUseDetail = "the SSH key is used by %d server(s), which the details list: give them another SSH key, or delete them, first"
)

// publicKey returns the key's public key, as an authorized_keys line whose
// comment is mylab:<id>, as the API's are.
func (k *fakeSSHKey) publicKey() string {
	return k.keyType + " AAAA" + base64.RawStdEncoding.EncodeToString([]byte("public "+k.id)) + " mylab:" + k.id
}

// fingerprint returns the key's SHA-256 fingerprint, as ssh-keygen -l
// prints one.
func (k *fakeSSHKey) fingerprint() string {
	return "SHA256:" + base64.RawStdEncoding.EncodeToString([]byte("fingerprint of "+k.id))
}

// json returns k as the API shows an SSH key: never with its private key.
func (k *fakeSSHKey) json() map[string]any {
	return map[string]any{
		"id": k.id, "name": k.name, "description": k.description, "key_type": k.keyType,
		"public_key": k.publicKey(), "fingerprint": k.fingerprint(),
		"created_at": k.created, "created_by": "u-creator", "updated_at": k.updated, "updated_by": "u-creator",
	}
}

// addSSHKey adds to p an SSH key named name, of keyType, created at
// fakeCreated, which the servers named servers use, and returns it.
func (f *fakeAPI) addSSHKey(p *fakeProject, name, keyType string, servers ...string) *fakeSSHKey {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addSSHKeyLocked(p, name, "", keyType, fakeCreated, servers)
}

func (f *fakeAPI) addSSHKeyLocked(p *fakeProject, name, description, keyType string, created time.Time, servers []string) *fakeSSHKey {
	f.nextID++
	k := &fakeSSHKey{
		id: fmt.Sprintf("key-%04d", f.nextID), name: name, description: description, keyType: keyType,
		created: created, updated: created, servers: slices.Sorted(slices.Values(servers)),
	}
	p.sshKeys = append(p.sshKeys, k)
	return k
}

// sshKeyNamedLocked returns p's SSH key named name, other than the one with
// the ID except, or nil if there's none.
func (p *fakeProject) sshKeyNamedLocked(name, except string) *fakeSSHKey {
	for _, k := range p.sshKeys {
		if k.name == name && k.id != except {
			return k
		}
	}
	return nil
}

// fakeSSHKeyRequest is the body of POST /projects/{id}/ssh-keys, and of
// PATCH /projects/{id}/ssh-keys/{ssh_key_id}, which takes only a name and a
// description, each nil when it's missing.
type fakeSSHKeyRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	Generate    bool    `json:"generate"`
	PrivateKey  string  `json:"private_key"`
}

// serveSSHKeys answers the operations of the SSH keys of the project with
// projectID, of the user with email: GET and POST /projects/{id}/ssh-keys,
// and when keyID isn't "", GET, PATCH and DELETE
// /projects/{id}/ssh-keys/{ssh_key_id}. As the API does, it checks first
// that the user sees the project, which is a 404 otherwise, and holds the
// operation's permission; then that the key exists in the project; and
// then the operation, in the API's order.
func (f *fakeAPI) serveSSHKeys(w http.ResponseWriter, r *http.Request, email, projectID, keyID string, body []byte) {
	ops := map[string]string{http.MethodGet: "ssh_keys.read", http.MethodPost: "ssh_keys.create"}
	if keyID != "" {
		ops = map[string]string{http.MethodGet: "ssh_keys.read", http.MethodPatch: "ssh_keys.update", http.MethodDelete: "ssh_keys.delete"}
	}
	need, ok := ops[r.Method]
	if !ok {
		writeProblem(w, http.StatusMethodNotAllowed, "method_not_allowed", "the method isn't allowed")
		return
	}
	var in fakeSSHKeyRequest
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
	case keyID == "" && r.Method == http.MethodGet:
		items := []map[string]any{}
		for _, k := range p.sshKeys {
			items = append(items, k.json())
		}
		writePage(w, r, items)
		return
	case keyID == "":
		f.createSSHKey(w, p, in)
		return
	}
	i := slices.IndexFunc(p.sshKeys, func(k *fakeSSHKey) bool { return k.id == keyID })
	if i < 0 {
		writeProblem(w, http.StatusNotFound, "ssh_key_not_found", "the SSH key doesn't exist")
		return
	}
	k := p.sshKeys[i]
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, k.json())
	case http.MethodPatch:
		updateSSHKey(w, p, k, in)
	default:
		deleteSSHKey(w, p, k)
	}
}

// createSSHKey answers POST /projects/{id}/ssh-keys of p, in the API's
// order: the name, trimmed, and the description must be valid; the request
// must either generate a key or import a private key; and the private key
// must be one that importKey takes. Then the name must be free. A name of
// brokenName gets a 500.
func (f *fakeAPI) createSSHKey(w http.ResponseWriter, p *fakeProject, in fakeSSHKeyRequest) {
	name, description := "", ""
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		description = *in.Description
	}
	if name == brokenName {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	if !checkProjectFields(w, name, description) {
		return
	}
	switch {
	case in.Generate && in.PrivateKey != "":
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed",
			"a new SSH key is either generated or imported: send generate: true or a private_key, not both",
			fieldProblem{Location: "body", Message: "has both generate: true and a private_key"})
		return
	case !in.Generate && in.PrivateKey == "":
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "a new SSH key needs generate: true, or a private_key to import",
			fieldProblem{Location: "body", Message: "has neither generate: true nor a private_key"})
		return
	case len(in.PrivateKey) > fakeMaxPrivateKey:
		writeProblem(w, http.StatusUnprocessableEntity, "validation_failed", "the private key is too long",
			fieldProblem{Location: "body.private_key", Message: "is longer than " + strconv.Itoa(fakeMaxPrivateKey) + " bytes"})
		return
	}
	keyType := "ssh-ed25519"
	if !in.Generate {
		var ok bool
		if keyType, ok = importKey(w, in.PrivateKey); !ok {
			return
		}
	}
	if p.sshKeyNamedLocked(name, "") != nil {
		writeSSHKeyNameTaken(w)
		return
	}
	k := f.addSSHKeyLocked(p, name, description, keyType, time.Now(), nil)
	writeJSON(w, http.StatusCreated, k.json())
}

// importKey returns the type of the key whose private key is pem, as the
// fake reads it: by its PEM block's type. One that isn't a PEM block, that
// a passphrase protects, or that's a DSA key gets the API's 422, and ok is
// false.
func importKey(w http.ResponseWriter, pem string) (keyType string, ok bool) {
	problem := func(code, detail, message string) (string, bool) {
		writeProblem(w, http.StatusUnprocessableEntity, code, detail, fieldProblem{Location: "body.private_key", Message: message})
		return "", false
	}
	switch {
	case !strings.HasPrefix(pem, "-----BEGIN "):
		return problem("ssh_key_invalid", "the private key isn't a PEM block of a private key in the OpenSSH, PKCS #1, PKCS #8 or SEC 1 format",
			fakeNotPEMProblem)
	case strings.Contains(pem, "ENCRYPTED"):
		return problem("ssh_key_passphrase_protected", "the private key is protected by a passphrase", "is protected by a passphrase")
	case strings.HasPrefix(pem, "-----BEGIN DSA "):
		return problem("ssh_key_unsupported", "the key's type, DSA, isn't supported", "is of the unsupported type DSA")
	case strings.HasPrefix(pem, "-----BEGIN RSA "):
		return "ssh-rsa", true
	case strings.HasPrefix(pem, "-----BEGIN EC "):
		return "ecdsa-sha2-nistp256", true
	}
	return "ssh-ed25519", true
}

// updateSSHKey answers PATCH /projects/{id}/ssh-keys/{ssh_key_id} of k, a
// key of p: it changes the fields that the request has, which must be
// valid, to a name that no other key of p has. A name of brokenName gets a
// 500.
func updateSSHKey(w http.ResponseWriter, p *fakeProject, k *fakeSSHKey, in fakeSSHKeyRequest) {
	name, description := k.name, k.description
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		description = *in.Description
	}
	if name == brokenName {
		writeProblem(w, http.StatusInternalServerError, "internal", "internal server error")
		return
	}
	if !checkProjectFields(w, name, description) {
		return
	}
	if p.sshKeyNamedLocked(name, k.id) != nil {
		writeSSHKeyNameTaken(w)
		return
	}
	k.name, k.description, k.updated = name, description, time.Now()
	writeJSON(w, http.StatusOK, k.json())
}

// deleteSSHKey answers DELETE /projects/{id}/ssh-keys/{ssh_key_id} of k, a
// key of p: one that servers use stays, with a 409 whose errors list them,
// by name, as the API's do.
func deleteSSHKey(w http.ResponseWriter, p *fakeProject, k *fakeSSHKey) {
	if len(k.servers) > 0 {
		var errs []fieldProblem
		for i, server := range k.servers {
			at := "servers[" + strconv.Itoa(i) + "]"
			errs = append(errs,
				fieldProblem{Location: at + ".id", Message: "srv-" + server},
				fieldProblem{Location: at + ".name", Message: server})
		}
		writeProblem(w, http.StatusConflict, "ssh_key_in_use", fmt.Sprintf(fakeKeyInUseDetail, len(k.servers)), errs...)
		return
	}
	p.sshKeys = slices.DeleteFunc(p.sshKeys, func(other *fakeSSHKey) bool { return other == k })
	w.WriteHeader(http.StatusNoContent)
}

func writeSSHKeyNameTaken(w http.ResponseWriter) {
	writeProblem(w, http.StatusConflict, "ssh_key_name_taken", "the project has an SSH key with this name",
		fieldProblem{Location: "body.name", Message: "is taken"})
}
