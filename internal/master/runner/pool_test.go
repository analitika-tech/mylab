package runner

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/analitika-tech/mylab/internal/master/apperr"
)

// ErrUnavailable is the API's 503 runner_unavailable (DESIGN §6.7).
func TestErrUnavailable(t *testing.T) {
	e, ok := errors.AsType[*apperr.Error](ErrUnavailable)
	if !ok || e.Kind != apperr.Unavailable || e.Code != "runner_unavailable" {
		t.Errorf("ErrUnavailable = %#v, want the %s error runner_unavailable", ErrUnavailable, apperr.Unavailable)
	}
}

// The projects of the pool's tests.
const projectA, projectB, projectC = "project-a", "project-b", "project-c"

// waitFor waits until p has n waiters.
func waitFor(t *testing.T, p *pool, n int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if got := p.waiting(); got == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the pool has %d waiters, want %d", p.waiting(), n)
		}
	}
}

type acquired struct {
	uid int
	err error
}

// goAcquire acquires a uid of p for a run of the project in the background.
func goAcquire(ctx context.Context, p *pool, projectID string) <-chan acquired {
	c := make(chan acquired, 1)
	go func() {
		uid, err := p.acquire(ctx, projectID)
		c <- acquired{uid, err}
	}()
	return c
}

func TestPool(t *testing.T) {
	p := newPool([]int{1, 2})
	for _, want := range []int{1, 2} {
		if uid, err := p.acquire(t.Context(), projectA); uid != want || err != nil {
			t.Fatalf("acquire = %d, %v; want %d", uid, err, want)
		}
	}
	// A project's runs that wait get the uids in the order that they asked.
	first := goAcquire(t.Context(), p, projectA)
	waitFor(t, p, 1)
	second := goAcquire(t.Context(), p, projectA)
	waitFor(t, p, 2)
	p.release(2)
	if got := <-first; got != (acquired{uid: 2}) {
		t.Errorf("the first waiter got %+v, want uid 2", got)
	}
	p.release(1)
	if got := <-second; got != (acquired{uid: 1}) {
		t.Errorf("the second waiter got %+v, want uid 1", got)
	}
	// A free uid waits for the next run, the one free the longest first.
	p.release(1)
	p.release(2)
	if uid, err := p.acquire(t.Context(), projectB); uid != 1 || err != nil {
		t.Errorf("acquire = %d, %v; want 1", uid, err)
	}
	if err := p.available(); err != nil {
		t.Errorf("available = %v", err)
	}
}

// The uids go to the projects whose runs wait in turn, round-robin (#231):
// a project with many runs waiting, which asked first, gets one uid, then
// each other project that waits gets one, before its second; a project
// whose runs ran out leaves the turns, and a project's run that asks later
// waits behind its project's others.
func TestPoolTakesTurns(t *testing.T) {
	p := newPool([]int{1})
	if _, err := p.acquire(t.Context(), projectA); err != nil {
		t.Fatal(err)
	}
	type waiter struct {
		name string
		c    <-chan acquired
	}
	var waiters []waiter
	ask := func(name, projectID string) {
		waiters = append(waiters, waiter{name, goAcquire(t.Context(), p, projectID)})
		waitFor(t, p, len(waiters))
	}
	// A asks 3 times, B twice, then C once.
	for _, w := range []struct{ name, project string }{
		{"a1", projectA}, {"a2", projectA}, {"a3", projectA}, {"b1", projectB}, {"b2", projectB}, {"c1", projectC},
	} {
		ask(w.name, w.project)
	}
	var order []string
	for len(order) < len(waiters) {
		p.release(1)
		got := ""
		for ; got == ""; time.Sleep(time.Millisecond) {
			for _, w := range waiters {
				select {
				case a := <-w.c:
					if a != (acquired{uid: 1}) {
						t.Errorf("%s got %+v, want uid 1", w.name, a)
					}
					got = w.name
				default:
				}
			}
		}
		order = append(order, got)
		if got == "a2" {
			// A's fourth run waits behind its third, and B's turn comes
			// first.
			waiters = append(waiters, waiter{"a4", goAcquire(t.Context(), p, projectA)})
			waitFor(t, p, len(waiters)-len(order))
		}
	}
	if want := []string{"a1", "b1", "c1", "a2", "b2", "a3", "a4"}; !slices.Equal(order, want) {
		t.Errorf("the runs got the uid in the order %q, want %q", order, want)
	}
	if len(p.turns) != 0 || len(p.queues) != 0 {
		t.Errorf("the turns %q and the queues %v, want none once no run waits", p.turns, p.queues)
	}
}

// A run whose context is done stops waiting, and the uid goes to the next;
// a project whose last run stops waiting leaves the turns.
func TestPoolCancel(t *testing.T) {
	p := newPool([]int{1})
	if _, err := p.acquire(t.Context(), projectA); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("the run was deleted")
	ctx, cancel := context.WithCancelCause(t.Context())
	cancelled := goAcquire(ctx, p, projectB)
	waitFor(t, p, 1)
	next := goAcquire(t.Context(), p, projectA)
	waitFor(t, p, 2)
	cancel(cause)
	if got := <-cancelled; got.err != cause { //nolint:errorlint // the cause itself.
		t.Errorf("the cancelled waiter got %+v, want the cause", got)
	}
	waitFor(t, p, 1)
	p.mu.Lock()
	turns := slices.Clone(p.turns)
	p.mu.Unlock()
	if !slices.Equal(turns, []string{projectA}) {
		t.Errorf("the turns are %q, want A's alone", turns)
	}
	p.release(1)
	if got := <-next; got != (acquired{uid: 1}) {
		t.Errorf("the next waiter got %+v, want uid 1", got)
	}
}

// A uid that comes as the run's wait ends goes to the next run.
func TestPoolCancelAfterGrant(t *testing.T) {
	p := newPool([]int{1})
	if _, err := p.acquire(t.Context(), projectA); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancelled := goAcquire(ctx, p, projectA)
	waitFor(t, p, 1)

	// The waiter sees its context done, and waits for the lock, as the
	// uid comes.
	p.mu.Lock()
	cancel()
	time.Sleep(50 * time.Millisecond)
	w := p.queues[projectA][0]
	p.setQueueLocked(projectA, nil)
	w <- grant{uid: 1}
	p.mu.Unlock()

	if got := <-cancelled; !errors.Is(got.err, context.Canceled) {
		t.Errorf("the cancelled waiter got %+v, want context.Canceled", got)
	}
	if uid, err := p.acquire(t.Context(), projectB); uid != 1 || err != nil {
		t.Errorf("acquire = %d, %v; want uid 1, which the cancelled waiter passed on", uid, err)
	}
}

// Once every uid is retired, no run gets one, and those that wait stop.
func TestPoolRetire(t *testing.T) {
	p := newPool([]int{1, 2})
	p.retire(1)
	if uid, err := p.acquire(t.Context(), projectA); uid != 2 || err != nil {
		t.Fatalf("acquire = %d, %v; want 2, the uid that isn't retired", uid, err)
	}
	waiting := goAcquire(t.Context(), p, projectA)
	other := goAcquire(t.Context(), p, projectB)
	waitFor(t, p, 2)
	p.retire(1) // twice
	select {
	case got := <-waiting:
		t.Fatalf("the waiter got %+v while a uid is in service", got)
	case <-time.After(10 * time.Millisecond):
	}
	p.retire(2)
	for _, c := range []<-chan acquired{waiting, other} {
		if got := <-c; got.err != ErrUnavailable { //nolint:errorlint // the error itself.
			t.Errorf("a waiter got %+v, want ErrUnavailable", got)
		}
	}
	if _, err := p.acquire(t.Context(), projectA); err != ErrUnavailable { //nolint:errorlint // the error itself.
		t.Errorf("acquire = %v, want ErrUnavailable", err)
	}
	if err := p.available(); err != ErrUnavailable { //nolint:errorlint // the error itself.
		t.Errorf("available = %v, want ErrUnavailable", err)
	}
	if !p.has(1) || !p.has(2) || p.has(3) {
		t.Error("has doesn't report the pool's uids, retired or not")
	}
	if !slices.Equal(p.free, []int{}) && p.free != nil {
		t.Errorf("free = %v, want no uid", p.free)
	}
}

// Once the pool is closed, the runs that wait stop, and no run gets a uid.
func TestPoolClose(t *testing.T) {
	p := newPool([]int{1})
	if _, err := p.acquire(t.Context(), projectA); err != nil {
		t.Fatal(err)
	}
	waiting := goAcquire(t.Context(), p, projectA)
	waitFor(t, p, 1)
	p.close()
	if got := <-waiting; got.err != ErrShuttingDown { //nolint:errorlint // the error itself.
		t.Errorf("the waiter got %+v, want ErrShuttingDown", got)
	}
	p.release(1)
	if _, err := p.acquire(t.Context(), projectA); err != ErrShuttingDown { //nolint:errorlint // the error itself.
		t.Errorf("acquire = %v, want ErrShuttingDown", err)
	}
	if err := p.available(); err != ErrShuttingDown { //nolint:errorlint // the error itself.
		t.Errorf("available = %v, want ErrShuttingDown", err)
	}
}
