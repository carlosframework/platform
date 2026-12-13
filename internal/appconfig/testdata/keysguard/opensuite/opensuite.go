package host

import "github.com/carlosframework/platform/internal/secretseal"

// pqSuite is the CSB3 suite opener as a package-level function value, and
// kgOpenSuite calls it: both bypass secretseal.Open and OpenKeys.
var pqSuite = secretseal.OpenSuite

func kgOpenSuite(k *secretseal.PrivateKey, enc, ct []byte) ([]byte, error) {
	return secretseal.OpenSuite(k, nil, nil, enc, ct)
}
