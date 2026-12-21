package tlsguardtd

import "crypto/tls"

func init() {
	cfg := &tls.Config{}
	cfg.CurvePreferences = []tls.CurveID{tls.CurveP256}
	_ = cfg
}
