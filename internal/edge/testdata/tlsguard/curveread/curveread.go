package version

import "crypto/tls"

func tlsGuardCurveRead(cfg *tls.Config) {
	_ = len(cfg.CurvePreferences)
}
