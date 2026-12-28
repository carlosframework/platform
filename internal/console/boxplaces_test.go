package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/billing/billingtest"
)

// newPlaceFixture is a boxFixture that can reserve managed boxes.
func newPlaceFixture(t *testing.T) *boxFixture {
	t.Helper()
	o := newBoxFixture(t)
	o.placeable(t.TempDir())
	return o
}

func (o *boxFixture) placeable(dir string) {
	o.srv.cfg.ManagedDeployment, o.srv.cfg.AlertSealKeyPath = "test", filepath.Join(dir, "seal")
}

func placeRequest(id, fleet, account, size string, boxes int) managedRequest {
	return managedRequest{RequestID: fmt.Sprintf("%-22s", id), Account: account, Fleet: fleet, Kind: "create", Region: "eu-west-1", Size: size, Boxes: boxes, CreatedBy: "member"}
}

func (o *boxFixture) reserve(id, fleet, size string, boxes int) error {
	r := placeRequest(id, fleet, o.acct.Sqid, size, boxes)
	r.RequestID = strings.ReplaceAll(r.RequestID, " ", "_")
	_, _, _, err := o.srv.reserveManagedFleet(context.Background(), r)
	return err
}

// wantNoPlace is the place refusal, having written nothing.
func (o *boxFixture) wantNoPlace(t *testing.T, err error, status int) {
	t.Helper()
	var r *managedStoreError
	if !errors.As(err, &r) || r.Status != status || (status == 409) != (r.Code == managedRefusalPlaceCode) {
		t.Fatalf("err = %#v, want a place refusal with %d", err, status)
	}
}

func (o *boxFixture) count(t *testing.T, table string) int {
	t.Helper()
	return preflightCount(t, o.st, "SELECT count(*) FROM "+table)
}

// setBox edits the stored launch of one box, as the worker would.
func (o *boxFixture) setBox(t *testing.T, fleet, label, state, field, value string) {
	t.Helper()
	res, err := o.st.db.Exec(`UPDATE managed_boxes SET state=?, launch=json_set(launch,'$.State',?,?,json(?)) WHERE fleet=? AND label=?`, state, state, field, value, fleet, label)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("%s/%s: %d rows", fleet, label, n)
	}
}

func TestReserveNeedsAPlace(t *testing.T) {
	o := newPlaceFixture(t)
	o.wantNoPlace(t, o.reserve("none", "first", "small", 1), 409)
	if o.count(t, "managed_ops")+o.count(t, "managed_boxes") != 0 {
		t.Fatal("a refusal wrote something")
	}
	o.owned(t, 2)
	o.wantNoPlace(t, o.reserve("size", "first", "large", 1), 409)
	o.wantNoPlace(t, o.reserve("many", "first", "small", 3), 409)
	if err := o.reserve("fits", "first", "small", 2); err != nil {
		t.Fatal(err)
	}
	o.wantNoPlace(t, o.reserve("more", "second", "small", 1), 409)

	// A replay asks the provider nothing, and is still the same request
	// when the places have changed.
	o.reset()
	if err := o.reserve("fits", "first", "small", 2); err != nil || len(o.counts()) != 0 {
		t.Fatalf("replay: %v, requests %v", err, o.counts())
	}

	if _, err := o.st.db.Exec(`UPDATE managed_ops SET state='done'`); err != nil {
		t.Fatal(err)
	}
	// A box being removed keeps its place until it is gone.
	o.setBox(t, "first", "box-1", "terminating", "$.x", "1")
	o.wantNoPlace(t, o.reserve("going", "second", "small", 1), 409)
	o.setBox(t, "first", "box-1", "terminated", "$.x", "1")
	if err := o.reserve("gone", "second", "small", 1); err != nil {
		t.Fatal(err)
	}
	// So does a lost one until the loss is confirmed.
	o.setBox(t, "first", "box-2", "ready", "$.lost", `{"evidence":"not_found"}`)
	o.wantNoPlace(t, o.reserve("lost", "third", "small", 1), 409)
	o.setBox(t, "first", "box-2", "ready", "$.lost", `{"evidence":"not_found","confirmed_at":"2027-01-01T00:00:00Z"}`)
	if err := o.reserve("sure", "third", "small", 1); err != nil {
		t.Fatal(err)
	}
	// An operation that has made no box yet holds its places too.
	if _, err := o.st.db.Exec(`DELETE FROM managed_boxes WHERE fleet='third'`); err != nil {
		t.Fatal(err)
	}
	o.wantNoPlace(t, o.reserve("wait", "fourth", "small", 1), 409)
}

// While a renewal is retried the way out is paying it, not buying more.
func TestReserveWhileThePaymentIsRetried(t *testing.T) {
	o := newPlaceFixture(t)
	sub := o.owned(t, 1)
	o.editSub(sub, func(s *billing.Subscription) { s.ProviderStatus, s.PeriodPaid, s.Collecting = "past_due", false, true })
	err := o.reserve("late", "first", "small", 1)
	o.wantNoPlace(t, err, 409)
	if want := fmt.Sprintf(msgManagedPlacesRetrying, o.srv.cfg.Origin+billingPagePath(o.acct.Sqid)); !strings.Contains(err.Error(), want) {
		t.Fatalf("refusal = %q, want %q", err, want)
	}
}

func TestTwoReservationsShareNoPlace(t *testing.T) {
	o := newPlaceFixture(t)
	o.owned(t, 1)
	errs := make([]error, 4)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = o.reserve(fmt.Sprintf("r%d", i), fmt.Sprintf("fleet%d", i), "small", 1) })
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		if err == nil {
			won++
			continue
		}
		o.wantNoPlace(t, err, 409)
	}
	if won != 1 || o.count(t, "managed_boxes") != 1 {
		t.Fatalf("%d reservations and %d boxes for one place", won, o.count(t, "managed_boxes"))
	}
}

func TestPlacesFollowTheMoney(t *testing.T) {
	for _, tc := range []struct {
		name   string
		edit   func(o *boxFixture, sub string)
		status int
	}{
		{"paid", func(*boxFixture, string) {}, 0},
		{"set to stop", func(o *boxFixture, sub string) {
			o.editSub(sub, func(s *billing.Subscription) { s.CancelAtPeriodEnd = true })
		}, 0},
		{"past due", func(o *boxFixture, sub string) {
			o.editSub(sub, func(s *billing.Subscription) { s.ProviderStatus, s.PeriodPaid = "past_due", false })
		}, 409},
		{"ended", func(o *boxFixture, sub string) {
			o.editSub(sub, func(s *billing.Subscription) {
				s.ProviderStatus, s.State, s.Live, s.Billable, s.PeriodPaid = "canceled", billing.StateEnded, false, false, false
			})
		}, 409},
		{"a price nobody knows", func(o *boxFixture, sub string) {
			o.editSub(sub, func(s *billing.Subscription) { s.Items[0].PriceID = "price_other" })
		}, 409},
		{"fewer at the provider", func(o *boxFixture, sub string) {
			o.editSub(sub, func(s *billing.Subscription) { s.Items[0].Quantity = 1 })
		}, 409},
		{"another account's, and past due", func(o *boxFixture, sub string) {
			o.editSub(sub, func(s *billing.Subscription) {
				s.Account, s.ProviderStatus, s.PeriodPaid = "someone", "past_due", false
			})
		}, 503},
		{"prices nobody confirmed", func(o *boxFixture, _ string) {
			o.srv.billing.boxesReady.Store(false)
			o.fake.BoxCheckErr = errors.New("small and large are swapped")
		}, 503},
		{"prices confirmed just now", func(o *boxFixture, _ string) { o.srv.billing.boxesReady.Store(false) }, 0},
		{"the provider is down", func(o *boxFixture, _ string) { o.failNext("LiveSubscriptions", 1) }, 503},
		{"not ready", func(o *boxFixture, _ string) { o.srv.billing.ready.Store(false) }, 503},
		{"broken prices", func(o *boxFixture, _ string) { o.srv.billing.cfg.Boxes, o.srv.billing.cfg.BoxesBroken = nil, true }, 503},
		{"sales off", func(o *boxFixture, _ string) { o.srv.billing.cfg.Boxes.Sell = false }, 0},
		{"never sold here", func(o *boxFixture, _ string) { o.srv.billing.cfg.Boxes = nil }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newPlaceFixture(t)
			tc.edit(o, o.owned(t, 2))
			err := o.reserve("one", "first", "small", 2)
			if tc.status == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			o.wantNoPlace(t, err, tc.status)
			if o.count(t, "managed_ops")+o.count(t, "managed_boxes") != 0 {
				t.Fatal("a refusal wrote something")
			}
		})
	}
	t.Run("a plan that ended unheard", func(t *testing.T) {
		o := newPlaceFixture(t)
		o.owned(t, 2)
		o.endPlanUnheard()
		var r *managedStoreError
		if err := o.reserve("one", "first", "small", 1); !errors.As(err, &r) || r.Status != 409 || r.Code != "cap" || o.count(t, "managed_ops") != 0 {
			t.Fatalf("err = %#v", err)
		}
	})
	t.Run("the same, where every plan has fleets", func(t *testing.T) {
		o := newPlaceFixture(t)
		o.owned(t, 2)
		for name, p := range o.srv.cfg.PlanCatalog.Plans {
			p.Limits.Fleets = true
			o.srv.cfg.PlanCatalog.Plans[name] = p
		}
		o.endPlanUnheard()
		var r *managedStoreError
		if err := o.reserve("one", "first", "small", 1); !errors.As(err, &r) || r.Status != 409 || r.Code != "cap" || o.count(t, "managed_ops") != 0 {
			t.Fatalf("err = %#v", err)
		}
	})
	t.Run("a plan that names another account and ended", func(t *testing.T) {
		o := newPlaceFixture(t)
		o.owned(t, 2)
		o.endPlanUnheard()
		o.editSub("sub_1", func(s *billing.Subscription) { s.Account = "someone" })
		o.wantNoPlace(t, o.reserve("one", "first", "small", 1), 503)
	})
	t.Run("an account another platform runs", func(t *testing.T) {
		o := newPlaceFixture(t)
		if _, err := o.st.db.Exec(`UPDATE accounts SET platform = 'other' WHERE id = ?`, o.acct.ID); err != nil {
			t.Fatal(err)
		}
		if err := o.reserve("one", "first", "small", 1); err == nil {
			t.Fatal("a linked account got a box for nothing")
		}
	})
}

// TestPlacesInvariant walks purchases, payments, lost answers, restores and
// boxes in random order. After every step no box was reserved beyond what
// the provider says is paid, there is at most one box subscription, and
// every charge moved the number of boxes once.
func TestPlacesInvariant(t *testing.T) {
	for seed := range int64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			o := newPlaceFixture(t)
			dir := t.TempDir()
			o.placeable(dir)
			o.snap.Config.AccountLimit, o.snap.Config.Ceiling = 6, 8
			o.srv.managed.snapshot = o.snap
			rng := rand.New(rand.NewSource(seed))
			live := func() (sub *billing.Subscription, n int) {
				o.fake.Lock()
				defer o.fake.Unlock()
				for _, s := range o.fake.Subs {
					if s.Role == billing.RoleBoxes && s.Live {
						c := *s
						c.Items = append([]billing.Item(nil), s.Items...)
						sub, n = &c, n+1
					}
				}
				return sub, n
			}
			paid := func() int {
				if s, _ := live(); s != nil && s.PeriodPaid && len(s.Items) == 1 {
					return int(s.Items[0].Quantity)
				}
				return 0
			}
			quantity := func() int64 {
				if s, _ := live(); s != nil {
					return s.Items[0].Quantity
				}
				return 0
			}
			var trail []string
			reserved, bought, raised := 0, 0, 0
			for step := range 150 {
				before, charges := quantity(), o.invoices(billingtest.ReasonUpdate)
				sub, _ := live()
				what := rng.Intn(13)
				trail = append(trail, fmt.Sprint(what))
				switch what {
				case 0, 1: // buy or raise
					n := 1 + rng.Intn(6)
					r, _ := o.buy(t, boxAsk{Size: "small", Places: n, From: int(before), Confirmed: true})
					if r.URL != "" {
						bought++
					}
				case 2: // the same, and something goes wrong
					o.fake.Lock()
					switch rng.Intn(5) {
					case 0:
						o.fake.DeclineHard = 1
					case 1:
						o.fake.FailPayment = 1
					case 2:
						o.fake.LoseNextResponse = true
					case 3:
						o.fake.CrashAfterSend = true
					case 4:
						o.fake.CrashBeforeSend = true
					}
					o.fake.Unlock()
					_, _ = o.buy(t, boxAsk{Size: "small", Places: 1 + rng.Intn(6), From: int(before), Confirmed: true})
					o.fake.Lock()
					o.fake.DeclineHard, o.fake.FailPayment, o.fake.LoseNextResponse, o.fake.CrashAfterSend, o.fake.CrashBeforeSend = 0, 0, false, false, false
					o.fake.Unlock()
				case 3: // the buyer pays an open page, and nobody is told
					o.fake.Lock()
					var open string
					for id, s := range o.fake.Sessions {
						if s.State == billing.CheckoutOpen && s.ExpiresAt.After(o.fake.ProviderClock) {
							open = id
						}
					}
					o.fake.Unlock()
					if open != "" {
						_, _ = o.fake.CompleteCheckout(open)
					}
				case 4: // a webhook arrives
					if sub != nil {
						o.sync(t, sub.ID)
					}
				case 5: // a waiting payment is made or given up
					if sub != nil && sub.PendingUpdate {
						if rng.Intn(2) == 0 {
							_ = o.fake.PayPending(sub.ID)
						} else {
							_ = o.fake.ExpirePending(sub.ID)
						}
					}
				case 6: // the month turns
					if sub != nil {
						_ = o.fake.Renew(sub.ID)
					}
				case 7: // the renewal fails, or is paid after all
					if sub != nil {
						ok := rng.Intn(2) == 0
						o.editSub(sub.ID, func(s *billing.Subscription) {
							s.PeriodPaid, s.ProviderStatus = ok, map[bool]string{true: "active", false: "past_due"}[ok]
						})
					}
				case 8:
					if rng.Intn(3) == 0 {
						_, _ = o.stop(t)
					}
				case 9: // the console restarts on an older database
					if _, err := o.st.db.Exec(`DELETE FROM billing_boxes; DELETE FROM billing_box_checkout_intents; DELETE FROM billing_operations`); err != nil {
						t.Fatal(err)
					}
					o.restart(t)
					o.srv.billing.boxesReady.Store(true)
					o.managed()
					o.placeable(dir)
				case 10, 11: // a fleet
					n := 1 + rng.Intn(3)
					if err := o.reserve(fmt.Sprintf("s%d", step), fmt.Sprintf("fleet%d", step), "small", n); err == nil {
						reserved++
						used, err := managedPlacesUsed(context.Background(), o.st.db, o.acct.Sqid)
						if err != nil || used["small"] > paid() {
							t.Fatalf("step %d: %d boxes for %d paid places (%v), after %s", step, used["small"], paid(), err, strings.Join(trail, " "))
						}
					}
				case 12: // a box goes
					var fleet, label string
					if o.st.db.QueryRow(`SELECT fleet,label FROM managed_boxes WHERE state!='terminated' LIMIT 1`).Scan(&fleet, &label) == nil {
						o.setBox(t, fleet, label, "terminated", "$.x", "1")
					}
				}
				if _, n := live(); n > 1 {
					t.Fatalf("step %d: %d box subscriptions, after %s", step, n, strings.Join(trail, " "))
				}
				if rose, after := o.invoices(billingtest.ReasonUpdate)-charges, quantity(); rose > 1 || rose == 1 && after <= before {
					t.Fatalf("step %d: %d charges took %d places to %d, after %s", step, rose, before, after, strings.Join(trail, " "))
				} else {
					raised += rose
				}
			}
			t.Logf("bought %d, raised %d, reserved %d", bought, raised, reserved)
			if bought == 0 || reserved == 0 {
				t.Error("the walk never bought or never reserved")
			}
		})
	}
}

// The preview refuses what the reservation would, and shows the places.
func TestManagedPlanShowsPlaces(t *testing.T) {
	o := newPlaceFixture(t)
	token := cliToken(t, o.consoleFixture, o.ownerAddr(), "place-login")
	plan := func(boxes int) (int, map[string]any) {
		t.Helper()
		status, out := postJSON(t, o.ts.URL+"/api/cli/fleets/"+o.acct.Name+"/managed-plan",
			json.RawMessage(fmt.Sprintf(`{"name":"first","kind":"create","region":"eu-west-1","size":"small","boxes":%d}`, boxes)), token)
		return status, out
	}
	if status, out := plan(1); status != 409 || out["code"] != managedRefusalPlaceCode {
		t.Fatalf("%d %v", status, out)
	}
	o.owned(t, 2)
	status, out := plan(2)
	if p, _ := out["places"].(map[string]any); status != 200 || p["paid"] != 2.0 || p["used"] != 0.0 || p["size"] != "small" {
		t.Fatalf("%d %v", status, out)
	}
	if err := o.reserve("one", "first", "small", 1); err != nil {
		t.Fatal(err)
	}
	view, err := o.srv.managedFleetView(context.Background(), o.acct.Sqid, "first", nil)
	if err != nil || view.Places == nil || *view.Places != (fleetShowPlaces{Size: "small", Paid: 2, Used: 1}) {
		t.Fatalf("show = %+v %v", view.Places, err)
	}
	o.srv.billing.cfg.Boxes = nil
	if view, err = o.srv.managedFleetView(context.Background(), o.acct.Sqid, "first", nil); err != nil || view.Places != nil {
		t.Fatalf("show with nothing sold = %+v %v", view.Places, err)
	}
}
