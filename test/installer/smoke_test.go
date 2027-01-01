//go:build linux

package installer

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

const (
	// domain is under .internal, for which Caddy is its own authority.
	domain = "mylab.internal"
	// caddyCA is where the test puts that authority's certificate, which
	// curl trusts then. Until it's there, curl fails.
	caddyCA = "/tmp/caddy-ca.crt"
)

// TestReal installs the image under test with Docker Engine, as smoke.sh has
// it: nothing stands in for anything but the domain and its certificate.
func TestReal(t *testing.T) {
	if !engine {
		t.Skip("make installer-smoke runs it")
	}
	write(t, "/etc/hosts", read(t, "/etc/hosts")+ownAddress(t)+" "+domain+"\n")

	t.Run("a container has port 80", func(t *testing.T) {
		image := strings.TrimSpace(sh(t, "sed -n 's/^ *image: \\(caddy:.*\\)/\\1/p' <(tar -xzOf "+dist+"/mylab-deploy.tar.gz compose.yaml)"))
		sh(t, "docker run -d --name proxy -p 80:80 -p 443:443/udp "+image)
		defer sh(t, "docker rm -f proxy")
		out := start(t, root, install).exits(1)
		has(t, out, "Port 80/tcp is taken, by the container proxy.", "Port 443/udp is taken, by the container proxy.")
		hasNot(t, out, "Port 443/tcp")
	})

	t.Run("without email, as a user with sudo", func(t *testing.T) {
		trustCaddy(t)
		r := start(t, admin, install, "CURL_CA_BUNDLE="+caddyCA)
		r.answer("The domain for mylab", domain)
		r.expect(domain + " points at this server.")
		r.answer("Set up email now?", "")
		r.answer(confirm+domain+", without email? [Y/n]", "")
		out := r.exits(0)
		has(t, out, "https://"+domain+" works.", "the SMTP credentials are missing", "sudo cat "+dir)
		installed(t, admin, false)

		if got := api(t, "/version"); !strings.Contains(got, `"version":"`+version+`"`) {
			t.Errorf("/version is %s", got)
		}
		// The token that it printed creates the admin.
		_, token, _ := strings.Cut(out, "Setup token: ")
		token, _, _ = strings.Cut(token, "\n")
		api(t, "/api/v1/setup/admin", "-H", "Content-Type: application/json", "-d", fmt.Sprintf(
			`{"setup_token":%q,"email":"admin@example.com","display_name":"Admin","password":"correct horse battery staple"}`, token))

		before := snapshot(t)
		has(t, start(t, admin, install).exits(0), "mylab "+version+" is installed in "+dir+" already")
		if after := snapshot(t); after != before {
			t.Error("a second run changed the files")
		}
	})

	t.Run("without its directory", func(t *testing.T) {
		sh(t, "cd "+dir+" && docker compose down && mv "+dir+" /root/mylab")
		has(t, start(t, root, install).exits(1), "mylab's database is here already")
		sh(t, "mv /root/mylab "+dir+" && cd "+dir+" && docker compose down --volumes && rm -r "+dir)
	})

	t.Run("with email, as root, interrupted", func(t *testing.T) {
		trustCaddy(t)
		r := start(t, root, "trap : INT; "+install)
		r.answer("The domain for mylab", domain)
		r.answer("Set up email now?", "y")
		r.answer("Mail server", "smtp.example.com")
		r.answer("Port", "")
		r.answer("Encryption", "")
		r.answer("Username", `o$ps@example.com`)
		r.answer("Password (not shown)", password)
		r.answer("Sender's address", "noreply@example.com")
		r.answer(confirm+domain, "")
		r.expect("Starting mylab")
		r.press("\x03")
		has(t, r.exits(130), "Run this command again to go on.")
		key := read(t, dir+"/secrets/mylab_kek")

		out := start(t, root, install, "CURL_CA_BUNDLE="+caddyCA).exits(0)
		has(t, out, "An earlier run didn't finish.", "https://"+domain+" works.", "Setup token: mlb_")
		hasNot(t, out, "SMTP credentials are missing", "p4ss")
		if installed(t, root, true) != key {
			t.Error("the encryption key changed")
		}
		// What Compose made of the settings, as the master has them.
		settings := sh(t, "cd "+dir+" && docker compose exec -T master sh -c 'env && cat /run/secrets/smtp_password'")
		has(t, settings, "MYLAB_SMTP_HOST=smtp.example.com\n", "MYLAB_SMTP_PORT=587\n", "MYLAB_SMTP_TLS=starttls\n",
			"MYLAB_SMTP_USERNAME=o$ps@example.com\n", "MYLAB_MAIL_FROM=myLab <noreply@example.com>\n", password+"\n")
	})
}

// trustCaddy waits beside the install for the certificate of Caddy's own
// authority, and has curl trust it.
func trustCaddy(t *testing.T) {
	t.Helper()
	if err := os.RemoveAll(caddyCA); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	go func() {
		_ = exec.CommandContext(ctx, "sh", "-c", "until docker cp mylab-caddy-1:/data/caddy/pki/authorities/local/root.crt "+caddyCA+".new && chmod 0644 "+caddyCA+".new && mv "+caddyCA+".new "+caddyCA+"; do sleep 1; done").Run() //nolint:gosec // G204: the test's own.
	}()
}

func sh(t *testing.T, command string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "bash", "-c", command).CombinedOutput() //nolint:gosec // G204: the test's own.
	if err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
	return string(out)
}

// output is what a command prints, which may fail.
func output(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), name, args...).CombinedOutput() //nolint:gosec // G204: the test's own.
	return string(out), err
}

// api asks the master through Caddy.
func api(t *testing.T, path string, args ...string) string {
	t.Helper()
	args = append([]string{"-sS", "--fail-with-body", "--cacert", caddyCA, "https://" + domain + path}, args...)
	out, err := exec.CommandContext(t.Context(), "curl", args...).CombinedOutput() //nolint:gosec // G204: the test's own.
	if err != nil {
		t.Fatalf("%s: %v\n%s", path, err, out)
	}
	return string(out)
}
