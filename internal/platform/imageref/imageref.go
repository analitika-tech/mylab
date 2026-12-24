// Package imageref reads container image references, as Swarm's specs and
// Compose files write them: the digest that pins one (MON-04), which the
// worker's views and refreshes report.
package imageref

import "strings"

// Split returns the reference without what follows its @, and the digest
// there, when it's sha256: and 64 lower-case hex characters: "" otherwise,
// as for a reference that isn't pinned. For a multi-platform image, the
// digest that docker stack deploy and docker service update pin is the
// index's: the one that the registry lists for the tag.
func Split(ref string) (image, digest string) {
	image, after, pinned := strings.Cut(ref, "@")
	if !pinned || !ValidDigest(after) {
		return image, ""
	}
	return image, after
}

// Digest returns the digest that pins the reference, as Split does, or nil
// when it isn't pinned: the protocol's form of a digest.
func Digest(ref string) *string {
	if _, d := Split(ref); d != "" {
		return &d
	}
	return nil
}

// ValidDigest reports whether d is sha256: and 64 lower-case hex
// characters.
func ValidDigest(d string) bool {
	hex, ok := strings.CutPrefix(d, "sha256:")
	if !ok || len(hex) != 64 {
		return false
	}
	for _, c := range hex {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Pinned reports whether the reference names its image by digest, after
// an @, as a Compose file's image may: such an image never moves, so a
// refresh has nothing to do (DEP-07).
func Pinned(ref string) bool {
	return strings.Contains(ref, "@")
}

// Domain returns the registry's host of an image reference, in lower
// case, as Docker reads it: the first component when it has a dot or a
// port, or is localhost, and docker.io otherwise, Docker Hub's index.docker.io
// included.
func Domain(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.IndexByte(ref, '/'); i > 0 {
		if first := ref[:i]; strings.ContainsAny(first, ".:") || first == "localhost" {
			if d := strings.ToLower(first); d != "index.docker.io" {
				return d
			}
		}
	}
	return "docker.io"
}

// Normalize returns an image reference in the form that two references of
// the same image share, for a service's webhook to compare the image that
// a registry says was pushed with the service's (DEP-07): Docker Hub's
// hosts, none, docker.io and index.docker.io, as docker.io, with library/
// before a repository of one component; the host and the repository in
// lower case; and latest for a missing tag, which keeps its case. It
// reports false for a reference pinned by digest, which names no tag,
// and for one that isn't an image's.
func Normalize(ref string) (string, bool) {
	if ref == "" || Pinned(ref) || strings.ContainsAny(ref, " \t\r\n") {
		return "", false
	}
	name, tag := ref, "latest"
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		name, tag = ref[:i], ref[i+1:]
	}
	if tag == "" || name == "" {
		return "", false
	}
	// The first component is the host unless the image is Docker Hub's
	// without one.
	domain, path := Domain(name), name
	if first, rest, ok := strings.Cut(name, "/"); ok &&
		(domain != "docker.io" || strings.EqualFold(first, "docker.io") || strings.EqualFold(first, "index.docker.io")) {
		path = rest
	}
	path = strings.ToLower(path)
	if path == "" || strings.HasPrefix(path, "/") || strings.HasSuffix(path, "/") {
		return "", false
	}
	if domain == "docker.io" && !strings.Contains(path, "/") {
		path = "library/" + path
	}
	return domain + "/" + path + ":" + tag, true
}
