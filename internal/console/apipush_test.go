package console

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/pushsubmit"
	"github.com/carlosframework/platform/internal/status"
)

// pushWorld is storeFixture: titogo in bab (the ops account), owned by
// paul@keymail.dev (a platform operator: the ops account's owner), with
// alice@keymail.dev a member, and one instance record.
type pushWorld struct {
	fx    *consoleFixture
	alice string
	paul  string
}

const pushHost = "a.titogo.example.com"

func newPushWorld(t *testing.T, code string) *pushWorld {
	t.Helper()
	fx, alice := storeFixture(t, code)
	paul := cliToken(t, fx, "paul@keymail.dev", code+"-paul")
	if err := provision.CreateRecord(context.Background(), fx.rel, provision.Record{Schema: 1, Host: pushHost, Slug: "a", App: "titogo",
		Account: "bab", Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	return &pushWorld{fx: fx, alice: alice, paul: paul}
}

func (w *pushWorld) box(t *testing.T, label string, armed bool) {
	t.Helper()
	b := status.CollectBox(nil, status.Probes{MachineID: label}, time.Now())
	b.Label = label
	b.Metrics = &status.BoxMetrics{RouteVersions: map[string]string{pushHost: "v1"}, PusherArmed: armed}
	if err := status.WriteBox(context.Background(), w.fx.rel, b); err != nil {
		t.Fatal(err)
	}
}

func (w *pushWorld) pause(t *testing.T, bearer string, paused bool) (int, string) {
	t.Helper()
	body := `{"paused":false}`
	if paused {
		body = `{"paused":true}`
	}
	code, _, out := rawReq(t, http.MethodPost, w.fx.ts.URL+"/api/cli/apps/bab/titogo/push/pause", bearer, body)
	return code, out
}

func (w *pushWorld) status(t *testing.T, bearer string) apiPushStatus {
	t.Helper()
	code, _, out := rawReq(t, http.MethodGet, w.fx.ts.URL+"/api/cli/apps/bab/titogo/push", bearer, "")
	if code != http.StatusOK {
		t.Fatalf("status: %d %s", code, out)
	}
	var st apiPushStatus
	if err := json.Unmarshal([]byte(out), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func (w *pushWorld) record(t *testing.T) *pushsubmit.Pause {
	t.Helper()
	body, _, err := w.fx.rel.Get(context.Background(), pushsubmit.PauseKey("bab", "titogo"))
	if err != nil {
		return nil
	}
	var p pushsubmit.Pause
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

// A member who is not a platform operator is refused with PPS-C9, and
// nothing is written; the operator is let in.
func TestPushPauseOperatorOnly(t *testing.T) {
	w := newPushWorld(t, "pushop")
	code, out := w.pause(t, w.alice, true)
	if code != http.StatusForbidden || !strings.Contains(out, pushCopy.OperatorOnly) {
		t.Fatalf("member: %d %s", code, out)
	}
	if w.record(t) != nil {
		t.Fatal("a refused pause wrote the record")
	}
	if code, out := w.pause(t, w.paul, true); code != http.StatusOK {
		t.Fatalf("operator: %d %s", code, out)
	}
	// An operator's request for an app that does not exist is the plain 404.
	code, _, _ = rawReq(t, http.MethodPost, w.fx.ts.URL+"/api/cli/apps/bab/nope/push/pause", w.paul, `{"paused":true}`)
	if code != http.StatusNotFound {
		t.Fatalf("unknown app: %d", code)
	}
	// A body that says nothing changes nothing.
	code, _, out = rawReq(t, http.MethodPost, w.fx.ts.URL+"/api/cli/apps/bab/titogo/push/pause", w.paul, `{}`)
	if code != http.StatusBadRequest || !strings.Contains(out, pushCopy.SayPaused) {
		t.Fatalf("empty body: %d %s", code, out)
	}
}

// The pause writes the record with the operator and the time, bumps the
// serial, and audits; resume writes it back.
func TestPushPauseWritesRecordAndBumpsSerial(t *testing.T) {
	w := newPushWorld(t, "pushrec")
	before := readSerialForTest(t, w.fx)
	if code, out := w.pause(t, w.paul, true); code != http.StatusOK {
		t.Fatalf("%d %s", code, out)
	}
	rec := w.record(t)
	if rec == nil || !rec.Paused || rec.By != "paul@keymail.dev" {
		t.Fatalf("record %+v", rec)
	}
	if _, err := time.Parse(time.RFC3339, rec.At); err != nil {
		t.Fatalf("at %q: %v", rec.At, err)
	}
	if after := readSerialForTest(t, w.fx); after <= before {
		t.Fatalf("serial %d -> %d, want a bump", before, after)
	}
	if code, _ := w.pause(t, w.paul, false); code != http.StatusOK {
		t.Fatal(code)
	}
	if rec := w.record(t); rec == nil || rec.Paused {
		t.Fatalf("after resume: %+v", rec)
	}
}

// The status names each fresh box hosting the app with its pusher's bit,
// and never claims grants.
func TestPushStatusShowsArmedBoxes(t *testing.T) {
	w := newPushWorld(t, "pushbox")
	if st := w.status(t, w.alice); st.Paused || len(st.Boxes) != 0 || st.GrantsShown {
		t.Fatalf("empty world: %+v", st)
	}
	w.box(t, "box-b", false)
	w.box(t, "box-a", true)
	st := w.status(t, w.alice)
	if len(st.Boxes) != 2 || st.Boxes[0] != (apiPushBox{"box-a", true}) || st.Boxes[1] != (apiPushBox{"box-b", false}) {
		t.Fatalf("boxes %+v", st.Boxes)
	}
	if st.GrantsShown {
		t.Fatal("the status claims to show grants")
	}
}

// The status is the configured pause: paused as soon as the record is
// written, whatever any agent has read.
func TestPushStatusIsConfiguredPause(t *testing.T) {
	w := newPushWorld(t, "pushcfg")
	if code, _ := w.pause(t, w.paul, true); code != http.StatusOK {
		t.Fatal(code)
	}
	st := w.status(t, w.alice)
	if !st.Paused || st.By != "paul@keymail.dev" || st.At == "" {
		t.Fatalf("status %+v", st)
	}
}
