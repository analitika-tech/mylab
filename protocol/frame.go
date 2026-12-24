package protocol

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// FrameType is the type of a frame.
type FrameType string

// The types of frames (DESIGN §9.2).
const (
	// TypeRequest starts a command, from the master to a worker.
	TypeRequest FrameType = "request"
	// TypeResponse ends a unary command.
	TypeResponse FrameType = "response"
	// TypeStream carries an item of a streaming command, which uses a
	// credit.
	TypeStream FrameType = "stream"
	// TypeStreamEnd ends a streaming command.
	TypeStreamEnd FrameType = "stream_end"
	// TypeCredit grants credits: for a stream's items, from the side that
	// called, or for its input, from the side that serves.
	TypeCredit FrameType = "credit"
	// TypeCancel cancels a command.
	TypeCancel FrameType = "cancel"
	// TypeInput carries input into a stream, which uses a credit.
	TypeInput FrameType = "input"
	// TypeEvent is an event, from either side, such as hello.
	TypeEvent FrameType = "event"
)

// Frame is a frame of the envelope (DESIGN §9.2): one JSON text message.
// Each type has its fields, which Validate checks; the others are empty,
// and left out of the JSON.
type Frame struct {
	// V is Version.
	V    int       `json:"v"`
	Type FrameType `json:"type"`
	// ID identifies a request, a response, a stream frame, a stream's end
	// or an event: a random version-4 UUID (NewID).
	ID string `json:"id,omitempty"`
	// Re is the ID of the request that a frame answers, or is about.
	Re string `json:"re,omitempty"`
	// Cmd is a request's command, such as swarm.list_nodes, and
	// TimeoutMS how long the request may take, in milliseconds, from when
	// it's received.
	Cmd       string `json:"cmd,omitempty"`
	TimeoutMS int64  `json:"timeout_ms,omitempty"`
	// Seq numbers a stream's items, from 1.
	Seq int64 `json:"seq,omitempty"`
	// OK reports whether a response or a stream's end succeeded: it has
	// Error exactly when it didn't.
	OK *bool `json:"ok,omitempty"`
	// N is the number of credits that a credit frame grants.
	N int64 `json:"n,omitempty"`
	// Name is an event's name, such as hello.
	Name    string          `json:"name,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Violation is a frame that isn't valid, or that breaks the protocol's
// rules: the side that receives it closes the connection with
// CloseProtocolError.
type Violation struct {
	Reason string
}

func (e *Violation) Error() string {
	return "protocol error: " + e.Reason
}

// violationf returns a Violation with the reason that format and
// args make.
func violationf(format string, args ...any) error {
	return &Violation{Reason: fmt.Sprintf(format, args...)}
}

// NewID returns a new random version-4 UUID, from crypto/rand, in its
// canonical lower-case form.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand doesn't fail on the platforms that Go supports.
		panic(fmt.Sprintf("protocol: crypto/rand: %v", err))
	}
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // RFC 4122 variant
	var s [36]byte
	hex.Encode(s[0:8], b[0:4])
	s[8] = '-'
	hex.Encode(s[9:13], b[4:6])
	s[13] = '-'
	hex.Encode(s[14:18], b[6:8])
	s[18] = '-'
	hex.Encode(s[19:23], b[8:10])
	s[23] = '-'
	hex.Encode(s[24:], b[10:])
	return string(s[:])
}

// validID reports whether s is a UUID in its canonical lower-case form.
func validID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}

// Validate checks that f is a frame of version 1 of a known type, with the
// fields that its type requires, and none of those of another type. It
// returns a *Violation.
func (f *Frame) Validate() error {
	if f.V != Version {
		return violationf("version %d, want %d", f.V, Version)
	}
	// What each type has: the others' fields must be empty.
	var hasID, hasRe, hasCmd, hasSeq, hasOK, hasN, hasName, mayPayload bool
	switch f.Type {
	case TypeRequest:
		hasID, hasCmd, mayPayload = true, true, true
		if f.TimeoutMS <= 0 {
			return violationf("a request with timeout_ms %d, want a positive one", f.TimeoutMS)
		}
	case TypeResponse:
		hasID, hasRe, hasOK, mayPayload = true, true, true, true
	case TypeStream:
		hasID, hasRe, hasSeq, mayPayload = true, true, true, true
		if f.Seq < 1 {
			return violationf("a stream frame with seq %d, want 1 or more", f.Seq)
		}
	case TypeStreamEnd:
		hasID, hasRe, hasOK, mayPayload = true, true, true, true
	case TypeCredit:
		hasRe, hasN = true, true
		if f.N < 1 {
			return violationf("a credit frame with n %d, want 1 or more", f.N)
		}
	case TypeCancel:
		hasRe = true
	case TypeInput:
		hasRe, mayPayload = true, true
		if len(f.Payload) == 0 {
			return violationf("an input frame without a payload")
		}
	case TypeEvent:
		hasID, hasName, mayPayload = true, true, true
		if f.Name == "" {
			return violationf("an event without a name")
		}
	default:
		return violationf("unknown frame type %q", f.Type)
	}
	switch {
	case hasID != (f.ID != ""), f.ID != "" && !validID(f.ID):
		return violationf("a %s frame with the id %q", f.Type, f.ID)
	case hasRe != (f.Re != ""), f.Re != "" && !validID(f.Re):
		return violationf("a %s frame with the re %q", f.Type, f.Re)
	case hasCmd != (f.Cmd != ""):
		return violationf("a %s frame with the cmd %q", f.Type, f.Cmd)
	case f.Type != TypeRequest && f.TimeoutMS != 0:
		return violationf("a %s frame with a timeout_ms", f.Type)
	case !hasSeq && f.Seq != 0:
		return violationf("a %s frame with a seq", f.Type)
	case hasOK != (f.OK != nil):
		return violationf("a %s frame with ok %v", f.Type, f.OK)
	case !hasN && f.N != 0:
		return violationf("a %s frame with n", f.Type)
	case !hasName && f.Name != "":
		return violationf("a %s frame with a name", f.Type)
	case !mayPayload && len(f.Payload) > 0:
		return violationf("a %s frame with a payload", f.Type)
	}
	if hasOK {
		if *f.OK == (f.Error != nil) {
			return violationf("a %s frame with ok %t and error %v: it has an error exactly when it isn't ok",
				f.Type, *f.OK, f.Error)
		}
		if f.Error != nil && f.Error.Code == "" {
			return violationf("a %s frame whose error has no code", f.Type)
		}
	} else if f.Error != nil {
		return violationf("a %s frame with an error", f.Type)
	}
	return nil
}

// Decode decodes a frame from b, one JSON object, and validates it. It
// ignores unknown fields, as later minor versions may add some. Any error is
// a *Violation.
func Decode(b []byte) (Frame, error) {
	var f Frame
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&f); err != nil {
		return Frame{}, violationf("a frame that isn't a JSON object of the envelope: %v", err)
	}
	if dec.More() {
		return Frame{}, violationf("a frame with more than one JSON value")
	}
	if f.Payload != nil && string(f.Payload) == "null" {
		f.Payload = nil
	}
	if err := f.Validate(); err != nil {
		return Frame{}, err
	}
	return f, nil
}

// Encode validates f and returns it in JSON, as it goes on the wire.
func Encode(f Frame) ([]byte, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	b, err := json.Marshal(f)
	if err != nil {
		return nil, fmt.Errorf("protocol: encode a %s frame: %w", f.Type, err)
	}
	return b, nil
}

// IsViolation reports whether err is, or wraps, a *Violation: a protocol
// error.
func IsViolation(err error) bool {
	_, ok := errors.AsType[*Violation](err)
	return ok
}

// Bool returns a pointer to b, for a frame's OK.
func Bool(b bool) *bool {
	return &b
}
