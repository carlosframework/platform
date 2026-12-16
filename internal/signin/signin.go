// Package signin holds the wire formats of the sign-in gate (#852; spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §3, §6.1): the
// pass, the revocation list, the console's attempt token, the edge's
// voucher, the sealed callback box, the subject, and the `next` and leg-path
// rules. The edge and the console both import it; it does no I/O.
//
// Direction (pre-flight ruling F9, and the controller's Task 5 fix ruling):
// this package imports the standard library, golang.org/x/crypto,
// internal/gate and the leaf internal/controlname only, and internal/gate
// never imports it (TestSigninImports).
//
// Every reader refuses on any ambiguity: base64 must be canonical, and a
// JSON payload must be exactly the bytes json.Marshal gives for the value
// it decodes to, so a duplicate, case-folded, unknown or reordered key, or
// any whitespace, is refused even under a valid signature or MAC.
package signin

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
)

// MaxClockSkew is how far a signer's clock may lead the verifier's: the
// door keys' bound (internal/doorkey.MaxClockSkew), used for a pass's iat
// and a list's admission window.
const MaxClockSkew = 5 * time.Minute

// minKeyLen is the shortest HMAC key accepted: the attempt and subject keys
// are 32 random bytes (spec §5.2), as is the mesh key (internal/edge's
// meshKeyBytes). Anything shorter is a broken key, refused, not used.
const minKeyLen = 32

// UsableKey says whether key is long enough to sign or check a voucher,
// pass or attempt: the one rule MakeVoucher applies, shared with the
// console's activation check so a gate never goes on under a mesh key the
// edge cannot sign with.
func UsableKey(key []byte) bool { return len(key) >= minKeyLen }

var (
	hex32Re = regexp.MustCompile(`^[0-9a-f]{32}$`)
	hex64Re = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// The control-plane name rules, shared, not copied.
func validAccount(s string) bool { return controlname.ValidAccount(s) }
func validApp(s string) bool     { return controlname.ValidApp(s) }

// validHost is a normalised DNS host: lower case, no port, no trailing dot,
// every label valid, at most 253 bytes (controlname.ValidHostShape, the
// rule provision.ValidHostShape also wraps).
func validHost(h string) bool { return controlname.ValidHostShape(h) }

// jsonLen is the length of s as json.Marshal writes it inside quotes:
// "&", "<" and ">" become six bytes each, '"' and '\' two.
func jsonLen(s string) int {
	b, err := json.Marshal(s)
	if err != nil {
		return len(s) * 6
	}
	return len(b) - 2
}

// canonicalB64 decodes exactly one text per byte string: the one its
// encoding writes. Strict alone is not enough: encoding/base64 skips CR and
// LF wherever they stand, so a line-broken spelling decodes to the same
// bytes. Every base64 reader in this package goes through it.
type canonicalB64 struct{ enc *base64.Encoding }

func (c canonicalB64) DecodeString(s string) ([]byte, error) {
	b, err := c.enc.DecodeString(s)
	if err != nil {
		return nil, err
	}
	if c.enc.EncodeToString(b) != s {
		return nil, errors.New("signin: base64 is not in canonical form")
	}
	return b, nil
}

var (
	b64url = canonicalB64{base64.RawURLEncoding.Strict()}
	b64std = canonicalB64{base64.StdEncoding.Strict()}
)

// decodeCanonical decodes b into v and refuses anything that is not
// exactly json.Marshal(v).
func decodeCanonical(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	again, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if !bytes.Equal(again, b) {
		return errors.New("signin: payload is not in canonical form")
	}
	return nil
}
