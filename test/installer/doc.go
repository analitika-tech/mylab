// Package installer tests install.sh, the script that installs a release
// (packaging/install/), as build/installer.sh makes it for a release.
//
//   - check.sh, "make installer-check", runs shellcheck on it, and the tests
//     of this package in containers of Debian, Ubuntu and Rocky Linux, as
//     root, as a user with sudo and as one without, on a terminal of their
//     own. A script stands in for docker (testdata/docker): nothing is
//     installed for real.
//   - smoke.sh, "make installer-smoke", installs the platform's image for
//     real, in the dev lab's "VM" with Docker Engine.
package installer
