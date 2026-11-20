package activator

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/registry"
)

func TestPoolWithdrawalProofIdentity(t *testing.T) {
	base := registry.Route{Host: "shop.example.com", WakeIncarnation: "life", BuildState: `{"known":true,"state":{"last_executed":"v1"},"read_at":"2026-11-06T12:00:00Z"}`}
	refreshed := base
	refreshed.BuildState = strings.Replace(base.BuildState, "12:00:00", "12:00:05", 1)
	if !samePoolWithdrawalRoute(base, refreshed) {
		t.Fatal("refresh timestamp invalidated proof")
	}
	for _, state := range []string{
		strings.Replace(refreshed.BuildState, `"v1"`, `"v2"`, 1),
		strings.Replace(refreshed.BuildState, `"known":true`, `"known":false`, 1),
		strings.Replace(refreshed.BuildState, `"known":true`, `"known":true,"read_err":"unavailable"`, 1),
		strings.Replace(refreshed.BuildState, `"known":true`, `"known":true,"future_field":true`, 1),
		`{`, `null`, `[]`, `"state"`, "",
	} {
		changed := refreshed
		changed.BuildState = state
		if samePoolWithdrawalRoute(base, changed) {
			t.Fatalf("changed or malformed build state accepted: %s", state)
		}
	}
	value := reflect.ValueOf(&refreshed).Elem()
	for i := range value.NumField() {
		field := value.Type().Field(i).Name
		if field == "BuildState" {
			continue
		}
		t.Run(field, func(t *testing.T) {
			changed := refreshed
			v := reflect.ValueOf(&changed).Elem().Field(i)
			if v.Kind() == reflect.Struct {
				v = v.Field(0)
			}
			switch v.Kind() {
			case reflect.String:
				v.SetString(v.String() + "changed")
			case reflect.Bool:
				v.SetBool(!v.Bool())
			case reflect.Int, reflect.Int64:
				v.SetInt(v.Int() + 1)
			case reflect.Uint64:
				v.SetUint(v.Uint() + 1)
			default:
				t.Fatalf("uncovered field kind %s", v.Kind())
			}
			if samePoolWithdrawalRoute(base, changed) {
				t.Fatal("changed row reused proof")
			}
		})
	}
}

type withdrawalSyncFailure struct {
	Rep
	haRep
}

func (r withdrawalSyncFailure) Finish(ctx context.Context) (uint64, error) {
	n, err := r.haRep.Finish(ctx)
	return n, errors.Join(err, errors.New("injected sync failure"))
}

func withdrawalFixture(t *testing.T, s *haSvc) registry.Route {
	t.Helper()
	s.a.Routes = s.b.Registry
	s.b.sameBox.flatEvents = noFlatCgroup
	s.b.ServedPools = func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`["other"]`) }
	rt, err := s.b.Registry.Get(s.rt.Host)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := s.b.Cfg.Record(context.Background(), *rt)
	if err != nil {
		t.Fatal(err)
	}
	rt.WakeIncarnation = facts.ID
	return *rt
}

func awaitWithdrawal(t *testing.T, s *haSvc, rt registry.Route, want bool) error {
	t.Helper()
	var err error
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		err = s.a.PreparePoolWithdrawal(context.Background(), rt)
		if err == nil {
			return nil
		}
		s.a.mu.Lock()
		j := s.a.poolWithdrawals[rt.Host]
		finished := j != nil && j.done
		s.a.mu.Unlock()
		if !want && finished && !strings.Contains(err.Error(), "code=stopping") {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return err
}

func TestPoolWithdrawalRequiresCompleteProof(t *testing.T) {
	for _, mode := range []string{"awake", "asleep", "populated", "failed-sync", "failed-publication", "owed", "duties", "record-read", "changed-lifetime", "changed-pool", "restart", "restart-dirty", "successor"} {
		t.Run(mode, func(t *testing.T) {
			s, e := haServiceEntry(t, "shop.example.com")
			if mode != "restart-dirty" {
				original := s
				t.Cleanup(func() {
					original.unit.set(func(u *haUnit) { u.sliceHeld = false; u.slicePop = false })
					original.stopForTest(e)
				})
			}
			facts, err := s.b.Cfg.Record(context.Background(), s.rt)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "asleep" || mode == "restart" || mode == "successor" || mode == "changed-lifetime" || mode == "record-read" {
				s.stopForTest(e)
			}
			switch mode {
			case "populated":
				s.unit.set(func(u *haUnit) { u.sliceHeld = true })
			case "owed":
				s.failMarkerPuts(10)
			case "failed-sync":
				s.a.mu.Lock()
				e.rep = withdrawalSyncFailure{Rep: e.rep, haRep: e.rep.(haRep)}
				s.a.mu.Unlock()
			case "failed-publication":
				s.a.stopFiles(e)
				// A change the stopped publisher never published, so the
				// release's final files publish has a PUT to fail. Without
				// it the test leaned on the publisher not having finished
				// its first publish yet, which a fast box (and a wake that
				// now does its replica work before it returns, #1290)
				// does not give.
				writeFiles(t, s.b, s.rt, map[string]string{"withdrawal.txt": "unpublished"})
				s.fx.FailNextMatching("PUT", 403, func(k string, _ []byte) bool { return strings.Contains(k, "/files/") })
			case "restart", "restart-dirty":
				s = s.restart(t)
			}
			row := withdrawalFixture(t, s)
			if mode == "duties" {
				if err := s.b.Registry.UpsertTimer(registry.Timer{Host: row.Host, Name: "reminder", Kind: "once", Spec: "at 123", NextAt: 123}); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "record-read" {
				s.b.Cfg.Record = func(context.Context, registry.Route) (RecordFacts, error) {
					return RecordFacts{}, errors.New("injected record failure")
				}
			}
			if mode == "changed-lifetime" {
				row.WakeIncarnation = facts.ID + "-old"
			}
			if mode == "changed-pool" {
				row.Pool = "changed"
			}
			if mode == "successor" {
				body, err := hafresh.MarkerBody(99, hafresh.Marker{V: 1, Box: "successor", IID: "i-successor", Lifetime: facts.ID, Clean: true})
				if err != nil {
					t.Fatal(err)
				}
				s.fx.PutLock(s.b.Cfg.hibernatePrefix(row.Host), body)
			}
			writes := lockWrites(t, s.b, s.rt)
			if err := s.a.PreparePoolWithdrawal(context.Background(), row); err == nil {
				t.Fatal("proof returned synchronously before inspection")
			}
			success := mode == "awake" || mode == "asleep" || mode == "restart" || mode == "successor"
			err = awaitWithdrawal(t, s, row, success)
			if (err == nil) != success {
				t.Fatalf("mode=%s err=%v", mode, err)
			}
			if got, _ := s.b.Registry.Get(row.Host); got == nil {
				t.Fatal("preparation deleted registry row")
			}
			if success {
				v := s.lockView(t)
				if v.Lock.Release == nil || !v.Lock.Release.Clean {
					t.Fatalf("no clean release: %+v", v)
				}
				if !s.stoppedFor(e) {
					t.Fatal("release before stop")
				}
				if deleted, err := s.b.Registry.DeleteWithdrawnRoute(context.Background(), row); err != nil || !deleted {
					t.Fatalf("delete after proof: %v %v", deleted, err)
				}
			}
			if mode == "duties" {
				timers, _ := s.b.Registry.TimersFor(row.Host)
				if len(timers) != 1 {
					t.Fatal("pending timer deleted")
				}
			}
			if mode == "successor" && lockWrites(t, s.b, s.rt) != writes {
				t.Fatal("successor lease was written")
			}
			if mode == "populated" {
				s.unit.set(func(u *haUnit) { u.sliceHeld = false; u.slicePop = false })
				s.stopForTest(e)
			}
		})
	}
}

func TestPoolWithdrawalInFlightWake(t *testing.T) {
	s := haService(t, "shop.example.com")
	rt := withdrawalFixture(t, s)
	var cancelled atomic.Bool
	ready := make(chan struct{})
	e := &actEntry{host: rt.Host, route: withdrawalRow(rt), state: actWaking, ready: ready, wakeCancel: func() { cancelled.Store(true) }}
	s.a.mu.Lock()
	s.a.entries[rt.Host] = e
	s.a.mu.Unlock()
	t.Cleanup(func() { s.a.mu.Lock(); delete(s.a.entries, rt.Host); s.a.mu.Unlock(); close(ready) })
	if err := awaitWithdrawal(t, s, rt, false); err == nil {
		t.Fatal("in-flight wake authorized deletion")
	}
	if !cancelled.Load() || !s.a.Fenced(rt.Host) {
		t.Fatal("wake not cancelled and fenced")
	}
	if lockWrites(t, s.b, s.rt) != 0 {
		t.Fatal("withdrawal acquired a lease")
	}
}

func TestPoolWithdrawalNeverHeld(t *testing.T) {
	s := haService(t, "shop.example.com")
	row := withdrawalFixture(t, s)
	if err := awaitWithdrawal(t, s, row, true); err != nil {
		t.Fatal(err)
	}
	if lockWrites(t, s.b, s.rt) != 0 {
		t.Fatal("cleanup acquired a lease")
	}
}

func TestPoolWithdrawalProofSurvivesSuccessor(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	rt := withdrawalFixture(t, s)
	if err := awaitWithdrawal(t, s, rt, true); err != nil {
		t.Fatal(err)
	}
	if !s.stoppedFor(e) {
		t.Fatal("stop incomplete")
	}
	body, _ := hafresh.MarkerBody(99, hafresh.Marker{V: 1, Box: "successor", IID: "i-successor", Lifetime: rt.WakeIncarnation, Clean: true})
	s.fx.PutLock(s.b.Cfg.hibernatePrefix(rt.Host), body)
	writes := lockWrites(t, s.b, s.rt)
	if err := s.a.PreparePoolWithdrawal(context.Background(), rt); err != nil {
		t.Fatal(err)
	}
	if lockWrites(t, s.b, s.rt) != writes {
		t.Fatal("successor lease changed")
	}
}

func TestPoolWithdrawalOrdinaryAndStatic(t *testing.T) {
	for _, kind := range []string{"ordinary", "static", "static-attached"} {
		t.Run(kind, func(t *testing.T) {
			s := haService(t, "shop.example.com")
			if kind == "ordinary" {
				h := haFixOf(s.b)
				h.mu.Lock()
				rec := h.records[s.rt.Host]
				rec.HA = false
				h.records[s.rt.Host] = rec
				h.mu.Unlock()
				if _, err := s.wakeForTest(context.Background()); err != nil {
					t.Fatal(err)
				}
			} else {
				row, err := s.b.Registry.Get(s.rt.Host)
				if err != nil {
					t.Fatal(err)
				}
				row.Kind = "static"
				row.Socket = ""
				row.DBPath = ""
				row.Hibernate = false
				if kind == "static-attached" {
					row.Addr = "127.0.0.1:8080"
				}
				if err := s.b.Registry.Upsert(*row); err != nil {
					t.Fatal(err)
				}
			}
			rt := withdrawalFixture(t, s)
			err := awaitWithdrawal(t, s, rt, kind != "static-attached")
			if (err == nil) != (kind != "static-attached") {
				t.Fatalf("%s: %v", kind, err)
			}
		})
	}
}

type withdrawalLookup func(string) (*registry.Route, error)

func (lookup withdrawalLookup) Get(host string) (*registry.Route, error) { return lookup(host) }

func TestPoolWithdrawalReadsBeforeServiceLock(t *testing.T) {
	s := haService(t, "shop.example.com")
	row := withdrawalFixture(t, s)
	unlocked := false
	s.a.Routes = withdrawalLookup(func(host string) (*registry.Route, error) {
		unlocked = s.a.mu.TryLock()
		if unlocked {
			s.a.mu.Unlock()
		}
		current := withdrawalRow(row)
		current.Pool = "changed"
		return &current, nil
	})
	err := s.a.PreparePoolWithdrawal(t.Context(), row)
	if !unlocked {
		t.Error("registry read held service mutex")
	}
	if err == nil || !strings.Contains(err.Error(), "code=changed") {
		t.Fatalf("changed row accepted: %v", err)
	}
	if len(s.a.poolWithdrawals) != 0 || s.a.Fenced(row.Host) {
		t.Fatal("changed row started withdrawal")
	}
}

func TestPoolWithdrawalLogsProofAttempt(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "error"}[fail], func(t *testing.T) {
			s := haService(t, "shop.example.com")
			row := withdrawalFixture(t, s)
			if fail {
				s.b.StartupSwept = func() bool { return false }
			}
			logs := captureLog(t)
			job := &poolWithdrawal{route: row, owner: "pool-withdrawal/" + row.Host}
			s.a.provePoolWithdrawal(s.b, job)
			if !job.done || (job.err != nil) != fail {
				t.Fatalf("unexpected proof result: %+v", job)
			}
			start := "ha_pool_withdrawal_proof_start host=" + row.Host
			finish := "ha_pool_withdrawal_proof_finish host=" + row.Host + " result=success"
			if fail {
				finish = "ha_pool_withdrawal_proof_finish host=" + row.Host + " result=error error=ha_pool_withdrawal_pending code=startup"
			}
			got := logs.String()
			if strings.Count(got, start) != 1 || strings.Count(got, finish) != 1 || strings.Index(got, start) > strings.Index(got, finish) {
				t.Fatalf("want one start then one finish (%q, %q); got %q", start, finish, got)
			}
		})
	}
}

func TestPoolWithdrawalFenceRetires(t *testing.T) {
	for _, mode := range []string{"deleted", "changed", "eligible", "running", "other-owner"} {
		t.Run(mode, func(t *testing.T) {
			s, e := haServiceEntry(t, "shop.example.com")
			rt := withdrawalFixture(t, s)
			if err := awaitWithdrawal(t, s, rt, true); err != nil {
				t.Fatal(err)
			}
			if !s.stoppedFor(e) {
				t.Fatal("stop incomplete")
			}
			switch mode {
			case "deleted", "running", "other-owner":
				if deleted, err := s.b.Registry.DeleteWithdrawnRoute(t.Context(), rt); err != nil || !deleted {
					t.Fatalf("delete: %v %v", deleted, err)
				}
			case "changed":
				row := withdrawalRow(rt)
				row.Pool = "other"
				if err := s.b.Registry.Upsert(row); err != nil {
					t.Fatal(err)
				}
			case "eligible":
				s.b.ServedPools = eligibleSharedPools
			}
			s.a.mu.Lock()
			if mode == "running" {
				s.a.poolWithdrawals[rt.Host].done = false
			}
			if mode == "other-owner" {
				s.a.fenceOwners[rt.Host] = "another-operation"
			}
			s.a.mu.Unlock()
			s.a.sweepOnce()
			wantFence := mode == "running" || mode == "other-owner"
			if s.a.Fenced(rt.Host) != wantFence {
				t.Fatalf("fenced=%v want %v", s.a.Fenced(rt.Host), wantFence)
			}
			if mode == "deleted" {
				s.b.ServedPools = eligibleSharedPools
				if err := s.b.Registry.Upsert(withdrawalRow(rt)); err != nil {
					t.Fatal(err)
				}
				n, err := s.a.beginRequest(t.Context(), withdrawalRow(rt))
				if err != nil {
					t.Fatalf("re-minted host refused: %v", err)
				}
				if n != nil {
					n()
					s.a.mu.Lock()
					e := s.a.entries[rt.Host]
					s.a.mu.Unlock()
					s.stopForTest(e)
				}
			}
		})
	}
}
