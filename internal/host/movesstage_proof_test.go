package host

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// offProofGate is D3's gate on a box with no proof policy: the held stage
// behaves exactly as it did before D3-held.
func offProofGate(t *testing.T) *release.ProofGate {
	t.Helper()
	return release.NewProofGate(filepath.Join(t.TempDir(), "proof-policy.json"), t.TempDir())
}

// heldProofBox is a target box with a proof policy file and its bake
// directory, for T7 under D3-held.
type heldProofBox struct {
	policy, bake string
	prover       ed25519.PrivateKey
	proverPub    string
}

func newHeldProofBox(t *testing.T) *heldProofBox {
	t.Helper()
	seed, pub, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "test")
	if err != nil {
		t.Fatal(err)
	}
	return &heldProofBox{policy: filepath.Join(t.TempDir(), "proof-policy.json"), bake: t.TempDir(), prover: priv, proverPub: pub}
}

func (b *heldProofBox) require(t *testing.T, app string) {
	t.Helper()
	body := fmt.Sprintf(`{"schema":1,"require":[{"app":%q,"prover":"dev","key":%q}]}`, app, b.proverPub)
	if err := os.WriteFile(b.policy, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (b *heldProofBox) gate() *release.ProofGate { return release.NewProofGate(b.policy, b.bake) }

func (b *heldProofBox) prove(t *testing.T, s release.Store, app string, body []byte) {
	t.Helper()
	sum := sha256.Sum256(body)
	p, err := release.SignProof(b.prover, release.Proof{App: app, Platform: release.AdoptPlatform(), SHA256: hex.EncodeToString(sum[:]),
		Version: "v7", Prover: "dev", ActiveSince: time.Now().Add(-time.Hour).UTC().Truncate(time.Second), ProvenAt: time.Now().UTC().Truncate(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	if err := release.PutProof(context.Background(), s, "bab", p); err != nil {
		t.Fatal(err)
	}
}

// shipPinnedV7 ships bab/app v7 for this platform and promotes it to
// canary/x, so a held stage of it is authorized.
func shipPinnedV7(t *testing.T, s release.Store) {
	t.Helper()
	plat := runtime.GOOS + "-" + runtime.GOARCH
	if err := release.Ship(context.Background(), s, "bab", release.Manifest{App: "app", Version: "v7", Kind: "binary", Artifacts: map[string]release.Artifact{plat: {}}},
		map[string][]byte{plat: []byte("pinned")}); err != nil {
		t.Fatal(err)
	}
	promoteHeld(t, s, "app", "v7")
}

// D3-held, through the target's report: on a box whose policy lists the
// app, an unproven pinned release is T7's not-proven sentence in move
// status, nothing is staged or relayed and live/<host> is untouched. With
// a proof it goes live; with a policy that lists another app T7 is
// unchanged.
func TestHeldReleaseReadyAppliesTheProofGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("covered and unproven is refused", func(t *testing.T) {
		h := newPhase1Harness(t)
		h.start(t, "manual")
		shipPinnedV7(t, h.s)
		h.pass(t)
		box := newHeldProofBox(t)
		box.require(t, "app")
		data, opt := t.TempDir(), t.TempDir()
		tc := h.targetCfg()
		tc.DataDir = data
		tc.ReleaseReady = heldReleaseReady(testRegistry(t), opt, data, "uk-box", hsPub, hsRatchet(t), box.gate(), stageRequester(data))
		h.targetPass(t, tc)
		if f := failing(h.targetReport(t)); f[moves.CheckRelease] != t7NotProven {
			t.Fatalf("T7 = %q, want %q", f[moves.CheckRelease], t7NotProven)
		}
		if v, _ := release.LiveVersion(opt, p1Host); v != "" {
			t.Fatalf("live = %q, want no live link", v)
		}
		if _, err := os.Stat(filepath.Join(opt, "versions")); !os.IsNotExist(err) {
			t.Fatalf("an unproven release was staged: %v", err)
		}
		if _, err := os.Stat(filepath.Join(release.HeldStageDir(data), p1Host+".json")); !os.IsNotExist(err) {
			t.Fatalf("an unproven release was relayed to the root pass: %v", err)
		}
	})

	t.Run("covered and proven publishes", func(t *testing.T) {
		h := newPhase1Harness(t)
		rec := h.start(t, "manual")
		shipPinnedV7(t, h.s)
		h.pass(t)
		box := newHeldProofBox(t)
		box.require(t, "app")
		box.prove(t, h.s, "app", []byte("pinned"))
		opt := t.TempDir()
		if c := heldReleaseReady(testRegistry(t), opt, t.TempDir(), "uk-box", hsPub, hsRatchet(t), box.gate(), nil)(ctx, h.s, rec, "v7"); !c.OK {
			t.Fatalf("T7 = %+v", c)
		}
		if v, _ := release.LiveVersion(opt, p1Host); v != "v7" {
			t.Fatalf("live = %q, want v7", v)
		}
	})

	t.Run("uncovered is unchanged", func(t *testing.T) {
		h := newPhase1Harness(t)
		rec := h.start(t, "manual")
		shipPinnedV7(t, h.s)
		h.pass(t)
		box := newHeldProofBox(t)
		box.require(t, "other")
		opt := t.TempDir()
		if c := heldReleaseReady(testRegistry(t), opt, t.TempDir(), "uk-box", hsPub, hsRatchet(t), box.gate(), nil)(ctx, h.s, rec, "v7"); !c.OK {
			t.Fatalf("T7 = %+v", c)
		}
		if v, _ := release.LiveVersion(opt, p1Host); v != "v7" {
			t.Fatalf("live = %q, want v7", v)
		}
	})
}

// heldRefusalFixture writes three refusal records under bake: a held one
// for hsOp at hsHost, a held one for another move at another host (both in
// the held namespace), and an adoption refusal (no MoveOp) at a third host.
func heldRefusalFixture(t *testing.T, bake string) {
	t.Helper()
	at := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	for _, r := range []release.Refusal{
		{Host: hsHost, App: "titogo", Version: "v7", RefusedAt: at, Kind: release.RefusalNotProven, MoveOp: hsOp},
		{Host: "other.example.com", App: "titogo", Version: "v7", RefusedAt: at, Kind: release.RefusalNotProven, MoveOp: hsOther},
	} {
		if err := release.WriteRefusal(release.HeldRefusalBase(bake), r); err != nil {
			t.Fatal(err)
		}
	}
	if err := release.WriteRefusal(bake, release.Refusal{Host: "adopted.example.com", App: "titogo", Version: "v7", RefusedAt: at, Kind: release.RefusalNotProven}); err != nil {
		t.Fatal(err)
	}
}

// refusalHosts lists the hosts with a refusal record in either namespace,
// sorted.
func refusalHosts(t *testing.T, bake string) string {
	t.Helper()
	recs, err := release.ListRefusals(bake)
	if err != nil {
		t.Fatal(err)
	}
	held, err := release.ListHeldRefusals(bake)
	if err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for _, r := range append(recs, held...) {
		hosts = append(hosts, r.Host)
	}
	sort.Strings(hosts)
	return strings.Join(hosts, ",")
}

// Fix round 1, finding 2, the agent's half: when a move stops being one
// this box prepares (aborted, abandoned, or past ready), the target's pass
// retires its held refusal with the rest of the move's staging state. A
// live move's refusal and an adoption refusal stay.
func TestTargetPassRetiresAnEndedMovesHeldRefusal(t *testing.T) {
	data := t.TempDir()
	heldRefusalFixture(t, data)
	w := &movesWorker{cfg: moveCfg{DataDir: data}}
	w.retireHeldRefusals(map[string]bool{hsOp: true})
	if got := refusalHosts(t, data); got != "adopted.example.com,"+hsHost {
		t.Fatalf("left %q, want the adoption refusal and the live move's", got)
	}
	w.retireHeldRefusals(nil) // no move into this box any more
	if got := refusalHosts(t, data); got != "adopted.example.com" {
		t.Fatalf("left %q, want only the adoption refusal", got)
	}
}

// Fix round 1, finding 2, root's half: the agent cannot remove a record
// root wrote, so the root stage pass retires every held refusal whose move
// the host claim no longer names as moving or landing into this box. A
// claim it cannot read keeps the record; an adoption refusal is never read
// past its MoveOp.
func TestRootRetiresAnAbandonedMovesHeldRefusal(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	data := t.TempDir()
	heldRefusalFixture(t, data)
	hsClaim(t, s, movingOp()) // hsHost: still moving into hsBox under hsOp
	// other.example.com has no claim at all: its move is over.
	retireEndedHeldRefusals(ctx, s, data, hsBox)
	if got := refusalHosts(t, data); got != "adopted.example.com,"+hsHost {
		t.Fatalf("left %q, want the adoption refusal and the live move's", got)
	}

	// The move is abandoned: the claim goes back to serving.
	obs, err := hostclaim.Read(ctx, s, hsHost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hostclaim.Update(ctx, s, obs, hostclaim.ReleaseMove(hsOp, "ie-box")); err != nil {
		t.Fatal(err)
	}
	retireEndedHeldRefusals(ctx, s, data, hsBox)
	if got := refusalHosts(t, data); got != "adopted.example.com" {
		t.Fatalf("left %q, want only the adoption refusal", got)
	}

	// A claim read that fails keeps the record.
	heldRefusalFixture(t, data)
	retireEndedHeldRefusals(ctx, failingClaimStore{s}, data, hsBox)
	if got := refusalHosts(t, data); got != "adopted.example.com,"+hsHost+",other.example.com" {
		t.Fatalf("left %q after failed claim reads, want all three", got)
	}
}

type failingClaimStore struct{ release.Store }

func (failingClaimStore) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", errors.New("bucket unreachable")
}

// Final review finding 1, through heldReleaseReady: an existing link is
// re-checked every time. Bytes replaced after the publication, or a proof
// policy that no longer accepts them, fail T7 with the not-proven sentence
// and nothing is restaged or republished.
func TestT7RechecksAnExistingLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newPhase1Harness(t)
	rec := h.start(t, "manual")
	shipPinnedV7(t, h.s)
	h.pass(t)
	box := newHeldProofBox(t)
	box.require(t, "app")
	box.prove(t, h.s, "app", []byte("pinned"))
	reg, data, opt := testRegistry(t), t.TempDir(), t.TempDir()
	t7 := func() moves.Check {
		return heldReleaseReady(reg, opt, data, "uk-box", hsPub, hsRatchet(t), box.gate(), nil)(ctx, h.s, rec, "v7")
	}
	if c := t7(); !c.OK {
		t.Fatalf("T7 = %+v", c)
	}
	if c := t7(); !c.OK {
		t.Fatalf("T7 on the published link = %+v", c)
	}
	path := release.VersionPath(opt, "bab", "v7", "app")
	if err := os.WriteFile(path, []byte("replaced after publication"), 0o755); err != nil {
		t.Fatal(err)
	}
	if c := t7(); c.OK || c.Reason != t7NotProven {
		t.Fatalf("T7 with replaced bytes = %+v, want %q", c, t7NotProven)
	}
	if got, _ := os.ReadFile(path); string(got) != "replaced after publication" {
		t.Fatalf("T7 restaged the release: %q", got)
	}
	if err := os.WriteFile(path, []byte("pinned"), 0o755); err != nil {
		t.Fatal(err)
	}
	if c := t7(); !c.OK {
		t.Fatalf("T7 with the bytes restored = %+v", c)
	}
	// The policy rotates the prover's key: the proof no longer verifies.
	other := newHeldProofBox(t)
	other.policy = box.policy
	other.require(t, "app")
	if c := t7(); c.OK || c.Reason != t7NotProven {
		t.Fatalf("T7 under a rotated key = %+v, want %q", c, t7NotProven)
	}
}

// Final review finding 1, the review's interleaving with the real lock: a
// publication holds host's held-stage lock while live/<host> names v7, and
// then rolls the link back. T7, read inside that window, waits for the
// lock, finds the link back on v0 and does not pass (here the stage
// relays, so it is waiting for the root stage pass).
func TestT7WaitsOutAPublicationsRollback(t *testing.T) {
	ctx := context.Background()
	h := newPhase1Harness(t)
	rec := h.start(t, "manual")
	shipPinnedV7(t, h.s)
	h.pass(t)
	box := newHeldProofBox(t)
	box.require(t, "app")
	box.prove(t, h.s, "app", []byte("pinned"))
	reg, data, opt := testRegistry(t), t.TempDir(), t.TempDir()
	for v, body := range map[string]string{"v0": "earlier", "v7": "pinned"} {
		if err := release.StageArtifact(opt, "bab", v, "app", []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := release.PointLive(context.Background(), nil, opt, p1Host, "bab", "v0", "app"); err != nil {
		t.Fatal(err)
	}
	prev := heldMaterialize
	t.Cleanup(func() { heldMaterialize = prev })
	heldMaterialize = func(context.Context, release.Store, ed25519.PublicKey, *release.DigestRatchet, string, registry.Route, string, *release.ProofGate, func(func() error) error) (*release.Manifest, error) {
		return nil, fmt.Errorf("%w: read-only", release.ErrStageBlocked)
	}
	swapped, rolledBack := make(chan struct{}), make(chan time.Time, 1)
	go func() {
		err := withHeldStageLock(data, p1Host, func() error {
			if err := release.PointLive(context.Background(), nil, opt, p1Host, "bab", "v7", "app"); err != nil {
				return err
			}
			close(swapped)
			time.Sleep(300 * time.Millisecond)
			err := release.PointLive(context.Background(), nil, opt, p1Host, "bab", "v0", "app")
			rolledBack <- time.Now()
			return err
		})
		if err != nil {
			t.Error(err)
		}
	}()
	<-swapped
	c := heldReleaseReady(reg, opt, data, "uk-box", hsPub, hsRatchet(t), box.gate(), stageRequester(data))(ctx, h.s, rec, "v7")
	answered := time.Now()
	if c.OK {
		t.Fatalf("T7 passed on a link the publication rolled back: %+v", c)
	}
	if at := <-rolledBack; answered.Before(at) {
		t.Fatalf("T7 answered %v before the rollback at %v: it did not wait for the lock", answered, at)
	}
	if c.Reason != t7Waiting {
		t.Fatalf("T7 = %+v, want %q", c, t7Waiting)
	}
}
