package console

import (
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

func TestDemoClaimAccountRaceOrdinaryCreate(t *testing.T) {
	s, _, token := claimTestServer(t)
	s.cfg.PlanCatalog = examplePlanCatalog(t)
	f, _ := claimProved(t, s, token, "shop@example.com")
	a := claimAccount(t, s, 501, f.Person, RoleOwner)
	// Leave only one slot, so the claim and ordinary create cannot both fit.
	for _, app := range []string{"existing", "another"} {
		if _, err := s.store.CreateAppIn(a.ID, app, f.Person, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if _, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{}); err != nil && !isPlanCap(err) {
			t.Error(err)
		}
	}()
	go func() {
		defer wg.Done()
		defer s.planLock(a)()
		if err := s.checkCreateApp(t.Context(), a, "ordinary"); err == nil {
			if _, err := s.store.CreateAppIn(a.ID, "ordinary", f.Person, time.Now()); err != nil {
				t.Error(err)
			}
		}
	}()
	wg.Wait()
	if n, err := s.runningThings(t.Context(), a); err != nil || n != 3 {
		t.Fatalf("overbooked or underfilled %d %v", n, err)
	}
}

// A claim brings an app and its instance, which take one place: it fits
// where one is left, and then none is.
func TestDemoClaimFitsInTheLastPlace(t *testing.T) {
	s, _, token := claimTestServer(t)
	s.cfg.PlanCatalog = examplePlanCatalog(t)
	f, _ := claimProved(t, s, token, "shop@example.com")
	a := claimAccount(t, s, 501, f.Person, RoleOwner)
	for _, app := range []string{"one", "two"} {
		if _, err := s.store.CreateAppIn(a.ID, app, f.Person, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{}); err != nil {
		t.Fatalf("a claim with one place left: %v", err)
	}
	if err := s.checkCreateApp(t.Context(), a, "four"); !isPlanCap(err) {
		t.Fatalf("a fourth app beside the claim: %v, want a plan cap", err)
	}
}

func TestDemoClaimReservationCaps(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(map[bool]string{true: "plansOn", false: "plansOff"}[on], func(t *testing.T) {
			s, _, token := claimTestServer(t)
			if on {
				s.cfg.PlanCatalog = examplePlanCatalog(t)
			}
			f, _ := claimProved(t, s, token, "shop@example.com")
			a := claimAccount(t, s, 501, f.Person, RoleOwner)
			for _, app := range []string{"one", "two", "three"} {
				if _, err := s.store.CreateAppIn(a.ID, app, f.Person, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			op, err := s.reserveDemoClaim(t.Context(), f, a, regionReq{})
			if on {
				if !isPlanCap(err) {
					t.Fatalf("cap: %v", err)
				}
				if _, err := s.store.LookupDemoClaim(t.Context(), token); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.cfg.Releases.Put(t.Context(), provision.RecordKey(a.Sqid, op.Target.App, op.Target.Host), []byte(`{}`), ""); err != nil {
				t.Fatal(err)
			}
			if n, err := s.runningThings(t.Context(), a); err != nil || n != 4 {
				t.Fatalf("record double count %d %v", n, err)
			}
			if _, err := s.store.db.Exec(`UPDATE apps SET deleted_at=1 WHERE account_id=? AND app=?`, a.ID, op.Target.App); err != nil {
				t.Fatal(err)
			}
			if n, err := s.runningThings(t.Context(), a); err != nil || n != 4 {
				t.Fatalf("lost reservation on partial cleanup %d %v", n, err)
			}
		})
	}
}

func TestDemoClaimAccountsFreeAccountAllowance(t *testing.T) {
	s, _, token := claimTestServer(t)
	s.cfg.PlanCatalog = examplePlanCatalog(t)
	f, _ := claimProved(t, s, token, "shop@example.com")
	a, _, err := s.chooseDemoClaimAccount(t.Context(), f, "")
	if err != nil {
		t.Fatal(err)
	}
	if !isPlanCap(s.checkNewFreeAccount(f.Person)) {
		t.Fatal("personal account did not consume ordinary free allowance")
	}
	again, _, err := s.chooseDemoClaimAccount(t.Context(), f, "")
	if err != nil || again.ID != a.ID {
		t.Fatalf("selected another free account: %v %v", again, err)
	}
	// A refused exact choice cannot become an instruction to mint another account.
	if _, _, err := s.chooseDemoClaimAccount(t.Context(), f, "missing"); err == nil {
		t.Fatal("foreign selection accepted")
	}
	accounts, err := s.store.AccountsFor(f.Person)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("extra allowance: %v %v", accounts, err)
	}
	if _, err := s.store.LookupDemoClaim(t.Context(), token); err != nil {
		t.Fatal("selection refusal consumed source", err)
	}
}
