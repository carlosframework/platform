// Package version carries the build identity stamped at link time.
package version

import "runtime/debug"

// Build is the git short sha of the release, or "dev" for local builds.
// Set via -ldflags "-X github.com/carlosframework/platform/internal/version.Build=<sha>".
var Build = "dev"

// Commit is the full git commit the build was made from, when the build
// stamps it: -ldflags "-X github.com/carlosframework/platform/internal/version.Commit=<sha>".
// make build and make build-console stamp it. Release builds from a linked
// worktree run with -buildvcs=false, so Go records no vcs.revision of its
// own, and without this the hostname history's floor named no commit
// (#442).
var Commit = ""

// Revision is the commit this binary was built from: Commit when the build
// stamped one, else Go's vcs.revision build setting, else "".
func Revision() string {
	if Commit != "" {
		return Commit
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, kv := range bi.Settings {
			if kv.Key == "vcs.revision" {
				return kv.Value
			}
		}
	}
	return ""
}
