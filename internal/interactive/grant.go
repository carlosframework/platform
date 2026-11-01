package interactive

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

// Grant is what the console writes to GrantKey to send the box that owns a
// session's instance to the console's attach door, or to RunGrantKey to send
// a fleet box to the run door for one run (Kind KindRun, Task 16). The
// console signs it, and the box acts on it only once VerifyGrant has passed.
type Grant struct {
	V int `json:"v"` // 1
	// Kind is KindSession or KindRun; "" reads as KindSession, so Task 2's
	// session grants verify unchanged. It is inside the signed payload: the
	// signature domain is the same for both kinds.
	Kind        string    `json:"kind,omitempty"`
	ID          string    `json:"id"`
	Account     string    `json:"account"`
	App         string    `json:"app"`
	Host        string    `json:"host"`
	Incarnation string    `json:"incarnation"`
	Attach      string    `json:"attach"` // AttachURL(console origin, ID)
	Token       string    `json:"token"`  // the box's bearer for the attach
	By          string    `json:"by"`
	IssuedAt    time.Time `json:"issued_at"`
	PickupBy    time.Time `json:"pickup_by"`
}

var (
	ErrGrantSignature = errors.New("interactive: grant signature")
	ErrGrantShape     = errors.New("interactive: grant shape")
	ErrGrantExpired   = errors.New("interactive: grant past its pickup")
)

// grantDomain separates a grant's signature from every other record the
// same key might sign (doorkey's "carlos door-keys v1\n", the channel
// pointers), so no other signed object stands in for a grant.
const grantDomain = "carlos-interactive-grant/1\n"

// MaxGrantSkew is how far ahead of a verifier's clock a grant's IssuedAt
// may be before VerifyGrant refuses it.
const MaxGrantSkew = 2 * time.Minute

// signedGrant is the wire form, doorkey's shape: the payload is the
// base64 of the grant's JSON, and sig signs grantDomain + payload.
type signedGrant struct {
	Payload string `json:"payload"`
	Sig     string `json:"sig"`
}

// shape is every check on the grant itself, with no clock. The id and the
// door its Attach names go by Kind: a session id and AttachPathPrefix for a
// session, a run id and RunAttachPathPrefix for a run.
func (g Grant) shape() error {
	validID, door := ValidID, AttachPathPrefix
	switch g.Kind {
	case "", KindSession:
	case KindRun:
		validID, door = runs.ValidID, RunAttachPathPrefix
	default:
		return ErrGrantShape
	}
	if g.V != 1 || !validID(g.ID) || !release.ValidAccount(g.Account) || !release.ValidApp(g.App) ||
		!controlname.ValidHostShape(g.Host) || g.Token == "" ||
		g.IssuedAt.IsZero() || g.PickupBy.IsZero() || !g.PickupBy.After(g.IssuedAt) {
		return ErrGrantShape
	}
	// Attach must be an http(s) URL with a host whose path ends in the
	// door and this grant's own id, so a grant cannot point a box's bearer
	// anywhere else.
	u, err := url.Parse(g.Attach)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		!strings.HasSuffix(g.Attach, door+g.ID) {
		return ErrGrantShape
	}
	return nil
}

// SignGrant produces the bucket object for g. It refuses a grant
// VerifyGrant would refuse for its shape.
func SignGrant(priv ed25519.PrivateKey, g Grant) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("interactive: no signing key")
	}
	if err := g.shape(); err != nil {
		return nil, err
	}
	payload, err := json.Marshal(g)
	if err != nil {
		return nil, err
	}
	b64 := base64.StdEncoding.EncodeToString(payload)
	return json.Marshal(signedGrant{Payload: b64,
		Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(grantDomain+b64)))})
}

// VerifyGrant is the box's read: the signature (ErrGrantSignature), the
// shape and an IssuedAt no more than MaxGrantSkew ahead of now
// (ErrGrantShape), and now not past PickupBy (ErrGrantExpired).
func VerifyGrant(pub ed25519.PublicKey, wire []byte, now time.Time) (Grant, error) {
	if len(pub) != ed25519.PublicKeySize {
		return Grant{}, ErrGrantSignature
	}
	var w signedGrant
	if err := json.Unmarshal(wire, &w); err != nil {
		return Grant{}, ErrGrantSignature
	}
	sig, err := base64.StdEncoding.DecodeString(w.Sig)
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, []byte(grantDomain+w.Payload), sig) {
		return Grant{}, ErrGrantSignature
	}
	payload, err := base64.StdEncoding.DecodeString(w.Payload)
	if err != nil {
		return Grant{}, ErrGrantShape
	}
	var g Grant
	if err := json.Unmarshal(payload, &g); err != nil {
		return Grant{}, ErrGrantShape
	}
	if err := g.shape(); err != nil {
		return Grant{}, err
	}
	if g.IssuedAt.After(now.Add(MaxGrantSkew)) {
		return Grant{}, ErrGrantShape
	}
	if now.After(g.PickupBy) {
		return Grant{}, ErrGrantExpired
	}
	return g, nil
}

// MintToken mints a box bearer: 32 random bytes, base64url without
// padding. The console keeps only hash, the SHA-256 of the token string,
// and puts plain in the grant.
func MintToken() (plain string, hash [32]byte, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", [32]byte{}, err
	}
	plain = base64.RawURLEncoding.EncodeToString(b[:])
	return plain, sha256.Sum256([]byte(plain)), nil
}

// TokenMatches reports, in constant time, whether plain is the token hash
// was minted for.
func TokenMatches(plain string, hash [32]byte) bool {
	got := sha256.Sum256([]byte(plain))
	return subtle.ConstantTimeCompare(got[:], hash[:]) == 1
}
