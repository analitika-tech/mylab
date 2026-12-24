package cliinstall_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/analitika-tech/mylab/internal/platform/cliinstall"
)

// The served docs' Install labctl, docs/site/cli/install.md, shows the
// commands as they are, with %%public_url%%, which the master fills in with
// its own URL.
func TestDocs(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "site", "cli", "install.md"))
	if err != nil {
		t.Fatal(err)
	}
	filled := strings.ReplaceAll(string(doc), "%%public_url%%", "https://lab.example.com")
	for _, cmd := range []string{
		cliinstall.Command("https://lab.example.com", "darwin", "arm64"),
		cliinstall.Command("https://lab.example.com", "linux", "amd64"),
		cliinstall.Command("https://lab.example.com", "windows", "amd64"),
		cliinstall.PathCommand("windows"),
	} {
		if !strings.Contains(filled, "\n"+cmd+"\n") {
			t.Errorf("docs/site/cli/install.md doesn't have the command %s", cmd)
		}
	}
}

// A URL is one word of the shell, whatever is in it.
func TestQuoting(t *testing.T) {
	const url = `https://lab.example.com/it's $(id)`
	if cmd := cliinstall.Command(url, "linux", "amd64"); !strings.Contains(cmd, `'https://lab.example.com/it'\''s $(id)/api/v1/cli/downloads/linux/amd64'`) {
		t.Errorf("the shell's command is %s", cmd)
	}
	if cmd := cliinstall.Command(url, "windows", "amd64"); !strings.Contains(cmd, `'https://lab.example.com/it''s $(id)/api/v1/cli/downloads/windows/amd64'`) {
		t.Errorf("PowerShell's command is %s", cmd)
	}
	if cliinstall.PathCommand("darwin") != "" || cliinstall.PathCommand("linux") != "" {
		t.Error("macOS or Linux has a command for the path")
	}
}
