package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

// secretStrings are JSON strings that a Secret decodes as encoding/json
// decodes them.
var secretStrings = []string{
	`""`,
	`"hunter2"`,
	`"-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----\n"`,
	`"\"\\\/\b\f\n\r\t"`,
	`"\u0000\u001f\u00e9\u20AC\uFFFF"`,
	`"é€😀"`,
	// A surrogate pair, and the unpaired surrogates that become U+FFFD.
	`"\ud83d\ude00"`,
	`"\ud83d"`,
	`"\ude00"`,
	`"\ude00\ud83d"`,
	`"\ud83d\u0041"`,
	`"\ud83d\ud83d\ude00"`,
	`"a\ud83dz\ud83d\n"`,
	` "padded" `,
}

func TestSecretUnmarshalJSON(t *testing.T) {
	for _, in := range secretStrings {
		var want string
		if err := json.Unmarshal([]byte(in), &want); err != nil {
			t.Fatalf("encoding/json: %s: %v", in, err)
		}
		var s api.Secret
		if err := json.Unmarshal([]byte(in), &s); err != nil || string(s.Reveal()) != want {
			t.Errorf("%s decoded as %q, %v; want %q", in, s.Reveal(), err, want)
		}
	}
	// Not only as encoding/json does, but right.
	for in, want := range map[string]string{
		`"\ud83d\ude00"`: "😀",
		`"\ud83d\u0041"`: "\uFFFDA",
		`"\ude00\ud83d"`: "\uFFFD\uFFFD",
		`"a\/b"`:         "a/b",
	} {
		var s api.Secret
		if err := json.Unmarshal([]byte(in), &s); err != nil || string(s.Reveal()) != want {
			t.Errorf("%s decoded as %q, %v; want %q", in, s.Reveal(), err, want)
		}
	}

	// A null leaves it empty.
	var s api.Secret
	if err := json.Unmarshal([]byte("null"), &s); err != nil || s.Reveal() != nil {
		t.Errorf("null decoded as %q, %v; want nothing", s.Reveal(), err)
	}

	// Anything but a string or null is an error.
	for _, in := range []string{`1`, `true`, `{}`, `["a"]`} {
		var s api.Secret
		if err := json.Unmarshal([]byte(in), &s); err == nil || s.Reveal() != nil {
			t.Errorf("%s decoded as %q, %v; want an error", in, s.Reveal(), err)
		}
	}
}

// encoding/json replaces text that isn't UTF-8, which would change the
// secret: a Secret refuses it.
func TestSecretOfInvalidUTF8(t *testing.T) {
	for _, in := range []string{"\"\xff\"", "\"a\xc3\"", "\"\xc3\\u00a9\"", "\"\\u00e9\x80\""} {
		var s api.Secret
		if err := json.Unmarshal([]byte(in), &s); err == nil || s.Reveal() != nil {
			t.Errorf("%q decoded as %q, %v; want an error", in, s.Reveal(), err)
		}
	}
}

// Decoding into a Secret wipes what it held.
func TestSecretUnmarshalJSONWipes(t *testing.T) {
	var s api.Secret
	if err := json.Unmarshal([]byte(`"first"`), &s); err != nil {
		t.Fatal(err)
	}
	first := s.Reveal()
	if err := json.Unmarshal([]byte(`"second"`), &s); err != nil || string(s.Reveal()) != "second" {
		t.Fatalf("decoded as %q, %v; want second", s.Reveal(), err)
	}
	if !isZero(first) {
		t.Errorf("the first secret is %q after the second replaced it, want it wiped", first)
	}
	second := s.Reveal()
	if err := json.Unmarshal([]byte(`null`), &s); err != nil || s.Reveal() != nil || !isZero(second) {
		t.Errorf("after null, the secret is %q, %v, and the one before %q; want both wiped", s.Reveal(), err, second)
	}
}

// A Secret decodes as a JSON string does, as encoding/json decodes it, when
// it's UTF-8, and is an error when it isn't.
func FuzzSecretUnmarshalJSON(f *testing.F) {
	for _, s := range secretStrings {
		f.Add([]byte(s))
	}
	f.Add([]byte("\"\xff\""))
	f.Add([]byte("\"a\xc3\\u00a9\""))
	f.Add([]byte(`"\ud83d\u`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var want string
		if json.Unmarshal(data, &want) != nil || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
			// It isn't a JSON string.
			return
		}
		var s api.Secret
		err := json.Unmarshal(data, &s)
		if !utf8.Valid(data) {
			if err == nil {
				t.Errorf("%q decoded as %q, want an error: it isn't UTF-8", data, s.Reveal())
			}
			return
		}
		if err != nil || string(s.Reveal()) != want {
			t.Errorf("%q decoded as %q, %v; encoding/json decodes it as %q", data, s.Reveal(), err, want)
		}
	})
}

// isZero reports whether every byte of b is 0.
func isZero(b []byte) bool {
	return !slices.ContainsFunc(b, func(c byte) bool { return c != 0 })
}

// keptKey is the context key of what the operation of secretInput keeps of
// the secrets that a request sends.
type keptKey struct{}

// kept is what the operation of secretInput kept of the secrets that a
// request sent: copies of the values, which share their bytes, the bytes,
// and their text as it was.
type kept struct {
	values []secret.Value
	bytes  [][]byte
	texts  []string
}

func (k *kept) keep(v secret.Value) {
	k.values = append(k.values, v)
	k.bytes = append(k.bytes, v.Reveal())
	k.texts = append(k.texts, string(v.Reveal()))
}

// secretInput is the input of the operation that TestSecretWiped calls.
type secretInput struct {
	Body struct {
		Key  api.Secret   `json:"key" doc:"A secret." maxLength:"100"`
		More []api.Secret `json:"more,omitempty" required:"false"`
		// Name is "panic" for the handler to panic.
		Name string `json:"name" maxLength:"5"`
	}
}

// Resolve keeps the secrets once huma has decoded them, before it checks
// the request, so that the test sees them even when the handler doesn't
// run.
func (in *secretInput) Resolve(ctx huma.Context) []error {
	k := ctx.Context().Value(keptKey{}).(*kept)
	k.keep(in.Body.Key.Value)
	for _, s := range in.Body.More {
		k.keep(s.Value)
	}
	return nil
}

// registerSecret registers POST /api/v1/secrets, which takes secretInput.
func registerSecret(ta *testAPI) {
	api.Register(ta.API, api.Operation{
		Operation:  huma.Operation{OperationID: "create-secret", Method: http.MethodPost, Path: "/api/v1/secrets"},
		Permission: api.Public,
	}, func(_ context.Context, in *secretInput) (*struct{}, error) {
		if in.Body.Name == "panic" {
			panic("panicking with a secret")
		}
		return &struct{}{}, nil
	})
}

// The API wipes the secrets that a request sent when the request ends,
// whether the handler returned, panicked, or never ran.
func TestSecretWiped(t *testing.T) {
	ta := newAPI(t, api.Config{})
	registerSecret(ta)
	for _, tc := range []struct {
		name, body string
		status     int
		texts      []string
	}{
		{"served", `{"key":"s3cret-key","more":["s3cret-1","s3cret-2"],"name":"ok"}`, http.StatusNoContent,
			[]string{"s3cret-key", "s3cret-1", "s3cret-2"}},
		{"invalid", `{"key":"s3cret-key","name":"too long"}`, http.StatusUnprocessableEntity, []string{"s3cret-key"}},
		{"panicking", `{"key":"s3cret-key","name":"panic"}`, http.StatusInternalServerError, []string{"s3cret-key"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := &kept{}
			req := newRequest(t, http.MethodPost, "/api/v1/secrets", tc.body)
			rec := ta.serve(req.WithContext(context.WithValue(req.Context(), keptKey{}, k)))
			checkStatus(t, rec, tc.status)
			if strings.Contains(rec.Body.String(), "s3cret") {
				t.Errorf("the response %s holds a secret", rec.Body)
			}
			if !slices.Equal(k.texts, tc.texts) {
				t.Fatalf("the request sent the secrets %q, want %q", k.texts, tc.texts)
			}
			for i, v := range k.values {
				if v.Reveal() != nil || !isZero(k.bytes[i]) {
					t.Errorf("the secret %q is %q after the request, its memory %q; want it wiped",
						tc.texts[i], v.Reveal(), k.bytes[i])
				}
			}
		})
	}
}

// A request whose secret isn't UTF-8 fails validation.
func TestSecretOfInvalidUTF8InARequest(t *testing.T) {
	ta := newAPI(t, api.Config{})
	registerSecret(ta)
	req := newRequest(t, http.MethodPost, "/api/v1/secrets", "{\"key\":\"s3cret\xff\",\"name\":\"ok\"}")
	rec := ta.serve(req.WithContext(context.WithValue(req.Context(), keptKey{}, &kept{})))
	p := checkProblem(t, rec, http.StatusUnprocessableEntity, "validation_failed")
	want := api.ProblemError{Location: "body", Message: "holds a secret that isn't valid UTF-8"}
	if len(p.Errors) != 1 || p.Errors[0] != want {
		t.Errorf("errors = %+v, want %+v", p.Errors, want)
	}
	if strings.Contains(rec.Body.String(), "s3cret") {
		t.Errorf("the response %s holds the secret", rec.Body)
	}
}

// The OpenAPI document shows a Secret as a string, with its field's tags.
func TestSecretSchema(t *testing.T) {
	ta := newAPI(t, api.Config{})
	registerSecret(ta)
	oapi := ta.OpenAPI()
	body := oapi.Paths["/api/v1/secrets"].Post.RequestBody.Content["application/json"].Schema
	schema := oapi.Components.Schemas.SchemaFromRef(body.Ref)
	key := schema.Properties["key"]
	if key == nil || key.Type != huma.TypeString || key.Description != "A secret." || key.MaxLength == nil ||
		*key.MaxLength != 100 {
		t.Errorf("the schema of key is %+v, want a string of up to 100 characters, with its description", key)
	}
	if more := schema.Properties["more"]; more == nil || more.Type != huma.TypeArray || more.Items == nil ||
		more.Items.Type != huma.TypeString {
		t.Errorf("the schema of more is %+v, want an array of strings", more)
	}
}
