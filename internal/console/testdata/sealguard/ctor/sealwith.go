// A negative fixture of TestOnlySealKeyForBuildsSealers, laid over
// internal/appconfig: an exported helper that seals to any key through the
// unexported core, sealWith.
package appconfig

import "crypto/ecdh"

func SealGuardAny(pub *ecdh.PublicKey, plaintext []byte) (string, error) {
	eph, nonce, err := freshEphemeral()
	if err != nil {
		return "", err
	}
	return sealWith(eph, nonce, pub, "", hkdfInfo, nil, plaintext)
}
