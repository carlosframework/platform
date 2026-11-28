package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/edgesfile"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

type legFixture struct {
	t     *testing.T
	store *release.DirStore
	priv  ed25519.PrivateKey
	leg   *systemLeg
	dd    string
	opt   string
	now   time.Time
}

func newLegFixture(t *testing.T, channel, build string) *legFixture {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	f := &legFixture{t: t, store: release.NewDirStore(t.TempDir()), priv: priv, dd: t.TempDir(), opt: t.TempDir(),
		now: time.Date(2026, 9, 6, 10, 0, 0, 0, time.UTC)}
	getenv := func(k string) string {
		if k == systemChannelEnv {
			return channel
		}
		return ""
	}
	f.leg = newSystemLeg(f.store, pub, getenv, f.dd, f.opt)
	f.leg.build = build
	f.leg.platform = "linux-arm64"
	f.leg.now = func() time.Time { return f.now }
	f.leg.jitter = func(d time.Duration) time.Duration { return d / 2 } // deterministic: half the spread
	return f
}

func (f *legFixture) promote(version string, body []byte, spread time.Duration) {
	f.t.Helper()
	sum := sha256.Sum256(body)
	rel := release.SystemRelease{Version: version, Artifacts: map[string]release.SystemArtifact{
		"linux-arm64": {Key: release.SystemArtifactKey(version, "linux-arm64"), SHA256: hex.EncodeToString(sum[:])}}}
	if _, err := f.store.Put(context.Background(), rel.Artifacts["linux-arm64"].Key, body, ""); err != nil {
		f.t.Fatal(err)
	}
	if _, err := release.PromoteSystem(context.Background(), f.store, release.RootSigner(f.priv), release.SystemComponentRouter, f.leg.channel, rel,
		release.SystemPromoteOptions{Spread: spread}); err != nil {
		f.t.Fatal(err)
	}
}

// replaceArtifact swaps the object under the signed sha. DirStore.Put is
// create-only with an empty if-match, so the overwrite carries the current
// etag — the point is a store whose bytes no longer match the pointer.
func (f *legFixture) replaceArtifact(version string, body []byte) {
	f.t.Helper()
	key := release.SystemArtifactKey(version, "linux-arm64")
	_, etag, err := f.store.Get(context.Background(), key)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.store.Put(context.Background(), key, body, etag); err != nil {
		f.t.Fatal(err)
	}
}

func (f *legFixture) marker() (os.FileInfo, error) {
	return os.Stat(filepath.Join(f.dd, systemRequestMarker))
}

func (f *legFixture) request() *systemRequest {
	var r systemRequest
	if err := readJSONFile(systemRequestPath(f.dd), &r); err != nil {
		return nil
	}
	return &r
}

func TestSystemLegDoesNothingWithoutAPointer(t *testing.T) {
	f := newLegFixture(t, "stable", "v1")
	f.leg.observe(context.Background())
	f.leg.tick(context.Background(), f.now.Add(time.Hour))
	if _, err := f.marker(); err == nil {
		t.Fatal("marker touched with no pointer")
	}
}

func TestSystemLegFetchesVerifiesAndRequestsAfterTheSpread(t *testing.T) {
	f := newLegFixture(t, "stable", "v1")
	body := []byte("ELF v2")
	f.promote("v2", body, 10*time.Minute)
	f.leg.observe(context.Background())
	// One observe with a pointer present arms the pending update — this is
	// what fastConvergeLoop's observe-at-arming relies on.
	if f.leg.pending == nil || f.leg.pending.version != "v2" {
		t.Fatalf("observe armed pending = %+v, want v2", f.leg.pending)
	}
	if _, err := f.marker(); err == nil {
		t.Fatal("requested before the spread elapsed")
	}
	f.leg.tick(context.Background(), f.now.Add(4*time.Minute)) // jitter = 5m
	if _, err := f.marker(); err == nil {
		t.Fatal("requested before the deadline")
	}
	f.leg.tick(context.Background(), f.now.Add(5*time.Minute+time.Second))
	if _, err := f.marker(); err == nil {
		t.Fatal("asked root on the tick that downloaded: a hold that landed meanwhile would not be seen")
	}
	f.leg.tick(context.Background(), f.now.Add(5*time.Minute+3*time.Second))
	if _, err := f.marker(); err != nil {
		t.Fatal("marker not touched after the deadline")
	}
	got, _ := os.ReadFile(systemCachePath(f.dd, "v2"))
	if string(got) != "ELF v2" {
		t.Fatalf("cache = %q", got)
	}
	r := f.request()
	if r == nil || r.Version != "v2" || r.NoOp || r.PromotedAt.IsZero() {
		t.Fatalf("request = %+v", r)
	}
	raw, _ := os.ReadFile(systemRequestPath(f.dd))
	for _, never := range []string{"channel", "key", "sha", "path"} {
		if strings.Contains(string(raw), `"`+never+`"`) {
			t.Errorf("request carries %q — root must not take that from the sandbox", never)
		}
	}
}

func TestSystemLegRetouchesUntilRootAnswers(t *testing.T) {
	t.Parallel()
	f := newLegFixture(t, "stable", "v1")
	f.promote("v2", []byte("x"), 0)
	f.leg.observe(context.Background())
	f.leg.tick(context.Background(), f.now) // downloads
	f.leg.tick(context.Background(), f.now) // asks root
	first, _ := f.marker()
	f.leg.tick(context.Background(), f.now.Add(30*time.Second))
	same, _ := f.marker()
	if !same.ModTime().Equal(first.ModTime()) {
		t.Fatal("re-touched inside the minute throttle")
	}
	// The touch is a rewrite (PathChanged needs a change), so mtime moves.
	time.Sleep(20 * time.Millisecond)
	f.leg.tick(context.Background(), f.now.Add(61*time.Second))
	later, _ := f.marker()
	if !later.ModTime().After(first.ModTime()) {
		t.Fatal("not re-touched after a minute with no result")
	}
	// Root answers: a terminal result for this tuple stops the re-touch and
	// the leg deletes its own cache.
	r := f.request()
	os.MkdirAll(systemRootDir(f.opt), 0o755)
	writeJSONDurable(filepath.Join(systemRootDir(f.opt), "result.json"),
		systemResult{Channel: "stable", Version: "v2", PromotedAt: r.PromotedAt, Outcome: systemOutcomeRolledBack, Reason: "gate", At: f.now}, 0o644)
	time.Sleep(20 * time.Millisecond)
	f.leg.tick(context.Background(), f.now.Add(3*time.Minute))
	final, _ := f.marker()
	if !final.ModTime().Equal(later.ModTime()) {
		t.Fatal("re-touched after a terminal result")
	}
	if _, err := os.Stat(systemCachePath(f.dd, "v2")); err == nil {
		t.Fatal("cache kept after a terminal result")
	}
	// And a later observe of the SAME pointer does nothing: refuse to repeat a failure.
	f.leg.observe(context.Background())
	f.leg.tick(context.Background(), f.now.Add(10*time.Minute))
	if f.leg.pending != nil {
		t.Fatal("re-requested a pointer root already rolled back")
	}
}

func TestSystemLegNoOpRequestFetchesNothing(t *testing.T) {
	f := newLegFixture(t, "stable", "v2")
	f.promote("v2", []byte("same"), 0)
	f.leg.observe(context.Background())
	f.leg.tick(context.Background(), f.now)
	r := f.request()
	if r == nil || !r.NoOp {
		t.Fatalf("request = %+v, want a no-op", r)
	}
	if _, err := os.Stat(systemCachePath(f.dd, "v2")); err == nil {
		t.Fatal("a no-op must not download the artifact")
	}
	// Once root has seen it (seen.json advanced to this PromotedAt), nothing more.
	os.MkdirAll(systemRootDir(f.opt), 0o755)
	writeJSONDurable(filepath.Join(systemRootDir(f.opt), "seen.json"), systemSeen{"stable": r.PromotedAt}, 0o644)
	f.leg.pending = nil
	os.Remove(filepath.Join(f.dd, systemRequestMarker))
	f.leg.observe(context.Background())
	f.leg.tick(context.Background(), f.now.Add(2*time.Minute))
	if _, err := f.marker(); err == nil {
		t.Fatal("requested again after root recorded the watermark")
	}
}

func TestSystemLegIgnoresDevBuildEqualityAndOtherPlatforms(t *testing.T) {
	f := newLegFixture(t, "stable", "dev")
	f.promote("v2", []byte("x"), 0)
	f.leg.platform = "linux-amd64" // no artifact for me
	f.leg.observe(context.Background())
	f.leg.tick(context.Background(), f.now)
	if _, err := f.marker(); err == nil {
		t.Fatal("requested with no artifact for this platform")
	}
}

func TestSystemLegRefusesAnArtifactWhoseShaDoesNotMatch(t *testing.T) {
	f := newLegFixture(t, "stable", "v1")
	f.promote("v2", []byte("good"), 0)
	// Swap the object under the signed sha.
	f.replaceArtifact("v2", []byte("evil"))
	f.leg.observe(context.Background())
	f.leg.tick(context.Background(), f.now)
	if _, err := f.marker(); err == nil {
		t.Fatal("requested an artifact whose sha does not match")
	}
	if _, err := os.Stat(systemCachePath(f.dd, "v2")); err == nil {
		t.Fatal("mismatched artifact left in the cache")
	}
}

func TestSystemLegIgnoresAPointerOlderThanTheWatermark(t *testing.T) {
	f := newLegFixture(t, "stable", "v1")
	f.promote("v2", []byte("x"), 0)
	os.MkdirAll(systemRootDir(f.opt), 0o755)
	writeJSONDurable(filepath.Join(systemRootDir(f.opt), "seen.json"), systemSeen{"stable": time.Now().Add(time.Hour)}, 0o644)
	f.leg.observe(context.Background())
	f.leg.tick(context.Background(), f.now)
	if _, err := f.marker(); err == nil {
		t.Fatal("requested a pointer root would refuse as a replay")
	}
}

// countFetches wraps the leg's fetch seam with a counter, leaving the real
// download in place, and returns a pointer to the count.
func (f *legFixture) countFetches() *int {
	n := 0
	real := f.leg.fetchTo
	f.leg.fetchTo = func(ctx context.Context, key, dst, sha string) error {
		n++
		return real(ctx, key, dst, sha)
	}
	return &n
}

func TestSystemLegBacksOffAGrowingWindowAfterAFailedFetch(t *testing.T) {
	f := newLegFixture(t, "stable", "v1")
	f.promote("v2", []byte("good"), 0)
	fetches := 0
	f.leg.fetchTo = func(ctx context.Context, key, dst, sha string) error {
		fetches++
		return errors.New("store unreachable")
	}
	ctx := context.Background()
	f.leg.observe(ctx)
	f.leg.tick(ctx, f.now) // first attempt: hold off 2s
	if fetches != 1 {
		t.Fatalf("first tick fetched %d times, want 1", fetches)
	}
	f.leg.tick(ctx, f.now.Add(time.Second))
	if fetches != 1 {
		t.Fatal("re-downloaded inside the first backoff window")
	}
	f.leg.tick(ctx, f.now.Add(3*time.Second)) // second attempt: hold off 4s
	if fetches != 2 {
		t.Fatalf("after the 2s window fetched %d times, want 2", fetches)
	}
	f.leg.tick(ctx, f.now.Add(5*time.Second))
	if fetches != 2 {
		t.Fatal("backoff did not grow: re-downloaded 2s after the second failure")
	}
	f.leg.tick(ctx, f.now.Add(8*time.Second)) // third attempt: hold off 8s
	if fetches != 3 {
		t.Fatalf("after the 4s window fetched %d times, want 3", fetches)
	}
	if f.leg.backoff != 8*time.Second {
		t.Fatalf("ladder = %s after three failures, want 8s", f.leg.backoff)
	}
	if _, err := f.marker(); err == nil {
		t.Fatal("asked root to apply an artifact that never downloaded")
	}
}

func TestSystemLegReusesAVerifiedCacheOnARetry(t *testing.T) {
	f := newLegFixture(t, "stable", "v1")
	f.promote("v2", []byte("ELF v2"), 0)
	fetches := f.countFetches()
	ctx := context.Background()
	f.leg.observe(ctx)
	f.leg.tick(ctx, f.now)
	f.leg.tick(ctx, f.now) // the request, on the tick after the download
	if *fetches != 1 {
		t.Fatalf("first tick fetched %d times, want 1", *fetches)
	}
	// Root defers: it could not reach the store to verify the pointer.
	r := f.request()
	os.MkdirAll(systemRootDir(f.opt), 0o755)
	writeJSONDurable(filepath.Join(systemRootDir(f.opt), "result.json"),
		systemResult{Channel: "stable", Version: "v2", PromotedAt: r.PromotedAt, Outcome: systemOutcomeDeferred,
			Reason: "store", At: f.now.Add(500 * time.Millisecond)}, 0o644)
	f.leg.tick(ctx, f.now.Add(time.Second))   // sees the deferral, re-deadlines
	f.leg.tick(ctx, f.now.Add(4*time.Second)) // retries
	if *fetches != 1 {
		t.Fatalf("retry re-downloaded an artifact the cache already holds (%d fetches)", *fetches)
	}
	if got, _ := os.ReadFile(systemCachePath(f.dd, "v2")); string(got) != "ELF v2" {
		t.Fatalf("cache = %q after the retry", got)
	}
}

func TestSystemLegSaysNotForThisBoxOnce(t *testing.T) {
	f := newLegFixture(t, "stable", "v1")
	f.promote("v2", []byte("x"), 0)
	f.leg.platform = "linux-amd64" // no artifact for me
	lines := 0
	f.leg.logf = func(format string, args ...any) { lines++ }
	for i := 0; i < 3; i++ {
		f.leg.observe(context.Background())
	}
	if lines != 1 {
		t.Fatalf("three observes of the same pointer logged %d lines, want 1", lines)
	}
}

func TestSystemLegPrunesTheCacheOfSupersededVersions(t *testing.T) {
	f := newLegFixture(t, "stable", "v1")
	f.promote("v2", []byte("two"), 0)
	ctx := context.Background()
	f.leg.observe(ctx)
	f.leg.tick(ctx, f.now) // downloads
	f.leg.tick(ctx, f.now) // asks root
	if _, err := os.Stat(systemCachePath(f.dd, "v2")); err != nil {
		t.Fatalf("v2 not cached: %v", err)
	}
	// v3 lands before root ever answered for v2.
	f.promote("v3", []byte("three"), 0)
	f.leg.observe(ctx)
	if _, err := os.Stat(systemCachePath(f.dd, "v2")); err == nil {
		t.Fatal("v2's binary kept after v3 superseded it")
	}
	if f.request() == nil {
		t.Fatal("the prune took the request with it")
	}
}

func TestFastTickRunsTheSystemLeg(t *testing.T) {
	fx := newFastFixture(t)
	d := fx.deps(nil)
	observes := 0
	d.systemLeg = &systemLeg{observeHook: func() { observes++ }}
	ctx := context.Background()
	fastTick(ctx, d, time.Now()) // boot seed
	if observes != 0 {
		t.Fatalf("boot seed observed %d times", observes)
	}
	release.BumpSerial(ctx, fx.store, time.Now())
	fastTick(ctx, d, time.Now().Add(10*time.Second))
	if observes != 1 {
		t.Fatalf("one serial move → %d observes", observes)
	}
}

// This first witness uses the signed pointer and the real artifact/root request path.
func TestSystemLegGroupReaderRollback(t *testing.T) {
	t.Run("paths", testSystemLegGroupReaderRollbackPaths)
	f := newLegFixture(t, "stable", "v2")
	f.promote("v1", []byte("old reader"), 0)
	// A group is already published, including its retained namespace.
	if _, err := f.store.Put(t.Context(), "control/edges/g-01234567890123456789.json", []byte(`{"v":1,"box":"g-01234567890123456789","region":"other","placement":"other-pool","box_role":"serve","admitted":true,"drained":false,"capabilities":["names-2"],"hosts":{"held.example":{"role":"home"}}}`), ""); err != nil {
		t.Fatal(err)
	}
	e := readerFold(t, f.store)
	f.leg.readers = e.GroupReaderSnapshot
	f.now = time.Now()
	f.leg.observe(t.Context())
	f.leg.tick(t.Context(), f.now)
	if f.request() != nil {
		t.Error("old reader wrote root request with group publisher present")
	}
	if _, err := f.marker(); err == nil {
		t.Error("old reader touched root marker")
	}
	if _, err := os.Stat(systemCachePath(f.dd, "v1")); err == nil {
		t.Error("old reader fetched artifact")
	}
}

func TestSystemLegGroupReaderLegacyEvidence(t *testing.T) {
	for _, tc := range []string{"nil-fold", "unreadable", "corrupt", "mismatched-key", "list-failure", "freshness-lapse", "fixed-g-label", "group-seen-incomplete", "group-seen-nil", "group-seen-retired"} {
		t.Run(tc, func(t *testing.T) {
			f := newLegFixture(t, "stable", "v3")
			f.now = time.Now()
			f.promote("v1.0.0", []byte("old reader"), 0)
			s := &readerStore{Store: f.store}
			box := "peer"
			if tc == "fixed-g-label" {
				box = "g-web"
			}
			if strings.HasPrefix(tc, "group-seen") {
				box = "g-01234567890123456789"
			}
			body := `{"v":1,"box":"` + box + `","capabilities":["names-2"],"hosts":{}}`
			if tc == "corrupt" {
				body = `{"v":`
			}
			if tc == "mismatched-key" {
				body = strings.ReplaceAll(body, `"peer"`, `"different"`)
			}
			if _, err := s.Put(t.Context(), edgesfile.Key(box), []byte(body), ""); err != nil {
				t.Fatal(err)
			}
			var foldStore release.Store = s
			if tc == "unreadable" {
				foldStore = unreadableLegEdges{s}
			}
			if tc == "list-failure" {
				s.listErr = true
			}
			e := readerFold(t, foldStore)
			f.leg.readers = e.GroupReaderSnapshot
			f.leg.observe(t.Context())
			if strings.HasPrefix(tc, "group-seen") {
				f.leg.tick(t.Context(), time.Now())
				if f.request() != nil {
					t.Fatal("group allowed old reader")
				}
			}
			snap := e.GroupReaderSnapshot()
			switch tc {
			case "nil-fold", "group-seen-nil":
				snap = edgesfile.ReaderSnapshot{}
			case "freshness-lapse":
				snap.CheckedAt = time.Now().Add(-6 * time.Minute)
			case "group-seen-retired":
				snap.Files = nil
			case "group-seen-incomplete":
				snap.Files = nil
				snap.Complete = false
			}
			f.leg.readers = func() edgesfile.ReaderSnapshot { return snap }
			fetches := f.countFetches()
			f.leg.tick(t.Context(), time.Now()) // downloads
			f.leg.tick(t.Context(), time.Now()) // asks root
			want := !strings.HasPrefix(tc, "group-seen") || tc == "group-seen-retired"
			_, markerErr := f.marker()
			if (f.request() != nil) != want || (markerErr == nil) != want || (*fetches == 1) != want {
				t.Fatalf("request=%v marker=%v fetches=%d want permit=%v", f.request(), markerErr, *fetches, want)
			}
		})
	}
}

type unreadableLegEdges struct{ release.Store }

func (s unreadableLegEdges) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasPrefix(key, edgesfile.Prefix) {
		return nil, "", errors.New("edges read failed")
	}
	return s.Store.Get(ctx, key)
}

func testSystemLegGroupReaderRollbackPaths(t *testing.T) {
	for _, tc := range []string{"booting", "empty-booting", "standby", "retained-no-dial", "missing-fold", "stale-fold", "incomplete-fold", "arrival-during-spread", "cached", "deferred", "retouch", "unknown-upload", "unknown-newer-tag", "known-missing", "verified", "verified-upload", "retired", "fixed-old", "fixed-upload"} {
		t.Run(tc, func(t *testing.T) {
			f := newLegFixture(t, "stable", "v3")
			f.now = time.Now()
			target := "v1.0.0"
			if tc == "unknown-upload" || tc == "fixed-upload" || tc == "verified-upload" {
				target = "upload-abc123"
			}
			if tc == "unknown-newer-tag" {
				target = "v999.0.0"
			}
			if tc == "verified" {
				target = "v2.0.0"
			}
			body := []byte("target artifact")
			f.promote(target, body, 0)
			s := &readerStore{Store: f.store}
			putGroup := func() {
				role, admitted := "serve", true
				if tc == "booting" || tc == "empty-booting" {
					role, admitted = "booting", false
				}
				if tc == "standby" {
					role, admitted = "drain", false
				}
				v := map[string]any{"v": 1, "box": "g-01234567890123456789", "region": "other-region", "placement": "other-pool", "box_role": role, "admitted": admitted, "drained": false, "capabilities": []string{"names-2"}, "hosts": map[string]any{"held.example": map[string]any{"role": "home"}}}
				if tc == "empty-booting" {
					v["hosts"] = map[string]any{}
				}
				if tc == "retained-no-dial" {
					v["generation"] = "2000-01-01T00:00:00Z"
					v["admitted"] = false
				}
				raw, _ := json.Marshal(v)
				if _, err := s.Put(t.Context(), edgesfile.Key("g-01234567890123456789"), raw, ""); err != nil {
					t.Fatal(err)
				}
			}
			fixed := strings.HasPrefix(tc, "fixed-") || tc == "retired"
			arrival := tc == "arrival-during-spread" || tc == "deferred" || tc == "retouch"
			if !fixed && !arrival {
				putGroup()
			}
			if tc == "retired" {
				putGroup()
			}
			e := readerFold(t, s)
			if tc == "retired" {
				if !e.GroupReaderSnapshot().HasGroupNamespace() {
					t.Fatal("retirement fixture never had a publisher")
				}
				if err := s.Delete(t.Context(), edgesfile.Key("g-01234567890123456789")); err != nil {
					t.Fatal(err)
				}
				e.ArmHomeMap() // Task 8 must serialize this full readback with rollback.
			}
			snapshot := func() edgesfile.ReaderSnapshot {
				sn := e.GroupReaderSnapshot()
				switch tc {
				case "missing-fold":
					return edgesfile.ReaderSnapshot{GroupObserved: sn.GroupObserved}
				case "stale-fold":
					sn.CheckedAt = f.now.Add(-6 * time.Minute)
				case "incomplete-fold":
					sn.Complete = false
				case "known-missing":
					sn.KnownReaders = []string{"known-live"}
				}
				return sn
			}
			f.leg.readers = snapshot
			// The reader must trust a verified digest, not the pointer's version.
			sum := sha256.Sum256(body)
			f.leg.namesRelease = namesReleasePin{FirstRelease: "v2.0.0", Digests: map[string][]string{"linux-arm64": {strings.Repeat("0", 64)}}}
			if tc == "verified" || tc == "verified-upload" {
				f.leg.namesRelease.Digests["linux-arm64"] = []string{hex.EncodeToString(sum[:])}
			}
			fetches := 0
			fetch := f.leg.fetchTo
			f.leg.fetchTo = func(c context.Context, key, dst, sha string) error { fetches++; return fetch(c, key, dst, sha) }
			f.now = time.Now()
			f.leg.observe(t.Context())
			if f.leg.pending == nil {
				t.Fatal("signed target did not arm")
			}
			if tc == "cached" {
				p := systemCachePath(f.dd, target)
				if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, body, 0644); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "deferred" || tc == "retouch" {
				f.leg.tick(t.Context(), f.now) // downloads
				f.leg.tick(t.Context(), f.now) // asks root
				if f.request() == nil {
					t.Fatal("pre-group request missing")
				}
				if tc == "deferred" {
					r := f.request()
					if err := os.MkdirAll(systemRootDir(f.opt), 0755); err != nil {
						t.Fatal(err)
					}
					if err := writeJSONDurable(filepath.Join(systemRootDir(f.opt), "result.json"), systemResult{Channel: "stable", Version: target, PromotedAt: r.PromotedAt, Outcome: systemOutcomeDeferred, At: f.now.Add(time.Second)}, 0644); err != nil {
						t.Fatal(err)
					}
				}
			}
			if arrival {
				putGroup()
				e.ArmHomeMap()
			}
			if tc == "arrival-during-spread" {
				f.leg.pending.deadline = f.now.Add(time.Minute)
			}
			// Snapshot timestamps follow actual read time; run ticks after that read.
			at := time.Now().Add(2 * time.Minute)
			beforeFetch, beforeGet, beforeList := fetches, s.gets, s.lists
			requestBefore, _ := os.ReadFile(systemRequestPath(f.dd))
			markerBefore, _ := os.ReadFile(filepath.Join(f.dd, systemRequestMarker))
			f.leg.tick(t.Context(), at)
			f.leg.tick(t.Context(), at.Add(10*time.Second))
			allow := fixed || tc == "verified" || tc == "verified-upload"
			if allow {
				if f.request() == nil {
					t.Fatal("permitted target did not request root")
				}
				if _, err := f.marker(); err != nil {
					t.Fatal(err)
				}
			} else {
				after, _ := os.ReadFile(systemRequestPath(f.dd))
				marker, _ := os.ReadFile(filepath.Join(f.dd, systemRequestMarker))
				if fetches != beforeFetch || !bytes.Equal(after, requestBefore) || !bytes.Equal(marker, markerBefore) {
					t.Fatalf("refusal fetched=%d request=%q marker=%q", fetches-beforeFetch, after, marker)
				}
			}
			if s.gets != beforeGet || s.lists != beforeList {
				t.Fatal("gate added cloud reads")
			}
		})
	}
}

func TestSystemLegNames2ReleasePin(t *testing.T) {
	const arm64Digest = "310ab5b97a52fa0d4c033393c3d2649adeda2c53e842fff81cd0c7ef57e16cd4"
	const amd64Digest = "400d62739efe8994f93d0ca96dc3a6d0d499e6f4ea53db64069177dea8360176"
	for _, tc := range []struct {
		name, version, source, platform, digest string
		emptyFloor, allow                       bool
	}{
		{name: "production-arm64", version: "v0.34.5", digest: arm64Digest, allow: true},
		{name: "production-amd64", version: "v0.34.5", platform: "linux-amd64", digest: amd64Digest, allow: true},
		{name: "release-at-floor", version: "v0.34.5", source: "release:v0.34.5", allow: true},
		{name: "later-release", version: "v0.34.6", source: "release:v0.34.6", allow: true},
		{name: "release-below-floor", version: "v0.34.4", source: "release:v0.34.4"},
		{name: "file-unknown", version: "v0.34.9", source: "file"},
		{name: "file-pinned", version: "v0.34.9", source: "file", digest: arm64Digest, allow: true},
		{name: "empty-source", version: "v0.34.9"},
		{name: "mismatched-source", version: "v0.36.0", source: "release:v0.35.0"},
		{name: "mismatched-source-pinned", version: "v0.36.0", source: "release:v0.35.0", digest: arm64Digest, allow: true},
		{name: "prerelease", version: "v0.35.0-rc1", source: "release:v0.35.0-rc1"},
		{name: "missing-v", version: "0.35.0", source: "release:0.35.0"},
		{name: "missing-patch", version: "v0.35", source: "release:v0.35"},
		{name: "overflow", version: "v999999999999999999999999999999.0.0", source: "release:v999999999999999999999999999999.0.0"},
		{name: "empty-floor-release", version: "v0.34.6", source: "release:v0.34.6", emptyFloor: true},
		{name: "empty-floor-pinned", version: "v0.34.5", digest: arm64Digest, emptyFloor: true},
		{name: "pinned-below-floor", version: "v0.34.4", digest: arm64Digest},
		{name: "wrong-platform-pin", version: "v0.34.5", digest: amd64Digest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLegFixture(t, "stable", "v0.34.0")
			if tc.platform != "" {
				f.leg.platform = tc.platform
			}
			if tc.emptyFloor {
				f.leg.namesRelease.FirstRelease = ""
			}
			body := []byte("names-2 test artifact")
			sum := sha256.Sum256(body)
			digest := hex.EncodeToString(sum[:])
			if tc.digest != "" {
				digest = tc.digest
			}
			art := release.SystemArtifact{Key: release.SystemArtifactKey(tc.version, f.leg.platform), SHA256: digest}
			rel := release.SystemRelease{Version: tc.version, Source: tc.source, Artifacts: map[string]release.SystemArtifact{f.leg.platform: art}}
			if _, err := f.store.Put(t.Context(), art.Key, body, ""); err != nil {
				t.Fatal(err)
			}
			if _, err := release.PromoteSystem(t.Context(), f.store, release.RootSigner(f.priv), release.SystemComponentRouter, f.leg.channel, rel, release.SystemPromoteOptions{}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.Put(t.Context(), edgesfile.Key("g-01234567890123456789"), []byte(`{"v":1,"box":"g-01234567890123456789","box_role":"serve","admitted":true,"capabilities":["names-2"],"hosts":{}}`), ""); err != nil {
				t.Fatal(err)
			}
			s := &readerStore{Store: f.store}
			e := readerFold(t, s)
			if !e.GroupReaderSnapshot().HasGroupNamespace() {
				t.Fatal("fixture has no live group namespace")
			}
			f.leg.readers = e.GroupReaderSnapshot
			if tc.digest != "" {
				// Published release bytes are not a fixture. Stub only their fetch;
				// observe still verifies the signed pointer carrying the real pin.
				f.leg.fetchTo = func(_ context.Context, key, dst, sha string) error {
					if key != art.Key || sha != digest {
						t.Fatalf("fetch key=%q sha=%q", key, sha)
					}
					return os.WriteFile(dst, body, 0644)
				}
			}
			fetches := f.countFetches()
			f.now = time.Now()
			f.leg.observe(t.Context())
			if f.leg.pending == nil {
				t.Fatal("signed target did not arm")
			}
			beforeGet, beforeList := s.gets, s.lists
			f.leg.tick(t.Context(), f.now)
			f.leg.tick(t.Context(), f.now.Add(10*time.Second))
			request := f.request()
			_, markerErr := f.marker()
			if tc.allow {
				if *fetches != 1 || request == nil || request.Version != tc.version || markerErr != nil {
					t.Fatalf("permitted target: fetches=%d request=%+v marker=%v", *fetches, request, markerErr)
				}
			} else {
				_, requestErr := os.Stat(systemRequestPath(f.dd))
				if *fetches != 0 || !os.IsNotExist(requestErr) || !os.IsNotExist(markerErr) {
					t.Fatalf("refused target: fetches=%d request=%+v requestErr=%v marker=%v", *fetches, request, requestErr, markerErr)
				}
			}
			if s.gets != beforeGet || s.lists != beforeList {
				t.Fatal("gate added store reads")
			}
		})
	}
}
