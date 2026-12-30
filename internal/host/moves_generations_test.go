//go:build linux

package host

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Spec 2026-11-12 region HA storage generations §6.3: v1 refuses every move
// of a storage-generations host (one whose location has head.json) before
// anything is listed, copied, tombstoned or deleted. A host without
// head.json takes today's path.

// genHeadBody is a valid head.json body.
func genHeadBody(t *testing.T) []byte {
	t.Helper()
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	b, err := json.Marshal(lease.Head{V: lease.HeadVersion, Generation: replicagen.Name(7),
		CreatedBy: lease.HeadCreator{LockGeneration: 7, Box: "ie-a", IID: "i-0abc", Lifetime: "inc-1", At: at},
		History:   []lease.HeadHistory{}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// recMirror records every mirror call the legacy round makes.
type recMirror struct {
	lease.MirrorStore
	mu  sync.Mutex
	ops []string
}

func (m *recMirror) log(op, bucket, key string) {
	m.mu.Lock()
	m.ops = append(m.ops, op+" "+bucket+"/"+key)
	m.mu.Unlock()
}
func (m *recMirror) List(ctx context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	m.log("list", bucket, prefix)
	return m.MirrorStore.List(ctx, bucket, prefix)
}
func (m *recMirror) Copy(ctx context.Context, sb, sk, se, db, dk string) (string, error) {
	m.log("copy", db, dk)
	return m.MirrorStore.Copy(ctx, sb, sk, se, db, dk)
}
func (m *recMirror) Delete(ctx context.Context, bucket, key string) error {
	m.log("delete", bucket, key)
	return m.MirrorStore.Delete(ctx, bucket, key)
}
func (m *recMirror) Get(ctx context.Context, bucket, key string) ([]byte, error) {
	m.log("get", bucket, key)
	return m.MirrorStore.Get(ctx, bucket, key)
}
func (m *recMirror) Put(ctx context.Context, bucket, key string, body []byte) error {
	m.log("put", bucket, key)
	return m.MirrorStore.Put(ctx, bucket, key, body)
}

func (m *recMirror) taken() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.ops...)
}

// genLegacy is the legacy harness with a recording mirror and a HasHead
// that reads head.json from the fake bucket, as lease.HasHead reads it
// from S3, recording each GET.
type genLegacy struct {
	*moveHarness
	m    *recMirror
	asks []string
	fail error
}

func newGenLegacy(t *testing.T) *genLegacy {
	g := &genLegacy{moveHarness: newMoveHarness(t)}
	g.m = &recMirror{MirrorStore: g.f}
	g.cfg.Mirror = func(context.Context, string) (lease.MirrorStore, error) { return g.m, nil }
	g.cfg.HasHead = func(_ context.Context, bucket, loc, region string) (bool, error) {
		g.asks = append(g.asks, bucket+"/"+loc+"/head.json@"+region)
		if g.fail != nil {
			return false, g.fail
		}
		_, ok := g.f.buckets[bucket][loc+"/head.json"]
		return ok, nil
	}
	return g
}

func (g *genLegacy) round(t *testing.T, host string) error {
	t.Helper()
	ctx := context.Background()
	targets, err := moveTargets(ctx, g.s)
	if err != nil {
		t.Fatal(err)
	}
	return legacyMoveRound(ctx, g.s, g.worker(), g.read(t, host), targets)
}

func TestGenerationsMoveLegacyRoundRefusedBeforeAnyRequest(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name  string
		steps []func(*provision.Record) error
	}{
		{"preparing", []func(*provision.Record) error{provision.MoveRequest("uk", now)}},
		{"ready", []func(*provision.Record) error{provision.MoveRequest("uk", now), provision.MovePromoteReady(now)}},
		{"cutting", []func(*provision.Record) error{provision.MoveRequest("uk", now), provision.MovePromoteReady(now), provision.MoveMarkCutting()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGenLegacy(t)
			host := "shop.example.com"
			g.record(t, host, tc.steps...)
			g.f.put("data-ie", "instances/"+host+"/head.json", "h1")
			g.f.put("data-ie", "instances/"+host+"/"+replicagen.Name(7)+"/ltx/0/0000000000000001-0000000000000001.ltx", "e1")
			g.f.put("data-uk", "moves/"+host+"/stale", "s1")
			before := g.read(t, host)
			fenced := 0
			g.cfg.Fence = func(context.Context, string, uint64) error { fenced++; return nil }

			err := g.round(t, host)
			if !errors.Is(err, lease.ErrGenerationsMove) {
				t.Fatalf("round = %v, want ErrGenerationsMove", err)
			}
			if want := []string{"data-ie/instances/" + host + "/head.json@eu-west-1"}; !reflect.DeepEqual(g.asks, want) {
				t.Fatalf("head asks %v, want %v", g.asks, want)
			}
			if ops := g.m.taken(); len(ops) != 0 {
				t.Fatalf("mirror calls %v, want none", ops)
			}
			if len(g.f.ops) != 0 || len(g.statuses) != 0 || fenced != 0 {
				t.Fatalf("ops %v, statuses %v, fences %d: want none", g.f.ops, g.statuses, fenced)
			}
			if after := g.read(t, host); !reflect.DeepEqual(after.Move, before.Move) || after.Region != before.Region {
				t.Fatalf("record moved: %+v, was %+v", after.Move, before.Move)
			}
		})
	}
}

// An answer HasHead cannot give refuses the round with its error.
func TestGenerationsMoveLegacyRoundRefusesAnUnknownAnswer(t *testing.T) {
	g := newGenLegacy(t)
	host := "shop.example.com"
	g.record(t, host, provision.MoveRequest("uk", time.Now()))
	g.f.put("data-ie", "instances/"+host+"/generations/g/snapshot", "e1")
	g.fail = errors.New("head.json: read: injected")
	if err := g.round(t, host); !errors.Is(err, g.fail) {
		t.Fatalf("round = %v, want the head read's error", err)
	}
	if ops := g.m.taken(); len(ops) != 0 {
		t.Fatalf("mirror calls %v, want none", ops)
	}
}

// Without head.json the round is today's: the staged copy is made.
func TestGenerationsMoveLegacyRoundRootLayoutCopies(t *testing.T) {
	g := newGenLegacy(t)
	host := "shop.example.com"
	g.record(t, host, provision.MoveRequest("uk", time.Now()))
	g.f.put("data-ie", "instances/"+host+"/generations/g/snapshot", "e1")
	if err := g.round(t, host); err != nil {
		t.Fatal(err)
	}
	if len(g.asks) != 1 {
		t.Fatalf("head asks %v, want one", g.asks)
	}
	if staged, _ := g.f.List(context.Background(), "data-uk", "moves/"+host+"/"); len(staged) != 1 {
		t.Fatalf("staged %v, want the snapshot", staged)
	}
}

// Abort is the way out of a refused move: it deletes only the staged copy
// and clears the move, and asks nothing of head.json.
func TestGenerationsMoveLegacyAbortStillCompletes(t *testing.T) {
	g := newGenLegacy(t)
	host := "shop.example.com"
	g.record(t, host, provision.MoveRequest("uk", time.Now()), provision.MoveAbort())
	g.f.put("data-ie", "instances/"+host+"/head.json", "h1")
	g.f.put("data-uk", "moves/"+host+"/stale", "s1")
	if err := g.round(t, host); err != nil {
		t.Fatal(err)
	}
	if len(g.asks) != 0 {
		t.Fatalf("abort asked %v", g.asks)
	}
	if got := g.read(t, host); got.Move != nil {
		t.Fatalf("abort did not complete: %+v", got.Move)
	}
	if _, ok := g.f.buckets["data-ie"]["instances/"+host+"/head.json"]; !ok {
		t.Fatal("abort touched the source's head.json")
	}
}

// armMovesPass wires lease.HasHead: a nil HasHead skips the refusal.
func TestGenerationsMoveArmWiresHasHead(t *testing.T) {
	prev := armedMovesWorker.Load()
	t.Cleanup(func() { armedMovesWorker.Store(prev) })
	armMovesPass(activator.Config{}, t.TempDir(), nil, nil, nil, hostwrite.Config{}, ClaimProviders{}, nil, nil, nil, nil)
	if armedMovesWorker.Load().cfg.HasHead == nil {
		t.Fatal("armMovesPass left HasHead nil: the generations refusal is off")
	}
	if armedMovesWorker.Load().cfg.CheckReplica == nil {
		t.Fatal("armMovesPass left CheckReplica nil: the hidden-files refusal is off")
	}
}

// genS3 records the seal world's S3 calls under the host's replica and
// staging prefixes (FailOn sees list|get|copy|delete|put; a GET of an
// absent key is answered before it).
type genS3 struct {
	mu  sync.Mutex
	ops []string
}

func (sw *sealWorld) recordHostS3() *genS3 {
	r := &genS3{}
	src, dst := sealPrefix+"/"+offHost+"/", moves.OfflineReplicaPrefix(offHost, offID)
	sw.fake.FailOn = func(op, key string) error {
		if strings.HasPrefix(key, src) || strings.HasPrefix(key, dst) {
			r.mu.Lock()
			r.ops = append(r.ops, op+" "+key)
			r.mu.Unlock()
		}
		return nil
	}
	sw.t.Cleanup(func() { sw.fake.FailOn = nil })
	return r
}

func (r *genS3) taken() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.ops...)
}

func (sw *sealWorld) putGenHead() string {
	key := sealPrefix + "/" + offHost + "/head.json"
	sw.fake.Put(sealIE, key, genHeadBody(sw.t))
	return key
}

func TestGenerationsMoveOfflineStageRefusedBeforeAnyCopy(t *testing.T) {
	sw := newSealWorld(t)
	ie := sw.ie
	sw.instance(ie)
	head := sw.putGenHead()
	sw.stage()
	rec := sw.recordHostS3()

	err := sw.stagePass(ie)
	if !errors.Is(err, lease.ErrGenerationsMove) {
		t.Fatalf("stage pass = %v, want ErrGenerationsMove", err)
	}
	if got, want := rec.taken(), []string{"get " + head}; !reflect.DeepEqual(got, want) {
		t.Fatalf("S3 calls %v, want only %v", got, want)
	}
	if staged := sw.stagedRel(); len(staged) != 0 {
		t.Fatalf("staged %d objects", len(staged))
	}
	r := sw.report(moves.OfflineRoleStager, "ie-a")
	if r.Phase != moves.OfflinePhaseFailed || !strings.Contains(r.StageError, lease.ErrGenerationsMove.Error()) {
		t.Fatalf("stager report %+v", r)
	}
}

func TestGenerationsMoveOfflineSealRefusedBeforeTheTombstone(t *testing.T) {
	sw := newSealWorld(t)
	ie := sw.ie
	sw.instance(ie)
	head := sw.putGenHead()
	sw.startAndSeal("ie-a", ie)
	owner0, expires0, gen0 := sw.lock()
	rec := sw.recordHostS3()

	err := sw.pass(ie)
	if !errors.Is(err, lease.ErrGenerationsMove) {
		t.Fatalf("seal pass = %v, want ErrGenerationsMove", err)
	}
	if got, want := rec.taken(), []string{"get " + head}; !reflect.DeepEqual(got, want) {
		t.Fatalf("S3 calls %v, want only %v", got, want)
	}
	if owner, expires, gen := sw.lock(); owner != owner0 || !expires.Equal(expires0) || gen != gen0 || strings.Contains(owner, moves.TombstoneOwner(offID)) {
		t.Fatalf("lock %q %v %d, was %q %v %d: the seal tombstoned", owner, expires, gen, owner0, expires0, gen0)
	}
	if _, _, ok := sw.sealRecord(); ok || sw.record().Move.State != provision.OfflineSealing {
		t.Fatal("sealed a generations host")
	}
	if staged := sw.stagedRel(); len(staged) != 0 {
		t.Fatalf("staged %d objects", len(staged))
	}
}

// Without head.json the stage round is today's, through the production
// HasHead (arm wires lease.HasHead as armMovesPass does).
func TestGenerationsMoveOfflineStageRootLayoutCopies(t *testing.T) {
	sw := newSealWorld(t)
	ie := sw.ie
	sw.instance(ie)
	sw.stage()
	sw.mustStagePass(ie)
	sameSizes(t, sw.stagedRel(), sw.replicaRel())
}
