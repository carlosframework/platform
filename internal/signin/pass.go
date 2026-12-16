package signin

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// PassLifetime bounds exp - iat; a pass claiming longer is refused (spec
// §3.1, as door keys bound theirs).
const PassLifetime = 12 * time.Hour

// passDomain separates a pass signature from every other root-key
// signature (door keys sign under "carlos door-keys v1\n", the revocation
// list under listDomain, everything else the bare payload).
const passDomain = "carlos signin-pass v1\n"

// maxPassLen bounds the cookie value read before any decoding; a real pass
// is under 1 KB.
const maxPassLen = 2048

// Pass is the sign-in pass payload (spec §3.1). Field order is the wire
// order.
type Pass struct {
	V       int    `json:"v"`
	Account string `json:"a"`   // sqid
	App     string `json:"p"`   // app name
	Host    string `json:"h"`   // record host, <app>.<sqid>.<apps-domain>
	Sub     string `json:"sub"` // Subject(...), 64 hex
	SID     string `json:"sid"` // 16 random bytes, hex
	GID     string `json:"gid"` // gate id, 32 hex
	IAT     int64  `json:"iat"` // unix seconds
	EXP     int64  `json:"exp"` // unix seconds, <= iat + 12 h
}

// Target is what a route row says a pass must match.
type Target struct {
	Account string // the row's account (sqid)
	App     string // the row's app
	Host    string // the row's Host, the record host
	GID     string // the gate id from the row's signin column
}

// NewPass builds a pass issued at iat, expiring 12 hours later, with a
// fresh sid. The console reads iat before its final membership check
// (spec §3.5 step 9).
func NewPass(account, app, host, sub, gid string, iat time.Time) (Pass, error) {
	var sid [16]byte
	if _, err := rand.Read(sid[:]); err != nil {
		return Pass{}, err
	}
	p := Pass{V: 1, Account: account, App: app, Host: host, Sub: sub, SID: hex.EncodeToString(sid[:]),
		GID: gid, IAT: iat.Unix(), EXP: iat.Add(PassLifetime).Unix()}
	if err := p.valid(); err != nil {
		return Pass{}, err
	}
	return p, nil
}

func (p Pass) valid() error {
	// A valid host never ends in ".", so the prefix leaves at least one
	// apps-domain label after the sqid.
	if p.V != 1 || !validAccount(p.Account) || !validApp(p.App) || !validHost(p.Host) ||
		!strings.HasPrefix(p.Host, p.App+"."+p.Account+".") {
		return errors.New("signin: pass shape")
	}
	if !hex64Re.MatchString(p.Sub) || !hex32Re.MatchString(p.SID) || !hex32Re.MatchString(p.GID) {
		return errors.New("signin: pass shape")
	}
	if p.IAT <= 0 || p.EXP <= p.IAT || p.EXP-p.IAT > int64(PassLifetime/time.Second) {
		return errors.New("signin: pass lifetime")
	}
	return nil
}

// SignPass signs p under the root key (the console's CARLOS_RELEASE_KEY).
func SignPass(priv ed25519.PrivateKey, p Pass) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", errors.New("signin: no signing key")
	}
	if err := p.valid(); err != nil {
		return "", err
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	b := base64.RawURLEncoding.EncodeToString(payload)
	return b + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, []byte(passDomain+b))), nil
}

// OpenPass checks the signature and the shape, not the time or the route.
func OpenPass(pub ed25519.PublicKey, raw string) (Pass, error) {
	if len(pub) != ed25519.PublicKeySize {
		return Pass{}, errors.New("signin: no public key")
	}
	if raw == "" || len(raw) > maxPassLen {
		return Pass{}, errors.New("signin: pass length")
	}
	b, s, ok := strings.Cut(raw, ".")
	if !ok || strings.Contains(s, ".") {
		return Pass{}, errors.New("signin: pass shape")
	}
	sig, err := b64url.DecodeString(s)
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, []byte(passDomain+b), sig) {
		return Pass{}, errors.New("signin: bad pass signature")
	}
	payload, err := b64url.DecodeString(b)
	if err != nil {
		return Pass{}, errors.New("signin: pass encoding")
	}
	var p Pass
	if err := decodeCanonical(payload, &p); err != nil {
		return Pass{}, err
	}
	if err := p.valid(); err != nil {
		return Pass{}, err
	}
	return p, nil
}

// VerifyPass is the edge's admission check of one pass cookie (spec §3.7)
// apart from the revocation list: signature, shape, v, exp > now,
// exp - iat <= 12 h, iat < now + 5 min, and account, app, host and gid equal
// to the route row's. The caller also checks that the request's normalised
// host is t.Host, and the list (List.Current, List.Voids).
func VerifyPass(pub ed25519.PublicKey, raw string, t Target, now time.Time) (Pass, error) {
	p, err := OpenPass(pub, raw)
	if err != nil {
		return Pass{}, err
	}
	if !now.Before(time.Unix(p.EXP, 0)) {
		return Pass{}, errors.New("signin: pass expired")
	}
	if !time.Unix(p.IAT, 0).Before(now.Add(MaxClockSkew)) {
		return Pass{}, errors.New("signin: pass issued in the future")
	}
	if !eq(p.Account, t.Account) || !eq(p.App, t.App) || !eq(p.Host, t.Host) || !eq(p.GID, t.GID) {
		return Pass{}, errors.New("signin: pass is for another gate")
	}
	return p, nil
}

func eq(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
