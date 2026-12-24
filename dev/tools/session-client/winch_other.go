//go:build !unix

package main

// watchSize doesn't watch: the platform has no SIGWINCH.
func watchSize(func()) (stop func()) {
	return func() {}
}
