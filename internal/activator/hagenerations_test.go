package activator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Storage generations, Task 1: every consumer of Lock.Release and
// MarkerOwner reads a generations lock (carlos_generation) and a
// generations release marker (carlos_release_g, owner ;gen=1) as it reads
// the ordinary formats. Each view below is decoded from a stored body, as
// the lock reader produces it.

// genView decodes body as the lock reader does.
func genView(t *testing.T, body []byte) hafresh.View {
	t.Helper()
	v, err := hafresh.DecodeLock(body, `"e"`)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// formatMarker is a release marker body in either format.
func formatMarker(t *testing.T, gen bool, m hafresh.Marker) []byte {
	t.Helper()
	m.Gen = gen
	body, err := hafresh.MarkerBody(5, m)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// formatHeld is a held HA lock body in either format.
func formatHeld(t *testing.T, gen bool, owner string, expires time.Time) []byte {
	t.Helper()
	l := hafresh.Lock{Generation: 5, ExpiresAt: expires.UTC(), Owner: owner}
	if gen {
		l.GenName = replicagen.Name(5)
	}
	body, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func formatName(gen bool) string {
	if gen {
		return "generations"
	}
	return "ordinary"
}

func TestHADutyReadsGenerationsLocks(t *testing.T) {
	now := time.Now()
	base := DutyInput{HA: true, Host: "shop.example.com", Lifetime: "life", Self: hafresh.Self{Ref: "a", IID: "i-a"}, ViewKnown: true, Eligible: []string{"a"}}
	for _, gen := range []bool{false, true} {
		for _, c := range []struct {
			name string
			body []byte
			want DutyDecision
		}{
			{"own release", formatMarker(t, gen, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "life", Clean: true}), DutyAttempt},
			{"peer release", formatMarker(t, gen, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Lifetime: "life", Clean: true}), Defer},
			{"own release, other lifetime", formatMarker(t, gen, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "old", Clean: true}), Defer},
			{"own holder", formatHeld(t, gen, "box/v1;ref=a;iid=i-a;pid=7;ha=1", now.Add(time.Hour)), DutyAttempt},
			{"peer holder", formatHeld(t, gen, heldByB, now.Add(time.Hour)), Defer},
		} {
			t.Run(formatName(gen)+", "+c.name, func(t *testing.T) {
				v := genView(t, c.body)
				if v.Generations() != gen {
					t.Fatalf("decoded format %v, want %v", v.Generations(), gen)
				}
				in := base
				in.Observed = &v
				if got := DecideDuty(in); got != c.want {
					t.Fatalf("got %v want %v", got, c.want)
				}
			})
		}
	}
}

func TestPlacementReadsGenerationsLocks(t *testing.T) {
	now := time.Now()
	rt := registry.Route{Host: "shop.example.com"}
	self := hafresh.Self{Ref: "a"}
	for _, gen := range []bool{false, true} {
		snap := placementSnapshot(now)
		clean := genView(t, formatMarker(t, gen, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Clean: true}))
		if d := DecidePlacement(rt, self, &clean, snap, true, PlacementPeerView{}, now); d.Ref != "a" || d.Reason != "clean-releaser" {
			t.Fatalf("%s clean releaser: %+v", formatName(gen), d)
		}
		held := genView(t, formatHeld(t, gen, heldByB, now.Add(time.Hour)))
		if d := DecidePlacement(rt, self, &held, snap, true, PlacementPeerView{}, now); d.Reason != "base-held-owner" {
			t.Fatalf("%s held: %+v", formatName(gen), d)
		}
	}
}

// A peer's generations release defers the duty, as an ordinary one does.
func TestHADutyPeerGenerationsRelease(t *testing.T) {
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	putLockFor(t, s.b, s.rt, formatMarker(t, true, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Lifetime: haFixOf(s.b).lifetime, Clean: true}))
	err := s.a.WithDuty(context.Background(), s.rt, func(ctx context.Context) error {
		done, err := s.a.begin(ctx, s.rt, false, nil)
		if done != nil {
			done()
		}
		return err
	})
	if !errors.Is(err, ErrDutyDeferred) || s.wokeHere() {
		t.Fatalf("peer generations release: err=%v woke=%v", err, s.wokeHere())
	}
}

// Adoption of a generations host on an eligible box (Option A: a group
// member with the switch on): the adopter's take keeps generations mode
// (carlos_generation, the next generation's name), its release writes the
// generations marker, and the adoption recognises
// that marker as its own (selfMarker). Over an unclean or clean marker, and
// over an expired generations lock whose owner is terminated (a crash
// right after its take, before any head read).
func TestHAAdoptGenerationsLock(t *testing.T) {
	for _, kind := range []string{"unclean", "clean", "expired"} {
		t.Run(kind, func(t *testing.T) {
			generationsBox(t, "on")
			s, req := haAdoptionFixture(t)
			ctx := context.Background()
			switch kind {
			case "unclean", "clean":
				putLockFor(t, s.b, s.rt, formatMarker(t, true, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Lifetime: req.Lifetime, At: time.Now().UTC(), Clean: kind == "clean", Settled: true}))
			case "expired":
				putLockFor(t, s.b, s.rt, formatHeld(t, true, heldByB, time.Now().Add(-time.Hour)))
				s.b.OwnerTerminated = func(context.Context, string) (bool, error) { return true, nil }
			}
			var err error
			req.Observed, err = lease.ReadLock(ctx, s.b.Cfg.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), s.b.Cfg.Region)
			if err != nil || !req.Observed.Generations() {
				t.Fatalf("observed %+v %v", req.Observed, err)
			}
			s.mu.Lock()
			start := len(s.lockLog)
			s.mu.Unlock()
			got, err := s.a.AdoptHost(ctx, s.rt, req)
			if err != nil || got != Adopted {
				t.Fatalf("adopt %v %v", got, err)
			}
			s.mu.Lock()
			writes := slices.Clone(s.lockLog[start:])
			s.mu.Unlock()
			if len(writes) != 2 {
				t.Fatalf("lock writes %d, want the take and the release", len(writes))
			}
			taken := genView(t, writes[0].body)
			if taken.Lock.Generation != 6 || taken.Lock.GenName != replicagen.Name(6) {
				t.Fatalf("adoption's take %+v", taken.Lock)
			}
			v, err := lease.ReadLock(ctx, s.b.Cfg.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), s.b.Cfg.Region)
			if err != nil || v.Lock.Release == nil || !v.Lock.Release.Gen || v.Lock.Release.Box != "a" || !v.Lock.Release.Settled || v.Lock.Generation != 6 || !strings.HasSuffix(v.Lock.Owner, ";gen=1") {
				t.Fatalf("marker %+v %v", v, err)
			}
			d, ok, err := s.b.Registry.HADuty(s.rt.Host, req.Lifetime)
			if err != nil || !ok || d.Basis != DutyAdopted {
				t.Fatalf("duty %+v %v %v", d, ok, err)
			}
		})
	}
}

// The drain's holder check names a generations holder, and on a
// generations marker this box's placement choice, as for the ordinary
// formats.
func TestConfirmMoveHolderReadsGenerationsLocks(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	clk := &fakeClock{t: time.Now()}
	s.a.now = clk.now
	if err := s.a.BeginMove(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	if err := s.a.SetMoveTaken(s.rt.Host, "b", 4); err != nil {
		t.Fatal(err)
	}
	snap := func() boxchoice.WakeSnapshot { return placementSnapshot(time.Now()) }
	putLockFor(t, s.b, s.rt, formatHeld(t, true, heldByB, time.Now().Add(time.Hour)))
	clk.advance(31 * time.Second)
	if d := s.a.ConfirmMoveHolder(t.Context(), s.rt, snap); d.Phase != edge.MoveTaken || d.Holder != "b" || d.Gen != 5 {
		t.Fatalf("generations holder: %+v", d)
	}
	putLockFor(t, s.b, s.rt, formatMarker(t, true, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true}))
	clk.advance(5 * time.Second)
	if d := s.a.ConfirmMoveHolder(t.Context(), s.rt, snap); d.Phase != edge.MoveTaken || d.Holder != "b" || d.Gen != 5 {
		t.Fatalf("on b's generations marker: %+v, want the placement choice b", d)
	}
}

// rewriteMarkerFormat rewrites the stored release marker as the same
// record in the given format, as the generations host's release would
// have written it, and returns the record.
func (s *haSvc) rewriteMarkerFormat(t *testing.T, gen bool) hafresh.Marker {
	t.Helper()
	v := s.lockView(t)
	if v.Lock.Release == nil {
		t.Fatalf("no release marker to rewrite: %+v", v)
	}
	m := *v.Lock.Release
	m.Gen = gen
	body, err := hafresh.MarkerBody(v.Lock.Generation, m)
	if err != nil {
		t.Fatal(err)
	}
	putLockFor(t, s.b, s.rt, body)
	if got := s.lockView(t); got.Generations() != gen || got.Lock.Owner != hafresh.MarkerOwner(*got.Lock.Release) {
		t.Fatalf("rewritten marker %+v", got)
	}
	return m
}

// The refusal observer (hasuspectholder.go) notes an expired holder's
// refused takeover in either format, never a marker in either format, and
// clears on a held lock in either format.
func TestSuspectHolderObservesEitherFormat(t *testing.T) {
	expiry := time.Now().Add(-time.Hour).Truncate(time.Second)
	refused := hafresh.Decision{Action: hafresh.ActRefuse, Reason: hafresh.ReasonOtherExpired}
	for _, gen := range []bool{false, true} {
		t.Run(formatName(gen), func(t *testing.T) {
			b := &ExecBackend{OwnerTerminated: func(context.Context, string) (bool, error) { return false, nil }}
			b.suspectHolders.now = func() time.Time { return expiry.Add(time.Minute) }
			observe := b.observeHARefusal(context.Background(), registry.Route{Host: "host"})
			observe(genView(t, formatMarker(t, gen, hafresh.Marker{V: 1, Box: "b", IID: "i-b", At: expiry})), refused)
			if len(b.suspectHolders.hosts) != 0 {
				t.Fatal("a release marker entered the tracker")
			}
			observe(genView(t, formatHeld(t, gen, heldByB, expiry)), refused)
			entry, ok := b.suspectHolders.hosts["host"]
			if !ok || entry.ownerIID != "i-b" || entry.generation != 5 || !entry.expiresAt.Equal(expiry) {
				t.Fatalf("expired holder not noted: %+v %v", entry, ok)
			}
			observe(genView(t, formatHeld(t, gen, heldByB, time.Now().Add(time.Hour))), hafresh.Decision{Action: hafresh.ActHeld, Reason: heldByB})
			if len(b.suspectHolders.hosts) != 0 {
				t.Fatal("a held lock did not clear the suspicion")
			}
		})
	}
}

// Lease-loss recovery (haleaseloss.go) over this box's own release marker,
// the same record in either format: not foreign, so recovery takes it, and
// the fresh take over the generations marker (on an eligible box, Option
// A) keeps generations mode.
func TestHALostLeaseRecoversOverEitherMarkerFormat(t *testing.T) {
	for _, gen := range []bool{false, true} {
		t.Run(formatName(gen), func(t *testing.T) {
			s, e, r := lostTestEntry(t)
			finishLostTestEntry(t, s, e, r)
			s.rewriteMarkerFormat(t, gen)
			if gen {
				generationsBox(t, "on") // Option A: an eligible box recovers it
			}
			taken := s.lockView(t).Lock.Generation + 1
			n := recoverLostTestHost(t, s)
			if n == e {
				t.Fatal("reused lost entry")
			}
			writes := lockWriteLogOf(s)
			last := writes[len(writes)-1]
			if !isHAHeld(last, s.b.self()) {
				t.Fatalf("recovery did not acquire: %v", writes)
			}
			want := ""
			if gen {
				want = replicagen.Name(taken)
			}
			if v := genView(t, last.body); v.Lock.Generation != taken || v.Lock.GenName != want {
				t.Fatalf("recovery's take %+v, want generation %d %q", v.Lock, taken, want)
			}
		})
	}
}

// The kept wake over the same clean release record in either format: the
// local copy is kept. Ordinary (switch off): the wake is GET and PUT on
// the lock and one GET of head.json (none there), and the entry's files
// publisher continues from the marker's FilesGen (keptBaseline).
// Generations: the take runs all the same (spec §4: the keep rule only
// skips the download), so the wake is the lock's GET and PUT, the take's
// head GET, one version listing of the root and its copies into g-N, the
// files fence (no manifest GET: the kept baseline is the marker's) and
// the switch; the publisher continues from the fence's write.
func TestKeptWakeReadsEitherMarkerFormat(t *testing.T) {
	for _, gen := range []bool{false, true} {
		t.Run(formatName(gen), func(t *testing.T) {
			s, e := haServiceEntry(t, "shop.example.com")
			writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "app file"})
			s.stopForTest(e)
			m := s.rewriteMarkerFormat(t, gen)
			if !m.Clean || m.FilesGen == "" {
				t.Fatalf("want a clean marker with a files generation: %+v", m)
			}
			if gen {
				// Option A: only an eligible box (a group member with the
				// switch on) takes a generations lock.
				generationsBox(t, "on")
			}
			before := len(s.fx.Requests())
			e, err := s.wakeForTest(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			lock := s.lockKey()
			reqs := s.wakePathRequests(s.fx.Requests()[before:])
			want := "GET " + lock + ",PUT " + lock + ",GET " + s.headKey()
			if restoreCalls(s.b) != 0 || !strings.HasPrefix(strings.Join(reqs, ","), want) {
				t.Fatalf("not kept: %v (%d restores)", reqs, restoreCalls(s.b))
			}
			s.a.mu.Lock()
			staged := ""
			if e.files != nil {
				staged = e.files.pub.Gen()
			}
			s.a.mu.Unlock()
			if !gen {
				if len(reqs) != 3 || staged != m.FilesGen {
					t.Fatalf("requests %v, staged files generation %q, want the marker's %q", reqs, staged, m.FilesGen)
				}
			} else {
				held := s.lockView(t).Lock
				g := s.loc() + "/" + held.GenName + "/"
				manifest := hostfiles.ManifestKey(s.b.filesPrefix(s.rt.Host))
				// The wake ends at the switch (PUT head.json). After it,
				// and racing the test, retirement lists the host's folders
				// once (startRetirement, after the replicator starts); the
				// replicator's own level listings are dropped by
				// wakePathRequests. Nothing else may follow.
				end := slices.Index(reqs, "PUT "+s.headKey())
				if end < 0 {
					t.Fatalf("the kept take made no switch: %v", reqs)
				}
				for _, r := range reqs[end+1:] {
					if r != "LIST "+s.loc()+"/" {
						t.Fatalf("after the switch the wake made %v", reqs[end+1:])
					}
				}
				if countReqs(reqs[end+1:], "LIST "+s.loc()+"/") > 1 {
					t.Fatalf("retirement listed more than once: %v", reqs[end+1:])
				}
				rest := reqs[3 : end+1]
				if len(rest) < 4 || rest[0] != "LISTV "+s.loc()+"/" || rest[len(rest)-2] != "PUT "+manifest || rest[len(rest)-1] != "PUT "+s.headKey() {
					t.Fatalf("the kept take made %v", reqs)
				}
				for _, r := range rest[1 : len(rest)-2] {
					if !strings.HasPrefix(r, "COPY "+g) {
						t.Fatalf("the kept take made %v", reqs)
					}
				}
				body, _ := s.fx.Object(manifest)
				sum := sha256.Sum256(body)
				seq, _, _ := strings.Cut(m.FilesGen, ":")
				if staged != seq+":"+hex.EncodeToString(sum[:]) || s.storedManifest(t).LockGeneration != held.Generation {
					t.Fatalf("staged files generation %q, want the fence's at seq %s; marker %q", staged, seq, m.FilesGen)
				}
				if h, _ := s.head(t); h.Generation != held.GenName || h.Predecessor != replicagen.Root || h.StartTXID != m.TXID {
					t.Fatalf("head %+v, want %s from the root at TXID %d", h, held.GenName, m.TXID)
				}
			}
			if readFile(t, s.b, s.rt, "a.txt") != "app file" {
				t.Fatal("the kept copy's files changed")
			}
			s.stopForTest(e)
			if v := s.lockView(t); v.Lock.Release == nil || v.Lock.Release.Gen != gen {
				t.Fatalf("the next release changed format: %+v", v.Lock.Release)
			}
		})
	}
}

// ---- Task 5: the take in the wake (spec §4, §7, §9) ----

// genPage is one page the backend sent.
type genPage struct{ level, subject, body string }

// recordPages makes b's pages land in the returned log.
func recordPages(b *ExecBackend) func() []genPage {
	var mu sync.Mutex
	var log []genPage
	b.Page = func(_ context.Context, level, subject, body string) error {
		mu.Lock()
		defer mu.Unlock()
		log = append(log, genPage{level, subject, body})
		return nil
	}
	return func() []genPage {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(log)
	}
}

func (s *haSvc) loc() string { return s.b.Cfg.hibernatePrefix(s.rt.Host) }

func (s *haSvc) headKey() string { return s.loc() + "/head.json" }

// head is the stored head.json, read without a request.
func (s *haSvc) head(t *testing.T) (lease.Head, []byte) {
	t.Helper()
	body, ok := s.fx.Object(s.headKey())
	if !ok {
		t.Fatal("no head.json")
	}
	var h lease.Head
	if err := json.Unmarshal(body, &h); err != nil {
		t.Fatal(err)
	}
	return h, body
}

// storedManifest is the files manifest, read without a request.
func (s *haSvc) storedManifest(t *testing.T) hostfiles.Manifest {
	t.Helper()
	body, ok := s.fx.Object(hostfiles.ManifestKey(s.b.filesPrefix(s.rt.Host)))
	if !ok {
		t.Fatal("no files manifest")
	}
	var m hostfiles.Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// insertRows writes n rows into the host's database.
func (s *haSvc) insertRows(t *testing.T, from, n int) {
	t.Helper()
	db, err := sql.Open("sqlite", s.b.pathsFor(s.rt).dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := from; i < from+n; i++ {
		if _, err := db.Exec("insert into t values (?)", i); err != nil {
			t.Fatal(err)
		}
	}
}

// loseLocalDB removes the host's local database, so the next wake cannot
// keep it and restores.
func (s *haSvc) loseLocalDB(t *testing.T) {
	t.Helper()
	db := s.b.pathsFor(s.rt).dbPath
	for _, p := range []string{db, db + "-wal", db + "-shm"} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func countReqs(reqs []string, prefix string) int {
	n := 0
	for _, r := range reqs {
		if strings.HasPrefix(r, prefix) {
			n++
		}
	}
	return n
}

// A switch-on wake takes a generation: the first wake creates head.json
// for an empty g-1 and fences an empty manifest; a restoring wake copies
// the predecessor into g-N, restores its rows from there, switches head
// to g-N and replicates only under it; the manifest carries N.
func TestHAWakeTakesAGeneration(t *testing.T) {
	generationsBox(t, "on")
	s, e := haServiceEntry(t, "shop.example.com")
	if h, _ := s.head(t); h.Generation != replicagen.Name(1) || h.StartTXID != 0 || h.Predecessor != "" {
		t.Fatalf("first wake's head %+v", h)
	}
	if m := s.storedManifest(t); m.LockGeneration != 1 {
		t.Fatalf("first wake's manifest %+v, want lock generation 1", m)
	}
	s.insertRows(t, 0, 5)
	s.stopForTest(e)
	s.loseLocalDB(t)

	before := len(s.fx.Requests())
	e, err := s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	held := s.lockView(t).Lock
	gen := replicagen.Name(held.Generation)
	if held.GenName != gen || held.Generation < 2 {
		t.Fatalf("the take's lock %+v", held)
	}
	h, _ := s.head(t)
	if h.Generation != gen || h.Predecessor != replicagen.Name(1) || len(h.History) == 0 || h.History[0].Generation != replicagen.Name(1) || h.StartTXID == 0 {
		t.Fatalf("head after the take %+v", h)
	}
	if restoreCalls(s.b) != 0 {
		t.Fatalf("the root restore ran %d times", restoreCalls(s.b))
	}
	if n := countRows(t, s.b.pathsFor(s.rt).dbPath); n != 5 {
		t.Fatalf("restored %d rows, want the predecessor's 5", n)
	}
	if m := s.storedManifest(t); m.LockGeneration != held.Generation {
		t.Fatalf("manifest lock generation %d, want %d", m.LockGeneration, held.Generation)
	}
	s.insertRows(t, 5, 3)
	s.stopForTest(e)
	reqs := s.fx.Requests()[before:]
	if countReqs(reqs, "COPY "+s.loc()+"/"+gen+"/") == 0 {
		t.Fatalf("no copy into %s: %v", gen, reqs)
	}
	for _, r := range reqs {
		key, ok := strings.CutPrefix(r, "PUT ")
		if !ok {
			key, ok = strings.CutPrefix(r, "COPY ")
		}
		if ok && strings.HasSuffix(key, ".ltx") && !strings.HasPrefix(key, s.loc()+"/"+gen+"/") {
			t.Fatalf("a replica write outside %s: %s", gen, r)
		}
	}
	got := filepath.Join(t.TempDir(), "restored.db")
	if ok, err := lease.Restore(context.Background(), got, s.fx.Bucket, s.loc(), ""); err != nil || !ok {
		t.Fatalf("restore: %v %v", ok, err)
	}
	if n := countRows(t, got); n != 8 {
		t.Fatalf("the generation holds %d rows, want 8", n)
	}
}

// The migration (spec §9): a host that served in the root layout with the
// switch off is taken in generations mode once the switch is on. Its
// first take starts g-N from the root, restores the root's rows, and
// head.json records the root as predecessor and history.
func TestHAWakeSwitchOnMigratesFromTheRoot(t *testing.T) {
	generationsBox(t, "")
	s, e := haServiceEntry(t, "shop.example.com")
	s.insertRows(t, 0, 4)
	s.stopForTest(e)
	if _, ok := s.fx.Object(s.headKey()); ok {
		t.Fatal("head.json with the switch off")
	}
	generationsBox(t, "fast")
	s.loseLocalDB(t)
	e, err := s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	held := s.lockView(t).Lock
	h, _ := s.head(t)
	if held.GenName == "" || h.Generation != held.GenName || h.Predecessor != replicagen.Root || len(h.History) != 1 || h.History[0].Generation != replicagen.Root {
		t.Fatalf("head %+v, lock %+v", h, held)
	}
	if n := countRows(t, s.b.pathsFor(s.rt).dbPath); n != 4 || restoreCalls(s.b) != 0 {
		t.Fatalf("restored %d rows (%d root restores), want the root's 4 through the take", n, restoreCalls(s.b))
	}
	s.stopForTest(e)
	if v := s.lockView(t); v.Lock.Release == nil || !v.Lock.Release.Gen || !v.Lock.Release.Clean {
		t.Fatalf("the release %+v, want a clean generations marker", v.Lock.Release)
	}
}

// Switch off, a lock that is not in generations mode and no head.json:
// the wake is today's, plus one GET of head.json (none on a first wake,
// whose acquire proved the prefix empty), kept or restored from the root.
func TestHAWakeSwitchOffNoHeadUnchanged(t *testing.T) {
	generationsBox(t, "")
	s, e := haServiceEntry(t, "shop.example.com")
	for _, r := range s.fx.Requests() {
		if strings.Contains(r, "head.json") || strings.HasPrefix(r, "COPY ") || strings.HasPrefix(r, "LISTV ") || strings.Contains(r, "/g-") {
			t.Fatalf("a first wake with the switch off made %s", r)
		}
	}
	s.stopForTest(e)
	before := len(s.fx.Requests())
	e, err := s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	lock := s.lockKey()
	if reqs := s.wakePathRequests(s.fx.Requests()[before:]); strings.Join(reqs, ",") != "GET "+lock+",PUT "+lock+",GET "+s.headKey() {
		t.Fatalf("a kept wake made %v", reqs)
	}
	s.stopForTest(e)
	s.loseLocalDB(t)
	before = len(s.fx.Requests())
	e, err = s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	reqs := s.wakePathRequests(s.fx.Requests()[before:])
	if restoreCalls(s.b) != 1 || countReqs(reqs, "GET "+s.headKey()) != 1 {
		t.Fatalf("a restoring wake: %d root restores, requests %v", restoreCalls(s.b), reqs)
	}
	for _, r := range reqs {
		if strings.HasPrefix(r, "COPY ") || strings.HasPrefix(r, "LISTV ") || strings.Contains(r, "/g-") || (strings.Contains(r, "head.json") && r != "GET "+s.headKey()) {
			t.Fatalf("a restoring wake with the switch off made %s", r)
		}
	}
	if v := s.lockView(t); v.Generations() {
		t.Fatalf("the lock turned generations: %+v", v.Lock)
	}
	if _, ok := s.fx.Object(s.headKey()); ok {
		t.Fatal("a head.json was written")
	}
	s.stopForTest(e)
}

// A host with head.json is only ever taken in generations mode: a lock
// that is not (switch off, an ordinary marker) refuses the wake, copies
// nothing, leaves head.json as it is, and pages once an hour.
func TestHAWakeNonGenerationsLockWithHeadRefuses(t *testing.T) {
	generationsBox(t, "")
	s, e := haServiceEntry(t, "shop.example.com")
	s.stopForTest(e)
	pages := recordPages(s.b)
	head, err := json.Marshal(lease.Head{V: lease.HeadVersion, Generation: replicagen.Name(7), History: []lease.HeadHistory{}})
	if err != nil {
		t.Fatal(err)
	}
	s.fx.PutObject(s.headKey(), head)
	before := len(s.fx.Requests())
	for i := 0; i < 2; i++ {
		_, err := s.wakeForTest(context.Background())
		var re *errLeaseRefused
		if !errors.As(err, &re) || !strings.Contains(re.reason, "lock_not_generations") {
			t.Fatalf("wake %d: %v, want a lock_not_generations refusal", i, err)
		}
	}
	reqs := s.fx.Requests()[before:]
	if countReqs(reqs, "COPY ") != 0 || countReqs(reqs, "LISTV ") != 0 || countReqs(reqs, "PUT "+s.headKey()) != 0 {
		t.Fatalf("a refused wake made %v", reqs)
	}
	if got, _ := s.fx.Object(s.headKey()); string(got) != string(head) {
		t.Fatalf("head.json changed: %s", got)
	}
	if p := pages(); len(p) != 1 || p[0].level != "warning" || !strings.Contains(p[0].body, s.rt.Host) || !strings.Contains(p[0].body, "lock_not_generations") {
		t.Fatalf("pages %+v, want one warning naming the host and the reason", p)
	}
	if v := s.lockView(t); v.Lock.Release == nil || !v.Lock.Release.Settled || v.Generations() {
		t.Fatalf("the refused wake's release %+v", v.Lock)
	}
}

// A take that cannot be proved correct refuses the wake: G (head.json's
// generation) holds LTX files but no L0. One page, no copy, head.json
// unchanged.
func TestHAWakeRefusalPages(t *testing.T) {
	generationsBox(t, "on")
	s, e := haServiceEntry(t, "shop.example.com")
	s.stopForTest(e)
	pages := recordPages(s.b)
	g := replicagen.Name(5)
	head, err := json.Marshal(lease.Head{V: lease.HeadVersion, Generation: g, StartTXID: 10, Predecessor: replicagen.Name(1), History: []lease.HeadHistory{}})
	if err != nil {
		t.Fatal(err)
	}
	s.fx.PutObject(s.headKey(), head)
	s.fx.PutObject(s.loc()+"/"+g+"/0001/0000000000000001-000000000000000a.ltx", []byte("not an L0"))
	before := len(s.fx.Requests())
	for i := 0; i < 2; i++ {
		_, err := s.wakeForTest(context.Background())
		var re *errLeaseRefused
		if !errors.As(err, &re) || !strings.Contains(re.reason, lease.RefuseNoL0) {
			t.Fatalf("wake %d: %v, want a no_l0 refusal", i, err)
		}
	}
	reqs := s.fx.Requests()[before:]
	if countReqs(reqs, "COPY ") != 0 || countReqs(reqs, "PUT "+s.headKey()) != 0 {
		t.Fatalf("a refused take made %v", reqs)
	}
	if got, _ := s.fx.Object(s.headKey()); string(got) != string(head) {
		t.Fatalf("head.json changed: %s", got)
	}
	if p := pages(); len(p) != 1 || p[0].level != "warning" || !strings.Contains(p[0].body, s.rt.Host) || !strings.Contains(p[0].body, lease.RefuseNoL0) {
		t.Fatalf("pages %+v, want one warning naming the host and the reason", p)
	}
	if v := s.lockView(t); v.Lock.Release == nil || !v.Lock.Release.Settled || !v.Generations() {
		t.Fatalf("the refused wake's release %+v", v.Lock)
	}
}

// A 412 on the switch (head moved) or on the files fence fails the take:
// the wake gives the lease back through a settled marker and retries once
// from the acquire. A second 412 fails the wake.
func TestHAWakeHeadMovedRetriesOnce(t *testing.T) {
	for _, c := range []struct {
		name  string
		fails int
		fence bool
	}{
		{"head moved once", 1, false},
		{"head moved twice", 2, false},
		{"fence conflict once", 1, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			generationsBox(t, "on")
			s, e := haServiceEntry(t, "shop.example.com")
			s.insertRows(t, 0, 2)
			s.stopForTest(e)
			cleanTXID := s.lockView(t).Lock.Release.TXID
			key := s.headKey()
			if c.fence {
				key = hostfiles.ManifestKey(s.b.filesPrefix(s.rt.Host))
			}
			for i := 0; i < c.fails; i++ {
				s.fx.FailNextMatching("PUT", 412, func(k string, _ []byte) bool { return k == key })
			}
			start := len(s.lockWriteLog())
			e, err := s.wakeForTest(context.Background())
			writes := s.lockWriteLog()[start:]
			takes := 0
			for _, w := range writes {
				if isHAHeld(w, s.b.self()) {
					takes++
				}
			}
			if takes != 2 {
				t.Fatalf("%d takes, want 2: %d writes", takes, len(writes))
			}
			if c.fails == 2 {
				if !errors.Is(err, lease.ErrHeadMoved) {
					t.Fatalf("wake: %v, want ErrHeadMoved", err)
				}
				// Two takes failed in a row: the clean marker's bound is carried
				// through both releases.
				if v := s.lockView(t); v.Lock.Release == nil || !v.Lock.Release.Settled || v.Lock.Release.MinTXID != cleanTXID || cleanTXID == 0 {
					t.Fatalf("the failed wake's release %+v, want min_txid %d", v.Lock, cleanTXID)
				}
				return
			}
			if err != nil {
				t.Fatalf("wake: %v", err)
			}
			if !isMarker(writes[1]) || genView(t, writes[1].body).Lock.Release.Settled != true {
				t.Fatalf("the failed take's release is not a settled marker")
			}
			held := s.lockView(t).Lock
			if h, _ := s.head(t); h.Generation != held.GenName || held.GenName == "" {
				t.Fatalf("head %+v, lock %+v", h, held)
			}
			if n := countRows(t, s.b.pathsFor(s.rt).dbPath); n != 2 {
				t.Fatalf("%d rows after the retried take, want 2", n)
			}
			s.stopForTest(e)
		})
	}
}

// The switch and the box's kind, together: a group member takes
// generations on "on" and "fast", a fixed box on "single" alone, and
// "fast" and "single" bring the fast rows. Anything else is off.
func TestGenerationsSwitchParse(t *testing.T) {
	type modes struct{ member, fixed generationsMode }
	for v, want := range map[string]modes{
		"": {}, "0": {}, "off": {}, "ON": {}, " on": {}, "1": {}, "Single": {}, " single": {},
		"on":     {member: generationsMode{Eligible: true}},
		"fast":   {member: generationsMode{Eligible: true, Fast: true}},
		"single": {fixed: generationsMode{Eligible: true, Fast: true, Single: true}},
	} {
		for ref, want := range map[string]generationsMode{"group": want.member, "": want.fixed} {
			env := map[string]string{"CARLOS_HA_GENERATIONS": v, "CARLOS_BOX_REFERENCE": ref, "CARLOS_HIBERNATE_PREFIX": "instances"}
			if got := generationsModeOf(func(k string) string { return env[k] }); got != want {
				t.Errorf("switch %q, reference %q: %+v, want %+v", v, ref, got, want)
			}
		}
	}
	// A fixed box's permission covers instances/ alone (region-host's
	// single_box_generations): under any other prefix an instance would
	// start and then never wake again, so single is off there.
	for prefix, want := range map[string]bool{"instances": true, " /instances/ ": true, "": false, "fleet": false, "fleet/instances": false} {
		env := map[string]string{"CARLOS_HA_GENERATIONS": "single", "CARLOS_HIBERNATE_PREFIX": prefix}
		if got := generationsModeOf(func(k string) string { return env[k] }); got.Eligible != want || got.Single != want || got.Fast != want {
			t.Errorf("single under prefix %q: %+v, want %v", prefix, got, want)
		}
	}
}

// The wake hands the acquire table its eligibility (Option A) and the
// switch's `fast` (slice 4), and the take its options: a group member with
// the switch on or fast is eligible and its takes are on; a fixed box on
// single is eligible, and only its first wakes start in generations; any
// other box is neither, whatever the switch says.
func TestHAWakeProofsCarryTheFastSwitch(t *testing.T) {
	for _, c := range []struct {
		member         bool
		env            string
		eligible, fast bool
		on, first      bool
	}{
		{true, "", false, false, false, false}, {true, "on", true, false, true, false}, {true, "fast", true, true, true, false}, {true, "single", false, false, false, false},
		{false, "", false, false, false, false}, {false, "on", false, false, false, false}, {false, "fast", false, false, false, false}, {false, "single", true, true, false, true},
	} {
		t.Run(fmt.Sprintf("member=%v/switch=%s", c.member, c.env), func(t *testing.T) {
			if c.member {
				generationsBox(t, c.env)
			} else {
				fixedBox(t, c.env)
			}
			s := haService(t, "shop.example.com")
			old := acquireHALease
			t.Cleanup(func() { acquireHALease = old })
			calls := 0
			acquireHALease = func(ctx context.Context, bucket, prefix, region string, base hafresh.Marker, p hafresh.Proofs, opts lease.AcquireOptions) (*lease.Held, error) {
				calls++
				if want := (lease.AcquireOptions{GenerationsOn: c.on, GenerationsFirstWake: c.first}); p.GenerationsEligible != c.eligible || p.GenerationsFast != c.fast || opts != want {
					t.Errorf("acquire with GenerationsEligible %v, GenerationsFast %v, %+v; want %v, %v, %+v", p.GenerationsEligible, p.GenerationsFast, opts, c.eligible, c.fast, want)
				}
				return old(ctx, bucket, prefix, region, base, p, opts)
			}
			e, err := s.wakeForTest(context.Background())
			if err != nil {
				t.Fatalf("wake: %v", err)
			}
			if calls == 0 {
				t.Fatal("the wake did not go through the HA acquire")
			}
			s.stopForTest(e)
		})
	}
}

// generationsBox makes this test's box a member of a region's group
// (host.env's CARLOS_BOX_REFERENCE=group) with the storage-generations
// switch set to value: eligible for generations locks (Option A) when the
// value is on or fast.
func generationsBox(t *testing.T, value string) {
	t.Helper()
	t.Setenv("CARLOS_BOX_REFERENCE", "group")
	t.Setenv("CARLOS_HA_GENERATIONS", value)
}

// fixedBox makes this test's box a fixed box (no group reference) with the
// switch set to value: eligible for generations locks on single alone.
func fixedBox(t *testing.T, value string) {
	t.Helper()
	t.Setenv("CARLOS_BOX_REFERENCE", "")
	t.Setenv("CARLOS_HA_GENERATIONS", value)
	t.Setenv("CARLOS_HIBERNATE_PREFIX", "instances")
}

// A truncated replica (Task 5 fix round 1): the clean marker records a
// TXID above the newest L0 the replica holds. Every wake refuses it
// (clean_marker_above_l0), the second as the first, also after the agent
// restarts (the bound read from the stored marker alone), and after a
// wake that failed before planning: the release of a take that never
// switched carries the bound forward as min_txid.
func TestHAWakeTruncatedReplicaRefusesEveryWake(t *testing.T) {
	setup := func(t *testing.T) (*haSvc, uint64) {
		t.Helper()
		generationsBox(t, "on")
		s, e := haServiceEntry(t, "shop.example.com")
		s.insertRows(t, 0, 3)
		s.stopForTest(e)
		v := s.lockView(t)
		if v.Lock.Release == nil || !v.Lock.Release.Clean || !v.Lock.Release.Gen {
			t.Fatalf("release %+v", v.Lock.Release)
		}
		m := *v.Lock.Release
		m.TXID += 50 // the replica's newest L0 is 50 short of the marker
		body, err := hafresh.MarkerBody(v.Lock.Generation, m)
		if err != nil {
			t.Fatal(err)
		}
		putLockFor(t, s.b, s.rt, body)
		return s, m.TXID
	}
	refused := func(t *testing.T, s *haSvc, want uint64, i int) {
		t.Helper()
		_, err := s.wakeForTest(context.Background())
		var re *errLeaseRefused
		if !errors.As(err, &re) || !strings.Contains(re.reason, lease.RefuseCleanMarkerAboveL0) {
			t.Fatalf("wake %d: %v, want clean_marker_above_l0", i, err)
		}
		if r := s.lockView(t).Lock.Release; r == nil || r.Clean || !r.Settled || r.MinTXID != want {
			t.Fatalf("wake %d's release %+v, want min_txid %d", i, r, want)
		}
	}
	t.Run("refused, again, and after a restart", func(t *testing.T) {
		s, want := setup(t)
		h, _ := s.head(t)
		refused(t, s, want, 1)
		refused(t, s, want, 2)
		refused(t, s.restart(t), want, 3)
		if got, _ := s.head(t); got.Generation != h.Generation {
			t.Fatalf("head moved to %s", got.Generation)
		}
	})
	t.Run("a failure before planning keeps the bound", func(t *testing.T) {
		s, want := setup(t)
		key := s.headKey()
		s.fx.FailNextMatching("GET", 403, func(k string, _ []byte) bool { return k == key })
		_, err := s.wakeForTest(context.Background())
		var re *errLeaseRefused
		if err == nil || errors.As(err, &re) {
			t.Fatalf("wake with head.json unreadable: %v, want a failure", err)
		}
		if r := s.lockView(t).Lock.Release; r == nil || !r.Settled || r.MinTXID != want {
			t.Fatalf("the failed wake's release %+v, want min_txid %d", r, want)
		}
		refused(t, s, want, 2)
	})
}

// Retirement (spec §8) runs once per take, in the background, after the
// replicator has started: it never holds the wake, and its one ListDirs
// comes after the switch. Here the take's switch drops @root from
// history (ended eight days ago), so the root layout's LTX file goes; an
// abandoned g-0 written just now, lock.json and head.json stay.
func TestHAWakeRetiresAfterTheReplicatorStarts(t *testing.T) {
	generationsBox(t, "on")
	s, e := haServiceEntry(t, "shop.example.com")
	s.b.retiring.Wait()
	s.insertRows(t, 0, 3)
	s.stopForTest(e)
	s.loseLocalDB(t)
	h, _ := s.head(t)
	h.History = []lease.HeadHistory{{Generation: replicagen.Root, EndedAt: time.Now().Add(-8 * 24 * time.Hour)}}
	body, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	s.fx.PutObject(s.headKey(), body)
	rootLTX := s.loc() + "/0000/0000000000000001-0000000000000001.ltx"
	stray := s.loc() + "/" + replicagen.Name(0) + "/0000/0000000000000001-0000000000000001.ltx"
	s.fx.PutObject(rootLTX, []byte("root"))
	s.fx.PutObject(stray, []byte("abandoned"))

	before := len(s.fx.Requests())
	e, err = s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.b.retiring.Wait()
	reqs := s.fx.Requests()[before:]
	switchAt := slices.Index(reqs, "PUT "+s.headKey())
	var dirs []int
	for i, r := range reqs {
		if r == "LIST "+s.loc()+"/" {
			dirs = append(dirs, i)
		}
	}
	if switchAt < 0 || len(dirs) != 1 || dirs[0] < switchAt {
		t.Fatalf("switch at %d, ListDirs at %v; want one ListDirs after the switch: %v", switchAt, dirs, reqs)
	}
	if _, ok := s.fx.Object(rootLTX); ok {
		t.Fatal("the root LTX file survived @root leaving history")
	}
	for _, k := range []string{stray, s.loc() + "/lock.json", s.headKey()} {
		if _, ok := s.fx.Object(k); !ok {
			t.Fatalf("%s was retired", k)
		}
	}
	if n := countRows(t, s.b.pathsFor(s.rt).dbPath); n != 3 {
		t.Fatalf("%d rows, want 3", n)
	}
	s.stopForTest(e)
}

// listDirsFails fails ListDirs of one prefix, as a refused listing would.
type listDirsFails struct {
	release.Store
	prefix string
}

// forwardPutAt is a test wrapper's PutAt: the store's time of the write
// from the store it wraps (release.StoreTimer). A wrapper that hides it
// leaves the switch without a store time, and retirement is skipped
// (reason=no_store_time).
func forwardPutAt(ctx context.Context, st release.Store, key string, body []byte, ifMatch string) (string, time.Time, error) {
	if tm, ok := st.(release.StoreTimer); ok {
		return tm.PutAt(ctx, key, body, ifMatch)
	}
	etag, err := st.Put(ctx, key, body, ifMatch)
	return etag, time.Time{}, err
}

func (l listDirsFails) PutAt(ctx context.Context, key string, body []byte, ifMatch string) (string, time.Time, error) {
	return forwardPutAt(ctx, l.Store, key, body, ifMatch)
}

func (l *listDirsBlocks) PutAt(ctx context.Context, key string, body []byte, ifMatch string) (string, time.Time, error) {
	return forwardPutAt(ctx, l.Store, key, body, ifMatch)
}

func (l listDirsFails) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	if prefix == l.prefix {
		return nil, errors.New("injected listing failure")
	}
	return l.Store.ListDirs(ctx, prefix)
}

// A retirement that fails is logged as ha_generation_retire_failed and
// never fails the wake: the host serves, and the next take tries again.
func TestHAWakeRetirementFailureNeverFailsTheWake(t *testing.T) {
	generationsBox(t, "on")
	lines := captureLogLines(t)
	s := haService(t, "shop.example.com")
	s.b.FilesStore = listDirsFails{Store: s.b.FilesStore, prefix: s.loc() + "/"}
	e, err := s.wakeForTest(context.Background())
	if err != nil {
		t.Fatalf("wake: %v", err)
	}
	s.b.retiring.Wait()
	if n := lines.matching("ha_generation_retire_failed host=shop.example.com", "injected listing failure"); n != 1 {
		t.Fatalf("%d ha_generation_retire_failed lines, want 1", n)
	}
	if e == nil || e.state != actAwake {
		t.Fatalf("entry %+v, want awake", e)
	}
	s.stopForTest(e)
}

// listDirsBlocks holds ListDirs of one prefix until unblock closes,
// closing entered when the first such call arrives.
type listDirsBlocks struct {
	release.Store
	prefix           string
	entered, unblock chan struct{}
	once             sync.Once
}

func (l *listDirsBlocks) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	if prefix == l.prefix {
		l.once.Do(func() { close(l.entered) })
		select {
		case <-l.unblock:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return l.Store.ListDirs(ctx, prefix)
}

// The wake never waits for retirement: retirement's listing is held, and
// the wake still completes and serves while it is held; retirement
// finishes once the listing is let go.
func TestHAWakeDoesNotWaitForRetirement(t *testing.T) {
	generationsBox(t, "on")
	s := haService(t, "shop.example.com")
	blk := &listDirsBlocks{Store: s.b.FilesStore, prefix: s.loc() + "/", entered: make(chan struct{}), unblock: make(chan struct{})}
	s.b.FilesStore = blk
	var unblockOnce sync.Once
	unblock := func() { unblockOnce.Do(func() { close(blk.unblock) }) }
	t.Cleanup(unblock) // before abandon joins the retirement

	type result struct {
		e   *actEntry
		err error
	}
	woke := make(chan result, 1)
	goTracked(func() {
		e, err := s.wakeForTest(context.Background())
		woke <- result{e, err}
	})
	select {
	case <-blk.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("retirement never reached its listing")
	}
	var r result
	select {
	case r = <-woke:
	case <-time.After(30 * time.Second):
		t.Fatal("the wake waited on the held retirement")
	}
	if r.err != nil || r.e == nil || r.e.state != actAwake {
		t.Fatalf("wake: %+v %v, want awake while retirement is held", r.e, r.err)
	}
	retired := make(chan struct{})
	goTracked(func() { s.b.retiring.Wait(); close(retired) })
	select {
	case <-retired:
		t.Fatal("retirement finished while its listing was held")
	case <-time.After(50 * time.Millisecond):
	}
	unblock()
	select {
	case <-retired:
	case <-time.After(30 * time.Second):
		t.Fatal("retirement did not finish once let go")
	}
	s.stopForTest(r.e)
}

// Retirement starts only after replication has started: a wake whose
// replicator fails to open (litestream cannot clear a temporary file in
// its state directory) makes no retirement request at all, neither the
// head.json listing nor the ListDirs, and starts no background pass.
func TestHAWakeReplicationFailureStartsNoRetirement(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a read-only directory")
	}
	generationsBox(t, "on")
	s, e := haServiceEntry(t, "shop.example.com")
	s.b.retiring.Wait()
	s.stopForTest(e)

	db := s.b.pathsFor(s.rt).dbPath
	locked := filepath.Join(filepath.Dir(db), ".activator-"+filepath.Base(db)+"-litestream", "locked")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "stuck.tmp"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })

	before := len(s.fx.Requests())
	e, err := s.wakeForTest(context.Background())
	if err == nil {
		s.stopForTest(e)
		t.Fatal("the wake served with a replicator that cannot open")
	}
	if !strings.Contains(err.Error(), "cannot remove tmp files") {
		t.Fatalf("wake: %v, want the replicator's open to fail", err)
	}
	s.b.retiring.Wait()
	for _, r := range s.fx.Requests()[before:] {
		if r == "LISTV "+s.headKey() || r == "LIST "+s.loc()+"/" {
			t.Errorf("a retirement request after a failed replicator start: %s", r)
		}
	}
}

// noStoreTime is a files store that reports no store time (no PutAt).
type noStoreTime struct{ release.Store }

// Task 11c: a switch whose store gives no time (no Date header) still
// serves, and its retirement is skipped, logged as
// ha_generation_retire_failed reason=no_store_time: it never judges ages
// by the box's clock instead.
func TestHAWakeRetirementWithoutStoreTime(t *testing.T) {
	generationsBox(t, "on")
	lines := captureLogLines(t)
	s := haService(t, "shop.example.com")
	s.b.FilesStore = noStoreTime{s.b.FilesStore}
	e, err := s.wakeForTest(context.Background())
	if err != nil {
		t.Fatalf("wake: %v", err)
	}
	s.b.retiring.Wait()
	if n := lines.matching("ha_generation_retire_failed host=shop.example.com reason=no_store_time"); n != 1 {
		t.Fatalf("%d ha_generation_retire_failed reason=no_store_time lines, want 1", n)
	}
	if e == nil || e.state != actAwake {
		t.Fatalf("entry %+v, want awake", e)
	}
	s.stopForTest(e)
}

// keptBaseline returns the kept manifest when its revision is the
// marker's, with no request, and otherwise reads the manifest (one GET)
// and returns it only when that is the marker's (#2179), without opening
// a publisher (the publication guard's raw-secret
// rule): what a publisher's Gen and Baseline would have answered.
func TestKeptBaselineComparesAndRereadsWithoutAPublisher(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "app file"})
	s.stopForTest(e)
	m := s.rewriteMarkerFormat(t, true)
	ctx := context.Background()
	manifest := hostfiles.ManifestKey(s.b.filesPrefix(s.rt.Host))
	body, ok := s.fx.Object(manifest)
	if !ok {
		t.Fatal("no files manifest")
	}
	before := len(s.fx.Requests())
	base, ok, err := s.b.keptBaseline(ctx, s.rt, m.FilesGen)
	if err != nil || !ok || !base.Found || string(base.Body) != string(body) || len(s.fx.Requests()) != before {
		t.Fatalf("matching revision: %+v, %v, requests %v", base, err, s.fx.Requests()[before:])
	}
	logs := captureLog(t)
	base, ok, err = s.b.keptBaseline(ctx, s.rt, "9:not-the-marker")
	reqs := s.fx.Requests()[before:]
	if err != nil || ok || base.Found || len(reqs) != 1 || reqs[0] != "GET "+manifest {
		t.Fatalf("other revision: %+v, ok %v, %v, requests %v", base, ok, err, reqs)
	}
	if err := os.Remove(filesBaselinePath(s.b.pathsFor(s.rt))); err != nil {
		t.Fatal(err)
	}
	base, ok, err = s.b.keptBaseline(ctx, s.rt, m.FilesGen)
	if err != nil || !ok || string(base.Body) != string(body) || base.ETag == "" {
		t.Fatalf("no kept copy, the marker's revision in the bucket: %+v, ok %v, %v", base, ok, err)
	}
	if !strings.Contains(logs.String(), "the kept manifest is not the marker's") {
		t.Fatalf("log %q", logs.String())
	}
}

// ---- Option A (8a3d302 for Paul, 2026-11-19): only a group member with
// the switch on or fast takes a generations lock ----

// requireIneligibleRefusal: the wake was refused as a generations lock on
// a box that takes none, the lock is byte for byte as it was, and no
// head.json appeared.
func requireIneligibleRefusal(t *testing.T, s *haSvc, err error, lock []byte) {
	t.Helper()
	var re *errLeaseRefused
	if !errors.As(err, &re) || !strings.Contains(re.reason, hafresh.ReasonGenerationsIneligible) {
		t.Fatalf("wake: %v, want the ineligible refusal", err)
	}
	if got := s.fx.LockBody(s.loc()); !bytes.Equal(got, lock) {
		t.Fatalf("the lock changed: %s", got)
	}
	if _, ok := s.fx.Object(s.headKey()); ok {
		t.Fatal("a head.json was written")
	}
}

// A generations release marker is refused by a fixed box with the switch
// on or fast and by a group member with the switch off or single, and
// taken by a group member with the switch on and a fixed box on single.
func TestOptionAOnlyEligibleBoxesTakeGenerationsLocks(t *testing.T) {
	for _, c := range []struct {
		name  string
		box   func(*testing.T, string)
		value string
		takes bool
	}{
		{"fixed box, switch on", fixedBox, "on", false},
		{"fixed box, switch fast", fixedBox, "fast", false},
		{"member, switch off", generationsBox, "", false},
		{"member, switch 0", generationsBox, "0", false},
		{"member, switch on", generationsBox, "on", true},
		{"fixed box, switch single", fixedBox, "single", true},
		{"member, switch single", generationsBox, "single", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, e := haServiceEntry(t, "shop.example.com")
			s.stopForTest(e)
			s.rewriteMarkerFormat(t, true)
			lock := s.fx.LockBody(s.loc())
			c.box(t, c.value)
			e, err := s.wakeForTest(context.Background())
			if !c.takes {
				requireIneligibleRefusal(t, s, err, lock)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if v := s.lockView(t); v.Lock.GenName == "" || v.Lock.GenName != replicagen.Name(v.Lock.Generation) {
				t.Fatalf("the member's take %+v, want a generations lock", v.Lock)
			}
			s.stopForTest(e)
		})
	}
}

// A fixed box with the switch on still serves ordinary HA hosts as
// before: its wakes write ordinary locks and no head.json.
func TestOptionAFixedBoxTakesOrdinaryLocks(t *testing.T) {
	fixedBox(t, "on")
	s, e := haServiceEntry(t, "shop.example.com")
	if v := s.lockView(t); v.Generations() {
		t.Fatalf("a fixed box's first wake wrote %+v", v.Lock)
	}
	s.stopForTest(e)
	e, err := s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v := s.lockView(t); v.Generations() || v.Lock.Generation < 2 {
		t.Fatalf("a fixed box's second wake wrote %+v", v.Lock)
	}
	if _, ok := s.fx.Object(s.headKey()); ok {
		t.Fatal("a fixed box wrote head.json")
	}
	s.stopForTest(e)
}

// Adoption on a fixed box, the switch on, refuses a generations lock and
// writes nothing.
func TestOptionAFixedBoxAdoptionRefusesGenerationsLock(t *testing.T) {
	fixedBox(t, "on")
	s, req := haAdoptionFixture(t)
	ctx := context.Background()
	putLockFor(t, s.b, s.rt, formatMarker(t, true, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Lifetime: req.Lifetime, At: time.Now().UTC(), Clean: true, Settled: true}))
	var err error
	req.Observed, err = lease.ReadLock(ctx, s.b.Cfg.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), s.b.Cfg.Region)
	if err != nil || !req.Observed.Generations() {
		t.Fatalf("observed %+v %v", req.Observed, err)
	}
	s.mu.Lock()
	start := len(s.lockLog)
	s.mu.Unlock()
	got, err := s.a.AdoptHost(ctx, s.rt, req)
	if err == nil || got == Adopted || !strings.Contains(err.Error(), hafresh.ReasonGenerationsIneligible) {
		t.Fatalf("adopt %v %v, want the ineligible refusal", got, err)
	}
	s.mu.Lock()
	writes := len(s.lockLog) - start
	s.mu.Unlock()
	if writes != 0 {
		t.Fatalf("a refused adoption wrote the lock %d times", writes)
	}
}

// #1767: a host whose lock is a generations lock is never placed on a box
// that publishes refuses-generations-lock-1. The drill's cold wakes went to
// the roomiest pool box, a fixed box, which refuses them.
func TestPlacementGenerationsLockNeverOnARefusingBox(t *testing.T) {
	now := time.Now()
	rt := registry.Route{Host: "shop.example.com"}
	self := hafresh.Self{Ref: "a"}
	snap := func() boxchoice.WakeSnapshot {
		s := placementSnapshot(now) // a (20 free) and b (80 free): fixed boxes
		s.Serving[0].RefusesGenerationsLock = true
		s.Serving[1].RefusesGenerationsLock = true
		s.Serving = append(s.Serving, boxchoice.Candidate{BoxID: "c", Region: "ie", Generation: now.Format(time.RFC3339), MemFreeMiB: 10, MemTotalMiB: 100, DiskFreeMiB: 50, DiskTotalMiB: 100})
		return s
	}
	for _, gen := range []bool{false, true} {
		releasedByB := genView(t, formatMarker(t, gen, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true}))
		want := "b"
		if gen {
			want = "c"
		}
		if d := DecidePlacement(rt, self, &releasedByB, snap(), true, PlacementPeerView{}, now); d.Ref != want {
			t.Fatalf("%s, released by b: %+v, want %s", formatName(gen), d, want)
		}
		unclean := genView(t, formatMarker(t, gen, hafresh.Marker{V: 1, Box: "gone", IID: "i-gone"}))
		if d := DecidePlacement(rt, self, &unclean, snap(), true, PlacementPeerView{}, now); d.Ref != want {
			t.Fatalf("%s, releaser gone: %+v, want %s (roomiest that takes it)", formatName(gen), d, want)
		}
	}
	// Boxes that publish nothing either way (an older release, mid-roll)
	// are not excluded: placement is today's.
	released := genView(t, formatMarker(t, true, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true}))
	if d := DecidePlacement(rt, self, &released, placementSnapshot(now), true, PlacementPeerView{}, now); d.Ref != "b" || d.Reason != "clean-releaser" {
		t.Fatalf("older boxes: %+v, want today's choice b", d)
	}
	// An expired generations owner that refuses generations locks
	// (restarted with the switch off) gets no recovery: the member does.
	expiredB := genView(t, formatHeld(t, true, heldByB, now.Add(-time.Minute)))
	if d := DecidePlacement(rt, self, &expiredB, snap(), false, PlacementPeerView{}, now); d.Ref != "c" || d.Kind != Recovery || d.Reason != "expired-owner-receiver" {
		t.Fatalf("expired owner b refuses generations locks: %+v, want c", d)
	}
	// An expired owner on an older release is still recovered by itself.
	if d := DecidePlacement(rt, self, &expiredB, placementSnapshot(now), false, PlacementPeerView{}, now); d.Kind != Recovery || d.Ref != "b" {
		t.Fatalf("expired owner b on an older release: %+v, want recovery by b", d)
	}
}

// A box that takes no generations lock never places a generations host on
// itself: a fixed box's own clean release sends the wake to a member, on
// this release or an older one.
func TestFixedBoxPlacesGenerationsHostOnAMember(t *testing.T) {
	fixedBox(t, "on")
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	putLockFor(t, s.b, s.rt, formatMarker(t, true, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: haFixOf(s.b).lifetime, Clean: true}))
	snap := placementSnapshot(time.Now())
	snap.Serving[0].RefusesGenerationsLock = true // a, this fixed box
	d := s.a.ForwardTarget(context.Background(), s.rt, func() boxchoice.WakeSnapshot { return snap })
	if d.Ref != "b" || d.Kind != edge.Placement {
		t.Fatalf("fixed box, its own generations release: %+v, want placed on b", d)
	}
}

// A take whose wake meets a generations lock on a box that takes none is
// refused (before any write), so the draining box asks the next one: a
// draining member on an older release has no capability filter (#1767).
func TestTakeRefusesGenerationsLockOnAFixedBox(t *testing.T) {
	fixedBox(t, "on")
	s := haService(t, "shop.example.com")
	s.rt.HA = true
	life := haFixOf(s.b).lifetime
	putLockFor(t, s.b, s.rt, formatMarker(t, true, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Lifetime: life, Clean: true}))
	ans := s.a.TakeHost(context.Background(), s.rt, life, 5)
	if ans.Refused != edge.TakeRefusedGenerations {
		t.Fatalf("take on a fixed box: %+v, want refused %q", ans, edge.TakeRefusedGenerations)
	}
}
