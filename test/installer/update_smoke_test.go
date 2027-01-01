//go:build linux

package installer

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// What smoke.sh has for the updates: the release before this version, its
// files, and two versions after this one that don't start, one of which
// migrates the database first.
var (
	previous  = os.Getenv("MYLAB_TEST_FROM")
	breaks    = os.Getenv("MYLAB_TEST_BREAKS")
	neverWell = os.Getenv("MYLAB_TEST_NEVER_WELL")
)

// deploymentAt is a directory of its own, as an install by hand may have.
const deploymentAt = "/srv/mylab"

// script is the update.sh of a version, as its release has it.
func script(of string) string {
	return "curl -fsSL http://" + address + "/" + of + "/update.sh | sh"
}

// A server is what the tests know of the one under test.
type server struct {
	t              *testing.T
	dir            string
	token, project string
}

// TestRealUpdate updates the previous release, from its published image and
// installed by hand, to the image under test, with Docker Engine: after
// updates that fail in each way and ones that are interrupted. Then it goes
// back.
func TestRealUpdate(t *testing.T) {
	if !engine {
		t.Skip("make installer-smoke runs it")
	}
	sh(t, "grep -q "+domain+" /etc/hosts || echo "+ownAddress(t)+" "+domain+" >>/etc/hosts")
	sh(t, "if [ -d "+dir+" ]; then cd "+dir+" && docker compose down --volumes && rm -r "+dir+"; fi")

	sh(t, "cp -R "+earlierFiles+" "+deploymentAt+" && cd "+deploymentAt+` && cp .env.example .env &&
		sed -i 's/^MYLAB_VERSION=.*/MYLAB_VERSION=`+previous+`/; s/^MYLAB_DOMAIN=.*/MYLAB_DOMAIN=`+domain+`/' .env &&
		printf 'services:\n  master:\n    environment:\n      MYLAB_LOG_LEVEL: debug\n' >compose.local.yaml &&
		echo COMPOSE_FILE=compose.yaml:compose.local.yaml >>.env &&
		mkdir -m 0700 secrets && (umask 077 && openssl rand -base64 32 >secrets/mylab_kek && echo sm7p-pass >secrets/smtp_password) &&
		chown 10001:10001 secrets/* && chown 1001 . .env *.yaml && docker compose up -d --wait`)
	s := &server{t: t, dir: deploymentAt}
	s.trust()
	s.people()
	before := s.files()
	came := func(t *testing.T, out string) {
		t.Helper()
		s.t = t
		has(t, out, "mylab "+previous+" runs again")
		s.at(t, previous, "before")
		if after := s.files(); after != before {
			t.Errorf("the files are\n%s\nwere\n%s", after, before)
		}
	}

	t.Run("a version that migrates the database and stops", func(t *testing.T) {
		r := start(t, root, script(breaks))
		r.answer(updateNow, "y")
		out := r.exits(1)
		has(t, out, "mylab "+breaks+" didn't start: it stopped", "migrated, and then it broke")
		came(t, out)
		has(t, sh(t, "cat "+s.dir+"/backups/*/log"), "migrated, and then it broke")
	})
	t.Run("a version that's never ready", func(t *testing.T) {
		r := start(t, root, script(neverWell))
		r.answer(updateNow, "y")
		out := r.exits(1)
		has(t, out, "mylab "+neverWell+" didn't start: it runs, but isn't ready")
		came(t, out)
	})
	t.Run("a Caddy that doesn't start", func(t *testing.T) {
		r := start(t, root, script("bad-caddy"))
		r.answer(updateNow, "y")
		out := r.exits(1)
		has(t, out, "Caddy stopped: ")
		came(t, out)
	})
	t.Run("a backup that fails", func(t *testing.T) {
		// This docker runs the other, but for the backup.
		write(t, "/usr/local/bin/docker", "#!/bin/sh\ncase \"$*\" in *'mylab-master backup'*) echo no backup >&2; exit 1 ;; esac\nexec /usr/bin/docker \"$@\"\n")
		sh(t, "chmod 0755 /usr/local/bin/docker")
		defer sh(t, "rm /usr/local/bin/docker")
		r := start(t, root, script(version))
		r.answer(updateNow, "y")
		out := r.exits(1)
		has(t, out, "the backup failed: no backup", "Nothing was changed")
		came(t, out)
	})
	for _, how := range []string{"ctrl-c", "hangup", "killed", "server down"} {
		t.Run("interrupted by "+how, func(t *testing.T) {
			r := start(t, asked, "trap : INT; "+script(version))
			r.answer("password for asked", "asked")
			r.answer(updateNow, "y")
			r.expect("Starting mylab " + version)
			waitFor(t, func() bool {
				return strings.Contains(sh(t, "docker ps --format '{{.Image}}'"), ":"+version)
			})
			switch how {
			case "ctrl-c":
				r.press("\x03\x03\x03")
				came(t, r.exits(130))
			case "hangup":
				_ = r.terminal.Close()
				waitFor(t, func() bool { return !exists(s.dir + "/.update") })
				came(t, "mylab "+previous+" runs again")
			case "killed":
				sh(t, "kill -9 $(cut -d ' ' -f 1 "+s.dir+"/.update/pid)")
				waitFor(t, func() bool { return !exists(s.dir + "/.update") })
				came(t, "mylab "+previous+" runs again")
			case "server down":
				sh(t, "kill -9 $(cat "+s.dir+"/.update/watcher) $(cut -d ' ' -f 1 "+s.dir+"/.update/pid)")
				if _, err := s.ask("/version"); err == nil {
					t.Error("mylab answers, with its update cut off")
				}
				out := start(t, root, script(version)).exits(1)
				has(t, out, "An earlier run was cut off")
				came(t, out)
			}
		})
	}

	t.Run("an edited file", func(t *testing.T) {
		sh(t, "echo '# mine' >>"+s.dir+"/Caddyfile")
		has(t, start(t, root, script("bad-caddy")).exits(1), "You've edited Caddyfile, which this release changes", wontChange)
		s.at(t, previous, "before")
	})
	t.Run("the update", func(t *testing.T) {
		// The edit can stay only while the release has the same Caddyfile.
		same := read(t, earlierFiles+"/Caddyfile") == sh(t, "tar -xzOf /installer/"+version+"/mylab-deploy.tar.gz Caddyfile")
		if !same {
			sh(t, "cat "+earlierFiles+"/Caddyfile >"+s.dir+"/Caddyfile")
		}
		r := start(t, asked, script(version))
		r.answer("password for asked", "asked")
		if same {
			r.expect("You've edited Caddyfile, and this release doesn't change it")
		}
		r.answer(updateNow, "y")
		has(t, r.exits(0), "mylab "+version+" runs, in "+s.dir, "The backup of "+previous, "SMTP credentials are missing")
		s.at(t, version, "before")
		has(t, sh(t, "cd "+s.dir+" && docker compose exec -T master env"), "MYLAB_LOG_LEVEL=debug")
		if same {
			has(t, sh(t, "tail -n 1 "+s.dir+"/Caddyfile"), "# mine")
		}
		// The user's own commands find nothing to change.
		containers := sh(t, "docker ps --quiet")
		sh(t, "cd "+s.dir+" && docker compose up -d")
		if after := sh(t, "docker ps --quiet"); after != containers {
			t.Error("docker compose up -d made new containers")
		}
		has(t, start(t, root, script(version)).exits(0), "already, so "+wontChange)
	})
	t.Run("back again, after a new key", func(t *testing.T) {
		s.t = t
		s.set("after")
		s.at(t, version, "after")
		// As operations/keys.md has it.
		sh(t, "cd "+s.dir+" && mv secrets/mylab_kek secrets/mylab_kek_previous && (umask 077 && openssl rand -base64 32 >secrets/mylab_kek) && chown 10001:10001 secrets/mylab_kek && "+
			"COMPOSE_FILE=compose.yaml:compose.local.yaml:compose.previous-kek.yaml docker compose up -d --wait && docker compose exec -T master mylab-master keys rotate && "+
			"docker compose up -d --wait && mv secrets/mylab_kek_previous /root/")
		back := script(version) + " -s -- --rollback"
		has(t, start(t, root, back).exits(1), "The encryption key was replaced since this backup")
		s.at(t, version, "after")

		sh(t, "mv /root/mylab_kek_previous "+s.dir+"/secrets/")
		r := start(t, root, back)
		r.answer(goBackNow+previous, "y")
		has(t, r.exits(0), "mylab "+previous+" runs", "keys rotate")
		s.at(t, previous, "before")
		sh(t, "cd "+s.dir+" && docker compose exec -T master mylab-master keys rotate && docker compose up -d --wait")
		s.at(t, previous, "before")
	})
	sh(t, "cd "+s.dir+" && docker compose down --volumes && rm -r "+s.dir)

	// The previous release, as install.sh would have installed it: the same
	// script, for that version.
	t.Run("an install of the script", func(t *testing.T) {
		r := start(t, admin, "curl -fsSL http://"+address+"/"+previous+"/install.sh | sh")
		r.answer("The domain for mylab", domain)
		r.answer("Set up email now?", "y")
		r.answer("Mail server", "smtp.example.net")
		r.answer("Port", "")
		r.answer("Encryption", "")
		r.answer("Username", "ops@example.com")
		r.answer("Password (not shown)", password)
		r.answer("Sender's address", "")
		r.answer("Install mylab "+previous, "")
		r.expect("Starting mylab")
		s := &server{t: t, dir: dir}
		waitFor(t, func() bool { return exists(dir) })
		s.trust()
		r.exits(0)
		s.people()

		r = start(t, admin, script(version))
		r.answer(updateNow, "y")
		hasNot(t, r.exits(0), "SMTP credentials are missing", "p4ss")
		s.at(t, version, "before")
		if got := strings.TrimSpace(sh(t, "stat -c %U "+dir+"/.env "+dir+"/compose.yaml | sort -u")); got != "admin" {
			t.Errorf("the files are %s's", got)
		}
	})
}

// trust has the server itself trust Caddy's own authority: sudo wouldn't pass
// a variable on.
func (s *server) trust() {
	s.t.Helper()
	sh(s.t, `cd `+s.dir+` && for i in $(seq 120); do
		docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt /usr/local/share/ca-certificates/caddy.crt 2>/dev/null &&
			update-ca-certificates >/dev/null 2>&1 && curl -fsS --max-time 5 https://`+domain+`/readyz && exit
		sleep 1
	done; exit 1`)
}

func (s *server) ask(path string, args ...string) (string, error) {
	return output(s.t, "curl", append([]string{"-sS", "--fail-with-body", "--max-time", "10", "-H", "Content-Type: application/json", "https://" + domain + path}, args...)...)
}

// do asks the master as the admin, and returns the answer's field.
func (s *server) do(field, path string, args ...string) string {
	s.t.Helper()
	if s.token != "" {
		args = append(args, "-H", "Authorization: Bearer "+s.token)
	}
	out, err := s.ask(path, args...)
	if err != nil {
		s.t.Fatalf("%s: %v\n%s", path, err, out)
	}
	if field == "" {
		return out
	}
	var answer map[string]any
	if err := json.Unmarshal([]byte(out), &answer); err != nil {
		s.t.Fatalf("%s: %v\n%s", path, err, out)
	}
	return fmt.Sprint(answer[field])
}

const credentials = `"email":"admin@example.com","password":"correct horse battery staple"` //nolint:gosec // G101: the test's own.

// people creates the admin, a project, and a variable, whose value the
// database has encrypted.
func (s *server) people() {
	s.t.Helper()
	token := strings.TrimSpace(sh(s.t, "cd "+s.dir+" && docker compose logs master | grep -o 'mlb_[a-z2-7]*' | tail -n 1"))
	s.do("id", "/api/v1/setup/admin", "-d", `{"setup_token":"`+token+`","display_name":"Admin",`+credentials+`}`)
	s.token = s.do("token", "/api/v1/auth/password", "-d", `{`+credentials+`}`)
	s.project = s.do("id", "/api/v1/projects", "-d", `{"name":"web"}`)
	s.do("id", "/api/v1/projects/"+s.project+"/variables", "-d", `{"name":"WHEN","value":"before"}`)
}

// set gives the variable another value.
func (s *server) set(value string) {
	s.t.Helper()
	s.do("", "/api/v1/projects/"+s.project+"/variables/WHEN", "-X", "PATCH", "-d", `{"value":"`+value+`"}`)
}

// at checks that the version answers, with the data as it was.
func (s *server) at(t *testing.T, version, value string) {
	t.Helper()
	s.t = t
	if got := s.do("version", "/version"); got != version {
		t.Errorf("version %s runs, want %s", got, version)
	}
	// Signing in again: the password is in the database too.
	s.token = ""
	s.token = s.do("token", "/api/v1/auth/password", "-d", `{`+credentials+`}`)
	has(t, s.do("", "/api/v1/projects/"+s.project+"/variables?include_values=true"), `"value":"`+value+`"`)
	if exists(s.dir + "/.update") {
		t.Error("the run left its own files")
	}
	key := strings.TrimSpace(read(t, s.dir+"/secrets/mylab_kek"))
	if out, err := output(t, "grep", "-rlF", key, s.dir+"/backups"); err == nil {
		t.Errorf("the encryption key is in %s", out)
	}
}

// files is the deployment without its backups.
func (s *server) files() string {
	s.t.Helper()
	return sh(s.t, "cd "+s.dir+` && find . -path ./backups -prune -o -print | sort | xargs stat -c '%n %A %u %g' &&
		find . -path ./backups -prune -o -type f -print | sort | xargs sha256sum`)
}
