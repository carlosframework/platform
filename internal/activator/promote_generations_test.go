package activator

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

// Spec 2026-11-12 region HA storage generations §6.3: the staging
// fallback never promotes a staged copy over a storage-generations host's
// location (head.json there) nor promotes a staged copy that carries a
// head.json. It is asked only once something is staged, so a plain wake
// pays no request for it.

// recMirrorStore records the promotion's listings, copies and deletes.
type recMirrorStore struct {
	*fakeMirrorStore
	mu  sync.Mutex
	ops []string
}

func (m *recMirrorStore) List(ctx context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	m.mu.Lock()
	m.ops = append(m.ops, "list "+bucket+"/"+prefix)
	m.mu.Unlock()
	return m.fakeMirrorStore.List(ctx, bucket, prefix)
}

func (m *recMirrorStore) Copy(ctx context.Context, sb, sk, se, db, dk string) (string, error) {
	m.mu.Lock()
	m.ops = append(m.ops, "copy "+db+"/"+dk)
	m.mu.Unlock()
	return m.fakeMirrorStore.Copy(ctx, sb, sk, se, db, dk)
}

func (m *recMirrorStore) Delete(ctx context.Context, bucket, key string) error {
	m.mu.Lock()
	m.ops = append(m.ops, "delete "+bucket+"/"+key)
	m.mu.Unlock()
	return m.fakeMirrorStore.Delete(ctx, bucket, key)
}

type promoteGen struct {
	b     *ExecBackend
	m     *recMirrorStore
	asks  []string
	fail  error
	pages *pageClock // the unrestorable pages' timers
}

func newPromoteGen(t *testing.T) *promoteGen {
	p := &promoteGen{b: testExecBackend(t), m: &recMirrorStore{fakeMirrorStore: newFakeMirrorStore()}}
	p.b.Cfg.Region = "eu-west-1"
	p.b.Mirror = p.m
	p.pages = newPageClock()
	p.b.unrestorable = unrestorableState{now: p.pages.clock, after: p.pages.after}
	p.b.HasHead = func(_ context.Context, bucket, loc, region string) (bool, error) {
		p.asks = append(p.asks, bucket+"/"+loc+"/head.json@"+region)
		if p.fail != nil {
			return false, p.fail
		}
		_, ok := p.m.buckets[bucket][loc+"/head.json"]
		return ok, nil
	}
	return p
}

// refusedCleanly checks a refusal made exactly one mirror request, the
// guard listing of moves/<host>/: no second staging listing, no replica
// listing, no copy and no delete. asks is the head.json questions it may
// have put.
func (p *promoteGen) refusedCleanly(t *testing.T, host string, asks []string) {
	t.Helper()
	if want := []string{"list " + p.b.Cfg.Bucket + "/" + MovesPrefix(host)}; !reflect.DeepEqual(p.m.ops, want) {
		t.Fatalf("mirror calls %v, want only %v", p.m.ops, want)
	}
	if !reflect.DeepEqual(p.asks, asks) {
		t.Fatalf("head asks %v, want %v", p.asks, asks)
	}
}

func TestPromoteGenerationsRefusedOverAHeadJSON(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	own := p.b.Cfg.hibernatePrefix(host)
	p.m.put(p.b.Cfg.Bucket, own+"/head.json", "h1")
	p.m.put(p.b.Cfg.Bucket, own+"/g-00000000000000000007/ltx/0/a.ltx", "e0")
	p.m.put(p.b.Cfg.Bucket, MovesPrefix(host)+"generations/a/snapshot", "e1")
	before := len(p.m.buckets[p.b.Cfg.Bucket])

	staged, err := p.b.promoteStagedReplica(context.Background(), host)
	if !errors.Is(err, lease.ErrGenerationsMove) || staged != nil {
		t.Fatalf("promote = %v, %v; want ErrGenerationsMove", staged, err)
	}
	p.refusedCleanly(t, host, []string{p.b.Cfg.Bucket + "/" + own + "/head.json@eu-west-1"})
	if len(p.m.buckets[p.b.Cfg.Bucket]) != before {
		t.Fatalf("promotion changed the bucket: %v", p.m.buckets[p.b.Cfg.Bucket])
	}
}

// A staged copy that is a generations host's replica is not promoted
// either, whatever the own location holds.
func TestPromoteGenerationsRefusesAStagedHeadJSON(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.m.put(p.b.Cfg.Bucket, MovesPrefix(host)+"head.json", "h1")
	p.m.put(p.b.Cfg.Bucket, MovesPrefix(host)+"g-00000000000000000007/ltx/0/a.ltx", "e1")
	if _, err := p.b.promoteStagedReplica(context.Background(), host); !errors.Is(err, lease.ErrGenerationsMove) {
		t.Fatalf("promote = %v, want ErrGenerationsMove", err)
	}
	// The staged head.json refuses before any head.json question.
	p.refusedCleanly(t, host, nil)
}

func TestPromoteGenerationsRefusesAnUnknownAnswer(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.m.put(p.b.Cfg.Bucket, MovesPrefix(host)+"generations/a/snapshot", "e1")
	p.fail = errors.New("head.json: read: injected")
	if _, err := p.b.promoteStagedReplica(context.Background(), host); !errors.Is(err, p.fail) {
		t.Fatalf("promote = %v, want the head read's error", err)
	}
	p.refusedCleanly(t, host, []string{p.b.Cfg.Bucket + "/" + p.b.Cfg.hibernatePrefix(host) + "/head.json@eu-west-1"})
}

// Nothing staged: no head.json request. Staged over the root layout: the
// promotion is today's.
func TestPromoteGenerationsRootLayoutPromotes(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	if staged, err := p.b.promoteStagedReplica(context.Background(), host); err != nil || staged != nil || len(p.asks) != 0 {
		t.Fatalf("nothing staged: %v, %v, asks %v; want no request", staged, err, p.asks)
	}
	p.m.put(p.b.Cfg.Bucket, MovesPrefix(host)+"generations/a/snapshot", "e1")
	staged, err := p.b.promoteStagedReplica(context.Background(), host)
	if err != nil || len(staged) != 1 || len(p.asks) != 1 {
		t.Fatalf("promote = %v, %v, asks %v", staged, err, p.asks)
	}
	if _, ok := p.m.buckets[p.b.Cfg.Bucket][p.b.Cfg.hibernatePrefix(host)+"/generations/a/snapshot"]; !ok {
		t.Fatal("the staged copy was not promoted")
	}
}

// Through Restore: the refusal fails the wake, never falls through to a
// fresh boot.
func TestPromoteGenerationsFailsTheWake(t *testing.T) {
	p := newPromoteGen(t)
	host := "shop.example.com"
	p.m.put(p.b.Cfg.Bucket, p.b.Cfg.hibernatePrefix(host)+"/head.json", "h1")
	p.m.put(p.b.Cfg.Bucket, MovesPrefix(host)+"generations/a/snapshot", "e1")
	restored := false
	old := restoreReplica
	restoreReplica = func(context.Context, string, string, string, string) (bool, error) {
		restored = true
		return false, nil
	}
	t.Cleanup(func() { restoreReplica = old })
	rt := registry.Route{Host: host, Kind: "instance", Socket: filepath.Join(t.TempDir(), "i.sock")}
	fresh, err := p.b.Restore(context.Background(), rt)
	if !errors.Is(err, lease.ErrGenerationsMove) || fresh || restored {
		t.Fatalf("restore = fresh %v, %v, restored %v; want the refusal", fresh, err, restored)
	}
}
