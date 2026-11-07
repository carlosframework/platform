package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/termfence"
)

type retainedEdgesStore struct {
	*completionStore
	gets int
	key  string
}

func (s *retainedEdgesStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		s.gets++
	}
	return s.Store.Get(ctx, key)
}

func TestDepartureFixedLateEnrollment(t *testing.T) {
	for _, configured := range []bool{false, true} {
		for _, recovery := range []string{"absence", "verified"} {
			t.Run(fmt.Sprintf("configured=%v/%s", configured, recovery), func(t *testing.T) {
				x := newScanRigRef(t, 0, "fixed")
				signer := boxidtest.NewSigner(t)
				repo := &departureIdentities{Registry: x.r, Store: x.store, Verifier: boxid.Verifier{Account: x.d.Box.Account, Certs: signer.Certs()}, Fixed: map[string]string{x.d.Box.Ref: x.d.Box.InstanceID}, Region: x.d.Box.Scope.CloudRegion, Now: func() time.Time { return x.now }}
				_, raw := signer.Record(t, x.d.Box.Ref, x.d.Box.Account, repo.Region, x.d.Box.InstanceID)
				recordTag, err := x.store.Put(t.Context(), boxid.Key(x.d.Box.Ref), raw, "")
				if err != nil {
					t.Fatal(err)
				}
				old, err := repo.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: x.d.Box, EdgesKey: x.d.EdgesKey, EdgesETag: x.d.EdgesETag})
				if err != nil {
					t.Fatal(err)
				}
				liveTag, err := x.store.Put(t.Context(), x.d.EdgesKey, []byte(`{"box":"fixed","published_at":"2026-11-03T12:00:00Z"}`), x.d.EdgesETag)
				if err != nil {
					t.Fatal(err)
				}
				newIID := "i-2123456789abcdef0"
				if configured {
					repo.Fixed[x.d.Box.Ref] = newIID
				}
				current := old
				current.EdgesETag = liveTag
				current.PublishedAt = x.now
				if _, err = repo.Observe(t.Context(), current); err != nil {
					t.Fatal(err)
				}
				bound, ok, err := repo.Resolve(t.Context(), old.Box.Ref, old.Box.InstanceID)
				if err != nil || !ok {
					t.Fatal(err)
				}
				// Remove the rig's synthetic enrollment; use the real enqueue path after publication.
				db, err := sql.Open("sqlite", x.r.Path())
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if _, err = db.Exec(`DELETE FROM ha_departures WHERE id=?`, x.d.ID); err != nil {
					t.Fatal(err)
				}
				a, _, _ := departureArmFixture(t)
				proof := &departureProofStore{}
				x.c.cfg.Identities, x.c.cfg.Confirmer, x.c.cfg.Cache = repo, a.Confirmer, &termfence.ProofCache{}
				x.c.cfg.ProofStore = func(context.Context, string, string) (termfence.ProofStore, error) { return proof, nil }
				x.c.cfg.DeploymentBucket = "deployment"
				if err = x.c.Enqueue(t.Context(), bound); err != nil {
					t.Fatal(err)
				}
				x.d, err = x.r.Departure(t.Context(), departureID("deployment", bound.Box))
				if err != nil {
					t.Fatal(err)
				}
				if !configured && x.d.EdgesETag != liveTag {
					t.Fatal("pre-config witness did not retain live ETag")
				}
				x.c.evidence = map[string]bool{x.d.ID: true}
				x.now = x.now.Add(time.Second)
				x.inv.WalkStartedAt, x.inv.SourceReadStartedAt = x.now, x.now
				store := &completionStore{Store: x.store, raw: x.store}
				x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return store, nil }
				q := x.start(t, "receipt")
				x.pass(t)
				_, err = x.c.ScanPass(t.Context())
				d, readErr := x.r.Departure(t.Context(), x.d.ID)
				if err == nil || readErr != nil || d.Phase != "authority_complete" || store.deletes != 0 || store.indexes != 0 || q.deleted.Load() != 0 {
					t.Fatalf("late fixed departure not retained: phase=%s delete=%d index=%d ack=%d err=%v/%v", d.Phase, store.deletes, store.indexes, q.deleted.Load(), err, readErr)
				}
				if _, tag, err := x.store.Get(t.Context(), x.d.EdgesKey); err != nil || tag != liveTag {
					t.Fatalf("live edges changed: %s %v", tag, err)
				}
				if recovery == "absence" {
					if err = x.store.DeleteRevision(t.Context(), x.d.EdgesKey, liveTag); err != nil {
						t.Fatal(err)
					}
				} else {
					repo.Fixed[x.d.Box.Ref] = newIID
					_, raw = signer.Record(t, x.d.Box.Ref, x.d.Box.Account, repo.Region, newIID)
					if _, err = x.store.Put(t.Context(), boxid.Key(x.d.Box.Ref), raw, recordTag); err != nil {
						t.Fatal(err)
					}
					x.now = x.now.Add(301 * time.Second)
					if got, err := repo.Observe(t.Context(), current); err != nil || got.Box.InstanceID != newIID {
						t.Fatalf("rebind: %+v %v", got, err)
					}
				}
				x.now = x.now.Add(301 * time.Second)
				if _, err = x.c.ScanPass(t.Context()); err != nil {
					t.Fatal(err)
				}
				d, err = x.r.Departure(t.Context(), x.d.ID)
				if err != nil || d.Phase != "complete" || store.deletes != 0 || store.indexes != 1 || q.deleted.Load() != 1 {
					t.Fatalf("recovery: %+v deletes=%d indexes=%d ack=%d err=%v", d, store.deletes, store.indexes, q.deleted.Load(), err)
				}
				if recovery == "verified" {
					if _, tag, err := x.store.Get(t.Context(), x.d.EdgesKey); err != nil || tag != liveTag {
						t.Fatalf("replacement deleted: %s %v", tag, err)
					}
				}
			})
		}
	}
}

func TestDepartureRefusedObservationPreserved(t *testing.T) {
	x := newScanRig(t, 0)
	repo := bindScanIdentity(t, x, "fixed", x.d.Box.InstanceID)
	old, _, err := repo.Resolve(t.Context(), "fixed", "")
	if err != nil {
		t.Fatal(err)
	}
	repo.Fixed["fixed"] = "i-2123456789abcdef0"
	newer := old
	newer.EdgesETag, newer.PublishedAt = "live-replacement", x.now
	got, err := repo.Observe(t.Context(), newer)
	if err != nil || !reflect.DeepEqual(got, old) {
		t.Errorf("refusal returned new observation: %+v want %+v err=%v", got, old, err)
	}
	stored, _, err := repo.Resolve(t.Context(), "fixed", old.Box.InstanceID)
	if err != nil || !reflect.DeepEqual(stored, old) {
		t.Fatalf("refusal saved new observation: %+v want %+v err=%v", stored, old, err)
	}
}

func TestDepartureFixedRetainedBackoff(t *testing.T) {
	x := newScanRigRef(t, 0, "fixed")
	bindScanIdentity(t, x, x.d.Box.Ref, x.d.Box.InstanceID)
	store := &retainedEdgesStore{completionStore: &completionStore{Store: x.store, raw: x.store}, key: x.d.EdgesKey}
	x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return store, nil }
	type page struct{ Kind, Level, Subject, Body string }
	var delivered []page
	armPaging(newAlertSinks("http://example.test/hook", func(_ string, raw []byte) error {
		var p page
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		want := page{"page", "warning", fmt.Sprintf(departureRetainedSubject, x.d.Box.Ref), fmt.Sprintf(departureRetainedBody, x.d.Box.Ref, x.d.EdgesKey)}
		if p != want {
			t.Errorf("retained page=%+v want=%+v", p, want)
		}
		delivered = append(delivered, p)
		return nil
	}, "", nil, &alertCounters{}))
	t.Cleanup(func() { armPaging(nil) })
	notices := 0
	x.c.cfg.Logf = func(f string, args ...any) {
		if strings.Contains(f, "(ha_departure_edges_retained)") {
			if got := fmt.Sprintf(f, args...); got != fmt.Sprintf(departureRetainedNotice, x.d.EdgesKey) {
				t.Errorf("unexpected notice %q", got)
			}
			notices++
		} else {
			t.Errorf("unapproved retained page: %q", f)
		}
	}
	x.c.cfg.Page = func(context.Context, registry.HADeparture, []provision.DepartureHost) error {
		t.Error("retained wait used prose page")
		return nil
	}
	x.pass(t)
	start := x.now
	next, nextPage := start, start
	attempts, pages := 0, 0
	waits := []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second, 300 * time.Second}
	for second := 0; second <= 7710; second++ {
		x.now = start.Add(time.Duration(second) * time.Second)
		if second == 1 || second == 4000 {
			path := x.r.Path()
			if err := x.r.Close(); err != nil {
				t.Fatal(err)
			}
			r, err := registry.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { r.Close() })
			x.r = r
			cfg := x.c.cfg
			cfg.Registry = r
			cfg.Identities.Registry = r
			x.c = &Controller{cfg: cfg, evidence: map[string]bool{x.d.ID: true}}
		}
		due := !x.now.Before(next)
		progress, err := x.c.ScanPass(t.Context())
		if due {
			if err == nil || !progress {
				t.Fatalf("wait completed: %v %v", progress, err)
			}
			next = x.now.Add(waits[min(attempts, 3)])
			attempts++
			if !x.now.Before(nextPage) {
				pages++
				nextPage = x.now.Add(time.Hour)
			}
		} else if progress || err != nil {
			t.Fatalf("early work at %ds: %v %v", second, progress, err)
		}
		d, e := x.r.Departure(t.Context(), x.d.ID)
		if e != nil || d.Phase != "authority_complete" || store.gets != attempts || store.deletes != 0 || store.indexes != 0 || notices != pages || len(delivered) != pages || !d.NextAttempt.Equal(next) {
			t.Fatalf("second=%d phase=%s GET=%d want=%d D=%d I=%d notices=%d delivered=%d want=%d next=%s want=%s err=%v", second, d.Phase, store.gets, attempts, store.deletes, store.indexes, notices, len(delivered), pages, d.NextAttempt, next, e)
		}
	}
	if pages != 3 {
		t.Fatal("hourly paging not exercised", pages)
	}
}

func TestDepartureGroupRetainsExactDeletion(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprint(changed), func(t *testing.T) {
			x := newScanRig(t, 0)
			store := &completionStore{Store: x.store, raw: x.store}
			x.c.cfg.OpenStore = func(context.Context) (release.Store, error) { return store, nil }
			if changed {
				if _, err := x.store.Put(t.Context(), x.d.EdgesKey, []byte(`{"changed":true}`), x.d.EdgesETag); err != nil {
					t.Fatal(err)
				}
			}
			x.pass(t)
			_, err := x.c.ScanPass(t.Context())
			if changed {
				if err == nil {
					t.Fatal("changed group edges completed")
				}
				x.now = x.now.Add(301 * time.Second)
				if _, err = x.c.ScanPass(t.Context()); err == nil {
					t.Fatal("changed group edges completed on retry")
				}
				if _, _, err = x.store.Get(t.Context(), x.d.EdgesKey); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			} else if _, _, err = x.store.Get(t.Context(), x.d.EdgesKey); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("exact group revision not removed", err)
			}
			wantDeletes := 1
			if changed {
				wantDeletes = 0 // Refuse the unverified replacement before deleting.
			}
			if store.deletes != wantDeletes {
				t.Fatal("group delete attempts", store.deletes)
			}
		})
	}
}

type stalledReplacementStore struct {
	release.Store
	entered chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (s *stalledReplacementStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.calls.Add(1)
	select {
	case s.entered <- struct{}{}:
	default:
	}
	select {
	case <-s.release:
		return s.Store.Get(ctx, key)
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
}
func TestDepartureReplacementDoesNotBlockSummary(t *testing.T) {
	x := newScanRig(t, 0)
	repo := bindScanIdentity(t, x, "fixed", x.d.Box.InstanceID)
	old, _, err := repo.Resolve(t.Context(), "fixed", "")
	if err != nil {
		t.Fatal(err)
	}
	repo.Fixed["fixed"] = "i-2123456789abcdef0"
	store := &stalledReplacementStore{Store: x.store, entered: make(chan struct{}, 1), release: make(chan struct{})}
	repo.Store = store
	done := make(chan struct{})
	go func() { defer close(done); _, _ = repo.Observe(t.Context(), old) }()
	<-store.entered
	summary := make(chan struct{})
	go func() { repo.pendingReplacement(); close(summary) }()
	select {
	case <-summary:
	case <-time.After(time.Second):
		t.Error("summary blocked behind replacement GET")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	waiter := make(chan error, 1)
	go func() { _, _, err := repo.loadReplacement(ctx, "fixed"); waiter <- err }()
	select {
	case err := <-waiter:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("wait cancellation: %v", err)
		}
	case <-time.After(time.Second):
		t.Error("coalesced waiter ignored cancellation")
	}
	close(store.release)
	<-done
	<-summary
	if store.calls.Load() != 1 {
		t.Fatal("duplicate replacement GET", store.calls.Load())
	}
}
