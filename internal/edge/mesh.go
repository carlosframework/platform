package edge

// The mesh key — housekeeper-minted, edge-mirrored, HMAC hop vocabulary
// (spec docs/superpowers/specs/2026-08-22-multi-region-backhaul-design.md,
// Part 3, Task 2).
//
// A multi-region deployment has more than one edge; Tasks 3/4 have one edge
// forward a request to another (a "hop") when it does not own the region a
// request landed in. That hop has to prove it came from a box inside this
// deployment's own mesh — the writer map's answer is the same shape the
// housekeeper's other duties already use: exactly ONE box mints a shared
// secret, every box mirrors it, and no second election is invented.
//
//   - mintMeshKey is the housekeeper duty (wired beside the releases
//     retention prune, internal/host/agent.go): 32 random bytes,
//     hex-encoded, written to control/edge-mesh-key with an empty ifMatch —
//     release.Store's create-only form. That IS the compare-and-swap: two
//     housekeepers racing the same tick (the transient double-holder window
//     housekeeper.go's poll cadence allows) both attempt the Put, exactly
//     one wins, and the loser's release.ErrCASConflict is not a failure —
//     it is proof a key already exists, which is the only thing this func
//     promises. Every later tick calls it again and finds the same
//     conflict, forever, for the deployment's life: minting is a one-time
//     event, not a duty that ever "finishes".
//
//   - signHop / verifyHop are the hop vocabulary Task 3/4 wire onto the
//     request path under the headers X-Carlos-Hop: 1 and X-Carlos-Hop-Auth:
//     <unix>:<hex>. The MAC binds the target host into the signature so one
//     hop's header cannot be replayed against another, and the timestamp
//     bounds replay in time (±hopSkew) independent of the host check.
//
//   - Rotation's READ side ships in this task, ahead of any code that
//     writes .next: control/edge-mesh-key.next mirrors a rotation
//     successor while one is in flight, loadMeshKeys reads both,
//     verifyHopEitherKey accepts a signature under either, and signingKey
//     is what a signer consults to prefer .next the instant it exists —
//     never waiting for a runbook step. That is what makes the promotion
//     itself (copy .next over control/edge-mesh-key, delete .next) safe as
//     a plain runbook action: every verifier already accepts both keys
//     before promotion happens, so there is no window where a box that
//     picked up .next early gets refused by a box that hasn't promoted yet.
//
// Single-box inertness: on a deployment with one platform box, this box is
// always the housekeeper (housekeeper.go's housekeeperSole), so it mints its
// own mesh key and nothing else ever reads it — Tasks 3/4 are the first
// readers. Minting here is therefore inert today, by design: this task ships
// the vocabulary and the mint, not a consumer.
import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// meshKeyKey is the control-plane object the housekeeper mints once per
// deployment. Named beside the storedoor ACL tripwire
// (TestDoorNeverServesCertMaterial), which refuses to serve it — a fleet
// box authenticating through the store door must never read this key.
const meshKeyKey = "control/edge-mesh-key"

// meshKeyNextKey is the rotation successor, mirrored alongside meshKeyKey
// only while a rotation is in flight. Promoting it (copy over meshKeyKey,
// delete this object) is a runbook step, not code this task ships — see the
// file header.
const meshKeyNextKey = meshKeyKey + ".next"

// meshKeyBytes is the random key length before hex encoding: 256 bits,
// matched to the HMAC-SHA256 hop signature below.
const meshKeyBytes = 32

// hopSkew bounds how far a hop signature's timestamp may drift from the
// verifier's clock, in either direction: generous enough for ordinary box
// clock skew and request latency, tight enough that a captured header stops
// working well within a minute.
const hopSkew = 30 * time.Second

// mintMeshKey mints the deployment's mesh key if, and only if, nothing has
// minted one yet. crypto/rand is required — this key authenticates hops
// between platform boxes, so it gets the same random source every other
// credential in this codebase does, never math/rand.
func mintMeshKey(ctx context.Context, s release.Store) error {
	buf := make([]byte, meshKeyBytes)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Errorf("mesh key: read random bytes: %w", err)
	}
	body := []byte(hex.EncodeToString(buf))
	if _, err := s.Put(ctx, meshKeyKey, body, ""); err != nil {
		if errors.Is(err, release.ErrCASConflict) {
			// Success-by-other: a key already exists (this box's earlier
			// tick, or another housekeeper that won the same race). Debug,
			// not error — this is the steady state for every tick after the
			// first, forever.
			log.Printf("edge: mesh key: already minted")
			return nil
		}
		return fmt.Errorf("mesh key: put: %w", err)
	}
	log.Printf("edge: mesh key: minted")
	return nil
}

// MintMeshKey is mintMeshKey's exported wrapper — the seam
// internal/host's housekeeper duty calls through, so the duty lives beside
// the releases-retention prune in internal/host/agent.go while the key's own
// shape (its object name, its random-byte discipline) stays edge's to own.
func MintMeshKey(ctx context.Context, s release.Store) error {
	return mintMeshKey(ctx, s)
}

// getMeshKeyHex reads and hex-decodes one mirrored mesh-key object, folding
// "does not exist" (os.ErrNotExist) into (nil, nil) — the ordinary case for
// meshKeyNextKey outside a rotation window, and for meshKeyKey itself before
// the housekeeper's first tick on a brand new deployment.
func getMeshKeyHex(ctx context.Context, s release.Store, key string) ([]byte, error) {
	body, _, err := s.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("mesh key: get %s: %w", key, err)
	}
	dec, err := hex.DecodeString(string(body))
	if err != nil {
		return nil, fmt.Errorf("mesh key: %s: not valid hex: %w", key, err)
	}
	return dec, nil
}

// loadMeshKeys is the dual-accept read side's key material access: it reads
// BOTH control/edge-mesh-key and control/edge-mesh-key.next. current is nil
// only before the housekeeper has minted anything; next is nil the whole
// rest of the time — nearly always, since a rotation is a deliberate,
// short-lived operator action.
func loadMeshKeys(ctx context.Context, s release.Store) (current, next []byte, err error) {
	current, err = getMeshKeyHex(ctx, s, meshKeyKey)
	if err != nil {
		return nil, nil, err
	}
	next, err = getMeshKeyHex(ctx, s, meshKeyNextKey)
	if err != nil {
		return nil, nil, err
	}
	return current, next, nil
}

// signingKey is which of the two mirrored keys a signer should use: .next
// the instant it exists, else current. A signer never waits for the
// runbook's promotion step — verifyHopEitherKey's dual-accept on the reader
// side is what makes that safe, so switching signers over early costs
// nothing and shortens how long a rotation needs both keys mirrored.
func signingKey(current, next []byte) []byte {
	if len(next) > 0 {
		return next
	}
	return current
}

// signHop produces the value of the X-Carlos-Hop-Auth header: an
// HMAC-SHA256 over "host\nunix-timestamp", hex-encoded and prefixed with the
// timestamp so a verifier does not have to guess it. host is bound into the
// MAC so a signature minted for one hop cannot be replayed against another.
func signHop(key []byte, host string, now time.Time) string {
	ts := strconv.FormatInt(now.Unix(), 10)
	return ts + ":" + hex.EncodeToString(hopMAC(key, host, ts))
}

// verifyHop checks an X-Carlos-Hop-Auth header against a single key: the
// timestamp must parse and fall within ±hopSkew of now, and the MAC must
// match under constant-time comparison (hmac.Equal) — a hop signature is
// exactly the kind of secret-derived value a timing side channel could leak,
// so no byte-wise or string-equality shortcut is taken anywhere in this
// path.
func verifyHop(key []byte, host, header string, now time.Time) bool {
	ts, sig, ok := strings.Cut(header, ":")
	if !ok || ts == "" || sig == "" {
		return false
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return false
	}
	skew := now.Sub(time.Unix(sec, 0))
	if skew < 0 {
		skew = -skew
	}
	if skew > hopSkew {
		return false
	}
	got, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	return hmac.Equal(got, hopMAC(key, host, ts))
}

// verifyHopEitherKey is the dual-accept read side of a rotation: it accepts
// a signature made under either mirrored key, current or next, so neither a
// straggling signer still on the old key nor one that has already switched
// to .next (signingKey prefers it immediately) is ever refused while both
// are mirrored. Task 3/4's request path calls this once it has loaded both
// keys via loadMeshKeys.
func verifyHopEitherKey(current, next []byte, host, header string, now time.Time) bool {
	if len(next) > 0 && verifyHop(next, host, header, now) {
		return true
	}
	if len(current) > 0 && verifyHop(current, host, header, now) {
		return true
	}
	return false
}

// hopMAC is the MAC signHop and verifyHop both compute — one place so the
// two can never drift out of sync on what bytes are actually signed.
func hopMAC(key []byte, host, ts string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(host))
	mac.Write([]byte("\n"))
	mac.Write([]byte(ts))
	return mac.Sum(nil)
}
