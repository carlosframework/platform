package vendor

import "crypto/tls"

// A production package named vendor below the module root: go builds it,
// so the guard must walk into it.
func tlsGuardNestedVendor() *tls.Config {
	return &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519}}
}
