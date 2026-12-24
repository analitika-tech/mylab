package compose

import (
	"strings"

	"go.yaml.in/yaml/v4"
)

// Jobs returns the names of the file's services that are jobs, whose
// deploy.mode is replicated-job or global-job (INV-02), in the file's
// order: a deploy of the stack runs them again, even when their spec
// doesn't change, since Swarm counts each update of a job's service as a
// new run of it. A mode that a variable sets may be a job's, and counts as
// one.
func Jobs(content string) ([]string, error) {
	root, err := parse(content)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries(child(root, "services")) {
		mode := child(child(e[1], "deploy"), "mode")
		if mode == nil || mode.Kind != yaml.ScalarNode {
			continue
		}
		if v := mode.Value; v == "replicated-job" || v == "global-job" || strings.Contains(v, "$") {
			out = append(out, e[0].Value)
		}
	}
	return out, nil
}
