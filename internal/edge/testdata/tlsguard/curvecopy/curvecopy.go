package version

import "crypto/tls"

func tlsGuardCurveCopy(cfg *tls.Config, x []tls.CurveID) {
	copy(cfg.CurvePreferences, x)
}
