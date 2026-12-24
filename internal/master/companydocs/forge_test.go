package companydocs

import "testing"

// The forge's web page of a file at a commit, as the repository's URL tells
// it.
func TestForgeURL(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	for _, tt := range []struct {
		repo, path string
		dir        bool
		want       string
	}{
		{"ssh://git@forge.example.test:2222/example/handbook.git", "docs/a b/notes.md", false,
			"https://forge.example.test/example/handbook/src/commit/" + sha + "/docs/a%20b/notes.md"},
		{"git@forgejo.example:acme/infra.git", "docs", true, "https://forgejo.example/acme/infra/src/commit/" + sha + "/docs"},
		{"https://gitea.example:8443/acme/infra", "x.md", false, "https://gitea.example:8443/acme/infra/src/commit/" + sha + "/x.md"},
		{"http://forgejo:3000/e2e/company.git", "", true, "http://forgejo:3000/e2e/company/src/commit/" + sha},
		{"https://github.com/acme/infra.git", "docs/x.md", false, "https://github.com/acme/infra/blob/" + sha + "/docs/x.md"},
		{"git@github.com:acme/infra.git", "docs", true, "https://github.com/acme/infra/tree/" + sha + "/docs"},
		{"https://gitlab.com/acme/group/infra.git", "docs/x.md", false, "https://gitlab.com/acme/group/infra/-/blob/" + sha + "/docs/x.md"},
		{"ssh://git@[2001:db8::1]:2222/acme/infra.git", "x", false, "https://[2001:db8::1]/acme/infra/src/commit/" + sha + "/x"},
	} {
		f, ok := forgeOf(tt.repo)
		if !ok {
			t.Errorf("forgeOf(%s) tells no forge", tt.repo)
			continue
		}
		if got := f.url(sha, tt.path, tt.dir); got != tt.want {
			t.Errorf("forgeOf(%s).url(%s, %v) = %s, want %s", tt.repo, tt.path, tt.dir, got, tt.want)
		}
	}
	if _, ok := forgeOf("file:///tmp/x.git"); ok {
		t.Error("a file URL tells a forge")
	}
}
