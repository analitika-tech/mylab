package gitops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/gitops/gitfetch"
	"github.com/analitika-tech/myLab/internal/master/lifecycle"
	"github.com/analitika-tech/myLab/internal/master/pats"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
)

// SyncResult is how a sync of a repository went.
type SyncResult struct {
	RepositoryID string
	// Trigger is what asked for it: TriggerWebhook, TriggerPoll,
	// TriggerUser or TriggerBinding.
	Trigger string
	// Commit is the branch's head that it saw, or "" when it didn't get
	// that far.
	Commit string
	// Unchanged reports whether the head was the one that every binding
	// had seen: nothing was fetched.
	Unchanged bool
	// ErrorCode and Error say why it failed, or are "": gitfetch's codes.
	ErrorCode string
	Error     string
	// Bindings are what it did for each binding of the repository.
	Bindings  []BindingResult
	StartedAt time.Time
	EndedAt   time.Time
}

// OK reports whether the sync succeeded.
func (r SyncResult) OK() bool { return r.ErrorCode == "" }

// BindingResult is what a sync did for a binding.
type BindingResult struct {
	BindingID string
	Kind      string
	ProjectID string
	// Status is the binding's status after the sync.
	Status string
	// Added, Changed and Removed count its files that the sync found so.
	Added, Changed, Removed int
	// Error says why the sync failed for it, or is "".
	Error string
}

// The defaults of the syncer.
const (
	defaultConcurrency = 4
	defaultTick        = 5 * time.Second
	// dueBatch bounds the repositories that one look at the due ones
	// starts.
	dueBatch = 32
)

// syncer runs the syncs: a periodic job starts the due ones, each in a
// goroutine of its own, a few at once, never two of one repository.
type syncer struct {
	s        *Service
	periodic *lifecycle.Periodic
	slots    chan struct{}

	// recheck asks the next run to check every binding's user.
	recheck atomic.Bool

	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	running map[string]bool
	// waiters wait for the next sync of a repository that starts.
	waiters map[string][]chan SyncResult
}

func newSyncer(s *Service) *syncer {
	n := s.cfg.Concurrency
	if n <= 0 {
		n = defaultConcurrency
	}
	tick := s.cfg.Tick
	if tick <= 0 {
		tick = defaultTick
	}
	y := &syncer{s: s, slots: make(chan struct{}, n), running: map[string]bool{}, waiters: map[string][]chan SyncResult{}}
	y.periodic = lifecycle.NewPeriodic(s.Log, "git syncs", tick, y.dispatch)
	return y
}

// Syncer returns the component that runs the syncs, which the master
// starts once the database and the keys are ready.
func (s *Service) Syncer() lifecycle.Component { return s.syncer }

// Start starts the syncs.
func (y *syncer) Start(ctx context.Context) error {
	y.mu.Lock()
	y.ctx, y.cancel = context.WithCancel(context.WithoutCancel(ctx))
	y.mu.Unlock()
	y.recheck.Store(true)
	return y.periodic.Start(ctx)
}

// Stop stops starting syncs, cancels the running ones, and waits for them.
func (y *syncer) Stop(ctx context.Context) error {
	err := y.periodic.Stop(ctx)
	y.mu.Lock()
	cancel := y.cancel
	y.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	done := make(chan struct{})
	go func() { y.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		return errors.Join(err, ctx.Err())
	}
	return err
}

func (y *syncer) wake() { y.periodic.Wake() }

// checkPermissionsSoon has the next run check every binding's user: rbac's
// invalidation hook, after any change of roles or grants.
func (y *syncer) checkPermissionsSoon() {
	y.recheck.Store(true)
	y.wake()
}

// dispatch checks the bindings' users when asked, and starts the due
// syncs that have a slot.
func (y *syncer) dispatch(ctx context.Context) error {
	if y.recheck.Swap(false) {
		if err := y.s.checkPermissions(ctx); err != nil {
			y.recheck.Store(true)
			return err
		}
	}
	due, err := y.s.DB.Read().ListDueGitRepositories(ctx, queries.ListDueGitRepositoriesParams{
		Now: ptr(store.TimeToDB(y.s.now())), RowLimit: dueBatch,
	})
	if err != nil {
		return fmt.Errorf("gitops: list the due repositories: %w", err)
	}
	for _, id := range due {
		y.mu.Lock()
		if y.running[id] || y.ctx == nil || y.ctx.Err() != nil {
			y.mu.Unlock()
			continue
		}
		select {
		case y.slots <- struct{}{}:
		default:
			y.mu.Unlock()
			return nil
		}
		y.running[id] = true
		syncCtx := y.ctx
		y.wg.Add(1)
		y.mu.Unlock()
		go y.run(syncCtx, id)
	}
	return nil
}

// run runs a sync of the repository, and hands its result to the waiters
// that were there when it started.
func (y *syncer) run(ctx context.Context, id string) {
	defer y.wg.Done()
	var waiters []chan SyncResult
	defer func() {
		y.mu.Lock()
		delete(y.running, id)
		y.mu.Unlock()
		<-y.slots
		// Another sync may have been asked for meanwhile.
		y.wake()
	}()
	row, trigger, err := y.s.claim(ctx, id)
	y.mu.Lock()
	waiters, y.waiters[id] = y.waiters[id], nil
	y.mu.Unlock()
	if err != nil {
		if !apperr.Is(err, apperr.NotFound) && ctx.Err() == nil {
			y.s.Log.Error("can't start a git sync", "repository_id", id, "error", err.Error())
		}
		for _, w := range waiters {
			close(w)
		}
		return
	}
	res := y.s.sync(ctx, row, trigger)
	for _, w := range waiters {
		w <- res
		close(w)
	}
}

// claim takes the repository's waiting sync, and returns the repository
// and what asked for the sync: TriggerPoll when nothing did.
func (s *Service) claim(ctx context.Context, id string) (queries.GitRepository, string, error) {
	var (
		row     queries.GitRepository
		trigger = TriggerPoll
	)
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		old, err := q.GetGitRepository(ctx, id)
		if err != nil {
			return repositoryErrors.Translate(err)
		}
		if old.SyncTrigger != nil {
			trigger = *old.SyncTrigger
		}
		row, err = q.ClaimGitSync(ctx, queries.ClaimGitSyncParams{ID: id, Now: store.TimeToDB(s.now())})
		return err
	})
	return row, trigger, err
}

// Sync asks for a sync of the repository and waits for it, under
// git_repositories.manage. A sync that runs already is followed by another,
// which sees what came since it started.
func (s *Service) Sync(ctx context.Context, id string) (SyncResult, error) {
	if err := s.RBAC.CheckPlatform(ctx, rbac.GitRepositoriesManage); err != nil {
		return SyncResult{}, err
	}
	return s.syncAndWait(ctx, id)
}

// SyncBinding syncs the repository of the target's binding, as Sync does,
// for whoever may set up the binding.
func (s *Service) SyncBinding(ctx context.Context, t Target) (SyncResult, error) {
	if err := s.checkManage(ctx, t); err != nil {
		return SyncResult{}, err
	}
	b, err := s.DB.Read().GetGitBindingOf(ctx, queries.GetGitBindingOfParams{Kind: t.Kind, ProjectID: t.nullProject()})
	if err != nil {
		return SyncResult{}, bindingErrors.Translate(err)
	}
	return s.syncAndWait(ctx, b.RepositoryID)
}

func (s *Service) syncAndWait(ctx context.Context, id string) (SyncResult, error) {
	w := make(chan SyncResult, 1)
	s.syncer.mu.Lock()
	s.syncer.waiters[id] = append(s.syncer.waiters[id], w)
	s.syncer.mu.Unlock()
	var n int64
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		var err error
		n, err = q.RequestGitSync(ctx, queries.RequestGitSyncParams{
			ID: id, Now: ptr(store.TimeToDB(s.now())), Trigger: ptr(TriggerUser),
		})
		return err
	})
	if err == nil && n == 0 {
		err = ErrRepositoryNotFound
	}
	if err != nil {
		s.syncer.forget(id, w)
		return SyncResult{}, fmt.Errorf("gitops: ask for a sync of %s: %w", id, err)
	}
	s.syncer.wake()
	select {
	case res, ok := <-w:
		if !ok {
			return SyncResult{}, ErrRepositoryNotFound
		}
		return res, nil
	case <-ctx.Done():
		s.syncer.forget(id, w)
		return SyncResult{}, ctx.Err()
	}
}

func (y *syncer) forget(id string, w chan SyncResult) {
	y.mu.Lock()
	defer y.mu.Unlock()
	y.waiters[id] = slices.DeleteFunc(y.waiters[id], func(c chan SyncResult) bool { return c == w })
}

// sync syncs the repository: it pauses the bindings whose users lost a
// permission, fetches the others' folders when the head moved or one of
// them hasn't seen it, records each one's files, and hands what changed to
// the handlers. One binding's failure doesn't stop the others.
func (s *Service) sync(ctx context.Context, row queries.GitRepository, trigger string) SyncResult {
	res := SyncResult{RepositoryID: row.ID, Trigger: trigger, StartedAt: s.now()}
	bindings, err := s.DB.Read().ListGitBindingsToSync(ctx, row.ID)
	if err != nil {
		return s.internalFailure(ctx, row, res, err)
	}
	var active []queries.GitBinding
	for _, b := range bindings {
		ok, err := s.checkBindingUser(ctx, b)
		if err != nil {
			return s.internalFailure(ctx, row, res, err)
		}
		if !ok {
			res.Bindings = append(res.Bindings, BindingResult{BindingID: b.ID, Kind: b.Kind,
				ProjectID: deref(b.ProjectID), Status: StatusPaused})
			continue
		}
		active = append(active, b)
	}

	ep, err := gitfetch.ParseURL(row.Url)
	if err != nil {
		return s.internalFailure(ctx, row, res, fmt.Errorf("gitops: read the stored URL %q: %w", row.Url, err))
	}
	creds, err := s.credentials(ctx, row)
	if err != nil {
		return s.internalFailure(ctx, row, res, err)
	}
	defer creds.Token.Wipe()
	pinned, err := parseHostKey(row.HostKey)
	if err != nil {
		return s.internalFailure(ctx, row, res, err)
	}
	req := gitfetch.Request{
		Endpoint: ep, Branch: row.Branch, Credentials: creds, HostKey: pinned, HeadOnly: len(active) == 0,
	}
	known := deref(row.LastCommit)
	for _, b := range active {
		req.Folders = append(req.Folders, b.Path)
		if deref(b.LastCommit) != known {
			known = ""
		}
	}
	req.Known = known
	fetched, ferr := s.fetcher.Fetch(ctx, req)
	if ctx.Err() != nil {
		// The master stops: the sync runs again after it starts.
		_ = s.DB.WriteTx(context.WithoutCancel(ctx), func(ctx context.Context, q *queries.Queries) error {
			_, err := q.RequestGitSync(ctx, queries.RequestGitSyncParams{
				ID: row.ID, Now: ptr(store.TimeToDB(s.now())), Trigger: &trigger,
			})
			return err
		})
		res.ErrorCode, res.Error = gitfetch.CodeTimeout, "the master stopped during the sync"
		return res
	}
	if err := s.recordHostKey(ctx, row, fetched.HostKey, ferr); err != nil {
		return s.internalFailure(ctx, row, res, err)
	}
	res.Commit = fetched.Commit
	if ferr != nil {
		e, ok := gitfetch.AsError(ferr)
		if !ok {
			return s.internalFailure(ctx, row, res, ferr)
		}
		if e.Code != gitfetch.CodeHostKeyChanged {
			s.Log.Warn("a git sync failed", "repository_id", row.ID, "code", e.Code, "error", ferr.Error())
		}
		res.ErrorCode, res.Error = e.Code, e.Message
		for _, b := range active {
			res.Bindings = append(res.Bindings, BindingResult{BindingID: b.ID, Kind: b.Kind,
				ProjectID: deref(b.ProjectID), Status: StatusError, Error: e.Message})
		}
		return s.finish(ctx, row, res, active)
	}
	res.Unchanged = fetched.Unchanged
	synced := SyncedCommit{Commit: fetched.Commit, Subject: fetched.Subject, CommittedAt: fetched.CommittedAt}
	for _, b := range active {
		res.Bindings = append(res.Bindings, s.syncBinding(ctx, b, synced, fetched))
	}
	return s.finish(ctx, row, res, active)
}

// internalFailure records a sync that the master itself couldn't run.
func (s *Service) internalFailure(ctx context.Context, row queries.GitRepository, res SyncResult, err error) SyncResult {
	s.Log.Error("a git sync failed", "repository_id", row.ID, "error", err.Error())
	res.ErrorCode, res.Error = "internal_error", "the master couldn't run the sync: its log says why"
	return s.finish(ctx, row, res, nil)
}

// checkBindingUser pauses the binding when the personal access token that
// created or last resumed it is revoked or expired (LATER-01), or when its
// user lost the permission that it needs, and reports whether it may sync.
func (s *Service) checkBindingUser(ctx context.Context, b queries.GitBinding) (bool, error) {
	if b.PatID != nil {
		ended, err := pats.Ended(ctx, s.DB.Read(), *b.PatID, s.now())
		if err != nil {
			return false, err
		}
		if ended != "" {
			return false, s.pauseAutomatically(ctx, b, pats.Stopped(ended), "")
		}
	}
	ok, reason, err := s.userHolds(ctx, b)
	if err != nil || ok {
		return ok, err
	}
	return false, s.pauseAutomatically(ctx, b, reason, required(b.Kind))
}

// checkPermissions pauses every binding whose user lost the permission that
// it needs.
func (s *Service) checkPermissions(ctx context.Context) error {
	rows, err := s.DB.Read().ListGitBindings(ctx, nil)
	if err != nil {
		return fmt.Errorf("gitops: list the bindings: %w", err)
	}
	for _, b := range rows {
		if b.Status == StatusPaused {
			continue
		}
		if _, err := s.checkBindingUser(ctx, b); err != nil {
			return err
		}
	}
	return nil
}

// pauseAutomatically pauses the binding, as the master, for the reason:
// its user lost the permission perm, or, with "", the personal access
// token that set it up ended.
func (s *Service) pauseAutomatically(ctx context.Context, b queries.GitBinding, reason string, perm rbac.Permission) error {
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		now, err := q.GetGitBinding(ctx, b.ID)
		if err != nil || now.Status == StatusPaused {
			return nil
		}
		var paused *string
		details := audit.Details{"kind": b.Kind, "repository_id": b.RepositoryID, "path": b.Path,
			"reason": reason, "automatic": true}
		if perm != "" {
			paused, details["permission"] = new(string(perm)), string(perm)
		}
		if _, err := q.PauseGitBinding(ctx, queries.PauseGitBindingParams{
			ID: b.ID, PausedReason: &reason, PausedPermission: paused, UpdatedAt: store.TimeToDB(s.now()),
		}); err != nil {
			return err
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.GitBindingPaused, Actor: audit.System, ProjectID: deref(b.ProjectID),
			TargetType: BindingTarget, TargetID: b.ID, Details: details,
		})
	})
	if err != nil {
		return fmt.Errorf("gitops: pause the binding %s: %w", b.ID, err)
	}
	return nil
}

// recordHostKey pins the host key that the first sync saw, or records
// another one as pending.
func (s *Service) recordHostKey(ctx context.Context, row queries.GitRepository, presented ssh.PublicKey, ferr error) error {
	e, failed := gitfetch.AsError(ferr)
	switch {
	case failed && e.Code == gitfetch.CodeHostKeyChanged && e.Presented != nil:
		key := hostKeyOf(e.Presented)
		return s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			n, err := q.SetGitPendingHostKey(ctx, queries.SetGitPendingHostKeyParams{
				ID: row.ID, PendingHostKey: &key.PublicKey, PendingHostKeyAt: ptr(store.TimeToDB(s.now())),
			})
			if err != nil || n == 0 {
				return err
			}
			return s.Audit.Record(ctx, q, audit.Event{
				Action: audit.GitHostKeyRecorded, Actor: audit.System, TargetType: RepositoryTarget, TargetID: row.ID,
				Details: audit.Details{"name": row.Name, "fingerprint": key.Fingerprint},
			})
		})
	case !failed && row.HostKey == nil && presented != nil:
		key := hostKeyOf(presented)
		return s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			if err := q.PinGitHostKey(ctx, queries.PinGitHostKeyParams{ID: row.ID, HostKey: &key.PublicKey}); err != nil {
				return err
			}
			return s.Audit.Record(ctx, q, audit.Event{
				Action: audit.GitHostKeyAccepted, Actor: audit.System, TargetType: RepositoryTarget, TargetID: row.ID,
				Details: audit.Details{"name": row.Name, "fingerprint": key.Fingerprint, "first_use": true},
			})
		})
	}
	return nil
}

// syncBinding records the binding's files at the fetched commit, and hands
// what changed to the handlers of its kind.
func (s *Service) syncBinding(ctx context.Context, b queries.GitBinding, c SyncedCommit, fetched gitfetch.Result) BindingResult {
	br := BindingResult{BindingID: b.ID, Kind: b.Kind, ProjectID: deref(b.ProjectID)}
	fail := func(msg string) BindingResult {
		br.Status, br.Error = StatusError, msg
		if err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			return q.SetGitBindingError(ctx, queries.SetGitBindingErrorParams{
				ID: b.ID, LastError: ptr(truncate(msg, 1024)), UpdatedAt: store.TimeToDB(s.now()),
			})
		}); err != nil {
			s.Log.Error("can't record a binding's sync", "binding_id", b.ID, "error", err.Error())
		}
		return br
	}
	if fetched.Unchanged {
		// Every binding saw the head: one that failed for the fetch is
		// good again.
		if err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
			return q.ClearGitBindingError(ctx, queries.ClearGitBindingErrorParams{ID: b.ID, UpdatedAt: store.TimeToDB(s.now())})
		}); err != nil {
			s.Log.Error("can't record a binding's sync", "binding_id", b.ID, "error", err.Error())
		}
		br.Status = StatusOK
		return br
	}
	// A folder that the head doesn't have holds no files: git keeps no empty
	// folder, so the push that removed its last file removed it too. The
	// handlers see every file gone, and mark what came from them missing.
	gone := slices.Contains(fetched.Missing, b.Path)
	files := make(map[string]gitfetch.File)
	for _, f := range fetched.Files {
		if strings.HasPrefix(f.Path, b.Path) {
			files[f.Path] = f
		}
	}
	var (
		problems []Problem
		changes  Changes
	)
	if gone {
		problems = append(problems, Problem{Path: b.Path,
			Message: "the folder isn't in the branch's head: the binding reads no file, and what came from its files is marked missing"})
	}
	for _, sk := range fetched.Skipped {
		if strings.HasPrefix(sk.Path, b.Path) {
			problems = append(problems, Problem{Path: sk.Path, Message: skippedMessage(sk)})
			changes.Skipped = append(changes.Skipped, sk.Path)
		}
	}
	old, err := s.DB.Read().AllGitBindingFiles(ctx, b.ID)
	if err != nil {
		s.Log.Error("can't read a binding's files", "binding_id", b.ID, "error", err.Error())
		return fail("the master couldn't read the binding's files: its log says why")
	}
	seen := map[string]bool{}
	for _, o := range old {
		seen[o.Path] = true
		f, ok := files[o.Path]
		switch {
		case !ok:
			changes.Removed = append(changes.Removed, o.Path)
		case f.Hash != o.Hash:
			changes.Changed = append(changes.Changed, f)
		}
	}
	for _, f := range fetched.Files {
		if _, ok := files[f.Path]; !ok {
			continue
		}
		changes.Files = append(changes.Files, f)
		if !seen[f.Path] {
			changes.Added = append(changes.Added, f)
		}
	}
	br.Added, br.Changed, br.Removed = len(changes.Added), len(changes.Changed), len(changes.Removed)

	// The token that set the binding up may have ended during the fetch
	// (LATER-01): its files are recorded, and nothing is applied.
	if b.PatID != nil {
		ended, err := pats.Ended(ctx, s.DB.Read(), *b.PatID, s.now())
		if err != nil {
			s.Log.Error("can't check a binding's token", "binding_id", b.ID, "error", err.Error())
			return fail("the master couldn't check the binding's token: its log says why")
		}
		if ended != "" {
			if err := s.pauseAutomatically(ctx, b, pats.Stopped(ended), ""); err != nil {
				s.Log.Error("can't pause a binding", "binding_id", b.ID, "error", err.Error())
			}
			br.Status = StatusPaused
			return br
		}
	}
	bound := bindingOf(b)
	for _, h := range s.handlersOf(b.Kind) {
		ps, err := h.Apply(ctx, bound, c, changes)
		if err != nil {
			s.Log.Error("a binding's handler failed", "binding_id", b.ID, "error", err.Error())
			return fail("the master couldn't apply the binding's files: its log says why")
		}
		problems = append(problems, ps...)
	}

	now := store.TimeToDB(s.now())
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		for _, f := range slices.Concat(changes.Added, changes.Changed) {
			if err := q.UpsertGitBindingFile(ctx, queries.UpsertGitBindingFileParams{
				BindingID: b.ID, Path: f.Path, Hash: f.Hash, Size: f.Size, CommitID: c.Commit, ChangedAt: now,
			}); err != nil {
				return err
			}
		}
		for _, p := range changes.Removed {
			if err := q.DeleteGitBindingFile(ctx, queries.DeleteGitBindingFileParams{BindingID: b.ID, Path: p}); err != nil {
				return err
			}
		}
		// A binding that a reread asked to read again meanwhile (GIT-02)
		// keeps its last commit empty, so that the next sync reads it.
		return q.SetGitBindingSynced(ctx, queries.SetGitBindingSyncedParams{
			ID: b.ID, LastCommit: &c.Commit, LastSyncedAt: &now, Problems: problemsJSON(problems),
			FileCount: int64(len(files)), SeenUpdatedAt: b.UpdatedAt,
		})
	})
	if err != nil {
		s.Log.Error("can't record a binding's sync", "binding_id", b.ID, "error", err.Error())
		return fail("the master couldn't record the binding's files: its log says why")
	}
	br.Status = StatusOK
	return br
}

func skippedMessage(sk gitfetch.Skipped) string {
	switch sk.Reason {
	case gitfetch.SkippedSymlink:
		return "a symbolic link, which isn't read"
	case gitfetch.SkippedSubmodule:
		return "a submodule, which isn't read"
	case gitfetch.SkippedTooLarge:
		return fmt.Sprintf("%d bytes, over the limit of %d bytes a file, so it isn't read", sk.Size, gitfetch.DefaultLimits.FileBytes)
	}
	return "not read"
}

// finish records how the sync ended, and returns the result with its end:
// on the repository, on the bindings that it failed for, and in the audit
// log, unless it was a poll that found nothing new, or failed as the last
// one did.
func (s *Service) finish(ctx context.Context, row queries.GitRepository, res SyncResult, failed []queries.GitBinding) SyncResult {
	res.EndedAt = s.now()
	commit := row.LastCommit
	if res.OK() && res.Commit != "" {
		commit = &res.Commit
	}
	var code, msg *string
	if !res.OK() {
		code, msg = &res.ErrorCode, ptr(truncate(res.Error, 1024))
	}
	quiet := res.Trigger == TriggerPoll && (res.OK() && res.Unchanged || !res.OK() && deref(row.LastErrorCode) == res.ErrorCode)
	changed := 0
	for _, b := range res.Bindings {
		changed += b.Added + b.Changed + b.Removed
	}
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		if err := q.FinishGitSync(ctx, queries.FinishGitSyncParams{
			ID: row.ID, LastSyncAt: ptr(store.TimeToDB(res.EndedAt)), LastCommit: commit, LastErrorCode: code, LastError: msg,
		}); err != nil {
			return err
		}
		if !res.OK() {
			for _, b := range failed {
				if err := q.SetGitBindingError(ctx, queries.SetGitBindingErrorParams{
					ID: b.ID, LastError: msg, UpdatedAt: store.TimeToDB(res.EndedAt),
				}); err != nil {
					return err
				}
			}
		}
		if quiet {
			return nil
		}
		details := audit.Details{"name": row.Name, "trigger": res.Trigger, "result": "ok", "changed": changed}
		if res.Commit != "" {
			details["commit"] = res.Commit
		}
		outcome := audit.Success
		if !res.OK() {
			details["result"], details["error_code"] = "failed", res.ErrorCode
			outcome = audit.Failed
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.GitRepositorySynced, Actor: audit.System, Outcome: outcome,
			TargetType: RepositoryTarget, TargetID: row.ID, Details: details,
		})
	})
	if err != nil {
		s.Log.Error("can't record a git sync", "repository_id", row.ID, "error", err.Error())
	}
	return res
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
