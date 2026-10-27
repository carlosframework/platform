package console

import (
	"context"
	"strings"
	"testing"
	"time"
)

func monthRow(c capID, used, limit int64, at time.Time) capState {
	return evaluateCap(nil, c, used, limit, at)
}

func TestBandwidthThrottleDue(t *testing.T) {
	now := planNow
	if bandwidthThrottleDue(monthRow(capBandwidth, 150, 100, now), now) {
		t.Error("due when over but under 2x")
	}
	if !bandwidthThrottleDue(monthRow(capBandwidth, 200, 100, now), now) {
		t.Error("not due at 2x without notice")
	}
	last := monthRow(capBandwidth, 300, 100, now.AddDate(0, -1, 0))
	if bandwidthThrottleDue(last, now) {
		t.Error("last month's ceiling row due this month")
	}
}

func TestAwakeThrottleDue(t *testing.T) {
	now := planNow
	st := monthRow(capAwakeHours, 200, 100, now.Add(-100*time.Hour))
	if awakeThrottleDue(st, now) {
		t.Error("due at 2x without notice")
	}
	st.NoticeAt = now.Add(-71 * time.Hour)
	if awakeThrottleDue(st, now) {
		t.Error("due with notice 71h old")
	}
	st.NoticeAt = now.Add(-72 * time.Hour)
	if !awakeThrottleDue(st, now) {
		t.Error("not due at 2x with notice 72h old")
	}
}

func throttleFixture(t *testing.T) (*consoleFixture, *Account) {
	t.Helper()
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	if _, err := fx.st.SetAccountPlan(acct.ID, "free", nil, 0, PlanSourceOperator, nil, "r", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	return fx, acct
}

func both(v bool) map[capID]bool { return map[capID]bool{capBandwidth: v, capAwakeHours: v} }

func TestThrottleSetAndCleared(t *testing.T) {
	fx, acct := throttleFixture(t)
	ctx := context.Background()
	states := map[capID]capState{capBandwidth: monthRow(capBandwidth, 200, 100, planNow)}
	if err := fx.srv.convergeThrottle(ctx, acct, states, map[capID]bool{capBandwidth: true}, both(true), planNow); err != nil {
		t.Fatal(err)
	}
	row, _ := fx.st.AccountPlan(acct.ID)
	if row.Throttle == nil || !row.Throttle.Bandwidth || row.Throttle.Awake || !row.Throttle.Until.Equal(graceEnd(capBandwidth, planNow)) {
		t.Fatalf("throttle = %+v", row.Throttle)
	}
	under := map[capID]capState{capBandwidth: monthRow(capBandwidth, 50, 100, planNow)}
	if err := fx.srv.convergeThrottle(ctx, acct, under, map[capID]bool{capBandwidth: true}, both(true), planNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if row, _ := fx.st.AccountPlan(acct.ID); row.Throttle != nil {
		t.Fatalf("throttle after falling under = %+v", row.Throttle)
	}
	events, _ := fx.st.Events(acct.ID, "", 20)
	var actions []string
	for _, e := range events {
		actions = append(actions, e.Action)
	}
	joined := strings.Join(actions, ",")
	if !strings.Contains(joined, "plan.throttled") || !strings.Contains(joined, "plan.unthrottled") {
		t.Errorf("audit = %v, want plan.throttled and plan.unthrottled", actions)
	}
}

func TestThrottleUnchangedWhenUnmeasured(t *testing.T) {
	fx, acct := throttleFixture(t)
	ctx := context.Background()
	states := map[capID]capState{capBandwidth: monthRow(capBandwidth, 200, 100, planNow)}
	if err := fx.srv.convergeThrottle(ctx, acct, states, map[capID]bool{capBandwidth: true}, both(true), planNow); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.convergeThrottle(ctx, acct, map[capID]capState{}, both(false), both(true), planNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if row, _ := fx.st.AccountPlan(acct.ID); row.Throttle == nil || !row.Throttle.Bandwidth {
		t.Fatalf("an unmeasured pass changed the throttle: %+v", row.Throttle)
	}
	// A plan without the cap clears it.
	if err := fx.srv.convergeThrottle(ctx, acct, map[capID]capState{}, both(false), both(false), planNow.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if row, _ := fx.st.AccountPlan(acct.ID); row.Throttle != nil {
		t.Fatalf("a plan without the caps kept the throttle: %+v", row.Throttle)
	}
}

func TestThrottleWithoutACatalogUnchanged(t *testing.T) {
	fx, acct := throttleFixture(t)
	fx.srv.cfg.PlanCatalog = nil
	states := map[capID]capState{capBandwidth: monthRow(capBandwidth, 200, 100, planNow)}
	if err := fx.srv.convergeThrottle(context.Background(), acct, states, map[capID]bool{capBandwidth: true}, both(true), planNow); err != nil {
		t.Fatal(err)
	}
	if row, _ := fx.st.AccountPlan(acct.ID); row.Throttle != nil {
		t.Fatal("throttled with plans off")
	}
}
