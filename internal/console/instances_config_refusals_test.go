package console

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// Fleet secrets key spec §5.7, Task 9, plan ruling R-3: a box's config
// refusals reach `instances list` as a config_refusal on the caller's own row,
// matched by host, from platform boxes and from the account's own fleets'
// boxes, and never as another tenant's.

// refusalBoxStore is the store a box named fleet writes its snapshot to: the
// platform's own for "", else the fleet's prefix.
func refusalBoxStore(fx *consoleFixture, fleet string) release.Store {
	if fleet == "" {
		return fx.rel
	}
	return release.NewPrefixStore(fx.rel, "fleets/"+fleet+"/")
}

// writeRefusingBox writes a fresh snapshot for label under fleet ("" is a
// platform box) that lists refusals and says total hosts are refused.
func writeRefusingBox(t *testing.T, fx *consoleFixture, fleet, label string, refusals []status.ConfigRefusal, total int) {
	t.Helper()
	b := status.Box{GeneratedAt: time.Now(), Label: label,
		Metrics: &status.BoxMetrics{Layout: &status.LayoutReport{Mode: "nested"}, RootfsReady: true,
			Release: "v" + release.RootfsLifecycleFloor.String(), ConfigRefusals: refusals, ConfigRefusalsTotal: total}}
	if err := status.WriteBox(context.Background(), refusalBoxStore(fx, fleet), b); err != nil {
		t.Fatal(err)
	}
}

// refusedAt is a refusal of host for reason.
func refusedAt(host, reason string, count int) status.ConfigRefusal {
	at := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	return status.ConfigRefusal{Host: host, Reason: reason, Since: at, Last: at.Add(time.Minute), Count: count}
}

// refusalRow is what a listed row says about the config guard.
type refusalRow struct {
	Refusal *struct {
		Reason string    `json:"reason"`
		Since  time.Time `json:"since"`
		Count  int       `json:"count"`
		Host   string    `json:"host"`
		Last   time.Time `json:"last"`
	}
	Capped bool
	Raw    string
}

// listedRefusals lists shop's instances through the list door and returns
// each row's refusal state by host.
func listedRefusals(t *testing.T, fx *consoleFixture, token string) map[string]refusalRow {
	t.Helper()
	rows := rootfsListedRows(t, fx, token)
	out := map[string]refusalRow{}
	for host, row := range rows {
		var r refusalRow
		r.Raw = string(row["config_refusal"])
		if raw, ok := row["config_refusal"]; ok {
			if err := json.Unmarshal(raw, &r.Refusal); err != nil {
				t.Fatalf("%s config_refusal %s: %v", host, raw, err)
			}
		}
		if raw, ok := row["refusals_capped"]; ok {
			if err := json.Unmarshal(raw, &r.Capped); err != nil {
				t.Fatalf("%s refusals_capped %s: %v", host, raw, err)
			}
		}
		out[host] = r
	}
	return out
}

func TestInstanceListShowsFleetBoxRefusal(t *testing.T) {
	fx, token := rootfsReadyFleetApp(t, "code-refusal-fleet", false)
	createShops(t, fx, token, rootfsShopHost, rootfsSecondHost)
	want := refusedAt(rootfsShopHost, "no_key", 4)
	writeRefusingBox(t, fx, "home", "pi-1", []status.ConfigRefusal{want}, 1)

	rows := listedRefusals(t, fx, token)
	got := rows[rootfsShopHost]
	if got.Refusal == nil || got.Refusal.Reason != "no_key" || got.Refusal.Count != 4 || !got.Refusal.Since.Equal(want.Since) {
		t.Fatalf("%s config_refusal = %s, want no_key x4 since %v", rootfsShopHost, got.Raw, want.Since)
	}
	if got.Capped {
		t.Errorf("%s says refusals_capped with a complete list", rootfsShopHost)
	}
	// The wire carries the reason, when it began and how often; the box's
	// own host and last time stay behind.
	if got.Refusal.Host != "" || !got.Refusal.Last.IsZero() {
		t.Errorf("config_refusal leaks the box's fields: %s", got.Raw)
	}
	if other := rows[rootfsSecondHost]; other.Refusal != nil || other.Capped {
		t.Errorf("%s, which no box refuses, carries %s capped=%v", rootfsSecondHost, other.Raw, other.Capped)
	}
}

func TestInstanceListShowsPlatformBoxRefusal(t *testing.T) {
	fx, token := rootfsReadyFleetApp(t, "code-refusal-platform", false)
	createShops(t, fx, token, rootfsShopHost, rootfsSecondHost)
	// An I2 miss can leave a fleet-key value on a platform instance (spec
	// §5.7): the platform box refuses it with cannot_open.
	writeRefusingBox(t, fx, "", "ie-1", []status.ConfigRefusal{refusedAt(rootfsSecondHost, "cannot_open", 2)}, 1)

	rows := listedRefusals(t, fx, token)
	if got := rows[rootfsSecondHost]; got.Refusal == nil || got.Refusal.Reason != "cannot_open" || got.Refusal.Count != 2 {
		t.Fatalf("%s config_refusal = %s, want cannot_open x2", rootfsSecondHost, got.Raw)
	}
	if got := rows[rootfsShopHost]; got.Refusal != nil {
		t.Errorf("%s carries %s: the refusal was for %s", rootfsShopHost, got.Raw, rootfsSecondHost)
	}
}

// R-3: a refusal names only a host, so a refusal for a host the caller has no
// row for is never shown, on this caller's rows or anywhere in the list. The
// box that lists it is the caller's own fleet box (and a platform box), and
// the host is another account's own instance of the same app name.
func TestInstanceListNeverShowsAnotherTenantsRefusal(t *testing.T) {
	const theirs = "theirs.example.com"
	fx, token := rootfsReadyFleetApp(t, "code-refusal-tenant", false)
	createShops(t, fx, token, rootfsShopHost, rootfsSecondHost)
	if err := provision.CreateRecord(context.Background(), fx.rel, provision.Record{
		Schema: 1, Host: theirs, Slug: "theirs", App: "shop", Account: "other",
		Region: registry.PlacementTarget("home"), Channel: "stable", CreatedAt: time.Now().UTC(), CreatedBy: "x@example.com",
	}); err != nil {
		t.Fatal(err)
	}
	// Own box and a platform box both refuse the other account's host, and
	// the caller's second host is refused so the join is known to read.
	writeRefusingBox(t, fx, "home", "pi-1", []status.ConfigRefusal{
		refusedAt(theirs, "cannot_open", 9), refusedAt(rootfsSecondHost, "no_key", 1)}, 2)
	writeRefusingBox(t, fx, "", "ie-1", []status.ConfigRefusal{refusedAt(theirs, "no_key", 5)}, 1)

	rows := listedRefusals(t, fx, token)
	if got := rows[rootfsSecondHost]; got.Refusal == nil || got.Refusal.Reason != "no_key" {
		t.Fatalf("the control %s = %s: the join did not read the box", rootfsSecondHost, got.Raw)
	}
	if got := rows[rootfsShopHost]; got.Refusal != nil || got.Capped {
		t.Fatalf("%s carries another tenant's refusal %s capped=%v", rootfsShopHost, got.Raw, got.Capped)
	}
	if _, ok := rows[theirs]; ok {
		t.Fatalf("the list names another account's host %s", theirs)
	}
	_, _, body := rawReq(t, "GET", instancesURL(fx, fx.sqid, "shop"), token, "")
	if strings.Contains(body, theirs) || strings.Contains(body, `"cannot_open"`) {
		t.Fatalf("the list body carries another tenant's refusal: %s", body)
	}
}

// A fleet this account does not own is never read, whatever its box says
// about this account's host.
func TestInstanceListNeverReadsAnotherAccountsFleetRefusals(t *testing.T) {
	fx, token := rootfsReadyFleetApp(t, "code-refusal-foreign", false)
	createShops(t, fx, token, rootfsShopHost)
	reg := openTestReg(t, fx)
	t.Cleanup(func() { reg.Close() })
	registerFleetBox(t, reg, "theirs", "theirs-1")
	writeRefusingBox(t, fx, "theirs", "theirs-1", []status.ConfigRefusal{refusedAt(rootfsShopHost, "no_key", 1)}, 101)

	if got := listedRefusals(t, fx, token)[rootfsShopHost]; got.Refusal != nil || got.Capped {
		t.Fatalf("%s carries a foreign fleet box's refusal %s capped=%v", rootfsShopHost, got.Raw, got.Capped)
	}
}

// A box publishes at most 100 refusals and their total beside them. Past the
// cap a host with no listed refusal on that box reads as refused out of sight.
func TestInstanceListShowsCappedReport(t *testing.T) {
	fx, token := rootfsReadyFleetApp(t, "code-refusal-capped", false)
	createShops(t, fx, token, rootfsShopHost, rootfsSecondHost)
	var list []status.ConfigRefusal
	for i := 0; i < 99; i++ {
		list = append(list, refusedAt(fmt.Sprintf("n%d.other.example.net", i), "no_key", 1))
	}
	list = append(list, refusedAt(rootfsSecondHost, "no_key", 1)) // 100 listed
	writeRefusingBox(t, fx, "home", "pi-1", list, 101)

	rows := listedRefusals(t, fx, token)
	if got := rows[rootfsShopHost]; got.Refusal != nil || !got.Capped {
		t.Fatalf("%s = %s capped=%v, want refusals_capped and no refusal", rootfsShopHost, got.Raw, got.Capped)
	}
	if got := rows[rootfsSecondHost]; got.Refusal == nil || got.Capped {
		t.Fatalf("%s = %s capped=%v, want its own refusal and no capped report", rootfsSecondHost, got.Raw, got.Capped)
	}

	// A list that is not cut says nothing: total equals what is listed.
	writeRefusingBox(t, fx, "home", "pi-1", list, 100)
	if got := listedRefusals(t, fx, token)[rootfsShopHost]; got.Capped {
		t.Fatalf("%s says refusals_capped for a complete list", rootfsShopHost)
	}
}

// writeCappedFleetBox writes fleet home's box pi-1 with a capped refusal
// list (101 refused, 1 listed, none of them the caller's) and a rollout
// report for hosts.
func writeCappedFleetBox(t *testing.T, fx *consoleFixture, hosts map[string]status.HostRollout) {
	t.Helper()
	b := status.Box{GeneratedAt: time.Now(), Label: "pi-1", Metrics: &status.BoxMetrics{
		ConfigRefusalsTotal: 101, ConfigRefusals: []status.ConfigRefusal{refusedAt("n.other.example.net", "no_key", 1)},
		Rollout: &status.RolloutReport{Hosts: hosts}}}
	if err := status.WriteBox(context.Background(), refusalBoxStore(fx, "home"), b); err != nil {
		t.Fatal(err)
	}
}

// The capped report is the row's box's, and only a fleet box of the caller's
// own fleet makes it (its owner can read that box's journal): a row a capped
// fleet box reports asleep is marked, and so is a row no box reports on a
// fleet with a capped box (a refused instance is the one a box does not
// report).
func TestInstanceListCappedReportIsTheRowsBoxs(t *testing.T) {
	fx, token := rootfsReadyFleetApp(t, "code-refusal-capped-box", false)
	createShops(t, fx, token, rootfsShopHost, rootfsSecondHost)
	writeCappedFleetBox(t, fx, map[string]status.HostRollout{
		rootfsShopHost: {Account: fx.sqid, App: "shop", Installed: "r1", Good: "r1", Awake: false}})
	rows := listedRefusals(t, fx, token)
	if !rows[rootfsShopHost].Capped {
		t.Fatalf("%s is asleep on the capped box pi-1 and is not marked", rootfsShopHost)
	}
	if !rows[rootfsSecondHost].Capped {
		t.Fatalf("%s is unreported on a fleet with a capped box and is not marked", rootfsSecondHost)
	}
}

// A row the capped box has awake is not refused by it: no capped REASON on a
// healthy row.
func TestInstanceListCappedReasonSkipsAwakeRows(t *testing.T) {
	fx, token := rootfsReadyFleetApp(t, "code-refusal-capped-awake", false)
	createShops(t, fx, token, rootfsShopHost, rootfsSecondHost)
	writeCappedFleetBox(t, fx, map[string]status.HostRollout{
		rootfsShopHost: {Account: fx.sqid, App: "shop", Installed: "r1", Serving: "r1", Good: "r1", Awake: true}})
	rows := listedRefusals(t, fx, token)
	if got := rows[rootfsShopHost]; got.Capped || got.Refusal != nil {
		t.Fatalf("%s is awake on the capped box and carries capped=%v %s", rootfsShopHost, got.Capped, got.Raw)
	}
	// The control: the unreported row on the same fleet is still marked, so
	// the awake row is skipped for being awake and not for a dead join.
	if !rows[rootfsSecondHost].Capped {
		t.Fatalf("the control %s is not marked: the join did not read the capped box", rootfsSecondHost)
	}
}

// A platform box carries many tenants: its capped list is mostly other
// accounts' refusals, and a customer cannot read its journal. It never puts
// the capped report on a caller's row, whether the box reports the row
// asleep or does not report it at all.
func TestInstanceListCappedReasonNeverOnPlatformBoxes(t *testing.T) {
	fx, token := rootfsReadyFleetApp(t, "code-refusal-capped-platform", false)
	createShops(t, fx, token, rootfsShopHost, rootfsSecondHost)
	b := status.Box{GeneratedAt: time.Now(), Label: "ie-1", Metrics: &status.BoxMetrics{
		ConfigRefusalsTotal: 101, ConfigRefusals: []status.ConfigRefusal{refusedAt("n.other.example.net", "no_key", 1)},
		Rollout: &status.RolloutReport{Hosts: map[string]status.HostRollout{
			rootfsShopHost: {Account: fx.sqid, App: "shop", Installed: "r1", Good: "r1", Awake: false}}}}}
	if err := status.WriteBox(context.Background(), fx.rel, b); err != nil {
		t.Fatal(err)
	}
	for host, got := range listedRefusals(t, fx, token) {
		if got.Capped || got.Refusal != nil {
			t.Fatalf("%s carries capped=%v %s from a capped platform box", host, got.Capped, got.Raw)
		}
	}
}
