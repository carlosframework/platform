package inferencebox

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/inference/store"
)

// evidenceReadTimeout bounds each bucket read CaptureEvidence makes. A read
// that times out is shown as unreadable; it never stops serve.
const evidenceReadTimeout = 30 * time.Second

// Getter reads one object from the deployment bucket. An absent object is
// an error wrapping fs.ErrNotExist (os.ErrNotExist), as release.Store and
// plan 2's Bucket answer.
type Getter interface {
	Get(ctx context.Context, key string) (body []byte, etag string, err error)
}

// HeartbeatRead is one box's heartbeat as read at capture: the body, or
// Missing when the bucket has none, or Err when it could not be read or
// decoded. Body keeps WrittenAt and AuthorityError (preflight F9): the
// printout labels a heartbeat whose authority_error says restore_pending
// as written by a pending gateway, not as the state before the restore.
type HeartbeatRead struct {
	Body    *authority.Heartbeat `json:"body,omitempty"`
	Missing bool                 `json:"missing,omitempty"`
	Err     string               `json:"error,omitempty"`
}

// ObjectFacts is the part of the signed authority object the printout
// shows (preflight F8): never the apps' credential hashes.
type ObjectFacts struct {
	Revision   uint64    `json:"revision"`
	SignedAt   time.Time `json:"signed_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	GatewayBox string    `json:"gateway_box"` // "" is unset and names no box
	// Credits is the object's credit ids by account, each list sorted.
	Credits map[string][]string `json:"credits"`
}

// Evidence is what `carlos inference restore confirm` shows of a pending
// database, captured once at serve start (CaptureEvidence).
type Evidence struct {
	// Reason is the approved restore reason: ReasonNew, ReasonRestored or
	// ReasonChanged.
	Reason string `json:"reason"`
	// Restored is plan 1's RestoreFacts, what the fingerprint covers.
	Restored store.RestoreFacts `json:"restored"`
	// Refused is the restored database's refused credit ids of the last 90
	// days, by account (HeartbeatFacts' CreditsRefused, preflight F15). It
	// is shown, and it is outside the fingerprint.
	Refused map[string][]string `json:"refused,omitempty"`
	// Fingerprint is the first 16 hex of SHA-256 over Restored's canonical
	// form (fingerprint). -accept must equal it.
	Fingerprint string `json:"fingerprint"`
	// Object is the signed authority object when its signature verifies
	// under the deployment's key, expired or not; nil otherwise.
	// ObjectExpired marks an expired one, and ObjectErr then says when it
	// expired. With no Object, ObjectErr says why.
	Object        *ObjectFacts `json:"object,omitempty"`
	ObjectExpired bool         `json:"object_expired,omitempty"`
	ObjectErr     string       `json:"object_error,omitempty"`
	// BoxLabel is this box's label (R12: resolved and valid).
	BoxLabel string `json:"box_label"`
	// Heartbeats is keyed by box label: the object's gateway_box's (when
	// the object is shown and names one) and this box's.
	Heartbeats map[string]HeartbeatRead `json:"heartbeats"`
	CapturedAt time.Time                `json:"captured_at"`
}

// CaptureEvidence reads what the operator judges a pending database by. It
// runs once at serve start, after the box label has resolved and validated
// and before Recover and the authority reader start, so neither a restart
// settlement nor this box's own first heartbeat changes it. While the
// database is pending no gated write can change the restored facts, so
// the fingerprint holds until the confirm.
//
// It refuses an empty or invalid box label and a reason that is not one of
// the three approved ones. The store's reads are fatal (serve exits and
// the unit restarts); the bucket's are not: an absent, unreadable or
// unverifiable object is ObjectErr, and a heartbeat read fails into its
// HeartbeatRead.
func CaptureEvidence(ctx context.Context, st *store.Store, g Getter, pub ed25519.PublicKey,
	box, reason string, now time.Time) (*Evidence, error) {
	if box == "" || !authority.ValidBoxLabel(box) {
		return nil, fmt.Errorf("inference box: evidence: box label %q is not a valid label", box)
	}
	switch reason {
	case ReasonNew, ReasonRestored, ReasonChanged:
	default:
		return nil, fmt.Errorf("inference box: evidence: reason %q is not an approved restore reason", reason)
	}
	if st == nil || g == nil {
		return nil, errors.New("inference box: evidence: no store or no bucket")
	}
	facts, err := st.RestoreFacts(ctx)
	if err != nil {
		return nil, fmt.Errorf("inference box: evidence: %w", err)
	}
	hf, err := st.HeartbeatFacts(ctx, now)
	if err != nil {
		return nil, fmt.Errorf("inference box: evidence: %w", err)
	}
	fp, err := fingerprint(facts)
	if err != nil {
		return nil, fmt.Errorf("inference box: evidence: %w", err)
	}
	ev := &Evidence{
		Reason:      reason,
		Restored:    facts,
		Refused:     hf.CreditsRefused,
		Fingerprint: fp,
		BoxLabel:    box,
		Heartbeats:  map[string]HeartbeatRead{},
		CapturedAt:  now.UTC(),
	}
	ev.readObject(ctx, g, pub, now)
	boxes := []string{box}
	if ev.Object != nil && ev.Object.GatewayBox != "" && ev.Object.GatewayBox != box {
		boxes = []string{ev.Object.GatewayBox, box}
	}
	for _, b := range boxes {
		ev.Heartbeats[b] = readHeartbeat(ctx, g, b)
	}
	return ev, nil
}

// readObject fills Object, ObjectExpired and ObjectErr. It verifies as the
// gateway does (authority.Verify), except that an expired object whose
// signature and shape hold is still shown (F8): the console being down for
// over an hour is a usual reason to restore.
func (ev *Evidence) readObject(ctx context.Context, g Getter, pub ed25519.PublicKey, now time.Time) {
	rctx, cancel := context.WithTimeout(ctx, evidenceReadTimeout)
	raw, _, err := g.Get(rctx, authority.Key)
	cancel()
	if err != nil {
		ev.ObjectErr = err.Error()
		return
	}
	o, err := authority.Verify(pub, raw, now)
	if errors.Is(err, authority.ErrExpired) {
		if opened, oerr := authority.Open(pub, raw); oerr == nil {
			ev.ObjectExpired, ev.ObjectErr = true, err.Error()
			o, err = opened, nil
		}
	}
	if err != nil {
		ev.ObjectErr = err.Error()
		return
	}
	facts := &ObjectFacts{
		Revision:   o.Revision,
		SignedAt:   o.SignedAt.UTC(),
		ExpiresAt:  o.ExpiresAt.UTC(),
		GatewayBox: o.GatewayBox,
		Credits:    map[string][]string{},
	}
	for _, c := range o.Credits {
		facts.Credits[c.Account] = append(facts.Credits[c.Account], c.ID)
	}
	for _, ids := range facts.Credits {
		slices.Sort(ids)
	}
	ev.Object = facts
}

// readHeartbeat reads and decodes box's heartbeat. DecodeHeartbeat refuses
// a body that names another box.
func readHeartbeat(ctx context.Context, g Getter, box string) HeartbeatRead {
	key := authority.HeartbeatKey(box)
	rctx, cancel := context.WithTimeout(ctx, evidenceReadTimeout)
	raw, _, err := g.Get(rctx, key)
	cancel()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return HeartbeatRead{Missing: true}
	case err != nil:
		return HeartbeatRead{Err: err.Error()}
	}
	hb, err := authority.DecodeHeartbeat(key, raw)
	if err != nil {
		return HeartbeatRead{Err: err.Error()}
	}
	return HeartbeatRead{Body: &hb}
}

// fingerprintDomain separates this hash from every other SHA-256 the
// platform takes.
const fingerprintDomain = "carlos inference restore facts v1\n"

// canonicalFacts is RestoreFacts in a fixed JSON form: snake_case keys,
// the time as UTC RFC 3339 with nanoseconds ("" for none), amounts as
// integer micro-units, each id list sorted, accounts with no ids left out.
// encoding/json writes map keys sorted, so equal facts give equal bytes.
type canonicalFacts struct {
	LastSettlementAt string                      `json:"last_settlement_at"`
	Balances         map[string]canonicalBalance `json:"balances"`
	CreditsApplied   map[string][]string         `json:"credits_applied"`
	SeenRevision     uint64                      `json:"seen_revision"`
}

type canonicalBalance struct {
	Currency  string `json:"currency"`
	Available int64  `json:"available"`
}

// fingerprint is the first 16 hex of SHA-256 over fingerprintDomain and
// f's canonical form. It covers the restored facts only, not write_seq or
// the marker (preflight F27): nothing gated changes the facts while the
// database is pending, and the confirm rotates the marker anyway.
func fingerprint(f store.RestoreFacts) (string, error) {
	c := canonicalFacts{
		Balances:       map[string]canonicalBalance{},
		CreditsApplied: map[string][]string{},
		SeenRevision:   f.SeenRevision,
	}
	if !f.LastSettlementAt.IsZero() {
		c.LastSettlementAt = f.LastSettlementAt.UTC().Format(time.RFC3339Nano)
	}
	for account, b := range f.Balances {
		c.Balances[account] = canonicalBalance{Currency: b.Currency, Available: int64(b.Available)}
	}
	for account, ids := range f.CreditsApplied {
		if len(ids) > 0 {
			c.CreditsApplied[account] = slices.Sorted(slices.Values(ids))
		}
	}
	body, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte(fingerprintDomain), body...))
	return hex.EncodeToString(sum[:8]), nil
}
