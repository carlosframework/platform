package console

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/usage"
)

// measureLimits offers every measured cap.
func measureLimits() *plans.Limits {
	return &plans.Limits{RunningThings: 3, StorageBytes: 1 << 30, EmailPerDay: 50,
		BandwidthBytesMonth: 10_000_000_000, AwakeHoursMonth: 100}
}

func putStorageDay(t *testing.T, fx *consoleFixture, date string, apps map[string]usage.AppStorage) {
	t.Helper()
	b, _ := json.Marshal(usage.StorageDay{V: 1, Date: date, Apps: apps})
	if _, err := fx.rel.Put(context.Background(), usage.StorageDayKey(date), b, ""); err != nil {
		t.Fatal(err)
	}
}

func TestAccountSendsSumsSendersAndApps(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	today := usage.DayOf(planNow)
	yesterday := usage.DayOf(planNow.AddDate(0, 0, -1))
	for _, e := range []struct{ app, sender, day string }{
		{"blog", "a", today}, {"blog", "b", today}, {"shop", "", today}, {"blog", "a", yesterday},
	} {
		if err := fx.st.RecordMailEvent(ctx, fx.sqid, e.app, e.sender, e.day, "Send"); err != nil {
			t.Fatal(err)
		}
	}
	if err := fx.st.RecordMailEvent(ctx, "zzzzz", "blog", "a", today, "Send"); err != nil {
		t.Fatal(err)
	}
	if n, err := fx.st.AccountSends(ctx, fx.sqid, today); err != nil || n != 3 {
		t.Fatalf("AccountSends today = %d, %v, want 3", n, err)
	}
}

func TestMeasureCapsFromRecordedUsage(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	if err := usage.UpsertStatement(ctx, fx.rel, usage.Statement{V: 1, Account: fx.sqid, Month: capPeriod(capBandwidth, planNow),
		Meters: map[string]float64{usage.MeterInstanceHours: 12.7, usage.MeterEgressGB: 1.5}}); err != nil {
		t.Fatal(err)
	}
	putStorageDay(t, fx, usage.DayOf(planNow.AddDate(0, 0, -1)), map[string]usage.AppStorage{
		fx.sqid + "/a": {StoreBytes: 10, StoreProvisioned: true}, fx.sqid + "/b": {StoreBytes: 5, StoreProvisioned: true},
		"zzzzz/x": {StoreBytes: 99, StoreProvisioned: true},
	})
	for i := 0; i < 2; i++ {
		if err := fx.st.RecordMailEvent(ctx, fx.sqid, "blog", "", usage.DayOf(planNow), "Send"); err != nil {
			t.Fatal(err)
		}
	}
	running, err := fx.srv.runningThings(ctx, acct)
	if err != nil {
		t.Fatal(err)
	}
	got, errs := fx.srv.measureCaps(ctx, acct, measureLimits(), planNow)
	if len(errs) != 0 {
		t.Fatalf("errors = %v", errs)
	}
	want := map[capID]int64{capRunningThings: int64(running), capAwakeHours: 12, capBandwidth: 1_500_000_000, capStorage: 15, capEmail: 2}
	for c, w := range want {
		if got[c].Used != w {
			t.Errorf("%s used = %d, want %d", c, got[c].Used, w)
		}
	}
	if got[capStorage].Limit != 1<<30 || got[capAwakeHours].Limit != 100 {
		t.Errorf("limits = %+v", got)
	}
}

func TestMeasureCapsSkipsZeroLimits(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	l := measureLimits()
	l.StorageBytes = 0
	got, errs := fx.srv.measureCaps(context.Background(), acct, l, planNow)
	if _, ok := got[capStorage]; ok {
		t.Error("storage measured with a zero limit")
	}
	if _, ok := errs[capStorage]; ok {
		t.Error("storage errored with a zero limit")
	}
}

func TestMeasureCapsNoStatementIsZero(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	got, errs := fx.srv.measureCaps(context.Background(), acct, measureLimits(), planNow)
	if errs[capAwakeHours] != nil || errs[capBandwidth] != nil {
		t.Fatalf("errors = %v", errs)
	}
	if m, ok := got[capAwakeHours]; !ok || m.Used != 0 {
		t.Errorf("awake hours with no statement = %+v, %v, want measured 0", m, ok)
	}
}

func TestMeasureCapsStorageDayMissingIsAnError(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	got, errs := fx.srv.measureCaps(context.Background(), acct, measureLimits(), planNow)
	if errs[capStorage] == nil {
		t.Error("storage with no day file in 3 days: no error")
	}
	if _, ok := got[capStorage]; ok {
		t.Error("storage measured with no day file")
	}
}

func TestMeasureCapsUnsweptStoreIsAnError(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	putStorageDay(t, fx, usage.DayOf(planNow), map[string]usage.AppStorage{
		fx.sqid + "/a": {StoreBytes: 10, StoreProvisioned: true}, fx.sqid + "/b": {StoreUnswept: true, StoreProvisioned: true},
	})
	if _, errs := fx.srv.measureCaps(context.Background(), acct, measureLimits(), planNow); errs[capStorage] == nil {
		t.Error("an unswept store measured as a known total")
	}
}
