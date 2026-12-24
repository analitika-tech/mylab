package swarm

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"github.com/analitika-tech/myLab/internal/platform/imageref"
	"github.com/analitika-tech/myLab/internal/worker/driver"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// labelImage is the label of a stack's service that holds its Compose
// file's image, as written: docker stack deploy sets it.
const labelImage = "com.docker.stack.image"

// updatePoll is how often a deploy and a refresh read their services while
// their updates roll, unless the options say otherwise.
const updatePoll = time.Second

// refreshCommand is swarm.refresh_service (DEP-07), registered with its
// typed handler.
func (d *Driver) refreshCommand() driver.Command {
	return driver.Command{Name: protocol.CmdSwarmRefreshService, Register: func(m *mux.Mux) {
		mux.HandleStream(m, protocol.RefreshService, d.refresh)
	}}
}

// refresh serves swarm.refresh_service: on a manager with control
// available, it inspects the service, takes its image from its
// com.docker.stack.image label, never from the request, and updates the
// service to it through the Engine API, which resolves the tag to the
// digest that the registry has now, as docker service update --image
// --with-registry-auth means to: the docker CLI 29's drops that
// resolution, and pins nothing. The image's registry's credentials go
// with the update, to the Swarm, as a deploy's do. It waits until the
// update has rolled, as --detach=false does: one that pauses or rolls back
// is docker_error. Its output's last line names the service's digests
// before and after, which its end has too.
func (d *Driver) refresh(ctx context.Context, req protocol.RefreshServiceRequest,
	items mux.Items[protocol.DeployOutput]) (protocol.RefreshServiceEnd, error) {
	if !serviceID.MatchString(req.ServiceID) {
		return protocol.RefreshServiceEnd{}, protocol.Errorf(protocol.CodeBadRequest,
			"the service ID %q isn't 25 lower-case letters and digits", req.ServiceID)
	}
	for _, a := range req.RegistryAuth {
		if a.Host == "" || a.Username == "" {
			return protocol.RefreshServiceEnd{}, protocol.Errorf(protocol.CodeBadRequest,
				"a registry's credential has no host or no username")
		}
	}
	if err := d.checkManager(ctx); err != nil {
		return protocol.RefreshServiceEnd{}, err
	}
	s, err := d.inspectService(ctx, req.ServiceID)
	if err != nil {
		return protocol.RefreshServiceEnd{}, err
	}
	image, stack := s.Spec.Labels[labelImage], s.Spec.Labels[labelNamespace]
	switch {
	case image == "" || stack == "":
		return protocol.RefreshServiceEnd{}, protocol.Errorf(protocol.CodeBadRequest,
			"the service %s isn't a stack's: it has no %s and %s labels", s.Spec.Name, labelNamespace, labelImage)
	case s.Spec.TaskTemplate.ContainerSpec == nil:
		return protocol.RefreshServiceEnd{}, protocol.Errorf(protocol.CodeBadRequest,
			"the service %s has no container spec", s.Spec.Name)
	}
	// A deploy of the stack on this worker would race the update.
	unlock, err := d.lockStack(stack)
	if err != nil {
		return protocol.RefreshServiceEnd{}, err
	}
	defer unlock()

	log := d.opts.Log.With("service_id", s.ID, "service", s.Spec.Name, "image", image)
	start := time.Now()
	log.Info("refreshing a service")
	say := func(format string, args ...any) error {
		return items.Send(protocol.DeployOutput{Text: fmt.Sprintf(format, args...) + "\n"})
	}
	if err := say("updating %s to the image that %s names now", s.Spec.Name, image); err != nil {
		return protocol.RefreshServiceEnd{}, err
	}
	before := specDigest(s.Spec)
	spec := s.Spec
	cs := *spec.TaskTemplate.ContainerSpec
	cs.Image = image
	spec.TaskTemplate.ContainerSpec = &cs
	auth, err := registryAuth(req.RegistryAuth, image)
	if err != nil {
		return protocol.RefreshServiceEnd{}, protocol.Errorf(protocol.CodeInternal, "the registry's credentials: %v", err)
	}
	updateCtx, cancel := context.WithTimeout(ctx, timeout)
	res, err := d.docker.ServiceUpdate(updateCtx, s.ID, client.ServiceUpdateOptions{
		Version: s.Version, Spec: spec, EncodedRegistryAuth: auth, QueryRegistry: true,
	})
	cancel()
	if err != nil {
		log.Warn("the refresh's update failed", "error", err.Error(), "duration", time.Since(start).String())
		return protocol.RefreshServiceEnd{}, dockerError(err)
	}
	for _, w := range res.Warnings {
		if err := say("%s", strings.TrimSpace(strings.ReplaceAll(w, "\n", " "))); err != nil {
			return protocol.RefreshServiceEnd{}, err
		}
	}
	after, err := d.awaitUpdate(ctx, s, say)
	if err != nil {
		log.Warn("the refresh didn't finish", "error", err.Error(), "duration", time.Since(start).String())
		return protocol.RefreshServiceEnd{}, err
	}
	end := protocol.RefreshServiceEnd{Image: image, DigestBefore: before, DigestAfter: specDigest(after.Spec)}
	end.Changed = digestOf(end.DigestBefore) != digestOf(end.DigestAfter)
	if err := items.Send(protocol.DeployOutput{Text: summary(s.Spec.Name, end)}); err != nil {
		return protocol.RefreshServiceEnd{}, err
	}
	log.Info("refreshed a service", "changed", end.Changed, "duration", time.Since(start).String())
	return end, nil
}

// awaitUpdate returns the service once the update that changed its image
// has rolled, as a deploy waits for its services (updates, DEP-08): at
// once when its image didn't change, and Swarm restarts nothing. Until
// Swarm starts the update, which it does a moment after the service's
// update returns, the service has no update since the watch began: the
// changed image says that one is coming. An update that pauses or rolls
// back is docker_error, with Swarm's message, once the rollback ends.
func (d *Driver) awaitUpdate(ctx context.Context, before swarm.Service, say func(string, ...any) error) (swarm.Service, error) {
	u := newUpdates([]swarm.Service{before}, say)
	for {
		s, err := d.inspectService(ctx, before.ID)
		if err != nil {
			return swarm.Service{}, err
		}
		if s.Spec.TaskTemplate.ContainerSpec == nil ||
			s.Spec.TaskTemplate.ContainerSpec.Image == before.Spec.TaskTemplate.ContainerSpec.Image {
			return s, nil
		}
		started, rolling, err := u.check(s)
		if err != nil {
			return swarm.Service{}, err
		}
		if started && !rolling {
			return s, nil
		}
		select {
		case <-ctx.Done():
			return swarm.Service{}, ctx.Err()
		case <-time.After(d.poll()):
		}
	}
}

// registryAuth returns the X-Registry-Auth header of the credentials of
// the image's registry, or "" when the request has none.
func registryAuth(auths []protocol.RegistryAuth, image string) (string, error) {
	host := imageref.Domain(image)
	for _, a := range auths {
		if strings.EqualFold(a.Host, host) {
			b, err := json.Marshal(map[string]string{"username": a.Username, "password": a.Password, "serveraddress": a.Host})
			if err != nil {
				return "", err
			}
			defer clear(b)
			return base64.URLEncoding.EncodeToString(b), nil
		}
	}
	return "", nil
}

// specDigest returns the digest that the spec pins, or nil.
func specDigest(spec swarm.ServiceSpec) *string {
	if cs := spec.TaskTemplate.ContainerSpec; cs != nil {
		return imageref.Digest(cs.Image)
	}
	return nil
}

// digestOf returns the digest, or "" for none.
func digestOf(d *string) string {
	if d == nil {
		return ""
	}
	return *d
}

// summary is the refresh's last line of output, which names both digests.
func summary(service string, end protocol.RefreshServiceEnd) string {
	before, after := cmp.Or(digestOf(end.DigestBefore), "not pinned"), cmp.Or(digestOf(end.DigestAfter), "not pinned")
	if end.Changed {
		return fmt.Sprintf("%s: updated %s from %s to %s\n", service, end.Image, before, after)
	}
	return fmt.Sprintf("%s: unchanged: %s still names %s, and no task restarted\n", service, end.Image, after)
}
