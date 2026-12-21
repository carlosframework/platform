package version

import "crypto/tls"

func tlsGuardMaxV12(cfg *tls.Config) {
	cfg.MaxVersion = tls.VersionTLS12
}
