package console

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

const edDate = "2026-11-02"

// edAt is an hour inside edDate.
var edAt = time.Date(2026, 11, 2, 9, 5, 0, 0, time.UTC)

// edCreateFleet creates fleet name owned by account in the fixture's
// registry, through its own handle, as the fleet-create door would.
func edCreateFleet(t *testing.T, fx *consoleFixture, name, account string) {
	t.Helper()
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if created, err := reg.CreateFleet(registry.Fleet{Name: name, Account: account, Bucket: name + "-data"}); err != nil || !created {
		t.Fatalf("create fleet %s: %v, %v", name, created, err)
	}
}

// edFleetStore is the store a box of fleet writes through: the bucket
// rebased under fleets/<fleet>/, as CARLOS_STATUS_PREFIX does on the box.
func edFleetStore(fx *consoleFixture, fleet string) release.Store {
	return release.NewPrefixStore(fx.rel, "fleets/"+fleet+"/")
}

// edUpsert writes one host's row and one guard tally into box's day at at,
// through the edge's own writer.
func edUpsert(t *testing.T, st release.Store, box string, at time.Time, host string, row usage.EdgeRow) {
	t.Helper()
	f := usage.EdgeFlush{
		Rows: map[string]usage.EdgeRow{host: row},
		Guard: map[string]usage.GuardDelta{usage.GuardKey(host, row.Account, row.App): {
			Host: host, Account: row.Account, App: row.App, Checked: 5, Block: 1, Groups: map[string]int64{"scanner": 1},
		}},
	}
	if err := usage.UpsertEdgeDay(context.Background(), st, box, at, f); err != nil {
		t.Fatal(err)
	}
}

func edPut(t *testing.T, st release.Store, key, body string) {
	t.Helper()
	if _, err := st.Put(context.Background(), key, []byte(body), ""); err != nil {
		t.Fatal(err)
	}
}

// edKeyLog is a store that records every key and prefix it is asked to
// read or list.
type edKeyLog struct {
	release.Store
	mu   sync.Mutex
	seen []string
}

func (l *edKeyLog) note(op, key string) {
	l.mu.Lock()
	l.seen = append(l.seen, op+" "+key)
	l.mu.Unlock()
}

func (l *edKeyLog) Get(ctx context.Context, key string) ([]byte, string, error) {
	l.note("get", key)
	return l.Store.Get(ctx, key)
}

func (l *edKeyLog) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	l.note("open", key)
	return release.OpenObject(ctx, l.Store, key)
}

func (l *edKeyLog) List(ctx context.Context, prefix string) ([]string, error) {
	l.note("list", prefix)
	return l.Store.List(ctx, prefix)
}

func (l *edKeyLog) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	l.note("listdirs", prefix)
	return l.Store.ListDirs(ctx, prefix)
}

// edForeignFixture is a console with a root box and fleet f1 (owned by
// bab) each holding a good day, and fleet f2 (owned by bdk) holding a day
// that does not decode.
func edForeignFixture(t *testing.T) *consoleFixture {
	t.Helper()
	fx := newConsoleFixture(t)
	edCreateFleet(t, fx, "f1", "bab")
	edCreateFleet(t, fx, "f2", "bdk")
	edUpsert(t, fx.rel, "box-a", edAt, "shop.example.com", usage.EdgeRow{Account: "bab", App: "shop", Requests: 1})
	edUpsert(t, edFleetStore(fx, "f1"), "pi-1", edAt, "shop.example.com", usage.EdgeRow{Account: "bab", App: "shop", Requests: 2})
	edPut(t, fx.rel, "fleets/f2/"+usage.EdgeDayKey("pi-2", edDate), "{not json")
	return fx
}

// sourceNames is each source as "<fleet>/<box>", root boxes with no fleet.
func sourceNames(srcs []edgeDaySource) []string {
	var out []string
	for _, s := range srcs {
		out = append(out, s.Fleet+"/"+s.Day.Box)
	}
	return out
}

func TestReadEdgeDaysRootAndFleet(t *testing.T) {
	fx := newConsoleFixture(t)
	edCreateFleet(t, fx, "f1", "bab")
	edUpsert(t, fx.rel, "box-a", edAt, "shop.example.com", usage.EdgeRow{Account: "bab", App: "shop", Requests: 1})
	edUpsert(t, edFleetStore(fx, "f1"), "pi-1", edAt, "shop.example.com", usage.EdgeRow{Account: "bab", App: "shop", Requests: 2})

	for _, acct := range []string{"bab", ""} {
		srcs, unread, err := fx.srv.readEdgeDays(context.Background(), fx.rel, []string{edDate}, acct)
		if err != nil {
			t.Fatalf("acct %q: %v", acct, err)
		}
		if len(unread) != 0 {
			t.Errorf("acct %q: unreadable fleets %v, want none", acct, unread)
		}
		if len(srcs) != 2 {
			t.Fatalf("acct %q: sources %v, want a root box and a fleet box", acct, sourceNames(srcs))
		}
		root, fleet := srcs[0], srcs[1]
		if root.Fleet != "" || root.FleetAccount != "" || root.Day.Box != "box-a" || root.Day.Date != edDate {
			t.Errorf("acct %q: root source = %+v", acct, root)
		}
		if fleet.Fleet != "f1" || fleet.FleetAccount != "bab" || fleet.Day.Box != "pi-1" || fleet.Day.Date != edDate {
			t.Errorf("acct %q: fleet source = fleet %q account %q box %q date %q, want f1 bab pi-1 %s",
				acct, fleet.Fleet, fleet.FleetAccount, fleet.Day.Box, fleet.Day.Date, edDate)
		}
		if got := fleet.Day.Hours["09"]["shop.example.com"].Requests; got != 2 {
			t.Errorf("acct %q: fleet row requests = %d, want 2", acct, got)
		}
	}
}

// A fleet box writes what it likes under its own prefix, so a row or a
// tally in its day vouches only for the fleet's owner: one claiming another
// account counts for nobody. A root box's row counts for the account it
// names.
func TestRowCountsRefusesForeignFleetRow(t *testing.T) {
	fx := newConsoleFixture(t)
	edCreateFleet(t, fx, "f1", "bab")
	host := "shop.example.com"
	edUpsert(t, edFleetStore(fx, "f1"), "pi-1", edAt, host, usage.EdgeRow{Account: "bdk", App: "shop", Requests: 9})
	edUpsert(t, edFleetStore(fx, "f1"), "pi-2", edAt, host, usage.EdgeRow{Account: "bab", App: "shop", Requests: 9})
	edUpsert(t, fx.rel, "box-a", edAt, host, usage.EdgeRow{Account: "bdk", App: "shop", Requests: 9})

	srcs, _, err := fx.srv.readEdgeDays(context.Background(), fx.rel, []string{edDate}, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(srcs) != 3 {
		t.Fatalf("sources %v, want box-a, f1/pi-1, f1/pi-2", sourceNames(srcs))
	}
	got := map[string][2]bool{}
	for _, src := range srcs {
		row := src.Day.Hours["09"][host]
		tally, ok := src.Day.Guard[usage.GuardKey(host, row.Account, row.App)]
		if !ok {
			t.Fatalf("%s/%s: no guard tally for %s/%s", src.Fleet, src.Day.Box, row.Account, row.App)
		}
		got[src.Fleet+"/"+src.Day.Box] = [2]bool{rowCounts(src, row, row.Account, "shop"), tallyCounts(src, tally, row.Account, "shop")}
	}
	want := map[string][2]bool{
		"/box-a":  {true, true},   // a root box vouches for bdk
		"f1/pi-1": {false, false}, // bab's fleet claiming bdk/shop
		"f1/pi-2": {true, true},   // bab's fleet claiming bab/shop
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rowCounts, tallyCounts by source = %v, want %v", got, want)
	}

	// The rule itself, apart from the reader: the app must match too, and
	// an empty account is the ops account on either side.
	fleet := edgeDaySource{Fleet: "f1", FleetAccount: "bab"}
	if rowCounts(fleet, usage.EdgeRow{Account: "bab", App: "other"}, "bab", "shop") {
		t.Error("a row for another app counts")
	}
	if !rowCounts(fleet, usage.EdgeRow{App: "shop"}, release.OpsAccount, "shop") {
		t.Error("a row with no account in the ops account's fleet does not count for the ops account")
	}
	if tallyCounts(edgeDaySource{Fleet: "f1", FleetAccount: "bab"}, usage.GuardTally{Account: "bdk", App: "shop"}, "bdk", "shop") {
		t.Error("a foreign tally counts")
	}
}

// A day that does not decode fails the read, on a root box for any reader
// and in the reading account's own fleet: a short total must never look
// complete.
func TestReadEdgeDaysParseErrorFails(t *testing.T) {
	fx := newConsoleFixture(t)
	edUpsert(t, fx.rel, "box-a", edAt, "shop.example.com", usage.EdgeRow{Account: "bab", App: "shop"})
	edPut(t, fx.rel, usage.EdgeDayKey("box-b", edDate), "{not json")
	for _, acct := range []string{"bab", ""} {
		srcs, _, err := fx.srv.readEdgeDays(context.Background(), fx.rel, []string{edDate}, acct)
		if err == nil || srcs != nil {
			t.Errorf("acct %q, malformed root day: sources %v, err %v; want an error and no sources", acct, sourceNames(srcs), err)
		}
	}

	fx = newConsoleFixture(t)
	edCreateFleet(t, fx, "f1", "bab")
	edUpsert(t, fx.rel, "box-a", edAt, "shop.example.com", usage.EdgeRow{Account: "bab", App: "shop"})
	edPut(t, fx.rel, "fleets/f1/"+usage.EdgeDayKey("pi-1", edDate), "{not json")
	srcs, _, err := fx.srv.readEdgeDays(context.Background(), fx.rel, []string{edDate}, "bab")
	if err == nil || srcs != nil {
		t.Errorf("malformed day in the account's own fleet: sources %v, err %v; want an error and no sources", sourceNames(srcs), err)
	}
}

// An account's read drops every fleet it does not own before any store
// call: no key of fleet f2 is listed or read, so its malformed day cannot
// fail bab's read, and nothing under the fleets/ root is listed either.
func TestReadEdgeDaysNeverTouchesForeignFleet(t *testing.T) {
	fx := edForeignFixture(t)
	st := &edKeyLog{Store: fx.rel}
	srcs, unread, err := fx.srv.readEdgeDays(context.Background(), st, []string{edDate}, "bab")
	if err != nil {
		t.Fatalf("bab's read: %v", err)
	}
	if got, want := sourceNames(srcs), []string{"/box-a", "f1/pi-1"}; !reflect.DeepEqual(got, want) || len(unread) != 0 {
		t.Errorf("bab's read = %v, unreadable %v; want %v and none", got, unread, want)
	}
	for _, s := range st.seen {
		_, key, _ := strings.Cut(s, " ")
		if strings.HasPrefix(key, "fleets/f2") || key == "fleets/" || key == "fleets" {
			t.Errorf("bab's read touched %q", s)
		}
	}
	if len(st.seen) == 0 {
		t.Fatal("the key log saw nothing: the read went around the store it was given")
	}
}

// The operator's read reads every fleet. One fleet's unreadable day leaves
// that fleet out and names it; the rest of the answer stands.
func TestReadEdgeDaysOperatorSkipsBadFleet(t *testing.T) {
	fx := edForeignFixture(t)
	srcs, unread, err := fx.srv.readEdgeDays(context.Background(), fx.rel, []string{edDate}, "")
	if err != nil {
		t.Fatalf("operator read: %v", err)
	}
	if got, want := sourceNames(srcs), []string{"/box-a", "f1/pi-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("operator read = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(unread, []string{"f2"}) {
		t.Errorf("unreadable fleets = %v, want [f2]", unread)
	}
}

// The operator page reads every fleet on every view, so an unreadable
// fleet's log line is throttled: once per fleet per hour. The answer does not
// change with it.
func TestReadEdgeDaysUnreadableFleetLogsOncePerHour(t *testing.T) {
	fx := edForeignFixture(t)
	clock := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	fx.srv.opNow = func() time.Time { return clock }
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	read := func() {
		t.Helper()
		_, unread, err := fx.srv.readEdgeDays(context.Background(), fx.rel, []string{edDate}, "")
		if err != nil || !reflect.DeepEqual(unread, []string{"f2"}) {
			t.Fatalf("operator read = %v, %v, want f2 unread", unread, err)
		}
	}
	logged := func() int { return strings.Count(logs.String(), "edge days: fleet f2 left out") }

	read()
	clock = clock.Add(59 * time.Minute)
	read()
	if n := logged(); n != 1 {
		t.Errorf("two reads inside the hour logged %d times, want once", n)
	}
	clock = clock.Add(time.Minute)
	read()
	if n := logged(); n != 2 {
		t.Errorf("a read after the hour: %d log lines in all, want 2", n)
	}
}

// The rate-limit GET reads only the fleets the instance's account owns: a
// foreign fleet's malformed day does not fail it.
func TestRateLimitCountsIgnoresForeignFleet(t *testing.T) {
	fx, token := rateLimitFixture(t, "code-rl-foreign")
	now := time.Now()
	edCreateFleet(t, fx, "f1", "bab")
	edCreateFleet(t, fx, "f2", "bdk")
	rlUpsert(t, fx, "box-a", now, rlHost, usage.EdgeRow{Account: "bab", App: "shop", RateShed: 3, RateCeiling: 1})
	edPut(t, fx.rel, "fleets/f2/"+usage.EdgeDayKey("pi-2", usage.DayOf(now)), "{not json")
	status, _, out := rawReq(t, http.MethodGet, updateURL(fx, "bab", "shop", rlHost)+"/rate-limit", token, "")
	if status != http.StatusOK {
		t.Fatalf("GET = %d %s, want 200: another account's fleet is not this read's", status, out)
	}
	var v rlRateLimitView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if v.Counts.Shed != 3 || v.Counts.Ceiling != 1 {
		t.Errorf("counts = %+v, want shed 3 ceiling 1", v.Counts)
	}
}

// The rate-limit GET counts the instance's refusals on its account's own
// fleet boxes, and not a row another account's fleet writes in its name.
func TestRateLimitCountsIncludesFleetBoxes(t *testing.T) {
	fx, token := rateLimitFixture(t, "code-rl-fleet")
	now := time.Now()
	edCreateFleet(t, fx, "f1", "bab")
	edCreateFleet(t, fx, "f3", "bdk")
	if err := usage.UpsertEdgeDay(context.Background(), edFleetStore(fx, "f1"), "pi-1", now,
		usage.EdgeFlush{Rows: map[string]usage.EdgeRow{rlHost: {Account: "bab", App: "shop", RateShed: 4}}}); err != nil {
		t.Fatal(err)
	}
	if err := usage.UpsertEdgeDay(context.Background(), edFleetStore(fx, "f3"), "pi-1", now,
		usage.EdgeFlush{Rows: map[string]usage.EdgeRow{rlHost: {Account: "bab", App: "shop", RateShed: 1000, RateCeiling: 1000}}}); err != nil {
		t.Fatal(err)
	}
	status, _, out := rawReq(t, http.MethodGet, updateURL(fx, "bab", "shop", rlHost)+"/rate-limit", token, "")
	if status != http.StatusOK {
		t.Fatalf("GET = %d %s", status, out)
	}
	var v rlRateLimitView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if v.Counts.Shed != 4 || v.Counts.Ceiling != 0 {
		t.Errorf("counts = %+v, want shed 4 ceiling 0: bab's fleet row counts, bdk's fleet's claim does not", v.Counts)
	}
}

// A fleet the registry names no owner for is owned by nobody: no account's
// read lists or reads it, the ops account's included, and its rows and
// tallies vouch for no account. The operator's read still reads it.
func TestReadEdgeDaysOwnerlessFleet(t *testing.T) {
	fx := newConsoleFixture(t)
	edCreateFleet(t, fx, "f0", "")
	edUpsert(t, fx.rel, "box-a", edAt, "shop.example.com", usage.EdgeRow{Account: "bab", App: "shop"})
	edUpsert(t, edFleetStore(fx, "f0"), "pi-0", edAt, "shop.example.com", usage.EdgeRow{Account: release.OpsAccount, App: "shop", RateShed: 9})
	edUpsert(t, edFleetStore(fx, "f0"), "pi-9", edAt, "shop.example.com", usage.EdgeRow{App: "shop", RateShed: 9})

	for _, acct := range []string{release.OpsAccount, "bdk"} {
		st := &edKeyLog{Store: fx.rel}
		srcs, unread, err := fx.srv.readEdgeDays(context.Background(), st, []string{edDate}, acct)
		if err != nil {
			t.Fatalf("%s's read: %v", acct, err)
		}
		if got, want := sourceNames(srcs), []string{"/box-a"}; !reflect.DeepEqual(got, want) || len(unread) != 0 {
			t.Errorf("%s's read = %v, unreadable %v; want %v and none", acct, got, unread, want)
		}
		for _, s := range st.seen {
			if _, key, _ := strings.Cut(s, " "); strings.HasPrefix(key, "fleets/") {
				t.Errorf("%s's read touched %q", acct, s)
			}
		}
	}

	srcs, _, err := fx.srv.readEdgeDays(context.Background(), fx.rel, []string{edDate}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := sourceNames(srcs), []string{"/box-a", "f0/pi-0", "f0/pi-9"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("operator read = %v, want %v", got, want)
	}
	for _, src := range srcs[1:] {
		if src.FleetAccount != "" {
			t.Errorf("%s: FleetAccount = %q, want the registry's empty owner kept", src.Day.Box, src.FleetAccount)
		}
		row := src.Day.Hours["09"]["shop.example.com"]
		tally := src.Day.Guard[usage.GuardKey("shop.example.com", row.Account, row.App)]
		if rowCounts(src, row, release.OpsAccount, "shop") || tallyCounts(src, tally, release.OpsAccount, "shop") {
			t.Errorf("%s: an ownerless fleet's row or tally counts for the ops account", src.Day.Box)
		}
	}
	if rowCounts(edgeDaySource{Fleet: "f0"}, usage.EdgeRow{App: "shop"}, release.OpsAccount, "shop") {
		t.Error("an ownerless fleet's row with no account counts for the ops account")
	}
}
