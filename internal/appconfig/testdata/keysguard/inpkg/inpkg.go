package appconfig

import "crypto/ecdh"

// renderP256Only opens a CSB2 body with the P-256 opener directly: a
// second opener inside appconfig, beside OpenKeys. The guard must name it.
func renderP256Only(priv *ecdh.PrivateKey, b Binding, raw []byte) { openP256(priv, b, raw, true) }
