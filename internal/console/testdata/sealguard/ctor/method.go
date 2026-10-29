// A negative fixture of TestOnlySealKeyForBuildsSealers, laid over
// internal/appconfig: a new method on Sealer that fills a zero sealer's
// fields from its arguments. Every method may touch the receiver it is
// declared on, so without a named list of Sealer's own methods this would be
// a second constructor: `var s appconfig.Sealer; s.SealGuardFill(pub, b)`.
package appconfig

import "crypto/ecdh"

func (s *Sealer) SealGuardFill(pub *ecdh.PublicKey, b Binding) {
	if s.pub != nil {
		return
	}
	s.pub, s.fp, s.binding, s.bound = pub, KeyFingerprint(pub), b, true
}
