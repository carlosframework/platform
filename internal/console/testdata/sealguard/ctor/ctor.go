// A negative fixture of TestOnlySealKeyForBuildsSealers, laid over
// internal/appconfig: a second constructor that builds a Sealer literal.
package appconfig

import "crypto/ecdh"

func sealGuardSealer(pub *ecdh.PublicKey, b Binding) Sealer {
	return Sealer{pub: pub, binding: b, bound: true}
}
