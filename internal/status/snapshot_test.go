package status

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

// TestBoxMetricsCarryThePlatformSelfUpdateState proves Task 5's three new
// Probes fields (Platform, SystemChannel, System) reach Box.Metrics, reach
// the wire under their json names, count toward the "something is known"
// emptiness guard on their own, and — like every other Metrics field — never
// reach the public fleet feed.
func TestBoxMetricsCarryThePlatformSelfUpdateState(t *testing.T) {
	at := time.Date(2026, 9, 6, 9, 0, 0, 0, time.UTC)
	p := Probes{Release: "v1", Platform: "linux-arm64", SystemChannel: "canary",
		System: &SystemState{Channel: "canary", Version: "v2", PromotedAt: at, Outcome: "rolled-back", Reason: "gate", At: at}}
	b := CollectBox(nil, p, at)
	if b.Metrics == nil || b.Metrics.Platform != "linux-arm64" || b.Metrics.SystemChannel != "canary" || b.Metrics.System == nil || b.Metrics.System.Outcome != "rolled-back" {
		t.Fatalf("metrics = %+v", b.Metrics)
	}
	out, _ := json.Marshal(b)
	for _, want := range []string{`"platform":"linux-arm64"`, `"system_channel":"canary"`, `"outcome":"rolled-back"`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("json lacks %s: %s", want, out)
		}
	}
	// A box with only the new fields is not "empty".
	b2 := CollectBox(nil, Probes{Platform: "linux-arm64"}, at)
	if b2.Metrics == nil {
		t.Fatal("platform alone must produce a metrics block")
	}
	// The public fleet feed still never carries the metrics block.
	s := release.NewDirStore(t.TempDir())
	if err := WriteBox(context.Background(), s, b); err != nil {
		t.Fatal(err)
	}
	f, err := BuildFleet(context.Background(), s, nil, at, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	fb, _ := json.Marshal(f)
	if strings.Contains(string(fb), "system_channel") || strings.Contains(string(fb), "rolled-back") {
		t.Fatalf("fleet.json leaked the private metrics: %s", fb)
	}
}

// TestCollectBoxCarriesTheLayoutReport pins Task 5's Probes.Layout: it
// round-trips through CollectBox into Box.Metrics.Layout and onto the wire
// under its json names, and a Probes with none produces no "layout" key at
// all — the same "unknown stays absent, never a guess" rule every other
// Metrics field follows.
func TestCollectBoxCarriesTheLayoutReport(t *testing.T) {
	at := time.Date(2026, 9, 25, 9, 0, 0, 0, time.UTC)
	report := &LayoutReport{
		Mode: "nested",
		Rows: map[string]RowLayout{
			"h.example.com": {Layout: "nested"},
			"f.example.com": {Layout: "foreign", Reason: `db "x" socket "y" are neither the flat nor the nested defaults`},
			"q.example.com": {Layout: "nested", Note: "migrated at 2026-10-06T00:00:00Z: kept aside /data/layout/aside/q.example.com/creds.q-1-ab"},
		},
	}
	b := CollectBox(nil, Probes{Layout: report}, at)
	if b.Metrics == nil || b.Metrics.Layout == nil {
		t.Fatalf("metrics.layout missing: %+v", b.Metrics)
	}
	if b.Metrics.Layout.Mode != "nested" {
		t.Errorf("mode = %q, want nested", b.Metrics.Layout.Mode)
	}
	if row := b.Metrics.Layout.Rows["h.example.com"]; row.Layout != "nested" || row.Reason != "" {
		t.Errorf("h.example.com row = %+v", row)
	}
	if row := b.Metrics.Layout.Rows["f.example.com"]; row.Layout != "foreign" || row.Reason == "" {
		t.Errorf("f.example.com row = %+v", row)
	}
	out, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"layout":{"mode":"nested"`, `"h.example.com":{"layout":"nested"}`, `"f.example.com":{"layout":"foreign","reason":`, `"q.example.com":{"layout":"nested","note":"migrated at`} {
		if !strings.Contains(string(out), want) {
			t.Errorf("json lacks %s: %s", want, out)
		}
	}

	// A Probes with no Layout at all publishes no "layout" key — not the
	// field present-and-null, absent entirely, same as every other Metrics
	// field with nothing to report.
	b2 := CollectBox(nil, Probes{Release: "v1"}, at)
	out2, err := json.Marshal(b2)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out2), `"layout"`) {
		t.Fatalf("layout key present with no Layout probe: %s", out2)
	}
}

// TestRootfsReadyIsPrivateMetrics pins rootfs apps Plan 2 Task 8: the box's
// rootfs_ready and rootfs_blocked reach the private metrics block under
// their json names, are absent when unset, and never reach the public
// fleet feed (BuildFleet copies Box's fields by name and never Metrics).
func TestRootfsReadyIsPrivateMetrics(t *testing.T) {
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	ready := CollectBox(nil, Probes{MachineID: "machine-1", Release: "v1", RootfsReady: true, RootfsBlocked: ""}, at)
	if ready.Metrics == nil || !ready.Metrics.RootfsReady || ready.Metrics.RootfsBlocked != "" {
		t.Fatalf("metrics = %+v", ready.Metrics)
	}
	out, _ := json.Marshal(ready)
	if !strings.Contains(string(out), `"rootfs_ready":true`) || strings.Contains(string(out), `"rootfs_blocked"`) {
		t.Errorf("json = %s", out)
	}
	blocked := CollectBox(nil, Probes{MachineID: "machine-2", Release: "v1", RootfsBlocked: "cgroup-strict"}, at)
	out, _ = json.Marshal(blocked)
	if strings.Contains(string(out), `"rootfs_ready"`) || !strings.Contains(string(out), `"rootfs_blocked":"cgroup-strict"`) {
		t.Errorf("json = %s", out)
	}

	s := release.NewDirStore(t.TempDir())
	for _, b := range []Box{ready, blocked} {
		if err := WriteBox(context.Background(), s, b); err != nil {
			t.Fatal(err)
		}
	}
	f, err := BuildFleet(context.Background(), s, nil, at, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	fb, _ := json.Marshal(f)
	if strings.Contains(string(fb), "rootfs") || strings.Contains(string(fb), "cgroup-strict") {
		t.Fatalf("fleet.json leaked the private rootfs facts: %s", fb)
	}
}

// TestBoxMetricsCarryAlertDelivery pins discussion #192's visibility ask: a
// box says whether its own alert rules have anywhere to deliver, an
// all-off answer is published (it is the answer that matters), the field
// alone makes a metrics block, and the public fleet feed never sees it.
func TestBoxMetricsCarryAlertDelivery(t *testing.T) {
	at := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)

	none := CollectBox(nil, Probes{Alerts: &AlertDelivery{}}, at)
	if none.Metrics == nil || none.Metrics.Alerts == nil || none.Metrics.Alerts.Delivered() {
		t.Fatalf("an all-off answer must publish as not delivered: %+v", none.Metrics)
	}
	out, _ := json.Marshal(none)
	if !strings.Contains(string(out), `"alerts":{"webhook":false,"sns":false}`) {
		t.Errorf("json lacks the explicit all-off alerts block: %s", out)
	}

	unknown := CollectBox(nil, Probes{Release: "v1"}, at)
	if unknown.Metrics == nil || unknown.Metrics.Alerts != nil {
		t.Errorf("an unasked box must publish no alerts key: %+v", unknown.Metrics)
	}

	sns := CollectBox(nil, Probes{Alerts: &AlertDelivery{SNS: true, SNSFailures: 2}}, at)
	out, _ = json.Marshal(sns)
	if !strings.Contains(string(out), `"sns":true`) || !strings.Contains(string(out), `"sns_failures":2`) {
		t.Errorf("json lacks the sns sink or its failures: %s", out)
	}

	s := release.NewDirStore(t.TempDir())
	if err := WriteBox(context.Background(), s, none); err != nil {
		t.Fatal(err)
	}
	f, err := BuildFleet(context.Background(), s, nil, at, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	fb, _ := json.Marshal(f)
	if strings.Contains(string(fb), "alerts") || strings.Contains(string(fb), "webhook") {
		t.Fatalf("fleet.json leaked the alert-sink state: %s", fb)
	}
}

// TestAlertDeliveryNotDelivered: NotDelivered is the live listing's
// "not-delivered" test, so the console and the CLI read one answer. A box
// that did not say (nil) is not "not delivered"; a configured topic whose
// client failed is unavailable, not absent.
func TestAlertDeliveryNotDelivered(t *testing.T) {
	cases := []struct {
		name string
		a    *AlertDelivery
		want bool
	}{
		{"did not say", nil, false},
		{"nothing configured", &AlertDelivery{}, true},
		{"failures but no sink", &AlertDelivery{WebhookFailures: 3}, true},
		{"webhook", &AlertDelivery{Webhook: true}, false},
		{"sns", &AlertDelivery{SNS: true}, false},
		{"sns unavailable", &AlertDelivery{SNSUnavailable: true}, false},
		{"engine beat alone is not a sink", &AlertDelivery{EngineBeat: "on"}, true},
	}
	for _, c := range cases {
		if got := c.a.NotDelivered(); got != c.want {
			t.Errorf("%s: NotDelivered() = %v, want %v", c.name, got, c.want)
		}
	}
}

// The engine-beat answer rides the private alerts block and is absent on a
// box where the backstop is not configured.
func TestAlertDeliveryCarriesEngineBeat(t *testing.T) {
	out, _ := json.Marshal(AlertDelivery{EngineBeat: "off", EngineBeatWhy: "agent runs as root"})
	if !strings.Contains(string(out), `"engine_beat":"off","engine_beat_why":"agent runs as root"`) {
		t.Errorf("json lacks the engine beat: %s", out)
	}
	out, _ = json.Marshal(AlertDelivery{})
	if strings.Contains(string(out), "engine_beat") {
		t.Errorf("an unconfigured box carries an engine beat key: %s", out)
	}
}

func TestCollectBoxCarriesGeoIP(t *testing.T) {
	box := CollectBox(nil, Probes{GeoIP: &GeoIPState{Mode: "mirror", SHA256: "abc", Type: "DBIP-City-Lite"}}, time.Now())
	if box.Metrics == nil || box.Metrics.GeoIP == nil || box.Metrics.GeoIP.SHA256 != "abc" {
		t.Fatalf("metrics = %+v", box.Metrics)
	}
	raw, err := json.Marshal(box)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"geoip":{"mode":"mirror"`) {
		t.Fatalf("json = %s", raw)
	}
	if b := CollectBox(nil, Probes{}, time.Now()); b.Metrics != nil {
		t.Fatal("no GeoIP and nothing else known must still mean no metrics block")
	}
}

func TestTheRolloutReportRidesThePrivateMetrics(t *testing.T) {
	r := &RolloutReport{Hosts: map[string]HostRollout{"a.example.com": {App: "blog", Installed: "v2", Serving: "v1", Attempt: AttemptFailed, HeldBy: "v2", Reason: ReasonHealth}}}
	box := CollectBox(nil, Probes{Rollout: r}, time.Now())
	if box.Metrics == nil || box.Metrics.Rollout == nil || box.Metrics.Rollout.Hosts["a.example.com"].HeldBy != "v2" {
		t.Fatalf("metrics = %+v", box.Metrics)
	}
	if b := CollectBox(nil, Probes{}, time.Now()); b.Metrics != nil {
		t.Fatal("the flag off publishes no rollout block and no Metrics because of it")
	}
}

// RouteServing is the build the agent started for each route (plan 5's
// ServingVersion), carried beside RouteVersions, root's install stamp.
func TestCollectBoxCarriesTheServingBuild(t *testing.T) {
	routes := []registry.Route{
		{Host: "side.titogo.bab.sidecar.internal", Kind: "sidecar", Version: "v2", ServingVersion: "v1"},
		{Host: "never.titogo.bab.sidecar.internal", Kind: "sidecar", Version: "v2"},
		{Host: "alias.example.com", Platform: true, ServingVersion: "v9"},
	}
	b := CollectBox(routes, Probes{MachineID: "m"}, time.Now())
	if b.Metrics == nil || b.Metrics.RouteServing["side.titogo.bab.sidecar.internal"] != "v1" {
		t.Fatalf("RouteServing = %+v", b.Metrics)
	}
	if _, ok := b.Metrics.RouteServing["never.titogo.bab.sidecar.internal"]; ok {
		t.Error("a route that never started has a serving build")
	}
	if _, ok := b.Metrics.RouteServing["alias.example.com"]; ok {
		t.Error("a platform alias carries a serving build")
	}
}

// TestCollectBoxCarriesEgress pins Probes.Egress (#328): root's per-host
// read-back reaches the private Metrics block under "egress", hostname
// keyed, and counts on its own toward "something is known". The public
// fleet feed never carries it.
func TestCollectBoxCarriesEgress(t *testing.T) {
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	eg := map[string]HostEgress{
		"shop-a.example.com": {Allowed: []string{"10.0.5.20"}, Refused: []string{"10.0.0.0/8: too wide"}},
		"shop-b.example.com": {State: "under_claims", Detail: "host claims are on, so this box did not apply the allow"},
	}
	b := CollectBox(nil, Probes{Egress: eg}, at)
	if b.Metrics == nil {
		t.Fatal("egress alone must produce a metrics block")
	}
	if got := b.Metrics.Egress["shop-a.example.com"]; len(got.Allowed) != 1 || got.Allowed[0] != "10.0.5.20" || len(got.Refused) != 1 {
		t.Fatalf("metrics.egress = %+v", b.Metrics.Egress)
	}
	out, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"egress":{"shop-a.example.com":{"allowed":["10.0.5.20"],"refused":["10.0.0.0/8: too wide"]}`,
		`"shop-b.example.com":{"state":"under_claims","detail":"host claims are on, so this box did not apply the allow"}`,
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("json lacks %s: %s", want, out)
		}
	}
	s := release.NewDirStore(t.TempDir())
	if err := WriteBox(context.Background(), s, b); err != nil {
		t.Fatal(err)
	}
	f, err := BuildFleet(context.Background(), s, nil, at, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	fb, _ := json.Marshal(f)
	if strings.Contains(string(fb), "egress") || strings.Contains(string(fb), "shop-a.example.com") {
		t.Fatalf("fleet.json leaked the egress read-back: %s", fb)
	}
}

// TestCollectBoxOmitsEmptyEgress: a box with no host reported (nil or an
// empty map) publishes byte-identically to one built before the field
// existed: no "egress" key, and no Metrics block on its account.
func TestCollectBoxOmitsEmptyEgress(t *testing.T) {
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	routes := []registry.Route{{Host: "shop-a.example.com", Kind: "instance", Version: "v1"}}
	base := Probes{MachineID: "m", Release: "v1"}
	want, err := json.Marshal(CollectBox(routes, base, at))
	if err != nil {
		t.Fatal(err)
	}
	for name, eg := range map[string]map[string]HostEgress{"nil": nil, "empty": {}} {
		p := base
		p.Egress = eg
		got, err := json.Marshal(CollectBox(routes, p, at))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("%s: snapshot changed:\n got %s\nwant %s", name, got, want)
		}
		if strings.Contains(string(got), "egress") {
			t.Errorf("%s: snapshot carries an egress key: %s", name, got)
		}
		if b := CollectBox(nil, Probes{Egress: eg}, at); b.Metrics != nil {
			t.Errorf("%s: no egress and nothing else known must mean no metrics block", name)
		}
	}
}

// TestCollectBoxCarriesSizeCommitted pins Probes.SizeCommittedMiB (#329):
// the sum of the awake instances' sizes reaches the private Metrics block
// as size_committed_mib and counts on its own toward "something is known";
// with no figure (nil) the snapshot is what it was before the field.
func TestCollectBoxCarriesSizeCommitted(t *testing.T) {
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	mib := int64(2304)
	b := CollectBox(nil, Probes{SizeCommittedMiB: &mib}, at)
	if b.Metrics == nil || b.Metrics.SizeCommittedMiB == nil || *b.Metrics.SizeCommittedMiB != 2304 {
		t.Fatalf("metrics = %+v, want size_committed_mib 2304", b.Metrics)
	}
	out, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"size_committed_mib":2304`) {
		t.Fatalf("json lacks size_committed_mib: %s", out)
	}
	if b := CollectBox(nil, Probes{}, at); b.Metrics != nil {
		t.Fatalf("no figure and nothing else known must mean no metrics block: %+v", b.Metrics)
	}
	routes := []registry.Route{{Host: "shop-a.example.com", Kind: "instance", Version: "v1"}}
	got, _ := json.Marshal(CollectBox(routes, Probes{MachineID: "m", Release: "v1"}, at))
	if strings.Contains(string(got), "size_committed") {
		t.Fatalf("snapshot with no figure carries the key: %s", got)
	}
}

// TestCollectBoxCarriesAliasesRead (#447, ruling 5a): a heartbeat says
// whether the box's alias read succeeded this tick, because nil Aliases is
// both "no rows" and "the read failed". AliasesRead alone attaches the
// metrics block, so a box with no alias rows still says it read them; false
// omits the key.
func TestCollectBoxCarriesAliasesRead(t *testing.T) {
	at := time.Date(2026, 10, 29, 9, 0, 0, 0, time.UTC)
	b := CollectBox(nil, Probes{AliasesRead: true}, at)
	if b.Metrics == nil || !b.Metrics.AliasesRead {
		t.Fatalf("metrics = %+v, want aliases_read", b.Metrics)
	}
	out, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"metrics":{"route_channels_reported":true,"aliases_read":true}`) {
		t.Fatalf("json lacks the aliases_read-only metrics block: %s", out)
	}
	off := CollectBox(nil, Probes{Release: "v1"}, at)
	out, err = json.Marshal(off)
	if err != nil {
		t.Fatal(err)
	}
	if off.Metrics == nil || off.Metrics.AliasesRead || strings.Contains(string(out), "aliases_read") {
		t.Fatalf("a failed read published aliases_read: %s", out)
	}
	if none := CollectBox(nil, Probes{}, at); none.Metrics != nil {
		t.Fatalf("an all-unknown Probes attached metrics: %+v", none.Metrics)
	}
}

func TestSnapshotCarriesHeldStreams(t *testing.T) {
	hs := &HeldStreams{Held: 1, Hosts: map[string]int{"a.example.com": 1}, Resumes: 2, OverCap: 3, Closes: map[string]int64{"redirect": 1}}
	box := CollectBox(nil, Probes{HeldStreams: hs}, time.Now())
	if box.Metrics == nil || box.Metrics.HeldStreams == nil || !reflect.DeepEqual(box.Metrics.HeldStreams, hs) {
		t.Fatalf("metrics = %+v", box.Metrics)
	}
	raw, _ := json.Marshal(box)
	if !strings.Contains(string(raw), `"held_streams":{"held":1,"hosts":{"a.example.com":1},"resumes":2,"over_cap":3,"closes":{"redirect":1}}`) {
		t.Fatalf("json = %s", raw)
	}
	raw, _ = json.Marshal(CollectBox(nil, Probes{GeoIP: &GeoIPState{Mode: "none"}}, time.Now()))
	if strings.Contains(string(raw), "held_streams") {
		t.Fatalf("nil HeldStreams published: %s", raw)
	}
}

func TestDemoMovedCapabilityConfigured(t *testing.T) {
	for _, ready := range []bool{false, true} {
		b := CollectBox(nil, Probes{Release: "test", DemoMovedReady: ready}, time.Now())
		found := false
		for _, c := range b.Metrics.Capabilities {
			if c == "demo-moved-v1" {
				found = true
			}
		}
		if found != ready {
			t.Fatalf("ready=%v advertised=%v", ready, found)
		}
	}
}

func TestDemoClaimSeedCapabilityConfigured(t *testing.T) {
	for _, ready := range []bool{false, true} {
		b := CollectBox(nil, Probes{DemoClaimSeedReady: ready}, time.Now())
		if !ready {
			if b.Metrics != nil {
				t.Fatal("dormant claim added metrics")
			}
			continue
		}
		if b.Metrics == nil || !reflect.DeepEqual(b.Metrics.Capabilities, []string{"demo-claim-seed-v1"}) {
			t.Fatalf("configured claim missing capability: %+v", b.Metrics)
		}
	}
	b := CollectBox(nil, Probes{Release: "test"}, time.Now())
	raw, _ := json.Marshal(b)
	if strings.Contains(string(raw), `"capabilities"`) {
		t.Fatal("dormant claim changed status JSON")
	}
}

// MailerArmed (platform mail submission plan, gap G6 (b)) reaches the
// private Metrics block, attaches it on its own, and never reaches the
// public feed's FleetBox.
func TestCollectBoxCarriesMailerArmed(t *testing.T) {
	b := CollectBox(nil, Probes{MailerArmed: true}, time.Unix(1_700_000_000, 0))
	if b.Metrics == nil || !b.Metrics.MailerArmed {
		t.Fatalf("Metrics = %+v, want MailerArmed", b.Metrics)
	}
	if b := CollectBox(nil, Probes{}, time.Unix(1_700_000_000, 0)); b.Metrics != nil && b.Metrics.MailerArmed {
		t.Fatal("an unarmed box reports armed")
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"mailer_armed":true`) {
		t.Fatalf("the box JSON lacks mailer_armed: %s", raw)
	}
}

// PusherArmed (platform push submission design §4.3) reaches the private
// Metrics block as MailerArmed does: it attaches the block on its own, is
// omitted when false, and never reaches the public feed's FleetBox.
func TestCollectBoxCarriesPusherArmed(t *testing.T) {
	b := CollectBox(nil, Probes{PusherArmed: true}, time.Unix(1_700_000_000, 0))
	if b.Metrics == nil || !b.Metrics.PusherArmed {
		t.Fatalf("Metrics = %+v, want PusherArmed", b.Metrics)
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"pusher_armed":true`) {
		t.Fatalf("the box JSON lacks pusher_armed: %s", raw)
	}
	off := CollectBox(nil, Probes{MailerArmed: true}, time.Unix(1_700_000_000, 0))
	if off.Metrics == nil || off.Metrics.PusherArmed {
		t.Fatalf("an unarmed pusher reports armed: %+v", off.Metrics)
	}
	if raw, _ := json.Marshal(off); strings.Contains(string(raw), "pusher_armed") {
		t.Fatalf("pusher_armed is not omitted when false: %s", raw)
	}
	// The public feed's box names no field of the private block by itself.
	fb := reflect.TypeOf(FleetBox{})
	for i := range fb.NumField() {
		if strings.Contains(fb.Field(i).Tag.Get("json"), "pusher_armed") {
			t.Fatal("FleetBox carries pusher_armed: it would reach the public feed")
		}
	}
}

// TestCollectBoxCarriesOfflineMoveFacts pins Probes.OfflineMove (#339): the
// facts reach the private Metrics block as offline_move, and an empty
// report (the box looked and found nothing) is still published, so a door
// can tell it from a box that cannot say.
func TestCollectBoxCarriesOfflineMoveFacts(t *testing.T) {
	at := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	facts := &OfflineMoveFacts{StaleLiveLinks: []string{"left.example.com"}, StaleLiveLinksOverflow: true}
	b := CollectBox(nil, Probes{OfflineMove: facts}, at)
	if b.Metrics == nil || b.Metrics.OfflineMove != facts {
		t.Fatalf("metrics = %+v, want the offline move facts", b.Metrics)
	}
	out, err := json.Marshal(CollectBox(nil, Probes{OfflineMove: &OfflineMoveFacts{}}, at))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"offline_move":{}`) {
		t.Fatalf("an empty report is not published: %s", out)
	}
	if b := CollectBox(nil, Probes{}, at); b.Metrics != nil {
		t.Fatalf("no facts and nothing else known must mean no metrics block: %+v", b.Metrics)
	}
}

// TestCollectBoxCarriesSeedsFloor: the seeds-floor block reaches the private
// Metrics block, counts as something known, and a box without it publishes
// what it did before.
func TestCollectBoxCarriesSeedsFloor(t *testing.T) {
	want := SeedsFloorReport{Protocol: 4, MinRelease: "v1.2.3", PrevAllowedFor: "v1.2.3", FloorState: "accepted", FloorGeneration: 7, MovesFloorState: "accepted", MovesFloorGeneration: 3}
	b := CollectBox(nil, Probes{MachineID: "m", SeedsFloor: &want}, time.Now())
	if b.Metrics == nil || b.Metrics.SeedsFloor == nil || *b.Metrics.SeedsFloor != want {
		t.Fatalf("Metrics = %+v", b.Metrics)
	}
	raw, _ := json.Marshal(b.Metrics)
	if !strings.Contains(string(raw), `"seeds_floor":{"protocol":4,"min_release":"v1.2.3"`) {
		t.Fatalf("wire = %s", raw)
	}
	if b := CollectBox(nil, Probes{MachineID: "m"}, time.Now()); b.Metrics != nil {
		t.Fatalf("an all-unknown probe attached Metrics: %+v", b.Metrics)
	}
}

// legacyCopyBox is a heartbeat as today's writer makes it: a Metrics block
// whose copies carry every legacy field (state, reason, observed time,
// workers) and none of slice 1's, padded through Name to exactly size
// bytes of json.MarshalIndent output.
func legacyCopyBox(t *testing.T, copies, size int) Box {
	t.Helper()
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	b := CollectBox(nil, Probes{Release: "v1", ReplicaCopies: copyFixture(copies, at)}, at)
	b.Label = "box-legacy"
	if size > 0 {
		b.Name = "x"
		n := len(indentJSON(t, b))
		if n > size {
			t.Fatalf("fixture is %d bytes before padding, over %d", n, size)
		}
		b.Name = strings.Repeat("x", 1+size-n)
		if got := len(indentJSON(t, b)); got != size {
			t.Fatalf("fixture is %d bytes, want %d", got, size)
		}
	}
	return b
}

// copyFixture is n down copies over ten hosts, legacy fields only.
func copyFixture(n int, at time.Time) map[string][]replicas.Copy {
	out := map[string][]replicas.Copy{}
	for i := range n {
		host := fmt.Sprintf("app-%d.example.com", i%10)
		out[host] = append(out[host], replicas.Copy{
			Host: host, Account: "acct", App: "shop", Fleet: "fleet-a", Box: fmt.Sprintf("box-%d", i),
			BootID: "boot", Incarnation: "inc", AssignmentRevision: 3, Generation: 2, Version: "v1", Digest: "sha256:abc",
			State: "down", Reason: "probe failed", ObservedAt: at.Add(-time.Minute), WorkersRunning: 1, WorkersDeclared: 2,
		})
	}
	return out
}

// addCopySample puts slice 1's fields on b in place, at their widest:
// ten-digit durations and offset timestamps with nanoseconds.
func addCopySample(b *Box, complete bool) {
	zone := time.FixedZone("", -(9*3600 + 30*60))
	at := time.Date(2026, 12, 7, 9, 0, 0, 123456789, zone)
	b.Metrics.ReplicaCopiesSampledAt = &at
	b.Metrics.ReplicaCopiesComplete = complete
	for host, copies := range b.Metrics.ReplicaCopies {
		for i := range copies {
			since := at.Add(-time.Duration(i+1) * time.Second)
			copies[i].NotRunningFor = 9_000_000_000 + int64(i)
			copies[i].NotRunningSince = &since
		}
		b.Metrics.ReplicaCopies[host] = copies
	}
}

func indentJSON(t *testing.T, b Box) []byte {
	t.Helper()
	out, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func writtenBox(t *testing.T, b Box) []byte {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	if err := WriteBox(context.Background(), s, b); err != nil {
		t.Fatal(err)
	}
	raw, _, err := s.Get(context.Background(), "status/boxes/"+b.Label+".json")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

var copySampleKeys = []string{`"replica_copies_sampled_at":`, `"replica_copies_complete":`, `"copy_fields_dropped":`, `"not_running_for":`, `"not_running_since":`}

// legacyWriteMatchesCapture is the capture-first check: the legacy bytes are
// taken before any new field exists, and never from withoutCopyFields.
func legacyWriteMatchesCapture(t *testing.T, copies, size int) {
	t.Helper()
	b := legacyCopyBox(t, copies, size)
	want := indentJSON(t, b)
	addCopySample(&b, true)
	if len(indentJSON(t, b)) <= len(want) {
		t.Fatal("the sample added nothing")
	}
	got := writtenBox(t, b)
	if string(got) != string(want) {
		t.Fatalf("written %d bytes, not the legacy %d", len(got), len(want))
	}
	for _, key := range copySampleKeys {
		if strings.Contains(string(got), key) {
			t.Errorf("legacy heartbeat carries %s", key)
		}
	}
}

func TestWriteBoxKeepsLegacyHeartbeatNearCap(t *testing.T) {
	legacyWriteMatchesCapture(t, 500, 800<<10)
}

func TestWriteBoxKeepsLegacyHeartbeatJustUnderReadCap(t *testing.T) {
	legacyWriteMatchesCapture(t, 500, 1<<20-1<<10)
}

func TestCollectBoxAttachesSampleAlone(t *testing.T) {
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	b := CollectBox(nil, Probes{ReplicaCopiesSampledAt: &at, ReplicaCopiesComplete: true}, at)
	if b.Metrics == nil || b.Metrics.ReplicaCopiesSampledAt == nil || !b.Metrics.ReplicaCopiesSampledAt.Equal(at) || !b.Metrics.ReplicaCopiesComplete {
		t.Fatalf("the sample alone must attach a metrics block carrying it: %+v", b.Metrics)
	}
	out, _ := json.Marshal(b)
	if !strings.Contains(string(out), `"replica_copies_complete":true`) || strings.Contains(string(out), `"replica_copies":`) {
		t.Fatalf("json = %s", out)
	}
	if none := CollectBox(nil, Probes{}, at); none.Metrics != nil {
		t.Fatalf("no source must keep today's shape: %+v", none.Metrics)
	}
	if legacy := CollectBox(nil, Probes{Release: "v1"}, at); legacy.Metrics == nil || legacy.Metrics.ReplicaCopiesSampledAt != nil || legacy.Metrics.ReplicaCopiesComplete {
		t.Fatalf("no source must carry no sample: %+v", legacy.Metrics)
	}
}

func TestWriteBoxSampleOnlyLastTierHasNoEmptyMetrics(t *testing.T) {
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	pad := strings.Repeat("x", 800<<10)
	none := CollectBox(nil, Probes{}, at)
	none.Label, none.Name = "box-sample-only", pad
	want := indentJSON(t, none)

	sampled := CollectBox(nil, Probes{ReplicaCopiesSampledAt: &at, ReplicaCopiesComplete: true}, at)
	sampled.Label, sampled.Name = "box-sample-only", pad
	if sampled.Metrics == nil {
		t.Fatal("fixture: the sample must attach a block")
	}
	if got := writtenBox(t, sampled); string(got) != string(want) {
		t.Fatalf("last tier is %d bytes, not the no-source %d: %s", len(got), len(want), got[len(got)-200:])
	}
}

func TestHeartbeatGrowthBound(t *testing.T) {
	const copies = 500
	b := legacyCopyBox(t, copies, 0)
	legacy := len(indentJSON(t, b))
	addCopySample(&b, true)
	grown := len(indentJSON(t, b)) - legacy
	if limit := 112*copies + 160; grown > limit {
		t.Fatalf("the sample added %d bytes, over %d", grown, limit)
	}
	t.Logf("the sample added %d bytes for %d copies", grown, copies)
}

func TestWriteBoxMarksDroppedCopyFields(t *testing.T) {
	b := legacyCopyBox(t, 500, AdditiveHeartbeatLimit-8<<10)
	addCopySample(&b, true)
	if len(indentJSON(t, b)) <= AdditiveHeartbeatLimit {
		t.Fatal("fixture: the full heartbeat must be over the bound")
	}
	got := writtenBox(t, b)
	if len(got) > AdditiveHeartbeatLimit {
		t.Fatalf("written %d bytes, over the bound", len(got))
	}
	if !strings.Contains(string(got), `"copy_fields_dropped": true`) {
		t.Fatal("no drop marker")
	}
	for _, key := range copySampleKeys[:2] {
		if strings.Contains(string(got), key) {
			t.Errorf("dropped heartbeat carries %s", key)
		}
	}
	for _, key := range copySampleKeys[3:] {
		if strings.Contains(string(got), key) {
			t.Errorf("dropped heartbeat carries %s", key)
		}
	}
	var back Box
	if err := json.Unmarshal(got, &back); err != nil {
		t.Fatal(err)
	}
	if back.Metrics == nil || !back.Metrics.CopyFieldsDropped || len(back.Metrics.ReplicaCopies["app-0.example.com"]) != 50 || back.Metrics.ReplicaCopies["app-0.example.com"][0].State != "down" {
		t.Fatalf("legacy copies must stay: %+v", back.Metrics)
	}
}

// The saved copy reports (#1969) never make a heartbeat unreadable: the
// copies go before the box's other words, and then all of them do.
func TestWriteBoxDropsSavedCopyReports(t *testing.T) {
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	with := func(b *Box, copies int) {
		addCopySample(b, true)
		b.Metrics.ReplicaStore, b.Metrics.StartRefusalsTotal = "store", 1
		b.Metrics.StartRefusals = []StartRefusal{{Host: "refused.example.com", Reason: "no_saved_copy", Since: at, Last: at}}
		b.Metrics.SavedCopies = map[string]SavedCopy{}
		for i := range copies {
			b.Metrics.SavedCopies[fmt.Sprintf("saved-%05d.example.com", i)] = SavedCopy{CreatedAt: at, CheckedAt: at}
		}
	}
	for _, tc := range []struct {
		name            string
		size, copies    int
		copiesIn, refIn bool
	}{
		{"room for all but the sample", AdditiveHeartbeatLimit - 8<<10, 10, true, true},
		{"too many copies", AdditiveHeartbeatLimit - 8<<10, 5000, false, true},
		{"no room for anything new", 1<<20 - 1<<10, 5000, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := legacyCopyBox(t, 500, tc.size)
			legacy := indentJSON(t, b)
			with(&b, tc.copies)
			got := writtenBox(t, b)
			if in := strings.Contains(string(got), "saved-00000"); in != tc.copiesIn {
				t.Errorf("saved copies written: %v", in)
			}
			for _, key := range []string{`"replica_store"`, `"start_refusals"`, `"start_refusals_total"`} {
				if in := strings.Contains(string(got), key); in != tc.refIn {
					t.Errorf("%s written: %v", key, in)
				}
			}
			if !tc.refIn && string(got) != string(legacy) {
				t.Errorf("wrote %d bytes, want the heartbeat of a box without the reports (%d)", len(got), len(legacy))
			}
			if len(b.Metrics.SavedCopies) != tc.copies || b.Metrics.ReplicaStore == "" {
				t.Error("writing altered the box")
			}
		})
	}
}

func TestWriteBoxKeepsNewFieldsUnderLimit(t *testing.T) {
	b := legacyCopyBox(t, 3, 0)
	addCopySample(&b, true)
	before := indentJSON(t, b)
	got := writtenBox(t, b)
	if string(got) != string(before) {
		t.Fatalf("a small heartbeat must be written whole: %s", got)
	}
	for _, key := range append(copySampleKeys[:2:2], copySampleKeys[3:]...) {
		if !strings.Contains(string(got), key) {
			t.Errorf("written heartbeat lacks %s", key)
		}
	}
	if strings.Contains(string(got), `"copy_fields_dropped":`) {
		t.Error("marker on a heartbeat that dropped nothing")
	}
	// Building every tier leaves b as it was.
	_ = heartbeatTiers(b)
	if after := indentJSON(t, b); string(after) != string(before) {
		t.Fatal("building the tiers altered the box")
	}
	if b.Metrics.CopyFieldsDropped || b.Metrics.ReplicaCopies["app-0.example.com"][0].NotRunningSince == nil {
		t.Fatal("building the tiers altered the box's copies")
	}
}
