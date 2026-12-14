package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestEdgeDayKeyAndLabels(t *testing.T) {
	if got := EdgeDayKey("box1", "2026-08-11"); got != "usage/edge/box1/days/2026-08-11.json" {
		t.Fatalf("EdgeDayKey = %q", got)
	}
	at := time.Date(2026, 8, 11, 9, 4, 0, 0, time.UTC)
	if got := DayOf(at); got != "2026-08-11" {
		t.Fatalf("DayOf = %q", got)
	}
	if got := MonthOf(at); got != "2026-08" {
		t.Fatalf("MonthOf = %q", got)
	}
	if got := HourLabel(at); got != "09" {
		t.Fatalf("HourLabel = %q", got)
	}
}

func TestUpsertEdgeDayMergesAcrossFlushes(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	at := time.Date(2026, 8, 11, 9, 10, 0, 0, time.UTC)

	d1 := map[string]EdgeRow{
		"a.example.com": {Account: "bab", App: "hello", Requests: 10, BytesOut: 1000},
	}
	if err := UpsertEdgeDay(ctx, s, "box1", at, EdgeFlush{Rows: d1}); err != nil {
		t.Fatal(err)
	}
	// Second flush, same hour: counts must ADD, not replace.
	if err := UpsertEdgeDay(ctx, s, "box1", at.Add(5*time.Minute), EdgeFlush{Rows: d1}); err != nil {
		t.Fatal(err)
	}
	// Third flush, next hour and a second host.
	d2 := map[string]EdgeRow{
		"a.example.com": {Account: "bab", App: "hello", Requests: 1, BytesOut: 50},
		"b.example.com": {Account: "ops", App: "site", Requests: 2, BytesOut: 20},
	}
	if err := UpsertEdgeDay(ctx, s, "box1", at.Add(time.Hour), EdgeFlush{Rows: d2}); err != nil {
		t.Fatal(err)
	}

	raw, _, err := s.Get(ctx, EdgeDayKey("box1", "2026-08-11"))
	if err != nil {
		t.Fatal(err)
	}
	var day EdgeDay
	if err := json.Unmarshal(raw, &day); err != nil {
		t.Fatal(err)
	}
	if day.V != 1 || day.Box != "box1" || day.Date != "2026-08-11" {
		t.Fatalf("header = %+v", day)
	}
	h9 := day.Hours["09"]["a.example.com"]
	if h9.Requests != 20 || h9.BytesOut != 2000 || h9.Account != "bab" || h9.App != "hello" {
		t.Fatalf("hour 09 row = %+v", h9)
	}
	if day.Hours["10"]["b.example.com"].Requests != 2 {
		t.Fatalf("hour 10 = %+v", day.Hours["10"])
	}
}

// The hop counters are an ADDITIVE shape change (the paid-for wire rule):
// every day object already in a production bucket predates them, so one
// written without them must still parse, fold and round-trip — and a
// single-region box, which never sees a hop, must keep writing objects that
// are byte-identical to what it wrote before the fields existed.
func TestEdgeDayHopFieldsAdditive(t *testing.T) {
	// A day object as a pre-ruling binary wrote it: no hop keys at all.
	const old = `{"v":1,"box":"box1","date":"2026-08-24","hours":{"09":{"a.example.com":` +
		`{"account":"bab","app":"hello","requests":10,"bytes_out":1000}}}}`
	var day EdgeDay
	if err := json.Unmarshal([]byte(old), &day); err != nil {
		t.Fatalf("a day object written before the hop fields existed must still parse: %v", err)
	}
	row := day.Hours["09"]["a.example.com"]
	if row.Requests != 10 || row.BytesOut != 1000 || row.HopRequests != 0 || row.HopBytesOut != 0 {
		t.Fatalf("row = %+v, want the old counters and zero hop counters", row)
	}
	// And it folds a hop-bearing delta on top without losing the old counts.
	day.AddFlush("09", EdgeFlush{Rows: map[string]EdgeRow{
		"a.example.com": {Account: "bab", App: "hello", Requests: 3, BytesOut: 300, HopRequests: 2, HopBytesOut: 250},
	}})
	row = day.Hours["09"]["a.example.com"]
	if row.Requests != 13 || row.BytesOut != 1300 || row.HopRequests != 2 || row.HopBytesOut != 250 {
		t.Fatalf("folded row = %+v", row)
	}

	// Round-trip: what a hop-annotating box writes, a hop-annotating box reads.
	raw, err := json.Marshal(day)
	if err != nil {
		t.Fatal(err)
	}
	var back EdgeDay
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.Hours["09"]["a.example.com"]; got != row {
		t.Fatalf("round-tripped row = %+v, want %+v", got, row)
	}

	// omitempty, the single-region promise: a row with no hop traffic writes
	// no hop keys, so a one-box deployment's objects do not change shape.
	plain, err := json.Marshal(EdgeRow{Account: "bab", App: "hello", Requests: 1, BytesOut: 10})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"account":"bab","app":"hello","requests":1,"bytes_out":10}`; string(plain) != want {
		t.Fatalf("hop-free row marshals as %s, want %s — omitempty keeps single-region objects unchanged", plain, want)
	}
}

// The fold accumulates the hop counters across flushes exactly as it does the
// totals — they are counters in the same hour bucket, not a snapshot.
func TestEdgeDayHourFoldSumsHopFields(t *testing.T) {
	var day EdgeDay
	delta := EdgeFlush{Rows: map[string]EdgeRow{
		"a.example.com": {Account: "bab", App: "hello", Requests: 4, BytesOut: 400, HopRequests: 1, HopBytesOut: 100},
	}}
	day.AddFlush("09", delta)
	day.AddFlush("09", delta)
	day.AddFlush("10", delta)

	if got := day.Hours["09"]["a.example.com"]; got.Requests != 8 || got.BytesOut != 800 ||
		got.HopRequests != 2 || got.HopBytesOut != 200 {
		t.Fatalf("hour 09 row = %+v, want two flushes summed", got)
	}
	if got := day.Hours["10"]["a.example.com"]; got.HopRequests != 1 || got.HopBytesOut != 100 {
		t.Fatalf("hour 10 row = %+v, want the third flush in its own bucket", got)
	}
	// The subset invariant, stated where a future reader will meet it: hop
	// bytes live INSIDE bytes_out, so a consumer summing BytesOut has already
	// counted them.
	if got := day.Hours["09"]["a.example.com"]; got.HopBytesOut > got.BytesOut || got.HopRequests > got.Requests {
		t.Fatalf("row = %+v — the hop counters are a subset of the totals, never an addition", got)
	}
}

// TestEdgeRowImageFieldsAreAdditive: a day written before the image counters
// parses, and a row without them writes what it always did.
func TestEdgeRowImageFieldsAreAdditive(t *testing.T) {
	const old = `{"account":"bab","app":"hello","requests":10,"bytes_out":1000}`
	var row EdgeRow
	if err := json.Unmarshal([]byte(old), &row); err != nil {
		t.Fatal(err)
	}
	if want := (EdgeRow{Account: "bab", App: "hello", Requests: 10, BytesOut: 1000}); row != want {
		t.Fatalf("row = %+v, want %+v", row, want)
	}
	if raw, err := json.Marshal(row); err != nil || string(raw) != old {
		t.Fatalf("marshals as %s (%v), want %s", raw, err, old)
	}
	row.ImageTransforms, row.ImageTransformMS = 2, 350
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var back EdgeRow
	if err := json.Unmarshal(raw, &back); err != nil || back != row {
		t.Fatalf("round trip = %+v (%v), want %+v", back, err, row)
	}
}

func TestAddFlushSumsImageMeters(t *testing.T) {
	var day EdgeDay
	delta := EdgeFlush{Rows: map[string]EdgeRow{"h": {Account: "bab", App: "hello", Requests: 1, ImageTransforms: 2, ImageTransformMS: 350}}}
	day.AddFlush("09", delta)
	day.AddFlush("09", delta)
	want := EdgeRow{Account: "bab", App: "hello", Requests: 2, ImageTransforms: 4, ImageTransformMS: 700}
	if got := day.Hours["09"]["h"]; got != want {
		t.Fatalf("row = %+v, want %+v", got, want)
	}
}

func TestUpsertEdgeDayEmptyDeltasIsNoop(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	if err := UpsertEdgeDay(context.Background(), s, "box1", time.Now().UTC(), EdgeFlush{}); err != nil {
		t.Fatal(err)
	}
	if keys, _ := s.List(context.Background(), "usage/"); len(keys) != 0 {
		t.Fatalf("noop wrote %v", keys)
	}
}

func TestPlanThrottledSumsAndResetsWithOwner(t *testing.T) {
	var d EdgeDay
	d.AddFlush("10", EdgeFlush{Rows: map[string]EdgeRow{"h": {Account: "bdk", App: "web", PlanThrottled: 2}}})
	d.AddFlush("10", EdgeFlush{Rows: map[string]EdgeRow{"h": {Account: "bdk", App: "web", PlanThrottled: 3}}})
	if got := d.Hours["10"]["h"].PlanThrottled; got != 5 {
		t.Fatalf("summed = %d, want 5", got)
	}
	r := d.Hours["10"]["h"]
	r.SetOwner("bdm", "web")
	if r.PlanThrottled != 0 {
		t.Fatal("a new owner sees the old owner's plan-throttle count")
	}
}

// TestImageJobsStartAgainWithANewOwner: jobs sum for one owner, between
// flushes of one hour too, and the next owner of the host starts with none.
func TestImageJobsStartAgainWithANewOwner(t *testing.T) {
	var d EdgeDay
	flush := func(account string, jobs, ms int64) {
		d.AddFlush("10", EdgeFlush{Rows: map[string]EdgeRow{"h": {Account: account, App: "web", Requests: 1, ImageTransforms: jobs, ImageTransformMS: ms}}})
	}
	want := func(jobs, ms int64) {
		t.Helper()
		if got := d.Hours["10"]["h"]; got.ImageTransforms != jobs || got.ImageTransformMS != ms {
			t.Fatalf("%d jobs of %d ms, want %d of %d", got.ImageTransforms, got.ImageTransformMS, jobs, ms)
		}
	}
	flush("bdk", 2, 90)
	flush("bdk", 1, 10)
	want(3, 100)
	flush("bdm", 0, 0)
	want(0, 0)
	flush("bdm", 1, 7)
	want(1, 7)
}

// putFailsStore fails the test on any Put: the empty-flush promise is that
// nothing is written, not that an empty object is.
type putFailsStore struct {
	release.Store
	t *testing.T
}

func (s putFailsStore) Put(_ context.Context, key string, _ []byte, _ string) (string, error) {
	s.t.Fatalf("Put(%q) on an empty flush", key)
	return "", nil
}

func TestUpsertEdgeDayEmptyFlushWritesNothing(t *testing.T) {
	s := putFailsStore{Store: release.NewDirStore(t.TempDir()), t: t}
	if err := UpsertEdgeDay(context.Background(), s, "box1", time.Now().UTC(), EdgeFlush{}); err != nil {
		t.Fatal(err)
	}
	// Empty, not nil: maps that exist but hold nothing are still empty.
	empty := EdgeFlush{Rows: map[string]EdgeRow{}, Guard: map[string]GuardDelta{}}
	if err := UpsertEdgeDay(context.Background(), s, "box1", time.Now().UTC(), empty); err != nil {
		t.Fatal(err)
	}
}

func guardDelta(host, account, app string, checked, watch, block int64, groups map[string]int64) GuardDelta {
	return GuardDelta{Host: host, Account: account, App: app, Checked: checked, Watch: watch, Block: block, Groups: groups}
}

func TestAddFlushSumsGuardHours(t *testing.T) {
	const host = "shop.example.com"
	key := GuardKey(host, "bab", "shop")
	flush := func() EdgeFlush {
		return EdgeFlush{Guard: map[string]GuardDelta{
			key: guardDelta(host, "bab", "shop", 10, 2, 1, map[string]int64{"probe/wordpress": 2, "hard/secrets": 1}),
		}}
	}
	var d EdgeDay
	d.AddFlush("09", flush())
	d.AddFlush("09", flush())

	g, ok := d.Guard[key]
	if !ok || len(d.Guard) != 1 {
		t.Fatalf("Guard = %+v, want exactly %q", d.Guard, key)
	}
	if g.Host != host || g.Account != "bab" || g.App != "shop" {
		t.Fatalf("tally identity = %+v", g)
	}
	if got, want := g.Hours["09"], (GuardHour{Checked: 20, Watch: 4, Block: 2}); got != want {
		t.Fatalf("hour 09 = %+v, want %+v", got, want)
	}
	if g.Groups["probe/wordpress"] != 4 || g.Groups["hard/secrets"] != 2 || len(g.Groups) != 2 {
		t.Fatalf("groups = %v, want probe/wordpress 4 and hard/secrets 2", g.Groups)
	}
}

// A host that changes hands inside an hour keeps both owners' counts, each
// under its own key. The row's own counters restart (SetOwner); the guard
// tallies must not, or one account would read the other's bad traffic.
func TestGuardOwnerChangeMidHourKeepsBoth(t *testing.T) {
	const host = "shop.example.com"
	oldKey, newKey := GuardKey(host, "bab", "shop"), GuardKey(host, "bdk", "shop")
	var d EdgeDay
	d.AddFlush("09", EdgeFlush{
		Rows:  map[string]EdgeRow{host: {Account: "bab", App: "shop", Requests: 5}},
		Guard: map[string]GuardDelta{oldKey: guardDelta(host, "bab", "shop", 0, 3, 0, map[string]int64{"probe/wordpress": 3})},
	})
	d.AddFlush("09", EdgeFlush{
		Rows:  map[string]EdgeRow{host: {Account: "bdk", App: "shop", Requests: 4}},
		Guard: map[string]GuardDelta{newKey: guardDelta(host, "bdk", "shop", 0, 2, 0, map[string]int64{"probe/wordpress": 2})},
	})

	if len(d.Guard) != 2 {
		t.Fatalf("Guard keys = %v, want exactly the two owners", d.Guard)
	}
	sum := func(m map[string]int64) (n int64) {
		for _, v := range m {
			n += v
		}
		return n
	}
	for _, c := range []struct {
		key   string
		watch int64
	}{{oldKey, 3}, {newKey, 2}} {
		g, ok := d.Guard[c.key]
		if !ok {
			t.Fatalf("missing %q in %v", c.key, d.Guard)
		}
		if g.Hours["09"].Watch != c.watch || sum(g.Groups) != c.watch {
			t.Fatalf("%q = %+v, want watch %d and groups summing to it", c.key, g, c.watch)
		}
	}
}

func TestAddGroupCapsAtOther(t *testing.T) {
	groups := map[string]int64{}
	for i := 0; i < 40; i++ {
		AddGroup(groups, fmt.Sprintf("g%02d", i), 1)
	}
	AddGroup(groups, "g00", 1)

	if len(groups) != GuardGroupCap {
		t.Fatalf("len = %d, want %d", len(groups), GuardGroupCap)
	}
	if named := len(groups) - 1; named != GuardGroupCap-1 {
		t.Fatalf("named keys = %d, want %d", named, GuardGroupCap-1)
	}
	if groups[GuardGroupOther] != 9 {
		t.Fatalf("other = %d, want 9", groups[GuardGroupOther])
	}
	if groups["g00"] != 2 {
		t.Fatalf("g00 = %d, want 2", groups["g00"])
	}
	var total int64
	for _, v := range groups {
		total += v
	}
	if total != 41 {
		t.Fatalf("total = %d, want 41", total)
	}
}

// Day objects already in the bucket predate the guard fields.
func TestEdgeDayOldShapeParses(t *testing.T) {
	const old = `{"v":1,"box":"box1","date":"2026-08-24","hours":{"09":{"a.example.com":` +
		`{"account":"bab","app":"hello","requests":10,"bytes_out":1000}}}}`
	var day EdgeDay
	if err := json.Unmarshal([]byte(old), &day); err != nil {
		t.Fatal(err)
	}
	if day.Guard != nil {
		t.Fatalf("Guard = %v, want nil", day.Guard)
	}
	if row := day.Hours["09"]["a.example.com"]; row.Requests != 10 || row.BytesOut != 1000 {
		t.Fatalf("row = %+v", row)
	}
	// And a day with no guard data writes none: the object stays as it was.
	out, err := json.Marshal(day)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "guard") {
		t.Fatalf("json = %s, want no guard key", out)
	}
}

// The storage merge, not just the in-memory fold: an existing day object
// (rows plus a guard tally one name short of the group cap) is read back,
// merged with a flush that has a delta with no groups and one carrying an
// incoming "other" count, and written; the stored day is what's asserted.
func TestUpsertEdgeDayMergesGuardIntoStoredDay(t *testing.T) {
	const host = "shop.example.com"
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	at := time.Date(2026, 8, 11, 9, 10, 0, 0, time.UTC)
	key := GuardKey(host, "bab", "shop")
	quietKey := GuardKey("quiet.example.com", "bdk", "web")

	// Seed: 30 named groups, so exactly one more name still fits.
	seed := map[string]int64{}
	for i := 0; i < GuardGroupCap-2; i++ {
		seed[fmt.Sprintf("g%02d", i)] = 1
	}
	first := EdgeFlush{
		Rows:  map[string]EdgeRow{host: {Account: "bab", App: "shop", Requests: 7, BytesOut: 70}},
		Guard: map[string]GuardDelta{key: guardDelta(host, "bab", "shop", 7, 1, 0, seed)},
	}
	if err := UpsertEdgeDay(ctx, s, "box1", at, first); err != nil {
		t.Fatal(err)
	}

	// Second flush, next hour: a new name (fits), another new name (overflows
	// to other), an incoming "other" count, and a second tally with no groups.
	second := EdgeFlush{
		Guard: map[string]GuardDelta{
			key: guardDelta(host, "bab", "shop", 5, 3, 2, map[string]int64{
				"new-a": 4, "new-b": 6, "g00": 2, GuardGroupOther: 5,
			}),
			quietKey: guardDelta("quiet.example.com", "bdk", "web", 9, 0, 0, nil),
		},
	}
	if err := UpsertEdgeDay(ctx, s, "box1", at.Add(time.Hour), second); err != nil {
		t.Fatal(err)
	}

	raw, _, err := s.Get(ctx, EdgeDayKey("box1", "2026-08-11"))
	if err != nil {
		t.Fatal(err)
	}
	var day EdgeDay
	if err := json.Unmarshal(raw, &day); err != nil {
		t.Fatal(err)
	}
	if row := day.Hours["09"][host]; row.Requests != 7 || row.BytesOut != 70 {
		t.Fatalf("seeded row = %+v, want it kept", row)
	}
	g := day.Guard[key]
	if g.Host != host || g.Account != "bab" || g.App != "shop" {
		t.Fatalf("identity = %+v", g)
	}
	if got, want := g.Hours["09"], (GuardHour{Checked: 7, Watch: 1}); got != want {
		t.Fatalf("hour 09 = %+v, want %+v", got, want)
	}
	if got, want := g.Hours["10"], (GuardHour{Checked: 5, Watch: 3, Block: 2}); got != want {
		t.Fatalf("hour 10 = %+v, want %+v", got, want)
	}
	// 30 seeded + new-a fill the 31 named slots; new-b (6) and the incoming
	// other (5) land in other; g00 sums.
	if len(g.Groups) != GuardGroupCap {
		t.Fatalf("groups = %d names, want %d: %v", len(g.Groups), GuardGroupCap, g.Groups)
	}
	if g.Groups["new-a"] != 4 || g.Groups["new-b"] != 0 || g.Groups[GuardGroupOther] != 11 || g.Groups["g00"] != 3 {
		t.Fatalf("groups = %v", g.Groups)
	}
	q := day.Guard[quietKey]
	if q.Hours["10"] != (GuardHour{Checked: 9}) || len(q.Groups) != 0 {
		t.Fatalf("quiet tally = %+v, want checked 9 and no groups", q)
	}
	if strings.Contains(string(raw), `"groups":null`) || strings.Contains(string(raw), `"groups":{}`) {
		t.Fatalf("stored day has an empty groups key: %s", raw)
	}
}
