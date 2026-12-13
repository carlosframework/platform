package hostfiles

import ss "github.com/carlosframework/platform/internal/secretseal"

// kgAliasedOpen opens a CSB3 envelope through an aliased import of
// secretseal, outside OpenKeys.
func kgAliasedOpen(k *ss.PrivateKey, raw []byte) ([]byte, error) {
	return ss.Open(k, ss.Binding{Account: "bab", App: "shop"}, raw)
}
