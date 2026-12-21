package version

import "crypto/tls"

func tlsGuardCurveAppend(cfg *tls.Config) {
	cfg.CurvePreferences = append(cfg.CurvePreferences, tls.X25519)
}
