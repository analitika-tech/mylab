package orchestrator_test

import (
	"testing"

	"github.com/analitika-tech/mylab/internal/master/orchestrator"
	"github.com/analitika-tech/mylab/internal/master/platformvariables"
	"github.com/analitika-tech/mylab/internal/master/projects"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/registries"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
	"github.com/analitika-tech/mylab/internal/master/testworld"
	"github.com/analitika-tech/mylab/internal/master/variables"
	"github.com/analitika-tech/mylab/internal/platform/redact"
	"github.com/analitika-tech/mylab/internal/platform/secret"
	"github.com/analitika-tech/mylab/protocol"
)

// A service's logs can't tell whoever deployed it how much of a platform
// playbooks' secret they guessed (#247's review): a log line that Docker
// cut arrives in pieces, which a redactor of the project's mask set masks,
// and it doesn't hold back the end of a piece that's a prefix of such a
// secret, since the project's set doesn't have it (RES-10).
func TestLogsNoPrefixOracle(t *testing.T) {
	w := testworld.New(t)
	regs := registries.New(w.DB, w.RBAC, w.Keyring, w.Audit)
	vars := variables.New(w.DB, w.RBAC, w.Keyring, w.Audit, projects.New(w.DB, w.RBAC, w.Keyring, w.Audit), regs,
		sshkeys.New(w.DB, w.RBAC, w.Keyring, w.Audit))
	const token = "Xq7Lm2Pz9Rt4Vw8Ka1Bc3De5Fg6Hj0Nk" //nolint:gosec // G101: a test's value.
	if _, err := platformvariables.New(w.DB, w.RBAC, w.Keyring, w.Audit, vars).Create(
		testworld.As(t.Context(), w.User(t, rbac.AdminRole)), platformvariables.NewVariable{
			NewVariable: variables.NewVariable{Name: "HCLOUD_TOKEN", Secret: true, Value: secret.FromString(token)},
			Scope:       variables.PlatformPlaybooks,
		}); err != nil {
		t.Fatal(err)
	}
	p := w.Project(t, w.User(t))
	set, err := vars.MaskSet(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	lines := []protocol.LogLine{
		{Stream: "stdout", TaskID: "t1", Text: "a probe: Xq7Lm2", Partial: true},
		{Stream: "stdout", TaskID: "t1", Text: " and the line's end", Partial: false},
	}
	logs := func(set *redact.Set) []orchestrator.LogLine {
		t.Helper()
		s, _ := cluster(t, logging("w1", "s1", lines, nil))
		var got []orchestrator.LogLine
		if _, err := s.Logs(t.Context(), "p", "9uw3nzucftmtiknwwdcfa4f44", orchestrator.LogOptions{Streams: []string{"stdout"}},
			set, nil, func(l []orchestrator.LogLine) error { got = append(got, l...); return nil }); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := logs(set); len(got) != 2 || got[0].Text != "a probe: Xq7Lm2" || got[1].Text != " and the line's end" {
		t.Errorf("the pieces are %+v, want each as it came: the redactor held a prefix of the secret back", got)
	}
	// A set that had it would hold the prefix back, which is what told.
	had := redact.Merge(set, redact.NewSet(redact.Secret{Label: "HCLOUD_TOKEN", Value: secret.FromString(token)}))
	if got := logs(had); len(got) != 2 || got[0].Text != "a probe: " {
		t.Errorf("with the secret in the set, the pieces are %+v, want the prefix held back", got)
	}
}
