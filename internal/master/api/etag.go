package api

import "strings"

// MatchesETag reports whether an If-None-Match header names the ETag, or any:
// then the client's copy is current, and a download answers 304.
func MatchesETag(ifNoneMatch, etag string) bool {
	for t := range strings.SplitSeq(ifNoneMatch, ",") {
		t = strings.TrimPrefix(strings.TrimSpace(t), "W/")
		if t == "*" || t == etag {
			return true
		}
	}
	return false
}
