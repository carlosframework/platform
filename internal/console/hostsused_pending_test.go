package console

// What the console may do while the hostname history's start-up check is
// still running (#1952). Deleting a record must not hide a mark it lost,
// nothing may trust a history that has not passed its check, and a slow
// read of the mode holds up nobody else.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const lostHost = "lost.shop.example.com"

// checkHeld restarts srv's history and leaves its start-up check waiting on
// the apps/ listing. The returned func lets the check finish.
func checkHeld(t *testing.T, srv *Server) (finish func()) {
	t.Helper()
	srv.hosts.reset()
	h := newHoldStore(srv.cfg.Releases, holdAppsList)
	store := srv.cfg.Releases
	srv.cfg.Releases = h
	work, stop := context.WithCancel(context.Background())
	t.Cleanup(func() { stop(); waitHostsCheck(t, srv) })
	startExpiresWhenHeld(t, srv, work, h)
	srv.cfg.Releases = store // the check keeps the store it started with
	if mode, pending, err := srv.hostsStanding(context.Background()); err != nil || !pending {
		t.Fatalf("the fixture's history is %q, pending %v, %v; want pending", mode, pending, err)
	}
	return func() {
		close(h.release)
		waitHostsCheck(t, srv)
	}
}

// recordDeletion is one way the console deletes lostHost's record of shop,
// or a sidecar's. put writes the record, del deletes it and reports whether
// the console said it did.
type recordDeletion struct {
	put func(t *testing.T, l lifetimesFx)
	del func(t *testing.T, l lifetimesFx) bool
	key string
}

func recordDeletions() map[string]recordDeletion {
	instance := func(t *testing.T, l lifetimesFx) { putHistoryRecord(t, l, lostHost, "") }
	byAPI := func(t *testing.T, l lifetimesFx) bool {
		code, _, _ := rawReq(t, http.MethodDelete, instancesURL(l.fx, "bab", ltApp)+"/"+lostHost, l.member, "")
		return code == http.StatusOK
	}
	trashed := func(t *testing.T, l lifetimesFx) time.Time {
		at := time.Now().Add(-release.TrashCooloff - time.Hour)
		if err := release.TrashApp(context.Background(), l.fx.rel, "bab", ltApp, "test", at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	key := provision.RecordKey("bab", ltApp, lostHost)
	return map[string]recordDeletion{
		"an instance": {instance, byAPI, key},
		"an instance with lifetimes on": {
			func(t *testing.T, l lifetimesFx) { turnLifetimesOn(t, l.fx.srv, l.clock); instance(t, l) }, byAPI, key},
		"a sidecar": {
			func(t *testing.T, l lifetimesFx) {
				body := `{"schema":1,"name":"bot","app":"` + ltApp + `","account":"bab","host":"` + provision.SidecarHost("bot", ltApp, "bab") + `"}`
				if _, err := l.fx.rel.Put(context.Background(), provision.SidecarRecordKey("bab", ltApp, "bot"), []byte(body), ""); err != nil {
					t.Fatal(err)
				}
			},
			func(t *testing.T, l lifetimesFx) bool {
				return l.fx.srv.retireHostRecord(context.Background(), testSigninHold(l.fx.srv), provision.RetireRef{Family: "sidecar", Account: "bab", App: ltApp,
					Host: provision.SidecarHost("bot", ltApp, "bab"), Name: "bot", By: "test"}) == nil
			},
			provision.SidecarRecordKey("bab", ltApp, "bot")},
		"the trash sweep": {instance, func(t *testing.T, l lifetimesFx) bool {
			trashed(t, l)
			l.fx.srv.trashSweptAt = time.Time{} // due again
			l.fx.srv.trashSweep(context.Background(), time.Now())
			_, _, err := l.fx.rel.Get(context.Background(), key)
			return errors.Is(err, os.ErrNotExist)
		}, key},
		"a purge with lifetimes on": {
			func(t *testing.T, l lifetimesFx) { turnLifetimesOn(t, l.fx.srv, l.clock); instance(t, l) },
			func(t *testing.T, l lifetimesFx) bool {
				at := trashed(t, l)
				return l.fx.srv.purgeAppWithLifetimes(context.Background(), testSigninHold(l.fx.srv), "bab", ltApp, at, time.Now()) == nil
			}, key},
	}
}

// TestDeletionWhilePendingFindsALostMark: a record that lost its mark is
// deleted before the check has listed it. The check alone would find
// nothing and pass, and the hostname would read as never used with its data
// still there. The deletion applies the check's rule first, so the history
// is invalidated, and the record is gone as asked.
func TestDeletionWhilePendingFindsALostMark(t *testing.T) {
	for name, d := range recordDeletions() {
		t.Run(name, func(t *testing.T) {
			l := newLifetimesFx(t)
			d.put(t, l)
			forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
			finish := checkHeld(t, l.fx.srv)
			if !d.del(t, l) {
				t.Fatal("the deletion was refused")
			}
			if _, _, err := l.fx.rel.Get(context.Background(), d.key); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the record after its deletion: %v", err)
			}
			finish()
			if st := modeOf(t, l); st.Mode != provision.HostsModeInvalidated || st.Reason != msgHostsPageUncovered(d.key) {
				t.Fatalf("state = %+v, want invalidated for %s", st, d.key)
			}
		})
	}
}

// Records the history covers, and ones that cannot hold data, are deleted
// while the check runs without harm to the history, lifetimes on or off:
// the tombstone a retirement leaves says as much as the record did.
func TestDeletionWhilePendingLeavesAGoodHistory(t *testing.T) {
	for _, kind := range []string{"", "static", "service"} {
		for _, lifetimes := range []bool{false, true} {
			t.Run(fmt.Sprintf("kind %q, lifetimes %v", kind, lifetimes), func(t *testing.T) {
				l := newLifetimesFx(t)
				if lifetimes {
					turnLifetimesOn(t, l.fx.srv, l.clock)
				}
				putHistoryRecord(t, l, lostHost, kind)
				if kind == "" {
					if _, err := provision.MarkHostUsed(context.Background(), l.fx.rel, provision.HostUse{Host: lostHost, Source: "test"}); err != nil {
						t.Fatal(err)
					}
				}
				forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
				finish := checkHeld(t, l.fx.srv)
				if code, _, out := rawReq(t, http.MethodDelete, instancesURL(l.fx, "bab", ltApp)+"/"+lostHost, l.member, ""); code != http.StatusOK {
					t.Fatalf("delete = %d %s", code, out)
				}
				finish()
				if _, _, err := l.fx.rel.Get(context.Background(), provision.RecordKey("bab", ltApp, lostHost)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the record after its deletion: %v", err)
				}
				if !l.fx.srv.hostsActive() {
					t.Fatalf("state = %+v, want active and passed", modeOf(t, l))
				}
			})
		}
	}
}

// TestUnlinkWhilePendingFindsALostMark: removing a linked app deletes all
// its prefix holds. It has no record of its own, but a restored bucket may
// put one there.
func TestUnlinkWhilePendingFindsALostMark(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	link := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	if status, out := publish(t, fx, link.token, "shop"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	key := provision.RecordKey(fx.sqid, "shop", lostHost)
	if _, err := fx.rel.Put(context.Background(), key, []byte(`{"schema":1,"host":"`+lostHost+`","app":"shop","account":"`+fx.sqid+`"}`), ""); err != nil {
		t.Fatal(err)
	}
	forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	finish := checkHeld(t, fx.srv)
	if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link", link.token, ""); status != http.StatusNoContent {
		t.Fatalf("unlink = %d %s", status, body)
	}
	if _, _, err := fx.rel.Get(context.Background(), key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the record after the unlink: %v", err)
	}
	finish()
	if st, _, err := provision.ReadHostsState(context.Background(), fx.rel); err != nil || st.Mode != provision.HostsModeInvalidated || st.Reason != msgHostsPageUncovered(key) {
		t.Fatalf("state = %+v, %v, want invalidated for %s", st, err, key)
	}
}

// TestDeletionWhilePendingOfACoveredUnreadableRecord: an instance record
// that does not decode is covered by its key's hostname, as in the check.
func TestDeletionWhilePendingOfACoveredUnreadableRecord(t *testing.T) {
	l := newLifetimesFx(t)
	ctx := context.Background()
	key := provision.RecordKey("bab", ltApp, lostHost)
	etag, err := l.fx.rel.Put(ctx, key, []byte("{no"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provision.MarkHostUsed(ctx, l.fx.rel, provision.HostUse{Host: lostHost, Source: "test"}); err != nil {
		t.Fatal(err)
	}
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	finish := checkHeld(t, l.fx.srv)
	if err := l.fx.srv.deleteRecordIfMatch(ctx, testSigninHold(l.fx.srv), "bab", ltApp, key, etag); err != nil {
		t.Fatal(err)
	}
	finish()
	if !l.fx.srv.hostsActive() {
		t.Fatalf("state = %+v, want active and passed", modeOf(t, l))
	}
}

// TestDeletionWhilePendingAsksOfItsRecordAlone: deleting one record while
// the check runs lists nothing, however many records the app or marks the
// bucket holds.
func TestDeletionWhilePendingAsksOfItsRecordAlone(t *testing.T) {
	l := newLifetimesFx(t)
	putHistoryRecord(t, l, lostHost, "static")
	putHistoryRecord(t, l, "other.shop.example.com", "static")
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	checkHeld(t, l.fx.srv)
	c := &checkCounter{Store: l.fx.srv.cfg.Releases, n: map[string]int{}}
	l.fx.srv.cfg.Releases = c
	if err := l.fx.srv.beginRecordDeletion(context.Background(), "bab", ltApp, provision.RecordKey("bab", ltApp, lostHost)); err != nil {
		t.Fatal(err)
	}
	if got, want := c.counts(), map[string]int{"get other": 1, "get record": 1}; !maps.Equal(got, want) {
		t.Fatalf("requests = %v, want the mark's GET and the record's", got)
	}
}

// noAnswerStore refuses the calls refuse picks.
type noAnswerStore struct {
	release.Store
	refuse func(op, key string) bool
}

var errNoAnswer = errors.New("the bucket refused")

func (r noAnswerStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if r.refuse("put", key) {
		return "", errNoAnswer
	}
	return r.Store.Put(ctx, key, body, ifMatch)
}

func (r noAnswerStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if r.refuse("get", key) {
		return nil, "", errNoAnswer
	}
	return r.Store.Get(ctx, key)
}

func (r noAnswerStore) List(ctx context.Context, prefix string) ([]string, error) {
	if r.refuse("list", prefix) {
		return nil, errNoAnswer
	}
	return r.Store.List(ctx, prefix)
}

func (r noAnswerStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	return release.DeleteIfMatch(ctx, r.Store, key, etag)
}

// TestDeletionWhilePendingKeepsTheEvidence: when the check's rule cannot be
// applied, or the breach it found cannot be written, the record stays. It
// is the only evidence: a console that stopped here would otherwise start
// again with an active history and nothing to find.
func TestDeletionWhilePendingKeepsTheEvidence(t *testing.T) {
	for name, refuse := range map[string]func(op, key string) bool{
		"the marks cannot be read": func(op, key string) bool {
			return op != "put" && strings.HasPrefix(key, provision.HostsUsedPrefix) && key != provision.HostsModeKey
		},
		"the invalidation cannot be written": func(op, key string) bool { return op == "put" && key == provision.HostsModeKey },
	} {
		for how, d := range recordDeletions() {
			t.Run(name+"/"+how, func(t *testing.T) {
				l := newLifetimesFx(t)
				d.put(t, l)
				forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
				checkHeld(t, l.fx.srv)
				before, _, err := l.fx.rel.Get(context.Background(), d.key)
				if err != nil {
					t.Fatal(err)
				}
				store := l.fx.srv.cfg.Releases
				l.fx.srv.cfg.Releases = noAnswerStore{store, refuse}
				for try := range 2 {
					if d.del(t, l) {
						t.Fatalf("deletion %d went ahead", try+1)
					}
					if got, _, err := l.fx.rel.Get(context.Background(), d.key); err != nil || !bytes.Equal(got, before) {
						t.Fatalf("the record after refused deletion %d = %s, %v, want it untouched", try+1, got, err)
					}
				}
				// A console that starts here finds the breach.
				l.fx.srv.cfg.Releases = store
				fresh := &Server{cfg: Config{Releases: l.fx.rel}}
				waitDone(t, fresh.StartHostsCheck(context.Background(), context.Background()), "the next start's check")
				if st := modeOf(t, l); st.Mode != provision.HostsModeInvalidated || st.Reason != msgHostsPageUncovered(d.key) {
					t.Fatalf("state after the next start = %+v, want invalidated for %s", st, d.key)
				}
			})
		}
	}
}

// Once the check has passed, a deletion asks the history nothing.
func TestDeletionAfterTheCheckRequestsNothing(t *testing.T) {
	l := newLifetimesFx(t)
	putHistoryRecord(t, l, lostHost, "")
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive}) // as if passed
	c := &checkCounter{Store: l.fx.srv.cfg.Releases, n: map[string]int{}}
	l.fx.srv.cfg.Releases = c
	if err := l.fx.srv.beginRecordDeletion(context.Background(), "bab", ltApp); err != nil {
		t.Fatal(err)
	}
	if got := c.counts(); len(got) != 0 {
		t.Fatalf("requests = %v, want none", got)
	}
}

// TestMoveOutOfSightWaitsForTheCheck: a move into a region this console
// cannot see rests on the history alone, so it waits until the history has
// passed its start-up check, and nothing is written until then.
func TestMoveOutOfSightWaitsForTheCheck(t *testing.T) {
	pend := func(srv *Server, verified bool) {
		srv.hosts.mu.Lock()
		srv.hosts.verified = verified
		srv.hosts.mu.Unlock()
	}
	for _, path := range []string{"", "/stage"} {
		t.Run("offline door"+path, func(t *testing.T) {
			w := newOfflineWorld(t, oneEach...)
			w.fx.srv.cfg.HibernateBucket, w.fx.srv.cfg.Region = "data-ie", "ie"
			forceHostsState(t, w.fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:ie", "region:uk"}})
			pend(w.fx.srv, false)
			w.refused(http.MethodPost, path, `{"region":"uk"}`, http.StatusServiceUnavailable, msgTransferUnreadable(moveWhat(offlineHost, "uk"), "uk"))
			pend(w.fx.srv, true)
			if code, out := w.req(http.MethodPost, path, `{"region":"uk"}`); code != http.StatusAccepted {
				t.Fatalf("POST %s once the check passed = %d %s, want 202", path, code, out)
			}
		})
	}
	t.Run("legacy door", func(t *testing.T) {
		fx, moveURL := legacyMoveFixture(t, "code-move-while-pending")
		activeHistory(t, fx)
		pend(fx.srv, false)
		code, _, out := rawReq(t, http.MethodPost, moveURL, fx.token, `{"region":"uk"}`)
		if want := msgTransferUnreadable(moveWhat("acme.go.tito.io", "uk"), "uk"); code != http.StatusServiceUnavailable || errorText(out) != want {
			t.Fatalf("move = %d %s, want 503 %q", code, out, want)
		}
		noMoveOnRecord(t, fx)
	})
}

func holdMode(op, key string) bool { return op == "get" && key == provision.HostsModeKey }

// TestSlowModeReadHoldsUpNobodyElse: while one caller's read of the mode
// gets no answer, another caller still keeps its own deadline, and one that
// needs no read takes the lock at once.
func TestSlowModeReadHoldsUpNobodyElse(t *testing.T) {
	l := newLifetimesFx(t)
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	h := newHoldStore(l.fx.srv.cfg.Releases, holdMode)
	l.fx.srv.cfg.Releases = h
	l.fx.srv.hosts.reset()
	first := make(chan error, 1)
	go func() {
		_, err := l.fx.srv.hostsMode(context.Background())
		first <- err
	}()
	<-h.entered
	answered := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, err := l.fx.srv.hostsMode(ctx)
		l.fx.srv.hostsCached()
		answered <- err
	}()
	select {
	case err := <-answered:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the second caller = %v, want its own deadline", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the second caller waited on the first one's request")
	}
	close(h.release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

// TestModeReadBeforeAForgetIsNotHeld: the state is dropped when a write of
// it may or may not have landed. A read begun before that may hold what the
// store held before the write, so it is made again.
func TestModeReadBeforeAForgetIsNotHeld(t *testing.T) {
	l := newLifetimesFx(t)
	ctx := context.Background()
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	inner := l.fx.srv.cfg.Releases
	after := newHoldStore(inner, holdMode)
	l.fx.srv.cfg.Releases = readThenHold{after}
	l.fx.srv.hosts.reset()
	got := make(chan provision.HostsState, 1)
	go func() {
		st, _ := l.fx.srv.hostsState(ctx)
		got <- st
	}()
	<-after.entered // the old state is read, and its answer held up
	st, etag, err := provision.ReadHostsState(ctx, inner)
	if err != nil {
		t.Fatal(err)
	}
	st.Examined = []string{"fleet:new"}
	if _, err := provision.WriteHostsState(ctx, inner, st, etag); err != nil {
		t.Fatal(err)
	}
	l.fx.srv.hosts.reset()
	close(after.release)
	if st := <-got; !slices.Equal(st.Examined, []string{"fleet:new"}) {
		t.Fatalf("state = %+v, want the one written before the state was dropped", st)
	}
}

// TestModeReadBeforeAnUnknownAdmissionIsNotHeld: the managed fleets' write
// of the mode may land and still answer an error. A first read begun before
// it is made again, as after a drop.
func TestModeReadBeforeAnUnknownAdmissionIsNotHeld(t *testing.T) {
	s, _ := managedPreparationFixture(t)
	ctx := context.Background()
	setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeActive})
	inner := s.cfg.Releases
	after := newHoldStore(inner, holdMode)
	s.cfg.Releases = readThenHold{after}
	got := make(chan provision.HostsState, 1)
	go func() {
		st, _ := s.hostsState(ctx)
		got <- st
	}()
	<-after.entered
	s.cfg.Releases = landsUnsaid{inner}
	if err := s.admitManagedHistory(ctx, registry.Fleet{Name: "production", Managed: true, Bucket: "b"}, ""); !errors.Is(err, errManagedHistoryUnavailable) {
		t.Fatalf("admission = %v, want unavailable", err)
	}
	close(after.release)
	if st := <-got; !slices.Contains(st.Examined, "fleet:production") {
		t.Fatalf("state = %+v, want the one the admission wrote", st)
	}
}

// landsUnsaid writes the mode and answers an error.
type landsUnsaid struct{ release.Store }

func (l landsUnsaid) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := l.Store.Put(ctx, key, body, ifMatch)
	if err == nil && key == provision.HostsModeKey {
		return "", errNoAnswer
	}
	return etag, err
}

// readThenHold reads first and holds the answer up after.
type readThenHold struct{ *holdStore }

func (r readThenHold) Get(ctx context.Context, key string) ([]byte, string, error) {
	raw, etag, err := r.holdStore.Store.Get(ctx, key)
	if werr := r.holdStore.wait(ctx, "get", key); werr != nil {
		return nil, "", werr
	}
	return raw, etag, err
}

// storeDeletes are the calls that delete objects from a store, or write a
// record's tombstone, as the console's source names them.
var storeDeletes = map[string]storeDelete{
	"Delete": {key: 1}, "DeleteIfMatch": {key: 1}, "DeleteIfMatchIndexed": {key: 1}, "DeleteRevision": {key: 1},
	"PurgeApp": {app: 3}, "PurgeAppExcept": {app: 3}, "PurgeAppIfTrashedAt": {app: 3}, "RetirePurgeHosts": {app: 1},
	"DeleteKeys": {}, "DeleteVersion": {}, "DeleteVersions": {}, "DeletePurgeSweep": {}, "Retire": {}, "RetireRecord": {},
	"DeleteRecord": {}, "DeleteSidecarRecord": {}, "TombstoneBody": {}}

// storeDelete is where such a call names what it deletes: key is the
// argument that is one object's key (a package function takes the store
// before it), app the account of a whole app's, with the app after it. One
// with neither names its record in some other way.
type storeDelete struct{ key, app int }

// recordsKept are the store deletes no beginRecordDeletion admits, each
// with the reason none is owed, as "<function>: <call>". Each covers one
// call, or as many as recordsKeptTimes says.
var recordsKept = map[string]string{
	"fleetSeedTransition: s.cfg.Releases.Delete(ctx, key)":                                                           "a seed's snapshot",
	"offlineReleaseLock: release.DeleteIfMatch(ctx, s.cfg.Releases, moves.OfflineActiveKey, etag)":                   "the offline move lock",
	"deleteGrant: s.cfg.Releases.Delete(ctx, interactive.GrantKey(sess.acct, sess.app, sess.id))":                    "an interactive grant",
	"auditRunEnd: s.cfg.Releases.Delete(ctx, runs.AuditedKey(acct.Sqid, app, id))":                                   "a run's audit marker",
	"deleteRetiredCanary: release.DeleteIfMatch(ctx, s.cfg.Releases, c.key, c.etag)":                                 "a canary's channel pointer",
	"DeleteRecord: w.raw.DeleteRecord(ctx, r)":                                                                       "a DNS record",
	"DeleteRecord: p.raw.DeleteRecord(ctx, record)":                                                                  "a DNS record",
	"Resume: hostops.DeletePurgeSweep(ctx, s.cfg.Releases, w, p.Versions, p.ControlBucket, account, app, id, appID)": "refuses a record version it cannot prove retired (retiredRecordVersion); RetirePurgeHosts retired it, begun",
	"Resume: release.DeleteIfMatch(ctx, s.cfg.Releases, j.Tombstone.Key, j.Tombstone.ETag)":                          "the app's trash marker",
	"retireDomains: release.DeleteIfMatch(ctx, p.Controller.Store, captured.Key, captured.ETag)":                     "domain claims: refuses any other key",
	"restoreClaimApp: release.DeleteIfMatch(pctx, s.cfg.Releases, release.AppTombstoneKey(acct.Sqid, app), etag)":    "the app's trash marker",
	"advanceClaimRetire: c.Retire(ctx, ref.Host, claimOp.ID)":                                                        "a record: its one caller, retireClaimHostRecord, begins the deletion",
	"releaseClaimRetireMarkers: release.DeleteIfMatch(ctx, s.cfg.Releases, key, etag)":                               "a sidecar's wake marker and the domain claim",
	"deleteLegacySidecarWake: s.cfg.Releases.Delete(ctx, release.SidecarWakeKey(account, app, name))":                "a sidecar's wake marker",
	"DeleteIfMatch: release.DeleteIfMatch(ctx, s.data, key, etag)":                                                   "claimEffectStore's, given to objstore.RevertIn alone: an app's object-store declaration",
	"finishDemoClaimAbort: release.PurgeAppExcept(ctx, s.cfg.Releases, s.cfg.ReleasePub, op.Target.Sqid, op.Target.App, at, time.Now(), func(key string) bool { return provision.IsRecordKey(key) })": "keeps every record key",
	"retireDemoLocked: s.cfg.Releases.Delete(ctx, key)":                                              "demoStrayPath keys alone: analytics, logs, errors",
	"retireDemoLocked: s.cfg.Releases.Delete(ctx, release.AppTombstoneKey(d.AccountSqid, d.App))":    "the app's trash marker",
	"sweepDemoStrays: s.cfg.Releases.Delete(ctx, key)":                                               "demoStrayPath keys alone: analytics, logs, errors",
	"writeStatus: f.store.Delete(ctx, geoip.FeedKey)":                                                "the geoip feed's status",
	"clearFeedStatus: s.Delete(ctx, geoip.FeedKey)":                                                  "the geoip feed's status",
	"Off: p.store.Delete(ctx, geoip.PointerKey)":                                                     "the geoip pointer",
	"sweepLocked: p.store.Delete(ctx, k)":                                                            "geoip databases",
	"finishManagedCleanup: s.cfg.Releases.Delete(call, managedReadyKey(b))":                          "a managed box's ready marker",
	"mediaStoreRetire: s.mediaJobs().Retire(ctx, mediajobs.Scope{Account: acct, App: app}, s.now())": "media jobs",
	"mediaAccountRetire: s.mediaJobs().Retire(ctx, mediajobs.Scope{Account: acct}, s.now())":         "media jobs",
	"retireReapedMedia: jobs.Retire(ctx, mediajobs.Scope{Account: sqid}, time.Now())":                "media jobs",
	"clearPlanState: s.cfg.Releases.Delete(ctx, plans.LimitsKey(acct.Sqid))":                         "the account's limits",
	"sweepOrphanGrants: s.cfg.Releases.Delete(ctx, o.Key)":                                           "interactive grants",
	"finishSeedOnce: snapshots.Delete(ctx, snapshot)":                                                "the seed's snapshot",
	"deleteSeedReplica: s.cfg.SeedData.Delete(ctx, key)":                                             "the seed's replica, in the data bucket",
	"seedsPass: o.store.Delete(ctx, o.key)":                                                          "seed snapshots",
	"clearAppPolicy: apppolicy.Delete(ctx, s.cfg.Releases, acct.Sqid, app)":                          "the app's policy",
	"writeImageKeyState: release.DeleteIfMatch(ctx, s, key, etag)":                                   "the app's image key state",
}

// recordsKeptTimes are the calls written more than once in a function.
var recordsKeptTimes = map[string]int{
	"releaseClaimRetireMarkers: release.DeleteIfMatch(ctx, s.cfg.Releases, key, etag)": 2,
}

// TestEveryRecordDeletionBegins: every delete from a store in the console is
// admitted by a beginRecordDeletion on its own path, for its own key, whose
// refusal stops it, or is in recordsKept. The fixtures' witness
// (deletion_evidence_test.go) sees the deletes the tests make; this sees the
// ones no test makes.
func TestEveryRecordDeletionBegins(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]int{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			for _, call := range unadmittedDeletes(fn.Body) {
				site := fn.Name.Name + ": " + call
				if recordsKept[site] == "" {
					t.Errorf("%s: no beginRecordDeletion admits %q; begin the deletion, or list it in recordsKept if it deletes no record", name, site)
				}
				found[site]++
			}
		}
	}
	for _, site := range slices.Sorted(maps.Keys(recordsKept)) {
		if want := max(1, recordsKeptTimes[site]); found[site] != want {
			t.Errorf("recordsKept lists %q for %d call(s), found %d unadmitted", site, want, found[site])
		}
	}
}

// unadmittedDeletes are body's store deletes that no beginRecordDeletion
// admits. One admits what comes after
//
//	if err := s.beginRecordDeletion(...); err != nil { ...; return ... }
//
// in the same block, and what is inside
//
//	if err := s.beginRecordDeletion(...); err == nil { ... }
//
// when it names no key, or the key deleted, or the list the key ranges over.
// A whole app's deletion is admitted only by one that names that app and no
// key.
func unadmittedDeletes(body *ast.BlockStmt) (calls []string) {
	var path []ast.Node
	ast.Inspect(body, func(n ast.Node) bool {
		if n == nil {
			path = path[:len(path)-1]
			return true
		}
		path = append(path, n)
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		del, ok := storeDeletes[sel.Sel.Name]
		if !ok || sel.Sel.Name == "Delete" && len(call.Args) < 2 { // a map's
			return true
		}
		key, app := "", ""
		if at := del.key; at > 0 {
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "release" {
				at++
			}
			key = types.ExprString(call.Args[at])
		}
		if at := del.app; at > 0 {
			app = types.ExprString(call.Args[at]) + "/" + types.ExprString(call.Args[at+1])
		}
		if !admitted(path, key, app) {
			var src strings.Builder // whole, a function literal's body too
			if err := printer.Fprint(&src, token.NewFileSet(), call); err != nil {
				panic(err)
			}
			calls = append(calls, strings.Join(strings.Fields(src.String()), " "))
		}
		return true
	})
	return calls
}

// admitted reports whether a beginRecordDeletion admits the delete at the
// end of path (unadmittedDeletes), of key, or of all app has.
func admitted(path []ast.Node, key, app string) bool {
	ranges := map[string]string{} // a range's value: what it ranges over
	for _, n := range path {
		if r, ok := n.(*ast.RangeStmt); ok && r.Value != nil {
			ranges[types.ExprString(r.Value)] = types.ExprString(r.X)
		}
	}
	names := func(of, args []ast.Expr, spread bool) bool {
		if app != "" {
			return len(args) == 0 && types.ExprString(of[0])+"/"+types.ExprString(of[1]) == app
		}
		if len(args) == 0 || key == "" {
			return true
		}
		if spread {
			return ranges[key] == types.ExprString(args[0])
		}
		return slices.ContainsFunc(args, func(a ast.Expr) bool { return types.ExprString(a) == key })
	}
	// begins is the beginRecordDeletion of an if, and how its error is
	// tested.
	begins := func(n ast.Node) (op token.Token, ok bool) {
		s, isIf := n.(*ast.IfStmt)
		if !isIf {
			return 0, false
		}
		as, isAssign := s.Init.(*ast.AssignStmt)
		cond, isCmp := s.Cond.(*ast.BinaryExpr)
		if !isAssign || !isCmp || len(as.Rhs) != 1 || types.ExprString(cond.X) != types.ExprString(as.Lhs[0]) || types.ExprString(cond.Y) != "nil" {
			return 0, false
		}
		call, isCall := as.Rhs[0].(*ast.CallExpr)
		if !isCall {
			return 0, false
		}
		sel, isSel := call.Fun.(*ast.SelectorExpr)
		if !isSel || sel.Sel.Name != "beginRecordDeletion" || !names(call.Args[1:3], call.Args[3:], call.Ellipsis.IsValid()) {
			return 0, false
		}
		return cond.Op, true
	}
	for i, n := range path[:len(path)-1] {
		next := path[i+1]
		if op, ok := begins(n); ok && op == token.EQL && next == n.(*ast.IfStmt).Body {
			return true
		}
		var list []ast.Stmt
		switch n := n.(type) {
		case *ast.BlockStmt:
			list = n.List
		case *ast.CaseClause:
			list = n.Body
		case *ast.CommClause:
			list = n.Body
		}
		for _, s := range list {
			if s == next {
				break
			}
			if op, ok := begins(s); ok && op == token.NEQ {
				body := s.(*ast.IfStmt).Body.List
				if len(body) > 0 {
					if _, stops := body[len(body)-1].(*ast.ReturnStmt); stops {
						return true
					}
				}
			}
		}
	}
	return false
}

// TestUnadmittedDeletes is the guard's own check.
func TestUnadmittedDeletes(t *testing.T) {
	const begin = `if err := s.beginRecordDeletion(ctx, a, b, k); err != nil { return err }; `
	for src, ok := range map[string]bool{
		begin + `return st.Delete(ctx, k)`:                                                                                                     true,
		begin + `return release.DeleteIfMatch(ctx, st, k, etag)`:                                                                               true,
		begin + `if x { return nil } else if err := st.Delete(ctx, k); err != nil { return err }; return nil`:                                  true,
		begin + `return run(func() error { return st.Delete(ctx, k) })`:                                                                        true,
		`if err = s.beginRecordDeletion(ctx, a, b); err == nil { err = release.PurgeApp(ctx, st, pub, a, b, now) }; return err`:                true,
		`if err := s.beginRecordDeletion(ctx, a, b, ks...); err != nil { return err }; for _, k := range ks { st.Delete(ctx, k) }; return nil`: true,

		`return st.Delete(ctx, k)`:                                                                                                 false,
		`s.beginRecordDeletion(ctx, a, b, k); return st.Delete(ctx, k)`:                                                            false,
		`_ = s.beginRecordDeletion(ctx, a, b, k); return st.Delete(ctx, k)`:                                                        false,
		`if err := s.beginRecordDeletion(ctx, a, b, k); err != nil { log.Print(err) }; return st.Delete(ctx, k)`:                   false,
		`if err := s.beginRecordDeletion(ctx, a, b, k); err != nil { return st.Delete(ctx, k) }; return nil`:                       false,
		`if x { if err := s.beginRecordDeletion(ctx, a, b, k); err != nil { return err } }; return st.Delete(ctx, k)`:              false,
		`if err = s.beginRecordDeletion(ctx, a, b); err == nil { log.Print(a) }; return release.PurgeApp(ctx, st, pub, a, b, now)`: false,
		`st.Delete(ctx, k); ` + begin + `return nil`:                                                                               false,
		begin + `return st.Delete(ctx, other)`:                                                                                     false,
		begin + `for _, k2 := range ks { st.Delete(ctx, k2) }; return nil`:                                                         false,
		begin + `return release.PurgeApp(ctx, st, pub, a, b, now)`:                                                                 false,
		`if err := s.beginRecordDeletion(ctx, a, c); err != nil { return err }; return release.PurgeApp(ctx, st, pub, a, b, now)`:  false,
		`raw := provision.TombstoneBody(b); ` + begin + `return put(raw)`:                                                          false,
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\nfunc f() error {\n"+src+"\n}", 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := unadmittedDeletes(f.Decls[0].(*ast.FuncDecl).Body); (len(got) == 0) != ok {
			t.Errorf("%s: unadmitted %q, want it admitted: %v", src, got, ok)
		}
	}
}
