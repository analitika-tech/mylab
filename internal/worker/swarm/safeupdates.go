package swarm

import (
	"cmp"
	"fmt"

	"github.com/moby/moby/api/types/swarm"
)

// The preview's warnings of a service that would update without protection
// against a bad version (DEP-13): warnings, never refusals. Swarm's
// defaults, with no update_config, are order stop-first and failure_action
// pause, and without a healthcheck a task that starts counts as running,
// even when its app fails.

// updateWarnings returns the warnings of a replicated service with more
// than one replica, by its name, whose spec is the one that the deploy
// would send: one that updates stop-first, whose failed update doesn't
// roll back, or that has no healthcheck, in the file or in its image. The
// image's healthcheck is asked of imageHealthcheck only when the file has
// none, and one that it can't tell warns of nothing.
func updateWarnings(name string, spec swarm.ServiceSpec, imageHealthcheck func() (has, known bool)) []string {
	r := spec.Mode.Replicated
	if r == nil || r.Replicas == nil || *r.Replicas < 2 {
		return nil
	}
	replicas := *r.Replicas
	uc := swarm.UpdateConfig{}
	if spec.UpdateConfig != nil {
		uc = *spec.UpdateConfig
	}
	var out []string
	if uc.Order != swarm.UpdateOrderStartFirst {
		w := fmt.Sprintf("the service %s updates stop-first: a failed update takes one of its %d replicas away", name, replicas)
		if hostPorts(spec.EndpointSpec) {
			w += ". Its ports published in host mode allow update_config's order: start-first only where a node is " +
				"free of them for each new task"
		} else {
			w += ". Set update_config's order: start-first, which starts each new task before its old one stops"
		}
		out = append(out, w)
	}
	if uc.FailureAction != swarm.UpdateFailureActionRollback {
		what := "pauses a failed update, which leaves the replicas that it updated on the failed version"
		if uc.FailureAction == swarm.UpdateFailureActionContinue {
			what = "continues a failed update, which puts the failed version on every replica"
		}
		out = append(out, fmt.Sprintf("the service %s %s (failure_action: %s). Set update_config's failure_action: "+
			"rollback, with a monitor long enough for a bad version to fail, such as 30s, to go back to the version "+
			"that runs", name, what, cmp.Or(uc.FailureAction, swarm.UpdateFailureActionPause)))
	}
	if !hasHealthcheck(spec, imageHealthcheck) {
		out = append(out, fmt.Sprintf("the service %s has no healthcheck, in the file or in its image: Swarm counts a "+
			"task that starts as running, even when its app fails, so a bad version's update doesn't fail. Add a "+
			"healthcheck", name))
	}
	return out
}

// hasHealthcheck reports whether the service has a healthcheck, or may: a
// test in the file, or none there and one in the image, or an image that
// can't be read. A file's NONE disables the image's.
func hasHealthcheck(spec swarm.ServiceSpec, imageHealthcheck func() (has, known bool)) bool {
	var test []string
	if cs := spec.TaskTemplate.ContainerSpec; cs != nil && cs.Healthcheck != nil {
		test = cs.Healthcheck.Test
	}
	if len(test) > 0 {
		return test[0] != "NONE"
	}
	has, known := imageHealthcheck()
	return has || !known
}

// hostPorts reports whether the endpoint publishes a port in host mode,
// which two tasks can't hold on one node at once.
func hostPorts(e *swarm.EndpointSpec) bool {
	if e == nil {
		return false
	}
	for _, p := range e.Ports {
		if p.PublishMode == swarm.PortConfigPublishModeHost {
			return true
		}
	}
	return false
}
