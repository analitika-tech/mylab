package mail_test

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/master/mail"
)

// TestMailpit sends a message through the outbox to a Mailpit, such as the
// one that CONTRIBUTING.md starts: by SMTP without TLS to
// MYLAB_TEST_SMTP_ADDR (host:port), and then finds it with the API at
// MYLAB_TEST_MAILPIT_URL. It's skipped unless both are set. The dev lab's
// Mailpit won't do: its SMTP port is reachable only inside the lab.
func TestMailpit(t *testing.T) {
	addr, apiURL := os.Getenv("MYLAB_TEST_SMTP_ADDR"), os.Getenv("MYLAB_TEST_MAILPIT_URL")
	if addr == "" || apiURL == "" {
		t.Skip("set MYLAB_TEST_SMTP_ADDR and MYLAB_TEST_MAILPIT_URL to send to a Mailpit")
	}
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	sender, err := mail.NewSMTPSender(mail.SMTPConfig{Host: host, Port: port, TLS: mail.NoTLS, From: "mylab <noreply@mylab.test>"})
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, sender)
	id := f.enqueue(t, message())
	f.sendDue(t)
	if rows := f.rows(t); len(rows) != 0 {
		t.Fatalf("the outbox holds %+v after the send, want nothing", rows)
	}

	var list struct {
		Messages []struct {
			ID, MessageID, Subject string
		}
	}
	getJSON(t, strings.TrimSuffix(apiURL, "/")+"/api/v1/messages", &list)
	for _, m := range list.Messages {
		if m.MessageID != id+"@mylab.test" {
			continue
		}
		var got struct{ Subject, Text string }
		getJSON(t, strings.TrimSuffix(apiURL, "/")+"/api/v1/message/"+m.ID, &got)
		// The email's lines end with CRLF, as SMTP has them.
		got.Text = strings.ReplaceAll(got.Text, "\r\n", "\n")
		if want := message(); got.Subject != want.Subject || got.Text != string(want.Text.Reveal()) {
			t.Errorf("Mailpit holds %+v, want %q with the text %q", got, want.Subject, want.Text.Reveal())
		}
		return
	}
	t.Fatalf("Mailpit's latest messages don't include %s@mylab.test", id)
}

// getJSON decodes the JSON at url into v.
func getJSON(t *testing.T, url string, v any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil) //nolint:gosec // G704: the Mailpit that the test was given.
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G704: the Mailpit that the test was given.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %s", url, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatal(err)
	}
}
