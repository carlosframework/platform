package signin

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// AttemptLifetime is how long a console attempt token lives (spec §3.3
// step 4), and the attempt cookie's Max-Age.
const AttemptLifetime = 10 * time.Minute

// attemptLabel separates the attempt MAC from every other HMAC.
const attemptLabel = "carlos-signin-attempt v1\n"

// maxAttemptLen bounds a token, written or read, so the whole
// "__Host-carlos_signin_attempt=<T>" pair stays within the 4096 bytes a
// browser keeps for a cookie's name and value. With next at most MaxNext
// encoded and h at most 253 bytes, a real token is under 3.3 KB.
const maxAttemptLen = 4096 - len("__Host-carlos_signin_attempt=")

// Attempt is the payload of the console's attempt token T (spec §3.3).
type Attempt struct {
	A    string `json:"a"`    // attempt id, 22 base64url characters
	Host string `json:"h"`    // the h begin was given
	Next string `json:"next"` // Next(next)
	Exp  int64  `json:"exp"`  // unix seconds
}

// NewAttemptID returns 16 random bytes, base64url: 22 characters.
func NewAttemptID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// ValidAttemptID reports whether s is exactly the canonical base64url of
// 16 bytes.
func ValidAttemptID(s string) bool {
	if len(s) != 22 {
		return false
	}
	b, err := b64url.DecodeString(s)
	return err == nil && len(b) == 16
}

func (a Attempt) valid() error {
	if !ValidAttemptID(a.A) || !validHost(a.Host) || a.Next != Next(a.Next) || a.Exp <= 0 {
		return errors.New("signin: attempt shape")
	}
	return nil
}

func attemptMAC(key []byte, b64 string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(attemptLabel))
	m.Write([]byte(b64))
	return m.Sum(nil)
}

// SignAttempt makes T = base64url(t) "." base64url(HMAC(k_a, label || base64url(t))).
// key is signin_secret.attempt_key.
func SignAttempt(key []byte, a Attempt) (string, error) {
	if len(key) < minKeyLen {
		return "", errors.New("signin: no attempt key")
	}
	if err := a.valid(); err != nil {
		return "", err
	}
	payload, err := json.Marshal(a)
	if err != nil {
		return "", err
	}
	b := base64.RawURLEncoding.EncodeToString(payload)
	tok := b + "." + base64.RawURLEncoding.EncodeToString(attemptMAC(key, b))
	if len(tok) > maxAttemptLen {
		return "", errors.New("signin: attempt token too long")
	}
	return tok, nil
}

// OpenAttempt verifies T's MAC (constant time), its shape, and that it is
// unexpired at now and not dated more than AttemptLifetime ahead. The
// caller compares A and h with the query's (spec §3.5 step 2).
func OpenAttempt(key []byte, token string, now time.Time) (Attempt, error) {
	if len(key) < minKeyLen {
		return Attempt{}, errors.New("signin: no attempt key")
	}
	if token == "" || len(token) > maxAttemptLen {
		return Attempt{}, errors.New("signin: attempt length")
	}
	b, m, ok := strings.Cut(token, ".")
	if !ok || strings.Contains(m, ".") {
		return Attempt{}, errors.New("signin: attempt shape")
	}
	mac, err := b64url.DecodeString(m)
	if err != nil || !hmac.Equal(mac, attemptMAC(key, b)) {
		return Attempt{}, errors.New("signin: bad attempt MAC")
	}
	payload, err := b64url.DecodeString(b)
	if err != nil {
		return Attempt{}, errors.New("signin: attempt encoding")
	}
	var a Attempt
	if err := decodeCanonical(payload, &a); err != nil {
		return Attempt{}, err
	}
	if err := a.valid(); err != nil {
		return Attempt{}, err
	}
	exp := time.Unix(a.Exp, 0)
	if !now.Before(exp) || exp.After(now.Add(AttemptLifetime)) {
		return Attempt{}, errors.New("signin: attempt expired")
	}
	return a, nil
}
