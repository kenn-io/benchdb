// Package buildinfo reports the release and source revision the binary was
// built from.
package buildinfo

import (
	"cmp"
	"fmt"
	"runtime/debug"
	"strings"
)

// Service is the name BenchDB reports to tools that look for it.
const Service = "benchdb"

// Release and image builds set these at link time, since their source has no
// .git directory:
//
//	-ldflags "-X go.kenn.io/benchdb/internal/buildinfo.revision=<commit>"
//
// Release automation outside this repository uses the names, so keep them.
var (
	version  string // the release tag, such as v1.2.3
	revision string
	date     string // when the revision was committed
)

// Version returns the release tag, or "dev" for a build without a release.
func Version() string {
	return cmp.Or(version, "dev")
}

// Summary describes the build in one line, such as
// "v1.2.3 (0123456789ab, 2026-12-29T10:00:00Z)".
func Summary() string {
	name := Version()
	var details []string
	if r := Revision(); r != "" {
		details = append(details, r[:min(len(r), 12)])
	}
	if date != "" {
		details = append(details, date)
	}
	if len(details) == 0 {
		return name
	}
	return fmt.Sprintf("%s (%s)", name, strings.Join(details, ", "))
}

// Revision returns the git commit the binary was built from, or "" when the
// build recorded none. A local `go build` in a checkout records it without a
// link flag.
func Revision() string {
	if revision != "" {
		return revision
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value
		}
	}
	return ""
}
