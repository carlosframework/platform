//go:build plan9

package version

import "crypto/tls"

// No shipped target compiles this file, so no load type-checks it.
func tlsGuardIgnored(cfg *tls.Config) {
	cfg.CurvePreferences = nil
}
