// A negative fixture of TestOnlySealKeyForBuildsSealers, laid over
// internal/console: the same seal through an aliased import, as a call and
// as a package-level function value.
package console

import (
	"crypto/ecdh"

	ac "github.com/carlosframework/platform/internal/appconfig"
)

var sealGuardValue = ac.Seal

func sealGuardAliased(pub *ecdh.PublicKey, plaintext []byte) (string, error) {
	return ac.SealBound(pub, ac.Binding{Account: "bab", App: "shop"}, plaintext)
}
