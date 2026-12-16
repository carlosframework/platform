package signin

import "crypto/ecdh"

// SealWithInfo exposes the sealing core to the external tests.
func SealWithInfo(eph *ecdh.PrivateKey, nonce []byte, pub *ecdh.PublicKey, info string, aad, pt []byte) (string, error) {
	return sealWith(eph, nonce, pub, info, aad, pt)
}
