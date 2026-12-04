package console

// The per-app session limit (passkey gate spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md
// §7.6): timed from the box's attach, ended through the hangup path so the
// box's End (and its Started) is the session's, with the attach recorded
// instead when the box says nothing; no app limit keeps the splice's limit
// exactly. The hub's appLimit seam stands in for the app's minutes.

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/interactive"
)

// ixLimitSession opens a spliced session on shop with an app limit of
// minutes (passkey approval off), and returns the CLI's and the box's
// connections.
func ixLimitSession(t *testing.T, fx *interactiveFx, minutes int) (cli, box *websocket.Conn) {
	t.Helper()
	ixPolicy(t, fx, InteractivePolicy{PasskeyOff: true, LimitSeconds: minutes * 60})
	c := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	b, _ := boxAttach(t, fx, id, boxHeader(g.Token))
	return c, b
}

// ixEndRowRaw is the one interactive-end row's detail, as stored.
func ixEndRowRaw(t *testing.T, fx *interactiveFx) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal([]byte(ixWaitEvents(t, fx, "interactive-end", 1)[0].Detail), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// At the app's limit the box gets End limit; its End, with its Started, is
// the session's, and the CLI's End names the app's limit.
func TestIxAppLimitEndsSession(t *testing.T) {
	fx := newIxFx(t, "code-ixl-ends")
	fx.srv.interactive.appLimit = 300 * time.Millisecond
	cli, box := ixLimitSession(t, fx, 30)
	if e := endOf(t, boxWant(t, box, interactive.KindEnd)); e.Reason != interactive.EndLimit {
		t.Fatalf("box end %+v, want limit", e)
	}
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	boxEnd(t, box, interactive.End{Reason: interactive.EndLimit, Exit: 137, Started: started})
	want := fmt.Sprintf(copyIxAppLimit, "shop", "30-minute")
	e := endOf(t, boxWant(t, cli, interactive.KindEnd))
	if e.Reason != interactive.EndLimit || e.Detail != want || !e.Started.Equal(started) || e.Box != "box-1" {
		t.Fatalf("CLI end %+v, want limit %q started %s", e, want, started)
	}
	d := ixEndRowRaw(t, fx)
	if d["reason"] != interactive.EndLimit || d["detail"] != want || d["started"] != started.Format(time.RFC3339) || d["attached"] != nil {
		t.Fatalf("end row %+v", d)
	}
}

// A box that sends no End within the hangup wait: the console's End, with
// Started unknown, and the attach recorded in the end row.
func TestIxAppLimitBoxSilent(t *testing.T) {
	fx := newIxFx(t, "code-ixl-silent")
	h := fx.srv.interactive
	h.appLimit, h.hangupWait = 300*time.Millisecond, 300*time.Millisecond
	before := time.Now().UTC()
	cli, box := ixLimitSession(t, fx, 120)
	if e := endOf(t, boxWant(t, box, interactive.KindEnd)); e.Reason != interactive.EndLimit {
		t.Fatalf("box end %+v, want limit", e)
	}
	e := endOf(t, boxWant(t, cli, interactive.KindEnd))
	if e.Reason != interactive.EndLimit || !e.Started.IsZero() || e.Detail != fmt.Sprintf(copyIxAppLimit, "shop", "2-hour") {
		t.Fatalf("CLI end %+v, want limit, no Started", e)
	}
	d := ixEndRowRaw(t, fx)
	attached, _ := d["attached"].(string)
	at, err := time.Parse(time.RFC3339Nano, attached)
	if d["started"] != nil || err != nil || at.Before(before.Truncate(time.Second)) || at.After(time.Now()) {
		t.Fatalf("end row %+v, want attached and no started", d)
	}
}

// No app limit: the splice's limit is exactly MaxDuration and a minute,
// and its end is the immediate one it always was (TestSpliceEndsAtTheLimit).
func TestIxNoAppLimitUnchanged(t *testing.T) {
	h := newInteractiveHub()
	h.appLimit = time.Second // replaces app limits only
	if got, app := h.sessionLimit(&hubSession{}); got != interactive.MaxDuration+time.Minute || app {
		t.Fatalf("no app limit: %s (app %v), want %s", got, app, interactive.MaxDuration+time.Minute)
	}
	h.appLimit = 0
	if got, app := h.sessionLimit(&hubSession{limit: 30 * time.Minute}); got != 30*time.Minute || !app {
		t.Fatalf("an app limit: %s (app %v)", got, app)
	}
	fx := newIxFx(t, "code-ixl-none")
	fx.srv.interactive.maxDuration = 300 * time.Millisecond
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, g := ixSessionGrant(t, fx, ixHost)
	if s := hubSessionOf(fx.srv.interactive, id); s == nil || s.limit != 0 {
		t.Fatalf("hub session %+v, want no app limit", s)
	}
	box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
	boxWant(t, box, interactive.KindEnd)
	if e := endOf(t, boxWant(t, cli, interactive.KindEnd)); e.Reason != interactive.EndLimit || e.Detail != "" {
		t.Fatalf("CLI end %+v, want limit with no Detail", e)
	}
}

// A running session keeps the limit it was admitted with: a change to the
// policy applies to the next session.
func TestIxLimitChangeMidSessionIgnored(t *testing.T) {
	fx := newIxFx(t, "code-ixl-change")
	fx.srv.interactive.appLimit = 300 * time.Millisecond
	ixPolicy(t, fx, InteractivePolicy{PasskeyOff: true, LimitSeconds: 600})
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	ixPolicy(t, fx, InteractivePolicy{PasskeyOff: true})
	id, g := ixSessionGrant(t, fx, ixHost)
	if s := hubSessionOf(fx.srv.interactive, id); s == nil || s.limit != 10*time.Minute {
		t.Fatalf("hub session %+v, want its admitted 10 minute limit", s)
	}
	box, _ := boxAttach(t, fx, id, boxHeader(g.Token))
	boxWant(t, box, interactive.KindEnd)
	boxEnd(t, box, interactive.End{Reason: interactive.EndLimit})
	if e := endOf(t, boxWant(t, cli, interactive.KindEnd)); e.Reason != interactive.EndLimit || e.Detail != fmt.Sprintf(copyIxAppLimit, "shop", "10-minute") {
		t.Fatalf("CLI end %+v, want the admitted limit", e)
	}
}

// The app limit runs from the box's attach, not from after the Open write
// to the box: a write that took longer than the whole limit (the attach
// stamped two hours back, against a one-hour limit) ends the session at
// once, rather than an hour after the write.
func TestIxAppLimitFromAttach(t *testing.T) {
	fx := newIxFx(t, "code-ixl-attach")
	h := fx.srv.interactive
	stamped := time.Now().Add(-2 * time.Hour).UTC()
	h.appLimit, h.hangupWait = time.Hour, 300*time.Millisecond
	h.attachClock = func() time.Time { return stamped }
	cli, box := ixLimitSession(t, fx, 60)
	if e := endOf(t, boxWant(t, box, interactive.KindEnd)); e.Reason != interactive.EndLimit {
		t.Fatalf("box end %+v, want limit", e)
	}
	if e := endOf(t, boxWant(t, cli, interactive.KindEnd)); e.Reason != interactive.EndLimit || e.Detail != fmt.Sprintf(copyIxAppLimit, "shop", "1-hour") {
		t.Fatalf("CLI end %+v, want the app limit", e)
	}
	if d := ixEndRowRaw(t, fx); d["attached"] != stamped.Format(time.RFC3339Nano) {
		t.Fatalf("end row %+v, want attached %s", d, stamped.Format(time.RFC3339Nano))
	}
}
