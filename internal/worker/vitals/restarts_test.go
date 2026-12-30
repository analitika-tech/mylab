package vitals

import (
	"testing"
	"time"

	"github.com/analitika-tech/mylab/protocol"
)

// A container keeps restarting once its count rose three times within ten
// minutes, and no longer once they're past; the first report of a count,
// however high, says nothing.
func TestRestarts(t *testing.T) {
	var r restarts
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	names := func(after time.Duration, list ...ContainerRestarts) string {
		out := r.observe(list, now.Add(after))
		if out == nil {
			t.Error("the restarting containers are nil, not empty")
		}
		s := ""
		for _, c := range out {
			s += c.Name + " "
		}
		return s
	}
	web := func(n int) ContainerRestarts { return ContainerRestarts{ID: "w", Name: "web", Count: n} }
	for i, step := range []struct {
		after time.Duration
		list  []ContainerRestarts
		want  string
	}{
		{0, []ContainerRestarts{web(40)}, ""},
		{10 * time.Second, []ContainerRestarts{web(41)}, ""},
		{20 * time.Second, []ContainerRestarts{web(42), {ID: "a", Name: "api"}}, ""},
		{30 * time.Second, []ContainerRestarts{web(43), {ID: "a", Name: "api", Count: 9}}, "api web "},
		{5 * time.Minute, []ContainerRestarts{web(43), {ID: "a", Name: "api", Count: 9}}, "api web "},
		// The oldest of web's three is ten minutes ago; api came back.
		{10*time.Minute + 10*time.Second, []ContainerRestarts{web(43), {ID: "a", Name: "api"}}, ""},
		{11 * time.Minute, []ContainerRestarts{web(46)}, "web "},
		// Stopped, and started again.
		{12 * time.Minute, nil, ""},
		{13 * time.Minute, []ContainerRestarts{web(46)}, ""},
	} {
		if got := names(step.after, step.list...); got != step.want {
			t.Errorf("step %d: the containers %q keep restarting, want %q", i, got, step.want)
		}
	}
	many := make([]ContainerRestarts, protocol.MaxRestartingContainers+3)
	for i := range many {
		many[i] = ContainerRestarts{ID: string(rune('A' + i)), Name: "c"}
	}
	r.observe(many, now)
	for i := range many {
		many[i].Count = 5
	}
	if n := len(r.observe(many, now)); n != protocol.MaxRestartingContainers {
		t.Errorf("a report names %d containers", n)
	}
}
