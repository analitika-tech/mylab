package swarm

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"github.com/analitika-tech/myLab/internal/platform/redact"
	"github.com/analitika-tech/myLab/internal/platform/secret"
	"github.com/analitika-tech/myLab/protocol"
	"github.com/analitika-tech/myLab/protocol/mux"
)

// The labels of the objects that deploys create (DEP-04): docker stack rm
// removes the stack's namespace's, and the cleanup only the managed ones.
const (
	labelNamespace = "com.docker.stack.namespace"
	labelManaged   = "mylab.managed"
	// maxObjectName is Swarm's limit on the names of configs and secrets.
	maxObjectName = 64
	// dockerHubKey is Docker Hub's key in the CLI's config.json.
	dockerHubKey = "https://index.docker.io/v1/"
	// dockerHub is Docker Hub's host, as image references name it.
	dockerHub = "docker.io"
)

// checkObjects returns the problems of a request's objects and registry
// credentials.
func checkObjects(req protocol.DeployStackRequest) []string {
	var problems []string
	seen := map[string]bool{}
	for _, o := range req.Objects {
		switch {
		case o.Kind != protocol.ObjectConfig && o.Kind != protocol.ObjectSecret:
			problems = append(problems, fmt.Sprintf("the object %q is a %q, not a config or a secret", o.Name, o.Kind))
		case o.Key == "" || len(o.Name) > maxObjectName || len(o.Name) <= len(req.Stack)+1 || o.Name[:len(req.Stack)+1] != req.Stack+"_":
			problems = append(problems, fmt.Sprintf("the %s name %q isn't the stack's, at most %d characters", o.Kind, o.Name,
				maxObjectName))
		case seen[o.Kind+" "+o.Name]:
			problems = append(problems, fmt.Sprintf("the %s %s comes twice", o.Kind, o.Name))
		case o.Label != "" && !variableName.MatchString(o.Label):
			problems = append(problems, fmt.Sprintf("the label of the %s %s isn't a variable's name", o.Kind, o.Name))
		}
		seen[o.Kind+" "+o.Name] = true
	}
	for _, a := range req.RegistryAuth {
		if a.Host == "" || a.Username == "" {
			problems = append(problems, "a registry's credential has no host or no username")
		}
	}
	return problems
}

// maskSet returns the deploy's mask set: the secrets' values, under their
// variables' names, and the registries' passwords, under registry (DESIGN
// §6.6).
func maskSet(req protocol.DeployStackRequest) *redact.Set {
	var secrets []redact.Secret
	for _, o := range req.Objects {
		if o.Kind == protocol.ObjectSecret {
			secrets = append(secrets, redact.Secret{Label: cmp.Or(o.Label, o.Key), Value: secret.New(slices.Clone(o.Data))})
		}
	}
	// As the master's set lists them (DESIGN §6.6): the variables by name,
	// then the registries, so that the first label masks a value twice.
	slices.SortStableFunc(secrets, func(a, b redact.Secret) int { return strings.Compare(a.Label, b.Label) })
	for _, a := range req.RegistryAuth {
		secrets = append(secrets, redact.Secret{Label: "registry", Value: secret.FromString(a.Password)})
	}
	set := redact.NewSet(secrets...)
	for _, s := range secrets {
		s.Value.Wipe()
	}
	return set
}

// labels are the labels of the stack's objects.
func labels(stack string) map[string]string {
	return map[string]string{labelNamespace: stack, labelManaged: "true"}
}

// ensureObjects creates the request's objects that don't exist, through
// the engine's API: an object that exists has the same content, since its
// name comes from it. Their data never touches the disk.
func (d *Driver) ensureObjects(ctx context.Context, req protocol.DeployStackRequest) error {
	for _, o := range req.Objects {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		exists, err := d.objectExists(ctx, o)
		if err == nil && !exists {
			err = d.createObject(ctx, req.Stack, o)
		}
		cancel()
		if err != nil {
			return protocol.Errorf(protocol.CodeDockerError, "the %s %s: %v", o.Kind, o.Name, err)
		}
	}
	return nil
}

// objectExists inspects the object by its name.
func (d *Driver) objectExists(ctx context.Context, o protocol.DeployObject) (bool, error) {
	var err error
	if o.Kind == protocol.ObjectConfig {
		_, err = d.docker.ConfigInspect(ctx, o.Name, client.ConfigInspectOptions{})
	} else {
		_, err = d.docker.SecretInspect(ctx, o.Name, client.SecretInspectOptions{})
	}
	switch {
	case err == nil:
		return true, nil
	case cerrdefs.IsNotFound(err):
		return false, nil
	default:
		return false, err
	}
}

// createObject creates the object with the stack's labels. One that a
// concurrent deploy created first is as good.
func (d *Driver) createObject(ctx context.Context, stack string, o protocol.DeployObject) error {
	ann := swarm.Annotations{Name: o.Name, Labels: labels(stack)}
	var err error
	if o.Kind == protocol.ObjectConfig {
		_, err = d.docker.ConfigCreate(ctx, client.ConfigCreateOptions{Spec: swarm.ConfigSpec{Annotations: ann, Data: o.Data}})
	} else {
		_, err = d.docker.SecretCreate(ctx, client.SecretCreateOptions{Spec: swarm.SecretSpec{Annotations: ann, Data: o.Data}})
	}
	if cerrdefs.IsConflict(err) {
		return nil
	}
	return err
}

// writeRegistryConfig writes the docker CLI's config.json, with the
// credentials, into the deploy's directory, 0600: the directory goes when
// the deploy ends.
func writeRegistryConfig(dir string, auths []protocol.RegistryAuth) error {
	if len(auths) == 0 {
		return nil
	}
	type entry struct {
		Auth string `json:"auth"`
	}
	cfg := struct {
		Auths map[string]entry `json:"auths"`
	}{Auths: map[string]entry{}}
	for _, a := range auths {
		key := a.Host
		if key == dockerHub {
			key = dockerHubKey
		}
		cfg.Auths[key] = entry{Auth: base64.StdEncoding.EncodeToString([]byte(a.Username + ":" + a.Password))}
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	defer clear(b)
	f, err := os.OpenFile(filepath.Join(dir, "config.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // G304: the deploy's own new directory.
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// cleanup removes the stack's managed objects that the request doesn't
// have, which older revisions left, after a successful deploy, once its
// services' updates have rolled (DEP-08). One that a service's previous
// spec uses stays, since a rollback goes back to that spec, and Swarm,
// which refuses to remove an object that a service's spec uses, doesn't
// look at the previous one: a later deploy removes it, once no previous
// spec uses it. One that a service still uses can't go: the output says
// so, and the deploy still succeeds. Objects without mylab.managed=true
// are never touched.
func (d *Driver) cleanup(ctx context.Context, req protocol.DeployStackRequest,
	items mux.Items[protocol.DeployOutput]) []protocol.RemovedObject {
	keep := map[string]bool{}
	for _, o := range req.Objects {
		keep[o.Kind+" "+o.Name] = true
	}
	say := func(format string, args ...any) {
		_ = items.Send(protocol.DeployOutput{Text: fmt.Sprintf(format, args...)})
	}
	var removed []protocol.RemovedObject
	stale, err := d.managedObjects(ctx, req.Stack)
	if err != nil {
		say("Couldn't list the stack's configs and secrets, to remove those of older revisions: %v\n", err)
		return nil
	}
	previous, err := d.previousSpecObjects(ctx)
	if err != nil {
		say("Couldn't list the services, whose previous specs may use the stack's configs and secrets of older "+
			"revisions: none was removed: %v\n", err)
		return nil
	}
	for _, o := range stale {
		if keep[o.Kind+" "+o.Name] {
			continue
		}
		if service := cmp.Or(previous[o.Kind+" "+o.ID], previous[o.Kind+" "+o.Name]); service != "" {
			say("Kept the %s %s, of an older revision: the previous spec of the service %s uses it, which a rollback "+
				"goes back to\n", o.Kind, o.Name, service)
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		var err error
		if o.Kind == protocol.ObjectConfig {
			_, err = d.docker.ConfigRemove(ctx, o.ID, client.ConfigRemoveOptions{})
		} else {
			_, err = d.docker.SecretRemove(ctx, o.ID, client.SecretRemoveOptions{})
		}
		cancel()
		if err != nil {
			say("Couldn't remove the %s %s, of an older revision: %v\n", o.Kind, o.Name, err)
			continue
		}
		say("Removed the %s %s, of an older revision\n", o.Kind, o.Name)
		removed = append(removed, protocol.RemovedObject{Kind: o.Kind, Name: o.Name})
	}
	return removed
}

// previousSpecObjects returns the configs and secrets that the services'
// previous specs use, by "<kind> <ID>" and "<kind> <name>": the service's
// name, of every service, since one of another stack could use them too.
func (d *Driver) previousSpecObjects(ctx context.Context) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	services, err := d.docker.ServiceList(ctx, client.ServiceListOptions{})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, s := range services.Items {
		if s.PreviousSpec == nil || s.PreviousSpec.TaskTemplate.ContainerSpec == nil {
			continue
		}
		cs := s.PreviousSpec.TaskTemplate.ContainerSpec
		for _, c := range cs.Configs {
			out[protocol.ObjectConfig+" "+c.ConfigID] = s.Spec.Name
			out[protocol.ObjectConfig+" "+c.ConfigName] = s.Spec.Name
		}
		for _, sec := range cs.Secrets {
			out[protocol.ObjectSecret+" "+sec.SecretID] = s.Spec.Name
			out[protocol.ObjectSecret+" "+sec.SecretName] = s.Spec.Name
		}
	}
	return out, nil
}

// managedObject is an object that a deploy of the stack created.
type managedObject struct {
	Kind, ID, Name string
}

// managedObjects lists the configs and the secrets with the stack's
// namespace and mylab.managed=true, configs first, each by name.
func (d *Driver) managedObjects(ctx context.Context, stack string) ([]managedObject, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	filters := client.Filters{}.Add("label", labelNamespace+"="+stack, labelManaged+"=true")
	managed := func(l map[string]string) bool { return l[labelNamespace] == stack && l[labelManaged] == "true" }
	var out []managedObject
	configs, err := d.docker.ConfigList(ctx, client.ConfigListOptions{Filters: filters})
	if err != nil {
		return nil, err
	}
	for _, c := range configs.Items {
		if managed(c.Spec.Labels) {
			out = append(out, managedObject{Kind: protocol.ObjectConfig, ID: c.ID, Name: c.Spec.Name})
		}
	}
	secrets, err := d.docker.SecretList(ctx, client.SecretListOptions{Filters: filters})
	if err != nil {
		return nil, err
	}
	for _, s := range secrets.Items {
		if managed(s.Spec.Labels) {
			out = append(out, managedObject{Kind: protocol.ObjectSecret, ID: s.ID, Name: s.Spec.Name})
		}
	}
	slices.SortStableFunc(out, func(a, b managedObject) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.Name, b.Name))
	})
	return out, nil
}
