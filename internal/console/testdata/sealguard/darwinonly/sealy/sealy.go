//go:build darwin

// A negative fixture of TestOnlySealKeyForBuildsSealers: a package whose
// every file is for darwin. A linux listing of the module leaves the whole
// package out, so neither the type-checked scan nor the linux build's
// ignored files ever see it; the guard's walk of the source tree must.
package sealy

import (
	"crypto/ecdh"

	"github.com/carlosframework/platform/internal/appconfig"
)

func SealAnything(pub *ecdh.PublicKey, b appconfig.Binding) appconfig.Sealer {
	return appconfig.NewSealer(pub, b, true)
}
