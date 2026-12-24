package request_test

import (
	"net/netip"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/request"
)

func TestContext(t *testing.T) {
	if got := request.FromContext(t.Context()); got != (request.Info{}) {
		t.Errorf("FromContext without an Info = %+v, want the zero Info", got)
	}
	if got := request.FromContext(t.Context()).Principal.Kind; got != request.Anonymous {
		t.Errorf("the zero Info's principal is %v, want anonymous", got)
	}
	want := request.Info{
		ID:        "019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8d",
		ClientIP:  netip.MustParseAddr("198.51.100.1"),
		UserAgent: "mylab-test/1.0",
		Principal: request.Principal{Kind: request.User, ID: "u1", Email: "ada@example.com", Method: request.MethodSession},
	}
	if got := request.FromContext(request.NewContext(t.Context(), want)); got != want {
		t.Errorf("FromContext = %+v, want %+v", got, want)
	}
}

func TestKindString(t *testing.T) {
	for kind, want := range map[request.Kind]string{
		request.Anonymous: "anonymous",
		request.User:      "user",
		request.Worker:    "worker",
		request.JoinToken: "join_token",
		9:                 "Kind(9)",
	} {
		if got := kind.String(); got != want {
			t.Errorf("Kind(%d).String() = %q, want %q", kind, got, want)
		}
	}
}
