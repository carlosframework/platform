package console

// The console half of the instance usage end-to-end test (instance usage
// design §11). internal/host's TestInstanceUsageEndToEnd serves traffic
// through a real edge and meter across midnight UTC on 31 January 2027 and
// flushes it with the real usage flush; the objects that flush wrote are
// pinned in internal/usage/testdata/instance-usage-e2e.golden.json, and that
// test fails whenever the real chain stops writing them. Here the usage
// route reads exactly those objects.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

const instanceUsageE2EGolden = "../usage/testdata/instance-usage-e2e.golden.json"

// TestInstanceUsageEndToEndRoute: a console with the switch on, the
// history held verified active and @from at 1 December 2026 (the month
// before the earlier one) answers for January 2027 with the bytes served
// at 23:58 on 31 January, the attached hostname's counted under the
// instance, and for February 2027 with only the bytes served after
// midnight.
func TestInstanceUsageEndToEndRoute(t *testing.T) {
	raw, err := os.ReadFile(instanceUsageE2EGolden)
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Objects map[string]json.RawMessage `json:"objects"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if len(golden.Objects) != 2 {
		t.Fatalf("golden holds %d objects, want the two dates the flush wrote", len(golden.Objects))
	}

	activation := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	e := &usageEnv{hook: &usageHookStore{}, now: time.Date(2027, 2, 1, 0, 10, 0, 0, time.UTC)}
	e.fx = newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true,
		Tweak: func(c *Config) { c.InstanceUsage = true },
		WrapReleases: func(st release.Store) release.Store {
			e.hook.Store = st
			return e.hook
		}})
	e.fx.srv.usageNow = e.clock
	holdHosts(e.fx.srv, activeAt(activation), true)
	seedUsageFrom(t, e.fx.rel, "2026-12-01", activation)
	e.tok = serviceToken(t, e.fx.st, OpsAccountID, "meter", "kass", svcrole.Usage)
	if e.fx.sqid != release.OpsAccount {
		t.Fatalf("fixture account %q, want %q (the golden's account)", e.fx.sqid, release.OpsAccount)
	}
	for key, obj := range golden.Objects {
		var compact bytes.Buffer
		if err := json.Compact(&compact, obj); err != nil {
			t.Fatal(err)
		}
		putRawKey(t, e.fx.rel, key, compact.Bytes())
	}

	const host = "kass-1.bab.oncarlos.com"
	for _, c := range []struct {
		month string
		want  usageResponse
	}{
		{"2027-01", usageResponse{
			App: "kass", Month: "2027-01", From: "2027-01-01T00:00:00Z", To: "2027-02-01T00:00:00Z",
			Instances: []usageInstance{{Host: host, BytesOut: 1300, Requests: 2}},
			Total:     usageTotals{BytesOut: 1300, Requests: 2},
			ReadAt:    "2027-02-01T00:10:00Z",
		}},
		{"2027-02", usageResponse{
			App: "kass", Month: "2027-02", From: "2027-02-01T00:00:00Z", To: "2027-03-01T00:00:00Z",
			Instances: []usageInstance{{Host: host, BytesOut: 70, Requests: 1}},
			Total:     usageTotals{BytesOut: 70, Requests: 1},
			ReadAt:    "2027-02-01T00:10:00Z",
		}},
		{"2026-12", usageResponse{
			App: "kass", Month: "2026-12", From: "2026-12-01T00:00:00Z", To: "2027-01-01T00:00:00Z",
			Instances: []usageInstance{},
			ReadAt:    "2027-02-01T00:10:00Z",
		}},
	} {
		got := e.okResponse(t, c.month)
		if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", c.want) {
			t.Fatalf("usage %s =\n  %+v\nwant\n  %+v", c.month, got, c.want)
		}
	}
	if f, ok := storeUsageFrom(t, e.fx.rel); !ok || f.From != "2026-12-01" || !f.Activation.Equal(activation) {
		t.Fatalf("@from = %+v (present %v), want 2026-12-01 from the seeded activation, unmoved", f, ok)
	}
}
