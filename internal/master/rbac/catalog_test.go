package rbac_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/analitika-tech/myLab/internal/master/rbac"
)

var update = flag.Bool("update", false, "rewrite testdata/catalog.golden from the catalog")

// goldenPermission is a permission of the catalog, as
// testdata/catalog.golden records it.
type goldenPermission struct {
	Name        string `json:"name"`
	Scope       string `json:"scope"`
	Description string `json:"description"`
	Sensitive   bool   `json:"sensitive"`
	Restricted  bool   `json:"restricted"`
}

// TestCatalogGolden keeps the catalog the same as testdata/catalog.golden,
// so that a change to it shows in review. A change that's intended updates
// DESIGN §7.1 too, and rewrites the file:
//
//	go test ./internal/master/rbac -run TestCatalogGolden -update
func TestCatalogGolden(t *testing.T) {
	var perms []goldenPermission
	for _, d := range rbac.Catalog() {
		perms = append(perms, goldenPermission{
			Name:        string(d.Name),
			Scope:       string(d.Scope),
			Description: d.Description,
			Sensitive:   d.Sensitive,
			Restricted:  d.Restricted,
		})
	}
	got, err := json.MarshalIndent(perms, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	golden := filepath.Join("testdata", "catalog.golden")
	if *update {
		if err := os.WriteFile(golden, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden) //nolint:gosec // G304: the file is the test's golden file.
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("the catalog isn't %s. If the change is intended, update DESIGN §7.1, and rewrite the file with -update. The catalog:\n%s",
			golden, got)
	}
}

// designPermission is a permission's name in DESIGN §7.1's table: two
// parts, or three, as alerts.checks.manage (ALR-04).
var designPermission = regexp.MustCompile("`([a-z_]+(?:\\.[a-z_]+){1,2})`")

// TestCatalogMatchesDesign keeps the catalog the same as DESIGN §7.1's
// table: the same permissions, in the same order, with the same scopes and
// flags. The descriptions say the same as the table's Grants column, in
// whole sentences.
func TestCatalogMatchesDesign(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "DESIGN.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(doc), "\n### 7.1 Permission catalog\n")
	section, _, _ = strings.Cut(section, "\n### ")
	if !ok {
		t.Fatal("DESIGN.md has no §7.1")
	}
	// Each row is a permission, or several of the same scope and flags:
	// | `servers.read`, `servers.create` | project | grants | sensitive |
	var design []string
	for line := range strings.SplitSeq(section, "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) != 6 {
			t.Fatalf("DESIGN §7.1 has a row of %d cells, not 4: %s", len(cells)-2, line)
		}
		scope, flags := strings.TrimSpace(cells[2]), strings.TrimSpace(cells[4])
		switch flags {
		case "", "sensitive", "restricted", "sensitive, restricted":
		default:
			t.Fatalf("DESIGN §7.1 has the flags %q, not sensitive or restricted: %s", flags, line)
		}
		names := designPermission.FindAllStringSubmatch(cells[1], -1)
		if len(names) == 0 {
			t.Fatalf("DESIGN §7.1 has a row without a permission: %s", line)
		}
		for _, m := range names {
			design = append(design, strings.TrimSpace(m[1]+" "+scope+" "+flags))
		}
	}
	var code []string
	for _, d := range rbac.Catalog() {
		var flags []string
		if d.Sensitive {
			flags = append(flags, "sensitive")
		}
		if d.Restricted {
			flags = append(flags, "restricted")
		}
		code = append(code, strings.TrimSpace(fmt.Sprintf("%s %s %s", d.Name, d.Scope, strings.Join(flags, ", "))))
	}
	for i := range max(len(design), len(code)) {
		var d, c string
		if i < len(design) {
			d = design[i]
		}
		if i < len(code) {
			c = code[i]
		}
		if d != c {
			t.Errorf("permission %d: DESIGN §7.1 has %q, and the catalog %q", i+1, d, c)
		}
	}
}

func TestLookup(t *testing.T) {
	if d, ok := rbac.Lookup(rbac.ServersRead); !ok || d.Name != rbac.ServersRead || d.Scope != rbac.ScopeProject || d.Sensitive || d.Restricted {
		t.Errorf("Lookup(servers.read) = %+v, %v; want the ordinary project permission", d, ok)
	}
	if d, ok := rbac.Lookup(rbac.RolesManage); !ok || d.Scope != rbac.ScopePlatform || !d.Restricted {
		t.Errorf("Lookup(roles.manage) = %+v, %v; want the restricted platform permission", d, ok)
	}
	if d, ok := rbac.Lookup(rbac.DeploymentsCreate); !ok || !d.Sensitive {
		t.Errorf("Lookup(deployments.create) = %+v, %v; want a sensitive permission", d, ok)
	}
	if d, ok := rbac.Lookup("servers.reboot"); ok {
		t.Errorf("Lookup(servers.reboot) = %+v, true; want no permission", d)
	}
	// Catalog returns a copy, which the caller may change.
	c := rbac.Catalog()
	c[0].Name = "projects.destroy"
	if got := rbac.Catalog()[0].Name; got != rbac.ProjectsCreate {
		t.Errorf("after a change to a copy, the catalog starts with %s", got)
	}
}
