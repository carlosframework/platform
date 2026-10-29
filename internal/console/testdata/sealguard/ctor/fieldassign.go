// A negative fixture of TestOnlySealKeyForBuildsSealers, laid over
// internal/appconfig: a second constructor that fills a zero Sealer field by
// field, with no literal, and exports it.
package appconfig

import "crypto/ecdh"

func SealGuardFieldSealer(pub *ecdh.PublicKey, b Binding) Sealer {
	var s Sealer
	s.pub, s.fp, s.binding, s.bound = pub, KeyFingerprint(pub), b, true
	return s
}
