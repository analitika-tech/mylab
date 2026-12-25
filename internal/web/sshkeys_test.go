package web

import (
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The users of the SSH keys' tests, besides the fake's admin, who holds no
// role in Lab, but may do anything in it, and its member, who maintains
// it, and so only reads its keys: one who views it, without ssh_keys.read,
// and one who holds keyRenamer, a custom project role that may read and
// change its keys, but not delete them.
const (
	viewerEmail  = "vic@lab.test"
	renamerEmail = "ren@lab.test"
	keyRenamer   = "key-renamer"
)

// The HTML of the SSH keys' pages that the tests look for.
const (
	privateKeyPrefix = `<textarea id="private-key" name="private_key" rows="8" class="field font-mono text-code-02" spellcheck="false" autocomplete="off" required`
	privateKeyHint   = "One private key, without a passphrase, as ssh-keygen or openssl writes it: Ed25519, ECDSA on P-256, P-384 or P-521, " +
		"or RSA of at least 2,048 bits. Up to 16 KiB."
	pasteAgainHint = "Paste the private key again: no page shows one, not even the one that you just pasted."
)

// withSSHKeysLab adds the users of the SSH keys' tests, and keyRenamer, to
// api, which has the fake's admin and member, and returns Lab, a project
// without keys.
func withSSHKeysLab(api *fakeAPI) *fakeProject {
	api.addUser(viewerEmail, "Vic Viewer", "")
	api.addUser(renamerEmail, "Ren Renamer", "")
	api.addRole(keyRenamer, "project", []string{"project.read", "ssh_keys.read", "ssh_keys.update"})
	return api.addProject("Lab", map[string][]string{
		memberEmail: {"maintainer"}, viewerEmail: {"viewer"}, renamerEmail: {keyRenamer},
	})
}

func sshKeysURL(p *fakeProject) string { return "/projects/" + p.id + "/ssh-keys" }
func sshKeyURL(p *fakeProject, k *fakeSSHKey) string {
	return sshKeysURL(p) + "/" + k.id
}

// apiSSHKeyCall returns the path, in the API, of k, a key of p.
func apiSSHKeyCall(p *fakeProject, k *fakeSSHKey) string { return apiSSHKeyPath(p.id, k.id) }

// sshKeysNavCurrent is the side navigation's SSH keys link, current.
func sshKeysNavCurrent(p *fakeProject) string {
	return `<a href="` + sshKeysURL(p) + `" class="sidenav-link" aria-current="page">`
}

// checkNoPrivateKey fails the test if rec's page shows any of a private
// key's material, which no page may.
func checkNoPrivateKey(t *testing.T, name string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if strings.Contains(rec.Body.String(), fakeKeyMaterial) || strings.Contains(rec.Body.String(), "PRIVATE KEY") {
		t.Errorf("%s: the page shows a private key", name)
	}
}

func TestSSHKeysSignedOut(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withSSHKeysLab(api)
	k := api.addSSHKey(lab, "deploy", keyTypeEd25519)
	b := newBrowser(t, Config{}, api, nil)
	for _, target := range []string{sshKeysURL(lab), sshKeysURL(lab) + "/new", sshKeyURL(lab, k), sshKeyURL(lab, k) + "/delete"} {
		checkRedirect(t, "GET "+target+", signed out", b.get(target), "/sign-in?next="+url.QueryEscape(target))
	}
	for _, target := range []string{sshKeysURL(lab) + "/new?source=paste", sshKeyURL(lab, k), sshKeyURL(lab, k) + "/delete"} {
		checkRedirect(t, "POST "+target+", signed out", b.post(target, map[string]string{"name": "x", "private_key": fakeEd25519PEM}), "/sign-in")
	}
	if len(lab.sshKeys) != 1 || lab.sshKeys[0].name != "deploy" {
		t.Errorf("the posts of a browser that's signed out changed the keys: %d of them", len(lab.sshKeys))
	}
}

func TestSSHKeyList(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withSSHKeysLab(api)
	admin := signedInAs(t, api, adminEmail)
	list := sshKeysURL(lab)
	addLink := `<a href="` + list + `/new" class="btn btn-primary">Add SSH key</a>`

	// Without keys, the list says so, and what to do for those who may
	// add one.
	rec := admin.get(list)
	checkPage(t, "GET the SSH keys, without any", rec, http.StatusOK,
		"The project has no SSH keys yet. Add one, then add its public key to the servers that the master manages.")
	checkHTML(t, "GET the SSH keys, without any", rec,
		"The keys with which the master signs in to the project's servers. The master keeps their private keys encrypted, and no page shows one.",
		`<title>SSH keys · Lab · myLab</title>`, `<h1 class="text-heading-04">SSH keys</h1>`, addLink, sshKeysNavCurrent(lab))
	if strings.Contains(rec.Body.String(), "<table") {
		t.Error("GET the SSH keys, without any: a table, want none")
	}

	// The list follows the API's pages, and keeps its order, that of the
	// keys' IDs. Each key's name links to its page, which every reader
	// may see.
	keys := []*fakeSSHKey{
		api.addSSHKey(lab, "deploy", keyTypeEd25519),
		api.addSSHKey(lab, "legacy <rsa>", keyTypeRSA),
		api.addSSHKey(lab, "backup", keyTypeECDSAP384),
	}
	calls := len(api.callsTo(apiSSHKeysPath(lab.id)))
	rec = admin.get(list)
	checkPage(t, "GET the SSH keys", rec, http.StatusOK)
	if n := len(api.callsTo(apiSSHKeysPath(lab.id))) - calls; n != 2 {
		t.Errorf("GET the SSH keys: %d calls of the list, want 2, for its 3 keys, 2 a page", n)
	}
	checkHTML(t, "GET the SSH keys", rec, `<th scope="col" class="min-w-48">Fingerprint</th>`, `<th scope="col">Created (UTC)</th>`)
	types := []string{"Ed25519", "RSA", "ECDSA, P-384"}
	for _, b := range []*browser{admin, signedInAs(t, api, memberEmail)} {
		rows := tableRows(b.get(list))
		if len(rows) != len(keys) {
			t.Fatalf("GET the SSH keys: %d rows, want %d", len(rows), len(keys))
		}
		for i, k := range keys {
			for _, want := range []string{
				`<td class="wrap-anywhere"><a href="` + sshKeyURL(lab, k) + `" class="link">` + html.EscapeString(k.name) + `</a></td>`,
				`<td class="whitespace-nowrap">` + types[i] + `</td>`,
				`<td class="font-mono text-code-02 wrap-anywhere">` + k.fingerprint() + `</td>`,
				`<time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time>`,
			} {
				if !strings.Contains(rows[i], want) {
					t.Errorf("GET the SSH keys: key %d doesn't contain %s", i+1, want)
				}
			}
		}
	}

	// A maintainer reads the keys, but may not add one.
	rec = signedInAs(t, api, memberEmail).get(list)
	checkHTML(t, "GET the SSH keys, as a maintainer", rec, sshKeysNavCurrent(lab))
	if strings.Contains(rec.Body.String(), addLink) {
		t.Error("GET the SSH keys, as a maintainer: Add SSH key, want it only for those who may add one")
	}
	empty := api.addProject("Empty", map[string][]string{memberEmail: {"maintainer"}})
	checkPage(t, "GET the SSH keys of a project without any, as a maintainer", signedInAs(t, api, memberEmail).get(sshKeysURL(empty)),
		http.StatusOK, "The project has no SSH keys yet.")
	if strings.Contains(signedInAs(t, api, memberEmail).get(sshKeysURL(empty)).Body.String(), "Add one") {
		t.Error("GET the SSH keys of a project without any, as a maintainer: it says to add one")
	}

	// Seeing the keys requires ssh_keys.read, which a viewer lacks: they
	// get no SSH keys link, and the 403 page says what the list takes. A
	// project that the viewer doesn't see is the 404 page.
	vic := signedInAs(t, api, viewerEmail)
	rec = vic.get(list)
	checkPage(t, "GET the SSH keys, as a viewer", rec, http.StatusForbidden, "Not allowed", sshKeysNotAllowed)
	if strings.Contains(vic.get("/projects/"+lab.id).Body.String(), `href="`+list+`"`) {
		t.Error("GET the project, as a viewer: an SSH keys link, want none")
	}
	if !strings.Contains(admin.get("/projects/"+lab.id).Body.String(), `<a href="`+list+`" class="sidenav-link">`) {
		t.Error("GET the project, as an admin: no SSH keys link")
	}
	hidden := api.addProject("Hidden", map[string][]string{adminEmail: {"owner"}})
	checkPage(t, "GET the SSH keys of a project that the viewer doesn't see", vic.get(sshKeysURL(hidden)),
		http.StatusNotFound, "Page not found", "The project doesn't exist.")

	// The API's failure is the error page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, apiSSHKeysPath(lab.id)), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET the SSH keys when the API fails", fails.get(list), http.StatusInternalServerError, "Something went wrong", "req-internal")
}

func TestAddSSHKey(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withSSHKeysLab(api)
	admin := signedInAs(t, api, adminEmail)
	form := sshKeysURL(lab) + "/new"
	generate, paste := form+"?source=generate", form+"?source=paste"

	// The form generates a key unless its switch chooses to paste one,
	// which adds a field for the private key.
	for _, target := range []string{form, generate, form + "?source=other"} {
		rec := admin.get(target)
		name := "GET " + target
		checkPage(t, name, rec, http.StatusOK,
			"The master generates an Ed25519 key, or imports one that you paste. Either way, it stores the private key encrypted, and no page shows it. Switching clears the form.",
			"Up to 100 characters.", "Optional. Up to 10,000 characters.")
		checkHTML(t, name, rec,
			"Once the key exists, its page shows its public key, which a server's ~/.ssh/authorized_keys needs for the master to sign in with the key.",
			`<title>Add SSH key · Lab · myLab</title>`,
			`<h1 class="text-heading-04">Add SSH key</h1>`,
			`<form method="post" action="`+html.EscapeString(generate)+`" class="panel space-y-8 p-4">`,
			`<p id="source-label" class="label">Key</p>`,
			`<a href="`+html.EscapeString(generate)+`" class="flex-1" aria-current="page">Generate</a>`,
			`<a href="`+html.EscapeString(paste)+`" class="flex-1">Paste</a>`,
			nameFieldPrefix+`" class="field" autocomplete="off" required aria-describedby="name-hint">`,
			descriptionPrefix+"</textarea>",
			`<a href="`+sshKeysURL(lab)+`" class="btn btn-secondary">Cancel</a>`,
			`<button type="submit" class="btn btn-primary">Add SSH key</button>`,
			sshKeysNavCurrent(lab))
		if strings.Contains(rec.Body.String(), `id="private-key"`) {
			t.Errorf("%s: a private key field, want one only to paste a key", name)
		}
	}
	rec := admin.get(paste)
	checkPage(t, "GET paste", rec, http.StatusOK, privateKeyHint)
	checkHTML(t, "GET paste", rec,
		`<form method="post" action="`+html.EscapeString(paste)+`" class="panel space-y-8 p-4">`,
		`<a href="`+html.EscapeString(generate)+`" class="flex-1">Generate</a>`,
		`<a href="`+html.EscapeString(paste)+`" class="flex-1" aria-current="page">Paste</a>`,
		privateKeyPrefix+` aria-describedby="private-key-hint">`+"\n</textarea>")

	// A generated key goes to its page, which shows its public key, with
	// the description's line breaks as LF. The API gets no private key.
	rec = admin.post(generate, map[string]string{"name": " deploy ", "description": "For the web servers.\r\nRotate yearly."})
	if len(lab.sshKeys) != 1 {
		t.Fatalf("POST generate: %d keys, want 1", len(lab.sshKeys))
	}
	deploy := lab.sshKeys[0]
	checkRedirect(t, "POST generate", rec, sshKeyURL(lab, deploy))
	want := map[string]string{"name": `" deploy "`, "description": `"For the web servers.\nRotate yearly."`, "generate": "true"}
	if got := lastBodyOf(t, api, http.MethodPost, apiSSHKeysPath(lab.id)); !maps.Equal(got, want) {
		t.Errorf("POST generate: the API got %v, want %v", got, want)
	}
	rec = admin.get(sshKeyURL(lab, deploy))
	checkPage(t, "GET the key after it", rec, http.StatusOK, "SSH key added.", deploy.publicKey(), "Ed25519")
	checkHTML(t, "GET the key after it", rec, `<h1 class="text-heading-04 wrap-anywhere">deploy</h1>`)

	// A pasted key's private key goes to the API as it was pasted, with
	// its line breaks as LF, and to no page.
	rec = admin.post(paste, map[string]string{"name": "legacy", "private_key": strings.ReplaceAll(fakeRSAPEM, "\n", "\r\n")})
	if len(lab.sshKeys) != 2 {
		t.Fatalf("POST paste: %d keys, want 2", len(lab.sshKeys))
	}
	legacy := lab.sshKeys[1]
	checkRedirect(t, "POST paste", rec, sshKeyURL(lab, legacy))
	want = map[string]string{"name": `"legacy"`, "description": `""`, "private_key": strings.ReplaceAll(`"`+fakeRSAPEM+`"`, "\n", `\n`)}
	if got := lastBodyOf(t, api, http.MethodPost, apiSSHKeysPath(lab.id)); !maps.Equal(got, want) {
		t.Errorf("POST paste: the API got %v, want %v", got, want)
	}
	rec = admin.get(sshKeyURL(lab, legacy))
	checkPage(t, "GET the pasted key after it", rec, http.StatusOK, "SSH key added.", legacy.publicKey(), "RSA")
	checkNoPrivateKey(t, "GET the pasted key after it", rec)

	// The longest post fits: a private key of 16 KiB whose every byte the
	// browser escapes, and a description of 10,000 characters of 4 bytes
	// each.
	header, footer := "-----BEGIN OPENSSH PRIVATE KEY-----\n", "\n-----END OPENSSH PRIVATE KEY-----\n"
	longest := header + strings.Repeat("/", fakeMaxPrivateKey-len(header)-len(footer)) + footer
	rec = admin.post(paste, map[string]string{"name": "longest", "description": strings.Repeat("😀", 10000), "private_key": longest})
	if rec.Code != http.StatusSeeOther {
		t.Errorf("POST paste with the longest key and description: status %d, want %d", rec.Code, http.StatusSeeOther)
	}

	// A form that the API refuses keeps its name and description, and
	// says what's wrong, under the field that's wrong. It never shows the
	// private key: its field is empty, for the user to paste it again.
	for _, tc := range []struct {
		name, target, key, keyName string
		status                     int
		texts                      []string
	}{
		{"no private key", paste, "", "web", http.StatusUnprocessableEntity,
			[]string{"SSH key not added.", "Fix the error below and try again.", "Paste a private key."}},
		{"a private key that isn't one", paste, "ssh-ed25519 AAAA " + fakeKeyMaterial, "web", http.StatusUnprocessableEntity,
			[]string{"SSH key not added.", "Private key " + fakeNotPEMProblem + "."}},
		{"a private key with a passphrase", paste, fakeEncryptedPEM, "web", http.StatusUnprocessableEntity,
			[]string{"SSH key not added.", "Private key is protected by a passphrase. " +
				"The master uses its keys unattended: remove the passphrase from a copy of the key, as with ssh-keygen -p, and paste that."}},
		{"a DSA key", paste, fakeDSAPEM, "web", http.StatusUnprocessableEntity,
			[]string{"SSH key not added.", "Private key is of the unsupported type DSA. " +
				"Paste an Ed25519 key, an ECDSA key on P-256, P-384 or P-521, or an RSA key of at least 2,048 bits."}},
		{"a private key that's too long", paste, longest + fakeKeyMaterial, "web", http.StatusUnprocessableEntity,
			[]string{"SSH key not added.", "Private key is longer than 16384 bytes."}},
		{"a name that's taken", paste, fakeECDSAPEM, "deploy", http.StatusConflict,
			[]string{"SSH key not added.", "Fix the error below and try again.", "Name is taken.", pasteAgainHint}},
		{"an empty name", paste, fakeECDSAPEM, " ", http.StatusUnprocessableEntity,
			[]string{"SSH key not added.", "Name is empty.", pasteAgainHint}},
		{"an empty name, generated", generate, "", " ", http.StatusUnprocessableEntity,
			[]string{"SSH key not added.", "Name is empty."}},
		{"a name that's taken, generated", generate, "", "legacy", http.StatusConflict,
			[]string{"SSH key not added.", "Name is taken."}},
		{"a name that the API fails", paste, fakeECDSAPEM, brokenName, http.StatusInternalServerError,
			[]string{"Something went wrong.", "req-internal", pasteAgainHint}},
	} {
		name := "POST Add SSH key with " + tc.name
		count := len(lab.sshKeys)
		values := map[string]string{"name": tc.keyName, "description": "Kept."}
		if tc.target == paste {
			values["private_key"] = tc.key
		}
		rec := admin.post(tc.target, values)
		checkPage(t, name, rec, tc.status, tc.texts...)
		checkHTML(t, name, rec,
			`<form method="post" action="`+html.EscapeString(tc.target)+`" class="panel space-y-8 p-4">`,
			nameFieldPrefix+html.EscapeString(tc.keyName)+`"`,
			"\nKept.</textarea>")
		checkNoPrivateKey(t, name, rec)
		if tc.target == paste {
			_, field, _ := strings.Cut(rec.Body.String(), privateKeyPrefix)
			if field, _, _ = strings.Cut(field, "</textarea>"); !strings.HasSuffix(field, ">\n") {
				t.Errorf("%s: the private key field isn't empty: %q", name, field)
			}
		}
		if len(lab.sshKeys) != count {
			t.Errorf("%s: a key was added", name)
		}
	}
	rec = admin.post(paste, map[string]string{"name": "web", "private_key": fakeEncryptedPEM})
	checkHTML(t, "POST Add SSH key with a private key with a passphrase", rec,
		privateKeyPrefix+` aria-invalid="true" aria-describedby="private-key-error">`+"\n</textarea>",
		`<p id="private-key-error" class="error">`)

	// Adding a key requires ssh_keys.create, which a maintainer lacks.
	mo := signedInAs(t, api, memberEmail)
	checkPage(t, "GET Add SSH key, as a maintainer", mo.get(form), http.StatusForbidden, "Not allowed", addSSHKeyNotAllowed)
	posts := len(callsOf(api, http.MethodPost, apiSSHKeysPath(lab.id)))
	rec = mo.post(paste, map[string]string{"name": "mine", "private_key": fakeEd25519PEM})
	checkPage(t, "POST Add SSH key, as a maintainer", rec, http.StatusForbidden, "Not allowed", addSSHKeyNotAllowed)
	checkNoPrivateKey(t, "POST Add SSH key, as a maintainer", rec)
	if n := len(callsOf(api, http.MethodPost, apiSSHKeysPath(lab.id))) - posts; n != 0 {
		t.Errorf("POST Add SSH key, as a maintainer: %d calls to add a key, want none", n)
	}

	// A permission that the viewer lost, or a project that's gone, is
	// the error page.
	for _, tc := range []struct {
		name   string
		api    http.Handler
		status int
		texts  []string
	}{
		{"the viewer lost ssh_keys.create", refusing(api, http.MethodPost, apiSSHKeysPath(lab.id), http.StatusForbidden, "permission_denied",
			"the operation requires the permission ssh_keys.create"), http.StatusForbidden, []string{"Not allowed", "The operation requires the permission ssh_keys.create."}},
		{"the project is gone", refusing(api, http.MethodPost, apiSSHKeysPath(lab.id), http.StatusNotFound, "project_not_found",
			"the project doesn't exist"), http.StatusNotFound, []string{"Page not found", "The project doesn't exist."}},
	} {
		name := "POST Add SSH key when " + tc.name
		b := newBrowser(t, Config{}, tc.api, nil)
		b.cookies[sessionCookie] = api.signIn(adminEmail)
		rec := b.post(paste, map[string]string{"name": "web", "private_key": fakeEd25519PEM})
		checkPage(t, name, rec, tc.status, tc.texts...)
		checkNoPrivateKey(t, name, rec)
	}
}

func TestSSHKeyPage(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withSSHKeysLab(api)
	k := api.addSSHKey(lab, "deploy", keyTypeECDSAP256)
	k.description = "For the web servers."
	page := sshKeyURL(lab, k)
	copyScript := `<script type="module" src="` + staticPath("copy-button.js") + `"></script>`

	// The page shows the key's public key and fingerprint, each with a
	// button that copies it, and, for those who may, the form of its name
	// and description, and the way to delete it.
	rec := signedInAs(t, api, adminEmail).get(page)
	checkPage(t, "GET a key", rec, http.StatusOK)
	checkHTML(t, "GET a key", rec,
		"The master signs in to a server with the key once the server's ~/.ssh/authorized_keys has its public key. No page shows its private key.",
		"Only a key that no server uses can be deleted. It can't be undone: the master forgets the private key.",
		`<title>deploy · Lab · myLab</title>`,
		`<h1 class="text-heading-04 wrap-anywhere">deploy</h1>`,
		`<dt class="label">Public key</dt><dd id="public-key" class="font-mono text-code-02 break-all">`+k.publicKey()+`</dd>`,
		copyScript+`<copy-button for="public-key" class="flex flex-wrap items-center gap-x-2" hidden>`+
			`<button type="button" class="btn btn-ghost btn-sm gap-2">Copy<span class="sr-only"> public key</span>`,
		`<dt class="label">Fingerprint (SHA-256)</dt><dd id="fingerprint" class="font-mono text-code-02 wrap-anywhere">`+k.fingerprint()+`</dd>`,
		`<copy-button for="fingerprint" class="flex flex-wrap items-center gap-x-2" hidden>`+
			`<button type="button" class="btn btn-ghost btn-sm gap-2">Copy<span class="sr-only"> fingerprint</span>`,
		`<span role="status" class="text-label-01 text-muted"></span></copy-button>`,
		`<dt class="label">Type</dt><dd class="text-body-compact-01">ECDSA, P-256</dd>`,
		`<dt class="label">ID</dt><dd class="font-mono text-code-02 wrap-anywhere">`+k.id+`</dd>`,
		`<dt class="label">Updated (UTC)</dt><dd class="font-mono text-code-02"><time datetime="2026-03-14T09:26:00Z">2026-03-14 09:26</time></dd>`,
		`<h2 class="text-heading-03">Name and description</h2>`,
		`<form method="post" action="`+page+`" class="panel space-y-8 p-4">`,
		nameFieldPrefix+`deploy"`,
		"\nFor the web servers.</textarea>",
		`<button type="submit" class="btn btn-primary">Save</button>`,
		`<a href="`+page+`/delete" class="btn btn-danger-ghost">Delete SSH key</a>`,
		sshKeysNavCurrent(lab))
	if strings.Contains(rec.Body.String(), `<dt class="label">Description</dt>`) {
		t.Error("GET a key: its description in its details, want it only in its form")
	}

	// A maintainer reads the key, with its description, and copies its
	// public key, but may change nothing.
	rec = signedInAs(t, api, memberEmail).get(page)
	checkPage(t, "GET a key, as a maintainer", rec, http.StatusOK, k.publicKey(), k.fingerprint())
	checkHTML(t, "GET a key, as a maintainer", rec,
		`<dt class="label">Description</dt><dd class="text-body-01 whitespace-pre-wrap wrap-anywhere">For the web servers.</dd>`,
		`<copy-button for="public-key"`, `<copy-button for="fingerprint"`)
	for _, s := range []string{`<form method="post" action="` + page + `"`, `href="` + page + `/delete"`} {
		if strings.Contains(rec.Body.String(), s) {
			t.Errorf("GET a key, as a maintainer: the page contains %s, want it only for those who may", s)
		}
	}

	// A user who may rename the key, but not delete it, gets the form,
	// without the way to delete it.
	rec = signedInAs(t, api, renamerEmail).get(page)
	checkHTML(t, "GET a key, as a key renamer", rec, `<form method="post" action="`+page+`" class="panel space-y-8 p-4">`)
	if strings.Contains(rec.Body.String(), `href="`+page+`/delete"`) {
		t.Error("GET a key, as a key renamer: Delete SSH key, want it only for those who may")
	}

	// Seeing a key requires ssh_keys.read. A key that doesn't exist, or
	// that's another project's, is the 404 page.
	checkPage(t, "GET a key, as a viewer", signedInAs(t, api, viewerEmail).get(page), http.StatusForbidden, "Not allowed", sshKeysNotAllowed)
	other := api.addProject("Other", nil)
	theirs := api.addSSHKey(other, "theirs", keyTypeEd25519)
	admin := signedInAs(t, api, adminEmail)
	for name, target := range map[string]string{
		"a key that doesn't exist":  sshKeysURL(lab) + "/key-gone",
		"another project's key":     sshKeysURL(lab) + "/" + theirs.id,
		"a key's page under a typo": sshKeysURL(lab) + "x/" + k.id,
	} {
		checkPage(t, "GET "+name, admin.get(target), http.StatusNotFound, "Page not found")
	}

	// The API's failure is the error page.
	fails := newBrowser(t, Config{}, failing(api, http.MethodGet, apiSSHKeyCall(lab, k)), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "GET a key when the API fails", fails.get(page), http.StatusInternalServerError, "Something went wrong", "req-internal")
}

func TestSaveSSHKey(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withSSHKeysLab(api)
	k := api.addSSHKey(lab, "deploy", keyTypeEd25519)
	api.addSSHKey(lab, "backup", keyTypeRSA)
	admin := signedInAs(t, api, adminEmail)
	page := sshKeyURL(lab, k)
	call := apiSSHKeyCall(lab, k)

	// The API gets the name and the description, with its line breaks as
	// LF, and the page says that they're saved.
	checkRedirect(t, "POST a key", admin.post(page, map[string]string{"name": " web ", "description": "For the web servers.\r\nRotate yearly."}), page)
	want := map[string]string{"name": `" web "`, "description": `"For the web servers.\nRotate yearly."`}
	if got := lastBodyOf(t, api, http.MethodPatch, call); !maps.Equal(got, want) {
		t.Errorf("POST a key: the API got %v, want %v", got, want)
	}
	if k.name != "web" || k.description != "For the web servers.\nRotate yearly." {
		t.Errorf("POST a key: the key %q, %q", k.name, k.description)
	}
	checkPage(t, "GET the key after it", admin.get(page), http.StatusOK, "SSH key saved.", "For the web servers.\nRotate yearly.")

	// A user who may rename it, but not delete it, may too.
	checkRedirect(t, "POST a key, as a key renamer", signedInAs(t, api, renamerEmail).post(page, map[string]string{"name": "deploy"}), page)
	if k.name != "deploy" || k.description != "" {
		t.Errorf("POST a key, as a key renamer: the key %q, %q", k.name, k.description)
	}

	// A form that the API refuses keeps what was posted, and says what's
	// wrong, beside the key's details.
	for _, tc := range []struct {
		name, keyName string
		status        int
		texts         []string
	}{
		{"a name that's taken", "backup", http.StatusConflict, []string{"SSH key not saved.", "Fix the error below and try again.", "Name is taken."}},
		{"an empty name", " ", http.StatusUnprocessableEntity, []string{"SSH key not saved.", "Name is empty."}},
		{"a name that's too long", strings.Repeat("ab", 51), http.StatusUnprocessableEntity, []string{"SSH key not saved.", "Name is longer than 100 characters."}},
		{"a name that the API fails", brokenName, http.StatusInternalServerError, []string{"Something went wrong.", "req-internal"}},
	} {
		name := "POST a key with " + tc.name
		rec := admin.post(page, map[string]string{"name": tc.keyName, "description": "Kept."})
		checkPage(t, name, rec, tc.status, tc.texts...)
		checkHTML(t, name, rec,
			`<title>deploy · Lab · myLab</title>`,
			`<div role="alert" class="notice notice-error">`,
			`<form method="post" action="`+page+`" class="panel space-y-8 p-4">`,
			nameFieldPrefix+html.EscapeString(tc.keyName)+`"`, "\nKept.</textarea>",
			`<dd id="public-key" class="font-mono text-code-02 break-all">`+k.publicKey()+`</dd>`)
		if k.name != "deploy" {
			t.Errorf("%s: the key's name is %q", name, k.name)
		}
	}

	// Changing a key requires ssh_keys.update, which a maintainer lacks.
	// A key that doesn't exist is the 404 page.
	patches := len(callsOf(api, http.MethodPatch, call))
	checkPage(t, "POST a key, as a maintainer", signedInAs(t, api, memberEmail).post(page, map[string]string{"name": "mine"}),
		http.StatusForbidden, "Not allowed", updateSSHKeyNotAllowed)
	if n := len(callsOf(api, http.MethodPatch, call)) - patches; n != 0 {
		t.Errorf("POST a key, as a maintainer: %d calls to change it, want none", n)
	}
	checkPage(t, "POST a key that doesn't exist", admin.post(sshKeysURL(lab)+"/key-gone", map[string]string{"name": "x"}),
		http.StatusNotFound, "Page not found")

	// A key that's gone by the time of the post is the 404 page.
	gone := newBrowser(t, Config{}, refusing(api, http.MethodPatch, call, http.StatusNotFound, "ssh_key_not_found", "the SSH key doesn't exist"), nil)
	gone.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "POST a key that's gone", gone.post(page, map[string]string{"name": "x"}), http.StatusNotFound, "Page not found")
}

func TestDeleteSSHKey(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withSSHKeysLab(api)
	free := api.addSSHKey(lab, "spare", keyTypeEd25519)
	used := api.addSSHKey(lab, "deploy", keyTypeEd25519, "web-1")
	shared := api.addSSHKey(lab, "shared", keyTypeRSA, "web-2", "db-1", "web-1")
	admin := signedInAs(t, api, adminEmail)
	target := sshKeyURL(lab, free) + "/delete"

	rec := admin.get(target)
	checkPage(t, "GET delete", rec, http.StatusOK)
	checkHTML(t, "GET delete", rec,
		"Only a key that no server uses can be deleted. It can't be undone: the master forgets the private key.",
		`<title>Delete SSH key · Lab · myLab</title>`,
		`<h1 class="text-heading-04">Delete SSH key</h1>`,
		`<form method="post" action="`+target+`" class="panel space-y-8 p-4">`,
		`<dt class="label">SSH key</dt><dd class="text-body-compact-01 wrap-anywhere">spare</dd><dd class="helper">Ed25519, `+free.fingerprint()+`</dd>`,
		`<a href="`+sshKeyURL(lab, free)+`" class="btn btn-secondary">Cancel</a>`,
		`<button type="submit" class="btn btn-danger-ghost">Delete SSH key</button>`,
		sshKeysNavCurrent(lab))

	// A key that servers use stays: the notice names them, and says what
	// to do.
	for _, tc := range []struct {
		key     *fakeSSHKey
		message string
	}{
		{used, "The server web-1 uses it. Give the server another SSH key, or delete it, first."},
		{shared, "The servers db-1, web-1 and web-2 use it. Give them another SSH key, or delete them, first."},
	} {
		name := "POST delete " + tc.key.name
		rec := admin.post(sshKeyURL(lab, tc.key)+"/delete", nil)
		checkPage(t, name, rec, http.StatusConflict, "SSH key not deleted.", tc.message)
		checkHTML(t, name, rec, `<div role="alert" class="notice notice-error">`,
			`<form method="post" action="`+sshKeyURL(lab, tc.key)+`/delete" class="panel space-y-8 p-4">`)
	}
	// Without the servers' names, the notice is the API's detail.
	b := newBrowser(t, Config{}, refusing(api, http.MethodDelete, apiSSHKeyCall(lab, used), http.StatusConflict, "ssh_key_in_use",
		"the SSH key is used by 1 server(s), which the details list"), nil)
	b.cookies[sessionCookie] = api.signIn(adminEmail)
	checkPage(t, "POST delete, without the servers' names", b.post(sshKeyURL(lab, used)+"/delete", nil), http.StatusConflict,
		"SSH key not deleted.", "The SSH key is used by 1 server(s), which the details list.")
	if len(lab.sshKeys) != 3 {
		t.Errorf("the posts that the API refused deleted keys: %d keys left, want 3", len(lab.sshKeys))
	}

	// Once deleted, the key is gone from the list, which says so, and its
	// page is the 404 page.
	checkRedirect(t, "POST delete", admin.post(target, nil), sshKeysURL(lab))
	if len(callsOf(api, http.MethodDelete, apiSSHKeyCall(lab, free))) != 1 || len(lab.sshKeys) != 2 {
		t.Errorf("POST delete: %d keys left, want 2", len(lab.sshKeys))
	}
	rec = admin.get(sshKeysURL(lab))
	checkPage(t, "GET the SSH keys after it", rec, http.StatusOK, "SSH key deleted.")
	if strings.Contains(rec.Body.String(), ">spare<") {
		t.Error("GET the SSH keys after it: the deleted key is listed")
	}
	checkPage(t, "GET the key's page after it", admin.get(sshKeyURL(lab, free)), http.StatusNotFound, "Page not found")
	checkPage(t, "POST delete it again", admin.post(target, nil), http.StatusNotFound, "Page not found")

	// Deleting a key requires ssh_keys.delete, which a maintainer, and a
	// key renamer, lack.
	for _, email := range []string{memberEmail, renamerEmail} {
		u := signedInAs(t, api, email)
		page := sshKeyURL(lab, used) + "/delete"
		for name, rec := range map[string]*httptest.ResponseRecorder{"GET": u.get(page), "POST": u.post(page, nil)} {
			checkPage(t, name+" delete, as "+email, rec, http.StatusForbidden, "Not allowed", deleteSSHKeyNotAllowed)
		}
	}
	if n := len(callsOf(api, http.MethodDelete, apiSSHKeyCall(lab, used))); n != 1 {
		t.Errorf("the posts of those who may not delete keys: %d calls to delete one in all, want the admin's 1", n)
	}

	// Any other failure gets its notice, on the form.
	fails := newBrowser(t, Config{}, failing(api, http.MethodDelete, apiSSHKeyCall(lab, used)), nil)
	fails.cookies[sessionCookie] = api.signIn(adminEmail)
	rec = fails.post(sshKeyURL(lab, used)+"/delete", nil)
	checkPage(t, "POST delete when the API fails", rec, http.StatusInternalServerError, "Something went wrong.", "req-internal")
	checkHTML(t, "POST delete when the API fails", rec, `<form method="post" action="`+sshKeyURL(lab, used)+`/delete"`)
}

// TestSSHKeyLifecycle is the issue's acceptance: generate a key, copy its
// public key, rename it, then delete it.
func TestSSHKeyLifecycle(t *testing.T) {
	api := newFakeAPI().withAdmin().withMember()
	lab := withSSHKeysLab(api)
	b := signedInAs(t, api, adminEmail)

	rec := b.post(sshKeysURL(lab)+"/new?source=generate", map[string]string{"name": "deploy"})
	if len(lab.sshKeys) != 1 {
		t.Fatalf("POST generate: %d keys, want 1", len(lab.sshKeys))
	}
	k := lab.sshKeys[0]
	page := sshKeyURL(lab, k)
	checkRedirect(t, "POST generate", rec, page)
	checkHTML(t, "GET the key", b.get(page),
		`<dd id="public-key" class="font-mono text-code-02 break-all">`+k.publicKey()+`</dd>`, `<copy-button for="public-key"`)
	checkRedirect(t, "POST rename", b.post(page, map[string]string{"name": "web"}), page)
	checkPage(t, "GET the key after it", b.get(page), http.StatusOK, "SSH key saved.")
	checkHTML(t, "GET the key after it", b.get(page), `<h1 class="text-heading-04 wrap-anywhere">web</h1>`)
	checkRedirect(t, "POST delete", b.post(page+"/delete", nil), sshKeysURL(lab))
	checkPage(t, "GET the SSH keys after it", b.get(sshKeysURL(lab)), http.StatusOK, "SSH key deleted.", "The project has no SSH keys yet.")
}
