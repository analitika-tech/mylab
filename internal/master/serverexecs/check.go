package serverexecs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/analitika-tech/myLab/internal/master/projects"
)

// A project's custom checks (ALR-04) run their commands as a command runs,
// over the same SSH path, with its sudo check, its variables and its mask
// set, and Parallel servers at once; but a check is the master's, so nothing
// of it is recorded, audited or streamed here, and it holds no stream
// guard. The alerts keep its result.

// CheckResult is how a check's command went on one server: its result, and
// the last line of its output, stdout's or stderr's, masked.
type CheckResult struct {
	Server
	LastLine string
}

// Failed reports whether the command failed on the server: an error, or an
// exit code other than 0.
func (r CheckResult) Failed() bool {
	return r.Error != nil || r.ExitCode == nil || *r.ExitCode != 0
}

// checkSetting refuses a check's command that the project's server_exec
// setting refuses.
func (s *Service) checkSetting(ctx context.Context, projectID string, req Request) error {
	setting, err := s.Projects.ServerExecSetting(ctx, projectID)
	if err != nil {
		return err
	}
	switch {
	case setting == projects.ServerExecOff:
		return ErrDisabled
	case setting == projects.ServerExecReads && !req.NoRoot:
		return ErrReadsOnly
	}
	return nil
}

// checkPending returns the Pending of a check's command, whose script the
// caller clears: it checks the project's server_exec setting (409
// server_exec_disabled), the command and the timeout (422
// validation_failed), the servers (404 server_not_found) and the
// variables (422 variables_missing), as Prepare does, but no permission and
// no stream.
func (s *Service) checkPending(ctx context.Context, projectID string, req Request) (*Pending, error) {
	if err := s.checkSetting(ctx, projectID, req); err != nil {
		return nil, err
	}
	if err := checkCommand(req.Command); err != nil {
		return nil, err
	}
	if req.Timeout < time.Second || req.Timeout > MaxTimeout {
		return nil, invalid("body.timeout_seconds", fmt.Sprintf("the timeout is from 1 to %d seconds", int(MaxTimeout.Seconds())))
	}
	targets, err := s.targets(ctx, projectID, req)
	if err != nil {
		return nil, err
	}
	p := &Pending{s: s, projectID: projectID, req: req, timeout: req.Timeout, targets: targets}
	if err := p.resolve(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

// ValidateCheck checks a custom check's command as it's created, as Check
// will run it: the project's server_exec setting, the command, its
// timeout, its servers and the variables that it references. The caller
// has checked its permissions.
func (s *Service) ValidateCheck(ctx context.Context, projectID string, req Request) error {
	p, err := s.checkPending(ctx, projectID, req)
	if err != nil {
		return err
	}
	clear(p.script)
	return nil
}

// Check runs a custom check's command on its servers, Parallel at once,
// until ctx ends, and returns each server's result, in the order of their
// names. The error is the command's that can't run at all, as
// ValidateCheck's: a server that fails is a result.
func (s *Service) Check(ctx context.Context, projectID string, req Request) ([]CheckResult, error) {
	p, err := s.checkPending(ctx, projectID, req)
	if err != nil {
		return nil, err
	}
	defer clear(p.script)
	sink := &lastLines{lines: map[string]string{}}
	results := p.runAll(ctx, sink)
	out := make([]CheckResult, len(results))
	for i, r := range results {
		out[i] = CheckResult{Server: r, LastLine: sink.last(p.targets[i].ID)}
	}
	return out, nil
}

// lastLines is the Sink of a check: it keeps each server's last line of
// output that isn't blank.
type lastLines struct {
	mu    sync.Mutex
	lines map[string]string
}

func (l *lastLines) Started(Exec) error { return nil }

func (l *lastLines) Output(o Output) error {
	if line := strings.TrimSpace(o.Line); line != "" {
		l.mu.Lock()
		l.lines[o.ServerID] = line
		l.mu.Unlock()
	}
	return nil
}

func (l *lastLines) Result(Server) error { return nil }

func (l *lastLines) Ended(Exec) error { return nil }

func (l *lastLines) last(serverID string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return firstLine(l.lines[serverID])
}
