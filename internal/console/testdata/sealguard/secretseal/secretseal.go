// A negative fixture of TestOnlySealKeyForBuildsSealers, laid over
// internal/console: a CSB3 seal to a KEM key of the caller's own choosing,
// as a call to secretseal.Seal and as a package-level function value of
// secretseal.SealSuite, both bypassing sealKeyFor.
package console

import "github.com/carlosframework/platform/internal/secretseal"

var sealGuardPQValue = secretseal.SealSuite

func sealGuardPQ(pub *secretseal.PublicKey) (string, error) {
	return secretseal.Seal(pub, secretseal.Binding{Account: "bab", App: "shop"}, []byte("x"))
}
