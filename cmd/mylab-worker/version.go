package main

import (
	"fmt"

	"github.com/analitika-tech/mylab/internal/platform/buildinfo"
	"github.com/analitika-tech/mylab/protocol"
)

// protocolVersions are the versions of the worker protocol (DESIGN §9) that
// the worker speaks.
var protocolVersions = []int{protocol.Version}

// version prints the build information and the protocol versions, as
// "key: value" lines, or as JSON with --json.
func version(args []string, e env) int {
	fs, _ := newFlags("version", "version [--json]", e, false)
	asJSON := fs.Bool("json", false, "prints JSON")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	info := buildinfo.Get()
	if *asJSON {
		if err := printJSON(e.stdout, struct {
			buildinfo.Info
			ProtocolVersions []int `json:"protocol_versions"`
		}{info, protocolVersions}); err != nil {
			return exitTransient
		}
		return exitOK
	}
	if _, err := info.WriteTo(e.stdout); err != nil {
		return exitTransient
	}
	if _, err := fmt.Fprintf(e.stdout, "protocol_versions: %s\n", joinInts(protocolVersions)); err != nil {
		return exitTransient
	}
	return exitOK
}

// joinInts returns the numbers, separated by ", ".
func joinInts(ns []int) string {
	s := ""
	for i, n := range ns {
		if i > 0 {
			s += ", "
		}
		s += fmt.Sprint(n)
	}
	return s
}
