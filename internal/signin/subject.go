package signin

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

// Subject is hex(HMAC-SHA256(signin_subject_key, sqid "\n" address))
// (spec §3.1). address is the address exactly as the memberships row
// stores it, at mint and at removal alike: no normalisation here. The key
// never leaves the console; the edge only compares subjects.
func Subject(key []byte, sqid, address string) (string, error) {
	if len(key) < minKeyLen {
		return "", errors.New("signin: no subject key")
	}
	if !validAccount(sqid) || address == "" {
		return "", errors.New("signin: subject input")
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(sqid + "\n" + address))
	return hex.EncodeToString(m.Sum(nil)), nil
}

// ValidSubject reports whether s has a subject's shape: 64 lower-case hex.
func ValidSubject(s string) bool { return hex64Re.MatchString(s) }
