package democlaim

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
)

const (
	MovedKey        = "control/demo-moved.json"
	MovedCapability = "demo-moved-v1"
	MaxMovedWire    = 1 << 20
	MaxMovedEntries = 10000
	movedDomain     = "carlos demo moved v1\n"
)

var ErrMoved = errors.New("DEMO-MOVED")

type Moved struct {
	DemoID     string `json:"demoId"`
	Host       string `json:"host"`
	TargetHost string `json:"targetHost"`
	ExpiresAt  int64  `json:"expiresAt"`
}

func movedPayload(rows []Moved) ([]byte, error) {
	if len(rows) > MaxMovedEntries {
		return nil, ErrMoved
	}
	hosts, ids := map[string]bool{}, map[string]bool{}
	for _, r := range rows {
		id, err := base64.RawURLEncoding.Strict().DecodeString(r.DemoID)
		if err != nil || len(id) != 16 || base64.RawURLEncoding.EncodeToString(id) != r.DemoID || !demo.ValidDomain(r.Host) || !demo.ValidDomain(r.TargetHost) || r.Host == r.TargetHost || r.ExpiresAt <= 0 || hosts[r.Host] || ids[r.DemoID] {
			return nil, ErrMoved
		}
		hosts[r.Host], ids[r.DemoID] = true, true
	}
	return json.Marshal(rows)
}

// MovedFits includes the envelope and base64 expansion in the capacity limit.
func MovedFits(rows []Moved) bool {
	b, err := movedPayload(rows)
	if err != nil {
		return false
	}
	wire, _ := json.Marshal(signedWork{Payload: base64.StdEncoding.EncodeToString(b), Sig: base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))})
	return len(wire) <= MaxMovedWire
}
func SignMoved(priv ed25519.PrivateKey, rows []Moved) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize || !MovedFits(rows) {
		return nil, ErrMoved
	}
	b, _ := movedPayload(rows)
	p := base64.StdEncoding.EncodeToString(b)
	return json.Marshal(signedWork{Payload: p, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(movedDomain+p)))})
}
func VerifyMoved(pub ed25519.PublicKey, wire []byte) ([]Moved, error) {
	var env signedWork
	if len(pub) != ed25519.PublicKeySize || len(wire) > MaxMovedWire || demobuild.DecodeMessageLimit(wire, &env, MaxMovedWire) != nil {
		return nil, ErrMoved
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(env.Sig)
	if err != nil || !ed25519.Verify(pub, []byte(movedDomain+env.Payload), sig) {
		return nil, ErrMoved
	}
	b, err := base64.StdEncoding.Strict().DecodeString(env.Payload)
	var rows []Moved
	if err != nil || demobuild.DecodeMessageLimit(b, &rows, MaxMovedWire) != nil || !MovedFits(rows) {
		return nil, ErrMoved
	}
	return rows, nil
}

// A live notice cannot disappear or change destination, identity or expiry.
func MovedMonotonic(old, next []Moved, now int64) bool {
	byHost := make(map[string]Moved, len(next))
	for _, r := range next {
		byHost[r.Host] = r
	}
	for _, r := range old {
		n, ok := byHost[r.Host]
		if ok && n != r || !ok && r.ExpiresAt > now {
			return false
		}
	}
	return true
}

// Domains are operator configuration. Exactly one demo label and two app
// labels are allowed; neither the visitor nor the app supplies a URL.
func MovedDomains(r Moved, demoDomain, appsDomain string) bool {
	if !demo.ValidDomain(demoDomain) || !demo.ValidDomain(appsDomain) {
		return false
	}
	source, ok := strings.CutSuffix(r.Host, "."+demoDomain)
	if !ok || source == "" || strings.Contains(source, ".") {
		return false
	}
	target, ok := strings.CutSuffix(r.TargetHost, "."+appsDomain)
	return ok && len(strings.Split(target, ".")) == 2 && demo.ValidDomain(r.TargetHost)
}

// MovedEdgeDomains checks a signed notice without the console's apps-domain
// configuration. The release signer authorizes the destination; it must be a
// DNS name outside the demo domain with room for app and account labels.
func MovedEdgeDomains(r Moved, demoDomain string) bool {
	if !demo.ValidDomain(demoDomain) || !demo.ValidDomain(r.Host) || !demo.ValidDomain(r.TargetHost) {
		return false
	}
	source, ok := strings.CutSuffix(r.Host, "."+demoDomain)
	if !ok || source == "" || strings.Contains(source, ".") {
		return false
	}
	return r.TargetHost != demoDomain && !strings.HasSuffix(r.TargetHost, "."+demoDomain) && strings.Count(r.TargetHost, ".") >= 2
}
