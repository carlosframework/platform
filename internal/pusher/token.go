package pusher

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// The provider token's lifetime (design §5, "The provider token"): Apple
// refuses a token older than an hour, and refuses a connection whose
// token is updated more often than every 20 minutes.
const (
	// TokenRefresh is the age at which Get mints a new token.
	TokenRefresh = 40 * time.Minute
	// TokenMinAge is the least age at which any path mints again.
	TokenMinAge = 20 * time.Minute
)

// Tokens is one signing identity's provider token. A mutex is held across
// a mint, so concurrent first sends wait for one mint and share it (round
// 1, P2-4). It survives a reload for an identity that is unchanged.
type Tokens struct {
	id, team string
	priv     *ecdsa.PrivateKey

	mu    sync.Mutex
	tok   string
	iat   time.Time
	mints int // for tests
}

// NewTokens is the token state of k's signing identity, with no token yet.
func NewTokens(k *Key) *Tokens {
	return &Tokens{id: k.ID, team: k.Team, priv: k.priv}
}

// Get is the current token: minted when there is none, or when the
// current one is at least TokenRefresh old.
func (t *Tokens) Get(now time.Time) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tok != "" && now.Sub(t.iat) < TokenRefresh {
		return t.tok, nil
	}
	return t.mintLocked(now)
}

// Expired is the answer to Apple's 403 ExpiredProviderToken for a request
// signed with tok. It re-mints only when tok is still the current token
// and is at least TokenMinAge old, and then reports true: the request may
// be retried once with the new token. When another request has already
// replaced tok, it returns that newer token and true, minting nothing.
// Otherwise (tok is current and too young: Apple's clock and ours
// disagree, which re-minting cannot fix) it reports false.
func (t *Tokens) Expired(now time.Time, tok string) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tok != tok && t.tok != "" {
		return t.tok, true
	}
	if t.tok == "" || now.Sub(t.iat) < TokenMinAge {
		return t.tok, false
	}
	fresh, err := t.mintLocked(now)
	if err != nil {
		return "", false
	}
	return fresh, true
}

func (t *Tokens) mintLocked(now time.Time) (string, error) {
	tok, err := mint(t.id, t.team, t.priv, now)
	if err != nil {
		return "", err
	}
	t.tok, t.iat = tok, now
	t.mints++
	return tok, nil
}

var b64 = base64.RawURLEncoding

// mint signs an ES256 JWT: header {"alg":"ES256","kid":<key ID>}, claims
// {"iss":<team ID>,"iat":<unix seconds>}, and the JWS signature r||s, each
// half left-padded to 32 bytes.
func mint(kid, team string, priv *ecdsa.PrivateKey, now time.Time) (string, error) {
	if priv == nil {
		return "", errors.New("pusher: no key to sign with")
	}
	header, err := json.Marshal(struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}{"ES256", kid})
	if err != nil {
		return "", err
	}
	claims, err := json.Marshal(struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
	}{team, now.Unix()})
	if err != nil {
		return "", err
	}
	input := b64.EncodeToString(header) + "." + b64.EncodeToString(claims)
	sum := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		return "", errors.New("pusher: signing the provider token failed")
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + b64.EncodeToString(sig), nil
}
