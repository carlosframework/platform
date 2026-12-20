package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// engineFixture is a console on the real S3 client over s3fake (so every
// bucket request can be recorded, conditional or not), with the alert
// senders recording (notifyFixture) on a clock the test moves. Writes go
// straight to the directory under the fake and are not counted.
type engineFixture struct {
	*notifyFixture
	lat *perfLatency
}

func newEngineFixture(t *testing.T, tweak func(*Config)) *engineFixture {
	t.Helper()
	lat := &perfLatency{}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{S3: lat, Tweak: tweak})
	return &engineFixture{notifyFixture: newNotifyFixtureOn(t, fx), lat: lat}
}

// passAt runs one engine pass at alertT0+d.
func (ef *engineFixture) passAt(t *testing.T, d time.Duration) {
	t.Helper()
	ef.now = alertT0.Add(d)
	if err := ef.srv.alertEnginePass(context.Background()); err != nil {
		t.Fatalf("pass at +%v: %v", d, err)
	}
}

// passesTo runs a pass every minute from +from to +to.
func (ef *engineFixture) passesTo(t *testing.T, from, to time.Duration) {
	t.Helper()
	for d := from; d <= to; d += time.Minute {
		ef.passAt(t, d)
	}
}

// restart forgets the engine's memory, as a new console process starts
// with none.
func (ef *engineFixture) restart() { ef.srv.alertEngine = alertEngineState{} }

func (ef *engineFixture) operator(t *testing.T, addrs ...string) {
	t.Helper()
	for _, a := range addrs {
		if err := ef.st.SetOperator(a, true); err != nil {
			t.Fatal(err)
		}
	}
}

// told records that the watcher told addr (box, rule) is firing.
func (ef *engineFixture) told(t *testing.T, box, rule, addr string, firing bool) {
	t.Helper()
	if err := ef.st.SetAlertSeen(box, rule, addr, firing); err != nil {
		t.Fatal(err)
	}
}

func (ef *engineFixture) heartbeat(t *testing.T, label string, at time.Time, m *status.BoxMetrics) {
	t.Helper()
	b, err := json.Marshal(status.Box{GeneratedAt: at, Label: label, Metrics: m})
	if err != nil {
		t.Fatal(err)
	}
	putAlertBody(t, ef.rel, "status/boxes/"+label+".json", b)
}

func (ef *engineFixture) fleetServices(t *testing.T, up map[string]bool) {
	t.Helper()
	type svc struct {
		Name string `json:"name"`
		Up   bool   `json:"up"`
	}
	var f struct {
		Services []svc `json:"services"`
	}
	for name, u := range up {
		f.Services = append(f.Services, svc{name, u})
	}
	slices.SortFunc(f.Services, func(a, b svc) int { return strings.Compare(a.Name, b.Name) })
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	putAlertBody(t, ef.rel, alertFleetKey, b)
}

// mails is what the console mailer was given, to|body each.
func (ef *engineFixture) mails() []string { return ef.mail.sentCopy() }

func (ef *engineFixture) mailsTo(addr string) []string {
	var out []string
	for _, m := range ef.mails() {
		if strings.HasPrefix(m, addr+"|") {
			out = append(out, m)
		}
	}
	return out
}

// posts is the body of each Slack or webhook send, in order.
func (ef *engineFixture) posts() []string {
	var out []string
	for _, r := range ef.hook.requests() {
		out = append(out, string(r.body))
	}
	return out
}

func (ef *engineFixture) count(t *testing.T, query string) int {
	t.Helper()
	var n int
	if err := ef.st.db.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func diskState(box string, firing bool) metrics.AlertState {
	rs := metrics.RuleState{Firing: firing, Value: 0.93}
	if firing {
		rs.FiredAt = alertT0
	} else {
		rs.Value = 0.71
	}
	return boxAlert(box, "disk", rs)
}

const (
	opA = "ops-a@example.com"
	opB = "ops-b@example.com"
)

// The forecast rule fires through Slack: nothing in the first 5 minutes
// (the incident gathers members), then one post.
func TestEnginePassFiresSlackForDiskETA(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T0/B0/secret", true)
	publishAlert(t, ef.rel, boxAlert("box-1", "disk_eta", metrics.RuleState{Firing: true, Value: 40, FiredAt: alertT0}))

	ef.passesTo(t, 0, 4*time.Minute)
	if n := len(ef.hook.requests()); n != 0 {
		t.Fatalf("%d posts before notify_at, want 0", n)
	}
	ef.passAt(t, 5*time.Minute)
	reqs := ef.hook.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d posts at minute 5, want 1", len(reqs))
	}
	for _, want := range []string{"Disk full forecast on box-1", "filling up", "Reading: 40 hours to full."} {
		if !strings.Contains(string(reqs[0].body), want) {
			t.Errorf("the Slack post lacks %q: %s", want, reqs[0].body)
		}
	}
	ef.passesTo(t, 6*time.Minute, 10*time.Minute)
	if n := len(ef.hook.requests()); n != 1 {
		t.Fatalf("%d posts by minute 10, want still 1", n)
	}
}

// R2 #4, spec §9: five idle passes make exactly the requests the budget
// allows, every read conditional: alerts/boxes/ listed every pass and each
// alert object read, status/boxes/ listed and each heartbeat and fleet.json
// read once, on the 5th. App alerts addendum §9: with a hub reporting a copy
// the rule judges, and a managed fleet with no mail-switched app, no request
// more.
func TestEnginePassFiveCycleRequests(t *testing.T) {
	ef := newEngineFixture(t, nil)
	if _, err := ef.st.CreateApp("shop", "test", alertT0); err != nil {
		t.Fatal(err)
	}
	if _, err := openTestReg(t, ef.consoleFixture).CreateFleet(registry.Fleet{Name: "own", Account: opsSqid, Bucket: "own-bucket"}); err != nil {
		t.Fatal(err)
	}
	ef.copyRuleSet(t, true, 5)
	const alerts, heartbeats = 3, 4
	for i := 1; i <= alerts; i++ {
		publishAlert(t, ef.rel, diskState(fmt.Sprintf("box-%d", i), false))
	}
	for i := 1; i <= heartbeats; i++ {
		var m *status.BoxMetrics
		if i == 1 {
			m = heartbeat("box-1", alertT0, &alertT0, true, passCopy("shop", "down", 10*time.Minute)).Metrics
		}
		ef.heartbeat(t, fmt.Sprintf("box-%d", i), alertT0, m)
	}
	ef.fleetServices(t, map[string]bool{"keymail": true})

	ef.passAt(t, 0) // warm-up: the first reads, and the first heartbeat pass
	want := map[string]int{"LIST alerts/boxes/": 5, "LIST status/boxes/": 1, "GET status/fleet.json": 1}
	for i := 1; i <= alerts; i++ {
		want[fmt.Sprintf("GET alerts/boxes/box-%d.json", i)] = 5
	}
	for i := 1; i <= heartbeats; i++ {
		want[fmt.Sprintf("GET status/boxes/box-%d.json", i)] = 1
	}
	ef.fiveCycleRequests(t, "5 idle passes", time.Minute, nil, want)
	if _, ok := ef.copyIncident(t); !ok || len(ef.copyListingRows(t)) != 1 {
		t.Fatalf("the copy was not judged: incident %v, listings %v", ok, ef.copyListingRows(t))
	}

	// Ruling R-41: a failed conditional read is not read again plainly, and
	// a failed listing with times is not listed again plainly. An alert
	// object and the status/boxes/ listing fail for five passes: the same
	// requests, the failed ones once a read. The heartbeat pass is the last
	// of the five.
	ef.fiveCycleRequests(t, "5 passes with an alert object and the heartbeat listing failing", 6*time.Minute,
		func(q s3Req) bool {
			return q.Key == "alerts/boxes/box-1.json" || (q.Key == "" && q.Prefix == alertStatusBoxesPrefix)
		},
		map[string]int{"LIST alerts/boxes/": 5, "LIST status/boxes/": 1, "GET status/fleet.json": 1,
			"GET alerts/boxes/box-1.json": 5, "GET alerts/boxes/box-2.json": 5, "GET alerts/boxes/box-3.json": 5})

	// A heartbeat run with a failed read is run again on the next pass, until
	// all of it reads: a heartbeat object failing costs the heartbeat reads on
	// every pass, once each.
	want["GET alerts/boxes/box-1.json"] = 5
	want["LIST status/boxes/"], want["GET status/fleet.json"] = 5, 5
	for i := 1; i <= heartbeats; i++ {
		want[fmt.Sprintf("GET status/boxes/box-%d.json", i)] = 5
	}
	ef.fiveCycleRequests(t, "5 passes with a heartbeat object failing", 11*time.Minute,
		func(q s3Req) bool { return q.Key == "status/boxes/box-1.json" }, want)
}

// unsupportedReads is a store whose conditional read and timed listing
// answer errors.ErrUnsupported, as a wrapper over a store without them
// does: a missing capability, not a failure.
type unsupportedReads struct{ *release.DirStore }

func (unsupportedReads) GetIfChanged(context.Context, string, string) ([]byte, string, bool, error) {
	return nil, "", false, errors.ErrUnsupported
}

func (unsupportedReads) ListMod(context.Context, string) ([]release.KeyMod, error) {
	return nil, errors.ErrUnsupported
}

// Ruling R-41: a store without the conditional read or the timed listing
// is still read, plainly; only a failure is not retried.
func TestEngineReadsUnsupportedFallsBackToPlain(t *testing.T) {
	ctx := context.Background()
	store := unsupportedReads{release.NewDirStore(t.TempDir())}
	if _, err := store.Put(ctx, "status/boxes/box-1.json", []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
	var r engineReads
	body, changed, err := r.get(ctx, store, "status/boxes/box-1.json")
	if err != nil || !changed || string(body) != `{}` {
		t.Fatalf("get = %q, %v, %v; want the object read plainly", body, changed, err)
	}
	keys, err := engineBoxKeyList(ctx, store, alertStatusBoxesPrefix, alertT0)
	if err != nil || len(keys) != 1 {
		t.Fatalf("listing = %v, %v; want the object listed plainly", keys, err)
	}
}

// fiveCycleRequests runs passes a minute apart from +from to +from+4m with
// requests matching fail refused, and checks every bucket request they made
// against want: each GET conditional, LISTs by prefix.
func (ef *engineFixture) fiveCycleRequests(t *testing.T, what string, from time.Duration, fail func(s3Req) bool, want map[string]int) {
	t.Helper()
	rec := recordS3(ef.lat, fail)
	ef.passesTo(t, from, from+4*time.Minute)
	got := map[string]int{}
	for _, q := range rec.all() {
		switch {
		case q.Key == "" && q.Method == "GET":
			got["LIST "+q.Prefix]++
		case q.Method == "GET" && q.IfNoneMatch == "":
			t.Errorf("%s: unconditional GET %s", what, q.Key)
			got["GET "+q.Key]++
		case q.Method == "GET":
			got["GET "+q.Key]++
		default:
			got[q.Method+" "+q.Key]++
		}
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("requests over %s:\n got %v\nwant %v", what, got, want)
	}
}

// R2 #6: operator A was told the fire by the watcher and B was not. The
// incident opens already notified, and only B gets a fire.
func TestEnginePassCutoverMixedRecipients(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA, opB)
	ef.told(t, "box-1", "disk", opA, true)
	publishAlert(t, ef.rel, diskState("box-1", true))

	ef.passAt(t, 0)
	if got := ef.mailsTo(opB); len(got) != 1 || !strings.Contains(got[0], "disk on box-1") {
		t.Fatalf("B got %v, want one fire for disk on box-1", got)
	}
	if got := ef.mailsTo(opA); len(got) != 0 {
		t.Fatalf("A, already told, got %v", got)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE rule = 'disk' AND closed_at IS NULL AND notified = 1`); n != 1 {
		t.Fatalf("%d open notified disk incidents, want 1", n)
	}
	ef.passesTo(t, time.Minute, 10*time.Minute)
	if got := ef.mails(); len(got) != 1 {
		t.Fatalf("mails by minute 10 = %v, want only B's fire", got)
	}
}

// R2 #6: the rule stopped firing while the watcher still owed a clear. The
// operator who was told the fire gets one clear, and no incident opens.
func TestEnginePassCutoverPendingClear(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA, opB)
	ef.told(t, "box-1", "disk", opA, true)
	ef.told(t, "box-1", "disk", opB, false)
	publishAlert(t, ef.rel, diskState("box-1", false))

	ef.passesTo(t, 0, 6*time.Minute)
	if got := ef.mailsTo(opA); len(got) != 1 || !strings.Contains(got[0], "has cleared on box-1") {
		t.Fatalf("A got %v, want one clear", got)
	}
	if got := ef.mailsTo(opB); len(got) != 0 {
		t.Fatalf("B, told it cleared, got %v", got)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents`); n != 0 {
		t.Fatalf("%d incidents, want none", n)
	}
}

// R2 #6: the cutover runs once per database. A restart finds the marker and
// queues nothing more.
func TestEnginePassCutoverSecondStartNoop(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA, opB)
	ef.told(t, "box-1", "disk", opA, true)
	publishAlert(t, ef.rel, diskState("box-1", true))
	ef.passAt(t, 0)
	rows := ef.count(t, `SELECT COUNT(*) FROM alert_outbox`)
	incidents := ef.count(t, `SELECT COUNT(*) FROM alert_incidents`)

	ef.restart()
	ef.passesTo(t, time.Minute, 3*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_outbox`); n != rows {
		t.Fatalf("outbox rows %d after a restart, want %d", n, rows)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents`); n != incidents {
		t.Fatalf("incidents %d after a restart, want %d", n, incidents)
	}
	if got := ef.mails(); len(got) != 1 {
		t.Fatalf("mails = %v, want only B's fire from the first start", got)
	}
}

// R3 #3: a fresh database (no watcher history) takes the ordinary path:
// nothing before notify_at, then the fire to every connector, Slack too.
func TestEnginePassCutoverFreshDatabaseOrdinaryPath(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T0/B0/secret", true)
	publishAlert(t, ef.rel, diskState("box-1", true))

	ef.passesTo(t, 0, 4*time.Minute)
	if n := len(ef.hook.requests()); n != 0 {
		t.Fatalf("%d posts before notify_at", n)
	}
	ef.passAt(t, 5*time.Minute)
	if n := len(ef.hook.requests()); n != 1 {
		t.Fatalf("%d posts at notify_at, want 1", n)
	}
}

// Review Focus 3: a box that never published an alert object and stops
// reporting is still flagged, from its heartbeat object alone.
func TestEnginePassNeverAlertedBoxGoesSilent(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	ef.heartbeat(t, "box-9", alertT0.Add(-20*time.Minute), nil)
	ef.heartbeat(t, "box-2", alertT0, nil)

	ef.passAt(t, 0)
	if got := ef.mails(); len(got) != 0 {
		t.Fatalf("mails at once = %v, want none before notify_at", got)
	}
	ef.passesTo(t, time.Minute, 5*time.Minute)
	got := ef.mailsTo(opA)
	if len(got) != 1 || !strings.Contains(got[0], "box-9 has stopped reporting") {
		t.Fatalf("A got %v, want one box_silent fire for box-9", got)
	}
	if strings.Contains(got[0], "box-2") {
		t.Fatalf("a reporting box is in the fire: %s", got[0])
	}
}

// A box whose alert object goes away leaves its incidents; the clear says
// "no further reports", not that it cleared.
func TestEnginePassBoxGoneCloses(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	publishAlert(t, ef.rel, diskState("box-1", true))
	ef.passesTo(t, 0, 5*time.Minute)
	fire := ef.mailsTo(opA)
	if len(fire) != 1 {
		t.Fatalf("A got %v, want the fire", fire)
	}
	for _, want := range []string{"What is wrong: The disk on box-1 is nearly full. Reading: 93%.", "How long you have:", "What to do:"} {
		if !strings.Contains(fire[0], want) {
			t.Errorf("the fire lacks %q:\n%s", want, fire[0])
		}
	}

	if err := ef.rel.Delete(context.Background(), metrics.AlertKey("box-1")); err != nil {
		t.Fatal(err)
	}
	ef.passAt(t, 6*time.Minute)
	got := ef.mailsTo(opA)
	if len(got) != 2 || !strings.Contains(got[1], "No further reports of disk nearly full on box-1") {
		t.Fatalf("A got %v, want the fire then a no further reports clear", got)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NOT NULL AND close_reason = 'box gone'`); n != 1 {
		t.Fatalf("%d incidents closed as gone, want 1", n)
	}
}

// Members whose source still answers but no longer lists them leave: a
// rule dropped from a box's object, a service dropped from fleet.json.
func TestEnginePassUnreportedMembersLeave(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	both := diskState("box-1", true)
	both.Rules["mem"] = metrics.RuleState{Firing: true, Value: 0.97, FiredAt: alertT0}
	publishAlert(t, ef.rel, both)
	ef.fleetServices(t, map[string]bool{"keymail": false, "relay": true})
	ef.passesTo(t, 0, 5*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL`); n != 3 {
		t.Fatalf("%d open incidents, want disk, mem and service_down", n)
	}

	publishAlert(t, ef.rel, diskState("box-1", true)) // mem no longer reported
	ef.fleetServices(t, map[string]bool{"relay": true})
	ef.passAt(t, 6*time.Minute)
	open := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL`)
	if open != 2 {
		t.Fatalf("%d open after mem went unreported, want disk and service_down (fleet.json is read on heartbeat passes)", open)
	}
	ef.passesTo(t, 7*time.Minute, 10*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL`); n != 1 {
		t.Fatalf("%d open after the heartbeat pass, want disk alone", n)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE rule IN ('mem', 'service_down') AND close_reason = 'box gone'`); n != 2 {
		t.Fatalf("%d of mem and service_down closed as gone, want 2", n)
	}
}

// Day one for operators (spec §5.2): each gets a confirmed email connector
// for their address, once, however many times the console starts.
func TestEnginePassSeedsOperatorEmailOnce(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA, opB)
	ef.passAt(t, 0)
	ef.passAt(t, time.Minute)
	ef.restart()
	ef.passAt(t, 2*time.Minute)

	conns, err := ef.st.AlertConnectors(alertScopeFleet)
	if err != nil {
		t.Fatal(err)
	}
	var owners []string
	for _, c := range conns {
		if c.Kind != alertConnectorEmail || !c.Confirmed {
			t.Errorf("seeded connector %+v, want a confirmed email", c)
		}
		owners = append(owners, c.OwnerAddress)
		if _, plain, err := ef.st.AlertConnectorTarget(c.ID); err != nil || plain != c.OwnerAddress {
			t.Errorf("connector %d sends to %q (%v), want its owner", c.ID, plain, err)
		}
	}
	if !slices.Equal(owners, []string{opA, opB}) {
		t.Fatalf("seeded owners %v, want one each for A and B", owners)
	}
}

// The watcher already told the only operator the fire: no fire again, and
// the clear, when it comes, is sent.
func TestEnginePassCutoverNoRefire(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	ef.told(t, "box-1", "disk", opA, true)
	publishAlert(t, ef.rel, diskState("box-1", true))
	ef.passesTo(t, 0, 10*time.Minute)
	if got := ef.mails(); len(got) != 0 {
		t.Fatalf("mails = %v, want none: A was told", got)
	}
	publishAlert(t, ef.rel, diskState("box-1", false))
	ef.passAt(t, 11*time.Minute)
	if got := ef.mailsTo(opA); len(got) != 1 || !strings.Contains(got[0], "Disk nearly full has cleared on box-1") {
		t.Fatalf("A got %v, want one clear", got)
	}
}

// Review Focus 2: the console dies after committing a fire and before
// sending it. The reopened database still owes it, and it goes once.
func TestEnginePassCrashBetweenCommitAndSend(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	publishAlert(t, ef.rel, diskState("box-1", true))
	ef.passesTo(t, 0, 4*time.Minute)

	ef.now = alertT0.Add(5 * time.Minute)
	if _, _, err := ef.srv.alertEngineStep(context.Background(), ef.now); err != nil {
		t.Fatal(err)
	}
	if got := ef.mails(); len(got) != 0 {
		t.Fatalf("the step alone sent %v", got)
	}
	var path string
	if err := ef.st.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if err := ef.st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ef.srv.store, ef.st = st, st
	ef.restart()

	if err := ef.srv.alertDrainOutbox(context.Background()); err != nil {
		t.Fatal(err)
	}
	ef.passesTo(t, 6*time.Minute, 8*time.Minute)
	if got := ef.mailsTo(opA); len(got) != 1 || !strings.Contains(got[0], "disk on box-1") {
		t.Fatalf("A got %v, want the fire exactly once", got)
	}
}

// Review Focus 5: a seal key that cannot be read holds every sealed
// connector, fires one seal_key incident, and email keeps working. The
// job status notes it without failing.
func TestEnginePassSealKeyUnreadable(t *testing.T) {
	key := filepath.Join(t.TempDir(), "alert-connectors.key")
	if err := os.WriteFile(key, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	ef := newEngineFixture(t, func(c *Config) { c.AlertSealKeyPath = key })
	ef.srv.alertSeal.Store(nil) // as a console starts: no seal until the engine opens one
	ef.operator(t, opA)
	slack := ef.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T0/B0/secret", true)

	ctx := context.Background()
	ef.now = alertT0
	if err := ef.srv.jobs.Run(ctx, "StartAlertEngine", ef.srv.alertEnginePass); err != nil {
		t.Fatal(err)
	}
	// Not a job failure (ruling R-21): the pass completes and notes it.
	if st, _ := jobStatusOf(ef.srv, "StartAlertEngine"); st.State != JobOK || st.Note != "Slack and webhook connectors are held." {
		t.Fatalf("job status %+v, want OK with the held note", st)
	}
	ef.passesTo(t, time.Minute, 5*time.Minute)
	got := ef.mailsTo(opA)
	if len(got) != 1 || !strings.Contains(got[0], "the console cannot open the key that protects their addresses") || !strings.Contains(got[0], "Email still works") {
		t.Fatalf("A got %v, want one seal_key fire", got)
	}
	if n := len(ef.hook.requests()); n != 0 {
		t.Fatalf("%d Slack posts with no usable seal", n)
	}
	if rows := ef.outbox(t, slack); len(rows) != 1 || rows[0].sent || rows[0].cat != "no seal key" {
		t.Fatalf("Slack outbox = %+v, want one row held for the seal", rows)
	}
}

// A key made fresh while sealed connectors exist: they need re-entering,
// and seal_key fires until they are.
func TestEnginePassNewSealKeyMarksReentry(t *testing.T) {
	key := filepath.Join(t.TempDir(), "alert-connectors.key")
	ef := newEngineFixture(t, func(c *Config) { c.AlertSealKeyPath = key })
	ef.srv.alertSeal.Store(nil)
	ef.operator(t, opA)
	slack := ef.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T0/B0/secret", true)

	ef.passesTo(t, 0, 5*time.Minute)
	if !ef.connector(t, slack).NeedsReentry {
		t.Fatal("a Slack connector sealed under the lost key does not need re-entering")
	}
	if got := ef.mailsTo(opA); len(got) != 1 || !strings.Contains(got[0], "the console cannot open the key that protects their addresses") {
		t.Fatalf("A got %v, want one seal_key fire", got)
	}
}

// Ruling R-38: a process made the new key and stopped before marking the
// connectors sealed under the lost one. The next process finds a key
// already there, so nothing says the key is new; its first pass still
// tries every sealed target, marks the one it cannot open, and seal_key
// fires. A connector sealed under the key in use is left alone.
func TestEnginePassSealReconcilesAfterInterruptedKeyLoss(t *testing.T) {
	key := filepath.Join(t.TempDir(), "alert-connectors.key")
	current, created, err := openConnectorSeal(key) // the crashed process's work
	if err != nil || !created {
		t.Fatalf("make the key: created %v, %v", created, err)
	}
	ef := newEngineFixture(t, func(c *Config) { c.AlertSealKeyPath = key })
	ef.srv.alertSeal.Store(nil)
	ef.operator(t, opA)
	lost := ef.addHook(t, alertConnectorSlack, "https://hooks.slack.com/services/T0/B0/secret", true) // the fixture's own key
	sealed, err := current.Seal([]byte("https://hooks.slack.com/services/T1/B1/other"))
	if err != nil {
		t.Fatal(err)
	}
	kept, err := ef.st.AddAlertConnector(alertConnector{Scope: alertScopeFleet, Kind: alertConnectorSlack, Name: "kept",
		Confirmed: true}, sealed, "")
	if err != nil {
		t.Fatal(err)
	}

	ef.passesTo(t, 0, 5*time.Minute)
	if !ef.connector(t, lost).NeedsReentry {
		t.Fatal("a connector the key cannot open does not need re-entering")
	}
	if ef.connector(t, kept).NeedsReentry {
		t.Fatal("a connector sealed under the key in use was marked")
	}
	if got := ef.mailsTo(opA); len(got) != 1 || !strings.Contains(got[0], "the console cannot open the key that protects their addresses") {
		t.Fatalf("A got %v, want one seal_key fire", got)
	}
}

// Spec §5.2, R2 #2, R-23: on a host-claim console the engine is off. It
// logs that and returns before any read or write, and the job drops off the
// list as the other off-on-host-claim workers do.
func TestEngineRefusesInHostClaim(t *testing.T) {
	beat := filepath.Join(t.TempDir(), "alert-engine.beat")
	ef := newEngineFixture(t, func(c *Config) { c.AlertEngineBeatPath = beat })
	ef.operator(t, opA)
	ef.told(t, "box-1", "disk", opA, true)
	publishAlert(t, ef.rel, diskState("box-1", true))
	ef.srv.cfg.HostClaim = true
	rec := recordS3(ef.lat, nil)

	var logs strings.Builder
	restore := captureLogTo(&logs)
	done := make(chan struct{})
	go func() { defer close(done); ef.srv.RunClaimWorker(context.Background(), "StartAlertEngine") }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		restore()
		t.Fatal("the engine on a host-claim console did not return")
	}
	restore()
	if !strings.Contains(logs.String(), "alert engine: off on a host-claim console") {
		t.Errorf("log %q does not say the engine is off", logs.String())
	}
	if st, ok := jobStatusOf(ef.srv, "StartAlertEngine"); ok {
		t.Fatalf("job still listed as %+v, want it dropped like the other off workers", st)
	}
	if reqs := rec.all(); len(reqs) != 0 {
		t.Fatalf("an engine that is off made bucket requests: %+v", reqs)
	}
	for _, table := range []string{"alert_connectors", "alert_incidents", "alert_fires", "alert_outbox", "alert_meta"} {
		if n := ef.count(t, "SELECT COUNT(*) FROM "+table); n != 0 {
			t.Errorf("%s has %d rows from an engine that is off", table, n)
		}
	}
	if _, err := os.Stat(beat); !os.IsNotExist(err) {
		t.Errorf("an engine that is off wrote its beat (%v)", err)
	}
}

// The dashboard's view is the firing members: unknown before the first
// pass, the box's FiredAt as since, the console's own box_silent with them,
// and empty once cleared.
func TestEnginePassFeedsAlertsNow(t *testing.T) {
	ef := newEngineFixture(t, nil)
	if _, known := ef.srv.alertsNow.Firing(); known {
		t.Fatal("known before any pass")
	}
	firedAt := alertT0.Add(-time.Hour)
	publishAlert(t, ef.rel, boxAlert("box-1", "disk", metrics.RuleState{Firing: true, Value: 0.95, FiredAt: firedAt}))
	ef.heartbeat(t, "box-2", alertT0.Add(-time.Hour), nil)
	ef.passAt(t, 0)
	got, known := ef.srv.alertsNow.Firing()
	if !known || len(got) != 2 || got[0].Box != "box-1" || got[0].Rule != "disk" || !got[0].Since.Equal(firedAt) ||
		got[1].Box != "box-2" || got[1].Rule != "box_silent" {
		t.Fatalf("firing %+v known %v, want box-1/disk since %v and box-2/box_silent", got, known, firedAt)
	}
	publishAlert(t, ef.rel, diskState("box-1", false))
	ef.heartbeat(t, "box-2", alertT0.Add(5*time.Minute), nil)
	ef.passesTo(t, time.Minute, 5*time.Minute)
	if got, known := ef.srv.alertsNow.Firing(); !known || len(got) != 0 {
		t.Fatalf("firing %+v known %v after the clear, want nothing", got, known)
	}
}

// Spec §8: each pass replaces the beat file the console box's agent
// watches, whole, at 0644, leaving no temp file behind.
func TestEnginePassWritesBeat(t *testing.T) {
	dir := t.TempDir()
	beat := filepath.Join(dir, "alert-engine.beat")
	ef := newEngineFixture(t, func(c *Config) { c.AlertEngineBeatPath = beat })
	for i, d := range []time.Duration{0, time.Minute} {
		ef.passAt(t, d)
		fi, err := os.Lstat(beat)
		if err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
		if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o644 {
			t.Fatalf("pass %d: beat mode %v, want a regular 0644 file", i, fi.Mode())
		}
		body, err := os.ReadFile(beat)
		if err != nil || strings.TrimSpace(string(body)) != ef.now.Format(time.RFC3339) {
			t.Fatalf("pass %d: beat says %q (%v), want %s", i, body, err, ef.now.Format(time.RFC3339))
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("beat dir holds %v (%v), want the beat alone", entries, err)
	}
}

// Review Focus 4: an operator no connector reaches is named in a job-status
// note from the daily check on, every pass, until a check finds them
// reachable again. The job stays OK (ruling R-26).
func TestEnginePassNamesUnreachableOperators(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA, opB)
	ctx := context.Background()
	run := func(d time.Duration) JobStatus {
		t.Helper()
		ef.now = alertT0.Add(d)
		if err := ef.srv.jobs.Run(ctx, "StartAlertEngine", ef.srv.alertEnginePass); err != nil {
			t.Fatal(err)
		}
		st, _ := jobStatusOf(ef.srv, "StartAlertEngine")
		return st
	}
	if st := run(0); st.State != JobOK {
		t.Fatalf("first pass %+v, want OK: both were seeded", st)
	}
	var connB int64
	if err := ef.st.db.QueryRow(`SELECT id FROM alert_connectors WHERE owner_address = ?`, opB).Scan(&connB); err != nil {
		t.Fatal(err)
	}
	if _, err := ef.st.db.Exec(`UPDATE alert_connectors SET suspended_at = ? WHERE id = ?`, alertT0.Unix(), connB); err != nil {
		t.Fatal(err)
	}
	if st := run(time.Minute); st.State != JobOK || st.Note != "" {
		t.Fatalf("pass within the day %+v, want OK with no note until the daily check", st)
	}
	named := func(st JobStatus) bool {
		return st.State == JobOK && strings.Contains(st.Note, opB) && !strings.Contains(st.Note, opA)
	}
	for _, d := range []time.Duration{24 * time.Hour, 24*time.Hour + time.Minute, 24*time.Hour + 5*time.Minute} {
		if st := run(d); !named(st) {
			t.Fatalf("pass at +%v %+v, want OK with a note naming B alone", d, st)
		}
	}
	if err := ef.st.ResumeAlertConnector(connB); err != nil {
		t.Fatal(err)
	}
	if st := run(24*time.Hour + 6*time.Minute); st.State != JobOK || st.Note != "" {
		t.Fatalf("pass after B is reachable %+v, want OK with no note", st)
	}
}

// Ruling R-20: seeding runs every pass, so an operator made after the
// console started is reached from the next pass.
func TestEnginePassSeedsALaterOperator(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	ef.passAt(t, 0)
	ef.operator(t, opB)
	ef.passAt(t, time.Minute)
	conns, err := ef.st.AlertConnectors(alertScopeFleet)
	if err != nil {
		t.Fatal(err)
	}
	var owners []string
	for _, c := range conns {
		owners = append(owners, c.OwnerAddress)
	}
	if !slices.Equal(owners, []string{opA, opB}) {
		t.Fatalf("owners %v a minute after B was made, want A and B", owners)
	}
}

// Ruling R-24: each address is seeded once ever. The cutover's seeding
// records it too; an operator who deletes their connector does not get it
// back, on the next pass or after a restart, while a new operator is still
// seeded.
func TestEnginePassSeedsEachAddressOnce(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	ef.passAt(t, 0) // the cutover seeds A
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_meta WHERE k = 'seeded:`+opA+`'`); n != 1 {
		t.Fatalf("%d seeded markers for A after the cutover, want 1", n)
	}
	conns, err := ef.st.AlertConnectors(alertScopeFleet)
	if err != nil || len(conns) != 1 {
		t.Fatalf("connectors %+v (%v), want A's", conns, err)
	}
	if err := ef.st.DeleteAlertConnector(alertScopeFleet, conns[0].ID); err != nil {
		t.Fatal(err)
	}
	ef.passAt(t, time.Minute)
	ef.restart()
	ef.passAt(t, 2*time.Minute)
	ef.operator(t, opB)
	ef.passAt(t, 3*time.Minute)
	conns, err = ef.st.AlertConnectors(alertScopeFleet)
	if err != nil {
		t.Fatal(err)
	}
	if len(conns) != 1 || conns[0].OwnerAddress != opB {
		t.Fatalf("connectors %+v, want B's alone: A deleted theirs", conns)
	}
}

// Ruling R-26: a revoked operator's seeded connector goes with their seeded
// marker, so granting them again seeds them again.
func TestEnginePassRevokedOperatorIsSeededOnRegrant(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA, opB)
	ef.passAt(t, 0)
	var connB int64
	if err := ef.st.db.QueryRow(`SELECT id FROM alert_connectors WHERE owner_address = ?`, opB).Scan(&connB); err != nil {
		t.Fatal(err)
	}
	if err := ef.st.SetOperator(opB, false); err != nil {
		t.Fatal(err)
	}
	ef.now = alertT0.Add(time.Minute)
	ef.queue(t, connB, 0, alertKindClear, fireNote())
	ef.passAt(t, time.Minute) // the drain finds B revoked
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_connectors WHERE owner_address = '`+opB+`'`); n != 0 {
		t.Fatalf("%d connectors for revoked B, want none", n)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_meta WHERE k = 'seeded:`+opB+`'`); n != 0 {
		t.Fatalf("B's seeded marker survived the revocation")
	}
	if got := ef.mailsTo(opB); len(got) != 0 {
		t.Fatalf("revoked B got %v", got)
	}
	ef.operator(t, opB)
	ef.passAt(t, 2*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_connectors WHERE owner_address = '`+opB+`' AND confirmed_at != 0`); n != 1 {
		t.Fatalf("%d confirmed connectors for re-granted B, want 1", n)
	}
}

// ageObject sets key's modification time in the bucket under the fake.
func (ef *engineFixture) ageObject(t *testing.T, key string, mod time.Time) {
	t.Helper()
	ds, ok := ef.rel.(*deletableStore)
	if !ok {
		t.Fatalf("fixture bucket is %T", ef.rel)
	}
	if err := os.Chtimes(filepath.Join(ds.root, filepath.FromSlash(key)), mod, mod); err != nil {
		t.Fatal(err)
	}
}

// Ruling R-25: heartbeat objects are never deleted, so one not written for a
// day leaves the listing, as status.LoadBoxes drops it. Its box_silent
// incident closes as gone on the next heartbeat pass, with the clear sent.
func TestEnginePassHeartbeatPastTheHorizonCloses(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	ef.heartbeat(t, "box-9", alertT0.Add(-time.Hour), nil)
	ef.passesTo(t, 0, 5*time.Minute)
	if got := ef.mailsTo(opA); len(got) != 1 {
		t.Fatalf("A got %v, want the box_silent fire", got)
	}
	ef.ageObject(t, "status/boxes/box-9.json", alertT0.Add(-48*time.Hour))
	ef.passesTo(t, 6*time.Minute, 9*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'box_silent'`); n != 1 {
		t.Fatalf("closed before the heartbeat pass")
	}
	ef.passAt(t, 10*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE rule = 'box_silent' AND close_reason = 'box gone'`); n != 1 {
		t.Fatalf("%d box_silent incidents closed as gone, want 1", n)
	}
	got := ef.mailsTo(opA)
	if len(got) != 2 || !strings.Contains(got[1], "No further reports of box silent on box-9") {
		t.Fatalf("A got %v, want the fire then a no further reports clear", got)
	}
}

// Ruling R-25: a corrupt object past the horizon is not read at all, so it
// neither blocks cert_expiring (which waits for every listed heartbeat) nor
// counts toward the key cap.
func TestEnginePassStaleCorruptHeartbeatIsNotListed(t *testing.T) {
	ef := newEngineFixture(t, nil)
	expiring := &status.BoxMetrics{Aliases: map[string]status.AliasReading{
		"shop.example.com": {Route: "shop.example.com", CertExpiresAt: alertT0.Add(3 * 24 * time.Hour).Unix()}}}
	ef.heartbeat(t, "box-1", alertT0, expiring)
	putAlertBody(t, ef.rel, "status/boxes/box-old.json", []byte("{not json"))
	ef.ageObject(t, "status/boxes/box-old.json", alertT0.Add(-48*time.Hour))
	ef.now = alertT0
	if err := ef.srv.jobs.Run(context.Background(), "StartAlertEngine", ef.srv.alertEnginePass); err != nil {
		t.Fatal(err)
	}
	if st, _ := jobStatusOf(ef.srv, "StartAlertEngine"); st.State != JobOK {
		t.Fatalf("job %+v, want OK: the stale object is not read", st)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'cert_expiring'`); n != 1 {
		t.Fatalf("%d open cert_expiring incidents, want 1", n)
	}
	if r := ef.srv.alertEngine.reads; r.listedBoxes["box-old"] || !r.listedBoxes["box-1"] {
		t.Fatalf("listed boxes %v, want box-1 and not box-old", r.listedBoxes)
	}
}

// A failed step does not hold up rows already owed: the drain runs anyway,
// and the beat is not written, so engine_silent can still trip.
func TestEnginePassDrainsWhenTheListingFails(t *testing.T) {
	beat := filepath.Join(t.TempDir(), "alert-engine.beat")
	ef := newEngineFixture(t, func(c *Config) { c.AlertEngineBeatPath = beat })
	ef.operator(t, opA)
	ef.passAt(t, 0)
	if err := os.Remove(beat); err != nil {
		t.Fatal(err)
	}
	conns, err := ef.st.AlertConnectors(alertScopeFleet)
	if err != nil || len(conns) != 1 {
		t.Fatalf("connectors %+v (%v), want A's", conns, err)
	}
	ef.now = alertT0.Add(time.Minute)
	ef.queue(t, conns[0].ID, 0, alertKindClear, fireNote())
	recordS3(ef.lat, func(q s3Req) bool { return q.Key == "" && q.Prefix == alertPrefix })
	if err := ef.srv.alertEnginePass(context.Background()); err == nil {
		t.Fatal("a pass whose listing failed returned nil")
	}
	if got := ef.mailsTo(opA); len(got) != 1 {
		t.Fatalf("A got %v, want the queued row delivered", got)
	}
	if _, err := os.Stat(beat); !os.IsNotExist(err) {
		t.Errorf("a pass whose step failed wrote the beat (%v)", err)
	}
}

// ---- a failed read closes nothing ------------------------------------------

// openAndQuiet asserts rule's incident is still open and that no clear has
// been queued: a source that could not be read is not a source that
// stopped reporting.
func (ef *engineFixture) openAndQuiet(t *testing.T, rule string) {
	t.Helper()
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = '`+rule+`'`); n != 1 {
		t.Fatalf("%d open %s incidents after a failed read, want 1", n, rule)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_outbox WHERE kind = 'clear'`); n != 0 {
		t.Fatalf("%d clears queued after a failed read, want none", n)
	}
}

func TestEnginePassJunkAlertObjectKeepsItsIncident(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	publishAlert(t, ef.rel, diskState("box-1", true))
	ef.passesTo(t, 0, 5*time.Minute)
	putAlertBody(t, ef.rel, metrics.AlertKey("box-1"), []byte("{not json"))
	ef.passesTo(t, 6*time.Minute, 8*time.Minute)
	ef.openAndQuiet(t, "disk")
	publishAlert(t, ef.rel, diskState("box-1", true))
	key := metrics.AlertKey("box-1")
	recordS3(ef.lat, func(q s3Req) bool { return q.Method == "GET" && q.Key == key })
	ef.passesTo(t, 9*time.Minute, 11*time.Minute)
	ef.openAndQuiet(t, "disk")
}

func TestEnginePassCorruptHeartbeatKeepsBoxSilent(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	ef.heartbeat(t, "box-9", alertT0.Add(-time.Hour), nil)
	ef.passesTo(t, 0, 5*time.Minute)
	putAlertBody(t, ef.rel, "status/boxes/box-9.json", []byte("{not json"))
	ef.passesTo(t, 6*time.Minute, 15*time.Minute) // two heartbeat passes
	ef.openAndQuiet(t, "box_silent")
}

func TestEnginePassUnparsableFleetKeepsServiceDown(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	ef.fleetServices(t, map[string]bool{"keymail": false})
	ef.passesTo(t, 0, 5*time.Minute)
	putAlertBody(t, ef.rel, alertFleetKey, []byte("{not json"))
	ef.passesTo(t, 6*time.Minute, 15*time.Minute)
	ef.openAndQuiet(t, "service_down")
}

func TestEnginePassUnreadHeartbeatKeepsCertExpiring(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	expiring := &status.BoxMetrics{Aliases: map[string]status.AliasReading{
		"shop.example.com": {Route: "shop.example.com", CertExpiresAt: alertT0.Add(3 * 24 * time.Hour).Unix()}}}
	ef.heartbeat(t, "box-1", alertT0, expiring)
	ef.heartbeat(t, "box-2", alertT0, nil)
	ef.passesTo(t, 0, 5*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'cert_expiring'`); n != 1 {
		t.Fatalf("%d open cert_expiring incidents, want 1", n)
	}
	putAlertBody(t, ef.rel, "status/boxes/box-1.json", []byte("{not json"))
	ef.passesTo(t, 6*time.Minute, 10*time.Minute)
	ef.openAndQuiet(t, "cert_expiring")
}

// certReadings is a heartbeat's metrics serving hosts, each with a
// certificate expiring 3 days after alertT0.
func certReadings(hosts ...string) *status.BoxMetrics {
	m := &status.BoxMetrics{Aliases: map[string]status.AliasReading{}}
	for _, h := range hosts {
		m.Aliases[h] = status.AliasReading{Route: h, CertExpiresAt: alertT0.Add(3 * 24 * time.Hour).Unix()}
	}
	return m
}

// Ruling R-40b: a box whose heartbeat has gone stale is left out of the
// certificate readings, which is not the same as its host no longer being
// served. A host only it reported stays a member of the open incident;
// fresh boxes are still judged, so a fresh box's expiring host still fires.
func TestEnginePassStaleHeartbeatKeepsCertExpiring(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	ef.heartbeat(t, "box-1", alertT0, certReadings("shop.example.com"))
	ef.heartbeat(t, "box-2", alertT0, nil)
	ef.passesTo(t, 0, 5*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE closed_at IS NULL AND rule = 'cert_expiring'`); n != 1 {
		t.Fatalf("%d open cert_expiring incidents, want 1", n)
	}
	// box-1 stops reporting; box-2 goes on. Past 15 minutes box-1 is stale,
	// and from minute 20 box-2 serves a host of its own expiring.
	for m := 6; m <= 30; m++ {
		var metrics *status.BoxMetrics
		if m >= 20 {
			metrics = certReadings("pay.example.com")
		}
		ef.heartbeat(t, "box-2", alertT0.Add(time.Duration(m)*time.Minute), metrics)
		ef.passAt(t, time.Duration(m)*time.Minute)
	}
	var members string
	if err := ef.st.db.QueryRow(`SELECT members FROM alert_incidents WHERE closed_at IS NULL AND rule = 'cert_expiring'`).Scan(&members); err != nil {
		t.Fatalf("no open cert_expiring incident with box-1 stale: %v", err)
	}
	if !strings.Contains(members, "shop.example.com") || !strings.Contains(members, "pay.example.com") {
		t.Fatalf("members %s, want the stale box's host kept and the fresh box's host joined", members)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_fires WHERE rule = 'cert_expiring' AND subject = 'pay.example.com'`); n != 1 {
		t.Fatalf("%d fires for the fresh box's expiring host, want 1", n)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_outbox WHERE kind = 'clear'`); n != 0 {
		t.Fatalf("%d clears queued while box-1 is stale, want none", n)
	}
}

// Ruling R-40b: with no listed box stale, a host no fresh box serves any
// more is gone, and its incident closes as no further reports.
func TestEnginePassCertHostGoneWithNoStaleBox(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	for m := 0; m <= 15; m++ {
		var metrics *status.BoxMetrics
		if m < 6 {
			metrics = certReadings("shop.example.com")
		}
		ef.heartbeat(t, "box-1", alertT0.Add(time.Duration(m)*time.Minute), metrics)
		ef.passAt(t, time.Duration(m)*time.Minute)
	}
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE rule = 'cert_expiring' AND close_reason = 'box gone'`); n != 1 {
		t.Fatalf("%d cert_expiring incidents closed as gone, want 1", n)
	}
}

// An alert object that does not parse is stepped over: the box beside it
// still fires, and the junk box's state is left as it was.
func TestEnginePassSurvivesJunk(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	putAlertBody(t, ef.rel, "alerts/boxes/box-junk.json", []byte("{not json"))
	publishAlert(t, ef.rel, diskState("box-1", true))
	ef.passesTo(t, 0, 5*time.Minute)
	if got := ef.mailsTo(opA); len(got) != 1 || !strings.Contains(got[0], "disk on box-1") {
		t.Fatalf("A got %v, want box-1's fire", got)
	}
}

// Fable branch R1 P3-2: a box alert object naming a console rule's kind,
// with a subject or without, opens nothing, by the pass or the cutover:
// the console judges those kinds, so a box's signal for one could never
// leave its incident.
func TestEnginePassBoxObjectConsoleKindsIgnored(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	firing := metrics.RuleState{Firing: true, Value: 1, FiredAt: alertT0}
	publishAlert(t, ef.rel, metrics.AlertState{V: 1, Box: "box-1", UpdatedAt: alertT0,
		Rules: map[string]metrics.RuleState{"seal_key@x": firing, "mailer_unarmed": firing, "disk": firing}})
	ef.told(t, "box-1", "mailer_unarmed", opA, true)
	ef.passesTo(t, 0, 10*time.Minute)
	if n := ef.count(t, `SELECT COUNT(*) FROM alert_incidents WHERE rule IN ('seal_key@x', 'mailer_unarmed')`); n != 0 {
		t.Fatalf("%d incidents from a box object's console kinds, want none", n)
	}
	got := ef.mailsTo(opA)
	if len(got) != 1 || !strings.Contains(got[0], "disk") {
		t.Fatalf("mails = %v, want box-1's disk fire alone", got)
	}
}

// The view carries each incident's ID and level and the signal's value, and
// the console's own rules (a certificate and a silent box here) reach it.
func TestAlertsNowCarriesIncidentAndConsoleRules(t *testing.T) {
	ef := newEngineFixture(t, nil)
	ef.operator(t, opA)
	publishAlert(t, ef.rel, boxAlert("box-1", "disk", metrics.RuleState{Firing: true, Value: 0.95, FiredAt: alertT0}))
	ef.heartbeat(t, "box-2", alertT0.Add(-time.Hour), nil)
	ef.heartbeat(t, "box-3", alertT0, certReadings("www.example.com"))
	ef.passAt(t, 0)
	incidents, err := ef.st.RecentAlertIncidents(alertScopeFleet, 10)
	if err != nil {
		t.Fatal(err)
	}
	open := map[string]alertIncident{}
	for _, in := range incidents {
		open[in.Rule] = in
	}
	got, _ := ef.srv.alertsNow.Firing()
	seen := map[string]FiringAlert{}
	for _, a := range got {
		seen[a.Rule] = a
	}
	disk := seen["disk"]
	if in := open["disk"]; in.ID == 0 || disk.Box != "box-1" || disk.IncidentID != in.ID || disk.Level != in.Level ||
		!disk.HasValue || disk.Value != 0.95 {
		t.Errorf("disk = %+v, incident %+v", disk, in)
	}
	if c, ok := seen["cert_expiring"]; !ok || c.Box != "www.example.com" || c.IncidentID != open["cert_expiring"].ID {
		t.Errorf("cert_expiring = %+v in %+v", c, got)
	}
	if s, ok := seen["box_silent"]; !ok || s.Box != "box-2" || s.IncidentID != open["box_silent"].ID {
		t.Errorf("box_silent = %+v in %+v", s, got)
	}
	// A console restart forgets the engine's memory: a console rule's start
	// is the incident's opening, not the time of the first pass after it.
	ef.restart()
	ef.passAt(t, 10*time.Minute)
	got, _ = ef.srv.alertsNow.Firing()
	found := false
	for _, a := range got {
		if a.Rule == "cert_expiring" {
			found = true
			if !a.Since.Equal(open["cert_expiring"].OpenedAt) {
				t.Errorf("cert_expiring since %v after a restart, want %v", a.Since, open["cert_expiring"].OpenedAt)
			}
		}
	}
	if !found {
		t.Errorf("cert_expiring missing after a restart: %+v", got)
	}
}

// The callout names the incident in the rule's own words, with a link to it.
func TestDashboardAlertItemExplainsItself(t *testing.T) {
	ef := newEngineFixture(t, nil)
	c := signInOperator(t, ef.consoleFixture)
	ef.operator(t, opA)
	publishAlert(t, ef.rel, boxAlert("box-1", "disk", metrics.RuleState{Firing: true, Value: 0.95, FiredAt: alertT0}))
	ef.passAt(t, 0)
	incidents, err := ef.st.RecentAlertIncidents(alertScopeFleet, 10)
	if err != nil || len(incidents) != 1 {
		t.Fatalf("incidents %+v, %v", incidents, err)
	}
	body := dashGet(t, ef.consoleFixture, c)
	items := dashItems(t, body)
	if len(items) != 1 {
		t.Fatalf("items = %q", items)
	}
	href := fmt.Sprintf(`href="%s"`, alertIncidentHref(incidents[0].ID))
	for _, want := range []string{alertRuleTitle("disk"), "box-1", html.EscapeString(alertRuleCopy("disk", "what_to_do")), href} {
		if !strings.Contains(items[0], want) {
			t.Errorf("the item lacks %q:\n%s", want, items[0])
		}
	}
	if strings.Contains(body, "is firing on") {
		t.Errorf("the old wording is still on the page")
	}
}

// A console rule reaches the callout: a certificate expiring in 3 days.
func TestDashboardConsoleRuleReachesCallout(t *testing.T) {
	ef := newEngineFixture(t, nil)
	c := signInOperator(t, ef.consoleFixture)
	ef.operator(t, opA)
	ef.heartbeat(t, "box-1", alertT0, certReadings("www.example.com"))
	ef.passAt(t, 0)
	if callout := dashCallout(t, dashGet(t, ef.consoleFixture, c)); !strings.Contains(callout, alertRuleTitle("cert_expiring")) {
		t.Errorf("the callout lacks the certificate rule:\n%s", callout)
	}
}
