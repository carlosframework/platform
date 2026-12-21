package version

import "crypto/tls"

func tlsGuardCurveAddr(cfg *tls.Config) *[]tls.CurveID {
	p := &cfg.CurvePreferences
	return p
}
