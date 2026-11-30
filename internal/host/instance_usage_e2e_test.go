package host

// The box half of the instance usage end-to-end test (instance usage design
// §11): a real edge with a real meter serves an instance and a hostname
// attached to it across midnight UTC on the last day of a month, and the
// real usage flush writes the drain into a store. The objects it writes are
// pinned in internal/usage/testdata/instance-usage-e2e.golden.json, which
// internal/console's TestInstanceUsageEndToEndRoute serves through the usage
// route. The console cannot be built here (its test fixture is package
// private) and the flush cannot be called from there (it is unexported), so
// the golden is the hand-off: this test fails whenever what the real chain
// writes stops matching it.

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// updateInstanceUsageE2E rewrites the golden from the real chain:
// go test ./internal/host/ -run TestInstanceUsageEndToEnd -update-instance-usage-e2e
var updateInstanceUsageE2E = flag.Bool("update-instance-usage-e2e", false,
	"rewrite internal/usage/testdata/instance-usage-e2e.golden.json from the real edge, meter and flush")

// instanceUsageE2EGolden is the hand-off file, shared with internal/console.
const instanceUsageE2EGolden = "../usage/testdata/instance-usage-e2e.golden.json"

// The scene. The account is the console fixture's (release.OpsAccount) and
// the app is the one its usage credential is bound to, so the console half
// can serve these objects unchanged.
const (
	iuE2EBox      = "box-e2e"
	iuE2EAccount  = release.OpsAccount
	iuE2EApp      = "kass"
	iuE2EInstance = "kass-1.bab.oncarlos.com"
	iuE2EAlias    = "www.shop.example"
)

// instanceUsageE2EFile is the golden's shape: each object the flush wrote
// under usage/instances/, by key.
type instanceUsageE2EFile struct {
	Objects map[string]json.RawMessage `json:"objects"`
}

// TestInstanceUsageEndToEnd: traffic at 23:58 UTC on 31 January 2027, to
// the instance and to a hostname attached to it, and more at 00:01 on
// 1 February; the flush runs at 00:03. Both names count under the
// instance's host, the pre-midnight bytes land in the 2027-01-31 object and
// only the post-midnight bytes in the 2027-02-01 one.
func TestInstanceUsageEndToEnd(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/bytes/"))
		if err != nil {
			http.Error(w, "want /bytes/<n>", http.StatusBadRequest)
			return
		}
		w.Write(bytes.Repeat([]byte("x"), n))
	}))
	t.Cleanup(backend.Close)

	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{Host: iuE2EInstance, Kind: "instance", Account: iuE2EAccount, App: iuE2EApp,
		Addr: backend.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: iuE2EAlias, Host: iuE2EInstance,
		Account: iuE2EAccount, App: iuE2EApp, CreatedAt: 1}); err != nil {
		t.Fatal(err)
	}
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	var clock atomic.Int64
	at := func(s string) {
		t.Helper()
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		clock.Store(v.UnixNano())
	}
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	meter := edge.NewUsageMeter()
	meter.SetClock(now)
	e.EnableUsage(meter)

	// ServeHTTP is called directly so the meter has recorded each exchange
	// (after its last byte) before the clock moves on.
	serve := func(host string, n int) {
		t.Helper()
		w := httptest.NewRecorder()
		e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://"+host+"/bytes/"+strconv.Itoa(n), nil))
		if w.Code != http.StatusOK || w.Body.Len() != n {
			t.Fatalf("%s: %d with %d bytes, want 200 with %d", host, w.Code, w.Body.Len(), n)
		}
	}
	at("2027-01-31T23:58:00Z")
	serve(iuE2EAlias, 1000)
	at("2027-01-31T23:58:30Z")
	serve(iuE2EInstance, 300)
	at("2027-02-01T00:01:00Z")
	serve(iuE2EAlias, 70)

	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	at("2027-02-01T00:03:00Z")
	// A fixed random source keeps the writer and batch ids, and so the
	// golden, stable: the writer id is bytes 0-7, the batch id 8-15.
	ids := make([]byte, 16)
	for i := range ids {
		ids[i] = byte(i)
	}
	fl := newInstanceFlusher(iuE2EBox, now, bytes.NewReader(ids))
	if err := usageFlush(ctx, st, st, iuE2EBox, meter.Drain, nil, fl, now()); err != nil {
		t.Fatalf("usageFlush: %v", err)
	}
	if n := fl.Pending(); n != 0 {
		t.Fatalf("%d batches still queued after the flush, want none", n)
	}

	keys, err := st.List(ctx, usage.InstancesPrefix)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(keys)
	jan := instanceE2EKey(t, "2027-01-31")
	feb := instanceE2EKey(t, "2027-02-01")
	if want := []string{jan, feb}; !slices.Equal(keys, want) {
		t.Fatalf("objects = %q, want %q", keys, want)
	}
	got := instanceUsageE2EFile{Objects: map[string]json.RawMessage{}}
	for _, key := range keys {
		raw, _, err := st.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		got.Objects[key] = raw
	}
	for _, c := range []struct {
		key  string
		want usage.InstanceCount
	}{
		{jan, usage.InstanceCount{Requests: 2, BytesOut: 1300}}, // the alias's 1000 and the instance's 300
		{feb, usage.InstanceCount{Requests: 1, BytesOut: 70}},
	} {
		day, err := usage.DecodeInstanceDay(c.key, got.Objects[c.key])
		if err != nil {
			t.Fatal(err)
		}
		if want := map[string]usage.InstanceCount{iuE2EInstance: c.want}; !maps.Equal(day.Instances, want) {
			t.Fatalf("%s instances = %+v, want %+v (the attached hostname counted under the instance)", c.key, day.Instances, want)
		}
	}

	if *updateInstanceUsageE2E {
		out, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(instanceUsageE2EGolden, append(out, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(instanceUsageE2EGolden)
	if err != nil {
		t.Fatalf("read the golden (rewrite it with -update-instance-usage-e2e): %v", err)
	}
	var golden instanceUsageE2EFile
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(slices.Sorted(maps.Keys(golden.Objects)), keys) {
		t.Fatalf("golden keys = %q, want %q (rewrite it with -update-instance-usage-e2e)", slices.Sorted(maps.Keys(golden.Objects)), keys)
	}
	for _, key := range keys {
		var compact bytes.Buffer
		if err := json.Compact(&compact, golden.Objects[key]); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(compact.Bytes(), got.Objects[key]) {
			t.Fatalf("golden %s =\n  %s\nthe flush wrote\n  %s\n(rewrite it with -update-instance-usage-e2e)", key, compact.Bytes(), got.Objects[key])
		}
	}
}

func instanceE2EKey(t *testing.T, date string) string {
	t.Helper()
	key, err := usage.InstanceDayKey(iuE2EBox, date, iuE2EAccount, iuE2EApp)
	if err != nil {
		t.Fatal(err)
	}
	return key
}
