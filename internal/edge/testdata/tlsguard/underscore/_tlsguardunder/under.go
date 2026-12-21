package tlsguardunder

import "crypto/tls"

func init() {
	cfg := &tls.Config{}
	cfg.MaxVersion = tls.VersionTLS12
	_ = cfg
}
