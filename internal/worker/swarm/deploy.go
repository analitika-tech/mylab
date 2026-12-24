package swarm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moby/moby/client"

	"github.com/analitika-tech/myLab/internal/platform/redact"
	"github.com/analitika-tech/myLab/internal/worker/driver"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// The deploys' limits.
const (
	// MaxComposeBytes bounds a deploy's Compose file (DEP-01).
	MaxComposeBytes = 256 << 10
	// minCLIMajor is the oldest docker CLI that deploys: 26.0 has
	// --detach=false.
	minCLIMajor = 26
	// cleanPath is the PATH of the deploys' environment.
	cleanPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
)

var (
	// stackName is a stack's name (DEP-01).
	stackName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,22}[a-z0-9])?$`)
	// variableName is a project variable's name (DESIGN §10).
	variableName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)
)

// reservedVariable reports whether a variable's name is reserved (DESIGN
// §10).
func reservedVariable(name string) bool {
	switch name {
	case "PATH", "HOME", "USER", "SHELL":
		return true
	}
	return strings.HasPrefix(name, "MYLAB_") || strings.HasPrefix(name, "DOCKER_")
}

// deployCommand is swarm.deploy_stack, registered with its typed handler.
func (d *Driver) deployCommand() driver.Command {
	return driver.Command{Name: protocol.CmdSwarmDeployStack, Register: func(m *mux.Mux) {
		mux.HandleStream(m, protocol.DeployStack, d.deploy)
	}}
}

// checkDeploy returns bad_request unless the request is one to run.
func checkDeploy(req protocol.DeployStackRequest) error {
	var problems []string
	if !stackName.MatchString(req.Stack) {
		problems = append(problems, fmt.Sprintf("the stack name %q isn't 1 to 24 lower-case letters, digits and hyphens", req.Stack))
	}
	if len(req.Compose) > MaxComposeBytes {
		problems = append(problems, fmt.Sprintf("the Compose file is longer than %d bytes", MaxComposeBytes))
	}
	for name, value := range req.Env {
		switch {
		case !variableName.MatchString(name):
			problems = append(problems, fmt.Sprintf("the variable name %q isn't a project variable's", name))
		case reservedVariable(name):
			problems = append(problems, fmt.Sprintf("the variable name %s is reserved", name))
		case strings.ContainsRune(value, 0):
			problems = append(problems, fmt.Sprintf("the value of %s holds a NUL byte", name))
		}
	}
	problems = append(problems, checkObjects(req)...)
	if len(problems) > 0 {
		return protocol.Errorf(protocol.CodeBadRequest, "%s", strings.Join(problems, "; "))
	}
	return nil
}

// checkManager returns not_manager, which the master may retry on another
// worker, unless the engine is a manager with control available, as it
// says now.
func (d *Driver) checkManager(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res, err := d.docker.Info(ctx, client.InfoOptions{})
	if err != nil {
		return protocol.Errorf(protocol.CodeDockerUnavailable, "the Docker engine doesn't answer: %v", err)
	}
	if !res.Info.Swarm.ControlAvailable {
		e := protocol.Errorf(protocol.CodeNotManager, "this node isn't a manager of the swarm with control available")
		e.Retryable = true
		return e
	}
	return nil
}

// checkCLI returns docker_unavailable when the docker CLI is missing, and
// docker_error when it's older than 26.0, which --detach=false needs, and
// otherwise its path.
func (d *Driver) checkCLI(ctx context.Context) (string, error) {
	path, err := exec.LookPath(d.opts.DockerCLI)
	if err != nil {
		return "", protocol.Errorf(protocol.CodeDockerUnavailable,
			"the docker CLI isn't installed: deploys run docker stack deploy, of 26.0 or later")
	}
	v := d.cliVersion(ctx)
	major, err := strconv.Atoi(strings.SplitN(v, ".", 2)[0])
	if err != nil || major < minCLIMajor {
		return "", protocol.Errorf(protocol.CodeDockerError,
			"the docker CLI is %q: deploys need 26.0 or later, for docker stack deploy --detach=false", v)
	}
	return path, nil
}

// lockStack marks a deploy of the stack running, and returns conflict when
// one is already.
func (d *Driver) lockStack(stack string) (func(), error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.deploying[stack] {
		return nil, protocol.Errorf(protocol.CodeConflict, "a deploy of the stack %s is running on this worker", stack)
	}
	d.deploying[stack] = true
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.deploying, stack)
	}, nil
}

// deploy serves swarm.deploy_stack: it checks the request, the node and the
// CLI, creates the configs and secrets that don't exist, and then runs
// docker stack deploy with the Compose file on its stdin and a clean
// environment, and streams its output, masked with the values that it
// received. A non-zero exit is the end's exit code; a cancel, the
// deadline or a lost connection stops the command's process group. After
// an exit with 0, it waits until the stack's services' updates have rolled
// on every node (DEP-08), and then removes the stack's objects of older
// revisions, but those that a service's previous spec uses.
func (d *Driver) deploy(ctx context.Context, req protocol.DeployStackRequest, items mux.Items[protocol.DeployOutput]) (protocol.DeployEnd, error) {
	if err := checkDeploy(req); err != nil {
		return protocol.DeployEnd{}, err
	}
	if err := d.checkManager(ctx); err != nil {
		return protocol.DeployEnd{}, err
	}
	cli, err := d.checkCLI(ctx)
	if err != nil {
		return protocol.DeployEnd{}, err
	}
	unlock, err := d.lockStack(req.Stack)
	if err != nil {
		return protocol.DeployEnd{}, err
	}
	defer unlock()

	log := d.opts.Log.With("stack", req.Stack, "revision_number", req.RevisionNumber, "content_hash", req.ContentHash)
	start := time.Now()
	log.Info("deploying a stack")
	if err := d.ensureObjects(ctx, req); err != nil {
		log.Warn("the deploy didn't start", "duration", time.Since(start).String())
		return protocol.DeployEnd{}, err
	}
	// The services' updates before the deploy, which the wait leaves out.
	before, err := d.stackServices(ctx, req.Stack)
	if err != nil {
		log.Warn("the deploy didn't start", "duration", time.Since(start).String())
		return protocol.DeployEnd{}, protocol.Errorf(protocol.CodeDockerError, "the stack's services: %s", dockerMessage(err))
	}
	set := maskSet(req)
	send := func(line string) error {
		return items.Send(protocol.DeployOutput{Text: set.MaskString(line) + "\n"})
	}
	// The stack's new tasks, followed while the deploy runs (DEP-10): their
	// states in the output, and a slot whose tasks keep failing ends the
	// deploy.
	watch, err := d.newTaskWatch(ctx, req.Stack, send)
	if err != nil {
		log.Warn("the deploy didn't start", "duration", time.Since(start).String())
		return protocol.DeployEnd{}, protocol.Errorf(protocol.CodeDockerError, "the stack's tasks: %s", dockerMessage(err))
	}
	wctx, wcancel := context.WithCancelCause(ctx)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		if err := watch.run(wctx); err != nil {
			wcancel(err)
		}
	}()
	defer func() {
		wcancel(nil)
		<-watched
	}()
	// failing returns the error of a deploy that the watch stopped.
	failing := func(err error) error {
		if cause := context.Cause(wctx); ctx.Err() == nil && errors.Is(cause, &protocol.Error{Code: protocol.CodeRolloutFailed}) {
			return cause
		}
		return err
	}
	code, err := d.runDeploy(wctx, cli, req, items, func(line func(string) error) {
		watch.setSay(func(text string) error {
			if line != nil {
				return line(set.MaskString(text))
			}
			return send(text)
		})
	})
	if err != nil {
		err = failing(err)
		log.Warn("the deploy didn't finish", "error", err.Error(), "duration", time.Since(start).String())
		return protocol.DeployEnd{}, err
	}
	end := protocol.DeployEnd{ExitCode: code}
	if code == 0 {
		say := func(format string, args ...any) error { return send(fmt.Sprintf(format, args...)) }
		if err := d.awaitStack(wctx, req.Stack, newUpdates(before, say)); err != nil {
			err = failing(err)
			log.Warn("the deploy's services didn't finish updating", "error", err.Error(),
				"duration", time.Since(start).String())
			return protocol.DeployEnd{}, err
		}
		end.RemovedObjects = d.cleanup(ctx, req, items)
	}
	log.Info("deployed a stack", "exit_code", code, "duration", time.Since(start).String())
	return end, nil
}

// deployArgs are docker stack deploy's arguments: the file on stdin, the
// services no longer in it removed, and waiting until the services
// converge.
func deployArgs(stack string) []string {
	return []string{"stack", "deploy", "--compose-file", "-", "--prune", "--detach=false", "--with-registry-auth", stack}
}

// deployEnv returns the deploy's environment: a fixed PATH, HOME and
// DOCKER_CONFIG in the deploy's own directory, the worker's DOCKER_HOST,
// if any, and the request's variables. Nothing else of the worker's.
func (d *Driver) deployEnv(home string, vars map[string]string) []string {
	env := []string{"PATH=" + cleanPath, "HOME=" + home, "DOCKER_CONFIG=" + home}
	if host := d.dockerHost(); host != "" {
		env = append(env, "DOCKER_HOST="+host)
	}
	for name, value := range vars {
		env = append(env, name+"="+value)
	}
	return env
}

// dockerHost is the engine's address, as the driver's options or the
// worker's environment give it.
func (d *Driver) dockerHost() string {
	if d.opts.Host != "" {
		return d.opts.Host
	}
	return os.Getenv("DOCKER_HOST")
}

// runDeploy runs docker stack deploy, and streams its output, masked,
// until it exits, and returns its exit code. When ctx ends, it stops the
// command's process group, SIGTERM and then SIGKILL after KillAfter, and
// returns ctx's error. Its directory is removed whatever happens.
func (d *Driver) runDeploy(ctx context.Context, cli string, req protocol.DeployStackRequest,
	items mux.Items[protocol.DeployOutput], lines func(func(string) error)) (int, error) {
	home, err := os.MkdirTemp(d.opts.TempDir, "mylab-deploy-")
	if err != nil {
		return 0, protocol.Errorf(protocol.CodeInternal, "the deploy's directory: %v", err)
	}
	defer func() { _ = os.RemoveAll(home) }()
	if err := writeRegistryConfig(home, req.RegistryAuth); err != nil {
		return 0, protocol.Errorf(protocol.CodeInternal, "the deploy's registry credentials: %v", err)
	}

	r, w, err := os.Pipe()
	if err != nil {
		return 0, protocol.Errorf(protocol.CodeInternal, "the deploy's output: %v", err)
	}
	defer func() { _ = r.Close() }()
	cmd := exec.Command(cli, deployArgs(req.Stack)...) //nolint:gosec,noctx // G204: the docker CLI, with arguments that the worker builds; the process group is stopped below.
	cmd.Env = d.deployEnv(home, req.Env)
	cmd.Dir = home
	cmd.Stdin = strings.NewReader(req.Compose)
	cmd.Stdout, cmd.Stderr = w, w
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		_ = w.Close()
		return 0, protocol.Errorf(protocol.CodeDockerError, "docker stack deploy didn't start: %v", err)
	}
	_ = w.Close()

	// The output: the pipe, masked with the secrets and the registries'
	// passwords that the deploy received, cut into items. At zero credits,
	// the items block, the pipe fills, and the command blocks on its own
	// output.
	out := newChunker(func(text string) error { return items.Send(protocol.DeployOutput{Text: text}) },
		d.opts.ChunkBytes, d.opts.ChunkEvery)
	masked := redact.NewWriter(out, maskSet(req))
	// The worker's own lines go between the command's, while it runs
	// (DEP-10).
	lines(out.line)
	defer lines(nil)
	copied := make(chan error, 1)
	go func() {
		_, err := io.Copy(masked, r)
		if cerr := masked.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			// The stream ended: the rest is read, and dropped, so that the
			// command doesn't block on it before it's stopped.
			_, _ = io.Copy(io.Discard, r)
		}
		copied <- err
	}()
	// exited closes once the command has exited, and its output is sent:
	// waitErr is how.
	var waitErr error
	exited := make(chan struct{})
	go func() {
		copyErr := <-copied
		waitErr = cmd.Wait()
		lines(nil)
		out.close()
		if waitErr == nil {
			waitErr = copyErr
		}
		close(exited)
	}()

	select {
	case <-exited:
		err := waitErr
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), nil
		}
		if err != nil && ctx.Err() == nil {
			return 0, protocol.Errorf(protocol.CodeDockerError, "the deploy's output: %v", err)
		}
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, nil
	case <-ctx.Done():
		d.stop(cmd.Process.Pid, exited)
		return 0, ctx.Err()
	}
}

// stop stops the process group: SIGTERM, then SIGKILL when it hasn't
// exited after KillAfter. It returns once the process has exited.
func (d *Driver) stop(pid int, exited <-chan struct{}) {
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	t := time.NewTimer(d.opts.KillAfter)
	defer t.Stop()
	select {
	case <-exited:
		return
	case <-t.C:
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	<-exited
}
