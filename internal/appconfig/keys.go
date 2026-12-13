package appconfig

import (
	"crypto/ecdh"
	"fmt"

	"github.com/carlosframework/platform/internal/secretseal"
)

// The environment variables that hold a process's secrets keys: the P-256
// key v1 and CSB2 envelopes are sealed to, and the post-quantum KEM seed
// CSB3 envelopes are sealed to.
const (
	secretsKeyVar    = "CARLOS_SECRETS_KEY"
	secretsKEMKeyVar = "CARLOS_SECRETS_KEM_KEY"
)

// kemKeyProblemText is KEMProblem's text, the parse diagnostic boxes log
// and OpenKeys returns for a CSB3 secret (kemKeyError). It names the
// variable, never the value. carlos secrets status prints its own approved
// line instead (status.kemproblem).
const kemKeyProblemText = "CARLOS_SECRETS_KEM_KEY is set but is not a valid key; CSB3 secrets will not open here"

// Keys is the private keys one process opens secrets envelopes with. Only
// LoadKeys builds one: the zero Keys holds no key and opens nothing, and
// there is no other way to put a key in it, so every opener reads the same
// variables the same way.
type Keys struct {
	p256   *ecdh.PrivateKey
	kem    *secretseal.PrivateKey
	kemErr error
}

// LoadKeys reads CARLOS_SECRETS_KEY and CARLOS_SECRETS_KEM_KEY through
// getenv. A variable that is not set is a missing key, not an error.
//
// A CARLOS_SECRETS_KEY that does not parse is an error, as it has always
// been at every site that reads it. A CARLOS_SECRETS_KEM_KEY that does not
// parse is not: the KEM key stays missing and KEMProblem says why, so a bad
// new key never stops the CSB2 secrets every box delivers today.
//
// The one populated Keys literal in production is the return here
// (TestBoxOpenersUseLoadedKeys).
func LoadKeys(getenv func(string) string) (Keys, error) {
	var p256 *ecdh.PrivateKey
	if raw := getenv(secretsKeyVar); raw != "" {
		p, err := ParsePrivateKey(raw, secretsKeyVar)
		if err != nil {
			return Keys{}, err
		}
		p256 = p
	}
	var kem *secretseal.PrivateKey
	var kemErr error
	if raw := getenv(secretsKEMKeyVar); raw != "" {
		p, err := secretseal.ParsePrivateKey(raw)
		if err != nil {
			// secretseal's parse errors say what is wrong with the key
			// (not base64, wrong length) and never quote it.
			kemErr = fmt.Errorf("%s: %w", kemKeyProblemText, err)
		} else {
			kem = p
		}
	}
	return Keys{p256: p256, kem: kem, kemErr: kemErr}, nil
}

// P256 is the CARLOS_SECRETS_KEY private key, nil when not set.
func (k Keys) P256() *ecdh.PrivateKey { return k.p256 }

// KEM is the CARLOS_SECRETS_KEM_KEY private key, nil when not set or when
// it did not parse (see KEMProblem).
func (k Keys) KEM() *secretseal.PrivateKey { return k.kem }

// KEMProblem is non-nil when CARLOS_SECRETS_KEM_KEY was set but did not
// parse.
func (k Keys) KEMProblem() error { return k.kemErr }

// None reports that neither key is held.
func (k Keys) None() bool { return k.p256 == nil && k.kem == nil }
