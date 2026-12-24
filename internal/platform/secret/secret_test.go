package secret

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
)

const plaintext = "hunter2"

// assertNoLeak fails if out contains the plaintext in any form fmt could
// print it: raw, hex, or as a list of byte values.
func assertNoLeak(t *testing.T, what, out string) {
	t.Helper()
	var decimal []string // how %v prints a byte slice: "104 117 110 ..."
	for _, c := range []byte(plaintext) {
		decimal = append(decimal, strconv.Itoa(int(c)))
	}
	leaks := []string{
		plaintext,
		hex.EncodeToString([]byte(plaintext)),
		strings.ToUpper(hex.EncodeToString([]byte(plaintext))),
		strings.Join(decimal, " "),
	}
	for _, leak := range leaks {
		if strings.Contains(out, leak) {
			t.Errorf("%s leaks the secret as %q: %s", what, leak, out)
		}
	}
}

func TestFormat(t *testing.T) {
	v := FromString(plaintext)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%10s", "%-12v", "%08x"} {
		got := fmt.Sprintf(verb, v)
		if got != Redacted {
			t.Errorf("Sprintf(%q) = %q, want %q", verb, got, Redacted)
		}
		if got := fmt.Sprintf(verb, &v); got != Redacted {
			t.Errorf("Sprintf(%q) of a pointer = %q, want %q", verb, got, Redacted)
		}
	}
	for what, got := range map[string]string{
		"Sprint":   fmt.Sprint(v),
		"Sprintln": strings.TrimSuffix(fmt.Sprintln(v), "\n"),
		"String":   v.String(),
		"GoString": v.GoString(),
	} {
		if got != Redacted {
			t.Errorf("%s = %q, want %q", what, got, Redacted)
		}
	}
}

func TestMarshal(t *testing.T) {
	v := FromString(plaintext)

	got, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if want := `"[redacted]"`; string(got) != want {
		t.Errorf("json.Marshal = %s, want %s", got, want)
	}

	got, err = json.Marshal(struct {
		Password Value  `json:"password"`
		Pointer  *Value `json:"pointer"`
	}{v, &v})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"password":"[redacted]","pointer":"[redacted]"}`; string(got) != want {
		t.Errorf("json.Marshal of a struct = %s, want %s", got, want)
	}

	text, err := v.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	if string(text) != Redacted {
		t.Errorf("MarshalText = %q, want %q", text, Redacted)
	}
}

func TestLogs(t *testing.T) {
	v := FromString(plaintext)
	type request struct {
		User     string
		Password Value
	}
	handlers := map[string]func(*bytes.Buffer) slog.Handler{
		"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
		"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
	}
	for name, newHandler := range handlers {
		t.Run(name, func(t *testing.T) {
			var b bytes.Buffer
			// Plain slog handlers, with no key-based redaction: the Value
			// redacts itself, whatever the key.
			logger := slog.New(newHandler(&b))
			logger.Info("pair", "value", v)
			logger.Info("attr", slog.Any("value", v))
			logger.Info("pointer", "value", &v)
			logger.Info("struct", "request", request{User: "bob", Password: v})
			logger.With("value", v).Info("with")
			logger.WithGroup("g").Info("group", "value", v)

			out := b.String()
			assertNoLeak(t, name+" log", out)
			if n := strings.Count(out, Redacted); n != 6 {
				t.Errorf("want %q 6 times, once per record, got %d:\n%s", Redacted, n, out)
			}
		})
	}
}

// TestInStructs covers a Value printed as part of a struct. fmt calls the
// Value's methods for exported fields. For unexported fields it can't, so it
// must find nothing printable inside.
func TestInStructs(t *testing.T) {
	v := FromString(plaintext)
	exported := struct{ Password Value }{v}
	unexported := struct{ password Value }{v}
	nested := struct{ inner struct{ v *Value } }{struct{ v *Value }{&v}}

	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		got := fmt.Sprintf(verb, exported)
		assertNoLeak(t, "exported field with "+verb, got)
		if !strings.Contains(got, Redacted) {
			t.Errorf("exported field with %s = %q, want it to contain %q", verb, got, Redacted)
		}
		assertNoLeak(t, "unexported field with "+verb, fmt.Sprintf(verb, unexported))
		assertNoLeak(t, "nested unexported pointer with "+verb, fmt.Sprintf(verb, nested))
	}
}

func TestRevealAndWipe(t *testing.T) {
	b := []byte(plaintext)
	v := New(b)
	if got := string(v.Reveal()); got != plaintext {
		t.Fatalf("Reveal = %q, want %q", got, plaintext)
	}

	c := v // copies share the bytes
	v.Wipe()
	if !bytes.Equal(b, make([]byte, len(plaintext))) {
		t.Errorf("after Wipe, the bytes passed to New are %q, want zeroes", b)
	}
	if got := v.Reveal(); got != nil {
		t.Errorf("after Wipe, Reveal = %q, want nil", got)
	}
	if got := c.Reveal(); got != nil {
		t.Errorf("after Wipe, a copy's Reveal = %q, want nil", got)
	}
	v.Wipe() // wiping twice is fine
}

func TestZeroValue(t *testing.T) {
	var v Value
	if got := v.Reveal(); got != nil {
		t.Errorf("zero Value: Reveal = %q, want nil", got)
	}
	v.Wipe()
	if got := fmt.Sprint(v); got != Redacted {
		t.Errorf("zero Value prints %q, want %q", got, Redacted)
	}
}

func TestFromStringCopies(t *testing.T) {
	s := strings.Repeat("x", 8)
	v := FromString(s)
	v.Wipe()
	if s != "xxxxxxxx" {
		t.Errorf("wiping a Value from FromString changed the string to %q", s)
	}
}
