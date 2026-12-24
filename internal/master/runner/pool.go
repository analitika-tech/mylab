package runner

import (
	"context"
	"slices"
	"sync"
)

// pool hands out the run uids, one run per uid at a time, fairly between
// the projects (#231): while runs wait, each uid that's freed goes to the
// next project in turn that has runs waiting, round-robin, and to that
// project's run that asked first. So a project that keeps many runs
// waiting, such as many jobs of every minute on different playbooks, delays
// another project's run by one run of its own at most, per project that
// waits, rather than by all of its runs. A uid whose cleanup failed is
// retired: out of service until the master restarts.
type pool struct {
	mu sync.Mutex
	// uids are every uid of the pool, retired or not.
	uids []int
	// free are the uids that no run holds, in the order to hand them out:
	// the one free the longest first.
	free []int
	// queues are the runs that wait for a uid, by their projects, each
	// project's in the order that they asked, and turns the projects with
	// runs that wait, in the order of their turns. Runs wait only while no
	// uid is free.
	queues map[string][]chan grant
	turns  []string
	// retired are the uids out of service.
	retired map[int]bool
	closed  bool
}

// grant is what a waiter gets: a uid, or the error that ends its wait.
type grant struct {
	uid int
	err error
}

func newPool(uids []int) *pool {
	return &pool{
		uids: slices.Clone(uids), free: slices.Clone(uids), queues: make(map[string][]chan grant),
		retired: make(map[int]bool),
	}
}

// acquire returns a free uid for a run of the project with the ID, and
// waits for one until ctx is done: in turn with the other projects whose
// runs wait, and behind the project's runs that asked before it. It
// returns ErrShuttingDown once the pool is closed, and ErrUnavailable when
// every uid is retired.
func (p *pool) acquire(ctx context.Context, projectID string) (int, error) {
	p.mu.Lock()
	if err := p.availableLocked(); err != nil {
		p.mu.Unlock()
		return 0, err
	}
	if len(p.free) > 0 {
		uid := p.free[0]
		p.free = p.free[1:]
		p.mu.Unlock()
		return uid, nil
	}
	w := make(chan grant, 1)
	if len(p.queues[projectID]) == 0 {
		p.turns = append(p.turns, projectID)
	}
	p.queues[projectID] = append(p.queues[projectID], w)
	p.mu.Unlock()

	select {
	case g := <-w:
		return g.uid, g.err
	case <-ctx.Done():
	}
	p.mu.Lock()
	if q := p.queues[projectID]; slices.Contains(q, w) {
		p.setQueueLocked(projectID, slices.DeleteFunc(q, func(c chan grant) bool { return c == w }))
		p.mu.Unlock()
		return 0, context.Cause(ctx)
	}
	p.mu.Unlock()
	// The wait ended as a uid came: pass it on.
	if g := <-w; g.err == nil {
		p.release(g.uid)
	}
	return 0, context.Cause(ctx)
}

// release frees uid: the next project in turn gets it, for its run that
// asked first, and goes to the end of the turns if it has more runs
// waiting; or, when no run waits, it waits for the next run.
func (p *pool) release(uid int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.turns) == 0 {
		p.free = append(p.free, uid)
		return
	}
	projectID := p.turns[0]
	p.turns = p.turns[1:]
	q := p.queues[projectID]
	w := q[0]
	if q = q[1:]; len(q) > 0 {
		p.turns = append(p.turns, projectID)
	}
	p.setQueueLocked(projectID, q)
	w <- grant{uid: uid}
}

// setQueueLocked sets the runs that wait of the project with the ID, and
// takes the project out of the turns once none waits.
func (p *pool) setQueueLocked(projectID string, q []chan grant) {
	if len(q) > 0 {
		p.queues[projectID] = q
		return
	}
	delete(p.queues, projectID)
	p.turns = slices.DeleteFunc(p.turns, func(id string) bool { return id == projectID })
}

// waiting returns how many runs wait for a uid.
func (p *pool) waiting() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, q := range p.queues {
		n += len(q)
	}
	return n
}

// retire takes uid out of service. Once every uid is retired, the runs that
// wait for one get ErrUnavailable.
func (p *pool) retire(uid int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.retired[uid] = true
	p.free = slices.DeleteFunc(p.free, func(u int) bool { return u == uid })
	if len(p.retired) == len(p.uids) {
		p.failWaitersLocked(ErrUnavailable)
	}
}

// close ends the waits with ErrShuttingDown, and refuses the runs that ask
// afterwards.
func (p *pool) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.failWaitersLocked(ErrShuttingDown)
}

// available returns the error that acquire would return at once, if any.
func (p *pool) available() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.availableLocked()
}

func (p *pool) availableLocked() error {
	switch {
	case p.closed:
		return ErrShuttingDown
	case len(p.retired) == len(p.uids):
		return ErrUnavailable
	}
	return nil
}

// has reports whether uid is one of the pool's, retired or not.
func (p *pool) has(uid int) bool {
	return slices.Contains(p.uids, uid)
}

func (p *pool) failWaitersLocked(err error) {
	for _, projectID := range p.turns {
		for _, w := range p.queues[projectID] {
			w <- grant{err: err}
		}
	}
	p.queues, p.turns = make(map[string][]chan grant), nil
}
