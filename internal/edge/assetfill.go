package edge

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// Asset fill signatures (edge asset cache design §5.3).
//
// A far edge asks a home box to fill or answer one cache entry by sending
// X-Carlos-Asset-Fill, an assertion of exactly which entry it wants. The home
// answers with X-Carlos-Asset-Fill-Ack, which says "I handled this as a fill
// and did not meter it". Both are HMAC-SHA256 under the mesh key, each in its
// own domain, so a hop signature (mesh.go) is never an assertion and an
// assertion is never an acknowledgement.

const (
	// assetFillHeader carries the assertion on a far edge's fill request.
	assetFillHeader = "X-Carlos-Asset-Fill"
	// assetAckHeader carries the home's acknowledgement on the response.
	assetAckHeader = "X-Carlos-Asset-Fill-Ack"
	// assetExpiresHeader carries the entry's absolute expiry (unix seconds,
	// 0 for "not storable") on the response, under the acknowledgement.
	assetExpiresHeader = "X-Carlos-Asset-Expires"
	// assetCacheHeader tells the client whether the cache answered:
	// hit, miss or bypass.
	assetCacheHeader = "Carlos-Cache"

	assetFillDomain = "carlos-asset-fill-v1"
	assetAckDomain  = "carlos-asset-fill-ack-v1"
)

// assetFillClaims is what an assertion binds: the entry asked for and the
// ownership and generation the far edge believes it has. PathQuery is the
// request path and raw query as sent. None of the fields may contain a
// newline, which separates them in the MAC input.
type assetFillClaims struct {
	Host, PathQuery, Account, App, Gen string
}

// assetFillMAC is the one place the assertion's signed bytes are built, so a
// signer and a verifier cannot drift apart. The host goes through
// canonicalizeHopHost like a hop's does. ok is false when a field carries a
// newline, which would let one field's bytes pass for another's.
func assetFillMAC(key []byte, c assetFillClaims, ts string) (mac []byte, ok bool) {
	for _, f := range []string{c.Host, c.PathQuery, c.Account, c.App, c.Gen} {
		if strings.Contains(f, "\n") {
			return nil, false
		}
	}
	h := hmac.New(sha256.New, key)
	h.Write([]byte(strings.Join([]string{
		assetFillDomain,
		canonicalizeHopHost(c.Host),
		c.PathQuery,
		c.Account,
		c.App,
		c.Gen,
		ts,
	}, "\n")))
	return h.Sum(nil), true
}

// signAssetFill produces the X-Carlos-Asset-Fill value, "<unix>:<hex>". It
// returns "" when the claims cannot be signed (an empty key, or a newline in
// a field); the caller then does not fill and forwards as today.
func signAssetFill(key []byte, c assetFillClaims, now time.Time) string {
	if len(key) == 0 {
		return ""
	}
	ts := strconv.FormatInt(now.Unix(), 10)
	mac, ok := assetFillMAC(key, c, ts)
	if !ok {
		return ""
	}
	return ts + ":" + hex.EncodeToString(mac)
}

// verifyAssetFill checks an assertion against both mirrored keys, with the
// hop's +-hopSkew window and constant-time comparison. It returns the key
// that verified: the home must sign its acknowledgement with that key, not
// with signingKey, because a far edge that has not seen .next yet verifies
// with the key it signed with.
func verifyAssetFill(current, next []byte, c assetFillClaims, header string, now time.Time) (matched []byte, ok bool) {
	ts, sig, found := strings.Cut(header, ":")
	if !found || ts == "" || sig == "" {
		return nil, false
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return nil, false
	}
	// Compare the signed duration against both bounds. Negating it would
	// leave a saturated minimum Duration (a timestamp centuries ahead)
	// negative, and so inside the window.
	skew := now.Sub(time.Unix(sec, 0))
	if skew < -hopSkew || skew > hopSkew {
		return nil, false
	}
	got, err := hex.DecodeString(sig)
	if err != nil {
		return nil, false
	}
	for _, key := range [][]byte{next, current} {
		if len(key) == 0 {
			continue
		}
		mac, signable := assetFillMAC(key, c, ts)
		if signable && hmac.Equal(got, mac) {
			return key, true
		}
	}
	return nil, false
}

// assetAckMAC is the acknowledgement's MAC: the assertion exactly as the far
// edge sent it and the decimal expiry, so neither can be swapped.
func assetAckMAC(key []byte, assertion string, expires int64) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(assetAckDomain))
	h.Write([]byte("\n"))
	h.Write([]byte(assertion))
	h.Write([]byte("\n"))
	h.Write([]byte(strconv.FormatInt(expires, 10)))
	return h.Sum(nil)
}

// signAssetAck produces the X-Carlos-Asset-Fill-Ack value, hex only. expires
// is the X-Carlos-Asset-Expires value sent beside it (0 for "not storable").
func signAssetAck(key []byte, assertion string, expires int64) string {
	return hex.EncodeToString(assetAckMAC(key, assertion, expires))
}

// verifyAssetAck is the far edge's check, with the key it signed the
// assertion with. An empty key never verifies.
func verifyAssetAck(key []byte, assertion string, expires int64, ack string) bool {
	if len(key) == 0 {
		return false
	}
	got, err := hex.DecodeString(ack)
	if err != nil {
		return false
	}
	return hmac.Equal(got, assetAckMAC(key, assertion, expires))
}
