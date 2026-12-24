// Command labctl is the command-line client of a myLab master: it covers the
// master's API from a terminal, signed in through the web UI (LATER-02).
// The served docs describe it (docs/site/cli/), and package labctl holds its commands.
package main

import (
	"os"

	"github.com/analitika-tech/myLab/internal/labctl"
)

func main() {
	os.Exit(labctl.Main())
}
