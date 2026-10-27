package console

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/release"
)

// alertNowFixture is newPerfFixture (the console on the real S3 client over
// s3fake) with Paul an operator holding a grant, and the alert mail
// captured, so a pass runs through fx.srv.alertPass as the watcher runs it.
func alertNowFixture(t *testing.T) (*consoleFixture, *perfLatency, *[]sentMail) {
	t.Helper()
	fx, lat := newPerfFixture(t)
	if err := fx.st.SetGrantToken("paul@keymail.dev", "grant-p", time.Now()); err != nil {
		t.Fatal(err)
	}
	sent := &[]sentMail{}
	fx.srv.sendApp = func(_ context.Context, token, to, subject, body string) (string, error) {
		*sent = append(*sent, sentMail{token, to, subject, body})
		return "msg-1", nil
	}
	return fx, lat, sent
}

// publishAlert writes st as its box's alert object in the bucket under the
// fake, replacing what is there as the agent's CAS publish does.
func publishAlert(t *testing.T, rel release.Store, st metrics.AlertState) {
	t.Helper()
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	putAlertBody(t, rel, metrics.AlertKey(st.Box), b)
}

func putAlertBody(t *testing.T, rel release.Store, key string, b []byte) {
	t.Helper()
	etag := ""
	if _, cur, err := rel.Get(context.Background(), key); err == nil {
		etag = cur
	}
	if _, err := rel.Put(context.Background(), key, b, etag); err != nil {
		t.Fatal(err)
	}
}

func boxAlert(box, rule string, rs metrics.RuleState) metrics.AlertState {
	return metrics.AlertState{V: 1, Box: box, UpdatedAt: time.Date(2026, 10, 26, 10, 5, 0, 0, time.UTC),
		Rules: map[string]metrics.RuleState{rule: rs}}
}

var alertNowFiredAt = time.Date(2026, 10, 26, 10, 0, 0, 0, time.UTC)

func alertNowPass(t *testing.T, fx *consoleFixture) {
	t.Helper()
	if err := fx.srv.alertPass(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func wantFiring(t *testing.T, fx *consoleFixture, want []FiringAlert) {
	t.Helper()
	got, known := fx.srv.alertsNow.Firing()
	if !known {
		t.Fatal("the projection is unknown after a pass")
	}
	if len(got) != len(want) {
		t.Fatalf("firing = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].Box != want[i].Box || got[i].Rule != want[i].Rule || !got[i].Since.Equal(want[i].Since) {
			t.Fatalf("firing = %+v, want %+v", got, want)
		}
	}
}

// TestAlertsNowFiringThenClearedWithARecipientChange: what is firing comes
// from the alert objects, not from alert_seen. After the recipients change
// and the alert clears, alert_seen still says Paul was told it fired (the
// history the dashboard must not read), and the projection is empty.
func TestAlertsNowFiringThenClearedWithARecipientChange(t *testing.T) {
	fx, _, sent := alertNowFixture(t)
	publishAlert(t, fx.rel, boxAlert("box-1", "disk", metrics.RuleState{Firing: true, Value: 0.95, FiredAt: alertNowFiredAt}))
	alertNowPass(t, fx)
	wantFiring(t, fx, []FiringAlert{{Box: "box-1", Rule: "disk", Since: alertNowFiredAt}})
	if len(*sent) != 1 {
		t.Fatalf("sent %d mails, want 1 to Paul", len(*sent))
	}

	if err := fx.st.SetGrantToken("paul@keymail.dev", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetOperator("ann@example.com", true); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetGrantToken("ann@example.com", "grant-a", time.Now()); err != nil {
		t.Fatal(err)
	}
	publishAlert(t, fx.rel, boxAlert("box-1", "disk", metrics.RuleState{Firing: false, Value: 0.5}))
	alertNowPass(t, fx)
	wantFiring(t, fx, nil)
	seen, known, err := fx.st.AlertSeen("box-1", "disk", "paul@keymail.dev")
	if err != nil {
		t.Fatal(err)
	}
	if !known || !seen {
		t.Fatalf("alert_seen for Paul = seen %v known %v; the test needs the stale firing row it pins", seen, known)
	}
}

// TestAlertsNowGeoipIsOneEntry: a geoip firing writes six alert_seen rows
// (geoip and geoip@1 to geoip@5) and is one firing entry.
func TestAlertsNowGeoipIsOneEntry(t *testing.T) {
	fx, _, _ := alertNowFixture(t)
	publishAlert(t, fx.rel, boxAlert("box-1", "geoip", metrics.RuleState{Firing: true, Value: 2, FiredAt: alertNowFiredAt}))
	alertNowPass(t, fx)
	for code := 1; code <= 5; code++ {
		rule := "geoip@" + strconv.Itoa(code)
		seen, known, err := fx.st.AlertSeen("box-1", rule, "paul@keymail.dev")
		if err != nil {
			t.Fatal(err)
		}
		if !known || seen != (code == 2) {
			t.Errorf("alert_seen %s = seen %v known %v", rule, seen, known)
		}
	}
	wantFiring(t, fx, []FiringAlert{{Box: "box-1", Rule: "geoip", Since: alertNowFiredAt}})
}

// TestAlertsNowKeepsABoxWhoseReadFailedAndDropsAGoneBox: a box whose object
// cannot be read or parsed keeps its last entries; a box whose object is
// gone drops out.
func TestAlertsNowKeepsABoxWhoseReadFailedAndDropsAGoneBox(t *testing.T) {
	fx, lat, _ := alertNowFixture(t)
	key := metrics.AlertKey("box-1")
	publishAlert(t, fx.rel, boxAlert("box-1", "disk", metrics.RuleState{Firing: true, Value: 0.95, FiredAt: alertNowFiredAt}))
	publishAlert(t, fx.rel, boxAlert("box-2", "mem", metrics.RuleState{Firing: true, Value: 0.97}))
	before := time.Now()
	alertNowPass(t, fx)
	got, _ := fx.srv.alertsNow.Firing()
	if len(got) != 2 || got[1].Box != "box-2" || got[1].Since.Before(before) {
		t.Fatalf("firing = %+v, want box-1/disk and box-2/mem (since the pass, as it has no FiredAt)", got)
	}
	// box-2's mem has no FiredAt: every later pass keeps the since it had.
	mem := got[1]

	// A read the bucket refuses keeps the box.
	rec := recordS3(lat, func(q s3Req) bool { return q.Method == http.MethodGet && q.Key == key })
	alertNowPass(t, fx)
	wantFiring(t, fx, []FiringAlert{{Box: "box-1", Rule: "disk", Since: alertNowFiredAt}, mem})
	if rec.touching(key) == 0 {
		t.Fatal("the pass never asked for box-1's object")
	}

	// An object that does not parse keeps the box too.
	recordS3(lat, nil)
	putAlertBody(t, fx.rel, key, []byte("{not json"))
	alertNowPass(t, fx)
	wantFiring(t, fx, []FiringAlert{{Box: "box-1", Rule: "disk", Since: alertNowFiredAt}, mem})

	// A gone object drops the box.
	if err := fx.rel.Delete(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	alertNowPass(t, fx)
	wantFiring(t, fx, []FiringAlert{mem})
}

// TestAlertsNowUnknownBeforeTheFirstPass: a fresh console does not know what
// is firing; a failed listing leaves it unknown; a pass over an empty prefix
// knows that nothing is.
func TestAlertsNowUnknownBeforeTheFirstPass(t *testing.T) {
	fx, lat, _ := alertNowFixture(t)
	if got, known := fx.srv.alertsNow.Firing(); known || len(got) != 0 {
		t.Fatalf("fresh console: firing %+v known %v, want unknown", got, known)
	}
	recordS3(lat, func(q s3Req) bool { return q.Key == "" && q.Prefix == alertPrefix })
	if err := fx.srv.alertPass(context.Background()); err == nil {
		t.Fatal("a pass whose listing is refused returned nil")
	}
	if _, known := fx.srv.alertsNow.Firing(); known {
		t.Fatal("a failed listing made the projection known")
	}
	recordS3(lat, nil)
	alertNowPass(t, fx)
	wantFiring(t, fx, nil)
}

// TestAlertsNowWithoutKeymailStaysUnknownAndReadsNothing: with no sender
// the watcher does nothing at all, so it reads nothing and knows nothing.
func TestAlertsNowWithoutKeymailStaysUnknownAndReadsNothing(t *testing.T) {
	fx, lat, _ := alertNowFixture(t)
	publishAlert(t, fx.rel, boxAlert("box-1", "disk", metrics.RuleState{Firing: true, FiredAt: alertNowFiredAt}))
	fx.srv.sendApp = nil
	rec := recordS3(lat, nil)
	alertNowPass(t, fx)
	if reqs := rec.all(); len(reqs) != 0 {
		t.Errorf("a pass with no sender made S3 requests: %+v", reqs)
	}
	if got, known := fx.srv.alertsNow.Firing(); known || len(got) != 0 {
		t.Errorf("firing %+v known %v, want unknown", got, known)
	}
}

// TestAlertNowSetBoxReplaces pins setBox and Firing (not acceptance: a unit
// test of alertNow): a box's entries are replaced, cleared rules go, the
// result is sorted and a copy.
func TestAlertNowSetBoxReplaces(t *testing.T) {
	a := newAlertNow()
	t0 := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	a.setBox("b", map[string]metrics.RuleState{"mem": {Firing: true}, "disk": {Firing: true, FiredAt: t0}, "cpu": {}}, t0.Add(time.Minute))
	a.setBox("a", map[string]metrics.RuleState{"lag": {Firing: true, FiredAt: t0}}, t0)
	a.markKnown()
	got, known := a.Firing()
	want := []FiringAlert{{"a", "lag", t0}, {"b", "disk", t0}, {"b", "mem", t0.Add(time.Minute)}}
	if !known || !slices.Equal(got, want) {
		t.Fatalf("firing = %+v known %v, want %+v", got, known, want)
	}
	got[0].Box = "changed"
	a.setBox("b", map[string]metrics.RuleState{"mem": {Firing: true}}, t0.Add(time.Hour))
	got, _ = a.Firing()
	want = []FiringAlert{{"a", "lag", t0}, {"b", "mem", t0.Add(time.Minute)}}
	if !slices.Equal(got, want) {
		t.Fatalf("firing = %+v, want %+v (a copy, disk cleared, mem keeps its since)", got, want)
	}
	a.keepOnly(map[string]bool{"b": true})
	if got, _ = a.Firing(); len(got) != 1 || got[0].Box != "b" {
		t.Fatalf("after keepOnly(b): %+v", got)
	}
}
