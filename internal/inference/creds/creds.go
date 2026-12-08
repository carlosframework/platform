// Package creds holds the inference gateway's two bearer formats.
//
// An app key is long-lived and belongs to one app:
//
//	cik1.<account>.<app>.<generation: 16 hex>.<secret: 43 base64url>
//
// A task token is short-lived and belongs to one grant:
//
//	cit1.<grant: 16 hex>.<secret: 43 base64url>
//
// No field can contain a dot, so splitting on dots and demanding the exact
// part count is unambiguous (the shape internal/doorkey uses). Only the
// SHA-256 of a secret is ever stored; Equal checks a presented secret
// against that hash in constant time.
package creds

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/carlosframework/platform/internal/controlname"
)

const (
	appKeyScheme    = "cik1"
	taskTokenScheme = "cit1"
)

var (
	hex16Re  = regexp.MustCompile(`^[0-9a-f]{16}$`)
	secretRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// ErrMalformed is returned for any token, name or grant id that does not
// have the exact shape. Callers compare with errors.Is.
var ErrMalformed = errors.New("inference: malformed credential")

// AppKey is a parsed cik1 key. Generation names this key among the app's
// keys; Secret is the part only the holder knows.
type AppKey struct{ Account, App, Generation, Secret string }

// TaskToken is a parsed cit1 token. Grant is the 16-hex grant id.
type TaskToken struct{ Grant, Secret string }

// NewAppKey mints a key for account/app with a random 16-hex generation and
// a random 32-byte secret. token is shown to the minter once; hashHex is
// what gets stored.
func NewAppKey(account, app string) (token string, k AppKey, hashHex string, err error) {
	if !controlname.ValidAccount(account) || !controlname.ValidApp(app) {
		return "", AppKey{}, "", fmt.Errorf("%w: invalid account or app %q/%q", ErrMalformed, account, app)
	}
	gen, err := randomHex16()
	if err != nil {
		return "", AppKey{}, "", err
	}
	secret, err := randomSecret()
	if err != nil {
		return "", AppKey{}, "", err
	}
	k = AppKey{Account: account, App: app, Generation: gen, Secret: secret}
	token = strings.Join([]string{appKeyScheme, account, app, gen, secret}, ".")
	return token, k, Hash(secret), nil
}

// ParseAppKey splits a cik1 key, refusing anything but exactly five parts
// each of the right shape.
func ParseAppKey(token string) (AppKey, error) {
	f := strings.Split(token, ".")
	if len(f) != 5 || f[0] != appKeyScheme || !controlname.ValidAccount(f[1]) ||
		!controlname.ValidApp(f[2]) || !hex16Re.MatchString(f[3]) || !secretRe.MatchString(f[4]) {
		return AppKey{}, ErrMalformed
	}
	return AppKey{Account: f[1], App: f[2], Generation: f[3], Secret: f[4]}, nil
}

// NewTaskToken mints a token for grant, which must be a 16-hex grant id
// (see NewGrantID). hashHex is what gets stored.
func NewTaskToken(grant string) (token string, hashHex string, err error) {
	if !hex16Re.MatchString(grant) {
		return "", "", fmt.Errorf("%w: invalid grant id %q", ErrMalformed, grant)
	}
	secret, err := randomSecret()
	if err != nil {
		return "", "", err
	}
	return strings.Join([]string{taskTokenScheme, grant, secret}, "."), Hash(secret), nil
}

// ParseTaskToken splits a cit1 token, refusing anything but exactly three
// parts each of the right shape.
func ParseTaskToken(token string) (TaskToken, error) {
	f := strings.Split(token, ".")
	if len(f) != 3 || f[0] != taskTokenScheme || !hex16Re.MatchString(f[1]) || !secretRe.MatchString(f[2]) {
		return TaskToken{}, ErrMalformed
	}
	return TaskToken{Grant: f[1], Secret: f[2]}, nil
}

// NewGrantID returns a fresh 16-hex grant id from crypto/rand.
func NewGrantID() (string, error) { return randomHex16() }

// Hash is the stored form of a secret: lower-case hex SHA-256.
func Hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// Equal reports whether secret hashes to hashHex, in constant time. A hash
// of the wrong length or case never matches.
func Equal(hashHex, secret string) bool {
	return subtle.ConstantTimeCompare([]byte(Hash(secret)), []byte(hashHex)) == 1
}

func randomHex16() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func randomSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}
