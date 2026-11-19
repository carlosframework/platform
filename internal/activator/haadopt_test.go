package activator

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/carlosframework/platform/internal/release"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

func haAdoptionFixture(t *testing.T) (*haSvc, Adoption) {
	t.Helper()
	s := haService(t, "shop.example.com")
	s.a.DutyStore = s.b.Registry
	publishManifest(t, s.b, s.rt, nil, "CARLOS_ADMIN_TOKEN=t1\nCARLOS_INSTANCE_KEY=k1\n")
	publishAdoptWake(t, s, hostfiles.WakeState{V: 1, Host: s.rt.Host, NextDue: time.Now().Add(48 * time.Hour).Unix(), Timers: []hostfiles.WakeTimer{{Name: "reminder", Kind: "once", Spec: "at 9999999999", Path: "/remind", NextAt: 9999999999, DueAt: 9999999999, Registration: "original"}}})
	putLockFor(t, s.b, s.rt, haAdoptMarker(t, "b", "i-b", haFixOf(s.b).lifetime, 5, false))
	v, err := lease.ReadLock(context.Background(), s.b.Cfg.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), s.b.Cfg.Region)
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.b.Registry.LoadDuty(context.Background(), s.rt.Host, haFixOf(s.b).lifetime)
	if err != nil {
		t.Fatal(err)
	}
	return s, Adoption{Departure: "departure-b", Ref: "b", IID: "i-b", Lifetime: haFixOf(s.b).lifetime, Observed: v, Revision: d.Revision}
}
func publishAdoptWake(t *testing.T, s *haSvc, ws hostfiles.WakeState) {
	t.Helper()
	ctx := context.Background()
	p, err := hostfiles.Open(ctx, s.b.FilesStore, s.b.filesPrefix(s.rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	if err = hostfiles.StageWake(ctx, p, ws); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
func TestHAAdoptAuthority(t *testing.T) {
	for _, kind := range []string{"unclean", "clean", "held", "expiry equality", "expired", "marker failure", "marker 412", "unsettled", "unsettled, a term past"} {
		t.Run(kind, func(t *testing.T) {
			s, req := haAdoptionFixture(t)
			ctx := context.Background()
			switch kind {
			case "clean":
				putLockFor(t, s.b, s.rt, haAdoptMarker(t, "b", "i-b", req.Lifetime, 5, true))
			case "held", "expiry equality", "expired":
				expiry := time.Now().Add(time.Hour)
				if kind == "expired" {
					expiry = time.Now().Add(-time.Hour)
				}
				if kind == "expiry equality" {
					s.a.now = func() time.Time { return expiry }
				}
				body, _ := json.Marshal(hafresh.Lock{Generation: 5, Owner: heldByB, ExpiresAt: expiry})
				putLockFor(t, s.b, s.rt, body)
				s.b.OwnerTerminated = func(context.Context, string) (bool, error) { return true, nil }
			case "unsettled", "unsettled, a term past":
				// The departed box's finalization failed: a write of its
				// may still land, so adoption waits a lease term from At.
				at := time.Now().UTC()
				if kind != "unsettled" {
					at = at.Add(-lease.LeaseTTL - time.Minute)
				}
				body, err := hafresh.MarkerBody(5, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Lifetime: req.Lifetime, At: at})
				if err != nil {
					t.Fatal(err)
				}
				putLockFor(t, s.b, s.rt, body)
			case "marker failure":
				s.fx.FailNextMatching("PUT", 503, func(k string, b []byte) bool { return strings.Contains(string(b), "carlos_release") })
			case "marker 412":
				s.fx.FailNextMatching("PUT", 412, func(k string, b []byte) bool { return strings.Contains(string(b), "carlos_release") })
			}
			var err error
			req.Observed, err = lease.ReadLock(ctx, s.b.Cfg.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), s.b.Cfg.Region)
			if err != nil {
				t.Fatal(err)
			}
			start := len(s.fx.Requests())
			got, err := s.a.AdoptHost(ctx, s.rt, req)
			denied := kind == "held" || kind == "expiry equality" || kind == "unsettled" || strings.HasPrefix(kind, "marker ")
			if denied {
				if got != Deferred {
					t.Fatalf("refusal %v %v", got, err)
				}
				d, ok, e := s.b.Registry.HADuty(s.rt.Host, req.Lifetime)
				if e != nil || !ok || d.Basis == DutyAdopted {
					t.Fatalf("refused duty %+v %v %v", d, ok, e)
				}
				p, exists, e := s.b.Registry.HAAdoption(ctx, s.rt.Host, req.Lifetime, req.Departure)
				if e != nil {
					t.Fatal(e)
				}
				if strings.HasPrefix(kind, "marker ") {
					if !exists || p.Phase != "marker_pending" {
						t.Fatalf("refused marker phase %+v exists=%v", p, exists)
					}
				} else if exists {
					t.Fatalf("held refusal imported receipt %+v", p)
				}
			} else {
				if err != nil || got != Adopted {
					t.Fatalf("adopt %v %v", got, err)
				}
				v, e := lease.ReadLock(ctx, s.b.Cfg.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), s.b.Cfg.Region)
				// The adopter replicated nothing: its own marker is settled.
				if e != nil || v.Lock.Release == nil || v.Lock.Release.Box != "a" || v.Lock.Release.Clean || !v.Lock.Release.Settled || v.Lock.Release.Lifetime != req.Lifetime {
					t.Fatalf("marker %+v %v", v, e)
				}
				d, ok, e := s.b.Registry.HADuty(s.rt.Host, req.Lifetime)
				if e != nil || !ok || d.Basis != DutyAdopted {
					t.Fatalf("duty %+v %v %v", d, ok, e)
				}
			}
			if s.wokeHere() || haFixOf(s.b).restores != 0 {
				t.Fatal("adoption started or restored tenant")
			}
			for _, r := range s.fx.Requests()[start:] {
				if strings.HasPrefix(r, "GET ") && !strings.Contains(r, "/lock.json") && !strings.Contains(r, "/manifest.json") && !strings.Contains(r, "/objects/") {
					t.Fatalf("unexpected read %s", r)
				}
			}
		})
	}
}

// The adoption acquire marks the host adoption-held for the same-box fast
// row (sameBoxEmptyLive) and clears it once its release succeeds; a
// release that fails leaves it marked, since the lock may still be this
// process's until it expires.
func TestHAAdoptMarksTheHostAdoptionHeld(t *testing.T) {
	for _, c := range []struct {
		name string
		fail bool
	}{{"released", false}, {"release failed", true}} {
		t.Run(c.name, func(t *testing.T) {
			s, req := haAdoptionFixture(t)
			ctx := context.Background()
			if c.fail {
				s.fx.FailNextMatching("PUT", 503, func(k string, b []byte) bool { return strings.Contains(string(b), "carlos_release") })
			}
			// The release's marker write on lock.json comes while the
			// adoption still holds the lock.
			var mu sync.Mutex
			during := false
			s.fx.BeforeWrite(func(method, key string) {
				if strings.HasSuffix(key, "/lock.json") && s.b.sameBox.isAdoptionHeld(s.rt.Host) {
					mu.Lock()
					during = true
					mu.Unlock()
				}
			})
			got, err := s.a.AdoptHost(ctx, s.rt, req)
			if c.fail != (got == Deferred) {
				t.Fatalf("adopt %v %v", got, err)
			}
			mu.Lock()
			defer mu.Unlock()
			// A failed release's marker PUT is refused before the write
			// hook runs; the mark left set below shows it there.
			if !during && !c.fail {
				t.Fatal("the host was not adoption-held while the adoption held the lock")
			}
			if after := s.b.sameBox.isAdoptionHeld(s.rt.Host); after != c.fail {
				t.Fatalf("adoption-held after the adoption: %v, want %v", after, c.fail)
			}
		})
	}
}

func TestHAAdoptReplay(t *testing.T) {
	s, req := haAdoptionFixture(t)
	ctx := context.Background()
	if got, err := s.a.AdoptHost(ctx, s.rt, req); err != nil || got != Adopted {
		t.Fatalf("first %v %v", got, err)
	}
	if _, err := s.b.Registry.MarkTimerFired(s.rt.Host, "reminder", "original", 123, "ok", 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	before := len(s.fx.Requests())
	got, err := s.a.AdoptHost(ctx, s.rt, req)
	if err != nil || got != AlreadyAdopted {
		t.Fatalf("replay %v %v", got, err)
	}
	row, _ := s.b.Registry.GetTimer(s.rt.Host, "reminder")
	if row.NextAt != 0 {
		t.Fatal("resurrected")
	}
	for _, r := range s.fx.Requests()[before:] {
		if strings.HasPrefix(r, "PUT ") {
			t.Fatalf("replay wrote %s", r)
		}
	}
}
func TestHAAdoptManifestBoundary(t *testing.T) {
	for _, kind := range []string{"missing manifest", "no wake", "missing object", "digest", "origin", "version", "host", "replication", "duplicate", "kind", "spec"} {
		t.Run(kind, func(t *testing.T) {
			s, req := haAdoptionFixture(t)
			ctx := context.Background()
			prefix := s.b.filesPrefix(s.rt.Host)
			m, _, err := hostfiles.Load(ctx, s.b.FilesStore, prefix)
			if err != nil {
				t.Fatal(err)
			}
			ws := hostfiles.WakeState{V: 1, Host: s.rt.Host, Timers: []hostfiles.WakeTimer{{Name: "reminder", Kind: "once", Spec: "at 123", Path: "/remind", NextAt: 123, Registration: "r"}}}
			switch kind {
			case "missing manifest":
				_ = s.b.FilesStore.Delete(ctx, hostfiles.ManifestKey(prefix))
			case "missing object":
				_ = s.b.FilesStore.Delete(ctx, m.Platform[hostfiles.WakeItem].Object)
			case "no wake", "digest", "origin":
				e := m.Platform[hostfiles.WakeItem]
				if kind == "no wake" {
					delete(m.Platform, hostfiles.WakeItem)
				} else {
					if kind == "digest" {
						e.SHA256 = strings.Repeat("0", 64)
					} else {
						e.Object = "other/objects/foreign"
					}
					m.Platform[hostfiles.WakeItem] = e
				}
				body, _ := json.Marshal(m)
				s.fx.PutObject(hostfiles.ManifestKey(prefix), body)
			default:
				switch kind {
				case "version":
					ws.V = 2
				case "host":
					ws.Host = "other.example.com"
				case "replication":
					ws.Replication = "bad"
				case "duplicate":
					ws.Timers = append(ws.Timers, ws.Timers[0])
				case "kind":
					ws.Timers[0].Kind = "bad"
				case "spec":
					ws.Timers[0].Spec = "cron bad"
				}
				publishAdoptWake(t, s, ws)
			}
			got, err := s.a.AdoptHost(ctx, s.rt, req)
			if kind == "no wake" {
				if err != nil || got != Adopted {
					t.Fatalf("empty wake %v %v", got, err)
				}
			} else if err == nil || got != Deferred {
				t.Fatalf("bad manifest %v %v", got, err)
			}
			if kind != "no wake" {
				_, ok, _ := s.b.Registry.HAAdoption(ctx, s.rt.Host, req.Lifetime, req.Departure)
				if ok {
					t.Fatal("invalid import persisted")
				}
			}
		})
	}
}

var _ DutyStore = (*registry.Registry)(nil)

type adoptReadStore struct {
	release.Store
	onGet func(string)
}

func (s adoptReadStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.onGet != nil {
		s.onGet(key)
	}
	return s.Store.Get(ctx, key)
}

func TestHAAdoptRaces(t *testing.T) {
	for _, kind := range []string{"registration", "next_due", "lifetime", "visitor", "authoritative publication", "acquire CAS"} {
		t.Run(kind, func(t *testing.T) {
			s, req := haAdoptionFixture(t)
			ctx := context.Background()
			called := false
			original := s.b.FilesStore
			if kind == "acquire CAS" {
				s.fx.BeforeWrite(func(method, key string) {
					if !called && key == lockKeyOf(s.b, s.rt) {
						called = true
						putLockFor(t, s.b, s.rt, haAdoptMarker(t, "c", "i-c", req.Lifetime, 8, false))
					}
				})
			} else {
				s.b.FilesStore = adoptReadStore{Store: original, onGet: func(key string) {
					if called || key != hostfiles.ManifestKey(s.b.filesPrefix(s.rt.Host)) {
						return
					}
					called = true
					switch kind {
					case "registration":
						if err := s.b.Registry.UpsertTimer(registry.Timer{Host: s.rt.Host, Name: "reminder", Kind: "once", Spec: "at 999", Path: "/new", NextAt: 999}); err != nil {
							t.Fatal(err)
						}
					case "next_due":
						_ = s.b.Registry.SetNextDue(s.rt.Host, 999)
					case "lifetime":
						_, _ = s.b.Registry.InstallLifetimeIf(s.rt.Host, registry.Pair{}, registry.Pair{Incarnation: 2})
					case "visitor":
						wait, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
						defer cancel()
						done, err := s.a.begin(wait, s.rt, true, nil)
						if done != nil {
							done()
						}
						if err == nil {
							t.Error("visitor ran during import")
						}
					case "authoritative publication":
						// Publish after the first manifest is read, during the acquire PUT below.
						s.fx.BeforeWrite(func(method, key string) {
							if key != lockKeyOf(s.b, s.rt) {
								return
							}
							s.fx.BeforeWrite(nil)
							publishAdoptWake(t, s, hostfiles.WakeState{V: 1, Host: s.rt.Host, NextDue: 777, Timers: []hostfiles.WakeTimer{{Name: "new-once", Kind: "once", Spec: "at 777", Path: "/new", NextAt: 777, Registration: "interim"}}})
						})
					}
				}}
			}
			got, err := s.a.AdoptHost(ctx, s.rt, req)
			if !called {
				t.Fatal("race did not reach I/O")
			}
			if kind == "visitor" || kind == "authoritative publication" {
				if err != nil || got != Adopted {
					t.Fatalf("adopt %v %v", got, err)
				}
			} else if got != Deferred {
				t.Fatalf("race overwritten %v %v", got, err)
			}
			if kind == "registration" {
				row, _ := s.b.Registry.GetTimer(s.rt.Host, "reminder")
				if row == nil || row.NextAt != 999 {
					t.Fatalf("registration overwritten %+v", row)
				}
			}
			if kind == "authoritative publication" {
				rows, _ := s.b.Registry.TimersFor(s.rt.Host)
				if len(rows) != 1 || rows[0].Name != "new-once" {
					t.Fatalf("staged rows beat manifest %+v", rows)
				}
			}
		})
	}
}

func TestHAAdoptRestartPhases(t *testing.T) {
	for _, phase := range []string{"imported_pending_authority", "acquiring", "acquired", "marker_pending", "adopted"} {
		t.Run(phase, func(t *testing.T) {
			s, req := haAdoptionFixture(t)
			ctx := context.Background()
			reg := s.b.Registry
			state, err := s.b.adoptionWake(ctx, s.rt.Host)
			if err != nil {
				t.Fatal(err)
			}
			state.DepartureRef, state.DepartureIID = req.Ref, req.IID
			state.Lifetime, state.Revision, state.Receipt, state.LockETag, state.LockGeneration = req.Lifetime, req.Revision, req.Departure, req.Observed.ETag, req.Observed.Lock.Generation
			if _, err = reg.ImportHAWake(ctx, s.rt.Host, req.Pair, state); err != nil {
				t.Fatal(err)
			}
			progress, _, err := reg.HAAdoption(ctx, s.rt.Host, req.Lifetime, req.Departure)
			if err != nil {
				t.Fatal(err)
			}

			if phase != "imported_pending_authority" {
				for _, next := range []string{"acquiring", "acquired", "marker_pending", "adopted"} {
					d, _, _ := reg.HADuty(s.rt.Host, req.Lifetime)
					old := progress.Phase
					progress.Phase = next
					progress.AcquiredGeneration = 6
					if ok, err := reg.CompareHAAdoption(ctx, s.rt.Host, req.Pair, d.Revision, old, progress); err != nil || !ok {
						t.Fatalf("phase %v %v", ok, err)
					}
					if next == phase {
						break
					}
				}

				if phase == "acquiring" || phase == "acquired" {
					body, _ := json.Marshal(hafresh.Lock{Generation: 6, Owner: hafresh.OwnerFor(lease.CurrentSelf(), 99999, true), ExpiresAt: time.Now().Add(-time.Hour)})
					putLockFor(t, s.b, s.rt, body)
				} else {
					putLockFor(t, s.b, s.rt, haAdoptMarker(t, "a", "i-a", req.Lifetime, 6, false))
				}
			}
			// A fresh service has no fallback duty map or in-memory operation state.
			path := reg.Path()
			reg.Close()
			reg, err = registry.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			s.b.Registry = reg
			sameBoxReady(s.b)
			fresh := newTrackedService(t, s.a.cfg, s.b, reg)
			fresh.DutyStore = reg
			got, err := fresh.AdoptHost(ctx, s.rt, req)
			if err != nil || (got != Adopted && got != AlreadyAdopted) {
				t.Fatalf("restart %s: %v %v", phase, got, err)
			}
		})
	}
}

func TestHAAdoptSuperseded(t *testing.T) {
	for _, valid := range []bool{false, true} {
		t.Run(fmt.Sprint(valid), func(t *testing.T) {
			s, req := haAdoptionFixture(t)
			putLockFor(t, s.b, s.rt, haAdoptMarker(t, "c", "i-c", req.Lifetime, 8, false))
			s.a.AdoptionIdentity = func(ctx context.Context, ref, iid string) (bool, error) {
				return valid && ref == "c" && iid == "i-c", nil
			}
			got, err := s.a.AdoptHost(context.Background(), s.rt, req)
			if err != nil {
				t.Fatal(err)
			}
			if valid && got != Superseded || !valid && got != Deferred {
				t.Fatalf("successor %v", got)
			}
		})
	}
}

func haAdoptMarker(t *testing.T, ref, iid, life string, generation int64, clean bool) []byte {
	t.Helper()
	body, err := hafresh.MarkerBody(generation, hafresh.Marker{V: 1, Box: ref, IID: iid, Lifetime: life, At: time.Now().UTC(), Clean: clean, Settled: true})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestHAAdoptRequestBudget(t *testing.T) {
	s, req := haAdoptionFixture(t)
	ctx := context.Background()
	req.ScanObservation = true
	publishManifest(t, s.b, s.rt, map[string]string{"private.txt": "file tree"}, "PRIVATE=secret")
	m, _, err := hostfiles.Load(ctx, s.b.FilesStore, s.b.filesPrefix(s.rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	key := m.Platform[hostfiles.WakeItem].Object
	start := len(s.fx.Requests())
	got, err := s.a.AdoptHost(ctx, s.rt, req)
	if err != nil || got != Adopted {
		t.Fatalf("adopt %v %v", got, err)
	}
	wakes, manifests, locks, puts := 0, 0, 0, 0
	for _, r := range s.fx.Requests()[start:] {
		switch r {
		case "GET " + key:
			wakes++
		case "GET " + hostfiles.ManifestKey(s.b.filesPrefix(s.rt.Host)):
			manifests++
		case "GET " + lockKeyOf(s.b, s.rt):
			locks++
		case "PUT " + lockKeyOf(s.b, s.rt):
			puts++
		default:
			t.Fatalf("unexpected request: %s", r)
		}
	}
	if wakes != 1 || manifests != 2 || locks != 2 || puts != 2 {
		t.Fatalf("wake=%d manifest=%d lock=%d put=%d", wakes, manifests, locks, puts)
	}
}

func TestHAAdoptSequentialDepartures(t *testing.T) {
	s, req := haAdoptionFixture(t)
	ctx := context.Background()
	for _, ref := range []string{"a", "c", "d"} {
		lease.SetSelf(hafresh.Self{Ref: ref, IID: "i-" + ref, Account: "111122223333", Region: "eu-west-1"})
		if ref != "a" {
			reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			if err = reg.Upsert(s.rt); err != nil {
				t.Fatal(err)
			}
			s.b.Registry = reg
			s.a = newTrackedService(t, s.a.cfg, s.b, reg)
			s.a.DutyStore = reg
			req.Observed, err = lease.ReadLock(ctx, s.b.Cfg.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), s.b.Cfg.Region)
			if err != nil {
				t.Fatal(err)
			}
			req.Ref, req.IID = req.Observed.Lock.Release.Box, req.Observed.Lock.Release.IID
			req.Departure = "departure-" + req.Ref
			d, err := reg.LoadDuty(ctx, s.rt.Host, req.Lifetime)
			if err != nil {
				t.Fatal(err)
			}
			req.Revision = d.Revision
		}
		got, err := s.a.AdoptHost(ctx, s.rt, req)
		if err != nil || got != Adopted {
			t.Fatalf("adopter %s: %v %v", ref, got, err)
		}
	}
	// Later duty acquisition needs only the final adopter's unclean marker.
	s.b.OwnerTerminated = func(context.Context, string) (bool, error) {
		t.Error("consulted an earlier departure")
		return false, nil
	}
	s.a.now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	fresh := newTrackedService(t, s.a.cfg, s.b, s.b.Registry)
	fresh.DutyStore = s.b.Registry
	fresh.now = s.a.now
	s.a = fresh
	worked := false
	err := s.a.WithDuty(ctx, s.rt, func(context.Context) error { worked = true; return nil })
	if err != nil || !worked || !s.wokeHere() {
		t.Fatalf("future duty worked=%v woke=%v err=%v", worked, s.wokeHere(), err)
	}
}

func TestHAAdoptThenOrdinaryRestore(t *testing.T) {
	s, req := haAdoptionFixture(t)
	ctx := context.Background()
	if got, err := s.a.AdoptHost(ctx, s.rt, req); err != nil || got != Adopted {
		t.Fatalf("adopt %v %v", got, err)
	}
	for range 3 {
		_ = s.b.Registry.SetNextDue(s.rt.Host, 100)
	}
	if err := s.b.Registry.UpsertTimer(registry.Timer{Host: s.rt.Host, Name: "old-tick", Kind: "schedule", Spec: "every 1m", Path: "/tick", NextAt: 60, DueAt: 60}); err != nil {
		t.Fatal(err)
	}
	tick, err := s.b.Registry.GetTimer(s.rt.Host, "old-tick")
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := s.b.Registry.AdvanceDutyTimer(*tick, 120); err != nil || !changed {
		t.Fatalf("advisory advance %v %v", changed, err)
	}

	publishAdoptWake(t, s, hostfiles.WakeState{V: 1, Host: s.rt.Host, NextDue: 777, Timers: []hostfiles.WakeTimer{{Name: "interim", Kind: "once", Spec: "at 777", Path: "/job", NextAt: 777, Registration: "peer-new"}}})
	putLockFor(t, s.b, s.rt, haAdoptMarker(t, "c", "i-c", req.Lifetime, 8, false))
	done, err := s.a.begin(ctx, s.rt, true, nil)
	if done != nil {
		defer done()
	}
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.b.Registry.TimersFor(s.rt.Host)
	if err != nil || len(rows) != 1 || rows[0].Name != "interim" || rows[0].Registration != "peer-new" {
		t.Fatalf("ordinary restore %+v %v", rows, err)
	}
}

func TestHAAdoptAmbiguousMarkerResponse(t *testing.T) {
	s, req := haAdoptionFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.fx.AfterWrite(func(method, key string) {
		if method == "PUT" && key == lockKeyOf(s.b, s.rt) && strings.Contains(string(s.fx.LockBody(s.b.Cfg.hibernatePrefix(s.rt.Host))), "carlos_release") {
			cancel()
		}
	})
	got, _ := s.a.AdoptHost(ctx, s.rt, req)
	if got != Deferred {
		t.Fatalf("lost response completed: %v", got)
	}
	s.fx.AfterWrite(nil)
	before := len(s.fx.Requests())
	got, err := s.a.AdoptHost(context.Background(), s.rt, req)
	if err != nil || got != Adopted {
		t.Fatalf("marker readback replay %v %v", got, err)
	}
	for _, r := range s.fx.Requests()[before:] {
		if strings.HasPrefix(r, "PUT ") {
			t.Fatalf("replay reacquired %s", r)
		}
	}
}
func TestDepartureFinalizeTelemetry(t *testing.T) {
	s, req := haAdoptionFixture(t)
	output := captureLog(t)
	body, _ := json.Marshal(hafresh.Lock{Generation: 5, Owner: heldByB, ExpiresAt: time.Now().Add(-time.Hour)})
	putLockFor(t, s.b, s.rt, body)
	var err error
	req.Observed, err = lease.ReadLock(context.Background(), s.b.Cfg.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), s.b.Cfg.Region)
	if err != nil {
		t.Fatal(err)
	}
	s.b.OwnerTerminated = func(context.Context, string) (bool, error) { return true, nil }
	got, err := s.a.AdoptHost(context.Background(), s.rt, req)
	if err != nil || got != Adopted {
		t.Fatalf("adopt %v %v", got, err)
	}
	if !strings.Contains(output.String(), "cause=departure-finalize") || strings.Contains(output.String(), "taking the host over") {
		t.Fatalf("finalizer telemetry %s", output.String())
	}
	output.Reset()
	_, _ = s.b.ownerTerminated(context.Background(), s.rt)("i-b")
	if !strings.Contains(output.String(), "taking the host over") {
		t.Fatalf("visitor telemetry %s", output.String())
	}
}

func TestHAAdoptReclassifiesSameDepartureCAS(t *testing.T) {
	s, req := haAdoptionFixture(t)
	ctx := context.Background()
	changed := false
	s.fx.BeforeWrite(func(method, key string) {
		if !changed && method == "PUT" && key == lockKeyOf(s.b, s.rt) {
			changed = true
			putLockFor(t, s.b, s.rt, haAdoptMarker(t, req.Ref, req.IID, req.Lifetime, req.Observed.Lock.Generation, false))
		}
	})
	got, _ := s.a.AdoptHost(ctx, s.rt, req)
	if got != Deferred || !changed {
		t.Fatalf("first CAS %v changed=%v", got, changed)
	}
	s.fx.BeforeWrite(nil)
	var err error
	req.Observed, err = lease.ReadLock(ctx, s.b.Cfg.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), s.b.Cfg.Region)
	if err != nil {
		t.Fatal(err)
	}
	got, err = s.a.AdoptHost(ctx, s.rt, req)
	if err != nil || got != Adopted {
		t.Fatalf("fresh same-departure view %v %v", got, err)
	}
}

func TestHAAdoptSupersededAwake(t *testing.T) {
	s, req := haAdoptionFixture(t)
	ctx := context.Background()
	done, err := s.a.begin(ctx, s.rt, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	s.a.AdoptionIdentity = func(_ context.Context, ref, iid string) (bool, error) { return ref == "a" && iid == "i-a", nil }
	got, err := s.a.AdoptHost(ctx, s.rt, req)
	if err != nil || got != Superseded {
		t.Fatalf("awake successor %v %v", got, err)
	}
}

func TestHAAdoptRecreatedRoute(t *testing.T) {
	for _, change := range []string{"recreate", "pair"} {
		t.Run(change, func(t *testing.T) {
			s, req := haAdoptionFixture(t)
			ctx := context.Background()
			interruptAdoptionBeforeAcquire(t, s, req)
			old, ok, err := s.b.Registry.HAAdoption(ctx, s.rt.Host, req.Lifetime, req.Departure)
			if err != nil || !ok || old.Phase != "acquiring" {
				t.Fatalf("interruption %+v %v %v", old, ok, err)
			}
			if change == "recreate" {
				if err := s.b.Registry.Delete(s.rt.Host); err != nil {
					t.Fatal(err)
				}
				if err := s.b.Registry.Upsert(s.rt); err != nil {
					t.Fatal(err)
				}
			} else {
				if ok, err := s.b.Registry.InstallLifetimeIf(s.rt.Host, req.Pair, registry.Pair{Incarnation: 2}); err != nil || !ok {
					t.Fatalf("pair %v %v", ok, err)
				}
				s.rt.Incarnation = 2
				req.Pair = adoptionPair(s.rt)
			}
			d, err := s.b.bindDutyLifetime(ctx, s.rt, req.Lifetime)
			if err != nil {
				t.Fatal(err)
			}
			req.Revision = d.Revision
			if got, err := s.a.AdoptHost(ctx, s.rt, req); err != nil || got != Adopted {
				t.Fatalf("fresh adoption %v %v", got, err)
			}
		})
	}
}

func TestHAOrdinaryRestoreLegacyWake(t *testing.T) {
	s, req := haAdoptionFixture(t)
	publishAdoptWake(t, s, hostfiles.WakeState{V: 1, Host: s.rt.Host, Timers: []hostfiles.WakeTimer{{Name: "legacy", Kind: "schedule", Spec: "@every 1m", Path: "/tick", NextAt: 9999999999}}})
	putLockFor(t, s.b, s.rt, haAdoptMarker(t, "c", "i-c", req.Lifetime, 8, false))
	done, err := s.a.begin(context.Background(), s.rt, true, nil)
	if done != nil {
		defer done()
	}
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.b.Registry.TimersFor(s.rt.Host)
	if err != nil || len(rows) != 1 || rows[0].Name != "legacy" || rows[0].Registration == "" || rows[0].Spec != "@every 1m" || !s.wokeHere() {
		t.Fatalf("restore %+v woke=%v err=%v", rows, s.wokeHere(), err)
	}
}

func TestHAVisitorRefusalPreservesAdoption(t *testing.T) {
	s, req := haAdoptionFixture(t)
	ctx := context.Background()
	if got, err := s.a.AdoptHost(ctx, s.rt, req); err != nil || got != Adopted {
		t.Fatalf("adopt %v %v", got, err)
	}
	before, _, _ := s.b.Registry.HADuty(s.rt.Host, req.Lifetime)
	body, _ := json.Marshal(hafresh.Lock{Generation: 8, Owner: heldByB, ExpiresAt: time.Now().Add(time.Hour)})
	putLockFor(t, s.b, s.rt, body)
	if held, err := s.b.Acquire(ctx, s.rt); err == nil {
		held.Release(ctx)
		t.Fatal("acquired peer")
	}
	after, ok, err := s.b.Registry.HADuty(s.rt.Host, req.Lifetime)
	if err != nil || !ok || after.Basis != DutyAdopted || after.Revision <= before.Revision {
		t.Fatalf("refusal lost basis or revision: before=%+v after=%+v ok=%v err=%v", before, after, ok, err)
	}
}

type wrappedDutyStore struct{ *registry.Registry }

func TestHADutyStoreValidatesWrappedLifetime(t *testing.T) {
	s, req := haAdoptionFixture(t)
	s.a.DutyStore = wrappedDutyStore{s.b.Registry}
	if err := s.b.Registry.Delete(s.rt.Host); err != nil {
		t.Fatal(err)
	}
	if err := s.b.Registry.Upsert(s.rt); err != nil {
		t.Fatal(err)
	}
	if _, err := s.a.dutyState(context.Background(), s.rt.Host, "wrong-life"); err == nil {
		t.Fatal("wrapped store bound unvalidated lifetime")
	}
	if _, ok, err := s.b.Registry.HADuty(s.rt.Host, "wrong-life"); err != nil || ok {
		t.Fatalf("invalid binding %v %v", ok, err)
	}
	if _, err := s.a.dutyState(context.Background(), s.rt.Host, req.Lifetime); err != nil {
		t.Fatal(err)
	}
}

func interruptAdoptionBeforeAcquire(t *testing.T, s *haSvc, req Adoption) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	record := s.b.Cfg.Record
	index := s.b.Lifetimes
	s.b.Lifetimes = nil
	defer func() { s.b.Lifetimes = index }()
	s.b.Cfg.Record = func(ctx context.Context, rt registry.Route) (RecordFacts, error) {
		p, ok, err := s.b.Registry.HAAdoption(ctx, rt.Host, req.Lifetime, req.Departure)
		if err != nil {
			return RecordFacts{}, err
		}
		if ok && p.Phase == "acquiring" {
			cancel()
			return RecordFacts{}, context.Canceled
		}
		return record(ctx, rt)
	}
	defer func() { s.b.Cfg.Record = record }()
	start := len(s.fx.Requests())
	if got, err := s.a.AdoptHost(ctx, s.rt, req); got != Deferred || err == nil {
		t.Fatalf("interrupt %v %v", got, err)
	}
	p, ok, err := s.b.Registry.HAAdoption(context.Background(), s.rt.Host, req.Lifetime, req.Departure)
	if err != nil || !ok || p.Phase != "acquiring" {
		t.Fatalf("phase %+v %v %v", p, ok, err)
	}
	for _, r := range s.fx.Requests()[start:] {
		if strings.HasPrefix(r, "PUT ") {
			t.Fatalf("acquire PUT before interruption: %s", r)
		}
	}
	v, err := lease.ReadLock(context.Background(), s.b.Cfg.Bucket, s.b.Cfg.hibernatePrefix(s.rt.Host), s.b.Cfg.Region)
	if err != nil || v.ETag != req.Observed.ETag {
		t.Fatalf("departed lock changed %+v %v", v, err)
	}
}

func TestHAAdoptRestartAcquiringDepartedLock(t *testing.T) {
	s, req := haAdoptionFixture(t)
	interruptAdoptionBeforeAcquire(t, s, req)
	path := s.b.Registry.Path()
	s.b.Registry.Close()
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	s.b.Registry = reg
	fresh := newTrackedService(t, s.a.cfg, s.b, reg)
	fresh.DutyStore = reg
	if got, err := fresh.AdoptHost(context.Background(), s.rt, req); err != nil || got != Adopted {
		t.Fatalf("restart %v %v", got, err)
	}
}
