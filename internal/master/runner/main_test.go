//go:build unix

package runner

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// childEnv makes the test binary a child process of the fake
// ansible-playbook, which sleeps for the variable's duration.
const childEnv = "RUNNER_TEST_CHILD"

// TestMain makes the test binary one of the programs that the runner runs,
// when it runs as one:
//
//   - the kill helper, as the master's binary is, when its arguments are
//     "internal kill-uid --workspace DIR";
//   - a child process of the fake ansible-playbook, when RUNNER_TEST_CHILD
//     is set;
//   - the fake ansible-playbook, when ANSIBLE_CONFIG is set, as it is in a
//     run's environment.
//
// Otherwise, it runs the tests.
func TestMain(m *testing.M) {
	switch {
	case len(os.Args) == 5 && os.Args[1] == "internal" && os.Args[2] == "kill-uid" && os.Args[3] == "--workspace":
		if err := KillUID(os.Args[4], os.LookupEnv); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	case os.Getenv(childEnv) != "":
		d, err := time.ParseDuration(os.Getenv(childEnv))
		if err != nil {
			os.Exit(2)
		}
		time.Sleep(d)
		os.Exit(0)
	case os.Getenv("ANSIBLE_CONFIG") != "":
		os.Exit(fakeAnsible(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// fakeAnsible is the fake ansible-playbook. It runs the playbook, its last
// argument, as a script of one command a line, and returns its exit code:
//
//	print TEXT       print TEXT
//	stderr TEXT      print TEXT to stderr
//	args             print the arguments
//	env              print the environment, sorted
//	pwd              print the working directory
//	ls               print the working directory's tree, with each mode
//	cat FILE         print a file
//	flood N          print N bytes
//	lock DIR         create DIR with a file in it, and take DIR's permissions
//	chmod MODE PATH  change a file's mode, such as 0500
//	ignore-term      ignore SIGTERM
//	exit-on-term N   exit with N on SIGTERM
//	sleep DURATION   sleep
//	spawn-child      start a child process in the process group, which holds
//	                 the output until it's killed, and print "child PID"
//	spawn-escaped D  start a child process in a session of its own, which
//	                 holds the output for D, and print "escaped PID"
//	exit N           exit with N
func fakeAnsible(args []string) int {
	if len(args) == 0 {
		return fakeFail(fmt.Errorf("no playbook"))
	}
	script, err := os.ReadFile(args[len(args)-1]) //nolint:gosec // G703: the playbook that the runner names.
	if err != nil {
		return fakeFail(err)
	}
	for line := range strings.Lines(string(script)) {
		cmd, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
		var err error
		switch cmd {
		case "":
		case "print":
			fmt.Println(arg)
		case "stderr":
			_, _ = fmt.Fprintln(os.Stderr, arg)
		case "args":
			fmt.Println("args:", strings.Join(args, " "))
		case "env":
			env := os.Environ()
			slices.Sort(env)
			fmt.Println(strings.Join(env, "\n"))
		case "pwd":
			var wd string
			if wd, err = os.Getwd(); err == nil {
				fmt.Println(wd)
			}
		case "ls":
			err = filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				fi, err := d.Info()
				if err == nil {
					fmt.Println(path, fi.Mode())
				}
				return err
			})
		case "cat":
			var b []byte
			if b, err = os.ReadFile(arg); err == nil { //nolint:gosec // G304: a file that the test's playbook names.
				_, err = os.Stdout.Write(b)
			}
		case "flood":
			var n int
			if n, err = strconv.Atoi(arg); err == nil {
				_, err = os.Stdout.Write([]byte(strings.Repeat("x", n)))
			}
		case "lock":
			err = lockDir(arg)
		case "chmod":
			mode, path, _ := strings.Cut(arg, " ")
			var m uint64
			if m, err = strconv.ParseUint(mode, 8, 32); err == nil {
				err = os.Chmod(path, fs.FileMode(m))
			}
		case "ignore-term":
			signal.Ignore(syscall.SIGTERM)
		case "exit-on-term":
			var code int
			if code, err = strconv.Atoi(arg); err == nil {
				c := make(chan os.Signal, 1)
				signal.Notify(c, syscall.SIGTERM)
				go func() {
					<-c
					os.Exit(code)
				}()
			}
		case "sleep":
			var d time.Duration
			if d, err = time.ParseDuration(arg); err == nil {
				time.Sleep(d)
			}
		case "spawn-child":
			err = spawn("child", "1h", nil)
		case "spawn-escaped":
			err = spawn("escaped", arg, &syscall.SysProcAttr{Setsid: true})
		case "exit":
			code, err := strconv.Atoi(arg)
			if err != nil {
				return fakeFail(err)
			}
			return code
		default:
			err = fmt.Errorf("unknown command %q", cmd)
		}
		if err != nil {
			return fakeFail(err)
		}
	}
	return 0
}

// fakeFail reports the fake ansible-playbook's error, and returns its exit
// code.
func fakeFail(err error) int {
	_, _ = fmt.Fprintln(os.Stderr, "fake ansible-playbook:", err)
	return 99
}

// lockDir creates dir with a file in it, and then takes dir's permissions
// away, so that no plain removal of it works.
func lockDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
		return err
	}
	return os.Chmod(dir, 0)
}

// spawn starts the test binary as a child process, with attr, that holds
// the output and sleeps for d, and prints "name PID".
func spawn(name, d string, attr *syscall.SysProcAttr) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	// No context: the child outlives the fake ansible-playbook, as a run's
	// escaped processes do.
	cmd := exec.Command(self) //nolint:gosec,noctx // G204: the test binary.
	cmd.Env = append(os.Environ(), childEnv+"="+d)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = attr
	if err := cmd.Start(); err != nil {
		return err
	}
	fmt.Println(name, cmd.Process.Pid)
	return nil
}
