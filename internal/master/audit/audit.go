// Package audit keeps the audit log (DESIGN §6.5): who did what, to what,
// and how it ended.
//
// A Recorder records an event inside the transaction of the change it
// records (Record), so that the event is stored if and only if the change
// is, or in a transaction of its own (RecordNow) for what changes nothing
// else: denials and failed sign-ins. The request that the context carries
// (internal/master/request) gives the client's IP address and user agent,
// and the actor, unless the event names one.
//
// An event's details never hold secrets: recording fails when they hold a
// secret.Value, or a key that names a secret.
//
// The Recorder also lists events for the audit endpoints (RBAC-06), and its
// retention job deletes the events older than MYLAB_AUDIT_RETENTION.
package audit

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/analitika-tech/mylab/internal/master/ids"
	"github.com/analitika-tech/mylab/internal/master/request"
	"github.com/analitika-tech/mylab/internal/master/store"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

const (
	// maxUserAgentLen is how many bytes of a User-Agent an event keeps.
	maxUserAgentLen = 512
	// recordTimeout bounds RecordNow, which a canceled context doesn't
	// stop.
	recordTimeout = 10 * time.Second
	// maxDetailsDepth is how deeply details may nest.
	maxDetailsDepth = 32
)

// ActorType is the type of an event's actor.
type ActorType string

// The types of actors.
const (
	// ActorUser is a user, with their ID and email address.
	ActorUser ActorType = "user"
	// ActorWorker is a worker, with its ID.
	ActorWorker ActorType = "worker"
	// ActorSystem is the master itself, for work that no request does.
	ActorSystem ActorType = "system"
	// ActorAnonymous is a client without a valid credential.
	ActorAnonymous ActorType = "anonymous"
)

// Actor is who did what an event records.
type Actor struct {
	Type ActorType
	// ID is the user's or the worker's ID.
	ID string
	// Email is a user's email address, which the event keeps as it was
	// when the event was recorded.
	Email string
	// TokenID is the personal access token with which the user made the
	// request (LATER-01), or "" for a session, and for every other actor.
	TokenID string
}

// System is the master itself, as the actor of work that no request does.
var System = Actor{Type: ActorSystem}

// ActorOf returns the actor of a request's principal. A join token isn't an
// actor: the server that uses one is anonymous until it registers, and the
// event's target names the token.
func ActorOf(p request.Principal) Actor {
	switch p.Kind {
	case request.User:
		a := Actor{Type: ActorUser, ID: p.ID, Email: p.Email}
		if p.Token != nil {
			a.TokenID = p.Token.ID
		}
		return a
	case request.Worker:
		return Actor{Type: ActorWorker, ID: p.ID}
	}
	return Actor{Type: ActorAnonymous}
}

// check returns an error unless a is a valid actor: a user or a worker has
// an ID, and only a user has an email address.
func (a Actor) check() error {
	switch a.Type {
	case ActorUser, ActorWorker:
		if !ids.Valid(a.ID) {
			return fmt.Errorf("the %s actor's ID %q isn't an ID", a.Type, a.ID)
		}
	case ActorSystem, ActorAnonymous:
		if a.ID != "" {
			return fmt.Errorf("the %s actor has an ID", a.Type)
		}
	default:
		return fmt.Errorf("unknown actor type %q", a.Type)
	}
	if a.Email != "" && a.Type != ActorUser {
		return fmt.Errorf("the %s actor has an email address", a.Type)
	}
	if a.TokenID != "" && (a.Type != ActorUser || !ids.Valid(a.TokenID)) {
		return fmt.Errorf("the %s actor has the token ID %q: only a user has one, and it's an ID", a.Type, a.TokenID)
	}
	return nil
}

// Outcome is how what an event records ended.
type Outcome string

// The outcomes.
const (
	// Success is an action that was done.
	Success Outcome = "success"
	// Denied is an action that the actor wasn't allowed to do.
	Denied Outcome = "denied"
	// Failed is an action that was tried and failed, such as a sign-in
	// with a wrong password.
	Failed Outcome = "failed"
)

// Event is an event to record.
type Event struct {
	// Action is what happened: one of the actions that this package
	// defines.
	Action Action
	// Outcome is how it ended. The zero Outcome is Success.
	Outcome Outcome
	// Actor is who did it. The zero Actor stands for the principal of the
	// request that the context carries, as ActorOf returns it: work that no
	// request started gives System explicitly.
	Actor Actor
	// ProjectID is the ID of the project that the event concerns, or "" for
	// the platform.
	ProjectID string
	// TargetType and TargetID name what the action was done to, such as
	// user and the user's ID. Both are optional, but an ID needs its type.
	TargetType, TargetID string
	// Details are facts about the event beyond its fields.
	Details Details
}

// Details are an event's facts beyond its fields: key-value pairs, stored
// as a JSON object. A value can be anything that encoding/json encodes.
//
// Details never hold secrets, and recording fails when they could:
//   - when a value, or anything inside it, is a secret.Value;
//   - when a key, or the key of an object inside a value, names a secret:
//     ignoring case and everything but letters and digits, it contains
//     password, token, secret, privatekey or credential. A detail that
//     names a token by its ID belongs in the event's target, unless the
//     target is something else. A key whose value is true or false may
//     name one, since a boolean holds no secret: a variable's secret flag,
//     say; and so may a key that ends in _id, whose value is an ID, which
//     isn't a token: a worker's join_token_id, say.
type Details map[string]any

// forbiddenKeyWords are the words of keys that name secrets, lower-case and
// without separators.
var forbiddenKeyWords = []string{"password", "token", "secret", "privatekey", "credential"}

// secretType is the type that details must never hold.
var secretType = reflect.TypeFor[secret.Value]()

// encode returns d as a JSON object, or an error if d could hold a secret.
func (d Details) encode() (string, error) {
	for k, v := range d {
		found, err := holdsSecret(reflect.ValueOf(v), 0)
		if err != nil {
			return "", fmt.Errorf("detail %q: %w", k, err)
		}
		if found {
			return "", fmt.Errorf("detail %q holds a secret value", k)
		}
	}
	if d == nil {
		d = Details{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil {
		return "", fmt.Errorf("details: %w", err)
	}
	// The keys are checked in the JSON, which names struct fields as
	// encoding/json does.
	var decoded any
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		return "", fmt.Errorf("details: %w", err)
	}
	if path := secretKey(decoded, ""); path != "" {
		return "", fmt.Errorf("detail key %q names a secret", path)
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

// holdsSecret reports whether v is a secret.Value, or holds one where
// encoding/json could find it: behind pointers and interfaces, in maps,
// slices and arrays, and in the exported and embedded fields of structs. It
// looks inside types that encode themselves too, such as a struct that
// embeds a secret.Value, and so takes over its MarshalJSON.
func holdsSecret(v reflect.Value, depth int) (bool, error) {
	if depth > maxDetailsDepth {
		return false, errors.New("nests too deeply")
	}
	if !v.IsValid() {
		return false, nil
	}
	t := v.Type()
	if t == secretType {
		return true, nil
	}
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			return false, nil
		}
		return holdsSecret(v.Elem(), depth+1)
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			if found, err := holdsSecret(it.Key(), depth+1); found || err != nil {
				return found, err
			}
			if found, err := holdsSecret(it.Value(), depth+1); found || err != nil {
				return found, err
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if found, err := holdsSecret(v.Index(i), depth+1); found || err != nil {
				return found, err
			}
		}
	case reflect.Struct:
		for i := range v.NumField() {
			// encoding/json skips unexported fields, except embedded
			// structs, whose exported fields it promotes.
			if f := t.Field(i); !f.IsExported() && !f.Anonymous {
				continue
			}
			if found, err := holdsSecret(v.Field(i), depth+1); found || err != nil {
				return found, err
			}
		}
	default:
		// Other kinds hold nothing.
	}
	return false, nil
}

// secretKey returns the path, such as config.db_password, of the first key
// in v, decoded JSON, that names a secret, or "". A key whose value is true
// or false doesn't count: a boolean holds no secret; nor does a key that
// ends in _id whose value is an ID.
func secretKey(v any, path string) string {
	switch v := v.(type) {
	case map[string]any:
		for k, item := range v {
			p := k
			if path != "" {
				p = path + "." + k
			}
			if !harmless(k, item) && namesSecret(k) {
				return p
			}
			if found := secretKey(item, p); found != "" {
				return found
			}
		}
	case []any:
		for _, item := range v {
			if found := secretKey(item, path); found != "" {
				return found
			}
		}
	}
	return ""
}

// harmless reports whether the value of the key holds no secret, whatever
// the key's name: a boolean, or an ID under a key that ends in _id.
func harmless(key string, value any) bool {
	switch v := value.(type) {
	case bool:
		return true
	case string:
		return strings.HasSuffix(key, "_id") && ids.Valid(v)
	}
	return false
}

// namesSecret reports whether the key names a secret.
func namesSecret(key string) bool {
	norm := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, key)
	for _, w := range forbiddenKeyWords {
		if strings.Contains(norm, w) {
			return true
		}
	}
	return false
}

// Recorder records audit events in the database, lists them, and deletes
// them when their retention ends.
type Recorder struct {
	db  *store.DB
	now func() time.Time
	// pruneBatch is how many events a transaction of Prune deletes at
	// most.
	pruneBatch int64
}

// NewRecorder returns a Recorder of the audit log in db.
func NewRecorder(db *store.DB) *Recorder {
	return &Recorder{db: db, now: time.Now, pruneBatch: pruneBatch}
}

// Record records e inside the caller's write transaction, whose queries are
// q, so that the event is stored if and only if the change it records is.
// It fails, as the transaction then should, when e is invalid or its
// details could hold a secret.
func (r *Recorder) Record(ctx context.Context, q *queries.Queries, e Event) error {
	params, err := r.params(ctx, e)
	if err != nil {
		return err
	}
	return r.create(ctx, q, params)
}

// RecordNow records e in a write transaction of its own, for what changes
// nothing else: denials and failed sign-ins. The context's cancellation
// doesn't stop it, so a client that hangs up at once still leaves its
// record. Inside a write transaction it fails: use Record there.
func (r *Recorder) RecordNow(ctx context.Context, e Event) error {
	params, err := r.params(ctx, e)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	return r.db.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		return r.create(ctx, q, params)
	})
}

// create stores the event of params, with its ID and time. Both are set
// under the write lock, so the IDs sort in the order of the commits.
func (r *Recorder) create(ctx context.Context, q *queries.Queries, params queries.CreateAuditEventParams) error {
	params.ID = ids.New()
	params.OccurredAt = store.TimeToDB(r.now())
	if err := q.CreateAuditEvent(ctx, params); err != nil {
		return fmt.Errorf("audit: record %s: %w", params.Action, err)
	}
	return nil
}

// params checks e, and returns the row that records it, without its ID and
// time.
func (r *Recorder) params(ctx context.Context, e Event) (queries.CreateAuditEventParams, error) {
	params, err := eventParams(ctx, e)
	if err != nil {
		return params, fmt.Errorf("audit: record %s: %w", e.Action, err)
	}
	return params, nil
}

// eventParams is params, without the error's context.
func eventParams(ctx context.Context, e Event) (queries.CreateAuditEventParams, error) {
	var params queries.CreateAuditEventParams
	if !e.Action.Valid() {
		return params, errors.New("unknown action")
	}
	outcome := cmp.Or(e.Outcome, Success)
	if outcome != Success && outcome != Denied && outcome != Failed {
		return params, fmt.Errorf("unknown outcome %q", outcome)
	}
	info := request.FromContext(ctx)
	actor := e.Actor
	if actor == (Actor{}) {
		actor = ActorOf(info.Principal)
	}
	if err := actor.check(); err != nil {
		return params, err
	}
	if e.ProjectID != "" && !ids.Valid(e.ProjectID) {
		return params, fmt.Errorf("the project ID %q isn't an ID", e.ProjectID)
	}
	if e.TargetID != "" && e.TargetType == "" {
		return params, errors.New("the target has an ID but no type")
	}
	details, err := e.Details.encode()
	if err != nil {
		return params, err
	}
	var ip string
	if info.ClientIP.IsValid() {
		ip = info.ClientIP.String()
	}
	return queries.CreateAuditEventParams{
		ActorType:    string(actor.Type),
		ActorID:      optional(actor.ID),
		ActorEmail:   optional(actor.Email),
		ActorTokenID: optional(actor.TokenID),
		ProjectID:    optional(e.ProjectID),
		Action:       string(e.Action),
		TargetType:   optional(e.TargetType),
		TargetID:     optional(e.TargetID),
		Outcome:      string(outcome),
		Ip:           optional(ip),
		UserAgent:    optional(truncate(info.UserAgent, maxUserAgentLen)),
		Details:      details,
	}, nil
}

// optional returns s as a nullable column: "" is NULL.
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// truncate returns s cut to at most n bytes, at the start of a UTF-8
// character.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
