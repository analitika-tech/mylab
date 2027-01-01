//go:build linux

package installer

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

const (
	// dist has the installer as build/installer.sh makes it, for version and
	// with the archive at archiveURL, where the tests serve it.
	dist    = "/installer"
	address = "127.0.0.1:18080"

	dir      = "/opt/mylab"
	prepared = "/opt/mylab.installing"
	marker   = dir + "/.install-unfinished"
	fake     = "/fake"

	password = ` p4ss "$HOME" \n 'x' #1 ` //nolint:gosec // G101: the tests' own.
	token    = "mlb_abcdefghijklmnopqrstuvwxyz234567"
)

// What build/installer.sh made the script for, and its last question.
var (
	version = os.Getenv("MYLAB_TEST_INSTALLER")
	confirm = "Install mylab " + version + " in " + dir + " for "
	// engine is whether docker is Docker Engine, as smoke.sh has it.
	engine = os.Getenv("MYLAB_TEST_INSTALLER_REAL") != ""
)

// The users of the image (Dockerfile): root, one whom sudo asks nothing, one
// whom it asks for a password, and one who may not use it.
var (
	root   = user{"root", 0}
	admin  = user{"admin", 1001}
	asked  = user{"asked", 1002}
	nobody = user{"plain", 1003}
)

type user struct {
	name string
	id   uint32
}

func TestMain(m *testing.M) {
	if version == "" {
		fmt.Println("skipped: make installer-check runs these tests, in containers")
		return
	}
	var config net.ListenConfig
	listener, err := config.Listen(context.Background(), "tcp", address)
	if err != nil {
		panic(err)
	}
	go func() { _ = http.Serve(listener, http.FileServer(http.Dir(dist))) }() //nolint:gosec // G114: the test's own.
	os.Exit(m.Run())
}

// reset puts the server back to a new one, with the files of /fake, by name.
func reset(t *testing.T, answers ...string) {
	t.Helper()
	if engine {
		t.Fatal("this test needs the stand-in for docker")
	}
	for _, path := range []string{dir, prepared, fake} {
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(fake, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fake, 0o777); err != nil { //nolint:gosec // G302: each user's docker writes there.
		t.Fatal(err)
	}
	for _, answer := range answers {
		name, text, _ := strings.Cut(answer, "=")
		write(t, filepath.Join(fake, name), text+"\n")
	}
	write(t, filepath.Join(fake, "calls"), "")
	if err := os.Chmod(filepath.Join(fake, "calls"), 0o666); err != nil { //nolint:gosec // G302: as above.
		t.Fatal(err)
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil { //nolint:gosec // G306: no secret.
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // G304: the test's own.
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// A run is a shell command on a terminal of its own, as a login has it.
type run struct {
	t        *testing.T
	cmd      *exec.Cmd
	terminal *os.File
	done     chan error

	mu   sync.Mutex
	out  bytes.Buffer
	seen int
}

// install is how the README runs the installer.
const install = "curl -fsSL http://" + address + "/install.sh | sh"

func start(t *testing.T, as user, command string, env ...string) *run {
	t.Helper()
	terminal, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	var number uint32
	var unlock int32
	ioctl(t, terminal, syscall.TIOCGPTN, unsafe.Pointer(&number))   //nolint:gosec // G103: how ioctl takes it.
	ioctl(t, terminal, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)) //nolint:gosec // G103: how ioctl takes it.
	name := fmt.Sprintf("/dev/pts/%d", number)
	if err := os.Chown(name, int(as.id), -1); err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(name, os.O_RDWR|syscall.O_NOCTTY, 0) //nolint:gosec // G304: the terminal's name.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = slave.Close() }()

	r := &run{t: t, terminal: terminal, done: make(chan error, 1)}
	r.cmd = exec.CommandContext(t.Context(), "sh", "-c", command) //nolint:gosec // G204: the test's own.
	r.cmd.Stdin, r.cmd.Stdout, r.cmd.Stderr = slave, slave, slave
	r.cmd.Dir = "/"
	r.cmd.Env = append([]string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/tmp", "TERM=xterm", "USER=" + as.name,
	}, env...)
	r.cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid: true, Setctty: true, Ctty: 0,
		Credential: &syscall.Credential{Uid: as.id, Gid: as.id},
	}
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	read := make(chan struct{})
	go func() {
		defer close(read)
		buffer := make([]byte, 4096)
		for {
			n, err := terminal.Read(buffer)
			r.mu.Lock()
			r.out.Write(bytes.ReplaceAll(buffer[:n], []byte("\r"), nil))
			r.mu.Unlock()
			// Once nobody has the terminal open, reading it is an EIO.
			if err != nil {
				return
			}
		}
	}()
	go func() {
		err := r.cmd.Wait()
		<-read
		r.done <- err
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-r.cmd.Process.Pid, syscall.SIGKILL)
		_ = terminal.Close()
	})
	return r
}

func ioctl(t *testing.T, f *os.File, request uintptr, argument unsafe.Pointer) {
	t.Helper()
	// Not through f.Fd, after which closing the terminal would wait for the
	// read that waits for its output.
	conn, err := f.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var errno syscall.Errno
	if err := conn.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, request, uintptr(argument))
	}); err != nil {
		t.Fatal(err)
	}
	if errno != 0 {
		t.Fatal(errno)
	}
}

// patience is how long a step may take: a real install pulls images.
func patience() time.Duration {
	if engine {
		return 5 * time.Minute
	}
	return 30 * time.Second
}

func (r *run) output() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out.String()
}

// expect waits for the text, after what the last expect found.
func (r *run) expect(text string) {
	r.t.Helper()
	deadline := time.Now().Add(patience())
	for {
		out := r.output()
		if i := strings.Index(out[r.seen:], text); i >= 0 {
			r.seen += i + len(text)
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("no %q in what follows:\n%s\n--- before it:\n%s", text, out[r.seen:], out[:r.seen])
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// answer waits for a question, then types the answer, and Enter.
func (r *run) answer(question, answer string) {
	r.t.Helper()
	r.expect(question)
	if !strings.HasSuffix(question, ": ") {
		r.expect(": ")
	}
	r.press(answer + "\n")
}

func (r *run) press(keys string) {
	r.t.Helper()
	if _, err := r.terminal.WriteString(keys); err != nil {
		r.t.Fatal(err)
	}
}

// exits waits for the end, and checks the status.
func (r *run) exits(want int) string {
	r.t.Helper()
	select {
	case err := <-r.done:
		got := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			got = exit.ExitCode()
		} else if err != nil {
			r.t.Fatal(err)
		}
		if got != want {
			r.t.Fatalf("exit status %d, want %d:\n%s", got, want, r.output())
		}
	case <-time.After(patience()):
		r.t.Fatalf("still running:\n%s", r.output())
	}
	return r.output()
}

// echoes checks that the terminal shows what's typed, as a shell needs it.
func (r *run) echoes() {
	r.t.Helper()
	var settings syscall.Termios
	ioctl(r.t, r.terminal, syscall.TCGETS, unsafe.Pointer(&settings)) //nolint:gosec // G103: how ioctl takes it.
	if settings.Lflag&syscall.ECHO == 0 {
		r.t.Error("the terminal doesn't show what's typed any more")
	}
}

func has(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
}

func hasNot(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if strings.Contains(text, want) {
			t.Errorf("%q in:\n%s", want, text)
		}
	}
}

// untouched checks that a run changed nothing, and started nothing.
func untouched(t *testing.T) {
	t.Helper()
	for _, path := range []string{dir, prepared, fake + "/up"} {
		if exists(path) {
			t.Errorf("%s exists", path)
		}
	}
	hasNot(t, read(t, fake+"/calls"), "compose pull", "compose up")
}

// installed checks the finished deployment: each file, its mode and owner.
func installed(t *testing.T, as user, email bool) (key string) {
	t.Helper()
	if exists(marker) || exists(prepared) {
		t.Error("the run left its own files")
	}
	want := map[string]string{
		".":                         fmt.Sprintf("drwxr-xr-x %d", as.id),
		".env":                      fmt.Sprintf("-rw-r--r-- %d", as.id),
		".env.example":              fmt.Sprintf("-rw-r--r-- %d", as.id),
		"Caddyfile":                 fmt.Sprintf("-rw-r--r-- %d", as.id),
		"compose.yaml":              fmt.Sprintf("-rw-r--r-- %d", as.id),
		"compose.previous-kek.yaml": fmt.Sprintf("-rw-r--r-- %d", as.id),
		"smtp_password":             fmt.Sprintf("-rw-r--r-- %d", as.id),
		"secrets":                   fmt.Sprintf("drwx------ %d", as.id),
		"secrets/mylab_kek":         "-rw------- 10001",
	}
	if email {
		want["secrets/smtp_password"] = "-rw------- 10001"
	}
	got := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		got[name] = fmt.Sprintf("%s %d", info.Mode(), info.Sys().(*syscall.Stat_t).Uid)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the files are\n%v, want\n%v", got, want)
	}
	key = read(t, dir+"/secrets/mylab_kek")
	if !regexp.MustCompile(`^[A-Za-z0-9+/]{43}=\n$`).MatchString(key) {
		t.Error("the encryption key isn't 32 bytes in base64")
	}
	return key
}

// settings are the lines of .env that set something.
func settings(t *testing.T) string {
	t.Helper()
	var lines []string
	for _, line := range strings.Split(read(t, dir+"/.env"), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// withoutEmail answers the questions of an install without email.
func (r *run) withoutEmail(domain string) {
	r.t.Helper()
	r.answer("The domain for mylab", domain)
	r.answer("Set up email now? [y/N]", "")
}

func TestInstallWithoutEmail(t *testing.T) {
	for _, as := range []user{root, admin} {
		t.Run(as.name, func(t *testing.T) {
			reset(t)
			// What the user has exported mustn't get into the deployment.
			r := start(t, as, install, "MYLAB_VERSION=0.0.1", "COMPOSE_FILE=other.yaml", "MYLAB_SMTP_HOST=other.test")
			r.withoutEmail("https://MyLab.test/")
			r.expect("the SMTP credentials are missing")
			r.answer(confirm+"mylab.test, without email? [y/N]", "y")
			out := r.exits(0)
			key := installed(t, as, false)
			hasNot(t, out, strings.TrimSpace(key))
			has(t, out, "mylab "+version+" runs, in "+dir, "https://mylab.test doesn't work yet",
				"open https://mylab.test/setup", "Setup token: "+token, "cat "+dir+"/secrets/mylab_kek",
				"Inviting users", "Sign-in links", "Alerts by email", "Emails about your account")
			if got, want := settings(t), "MYLAB_VERSION="+version+"\nMYLAB_DOMAIN=mylab.test\nMYLAB_SUBNET=172.30.0.0/24"; got != want {
				t.Errorf(".env sets\n%s\nwant\n%s", got, want)
			}
			if up := strings.TrimSpace(read(t, fake+"/up")); up != dir {
				t.Errorf("started in %s", up)
			}
		})
	}
}

func TestInstallWithEmail(t *testing.T) {
	reset(t)
	found := watchProcesses(t, strings.TrimSpace(password))
	// A variable of the script's names, exported, would pass the password on.
	r := start(t, admin, install, "smtp_password=x", "answer=x")
	for _, wrong := range []string{"", "localhost", "10.0.0.1", "mylab.test:8443", "mylab.test/x", "my_lab.test", "-a.test", "a b.test"} {
		r.answer("The domain for mylab", wrong)
		r.expect("Please give a domain name alone")
	}
	r.answer("The domain for mylab", "mylab.test")
	r.answer("Set up email now?", "maybe")
	r.expect("Please answer y or n.")
	r.answer("Set up email now?", "yes")
	r.answer("Mail server", "smtp.test:587")
	r.answer("Mail server", "smtp.test")
	r.answer("Port [587]", "70000")
	r.answer("Port [587]", "465")
	r.answer("Encryption, starttls or tls [tls]", "ssl")
	r.answer("Encryption, starttls or tls [tls]", "")
	r.answer("Username", "it's")
	r.answer("Username", `o$ps #1@mail.test`)
	r.answer("Password (not shown)", "")
	r.answer("Password (not shown)", password)
	r.answer("Sender's address [mylab@mylab.test]", "no address")
	r.answer("Sender's address [mylab@mylab.test]", "noreply@mail.test")
	r.answer(confirm+"mylab.test, with email from noreply@mail.test? [y/N]", "y")
	out := r.exits(0)
	r.echoes()
	key := installed(t, admin, true)
	hasNot(t, out, strings.TrimSpace(key), "p4ss", "SMTP credentials are missing")
	if got := read(t, dir+"/secrets/smtp_password"); got != password+"\n" {
		t.Errorf("the password's file has %q", got)
	}
	has(t, settings(t), "MYLAB_SMTP_HOST=smtp.test", "MYLAB_SMTP_PORT=465", "MYLAB_SMTP_TLS=tls",
		`MYLAB_SMTP_USERNAME='o$ps #1@mail.test'`, "MYLAB_MAIL_FROM='myLab <noreply@mail.test>'")
	if where := found(); where != "" {
		t.Errorf("the password was in %s", where)
	}
}

// The trace of sh -x ends before the password.
func TestTraceWithoutPassword(t *testing.T) {
	reset(t)
	r := start(t, root, "sh -x "+dist+"/install.sh")
	r.answer("The domain for mylab", "mylab.test")
	r.answer("Set up email now? [y/N]: ", "y")
	r.answer("Mail server, such as smtp.example.com (empty: no email): ", "smtp.test")
	r.answer("Port [587]: ", "")
	r.answer("Encryption, starttls or tls [starttls]: ", "")
	r.answer("Username: ", "ops@mail.test")
	r.answer("Password (not shown)", password)
	r.answer("Sender's address [ops@mail.test]", "")
	r.answer(confirm, "y")
	hasNot(t, r.exits(0), "p4ss")
}

// watchProcesses looks for the secret in the arguments and the environment of
// every process but the test's own, until the returned function is called.
func watchProcesses(t *testing.T, secret string) func() string {
	t.Helper()
	stop, result := make(chan struct{}), make(chan string, 1)
	go func() {
		found := ""
		for {
			select {
			case <-stop:
				result <- found
				return
			default:
			}
			files, _ := filepath.Glob("/proc/[0-9]*/cmdline")
			environments, _ := filepath.Glob("/proc/[0-9]*/environ")
			for _, file := range append(files, environments...) {
				if b, err := os.ReadFile(file); err == nil && bytes.Contains(b, []byte(secret)) { //nolint:gosec // G304: of /proc.
					found = file + ": " + string(b)
				}
			}
		}
	}()
	return func() string {
		close(stop)
		return <-result
	}
}

func TestChecks(t *testing.T) {
	const nothing = "nothing was changed. Fix this first"
	tests := map[string]struct {
		answers []string
		as      user
		without []string
		listen  string
		env     []string
		want    []string
	}{
		"docker stopped":     {answers: []string{"stopped"}, want: []string{"Docker isn't running, or you may not use it.", "systemctl enable --now docker"}},
		"no docker":          {without: []string{"docker"}, want: []string{"Docker isn't installed.", "https://docs.docker.com/engine/install/"}},
		"podman":             {answers: []string{"--version=podman version 5.4.0"}, want: []string{"The command docker is Podman's."}},
		"another machine":    {answers: []string{"context=tcp://192.0.2.1:2376", "stopped"}, want: []string{"uses another machine's Docker."}},
		"snap":               {answers: []string{"info=Ubuntu Core 24 /var/snap/docker/common/var-lib-docker []"}, want: []string{"Docker is installed as a snap"}},
		"rootless":           {answers: []string{"info=Debian /home/u/.local/share/docker [name=seccomp name=rootless]"}, want: []string{"Docker runs rootless"}},
		"Docker Desktop":     {answers: []string{"info=Docker Desktop /var/lib/docker []"}, want: []string{"This is Docker Desktop"}},
		"no compose":         {answers: []string{"compose="}, want: []string{"Docker Compose, version 2 or later, isn't installed."}},
		"compose 1":          {answers: []string{"compose=1.29.2"}, want: []string{"Docker Compose, version 2 or later, isn't installed."}},
		"80 by a listener":   {listen: "tcp:127.0.0.1:80", want: []string{"Port 80/tcp is taken.", "ss -lntup"}},
		"443 on IPv6":        {listen: "tcp:[::]:443", want: []string{"Port 443/tcp is taken."}},
		"443/udp":            {listen: "udp:0.0.0.0:443", want: []string{"Port 443/udp is taken."}},
		"80 by a container":  {answers: []string{"port-80=proxy"}, want: []string{"Port 80/tcp is taken, by the container proxy."}},
		"a database":         {answers: []string{"volumes=mylab_mylab-data"}, want: []string{"mylab's database is here already", "with its encryption key"}},
		"another mylab":      {answers: []string{"containers=abc"}, want: []string{"a Compose project named mylab are here already"}},
		"may not use sudo":   {as: nobody, want: []string{"You may not use sudo.", "as root"}},
		"no sudo":            {as: admin, without: []string{"sudo"}, want: []string{"You aren't root, and sudo isn't installed."}},
		"everything at once": {without: []string{"curl", "openssl", "docker"}, listen: "tcp:0.0.0.0:80", want: []string{"Missing: curl openssl.", " install -y curl openssl", "Docker isn't installed.", "Port 80/tcp is taken."}},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			reset(t, test.answers...)
			if test.listen != "" {
				network, at, _ := strings.Cut(test.listen, ":")
				listen(t, network, at)
			}
			hide(t, test.without...)
			as := test.as
			if as.name == "" {
				as = root
			}
			// Not through curl, which may be what's missing.
			r := start(t, as, "sh <"+dist+"/install.sh", test.env...)
			if as == nobody {
				r.answer("password for plain", "plain")
			}
			out := r.exits(1)
			has(t, out, append(test.want, nothing)...)
			hasNot(t, out, "The domain for mylab")
			untouched(t)
		})
	}
}

func listen(t *testing.T, network, at string) {
	t.Helper()
	var config net.ListenConfig
	if network == "udp" {
		conn, err := config.ListenPacket(t.Context(), network, at)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return
	}
	listener, err := config.Listen(t.Context(), network, at)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
}

// hide takes commands off the PATH until the test ends.
func hide(t *testing.T, commands ...string) {
	t.Helper()
	for _, command := range commands {
		for {
			path, err := exec.LookPath(command)
			if err != nil {
				break
			}
			if err := os.Rename(path, path+".hidden"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if exists(path + ".hidden") {
					_ = os.Rename(path+".hidden", path)
				}
			})
		}
	}
}

// A user who can't reach Docker, and whom sudo asks for a password.
func TestSudoForDocker(t *testing.T) {
	reset(t, "root-only")
	r := start(t, asked, install)
	r.expect("sudo may ask for your password")
	r.answer("password for asked", "asked")
	r.withoutEmail("mylab.test")
	r.answer(confirm, "y")
	has(t, r.exits(0), "sudo docker compose logs caddy", "sudo cat "+dir)
	installed(t, asked, false)
}

func TestWithoutTerminal(t *testing.T) {
	reset(t)
	cmd := exec.CommandContext(t.Context(), "sh", "-c", install)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Error("the run succeeded")
	}
	has(t, string(out), "There's no terminal to ask you through.", "ssh -t")
	untouched(t)
}

func TestDNS(t *testing.T) {
	own := ownAddress(t)
	hosts := read(t, "/etc/hosts")
	t.Cleanup(func() { write(t, "/etc/hosts", hosts) })
	tests := map[string]struct{ at, want, question string }{
		"no record":        {"", "mylab.test has no DNS record yet.", "[y/N]"},
		"loopback":         {"127.0.1.1", "so its DNS can't be checked.", "[Y/n]"},
		"the server's own": {own, "mylab.test points at this server.", "[Y/n]"},
		// The container has a private address alone.
		"elsewhere": {"192.0.2.10", "points at 192.0.2.10. This server only knows its private address", "[Y/n]"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			reset(t)
			write(t, "/etc/hosts", hosts)
			if test.at != "" {
				write(t, "/etc/hosts", hosts+test.at+" mylab.test\n")
			}
			r := start(t, root, install)
			r.answer("The domain for mylab", "mylab.test")
			r.expect(test.want)
			r.answer("Set up email now?", "")
			r.answer(test.question, "n")
			has(t, r.exits(0), "Nothing was installed.")
			untouched(t)
		})
	}
	// With a public address of its own, another one is wrong.
	t.Run("a public server", func(t *testing.T) {
		for _, address := range []string{"198.51.100.7/32", "2001:db8:0:1::7/128"} {
			if out, err := exec.CommandContext(t.Context(), "ip", "address", "add", address, "dev", "lo").CombinedOutput(); err != nil { //nolint:gosec // G204: the test's own.
				t.Fatalf("%v: %s", err, out)
			}
		}
		for at, want := range map[string]string{
			"192.0.2.10":      "points at 192.0.2.10, and this server is 198.51.100.7",
			"198.51.100.7":    "mylab.test points at this server.",
			"2001:db8:0:1::7": "mylab.test points at this server.",
			"2001:db8::8":     "points at 2001:db8::8, and this server is",
		} {
			reset(t)
			write(t, "/etc/hosts", hosts+at+" mylab.test\n")
			r := start(t, root, install)
			r.answer("The domain for mylab", "mylab.test")
			r.expect(want)
			r.answer("Set up email now?", "")
			question := "[Y/n]"
			if strings.Contains(want, "and this") {
				question = "[y/N]"
			}
			// Enter takes the default: a wrong DNS record stops it.
			if question == "[y/N]" {
				r.answer(question, "")
			} else {
				r.answer(question, "n")
			}
			r.exits(0)
			untouched(t)
		}
	})
}

func ownAddress(t *testing.T) string {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		if network, ok := address.(*net.IPNet); ok && !network.IP.IsLoopback() && network.IP.To4() != nil {
			return network.IP.String()
		}
	}
	t.Fatal("the container has no address")
	return ""
}

// A second run changes nothing, whoever runs it.
func TestInstalledAlready(t *testing.T) {
	reset(t)
	r := start(t, admin, install)
	r.withoutEmail("mylab.test")
	r.answer(confirm, "y")
	r.exits(0)
	before := snapshot(t)
	for _, as := range []user{admin, root, nobody} {
		write(t, fake+"/calls", "")
		has(t, start(t, as, install).exits(0), "mylab "+version+" is installed in "+dir+" already, so nothing was changed.", "/releases/latest/download/update.sh | sh")
		if calls := read(t, fake+"/calls"); calls != "" {
			t.Errorf("docker ran: %s", calls)
		}
	}
	if after := snapshot(t); after != before {
		t.Errorf("the install changed:\n%s\nwas\n%s", after, before)
	}
}

// snapshot is every file of /opt/mylab, with its mode, owner, time and text.
func snapshot(t *testing.T) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "sh", "-c", "cd "+dir+" && find . | sort | xargs ls -lnd --time-style=full-iso && find . -type f | sort | xargs sha256sum").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return string(out)
}

func TestPartialInstall(t *testing.T) {
	reset(t)
	if err := os.MkdirAll(dir+"/secrets", 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, dir+"/.env", "MYLAB_DOMAIN=kept.test\n")
	before := snapshot(t)
	has(t, start(t, root, install).exits(1), "isn't a complete install either, so nothing was changed", "Missing: compose.yaml Caddyfile secrets/mylab_kek")
	if after := snapshot(t); after != before {
		t.Errorf("it changed:\n%s", after)
	}
}

// An empty /opt/mylab is none.
func TestEmptyDirectory(t *testing.T) {
	reset(t)
	if err := os.Mkdir(dir, 0o755); err != nil { //nolint:gosec // G301: as an admin makes it.
		t.Fatal(err)
	}
	r := start(t, admin, install)
	r.withoutEmail("mylab.test")
	r.answer(confirm, "y")
	r.exits(0)
	installed(t, admin, false)
}

// Once the domain answers over HTTPS with a certificate that the server
// trusts, the run says so, and an unhealthy answer doesn't count.
func TestHTTPSWorks(t *testing.T) {
	reset(t)
	hosts := read(t, "/etc/hosts")
	t.Cleanup(func() { write(t, "/etc/hosts", hosts) })
	write(t, "/etc/hosts", hosts+ownAddress(t)+" mylab.test\n")

	var asked atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" || asked.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate(t, "/tmp/ca.crt")}, MinVersion: tls.VersionTLS12}

	r := start(t, root, install, "CURL_CA_BUNDLE=/tmp/ca.crt")
	r.answer("The domain for mylab", "mylab.test")
	r.expect("mylab.test points at this server.")
	r.answer("Set up email now?", "")
	r.answer(confirm+"mylab.test, without email? [Y/n]", "")
	// The port must be free until mylab starts.
	waitFor(t, func() bool { return exists(fake + "/up") })
	var config net.ListenConfig
	listener, err := config.Listen(t.Context(), "tcp", ":443")
	if err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.StartTLS()
	t.Cleanup(server.Close)
	out := r.exits(0)
	has(t, out, "https://mylab.test works.")
	hasNot(t, out, "doesn't work yet")
}

// certificate makes one for mylab.test, signed by itself, and writes it to
// the file.
func certificate(t *testing.T, file string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mylab.test"}, DNSNames: []string{"mylab.test"}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	write(t, file, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// A start that fails keeps the key and the settings, and a second run goes on
// with them.
func TestGoesOnAfterFailedStart(t *testing.T) {
	for _, failure := range []string{"up-fails", "state=running unhealthy 0", "state=restarting  3", "state=exited  0"} {
		t.Run(failure, func(t *testing.T) {
			reset(t, failure)
			r := start(t, admin, install)
			r.withoutEmail("mylab.test")
			r.answer(confirm, "y")
			out := r.exits(1)
			has(t, out, "mylab didn't start: ", "the master says why", "run this command again")
			hasNot(t, out, "mlb_abc")
			if !exists(marker) {
				t.Fatal("no marker")
			}
			key := read(t, dir+"/secrets/mylab_kek")

			name, _, _ := strings.Cut(failure, "=")
			if err := os.Remove(filepath.Join(fake, name)); err != nil {
				t.Fatal(err)
			}
			write(t, dir+"/.env", read(t, dir+"/.env")+"EDITED=yes\n")
			out = start(t, admin, install).exits(0)
			has(t, out, "An earlier run didn't finish.", "https://mylab.test/setup", token)
			hasNot(t, out, "The domain for mylab")
			if installed(t, admin, false) != key {
				t.Error("the encryption key changed")
			}
			has(t, settings(t), "EDITED=yes")
		})
	}
}

func TestCtrlC(t *testing.T) {
	// The login shell outlives the run, as an interactive one does.
	const interactive = "trap : INT; " + install
	// At a question, where nothing has changed yet.
	t.Run("question", func(t *testing.T) {
		reset(t)
		r := start(t, admin, interactive)
		r.expect("The domain for mylab")
		r.expect(": ")
		r.press("\x03")
		r.exits(130)
		untouched(t)
	})
	// At the password, where the terminal shows nothing.
	t.Run("password", func(t *testing.T) {
		reset(t)
		r := start(t, admin, interactive)
		r.answer("The domain for mylab", "mylab.test")
		r.answer("Set up email now?", "y")
		r.answer("Mail server", "smtp.test")
		r.answer("Port", "")
		r.answer("Encryption", "")
		r.answer("Username", "ops@mail.test")
		r.expect("(not shown): ")
		r.press("\x03")
		r.exits(130)
		r.echoes()
		untouched(t)
	})
	// While it pulls, with the secrets written.
	t.Run("pull", func(t *testing.T) {
		reset(t, "pull-waits")
		r := start(t, admin, interactive)
		r.withoutEmail("mylab.test")
		r.answer(confirm, "y")
		waitFor(t, func() bool { return strings.Contains(read(t, fake+"/calls"), "compose pull") })
		r.press("\x03")
		has(t, r.exits(130), "Nothing was installed.")
		if exists(dir) || exists(prepared) {
			t.Error("it left something")
		}
	})
	// While it starts, with everything in place.
	t.Run("start", func(t *testing.T) {
		reset(t, "start-waits")
		r := start(t, admin, interactive)
		r.withoutEmail("mylab.test")
		r.answer(confirm, "y")
		waitFor(t, func() bool { return strings.Contains(read(t, fake+"/calls"), " inspect --format {{.State.Status}}") })
		r.press("\x03")
		has(t, r.exits(130), "Run this command again to go on.")
		if !exists(marker) {
			t.Error("no marker")
		}
	})
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(patience()); !condition(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it didn't happen in time")
		}
	}
}

// An error before /opt/mylab is there leaves nothing.
func TestFailsWhilePreparing(t *testing.T) {
	archive := dist + "/mylab-deploy.tar.gz"
	good := read(t, archive)
	t.Cleanup(func() { write(t, archive, good) })
	for name, test := range map[string]struct {
		answers []string
		archive string
		want    string
	}{
		"pull":     {answers: []string{"pull-fails"}, archive: good, want: "Couldn't pull the images."},
		"checksum": {archive: good + "x", want: "its checksum is wrong"},
	} {
		t.Run(name, func(t *testing.T) {
			reset(t, test.answers...)
			write(t, archive, test.archive)
			r := start(t, admin, install)
			r.withoutEmail("mylab.test")
			r.answer(confirm, "y")
			has(t, r.exits(1), test.want, "Nothing was installed.")
			if exists(dir) || exists(prepared) {
				t.Error("it left something")
			}
		})
	}
}

// What a power cut leaves is removed, and a run that's going on isn't
// disturbed.
func TestPreparedDirectory(t *testing.T) {
	for name, test := range map[string]struct {
		pid  string
		want int
	}{
		"left over": {"4194000", 0}, "without a pid": {"", 0}, "running": {"1", 1},
	} {
		t.Run(name, func(t *testing.T) {
			reset(t)
			if err := os.MkdirAll(prepared+"/secrets", 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(prepared, 0o755); err != nil { //nolint:gosec // G302: as the script's.
				t.Fatal(err)
			}
			write(t, prepared+"/secrets/mylab_kek", "old")
			if test.pid != "" {
				write(t, prepared+"/pid", test.pid+"\n")
			}
			r := start(t, admin, install)
			r.withoutEmail("mylab.test")
			r.answer(confirm, "y")
			out := r.exits(test.want)
			if test.want == 0 {
				installed(t, admin, false)
				return
			}
			has(t, out, "Another install is running, as process 1.")
			if !exists(prepared+"/secrets/mylab_kek") || exists(dir) {
				t.Error("it disturbed the other run")
			}
		})
	}
}

// A download that breaks off, at any point, runs nothing.
func TestBrokenDownload(t *testing.T) {
	reset(t)
	brokenDownload(t, dist+"/install.sh")
	untouched(t)
	if calls := read(t, fake+"/calls"); calls != "" {
		t.Errorf("docker ran: %s", calls)
	}
}

// brokenDownload runs the start of a script, cut at every line and more.
func brokenDownload(t *testing.T, file string) {
	t.Helper()
	script := read(t, file)
	last := strings.LastIndex(script, "main \"$@\"")
	if last < 0 || script[last:] != "main \"$@\"\n" {
		t.Fatal("the script doesn't end with its start")
	}
	var cuts []int
	for cut := 0; cut < last; cut += 97 {
		cuts = append(cuts, cut)
	}
	for i := 0; i < last; i++ {
		if script[i] == '\n' {
			cuts = append(cuts, i+1)
		}
	}
	// "main" alone has all before it, so it may start.
	for cut := last; cut < last+len("main"); cut++ {
		cuts = append(cuts, cut)
	}
	for _, cut := range cuts {
		cmd := exec.CommandContext(t.Context(), "sh")
		cmd.Stdin = strings.NewReader(script[:cut])
		out, _ := cmd.CombinedOutput()
		if strings.Contains(string(out), "Checking this server") {
			t.Fatalf("the first %d bytes ran: %s", cut, out)
		}
	}
}
