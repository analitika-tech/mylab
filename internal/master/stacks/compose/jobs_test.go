package compose_test

import (
	"slices"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/stacks/compose"
)

// Jobs finds the services whose mode is a job's, as written, through
// anchors and merge keys, and one whose mode a variable sets, which may be
// a job's (INV-02).
func TestJobs(t *testing.T) {
	for name, c := range map[string]struct {
		content string
		want    []string
	}{
		"none":       {"services:\n  web:\n    image: whoami\n    deploy:\n      mode: replicated\n", nil},
		"no deploy":  {"services:\n  web:\n    image: whoami\n", nil},
		"no service": {"networks: {}\n", nil},
		"replicated-job and global-job": {"services:\n  web:\n    image: whoami\n  import:\n    image: whoami\n" +
			"    deploy:\n      mode: replicated-job\n  sweep:\n    image: whoami\n    deploy: {mode: global-job}\n",
			[]string{"import", "sweep"}},
		"through a merge key": {"x-job: &job\n  deploy:\n    mode: replicated-job\nservices:\n  import:\n    <<: *job\n" +
			"    image: whoami\n", []string{"import"}},
		"a variable": {"services:\n  import:\n    image: whoami\n    deploy:\n      mode: ${MODE:-replicated}\n",
			[]string{"import"}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := compose.Jobs(c.content)
			if err != nil || !slices.Equal(got, c.want) {
				t.Errorf("Jobs = %v, %v; want %v", got, err, c.want)
			}
		})
	}
	if _, err := compose.Jobs("- a list\n"); err == nil {
		t.Error("a file that isn't a mapping has no error")
	}
}
