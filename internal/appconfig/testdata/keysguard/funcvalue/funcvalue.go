package host

import (
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/secretseal"
)

// pqOpen is the CSB3 opener as a package-level function value, and
// kgParseByValue takes the P-256 parser as one inside a function: uses by
// identity, with no call.
var pqOpen = secretseal.Open

func kgParseByValue() {
	f := appconfig.ParsePrivateKey
	_ = f
}
