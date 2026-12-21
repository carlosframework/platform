package version

import "crypto/tls"

// Capping at TLS 1.3 is no cap at all: the guard allows it.
func tlsGuardMaxV13(cfg *tls.Config) {
	cfg.MaxVersion = tls.VersionTLS13
}
