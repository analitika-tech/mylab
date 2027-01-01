package swarm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/client"

	"github.com/analitika-tech/mylab/internal/worker/driver"
	"github.com/analitika-tech/mylab/protocol"
	"github.com/analitika-tech/mylab/protocol/mux"
)

// The removal's pace.
const (
	// removeRetry is how long a removal waits before it tries again to
	// remove a network that still has endpoints, or a config or a secret
	// that's still in use.
	removeRetry = time.Second
	// removeMargin is how long before its deadline a removal stops, so
	// that its own deadline_exceeded, which lists what's left, ends it.
	removeMargin = 2 * time.Second
)

// removeCommand is swarm.remove_stack, registered with its typed handler.
func (d *Driver) removeCommand() driver.Command {
	return driver.Command{Name: protocol.CmdSwarmRemoveStack, Register: func(m *mux.Mux) {
		mux.HandleStream(m, protocol.RemoveStack, d.remove)
	}}
}

// stackObject is an object of a stack, by its kind.
type stackObject struct {
	kind, id, name string
}

// remove serves swarm.remove_stack: on a manager, it removes the stack's
// services, then its networks, then its configs and secrets, those with
// its namespace's label only, retrying every second while a network still
// has endpoints, or a config or a secret is in use, and says what it does.
// It ends once nothing with the label is left; at its deadline, with
// deadline_exceeded, which lists what's left.
func (d *Driver) remove(ctx context.Context, req protocol.RemoveStackRequest, items mux.Items[protocol.DeployOutput]) (protocol.RemoveStackEnd, error) {
	if !stackName.MatchString(req.Stack) {
		return protocol.RemoveStackEnd{}, protocol.Errorf(protocol.CodeBadRequest,
			"the stack name %q isn't 1 to 24 lower-case letters, digits and hyphens", req.Stack)
	}
	if err := d.checkManager(ctx); err != nil {
		return protocol.RemoveStackEnd{}, err
	}
	unlock, err := d.lockStack(ctx, req.Stack)
	if err != nil {
		return protocol.RemoveStackEnd{}, err
	}
	defer unlock()
	log := d.opts.Log.With("stack", req.Stack)
	start := time.Now()
	log.Info("removing a stack")

	// The removal stops before its deadline, to say what's left.
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) > 2*removeMargin {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-removeMargin))
		defer cancel()
	}
	say := func(format string, args ...any) {
		_ = items.Send(protocol.DeployOutput{Text: fmt.Sprintf(format, args...) + "\n"})
	}
	var end protocol.RemoveStackEnd
	left, err := d.stackObjects(ctx, req.Stack)
	if err != nil {
		return end, protocol.Errorf(protocol.CodeDockerError, "the stack's objects: %v", err)
	}
	if len(left) == 0 {
		say("stack %s isn't in the cluster", req.Stack)
		log.Info("removed a stack", "duration", time.Since(start).String())
		return end, nil
	}
	// done are the objects removed already, which the engine may still
	// list for a while: they're removed again, quietly.
	done := map[string]bool{}
	for _, kinds := range [][]string{{"service"}, {"network"}, {protocol.ObjectConfig, protocol.ObjectSecret}} {
		if err := d.removeAll(ctx, req.Stack, kinds, say, &end.Removed, done); err != nil {
			return end, d.removeFailed(ctx, req.Stack, err, say, log, start)
		}
	}
	// Nothing with the label is left, whatever came meanwhile. The engine
	// may list what it's removing for a moment: what's still listed a
	// second later is removed again.
	for {
		left, err := d.stackObjects(ctx, req.Stack)
		if err == nil && len(left) == 0 {
			break
		}
		if err == nil {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(removeRetry):
			}
		}
		if err == nil {
			if left, err = d.stackObjects(ctx, req.Stack); err == nil && len(left) == 0 {
				break
			}
		}
		if err == nil {
			err = d.removeAll(ctx, req.Stack, []string{"service", "network", protocol.ObjectConfig, protocol.ObjectSecret},
				say, &end.Removed, done)
		}
		if err != nil {
			return end, d.removeFailed(ctx, req.Stack, err, say, log, start)
		}
	}
	say("Removed the stack %s: volumes stay, as docker stack rm leaves them", req.Stack)
	log.Info("removed a stack", "duration", time.Since(start).String())
	return end, nil
}

// removeFailed returns the error of a removal that failed: when its
// deadline passed, deadline_exceeded, which lists what's left, and says so
// in the output first.
func (d *Driver) removeFailed(ctx context.Context, stack string, err error, say func(string, ...any),
	log *slog.Logger, start time.Time) error {
	log.Warn("the removal of a stack didn't finish", "error", err.Error(), "duration", time.Since(start).String())
	if ctx.Err() == nil {
		return protocol.Errorf(protocol.CodeDockerError, "%v", err)
	}
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	left, lerr := d.stackObjects(lctx, stack)
	names := make([]string, len(left))
	for i, o := range left {
		names[i] = o.kind + " " + o.name
	}
	what := strings.Join(names, ", ")
	if lerr != nil {
		what = "unknown: " + lerr.Error()
	}
	say("Still in the cluster at the deadline: %s", what)
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	return protocol.Errorf(protocol.CodeDeadlineExceeded, "the removal took longer than its timeout; still in the cluster: %s", what)
}

// removeAll removes the stack's objects of the kinds, each until it's
// gone, retrying every second while its removal fails, as a network's does
// while it still has endpoints, or a config's while a service uses it. It
// adds their names to removed, and to done, unless done has them: those
// it removes again, without a word.
func (d *Driver) removeAll(ctx context.Context, stack string, kinds []string, say func(string, ...any),
	removed *protocol.Removed, done map[string]bool) error {
	objs, err := d.stackObjects(ctx, stack)
	if err != nil {
		return err
	}
	for _, o := range objs {
		if !slices.Contains(kinds, o.kind) {
			continue
		}
		again := done[o.kind+" "+o.name]
		if !again {
			say("Removing %s %s", o.kind, o.name)
		}
		waited := false
		for {
			err := d.removeObject(ctx, o)
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !waited && !again {
				say("Waiting for the %s %s to be free: %v", o.kind, o.name, err)
				waited = true
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(removeRetry):
			}
		}
		if again {
			continue
		}
		done[o.kind+" "+o.name] = true
		switch o.kind {
		case "service":
			removed.Services = append(removed.Services, o.name)
		case "network":
			removed.Networks = append(removed.Networks, o.name)
		case protocol.ObjectConfig:
			removed.Configs = append(removed.Configs, o.name)
		case protocol.ObjectSecret:
			removed.Secrets = append(removed.Secrets, o.name)
		}
	}
	return nil
}

// removeObject removes the object. One that's gone already is removed.
func (d *Driver) removeObject(ctx context.Context, o stackObject) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var err error
	switch o.kind {
	case "service":
		_, err = d.docker.ServiceRemove(ctx, o.id, client.ServiceRemoveOptions{})
	case "network":
		_, err = d.docker.NetworkRemove(ctx, o.id, client.NetworkRemoveOptions{})
	case protocol.ObjectConfig:
		_, err = d.docker.ConfigRemove(ctx, o.id, client.ConfigRemoveOptions{})
	case protocol.ObjectSecret:
		_, err = d.docker.SecretRemove(ctx, o.id, client.SecretRemoveOptions{})
	}
	if gone(err) {
		return nil
	}
	return err
}

// gone reports whether a removal's error says that the object is gone
// already: a 404, or the message of a network that the engine is removing.
func gone(err error) bool {
	return err != nil && (cerrdefs.IsNotFound(err) || strings.Contains(err.Error(), " not found"))
}

// stackObjects lists the objects with the stack's namespace's label:
// services, networks, configs and secrets, in that order, each by name.
// External objects, which have no such label, aren't among them.
func (d *Driver) stackObjects(ctx context.Context, stack string) ([]stackObject, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	filters := client.Filters{}.Add("label", labelNamespace+"="+stack)
	ours := func(l map[string]string) bool { return l[labelNamespace] == stack }
	var out []stackObject
	services, err := d.docker.ServiceList(ctx, client.ServiceListOptions{Filters: filters})
	if err != nil {
		return nil, err
	}
	for _, s := range services.Items {
		if ours(s.Spec.Labels) {
			out = append(out, stackObject{kind: "service", id: s.ID, name: s.Spec.Name})
		}
	}
	networks, err := d.docker.NetworkList(ctx, client.NetworkListOptions{Filters: filters})
	if err != nil {
		return nil, err
	}
	for _, n := range networks.Items {
		if ours(n.Labels) {
			out = append(out, stackObject{kind: "network", id: n.ID, name: n.Name})
		}
	}
	configs, err := d.docker.ConfigList(ctx, client.ConfigListOptions{Filters: filters})
	if err != nil {
		return nil, err
	}
	for _, c := range configs.Items {
		if ours(c.Spec.Labels) {
			out = append(out, stackObject{kind: protocol.ObjectConfig, id: c.ID, name: c.Spec.Name})
		}
	}
	secrets, err := d.docker.SecretList(ctx, client.SecretListOptions{Filters: filters})
	if err != nil {
		return nil, err
	}
	for _, s := range secrets.Items {
		if ours(s.Spec.Labels) {
			out = append(out, stackObject{kind: protocol.ObjectSecret, id: s.ID, name: s.Spec.Name})
		}
	}
	return out, nil
}
