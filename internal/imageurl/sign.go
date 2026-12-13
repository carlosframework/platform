package imageurl

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"io"
	"strings"
)

// sigContext opens every signed message (§5), so a MAC made here means
// nothing anywhere else the same key might be used.
const sigContext = "carlos-img-v1"

// secretLen is an image key's length in bytes (§5).
const secretLen = 32

// kidEncoding spells a kid: lowercase base32, no padding. 5 random bytes
// are exactly 8 characters with no unused bits.
var kidEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// Key is an app's image key (§5): a kid naming it and 32 secret bytes.
// Formatting a Key with fmt shows only the kid.
type Key struct {
	Kid    string
	Secret []byte
}

// NewKey draws a fresh key from crypto/rand: a kid from 5 random bytes and
// a 32-byte secret.
func NewKey() (Key, error) {
	var id [5]byte
	if _, err := rand.Read(id[:]); err != nil {
		return Key{}, err
	}
	secret := make([]byte, secretLen)
	if _, err := rand.Read(secret); err != nil {
		return Key{}, err
	}
	return Key{Kid: kidEncoding.EncodeToString(id[:]), Secret: secret}, nil
}

// Value renders k as the app config value CARLOS_IMAGE_KEY carries:
// <kid>.<secret in unpadded base64url>.
func (k Key) Value() string {
	return k.Kid + "." + base64.RawURLEncoding.EncodeToString(k.Secret)
}

// String and GoString keep the secret out of logs and error text.
func (k Key) String() string   { return "imageurl.Key{" + k.Kid + "}" }
func (k Key) GoString() string { return k.String() }

// ParseKeyValue is Value's inverse. It accepts only the one spelling Value
// produces: a valid kid, one dot, and exactly 32 bytes in canonical unpadded
// base64url. Padding, whitespace, a second dot or unused bits set are
// refused. The error never quotes the value.
func ParseKeyValue(v string) (Key, error) {
	kid, enc, found := strings.Cut(v, ".")
	if !found {
		return Key{}, errors.New("imageurl: image key is not <kid>.<key>")
	}
	if !ValidKid(kid) {
		return Key{}, errors.New("imageurl: image key has an invalid kid")
	}
	secret, ok := decodeCanonical(enc, secretLen)
	if !ok {
		return Key{}, errors.New("imageurl: image key is not 32 bytes of canonical unpadded base64url")
	}
	return Key{Kid: kid, Secret: secret}, nil
}

// ValidKid reports whether s is a kid: 8 characters of lowercase base32
// (a to z, 2 to 7).
func ValidKid(s string) bool {
	if len(s) != kidLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= 'a' && c <= 'z' || c >= '2' && c <= '7') {
			return false
		}
	}
	return true
}

// decodeCanonical decodes s as exactly n bytes of unpadded base64url in its
// one canonical spelling: the exact length, only alphabet characters (the
// decoder alone would skip \r and \n), and unused trailing bits zero.
func decodeCanonical(s string, n int) ([]byte, bool) {
	if len(s) != base64.RawURLEncoding.EncodedLen(n) {
		return nil, false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return nil, false
		}
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || len(b) != n {
		return nil, false
	}
	return b, true
}

// parseSig splits a signature of the §5 shape into its kid and 16-byte mac.
// ok is false for anything else, sigShape's rule.
func parseSig(s string) (kid string, mac []byte, ok bool) {
	kid, enc, found := strings.Cut(s, ".")
	if !found || !ValidKid(kid) {
		return "", nil, false
	}
	mac, ok = decodeCanonical(enc, macLen)
	if !ok {
		return "", nil, false
	}
	return kid, mac, true
}

// sigMAC is the §5 MAC, truncated to 16 bytes, over
// "carlos-img-v1" \n options \n source \n query.
func sigMAC(secret []byte, optionsWithoutSig, sourcePath, rawQuery string) []byte {
	m := hmac.New(sha256.New, secret)
	io.WriteString(m, sigContext+"\n"+optionsWithoutSig+"\n"+sourcePath+"\n"+rawQuery)
	return m.Sum(nil)[:macLen]
}

// Sign returns the s option for a request (§5): <kid>.<mac>, the mac
// HMAC-SHA256 over "carlos-img-v1" \n options \n source \n query, truncated
// to 16 bytes, in unpadded base64url. optionsWithoutSig is
// Options.WithoutSig(), sourcePath the canonical source path and rawQuery
// the source query byte for byte, without "?". k comes from NewKey or
// ParseKeyValue; no field may hold a newline, or Verify refuses the result.
func Sign(k Key, optionsWithoutSig, sourcePath, rawQuery string) string {
	return k.Kid + "." + base64.RawURLEncoding.EncodeToString(sigMAC(k.Secret, optionsWithoutSig, sourcePath, rawQuery))
}

// Verify reports whether s signs the request under one of keys (the app's
// current and previous key). It is false for s of the wrong shape, for a
// field holding a newline, and when no key with s's kid and a 32-byte secret
// makes the same mac. Keys sharing a kid are each tried.
func Verify(keys []Key, optionsWithoutSig, sourcePath, rawQuery, s string) bool {
	if strings.Contains(optionsWithoutSig, "\n") || strings.Contains(sourcePath, "\n") || strings.Contains(rawQuery, "\n") {
		return false
	}
	kid, mac, ok := parseSig(s)
	if !ok {
		return false
	}
	for _, k := range keys {
		if k.Kid != kid || len(k.Secret) != secretLen {
			continue
		}
		if hmac.Equal(sigMAC(k.Secret, optionsWithoutSig, sourcePath, rawQuery), mac) {
			return true
		}
	}
	return false
}
