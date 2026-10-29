// A negative fixture of TestOnlySealKeyForBuildsSealers, laid over
// internal/console: a seal to a key of the caller's own choosing.
package console

import "github.com/carlosframework/platform/internal/appconfig"

func sealGuardArbitrary(pubB64 string, plaintext []byte) (appconfig.Var, error) {
	pub, err := appconfig.ParsePublicKey(pubB64, "fixture")
	if err != nil {
		return appconfig.Var{}, err
	}
	b := appconfig.Binding{Account: "bab", App: "shop"}
	return appconfig.NewSealer(pub, b, true).Seal(b, plaintext)
}
