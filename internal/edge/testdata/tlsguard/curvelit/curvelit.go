package version

import "crypto/tls"

// A config literal that names the curves: the classical fallback order then
// stops being Go's to choose, and a later edit drops the hybrid group.
func tlsGuardCurveLit() *tls.Config {
	return &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519MLKEM768}}
}
