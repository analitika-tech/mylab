// Package jobs is a project's playbooks on a schedule (RUN-10, P43). A job
// is a saved run with a schedule: at the times that its cron expression
// names, in its time zone, the master starts the run that POST
// …/playbook-runs would start, with the same body and the same checks,
// through playbookruns.Service.Create, on behalf of its owner. Its runs are
// ordinary runs: their output, cancelling, retention, alerts and list work
// as they do for any run.
//
// The owner is the user who created the job, or who last changed or
// resumed it, with the personal access token that they did it with, if
// any: the runs use their permissions as they are at each fire, within
// that token's limits, and a job whose owner no longer holds jobs.manage,
// playbook_runs.execute or a built-in's extra permissions pauses with
// permission_lost, one whose token ended with token_ended (GIT-01's and
// LATER-01's rule). A takeover by another user resumes it.
//
// A job fires once per due time at most, and never twice at once: while a
// run of its playbook is in flight (RUN-09), it waits, and its next time
// is counted once the run starts, so that the times that passed meanwhile
// are skipped, not stacked. Late is fine, double never.
//
// Nothing runs that its owner didn't approve: a job keeps the hash of its
// playbook's content, and its version, as they were when its owner created
// it, chose another playbook for it, or approved its content, and a fire
// whose playbook's content differs, as after a change by someone else or a
// git sync, or an upgrade's change of a built-in, is refused with
// playbook_changed, until someone approves the content as it is: a resume
// or a change that names its hash (approve_content_hash, #231), by a caller
// who may read the playbook. Neither approves anything without it, and a
// resume of a job whose playbook changed is refused until it does. Run now
// runs the playbook as it is, as whoever runs it.
//
// A job runs with the project's variables and servers as they are at each
// fire, as a run that someone starts does: its contract, which the docs
// state (#231). Only its playbook is pinned.
//
// The extra vars are sealed with the project's DEK, as a variable's value,
// since a job must keep them to run again, while a run keeps only their
// keys: only holders of jobs.manage read their values.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/analitika-tech/myLab/internal/master/apperr"
	"github.com/analitika-tech/myLab/internal/master/audit"
	"github.com/analitika-tech/myLab/internal/master/builtins"
	"github.com/analitika-tech/myLab/internal/master/encryption"
	"github.com/analitika-tech/myLab/internal/master/ids"
	"github.com/analitika-tech/myLab/internal/master/pats"
	"github.com/analitika-tech/myLab/internal/master/playbookruns"
	"github.com/analitika-tech/myLab/internal/master/rbac"
	"github.com/analitika-tech/myLab/internal/master/request"
	"github.com/analitika-tech/myLab/internal/master/runner"
	"github.com/analitika-tech/myLab/internal/master/store"
	"github.com/analitika-tech/myLab/internal/master/store/queries"
	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// TargetType is the target type of the audit events about jobs, and of
// their alerts.
const TargetType = "job"

// MaxJobs is how many jobs a project may have.
const MaxJobs = 50

// MaxDescription is the longest description of a job, in bytes.
const MaxDescription = 10000

// The outcomes of a job's fire.
const (
	// Started: the fire started a run.
	Started = "started"
	// Waiting: a run of the same playbook was in flight in the project
	// (RUN-09): the job tries again at the next tick, without moving its
	// next time.
	Waiting = "waiting"
	// Refused: the start refused the run, with its error; the next time
	// moves on.
	Refused = "refused"
)

// Why a job is paused.
const (
	// PausedByUser: someone with jobs.manage paused it.
	PausedByUser = "user"
	// PermissionLost: its owner, at a fire, was no longer an active user
	// who holds jobs.manage, playbook_runs.execute and a built-in's extra
	// permissions in the project.
	PermissionLost = "permission_lost"
	// TokenEnded: the personal access token with which its owner set it
	// up was revoked or expired.
	TokenEnded = "token_ended"
)

// The kinds of a job's playbook.
const (
	KindProject  = "project"
	KindPlatform = "platform"
	KindBuiltin  = "builtin"
)

// The codes of the errors about jobs whose details vary.
const (
	// CodePlaybookHasJobs is the code of the deletion of a playbook that
	// jobs run: its details name them.
	CodePlaybookHasJobs = "playbook_has_jobs"
	// CodeJobChanged is the code of a change of a job that changed
	// meanwhile.
	CodeJobChanged = "job_changed"
	// CodePlaybookChanged is the code of a fire whose playbook's content
	// isn't what the job's owner approved: nothing runs that its owner
	// didn't approve. It's also the conflict of a resume of such a job
	// that approves no content, and of a resume or a change whose
	// approve_content_hash isn't the playbook's content now (#231).
	CodePlaybookChanged = "playbook_changed"
)

// The errors about jobs, besides the start's and the validation errors.
var (
	// ErrNotFound is a job that the project doesn't have.
	ErrNotFound = apperr.New(apperr.NotFound, "job_not_found", "the project has no job with the ID")
	// ErrNameTaken is a name that another job of the project has.
	ErrNameTaken = apperr.New(apperr.Conflict, "job_name_taken", "the project has a job with this name").
			WithDetails(apperr.Detail{Location: "body.name", Message: "is another job's"})
	// ErrLimit is a job beyond MaxJobs of a project.
	ErrLimit = apperr.New(apperr.Conflict, "job_limit_reached",
		fmt.Sprintf("the project has %d jobs, the most: delete one first", MaxJobs))
	// errChanged is a change of a job that someone else changed meanwhile.
	errChanged = apperr.New(apperr.Conflict, CodeJobChanged, "the job changed meanwhile: read it, and try again")
)

// playbookChanged returns the refusal of a fire of a job whose playbook's
// content, with the SHA-256 hash, isn't what its owner approved. Its
// message names the content, so that each change of the playbook records
// job.fire_refused once, and says what approves it: someone who reads the
// change, not a resume by itself (#231).
func playbookChanged(hash string) *apperr.Error {
	return apperr.New(apperr.Conflict, CodePlaybookChanged, "its playbook changed since its owner approved it, to the "+
		"content "+hash+": no run starts until someone who may read the playbook reviews the change, on the job's "+
		"page or with labctl job resume, and approves that content by its hash")
}

// approvalMissing returns the conflict of a resume of a job whose playbook
// changed since it was approved, which approves no content: the caller
// reviews the change, and approves its content now, ref's, by its hash.
func approvalMissing(ref playbookruns.PlaybookRef) error {
	return apperr.New(apperr.Conflict, CodePlaybookChanged, "the job's playbook changed since its owner approved it: "+
		"review the change, then approve its content as it is now by its SHA-256, with approve_content_hash").
		WithDetails(apperr.Detail{Location: "body.approve_content_hash",
			Message: "is missing: the playbook's content is " + ref.ContentHash + " now" + versionNote(ref)})
}

// approvalStale returns the conflict of an approve_content_hash that isn't
// the hash of the playbook's content now, ref's: it changed again.
func approvalStale(ref playbookruns.PlaybookRef) error {
	return apperr.New(apperr.Conflict, CodePlaybookChanged, "approve_content_hash isn't the hash of the playbook's "+
		"content now: it changed since you read it, so review it again, and approve it as it is now").
		WithDetails(apperr.Detail{Location: "body.approve_content_hash",
			Message: "isn't the playbook's content now, which is " + ref.ContentHash + versionNote(ref)})
}

// versionNote returns ", version N" for a saved playbook's version, or ""
// for a built-in's, which has none.
func versionNote(ref playbookruns.PlaybookRef) string {
	if ref.Version == 0 {
		return ""
	}
	return fmt.Sprintf(", version %d", ref.Version)
}

// jobErrors translates the errors of the jobs' queries.
var jobErrors = store.ErrorMap{
	NotFound: ErrNotFound,
	Unique:   map[string]*apperr.Error{"jobs.project_id, jobs.name": ErrNameTaken},
}

// jobName is a job's name: a DNS label, as a server's.
var jobName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidName reports whether name is a job's name, a DNS label.
func ValidName(name string) bool {
	return jobName.MatchString(name)
}

// Runs is what jobs need of the runs, as playbookruns.Service does it.
type Runs interface {
	// Validate runs the start's checks on a run's body, as the caller,
	// without creating a run, and returns the playbook as it is now.
	Validate(ctx context.Context, projectID string, nr playbookruns.NewRun) (playbookruns.PlaybookRef, error)
	// Create starts a run, as the caller.
	Create(ctx context.Context, projectID string, nr playbookruns.NewRun) (playbookruns.Run, error)
}

// Alerts is what jobs tell the alerts (ALR-01), as alerts.Service does it:
// a due job that started no run fires job_not_started, until something
// resolves it. Neither waits.
type Alerts interface {
	// JobNotStarted fires job_not_started for the project's job, with the
	// summary, which gives the reason and the code.
	JobNotStarted(projectID, jobID, jobName, summary string)
	// JobResolved resolves the job's job_not_started: it started a run,
	// someone paused, resumed, changed or deleted it.
	JobResolved(projectID, jobID string)
}

// Keyring seals and opens the jobs' extra vars with the projects' DEKs, as
// encryption.Keyring does.
type Keyring interface {
	Seal(ctx context.Context, f encryption.Field, plaintext []byte) ([]byte, error)
	Open(ctx context.Context, f encryption.Field, ciphertext []byte) (secret.Value, error)
}

// Deps are what the jobs use.
type Deps struct {
	DB       *store.DB
	RBAC     *rbac.Service
	Keyring  Keyring
	Runs     Runs
	Builtins *builtins.Registry
	Audit    *audit.Recorder
	// Alerts, when it's set, hears of the fires that start no run.
	Alerts Alerts
	Log    *slog.Logger
}

// PlaybookRef is a job's playbook: a project's, a platform playbook, or a
// built-in, with its name now, and its content as the job's owner approved
// it.
type PlaybookRef struct {
	// Kind is KindProject, KindPlatform or KindBuiltin, and ID,
	// PlatformID or BuiltinKey names the playbook of the kind.
	Kind                       string
	ID, PlatformID, BuiltinKey string
	Name                       string
	// ContentHash is the SHA-256 of the content that the owner approved,
	// and Version its version, or 0 for a built-in.
	ContentHash string
	Version     int64
}

// Fire is how a job last fired.
type Fire struct {
	At time.Time
	// Outcome is Started, Waiting or Refused.
	Outcome string
	// RunID is the run that it started, or that it waited for, or "".
	RunID string
	// ErrorCode and ErrorMessage are a refusal's.
	ErrorCode, ErrorMessage string
}

// Job is a project's job.
type Job struct {
	ID, ProjectID, Name, Description string
	Playbook                         PlaybookRef
	// ServerIDs are the servers that each run targets, or none for every
	// server of the project at each run.
	ServerIDs []string
	Mode      runner.Mode
	// ExtraVars are the extra vars, a JSON object, for a reader who holds
	// jobs.manage, and nil otherwise, or when there are none. ExtraVarKeys
	// are their top-level keys, sorted, for every reader.
	ExtraVars    []byte
	ExtraVarKeys []string
	// Timeout is each run's, or 0 for MYLAB_RUN_MAX_DURATION at each run.
	Timeout            time.Duration
	Schedule, TimeZone string
	// OwnerID and OwnerEmail are the owner's, on whose behalf the runs
	// start.
	OwnerID, OwnerEmail string
	// PausedAt, PausedBy and PausedReason are set while the job is
	// paused: PausedBy is "" for the master.
	PausedAt     time.Time
	PausedBy     string
	PausedReason string
	// NextRunAt is when it fires next, zero while it's paused, and
	// NextRuns, for a job that's read alone, the PreviewCount next times
	// of its schedule, none while it's paused.
	NextRunAt time.Time
	NextRuns  []time.Time
	// LastFire is how it last fired, or nil before its first fire.
	LastFire             *Fire
	CreatedAt, UpdatedAt time.Time
	CreatedBy, UpdatedBy string
}

// Paused reports whether the job is paused.
func (j Job) Paused() bool { return !j.PausedAt.IsZero() }

// NewJob is a job to create.
type NewJob struct {
	Name, Description string
	// PlaybookID, PlatformPlaybookID or BuiltinKey names its playbook,
	// exactly one, as a run's.
	PlaybookID, PlatformPlaybookID, BuiltinKey string
	ServerIDs                                  []string
	Mode                                       runner.Mode
	// ExtraVars is a JSON object, or nil.
	ExtraVars []byte
	// Timeout is each run's, or 0 for the most.
	Timeout time.Duration
	// Schedule is a cron expression, in TimeZone, UTC when it's "".
	Schedule, TimeZone string
	// Paused creates it paused.
	Paused bool
}

// Update is a change of a job: each field that isn't nil replaces the
// job's. One of PlaybookID, PlatformPlaybookID and BuiltinKey replaces the
// playbook, whichever kind it was. An empty ServerIDs targets every
// server, and an empty ExtraVars, or {}, clears them.
type Update struct {
	Name, Description                          *string
	PlaybookID, PlatformPlaybookID, BuiltinKey *string
	ServerIDs                                  *[]string
	Mode                                       *runner.Mode
	ExtraVars                                  *[]byte
	Timeout                                    *time.Duration
	Schedule, TimeZone                         *string
	// ApproveContentHash, when it isn't "", approves the job's playbook's
	// content with that SHA-256 hash, which must be its content now.
	ApproveContentHash string
}

// Filter selects jobs: the zero Filter selects every one.
type Filter struct {
	PlaybookID, PlatformPlaybookID, BuiltinKey string
	// Paused, when it's set, selects the paused jobs, or those that run.
	Paused *bool
}

// Service creates, changes, lists and fires the jobs. It's one of the
// master's components: Start starts its loop, which fires the jobs that
// are due every 15 s, and Stop stops it. It's safe for concurrent use.
type Service struct {
	Deps
	now    func() time.Time
	cancel context.CancelFunc
	done   chan struct{}
}

// New returns the jobs' service.
func New(d Deps) *Service {
	return &Service{Deps: d, now: time.Now}
}

// body is what a job's runs start with.
type body struct {
	playbookID, platformID, builtin string
	serverIDs                       []string
	mode                            runner.Mode
	extraVars                       []byte
	timeout                         time.Duration
}

// newRun returns the run of the body, of the job with the ID, or of none
// for "".
func (b body) newRun(jobID string) playbookruns.NewRun {
	return playbookruns.NewRun{
		PlaybookID: b.playbookID, PlatformPlaybookID: b.platformID, Builtin: b.builtin, Mode: b.mode,
		ServerIDs: b.serverIDs, ExtraVars: b.extraVars, Timeout: b.timeout, JobID: jobID,
	}
}

// field returns the field of the sealed extra vars of the project's job
// with the ID.
func field(projectID, id string) encryption.Field {
	return encryption.Field{Table: "jobs", Column: "extra_vars", RowID: id, ProjectID: projectID}
}

// invalid returns the validation error about the field at the location.
func invalid(location, problem string) error {
	return apperr.New(apperr.Validation, "validation_failed", "the request is invalid").
		WithDetails(apperr.Detail{Location: location, Message: problem})
}

// checkFields checks a job's own fields: its name, its description and its
// schedule, and returns the schedule.
func checkFields(name, description, spec, zone string) (Schedule, error) {
	var nameErr, descErr error
	if !ValidName(name) {
		nameErr = invalid("body.name", "isn't a DNS label: 1 to 63 lowercase letters, digits and hyphens, which start "+
			"and end with a letter or a digit")
	}
	if len(description) > MaxDescription {
		descErr = invalid("body.description", fmt.Sprintf("is longer than %d bytes", MaxDescription))
	}
	if err := apperr.JoinValidation(nameErr, descErr); err != nil {
		return Schedule{}, err
	}
	return ParseSchedule(spec, zone)
}

// checkManage checks that the caller holds jobs.manage in the project, and
// playbook_runs.execute too, since the job's runs will start as them: before
// the job is looked up, so that a caller without them learns nothing of it.
func (s *Service) checkManage(ctx context.Context, projectID string) error {
	if err := s.RBAC.CheckProject(ctx, rbac.JobsManage, projectID); err != nil {
		return err
	}
	return s.RBAC.CheckProject(ctx, rbac.PlaybookRunsExecute, projectID)
}

// validate runs the start's checks on the body, as the caller, with the
// API's names of the job's fields, and returns the playbook as it is now,
// which the caller approves.
func (s *Service) validate(ctx context.Context, projectID string, b body) (playbookruns.PlaybookRef, error) {
	ref, err := s.Runs.Validate(ctx, projectID, b.newRun(""))
	return ref, relocate(err)
}

// checkRead checks that the caller may read the body's playbook, whose
// content they approve: a project's playbook needs playbooks.read in the
// project, while every signed-in user reads a platform playbook and a
// built-in one (#231).
func (s *Service) checkRead(ctx context.Context, projectID string, b body) error {
	if b.playbookID == "" {
		return nil
	}
	return s.RBAC.CheckProject(ctx, rbac.PlaybooksRead, projectID)
}

// approve checks the approval of the body's playbook as it is now, ref:
// the caller may read it, and hash, when it isn't "", is its content's.
func (s *Service) approve(ctx context.Context, projectID string, b body, ref playbookruns.PlaybookRef, hash string) error {
	if err := s.checkRead(ctx, projectID, b); err != nil {
		return err
	}
	if hash != "" && hash != ref.ContentHash {
		return approvalStale(ref)
	}
	return nil
}

// pin returns the version of the approved playbook for its column: nil for
// a built-in, which has none.
func pin(ref playbookruns.PlaybookRef) *int64 {
	if ref.Version == 0 {
		return nil
	}
	return &ref.Version
}

// relocate returns err with the location of the start's builtin, which a
// job calls builtin_key.
func relocate(err error) error {
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || !slices.ContainsFunc(e.Details, func(d apperr.Detail) bool { return d.Location == "body.builtin" }) {
		return err
	}
	c := *e
	c.Details = slices.Clone(e.Details)
	for i, d := range c.Details {
		if d.Location == "body.builtin" {
			c.Details[i].Location = "body.builtin_key"
		}
	}
	return &c
}

// extraVarKeys returns the top-level keys of extra vars, a JSON object that
// the start's checks passed, sorted, or [] for none.
func extraVarKeys(extraVars []byte) ([]string, error) {
	if len(extraVars) == 0 {
		return []string{}, nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(extraVars, &object); err != nil {
		return nil, invalid("body.extra_vars", "isn't a JSON object")
	}
	return append([]string{}, slices.Sorted(maps.Keys(object))...), nil
}

// noExtraVars reports whether extra vars are none: empty, null or an empty
// object.
func noExtraVars(extraVars []byte) bool {
	if len(extraVars) == 0 {
		return true
	}
	var object map[string]json.RawMessage
	return json.Unmarshal(extraVars, &object) == nil && len(object) == 0
}

// seal returns the extra vars of the project's job with the ID, sealed, or
// nil for none.
func (s *Service) seal(ctx context.Context, projectID, id string, extraVars []byte) ([]byte, error) {
	if len(extraVars) == 0 {
		return nil, nil
	}
	// The keyring reads the project's DEK outside the transaction.
	sealed, err := s.Keyring.Seal(ctx, field(projectID, id), extraVars)
	if err != nil {
		return nil, fmt.Errorf("jobs: seal the extra vars of the job %s: %w", id, err)
	}
	return sealed, nil
}

// open returns the job's extra vars, opened, or the zero Value for none.
// The caller wipes them.
func (s *Service) open(ctx context.Context, row queries.Job) (secret.Value, error) {
	if row.ExtraVars == nil {
		return secret.Value{}, nil
	}
	v, err := s.Keyring.Open(ctx, field(row.ProjectID, row.ID), row.ExtraVars)
	if err != nil {
		return secret.Value{}, fmt.Errorf("jobs: open the extra vars of the job %s: %w", row.ID, err)
	}
	return v, nil
}

// bodyOf returns the body of the job's runs, with its extra vars, opened,
// which the caller wipes.
func (s *Service) bodyOf(ctx context.Context, row queries.Job) (body, secret.Value, error) {
	b := body{
		playbookID: deref(row.PlaybookID), platformID: deref(row.PlatformPlaybookID), builtin: deref(row.BuiltinKey),
		mode: runner.Mode(row.Mode),
	}
	if row.TimeoutSeconds != nil {
		b.timeout = time.Duration(*row.TimeoutSeconds) * time.Second
	}
	if err := json.Unmarshal([]byte(row.ServerIDs), &b.serverIDs); err != nil {
		return body{}, secret.Value{}, fmt.Errorf("jobs: the servers of the job %s: %w", row.ID, err)
	}
	if len(b.serverIDs) == 0 {
		b.serverIDs = nil
	}
	v, err := s.open(ctx, row)
	if err != nil {
		return body{}, secret.Value{}, err
	}
	if row.ExtraVars != nil {
		b.extraVars = v.Reveal()
	}
	return b, v, nil
}

// Create creates a job in the project with the ID, and returns it. The
// caller needs jobs.manage in the project, and the start's checks run on
// its body as on a run of theirs (playbook_runs.execute, a built-in's extra
// permissions, the playbook, the servers, the inputs and the variables),
// with their errors, but the runner, a run in progress and a pending host
// key, which are about the moment of a run. Its name is a DNS label,
// unique in the project (ErrNameTaken), its schedule a cron expression
// (CodeScheduleInvalid) in an IANA time zone (CodeTimeZoneInvalid), and a
// project has MaxJobs at most (ErrLimit). The caller becomes its owner,
// with the personal access token they used, if any, and approves its
// playbook as it is, which they must be able to read: playbooks.read, for
// a project's playbook. In one transaction, it stores the job, its extra
// vars sealed, and records job.created, without their values.
func (s *Service) Create(ctx context.Context, projectID string, nj NewJob) (Job, error) {
	if err := s.checkManage(ctx, projectID); err != nil {
		return Job{}, err
	}
	// Its creator approves its playbook as it is: one that they may read.
	if err := s.checkRead(ctx, projectID, body{playbookID: nj.PlaybookID}); err != nil {
		return Job{}, err
	}
	sched, err := checkFields(nj.Name, nj.Description, nj.Schedule, nj.TimeZone)
	if err != nil {
		return Job{}, err
	}
	if nj.Mode == "" {
		nj.Mode = runner.ModeRun
	}
	if noExtraVars(nj.ExtraVars) {
		nj.ExtraVars = nil
	}
	b := body{
		playbookID: nj.PlaybookID, platformID: nj.PlatformPlaybookID, builtin: nj.BuiltinKey, serverIDs: nj.ServerIDs,
		mode: nj.Mode, extraVars: nj.ExtraVars, timeout: nj.Timeout,
	}
	ref, err := s.validate(ctx, projectID, b)
	if err != nil {
		return Job{}, err
	}
	keys, err := extraVarKeys(nj.ExtraVars)
	if err != nil {
		return Job{}, err
	}
	id := ids.New()
	sealed, err := s.seal(ctx, projectID, id, nj.ExtraVars)
	if err != nil {
		return Job{}, err
	}
	caller := request.FromContext(ctx).Principal
	now := s.now()
	params := queries.CreateJobParams{
		ID: id, ProjectID: projectID, Name: nj.Name, Description: nj.Description,
		PlaybookID: nonEmpty(b.playbookID), PlatformPlaybookID: nonEmpty(b.platformID), BuiltinKey: nonEmpty(b.builtin),
		PlaybookContentHash: ref.ContentHash, PlaybookVersion: pin(ref),
		ServerIDs: jsonOf(b.serverIDs), Mode: string(b.mode), ExtraVars: sealed, ExtraVarKeys: jsonOf(keys),
		TimeoutSeconds: seconds(b.timeout), Schedule: sched.Spec, TimeZone: sched.Location.String(),
		OwnerID: caller.ID, PatID: pats.IDOf(ctx), CreatedAt: store.TimeToDB(now), CreatedBy: caller.ID,
	}
	if nj.Paused {
		params.PausedAt, params.PausedBy, params.PausedReason = new(store.TimeToDB(now)), &caller.ID, new(PausedByUser)
	} else {
		params.NextRunAt = new(store.TimeToDB(sched.Next(now)))
	}
	details := b.details(nj.Name, keys, ref)
	details["schedule"], details["time_zone"], details["paused"] = sched.Spec, sched.Location.String(), nj.Paused
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.CountProjectJobs(ctx, projectID)
		if err != nil {
			return err
		}
		if n >= MaxJobs {
			return ErrLimit
		}
		if err := q.CreateJob(ctx, params); err != nil {
			return jobErrors.Translate(err)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.JobCreated, ProjectID: projectID, TargetType: TargetType, TargetID: id, Details: details,
		})
	})
	if err != nil {
		return Job{}, fmt.Errorf("jobs: create a job: %w", err)
	}
	return s.get(ctx, projectID, id, true)
}

// details returns the details of an event about a job with the body, and
// the playbook as its owner approved it: never its extra vars' values.
func (b body) details(name string, keys []string, ref playbookruns.PlaybookRef) audit.Details {
	d := audit.Details{"name": name, "mode": b.mode, "server_ids": nonNil(b.serverIDs), "extra_var_keys": keys,
		"timeout_seconds": seconds(b.timeout), "content_hash": ref.ContentHash, "playbook_version": pin(ref)}
	switch {
	case b.builtin != "":
		d["builtin_key"] = b.builtin
	case b.platformID != "":
		d["platform_playbook_id"] = b.platformID
	default:
		d["playbook_id"] = b.playbookID
	}
	return d
}

// Get returns the project's job with the ID, with its next runs, and its
// extra vars' values for a caller who holds jobs.manage too. The caller
// needs jobs.read in the project.
func (s *Service) Get(ctx context.Context, projectID, id string) (Job, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.JobsRead, projectID); err != nil {
		return Job{}, err
	}
	manages, err := s.RBAC.HoldsAs(ctx, request.FromContext(ctx).Principal, rbac.JobsManage, projectID)
	if err != nil {
		return Job{}, err
	}
	return s.get(ctx, projectID, id, manages)
}

// get returns the project's job with the ID, with its next runs, and its
// extra vars' values when withValues is set.
func (s *Service) get(ctx context.Context, projectID, id string, withValues bool) (Job, error) {
	row, err := s.DB.Read().GetJob(ctx, queries.GetJobParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Job{}, jobErrors.Translate(err)
	}
	j, err := s.jobOf(row.Job, row.OwnerEmail, row.PlaybookName)
	if err != nil {
		return Job{}, err
	}
	if !j.Paused() {
		sched, err := ParseSchedule(j.Schedule, j.TimeZone)
		if err == nil {
			j.NextRuns = sched.NextN(s.now(), PreviewCount)
		}
	}
	switch {
	case withValues && row.Job.ExtraVars != nil:
		v, err := s.open(ctx, row.Job)
		if err != nil {
			return Job{}, err
		}
		j.ExtraVars = slices.Clone(v.Reveal())
		v.Wipe()
	case withValues:
		j.ExtraVars = []byte("{}")
	}
	return j, nil
}

// List returns up to limit of the project's jobs that f selects, in the
// order of their names, from the one after the name after, or from the
// first for "", without their extra vars' values. The caller needs
// jobs.read in the project.
func (s *Service) List(ctx context.Context, projectID string, f Filter, after string, limit int) ([]Job, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.JobsRead, projectID); err != nil {
		return nil, err
	}
	params := queries.ListJobsParams{ProjectID: projectID, AfterName: after, RowLimit: int64(limit)}
	if f.PlaybookID != "" {
		params.PlaybookID = f.PlaybookID
	}
	if f.PlatformPlaybookID != "" {
		params.PlatformPlaybookID = f.PlatformPlaybookID
	}
	if f.BuiltinKey != "" {
		params.BuiltinKey = f.BuiltinKey
	}
	if f.Paused != nil {
		params.Paused = boolDB(*f.Paused)
	}
	rows, err := s.DB.Read().ListJobs(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("jobs: list the jobs of %s: %w", projectID, err)
	}
	out := make([]Job, len(rows))
	for i, row := range rows {
		if out[i], err = s.jobOf(row.Job, row.OwnerEmail, row.PlaybookName); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Preview returns the schedule's next PreviewCount times, in the time zone,
// after the time after, or now when it's zero, for the web UI's form
// (UI-52), and to check what a schedule does around a clock change (#231),
// with ParseSchedule's errors. The caller needs jobs.read in the project.
func (s *Service) Preview(ctx context.Context, projectID, spec, zone string, after time.Time) ([]time.Time, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.JobsRead, projectID); err != nil {
		return nil, err
	}
	sched, err := ParseSchedule(spec, zone)
	if err != nil {
		return nil, err
	}
	if after.IsZero() {
		after = s.now()
	}
	return sched.NextN(after, PreviewCount), nil
}

// Update changes the project's job with the ID, and returns it: each field
// that u gives replaces the job's, under the rules and the checks of
// Create, which the whole new body passes as a run of the caller's. The
// caller needs jobs.manage in the project, and becomes the job's owner,
// with the personal access token they used, if any. The approved content
// of its playbook stays, unless the change names another playbook, which it
// approves as it is, as a creation does, or u.ApproveContentHash approves
// the content now, which must be that (CodePlaybookChanged): either needs
// the caller to read the playbook. A paused job stays paused; one that runs
// fires next at its schedule's next time from now. In one transaction, it
// changes the job and records job.updated, with the fields that changed,
// and the job's job_not_started resolves.
func (s *Service) Update(ctx context.Context, projectID, id string, u Update) (Job, error) {
	if err := s.checkManage(ctx, projectID); err != nil {
		return Job{}, err
	}
	row, err := s.DB.Read().GetJob(ctx, queries.GetJobParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Job{}, jobErrors.Translate(err)
	}
	old := row.Job
	b, opened, err := s.bodyOf(ctx, old)
	if err != nil {
		return Job{}, err
	}
	defer opened.Wipe()
	name, description, spec, zone := old.Name, old.Description, old.Schedule, old.TimeZone
	var changed []string
	set := func(field string, dst *string, v *string) {
		if v != nil {
			*dst = *v
			changed = append(changed, field)
		}
	}
	set("name", &name, u.Name)
	set("description", &description, u.Description)
	set("schedule", &spec, u.Schedule)
	set("time_zone", &zone, u.TimeZone)
	// another is a change that names another playbook than the job's.
	another := false
	if u.PlaybookID != nil || u.PlatformPlaybookID != nil || u.BuiltinKey != nil {
		b.playbookID, b.platformID, b.builtin = deref(u.PlaybookID), deref(u.PlatformPlaybookID), deref(u.BuiltinKey)
		changed = append(changed, "playbook")
		another = b.playbookID != deref(old.PlaybookID) || b.platformID != deref(old.PlatformPlaybookID) ||
			b.builtin != deref(old.BuiltinKey)
	}
	if u.ServerIDs != nil {
		b.serverIDs, changed = *u.ServerIDs, append(changed, "server_ids")
		if len(b.serverIDs) == 0 {
			b.serverIDs = nil
		}
	}
	if u.Mode != nil {
		b.mode, changed = *u.Mode, append(changed, "mode")
		if b.mode == "" {
			b.mode = runner.ModeRun
		}
	}
	if u.ExtraVars != nil {
		b.extraVars, changed = *u.ExtraVars, append(changed, "extra_vars")
		if noExtraVars(b.extraVars) {
			b.extraVars = nil
		}
	}
	if u.Timeout != nil {
		b.timeout, changed = *u.Timeout, append(changed, "timeout_seconds")
	}
	sched, err := checkFields(name, description, spec, zone)
	if err != nil {
		return Job{}, err
	}
	ref, err := s.validate(ctx, projectID, b)
	if err != nil {
		return Job{}, err
	}
	// Nothing is approved that the change doesn't name (#231): the content
	// that was approved stays, unless it names another playbook, or the
	// hash of the content now.
	approved := playbookruns.PlaybookRef{ContentHash: old.PlaybookContentHash, Version: deref(old.PlaybookVersion)}
	if another || u.ApproveContentHash != "" {
		if err := s.approve(ctx, projectID, b, ref, u.ApproveContentHash); err != nil {
			return Job{}, err
		}
		approved = ref
	}
	keys, err := extraVarKeys(b.extraVars)
	if err != nil {
		return Job{}, err
	}
	sealed, err := s.seal(ctx, projectID, id, b.extraVars)
	if err != nil {
		return Job{}, err
	}
	caller := request.FromContext(ctx).Principal
	now := s.now()
	details := b.details(name, keys, approved)
	details["schedule"], details["time_zone"], details["changed"] = sched.Spec, sched.Location.String(), nonNil(changed)
	if approved.ContentHash != old.PlaybookContentHash {
		details["previous_content_hash"] = old.PlaybookContentHash
	}
	if name != old.Name {
		details["old_name"] = old.Name
	}
	if caller.ID != old.OwnerID {
		details["previous_owner_id"] = old.OwnerID
	}
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.UpdateJob(ctx, queries.UpdateJobParams{
			ProjectID: projectID, ID: id, Name: name, Description: description,
			PlaybookID: nonEmpty(b.playbookID), PlatformPlaybookID: nonEmpty(b.platformID), BuiltinKey: nonEmpty(b.builtin),
			PlaybookContentHash: approved.ContentHash, PlaybookVersion: pin(approved),
			ServerIDs: jsonOf(b.serverIDs), Mode: string(b.mode), ExtraVars: sealed, ExtraVarKeys: jsonOf(keys),
			TimeoutSeconds: seconds(b.timeout), Schedule: sched.Spec, TimeZone: sched.Location.String(),
			OwnerID: caller.ID, PatID: pats.IDOf(ctx), NextRunAt: store.TimeToDB(sched.Next(now)),
			Now: store.TimeToDB(now), WasUpdatedAt: old.UpdatedAt,
		})
		if err != nil {
			return jobErrors.Translate(err)
		}
		if n == 0 {
			return s.gone(ctx, q, projectID, id)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.JobUpdated, ProjectID: projectID, TargetType: TargetType, TargetID: id, Details: details,
		})
	})
	if err != nil {
		return Job{}, fmt.Errorf("jobs: update the job %s: %w", id, err)
	}
	s.resolved(projectID, id)
	return s.get(ctx, projectID, id, true)
}

// gone returns why a write of the project's job with the ID changed no
// row: ErrNotFound when it's gone, and errChanged when it changed.
func (s *Service) gone(ctx context.Context, q *queries.Queries, projectID, id string) error {
	exists, err := q.JobExists(ctx, queries.JobExistsParams{ProjectID: projectID, ID: id})
	if err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	return errChanged
}

// Delete deletes the project's job with the ID. The caller needs
// jobs.manage in the project. Its runs stay, as runs of no job. In one
// transaction, it deletes the job and records job.deleted, and the job's
// job_not_started resolves.
func (s *Service) Delete(ctx context.Context, projectID, id string) error {
	if err := s.RBAC.CheckProject(ctx, rbac.JobsManage, projectID); err != nil {
		return err
	}
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.DeleteJob(ctx, queries.DeleteJobParams{ProjectID: projectID, ID: id})
		if err != nil {
			return jobErrors.Translate(err)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.JobDeleted, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"name": row.Name},
		})
	})
	if err != nil {
		return fmt.Errorf("jobs: delete the job %s: %w", id, err)
	}
	s.resolved(projectID, id)
	return nil
}

// Pause pauses the project's job with the ID, for the reason user, and
// returns it: it fires no more until it's resumed. A job that the master
// paused gets the reason user too. The caller needs jobs.manage in the
// project. In one transaction, it pauses the job and records job.paused,
// and the job's job_not_started resolves.
func (s *Service) Pause(ctx context.Context, projectID, id string) (Job, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.JobsManage, projectID); err != nil {
		return Job{}, err
	}
	caller := request.FromContext(ctx).Principal
	err := s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		row, err := q.GetJob(ctx, queries.GetJobParams{ProjectID: projectID, ID: id})
		if err != nil {
			return jobErrors.Translate(err)
		}
		if _, err := q.PauseJob(ctx, queries.PauseJobParams{
			ProjectID: projectID, ID: id, Now: new(store.TimeToDB(s.now())), ByUser: &caller.ID,
		}); err != nil {
			return err
		}
		details := audit.Details{"name": row.Job.Name, "reason": PausedByUser}
		if row.Job.PausedReason != nil {
			details["previous_reason"] = *row.Job.PausedReason
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.JobPaused, ProjectID: projectID, TargetType: TargetType, TargetID: id, Details: details,
		})
	})
	if err != nil {
		return Job{}, fmt.Errorf("jobs: pause the job %s: %w", id, err)
	}
	s.resolved(projectID, id)
	return s.get(ctx, projectID, id, true)
}

// Resume resumes the project's job with the ID, and returns it: it fires
// next at its schedule's next time from now, or at its next time when it
// wasn't paused. The start's checks run on its body as on a run of the
// caller's, as Create's do, and the caller, who needs jobs.manage in the
// project, becomes its owner, with the personal access token they used,
// if any. approve, when it isn't "", approves the content of its playbook
// as it is now, which it must be the SHA-256 hash of, and which the caller
// must be able to read (#231). A job whose playbook changed since it was
// approved, paused or not, resumes only with that approval: without it,
// CodePlaybookChanged, whose details give the hash of the content now. A
// job that someone changed meanwhile is errChanged. In one transaction, it
// resumes the job and records job.resumed, and the job's job_not_started
// resolves.
func (s *Service) Resume(ctx context.Context, projectID, id, approve string) (Job, error) {
	if err := s.checkManage(ctx, projectID); err != nil {
		return Job{}, err
	}
	row, err := s.DB.Read().GetJob(ctx, queries.GetJobParams{ProjectID: projectID, ID: id})
	if err != nil {
		return Job{}, jobErrors.Translate(err)
	}
	b, opened, err := s.bodyOf(ctx, row.Job)
	if err != nil {
		return Job{}, err
	}
	ref, err := s.validate(ctx, projectID, b)
	opened.Wipe()
	if err != nil {
		return Job{}, err
	}
	// The content stays approved as it was, unless the caller names the
	// content now; a playbook that changed needs it.
	approved := playbookruns.PlaybookRef{ContentHash: row.Job.PlaybookContentHash, Version: deref(row.Job.PlaybookVersion)}
	if approve != "" || ref.ContentHash != approved.ContentHash {
		if err := s.approve(ctx, projectID, b, ref, approve); err != nil {
			return Job{}, err
		}
		if approve == "" {
			return Job{}, approvalMissing(ref)
		}
		approved = ref
	}
	sched, err := ParseSchedule(row.Job.Schedule, row.Job.TimeZone)
	if err != nil {
		return Job{}, err
	}
	caller := request.FromContext(ctx).Principal
	now := s.now()
	next := sched.Next(now)
	if row.Job.NextRunAt != nil {
		next = store.TimeFromDB(*row.Job.NextRunAt)
	}
	details := audit.Details{"name": row.Job.Name, "next_run_at": next.UTC(), "content_hash": approved.ContentHash,
		"playbook_version": pin(approved)}
	if approved.ContentHash != row.Job.PlaybookContentHash {
		details["previous_content_hash"] = row.Job.PlaybookContentHash
	}
	if row.Job.PausedReason != nil {
		details["paused_reason"] = *row.Job.PausedReason
	}
	if caller.ID != row.Job.OwnerID {
		details["previous_owner_id"] = row.Job.OwnerID
	}
	err = s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		n, err := q.ResumeJob(ctx, queries.ResumeJobParams{
			ProjectID: projectID, ID: id, NextRunAt: new(store.TimeToDB(next)), OwnerID: caller.ID,
			PatID: pats.IDOf(ctx), PlaybookContentHash: approved.ContentHash, PlaybookVersion: pin(approved),
			Now: store.TimeToDB(now), WasUpdatedAt: row.Job.UpdatedAt,
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return s.gone(ctx, q, projectID, id)
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.JobResumed, ProjectID: projectID, TargetType: TargetType, TargetID: id, Details: details,
		})
	})
	if err != nil {
		return Job{}, fmt.Errorf("jobs: resume the job %s: %w", id, err)
	}
	s.resolved(projectID, id)
	return s.get(ctx, projectID, id, true)
}

// RunNow starts a run of the project's job with the ID now, as the caller,
// not its owner, and returns it: the run's start, with its checks and
// errors, as POST …/playbook-runs, of the job's body, recorded as the
// job's, with the playbook as it is now, which the caller approves by
// running it. It doesn't move the job's next time, and works while the job
// is paused. The caller needs playbook_runs.execute in the project, and the
// job's playbook's extra permissions for a built-in. It records
// job.run_requested in the run's transaction.
func (s *Service) RunNow(ctx context.Context, projectID, id string) (playbookruns.Run, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.PlaybookRunsExecute, projectID); err != nil {
		return playbookruns.Run{}, err
	}
	row, err := s.DB.Read().GetJob(ctx, queries.GetJobParams{ProjectID: projectID, ID: id})
	if err != nil {
		return playbookruns.Run{}, jobErrors.Translate(err)
	}
	b, opened, err := s.bodyOf(ctx, row.Job)
	if err != nil {
		return playbookruns.Run{}, err
	}
	nr := b.newRun(id)
	// The run's creation records the request, in its transaction, of the
	// job as it is then.
	nr.InTx = func(ctx context.Context, q *queries.Queries, run playbookruns.Run) error {
		exists, err := q.JobExists(ctx, queries.JobExistsParams{ProjectID: projectID, ID: id})
		if err != nil {
			return err
		}
		if !exists {
			return ErrNotFound
		}
		return s.Audit.Record(ctx, q, audit.Event{
			Action: audit.JobRunRequested, ProjectID: projectID, TargetType: TargetType, TargetID: id,
			Details: audit.Details{"name": row.Job.Name, "run_id": run.ID, "content_hash": run.Playbook.ContentHash},
		})
	}
	run, err := s.Runs.Create(ctx, projectID, nr)
	opened.Wipe()
	if err != nil {
		return playbookruns.Run{}, relocate(err)
	}
	return run, nil
}

// resolved resolves the job's job_not_started, if the alerts listen.
func (s *Service) resolved(projectID, id string) {
	if s.Alerts != nil {
		s.Alerts.JobResolved(projectID, id)
	}
}

// PlaybookGuard refuses to delete the project's playbook with the ID while
// jobs run it, with CodePlaybookHasJobs, whose details name each as
// job.<id>, with its name: a guard of playbooks.Service's Delete, in its
// transaction.
func PlaybookGuard(ctx context.Context, q *queries.Queries, projectID, id string) error {
	rows, err := q.ListPlaybookJobs(ctx, queries.ListPlaybookJobsParams{ProjectID: projectID, PlaybookID: &id})
	if err != nil {
		return fmt.Errorf("jobs: the jobs of the playbook %s: %w", id, err)
	}
	if len(rows) == 0 {
		return nil
	}
	details := make([]apperr.Detail, len(rows))
	for i, r := range rows {
		details[i] = apperr.Detail{Location: "job." + r.ID, Message: r.Name}
	}
	return hasJobs(len(rows)).WithDetails(details...)
}

// PlatformPlaybookGuard refuses to delete the platform playbook with the ID
// while jobs of any project run it, with CodePlaybookHasJobs, whose details
// name each as job.<id>, with its name and its project's: a guard of
// platformplaybooks.Service's Delete, in its transaction.
func PlatformPlaybookGuard(ctx context.Context, q *queries.Queries, id string) error {
	rows, err := q.ListPlatformPlaybookJobs(ctx, &id)
	if err != nil {
		return fmt.Errorf("jobs: the jobs of the platform playbook %s: %w", id, err)
	}
	if len(rows) == 0 {
		return nil
	}
	details := make([]apperr.Detail, len(rows))
	for i, r := range rows {
		details[i] = apperr.Detail{Location: "job." + r.ID, Message: r.Name + ", in the project " + r.ProjectName}
	}
	return hasJobs(len(rows)).WithDetails(details...)
}

// hasJobs returns the conflict of a playbook that n jobs run.
func hasJobs(n int) *apperr.Error {
	what := "a job runs it"
	if n > 1 {
		what = fmt.Sprintf("%d jobs run it", n)
	}
	return apperr.New(apperr.Conflict, CodePlaybookHasJobs,
		"the playbook can't be deleted while "+what+": delete the jobs, or change their playbook, first")
}

// jobOf returns the job that a row stores, with its owner's email address
// and its saved playbook's name, without its extra vars' values.
func (s *Service) jobOf(row queries.Job, ownerEmail, playbookName string) (Job, error) {
	j := Job{
		ID: row.ID, ProjectID: row.ProjectID, Name: row.Name, Description: row.Description,
		Mode: runner.Mode(row.Mode), Schedule: row.Schedule, TimeZone: row.TimeZone,
		OwnerID: row.OwnerID, OwnerEmail: ownerEmail, PausedBy: deref(row.PausedBy), PausedReason: deref(row.PausedReason),
		CreatedAt: store.TimeFromDB(row.CreatedAt), CreatedBy: row.CreatedBy,
		UpdatedAt: store.TimeFromDB(row.UpdatedAt), UpdatedBy: row.UpdatedBy,
		Playbook: PlaybookRef{
			Kind: KindProject, ID: deref(row.PlaybookID), PlatformID: deref(row.PlatformPlaybookID),
			BuiltinKey: deref(row.BuiltinKey), Name: playbookName, ContentHash: row.PlaybookContentHash,
			Version: deref(row.PlaybookVersion),
		},
	}
	switch {
	case row.PlatformPlaybookID != nil:
		j.Playbook.Kind = KindPlatform
	case row.BuiltinKey != nil:
		j.Playbook.Kind, j.Playbook.Name = KindBuiltin, *row.BuiltinKey
		if s.Builtins != nil {
			if b, err := s.Builtins.Get(*row.BuiltinKey); err == nil {
				j.Playbook.Name = b.Name
			}
		}
	}
	if row.TimeoutSeconds != nil {
		j.Timeout = time.Duration(*row.TimeoutSeconds) * time.Second
	}
	if row.PausedAt != nil {
		j.PausedAt = store.TimeFromDB(*row.PausedAt)
	}
	if row.NextRunAt != nil {
		j.NextRunAt = store.TimeFromDB(*row.NextRunAt)
	}
	if row.LastFireAt != nil {
		j.LastFire = &Fire{
			At: store.TimeFromDB(*row.LastFireAt), Outcome: deref(row.LastFireOutcome), RunID: deref(row.LastFireRunID),
			ErrorCode: deref(row.LastFireErrorCode), ErrorMessage: deref(row.LastFireErrorMessage),
		}
	}
	err := errors.Join(
		json.Unmarshal([]byte(row.ServerIDs), &j.ServerIDs),
		json.Unmarshal([]byte(row.ExtraVarKeys), &j.ExtraVarKeys),
	)
	if err != nil {
		return Job{}, fmt.Errorf("jobs: the job %s: %w", row.ID, err)
	}
	return j, nil
}

// deref returns what p points to, or the zero value when it's nil.
func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// nonEmpty returns a pointer to s, or nil for "".
func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// nonNil returns s, or [] for nil.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// seconds returns d in whole seconds for its column, or nil for 0, the
// most.
func seconds(d time.Duration) *int64 {
	if d == 0 {
		return nil
	}
	return new(int64(d / time.Second))
}

// jsonOf returns a list of strings in JSON, [] for nil.
func jsonOf(v []string) string {
	b, err := json.Marshal(nonNil(v))
	if err != nil {
		panic(fmt.Sprintf("jobs: marshal %v: %v", v, err))
	}
	return string(b)
}

// boolDB returns b as SQLite stores it.
func boolDB(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
