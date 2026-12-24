package gitfetch_test

import (
	"bytes"
	"context"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/analitika-tech/mylab/internal/master/gitops/gitfetch"
	"github.com/analitika-tech/mylab/internal/master/gitops/gitfetch/gitfetchtest"
	"github.com/analitika-tech/mylab/internal/master/servers/sshtest"
	"github.com/analitika-tech/mylab/internal/platform/secret"
)

func allowAll(netip.Addr) bool { return true }

func endpoint(t *testing.T, raw string) gitfetch.Endpoint {
	t.Helper()
	ep, err := gitfetch.ParseURL(raw)
	if err != nil {
		t.Fatalf("ParseURL(%q): %v", raw, err)
	}
	return ep
}

func paths(files []gitfetch.File) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}

var layout = map[string]string{
	"README.md":                     "# infra\n",
	"docs/README.md":                "# Company\n",
	"docs/network/README.md":        "# Network\n",
	"projects/a/docs/README.md":     "# A\n",
	"projects/a/playbooks/ping.yml": "- hosts: all\n",
	"projects/a/web/compose.yaml":   "services: {}\n",
	"projects/a/link":               "->docs/README.md",
	"projects/ab/secret.yml":        "not a's\n",
	"projects/b/docs/README.md":     "# B\n",
}

func withBig(files map[string]string) map[string]string {
	out := map[string]string{"projects/a/big.bin": strings.Repeat("x", 2<<20)}
	for k, v := range files {
		out[k] = v
	}
	return out
}

func TestFetchHTTP(t *testing.T) {
	for _, partial := range []bool{true, false} {
		t.Run(map[bool]string{true: "partial", false: "whole tree"}[partial], func(t *testing.T) {
			r := gitfetchtest.NewRepo(t, partial, withBig(layout))
			s := gitfetchtest.ServeHTTP(t, r, "", "")
			c := &gitfetch.Client{Allowed: allowAll}
			res, err := c.Fetch(context.Background(), gitfetch.Request{
				Endpoint: endpoint(t, s.URL+"/infra.git"),
				Branch:   "main",
				Folders:  []string{"projects/a/", "docs/", "projects/missing/"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if want := gitfetchtest.Run(t, r.Work, "rev-parse", "HEAD"); res.Commit != want {
				t.Errorf("Commit = %s, want %s", res.Commit, want)
			}
			if res.Subject != "First commit" {
				t.Errorf("Subject = %q", res.Subject)
			}
			want := []string{"docs/README.md", "docs/network/README.md", "projects/a/docs/README.md",
				"projects/a/playbooks/ping.yml", "projects/a/web/compose.yaml"}
			if got := paths(res.Files); !slices.Equal(got, want) {
				t.Errorf("Files = %v, want %v", got, want)
			}
			if f := res.Files[3]; string(f.Content) != "- hosts: all\n" || f.Size != 13 || len(f.Hash) != 40 {
				t.Errorf("ping.yml = %+v", f)
			}
			wantSkipped := []gitfetch.Skipped{
				{Path: "projects/a/big.bin", Reason: gitfetch.SkippedTooLarge, Size: 2 << 20},
				{Path: "projects/a/link", Reason: gitfetch.SkippedSymlink},
			}
			if !slices.Equal(res.Skipped, wantSkipped) {
				t.Errorf("Skipped = %+v, want %+v", res.Skipped, wantSkipped)
			}
			if !slices.Equal(res.Missing, []string{"projects/missing/"}) {
				t.Errorf("Missing = %v", res.Missing)
			}
			// A partial fetch asks for the commit and trees, then for the
			// blobs; the other, for the whole tree at once.
			if wantPosts := map[bool]int32{true: 2, false: 1}[partial]; s.Posts.Load() != wantPosts {
				t.Errorf("%d upload-pack requests, want %d", s.Posts.Load(), wantPosts)
			}
		})
	}
}

func TestFetchUnchanged(t *testing.T) {
	r := gitfetchtest.NewRepo(t, true, layout)
	s := gitfetchtest.ServeHTTP(t, r, "", "")
	c := &gitfetch.Client{Allowed: allowAll}
	head := gitfetchtest.Run(t, r.Work, "rev-parse", "HEAD")
	res, err := c.Fetch(context.Background(), gitfetch.Request{
		Endpoint: endpoint(t, s.URL+"/infra.git"), Branch: "main", Known: head, Folders: []string{""},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Unchanged || res.Commit != head || len(res.Files) != 0 || s.Posts.Load() != 0 {
		t.Errorf("res = %+v, %d posts; want unchanged at %s without a pack", res, s.Posts.Load(), head)
	}

	next := r.Commit(t, "Second", map[string]string{"docs/README.md": "# Company, again\n"})
	res, err = c.Fetch(context.Background(), gitfetch.Request{
		Endpoint: endpoint(t, s.URL+"/infra.git"), Branch: "main", Known: head, Folders: []string{"docs/"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Unchanged || res.Commit != next || res.Subject != "Second" || string(res.Files[0].Content) != "# Company, again\n" {
		t.Errorf("res = %+v, want the second commit", res)
	}
}

func TestFetchFailures(t *testing.T) {
	r := gitfetchtest.NewRepo(t, true, layout)
	open := gitfetchtest.ServeHTTP(t, r, "", "")
	private := gitfetchtest.ServeHTTP(t, r, "deploy", "s3cret")
	ctx := context.Background()
	tests := []struct {
		name   string
		client *gitfetch.Client
		req    gitfetch.Request
		code   string
	}{
		{"branch", &gitfetch.Client{Allowed: allowAll},
			gitfetch.Request{Endpoint: endpoint(t, open.URL+"/infra.git"), Branch: "nope"}, gitfetch.CodeBranchNotFound},
		{"repository", &gitfetch.Client{Allowed: allowAll},
			gitfetch.Request{Endpoint: endpoint(t, open.URL+"/other.git"), Branch: "main"}, gitfetch.CodeRepositoryUnavailable},
		{"no credentials", &gitfetch.Client{Allowed: allowAll},
			gitfetch.Request{Endpoint: endpoint(t, private.URL+"/infra.git"), Branch: "main"}, gitfetch.CodeAuthFailed},
		{"wrong token", &gitfetch.Client{Allowed: allowAll}, gitfetch.Request{
			Endpoint: endpoint(t, private.URL+"/infra.git"), Branch: "main",
			Credentials: gitfetch.Credentials{Username: "deploy", Token: secret.FromString("wrong")},
		}, gitfetch.CodeAuthFailed},
		{"guard", &gitfetch.Client{},
			gitfetch.Request{Endpoint: endpoint(t, open.URL+"/infra.git"), Branch: "main"}, gitfetch.CodeAddressNotAllowed},
		{"files", &gitfetch.Client{Allowed: allowAll, Limits: gitfetch.Limits{Bytes: 1 << 20, Files: 2, FileBytes: 1 << 20}},
			gitfetch.Request{Endpoint: endpoint(t, open.URL+"/infra.git"), Branch: "main", Folders: []string{""}},
			gitfetch.CodeTooManyFiles},
		{"bytes", &gitfetch.Client{Allowed: allowAll, Limits: gitfetch.Limits{Bytes: 200, Files: 100, FileBytes: 1 << 20}},
			gitfetch.Request{Endpoint: endpoint(t, open.URL+"/infra.git"), Branch: "main", Folders: []string{""}},
			gitfetch.CodeTooLarge},
		{"unreachable", &gitfetch.Client{Allowed: allowAll},
			gitfetch.Request{Endpoint: endpoint(t, "http://127.0.0.1:1/infra.git"), Branch: "main"}, gitfetch.CodeUnreachable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.client.Fetch(ctx, tt.req)
			e, ok := gitfetch.AsError(err)
			if !ok || e.Code != tt.code {
				t.Fatalf("Fetch = %v, want %s", err, tt.code)
			}
			if strings.Contains(e.Message, "s3cret") {
				t.Errorf("the message %q holds the token", e.Message)
			}
		})
	}

	res, err := (&gitfetch.Client{Allowed: allowAll}).Fetch(ctx, gitfetch.Request{
		Endpoint: endpoint(t, private.URL+"/infra.git"), Branch: "main", Folders: []string{"docs/"},
		Credentials: gitfetch.Credentials{Username: "deploy", Token: secret.FromString("s3cret")},
	})
	if err != nil || len(res.Files) != 2 {
		t.Errorf("Fetch with the token = %+v, %v; want docs/'s 2 files", res, err)
	}
}

func TestFetchSSH(t *testing.T) {
	r := gitfetchtest.NewRepo(t, true, layout)
	signer := gitfetchtest.NewSigner(t)
	s := gitfetchtest.ServeSSH(t, r, signer.PublicKey())
	c := &gitfetch.Client{Allowed: allowAll}
	ctx := context.Background()
	req := gitfetch.Request{
		Endpoint:    endpoint(t, "ssh://git@"+s.Address()+":"+strconv.Itoa(s.Port())+"/infra.git"),
		Branch:      "main",
		Credentials: gitfetch.Credentials{Signer: signer},
		Folders:     []string{"projects/a/"},
	}

	// Trusted on first use: the result says which key the server has.
	res, err := c.Fetch(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if res.HostKey == nil || !bytes.Equal(res.HostKey.Marshal(), s.HostKey().Marshal()) {
		t.Errorf("HostKey = %v, want the server's", res.HostKey)
	}
	want := []string{"projects/a/docs/README.md", "projects/a/playbooks/ping.yml", "projects/a/web/compose.yaml"}
	if got := paths(res.Files); !slices.Equal(got, want) {
		t.Errorf("Files = %v, want %v", got, want)
	}

	// Pinned, and unchanged.
	req.HostKey, req.Known = s.HostKey(), res.Commit
	if res, err = c.Fetch(ctx, req); err != nil || !res.Unchanged {
		t.Errorf("Fetch with the pinned key = %+v, %v; want unchanged", res, err)
	}

	// Another host key.
	other := sshtest.NewHostKey(t, ssh.KeyAlgoED25519)
	s.SetHostKeys(other)
	_, err = c.Fetch(ctx, req)
	if e, ok := gitfetch.AsError(err); !ok || e.Code != gitfetch.CodeHostKeyChanged ||
		!bytes.Equal(e.Presented.Marshal(), other.PublicKey().Marshal()) {
		t.Fatalf("Fetch after the key changed = %v, want host_key_changed with the new key", err)
	}

	// Another SSH key, and another repository.
	req.HostKey = other.PublicKey()
	bad := req
	bad.Credentials.Signer = gitfetchtest.NewSigner(t)
	if _, err := c.Fetch(ctx, bad); !hasCode(err, gitfetch.CodeAuthFailed) {
		t.Errorf("Fetch with another key = %v, want auth_failed", err)
	}
	bad = req
	bad.Endpoint = endpoint(t, "ssh://git@"+s.Address()+":"+strconv.Itoa(s.Port())+"/other.git")
	if _, err := c.Fetch(ctx, bad); !hasCode(err, gitfetch.CodeRepositoryUnavailable) {
		t.Errorf("Fetch of another repository = %v, want repository_unavailable", err)
	}
}

func hasCode(err error, code string) bool {
	e, ok := gitfetch.AsError(err)
	return ok && e.Code == code
}

func TestParseURL(t *testing.T) {
	tests := []struct {
		in, out, name string
		scheme        string
		port          int
	}{
		{"ssh://git@forgejo:2222/e2e/infra.git", "ssh://git@forgejo:2222/e2e/infra.git", "infra", "ssh", 2222},
		{"ssh://Forgejo.Example/e2e/infra", "ssh://git@forgejo.example/e2e/infra", "infra", "ssh", 22},
		{"git@github.com:org/repo.git", "git@github.com:org/repo.git", "repo", "ssh", 22},
		{"github.com:org/repo.git", "git@github.com:org/repo.git", "repo", "ssh", 22},
		{"https://github.com/org/repo.git", "https://github.com/org/repo.git", "repo", "https", 443},
		{"http://forgejo:3000/e2e/infra.git/", "http://forgejo:3000/e2e/infra.git/", "infra", "http", 3000},
		{"ssh://git@[::1]:22/r.git", "ssh://git@[::1]/r.git", "r", "ssh", 22},
	}
	for _, tt := range tests {
		ep, err := gitfetch.ParseURL(tt.in)
		if err != nil {
			t.Errorf("ParseURL(%q): %v", tt.in, err)
			continue
		}
		if ep.String() != tt.out || ep.Name() != tt.name || ep.Scheme != tt.scheme || ep.Port != tt.port {
			t.Errorf("ParseURL(%q) = %s (%s, %s, %d), want %s (%s, %s, %d)", tt.in, ep, ep.Name(), ep.Scheme, ep.Port,
				tt.out, tt.name, tt.scheme, tt.port)
		}
	}
	for _, bad := range []string{
		"", "file:///tmp/r.git", "git://host/r.git", "https://user:pw@host/r.git", "https://user@host/r.git",
		"https://host/r.git?x=1", "https://host/r.git#f", "https://host/", "ssh://git:pw@host/r.git",
		"host:", "/tmp/r.git", "https://bad host/r.git", "https://host:99999/r.git",
	} {
		if _, err := gitfetch.ParseURL(bad); err == nil {
			t.Errorf("ParseURL(%q) succeeded", bad)
		}
	}
}
