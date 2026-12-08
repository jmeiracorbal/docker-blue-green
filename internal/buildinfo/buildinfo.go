// Package buildinfo owns the version and commit embedded in distributed binaries.
package buildinfo

import (
	"fmt"
	"regexp"
)

// Release builds set both values through the Go linker. An unstamped local
// build identifies itself explicitly as development, not as a published release.
var (
	version = "development"
	revision = "unversioned"
)

// Version returns the build's release tag (or development).
func Version() string { return version }

// Revision returns the full source commit (or unversioned).
func Revision() string { return revision }

// String is the stable human-readable CLI version representation.
func String() string {
	return fmt.Sprintf("bluegreen %s (%s)", Version(), Revision())
}

var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// RequireRevision refuses generation of deployable workflows from an
// unidentified executable. Build or install a revision-stamped binary.
func RequireRevision() (string, error) {
	if !ValidRevision(revision) {
		return "", fmt.Errorf("engine revision is unavailable; use a release binary or a revision-stamped source build")
	}
	return revision, nil
}

func ValidRevision(value string) bool { return commitPattern.MatchString(value) }
