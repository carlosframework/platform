package objstore

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// scanProbe is the store the name scan's tests read through: a DirStore
// underneath, every request counted by kind, held for a random latency when
// asked, and failed or held where a test says. Requests are counted as they
// are made, in flight and in all, so a test can read the scan's bound and
// whether anything was still asking after it returned.
type scanProbe struct {
	release.Store

	// latency, when set, holds each request for a random time up to it,
	// waiting on a timer, never sleeping.
	latency time.Duration
	// fail, when set, fails the request it returns an error for.
	fail func(op, key string) error
	// hold, when set, runs before a request is answered and may block; an
	// error it returns fails the request.
	hold func(ctx context.Context, op, key string) error

	mu       sync.Mutex
	requests map[string]int // "op key" -> count

	inflight, peak, total atomic.Int64
	// returned is set by a test once the scan has returned; late counts the
	// requests made after it.
	returned atomic.Bool
	late     atomic.Int64
}

func newScanProbe(s release.Store) *scanProbe {
	return &scanProbe{Store: s, requests: map[string]int{}}
}

// strictProbe is scanProbe on a claim-enabled store: one that runs app
// mutations, so StoreEnvironments is the strict listing.
type strictProbe struct{ *scanProbe }

func (strictProbe) RunAppMutation(ctx context.Context, _, _, _ string, f func(context.Context) error) error {
	return f(ctx)
}

// enter is one request starting: counted, held, failed. leave ends it.
func (p *scanProbe) enter(ctx context.Context, op, key string) error {
	if p.returned.Load() {
		p.late.Add(1)
	}
	n := p.inflight.Add(1)
	for {
		peak := p.peak.Load()
		if n <= peak || p.peak.CompareAndSwap(peak, n) {
			break
		}
	}
	p.total.Add(1)
	p.mu.Lock()
	p.requests[op+" "+key]++
	p.mu.Unlock()
	if p.latency > 0 {
		t := time.NewTimer(rand.N(p.latency + 1))
		select {
		case <-t.C:
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		}
	}
	if p.hold != nil {
		if err := p.hold(ctx, op, key); err != nil {
			return err
		}
	}
	if p.fail != nil {
		return p.fail(op, key)
	}
	return nil
}

func (p *scanProbe) leave() { p.inflight.Add(-1) }

func (p *scanProbe) Get(ctx context.Context, key string) ([]byte, string, error) {
	defer p.leave()
	if err := p.enter(ctx, "get", key); err != nil {
		return nil, "", err
	}
	return p.Store.Get(ctx, key)
}

func (p *scanProbe) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	defer p.leave()
	if err := p.enter(ctx, "put", key); err != nil {
		return "", err
	}
	return p.Store.Put(ctx, key, body, ifMatch)
}

func (p *scanProbe) List(ctx context.Context, prefix string) ([]string, error) {
	defer p.leave()
	if err := p.enter(ctx, "list", prefix); err != nil {
		return nil, err
	}
	return p.Store.List(ctx, prefix)
}

func (p *scanProbe) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	defer p.leave()
	if err := p.enter(ctx, "dirs", prefix); err != nil {
		return nil, err
	}
	return p.Store.ListDirs(ctx, prefix)
}

// count is how many requests of op were made, over every key.
func (p *scanProbe) count(op string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for k, c := range p.requests {
		if strings.HasPrefix(k, op+" ") {
			n += c
		}
	}
	return n
}

// counts is every request made so far, by "op key".
func (p *scanProbe) counts() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[string]int, len(p.requests))
	for k, c := range p.requests {
		out[k] = c
	}
	return out
}

// treeDir is a DirStore a test writes a tree of store records into
// directly, as files: DirStore's Put syncs every write to disk, and a
// tree of a thousand records written through it is most of a test's time.
// What the scan reads goes through the DirStore as ever.
type treeDir struct {
	*release.DirStore
	root string
}

func newTreeDir(t *testing.T) treeDir {
	t.Helper()
	root := t.TempDir()
	return treeDir{DirStore: release.NewDirStore(root), root: root}
}

// write puts body at key as a file, no change index, no sync.
func (d treeDir) write(t *testing.T, key string, body []byte) {
	t.Helper()
	p := filepath.Join(d.root, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
}

// scanTree is a deployment's store records for the scan to walk: accounts
// accounts, each with apps apps, each with envs environment stores. Every
// third app also has its own store (store.json), and every app has a
// config object, so an app with no store at all is still listed. Every
// record names its own bucket, "b-<acct>-<app>-<env>".
type scanTree struct {
	Accounts, Apps, Envs int
	// AppStores is how many apps have their own store.json.
	AppStores int
}

func writeScanTree(t *testing.T, dir treeDir, accounts, apps, envs int) scanTree {
	t.Helper()
	tree := scanTree{Accounts: accounts, Apps: accounts * apps, Envs: accounts * apps * envs}
	for a := 0; a < accounts; a++ {
		acct := scanAcct(a)
		for p := 0; p < apps; p++ {
			app := fmt.Sprintf("app%d", p)
			dir.write(t, release.AppPrefix(acct, app)+"config.json", []byte("{}\n"))
			if p%3 == 0 {
				putScanRecord(t, dir, acct, app, "")
				tree.AppStores++
			}
			for e := 0; e < envs; e++ {
				putScanRecord(t, dir, acct, app, fmt.Sprintf("env%d", e))
			}
		}
	}
	return tree
}

// scanAcct is a valid account name for index i (three to sixteen letters).
func scanAcct(i int) string {
	return "acc" + string(rune('a'+i/26%26)) + string(rune('a'+i%26))
}

// scanBucket is the bucket putScanRecord names for one store.
func scanBucket(acct, app, env string) string {
	return "b-" + acct + "-" + app + "-" + env
}

func putScanRecord(t *testing.T, dir treeDir, acct, app, env string) {
	t.Helper()
	putScanRecordNaming(t, dir, acct, app, env, scanBucket(acct, app, env))
}

// putScanRecordNaming writes a granted store record naming bucket, as
// PutIn writes one.
func putScanRecordNaming(t *testing.T, dir treeDir, acct, app, env, bucket string) {
	t.Helper()
	rec := &Record{
		Schema: Schema, App: app, Environment: env,
		Declared: &Declared{EnvPrefix: "S3", At: time.Now().UTC(), By: "op"},
		Grant:    &GrantBlock{Backend: "aws", Bucket: bucket, Source: GrantSourceOperator, At: time.Now().UTC(), By: "op"},
	}
	body, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	dir.write(t, KeyIn(acct, app, env), append(body, '\n'))
}
