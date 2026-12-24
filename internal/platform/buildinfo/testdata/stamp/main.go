// Command stamp prints the build information, for TestLinkerStamping.
package main

import (
	"os"

	"github.com/analitika-tech/myLab/internal/platform/buildinfo"
)

func main() {
	if _, err := buildinfo.Get().WriteTo(os.Stdout); err != nil {
		os.Exit(1)
	}
}
