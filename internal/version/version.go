// Package version carries the build identity stamped at link time.
package version

// Build is the git short sha of the release, or "dev" for local builds.
// Set via -ldflags "-X github.com/carlosframework/platform/internal/version.Build=<sha>".
var Build = "dev"
