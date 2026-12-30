package vitals

import (
	"cmp"
	"slices"
	"time"

	"github.com/analitika-tech/mylab/protocol"
)

// ContainerRestarts is how often Docker restarted a running container, by
// its restart policy, since someone last started it.
type ContainerRestarts struct {
	ID, Name string
	Count    int
}

// restarts follow the containers' restart counts from one report to the
// next, since Docker keeps no time of a restart: the first report of a
// container only says where its count starts.
type restarts struct {
	seen map[string]*restartsOf
}

type restartsOf struct {
	count int
	// at are when the reports saw the count rise, once per restart, within
	// protocol.RestartingWithin, the latest protocol.RestartingCount.
	at []time.Time
}

// observe takes the containers' counts at now, and returns those that keep
// restarting: whose count rose protocol.RestartingCount times or more within
// protocol.RestartingWithin, by name. It's never nil. A container that the
// list hasn't, as one that's stopped or gone, is forgotten, and a count that
// went back, as when someone restarts the container, starts over.
func (r *restarts) observe(list []ContainerRestarts, now time.Time) []protocol.RestartingContainer {
	seen := make(map[string]*restartsOf, len(list))
	out := []protocol.RestartingContainer{}
	for _, c := range list {
		s, ok := r.seen[c.ID]
		if !ok || c.Count < s.count {
			s = &restartsOf{count: c.Count}
		}
		for range min(c.Count-s.count, protocol.RestartingCount) {
			s.at = append(s.at, now)
		}
		s.count = c.Count
		s.at = slices.DeleteFunc(s.at, func(t time.Time) bool { return now.Sub(t) >= protocol.RestartingWithin })
		s.at = s.at[max(0, len(s.at)-protocol.RestartingCount):]
		if len(s.at) == protocol.RestartingCount {
			out = append(out, protocol.RestartingContainer{ID: c.ID, Name: c.Name})
		}
		seen[c.ID] = s
	}
	r.seen = seen
	slices.SortFunc(out, func(a, b protocol.RestartingContainer) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return out[:min(len(out), protocol.MaxRestartingContainers)]
}
