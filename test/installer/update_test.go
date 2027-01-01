//go:build linux

package installer

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
)

const (
	// earlier is the version that's installed before an update, and the
	// files that its release had (check.sh).
	earlier      = "0.9.1"
	earlierFiles = "/earlier"

	update     = "curl -fsSL http://" + address + "/update.sh | sh"
	goBack     = update + " -s -- --rollback"
	updateNow  = "Update now? [y/N]"
	goBackNow  = "Go back to mylab "
	backups    = dir + "/backups"
	lock       = dir + "/.update"
	wontChange = "nothing was changed"
)

// handMade puts a server back to one with the earlier version, installed as
// its install page has it, with the files of /fake.
func handMade(t *testing.T, answers ...string) {
	t.Helper()
	reset(t, append([]string{
		"files=" + dir + "/compose.yaml", "dir=" + dir, "version=" + earlier,
		"image=ghcr.io/analitika-tech/mylab/platform:" + earlier,
		"master=running healthy 0", "caddy=running 0", "database=migrated by " + earlier,
	}, answers...)...)
	shell(t, "cp -R "+earlierFiles+" "+dir+" && cd "+dir+` && cp .env.example .env &&
		sed -i 's/^MYLAB_VERSION=.*/MYLAB_VERSION=`+earlier+`/; s/^MYLAB_DOMAIN=.*/MYLAB_DOMAIN=mylab.test/' .env &&
		mkdir -m 0700 secrets && openssl rand -base64 32 >secrets/mylab_kek && echo sm7p-pass >secrets/smtp_password &&
		chmod 0600 secrets/* && chown 10001:10001 secrets/*`)
}

func shell(t *testing.T, command string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "sh", "-c", command).CombinedOutput() //nolint:gosec // G204: the test's own.
	if err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
	return string(out)
}

// deployment is every file of the deployment but the backups, with its mode,
// owner and text.
func deployment(t *testing.T) string {
	t.Helper()
	return shell(t, "cd "+dir+` && find . -path ./backups -prune -o -print | sort | xargs stat -c '%n %A %u %g' &&
		find . -path ./backups -prune -o -type f -print | sort | xargs sha256sum`)
}

// runs checks what the server runs, that the run left nothing behind, and
// that no backup has a secret or is for others to read.
func runs(t *testing.T, want string) {
	t.Helper()
	if got := strings.TrimSpace(read(t, fake+"/version")); got != want {
		t.Errorf("version %s runs, want %s", got, want)
	}
	if got := read(t, fake+"/master") + read(t, fake+"/caddy"); got != "running healthy 0\nrunning 0\n" {
		t.Errorf("the containers are %q", got)
	}
	if exists(lock) {
		t.Error("the run left its own files")
	}
	if !exists(backups) {
		return
	}
	for _, secret := range []string{"mylab_kek", "smtp_password"} {
		value := strings.TrimSpace(read(t, dir+"/secrets/"+secret))
		if out, err := exec.CommandContext(t.Context(), "grep", "-rlF", value, backups).Output(); err == nil { //nolint:gosec // G204: the test's own.
			t.Errorf("%s is in %s", secret, out)
		}
	}
	if out := shell(t, "find "+backups+" -perm /077 -o ! -user 0"); out != "" {
		t.Errorf("others than root may read %s", out)
	}
}

// saved lists the backups, oldest first, by their kind and version.
func saved(t *testing.T) []string {
	t.Helper()
	manifests, err := filepath.Glob(backups + "/*/manifest")
	if err != nil {
		t.Fatal(err)
	}
	var list []string
	for _, file := range manifests {
		manifest := read(t, file)
		kind := regexp.MustCompile(`(?m)^kind=(.*)$`).FindStringSubmatch(manifest)
		of := regexp.MustCompile(`(?m)^version=(.*)$`).FindStringSubmatch(manifest)
		list = append(list, kind[1]+" "+of[1])
	}
	return list
}

func TestUpdate(t *testing.T) {
	for _, as := range []user{root, admin, asked} {
		t.Run(as.name, func(t *testing.T) {
			handMade(t)
			// What the script leaves alone, in .env above all.
			write(t, dir+"/compose.local.yaml", "services: {}\n")
			write(t, fake+"/files", dir+"/compose.yaml\n"+dir+"/compose.local.yaml\n")
			shell(t, "cd "+dir+" && printf '%s\n' '# my own' COMPOSE_FILE=compose.yaml:compose.local.yaml >>.env && chmod 0640 .env && chown 1001 .env compose.yaml")
			settings := read(t, dir+"/.env")
			key := read(t, dir+"/secrets/mylab_kek")

			r := start(t, as, update, "MYLAB_VERSION=0.0.1", "COMPOSE_FILE=other.yaml")
			if as == asked {
				r.answer("password for asked", "asked")
			}
			r.expect("Update mylab from " + earlier + " to " + version)
			r.expect("/releases/tag/v" + version)
			r.answer(updateNow, "y")
			out := r.exits(0)
			runs(t, version)
			has(t, out, "mylab "+version+" runs, in "+dir, "The backup of "+earlier+" is in "+backups, "--rollback",
				"cat "+dir+"/secrets/mylab_kek", "The workers of "+earlier+" go on working.",
				"SMTP credentials are missing", "is still the example")
			hasNot(t, out, strings.TrimSpace(key), "mlb_abc")
			if got, want := read(t, dir+"/.env"), strings.Replace(settings, "MYLAB_VERSION="+earlier, "MYLAB_VERSION="+version, 1); got != want {
				t.Errorf(".env is\n%s\nwant\n%s", got, want)
			}
			if got := shell(t, "cd "+dir+" && stat -c '%a %u' .env compose.yaml smtp_password"); got != "640 1001\n644 1001\n644 1001\n" {
				t.Errorf("the modes and owners are\n%s", got)
			}
			shell(t, "mkdir -p /tmp/new && tar -xzf "+dist+"/mylab-deploy.tar.gz -C /tmp/new && cd /tmp/new && for file in $(ls -A); do cmp $file "+dir+"/$file; done")
			if got := read(t, dir+"/compose.local.yaml"); got != "services: {}\n" {
				t.Error("the override changed")
			}
			if got := saved(t); fmt.Sprint(got) != "[update "+earlier+"]" {
				t.Errorf("the backups are %v", got)
			}
			if got := read(t, fake+"/database"); got != "migrated by "+earlier+"\nmigrated by "+version+"\n" {
				t.Errorf("the database is %q", got)
			}

			has(t, start(t, root, update).exits(0), "mylab "+version+" runs in "+dir+" already, so "+wontChange)
		})
	}
}

// Email that works has no warning, and a release that refuses older workers
// says so before and after.
func TestUpdateSays(t *testing.T) {
	handMade(t, "min-worker=0.0.9")
	shell(t, "sed -i 's/smtp.example.com/smtp.test/' "+dir+"/.env")
	r := start(t, root, update)
	r.expect("It refuses workers older than ")
	r.answer(updateNow, "y")
	out := r.exits(0)
	has(t, out, "Run worker-install in every project: workers older than")
	hasNot(t, out, "SMTP credentials are missing")
}

// stops checks that a run ended with the texts before it changed anything.
func stops(t *testing.T, as user, command string, want ...string) {
	t.Helper()
	before := deployment(t)
	out := start(t, as, command).exits(1)
	has(t, out, append(want, wontChange)...)
	hasNot(t, out, "[y/N]")
	if after := deployment(t); after != before {
		t.Errorf("it changed the files:\n%s\nwas\n%s", after, before)
	}
	hasNot(t, read(t, fake+"/calls"), " stop ", " up -d", " pull ")
	if len(saved(t)) > 0 || exists(lock) {
		t.Error("it left something")
	}
}

func TestUpdateChecks(t *testing.T) {
	tests := map[string]struct {
		answers []string
		do      string
		command string
		want    []string
	}{
		"not healthy":        {answers: []string{"master=running unhealthy 0"}, want: []string{"mylab 0.9.1 isn't running well", "docker compose logs master"}},
		"stopped":            {answers: []string{"master=exited  0"}, want: []string{"isn't running well"}},
		"no container":       {do: "rm /fake/master", want: []string{"has no container", "docker compose up -d"}},
		"not installed":      {do: "rm /fake/master && mv " + dir + " /opt/away", want: []string{"mylab isn't installed", "install.sh | sh"}},
		"two":                {answers: []string{"masters=master\nmaster"}, want: []string{"more than one mylab"}},
		"a file missing":     {do: "rm " + dir + "/secrets/mylab_kek", want: []string{"these files are missing", "secrets/mylab_kek"}},
		"unfinished install": {do: "touch " + dir + "/.install-unfinished", want: []string{"hasn't finished"}},
		"not applied":        {do: "sed -i 's/^MYLAB_VERSION=.*/MYLAB_VERSION=0.9.0/' " + dir + "/.env", want: []string{"was changed since mylab was started", ":0.9.0, and"}},
		"image in a file": {
			answers: []string{"image=pinned:" + earlier},
			do:      "printf 'services:\n  master:\n    image: pinned:0.9.1\n' >" + dir + "/mine.yaml && echo " + dir + "/mine.yaml >>/fake/files",
			want:    []string{"A compose file of your own sets the master's image, pinned:0.9.1"},
		},
		"newer":        {answers: []string{"version=9.8.8", "image=ghcr.io/analitika-tech/mylab/platform:9.8.8"}, do: "sed -i 's/^MYLAB_VERSION=.*/MYLAB_VERSION=9.8.8/' " + dir + "/.env", want: []string{"mylab 9.8.8 runs in", "newer than " + version}},
		"no space":     {answers: []string{"size=99999999999"}, want: []string{"There's too little space", "MB free", "docker image prune"}},
		"edited":       {do: "echo '# mine' >>" + dir + "/compose.yaml", want: []string{"-# mine", "You've edited compose.yaml, which this release changes", "#a-file-that-you-edited"}},
		"option":       {command: update + " -s -- --force", want: []string{"The only option is --rollback."}},
		"no backup":    {command: goBack, want: []string{"There's no backup of an older version than 0.9.1"}},
		"docker stops": {answers: []string{"stopped"}, want: []string{"Docker isn't running"}},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			handMade(t, test.answers...)
			t.Cleanup(func() { _ = os.RemoveAll("/opt/away") })
			if test.do != "" {
				shell(t, test.do)
			}
			command := test.command
			if command == "" {
				command = update
			}
			if name == "not installed" {
				has(t, start(t, root, command).exits(1), test.want...)
				return
			}
			if name == "option" {
				has(t, start(t, root, command).exits(1), test.want...)
				runs(t, earlier)
				return
			}
			stops(t, root, command, test.want...)
		})
	}
	t.Run("without a terminal", func(t *testing.T) {
		handMade(t)
		cmd := exec.CommandContext(t.Context(), "sh", "-c", update)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Error("the run succeeded")
		}
		has(t, string(out), "There's no terminal to ask you through.", wontChange)
		runs(t, earlier)
	})
	t.Run("without sudo", func(t *testing.T) {
		handMade(t)
		hide(t, "sudo")
		has(t, start(t, admin, update).exits(1), "You aren't root, and sudo isn't installed.")
		runs(t, earlier)
	})
}

// An edited file stays when the release doesn't change it. Nobody has edited
// the files of a build of main between releases.
func TestUpdateFiles(t *testing.T) {
	t.Run("edited Caddyfile", func(t *testing.T) {
		handMade(t)
		shell(t, "echo '# mine' >>"+dir+"/Caddyfile")
		mine := read(t, dir+"/Caddyfile")
		r := start(t, root, update)
		r.expect("You've edited Caddyfile, and this release doesn't change it, so yours stays.")
		r.answer(updateNow, "y")
		r.exits(0)
		runs(t, version)
		if read(t, dir+"/Caddyfile") != mine {
			t.Error("the edit is gone")
		}
	})
	t.Run("a build", func(t *testing.T) {
		handMade(t, "version=0.9.2-dev.5", "image=mylab-platform:dev")
		shell(t, "cd "+dir+" && cp "+earlierFiles+"/../between/compose.yaml . && sed -i 's/^MYLAB_VERSION=.*/MYLAB_IMAGE=mylab-platform\\nMYLAB_VERSION=dev/' .env")
		r := start(t, root, update)
		r.expect("MYLAB_IMAGE=mylab-platform is taken out of .env")
		r.answer(updateNow, "y")
		r.exits(0)
		runs(t, version)
		if got := strings.TrimSpace(read(t, fake+"/image")); got != "ghcr.io/analitika-tech/mylab/platform:"+version {
			t.Errorf("the image is %s", got)
		}
	})
	t.Run("a mirror", func(t *testing.T) {
		handMade(t, "image=registry.test/mylab:"+earlier)
		shell(t, "echo MYLAB_IMAGE=registry.test/mylab >>"+dir+"/.env")
		r := start(t, root, update)
		r.answer(updateNow, "y")
		r.exits(0)
		if got := strings.TrimSpace(read(t, fake+"/image")); got != "registry.test/mylab:"+version {
			t.Errorf("the image is %s", got)
		}
	})
}

// Until mylab is stopped, an end of any kind leaves it running, and as it was.
func TestUpdateBeforeTheStop(t *testing.T) {
	for name, test := range map[string]struct {
		answers []string
		answer  string
		keys    string
		exit    int
		want    string
	}{
		"no":             {answer: "", exit: 0, want: "Nothing was changed."},
		"ctrl-c":         {keys: "\x03", exit: 130},
		"pull fails":     {answers: []string{"pull-fails"}, answer: "y", exit: 1, want: "Couldn't pull the images, so nothing was changed."},
		"ctrl-c at pull": {answers: []string{"pull-waits"}, answer: "y", keys: "\x03", exit: 130},
	} {
		t.Run(name, func(t *testing.T) {
			handMade(t, test.answers...)
			before := deployment(t)
			r := start(t, root, "trap : INT; "+update)
			if name == "ctrl-c" {
				r.expect(updateNow)
			} else {
				r.answer(updateNow, test.answer)
			}
			if name == "ctrl-c at pull" {
				waitFor(t, func() bool { return exists(fake + "/pull-reached") })
			}
			if test.keys != "" {
				r.press(test.keys)
			}
			has(t, r.exits(test.exit), test.want)
			runs(t, earlier)
			if after := deployment(t); after != before || len(saved(t)) > 0 {
				t.Errorf("it changed something:\n%s", after)
			}
			hasNot(t, read(t, fake+"/calls"), " stop ")
		})
	}
}

// A failure after the stop brings the earlier version back, with its files and
// its database.
func TestUpdateFails(t *testing.T) {
	for name, test := range map[string]struct {
		answers []string
		want    string
		// unchanged is whether it fails before the new version has started,
		// and so leaves no backup.
		unchanged bool
	}{
		"stop":             {[]string{"stop-fails"}, "mylab couldn't be stopped", true},
		"backup":           {[]string{"backup-fails"}, "the backup failed: backup failed, as the test has it", true},
		"backup cut short": {[]string{"backup-short"}, "the backup isn't a whole copy", true},
		"start":            {[]string{"breaks=" + version, "start-fails"}, "Docker couldn't start it: start failed", false},
		"exits":            {[]string{"breaks=" + version}, "it stopped", false},
		"restarts":         {[]string{"breaks=" + version, "broken=restarting  3"}, "it stopped", false},
		"not ready":        {[]string{"breaks=" + version, "broken=running unhealthy 0", "health-log=not ready: GET /readyz answered 503"}, "it runs, but isn't ready", false},
		"never answers":    {[]string{"breaks=" + version, "broken=running unhealthy 0"}, "it wasn't ready after 600 seconds", false},
		"another version":  {[]string{"says=1.1.1"}, "it says that it's 1.1.1, and not " + version, false},
		"Caddy":            {[]string{"breaks-caddy=" + version}, "Caddy stopped: Caddy says why", false},
	} {
		t.Run(name, func(t *testing.T) {
			handMade(t, test.answers...)
			quick(t)
			before, database := deployment(t), read(t, fake+"/database")
			r := start(t, root, update)
			r.answer(updateNow, "y")
			if test.unchanged {
				out := r.exits(1)
				has(t, out, test.want, "Nothing was changed, and mylab "+earlier+" runs again.")
			} else {
				r.expect("Going back to mylab " + earlier)
				// What it says holds for the later version alone.
				_ = os.Remove(fake + "/says")
				_ = os.Remove(fake + "/health-log")
				out := r.exits(1)
				has(t, out, "mylab "+version+" didn't start: "+test.want, "mylab "+earlier+" runs again, with its data as it was before")
				hasNot(t, out, "mlb_abc")
				if got := saved(t); fmt.Sprint(got) != "[failed "+earlier+"]" {
					t.Errorf("the backups are %v", got)
				}
				log := shell(t, "cat "+backups+"/*/log")
				has(t, log, "says why, setup token mlb_...", test.want)
			}
			runs(t, earlier)
			if after := deployment(t); after != before {
				t.Errorf("the files are\n%s\nwere\n%s", after, before)
			}
			if got := read(t, fake+"/database"); got != database {
				t.Errorf("the database is %q", got)
			}
			if test.unchanged && len(saved(t)) > 0 {
				t.Error("it left a backup")
			}
		})
	}
}

// quick has sleep return at once, and so the run's waits.
func quick(t *testing.T) {
	t.Helper()
	write(t, "/usr/local/bin/sleep", "#!/bin/sh\n")
	if err := os.Chmod("/usr/local/bin/sleep", 0o755); err != nil { //nolint:gosec // G302: a command.
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove("/usr/local/bin/sleep") })
}

// However a run ends after the stop, mylab runs again as it was: at once after
// Ctrl-C or a lost connection, and with the next run after a kill.
func TestUpdateInterrupted(t *testing.T) {
	for _, at := range []string{"stop", "backup", "start"} {
		for _, how := range []string{"ctrl-c", "ctrl-c again and again", "hangup", "killed", "server down"} {
			t.Run(at+" "+how, func(t *testing.T) {
				handMade(t, "breaks="+version, at+"-waits")
				before, database := deployment(t), read(t, fake+"/database")
				as := root
				if how == "hangup" {
					// Nobody could give sudo the password any more.
					as = asked
				}
				r := start(t, as, "trap : INT; "+update)
				if as == asked {
					r.answer("password for asked", "asked")
				}
				r.answer(updateNow, "y")
				waitFor(t, func() bool { return exists(fake + "/" + at + "-reached") })
				if err := os.Remove(fake + "/" + at + "-waits"); err != nil {
					t.Fatal(err)
				}
				switch how {
				case "ctrl-c":
					r.press("\x03")
				case "ctrl-c again and again":
					for range 5 {
						r.press("\x03")
					}
				case "hangup":
					_ = r.terminal.Close()
				case "killed":
					// The process that watches over it goes back.
					shell(t, "kill -9 $(cut -d ' ' -f 1 "+lock+"/pid); pkill -9 -fx '/bin/sleep 60' || true")
					has(t, start(t, root, update).exits(1), "Another update is running")
				case "server down":
					shell(t, "kill -9 $(cat "+lock+"/watcher) $(cut -d ' ' -f 1 "+lock+"/pid); pkill -9 -fx '/bin/sleep 60' || true")
					if at != "stop" && strings.Contains(read(t, fake+"/master"), "healthy") {
						t.Fatal("mylab runs already")
					}
					_ = os.Remove(fake + "/breaks")
					out := start(t, root, update).exits(1)
					has(t, out, "An earlier run was cut off, so that's ended first", "mylab "+earlier+" runs again")
				}
				if strings.HasPrefix(how, "ctrl-c") {
					has(t, r.exits(130), "was interrupted", "mylab "+earlier+" runs again")
					r.echoes()
				}
				waitFor(t, func() bool { return !exists(lock) })
				runs(t, earlier)
				if after := deployment(t); after != before {
					t.Errorf("the files are\n%s\nwere\n%s", after, before)
				}
				if got := read(t, fake+"/database"); got != database {
					t.Errorf("the database is %q", got)
				}
				// And then it can be updated.
				_ = os.Remove(fake + "/breaks")
				r = start(t, root, update)
				r.answer(updateNow, "y")
				r.exits(0)
				runs(t, version)
				if got := saved(t); fmt.Sprint(got) != "[update "+earlier+"]" {
					t.Errorf("the backups are %v", got)
				}
			})
		}
	}
}

// When the earlier version doesn't come back either, the backup stays, and the
// next run tries again.
func TestUpdateGoesBackLater(t *testing.T) {
	handMade(t, "breaks="+version, "restore-fails")
	before := deployment(t)
	r := start(t, root, update)
	r.answer(updateNow, "y")
	has(t, r.exits(1), "mylab "+earlier+" didn't come back either: the database couldn't be put back", "Nothing is lost: the backup is in "+backups)
	if err := os.Remove(fake + "/restore-fails"); err != nil {
		t.Fatal(err)
	}
	has(t, start(t, root, update).exits(1), "mylab "+earlier+" runs again, with its data as it was before")
	runs(t, earlier)
	if after := deployment(t); after != before {
		t.Errorf("the files are\n%s\nwere\n%s", after, before)
	}
}

// What a killed run left isn't put back once someone has started mylab by
// hand, and may have used it since.
func TestUpdateStartedByHand(t *testing.T) {
	handMade(t, "breaks="+version, "start-waits")
	r := start(t, root, update)
	r.answer(updateNow, "y")
	waitFor(t, func() bool { return exists(fake + "/start-reached") })
	shell(t, "kill -9 $(cat "+lock+"/watcher) $(cut -d ' ' -f 1 "+lock+"/pid); pkill -9 -fx '/bin/sleep 60' || true; rm /fake/start-waits /fake/breaks")
	write(t, fake+"/master", "running healthy 0\n")
	write(t, fake+"/caddy", "running 0\n")
	shell(t, "echo 'used by people' >>/fake/database")
	has(t, start(t, root, update).exits(0), "mylab was started since, so it stays as it is.", "mylab "+version+" runs")
	runs(t, version)
	has(t, read(t, fake+"/database"), "used by people")
}

func TestUpdateLock(t *testing.T) {
	handMade(t, "pull-waits")
	first := start(t, root, update)
	first.answer(updateNow, "y")
	waitFor(t, func() bool { return exists(fake + "/pull-reached") })
	has(t, start(t, root, update).exits(1), "Another update is running, as process ", wontChange)
	if !exists(lock + "/staged") {
		t.Error("it disturbed the other run")
	}
}

func TestUpdateKeepsFive(t *testing.T) {
	handMade(t)
	for i := range 7 {
		kind := "update"
		if i == 6 {
			kind = "failed"
		}
		shell(t, fmt.Sprintf("umask 077; mkdir -p %[1]s/2026010%[2]dT000000Z-0.%[2]d.0 && printf 'kind=%[3]s\nversion=0.%[2]d.0\n' >%[1]s/2026010%[2]dT000000Z-0.%[2]d.0/manifest", backups, i+1, kind))
	}
	shell(t, "umask 077; mkdir "+backups+"/mine && echo x >"+backups+"/mine/file")
	r := start(t, root, update)
	r.answer(updateNow, "y")
	r.exits(0)
	if got := fmt.Sprint(saved(t)); got != "[update 0.3.0 update 0.4.0 update 0.5.0 update 0.6.0 update 0.9.1]" {
		t.Errorf("the backups are %s", got)
	}
	if !exists(backups + "/mine/file") {
		t.Error("it deleted someone else's directory")
	}
}

// updated is a server after an update, on which people have worked since.
func updated(t *testing.T) (before string) {
	t.Helper()
	handMade(t)
	before = deployment(t)
	r := start(t, root, update)
	r.answer(updateNow, "y")
	r.exits(0)
	shell(t, "echo 'a later project' >>/fake/database")
	return before
}

func TestRollback(t *testing.T) {
	before := updated(t)
	r := start(t, root, goBack)
	r.expect("Go back from mylab " + version + " to " + earlier)
	r.expect("is lost: projects, servers")
	r.answer(goBackNow+earlier+" now? [y/N]", "y")
	out := r.exits(0)
	runs(t, earlier)
	if after := deployment(t); after != before {
		t.Errorf("the files are\n%s\nwere\n%s", after, before)
	}
	if got := read(t, fake+"/database"); got != "migrated by "+earlier+"\n" {
		t.Errorf("the database is %q", got)
	}
	has(t, out, "What ran until now, mylab "+version+" with its data, is in "+backups)
	if got := fmt.Sprint(saved(t)); got != "[update "+earlier+" rollback "+version+"]" {
		t.Errorf("the backups are %s", got)
	}
	has(t, shell(t, "cat "+backups+"/*-"+version+"/mylab.db"), "a later project")

	// It never goes forward again by itself.
	has(t, start(t, root, goBack).exits(1), "There's no backup of an older version than "+earlier)
	// But an update does, with a backup of its own.
	r = start(t, root, update)
	r.answer(updateNow, "y")
	r.exits(0)
	runs(t, version)
}

func TestRollbackStops(t *testing.T) {
	for name, test := range map[string]struct{ do, want string }{
		"no":              {"", "Nothing was changed."},
		"damaged":         {"echo x | tee -a " + backups + "/*-" + earlier + "/mylab.db", "isn't what it was when it was made"},
		"another key":     {"openssl rand -base64 32 >" + dir + "/secrets/mylab_kek", "The encryption key was replaced since this backup"},
		"a wrong old key": {"openssl rand -base64 32 >" + dir + "/secrets/mylab_kek && openssl rand -base64 32 >" + dir + "/secrets/mylab_kek_previous", "The encryption key was replaced since this backup"},
		"another image":   {"echo sha256:other >/fake/image-id", "isn't the one that the backup was made with"},
	} {
		t.Run(name, func(t *testing.T) {
			updated(t)
			if test.do != "" {
				shell(t, test.do)
			}
			before, database := deployment(t), read(t, fake+"/database")
			write(t, fake+"/calls", "")
			r := start(t, root, goBack)
			if name == "no" {
				r.answer(goBackNow, "")
				has(t, r.exits(0), test.want)
			} else {
				has(t, r.exits(1), test.want, wontChange)
			}
			runs(t, version)
			if deployment(t) != before || read(t, fake+"/database") != database {
				t.Error("it changed something")
			}
			hasNot(t, read(t, fake+"/calls"), " stop ")
		})
	}
}

// With the previous key beside the new one, the old version gets both.
func TestRollbackAfterKeyRotation(t *testing.T) {
	updated(t)
	shell(t, "cd "+dir+"/secrets && mv mylab_kek mylab_kek_previous && openssl rand -base64 32 >mylab_kek")
	r := start(t, root, goBack)
	r.answer(goBackNow, "y")
	has(t, r.exits(0), "mylab-master keys rotate")
	runs(t, earlier)
	has(t, read(t, fake+"/calls"), "-f "+dir+"/compose.yaml -f "+dir+"/compose.previous-kek.yaml up -d --no-deps master")
}

// A rollback that fails comes back to what ran, with what's been done in it.
func TestRollbackFails(t *testing.T) {
	updated(t)
	before, database := deployment(t), read(t, fake+"/database")
	write(t, fake+"/breaks", earlier+"\n")
	r := start(t, root, goBack)
	r.answer(goBackNow, "y")
	has(t, r.exits(1), "mylab "+earlier+" didn't start: it stopped", "mylab "+version+" runs again, with its data as it was before")
	runs(t, version)
	if after := deployment(t); after != before {
		t.Errorf("the files are\n%s\nwere\n%s", after, before)
	}
	if got := read(t, fake+"/database"); got != database {
		t.Errorf("the database is %q", got)
	}
}

// The script's order of versions, by SemVer.
func TestOlder(t *testing.T) {
	reset(t)
	program := read(t, dist+"/update.sh")
	from := strings.Index(program, "older() {")
	function := program[from : from+strings.Index(program[from:], "\n}\n")+3]
	versions := []string{"0.2.0", "0.9.0", "0.9.1", "0.9.2-dev.9", "0.9.2-dev.10", "0.9.2-dev.10.dirty", "0.9.2-rc.1", "0.9.2-rc.1.dev.3", "0.9.2-rc.2", "0.9.2", "0.10.0", "1.0.0"}
	for i, a := range versions {
		for j, b := range versions {
			cmd := exec.CommandContext(t.Context(), "sh", "-c", function+`older "$1" "$2"`, "sh", a, b) //nolint:gosec // G204: the test's own.
			if got := cmd.Run() == nil; got != (i < j) {
				t.Errorf("%s comes before %s: %v", a, b, got)
			}
		}
	}
}

// A download of update.sh that breaks off, at any point, runs nothing.
func TestBrokenUpdateDownload(t *testing.T) {
	handMade(t)
	brokenDownload(t, dist+"/update.sh")
	runs(t, earlier)
	if calls := read(t, fake+"/calls"); calls != "" {
		t.Errorf("docker ran: %s", calls)
	}
}
