package activator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TestMemberSafeWakeReason pins the two real 2026-08-09 cases from #131 —
// each needs a different response from the member, and neither may carry
// box filesystem layout.
func TestMemberSafeWakeReason(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want []string // substrings that must appear
		deny []string // substrings that must NOT appear
	}{
		{
			"stale socket (#129)",
			errors.New(`start ledgerpay.bde.oncarlos.com: listen unix /data/exec/ledgerpay.bde.oncarlos.com/inst.sock: bind: address already in use`),
			[]string{"socket already in use", "previous run"},
			[]string{"/data", "bind:"},
		},
		{
			"nothing promoted (#130)",
			errors.New(`materialize ledgerpay.bde.oncarlos.com: no adoptable head (nothing promoted for its channel, or the head is bake-held)`),
			[]string{"nothing is promoted", "carlos channels"},
			nil,
		},
		{
			"unknown errors keep meaning, lose layout",
			errors.New(`seed h: fork/exec /opt/carlos/versions/ledgerpay/1.2.3/ledgerpay: permission denied`),
			[]string{"wake failed", "permission denied", "ledgerpay"},
			[]string{"/opt/carlos"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := memberSafeWakeReason(tc.err)
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in %q", w, got)
				}
			}
			for _, d := range tc.deny {
				if strings.Contains(got, d) {
					t.Errorf("leaked %q in %q", d, got)
				}
			}
		})
	}
}

// eventRec and fakeSink are the package's EventSink fixture.
type eventRec struct{ acct, app, host, level, msg string }

type fakeSink struct {
	apps   []eventRec
	events []eventRec
}

func (f *fakeSink) App(acct, app, host, line string) {
	f.apps = append(f.apps, eventRec{acct, app, host, "", line})
}
func (f *fakeSink) Event(acct, app, host, level, msg string) {
	f.events = append(f.events, eventRec{acct, app, host, level, msg})
}

// TestWakeOutcomesReachTheSink: the activator's wake path publishes exactly
// one member-facing event per outcome — the #131 fact, at its source. The
// route carries app+account context so the sink can key the record.
func TestWakeOutcomesReachTheSink(t *testing.T) {
	// Failure: Start refuses, the event is the member-safe rendering.
	a, b, _, _ := testActivator(t, time.Hour)
	sink := &fakeSink{}
	a.Logs = sink
	b.startErr = errors.New("listen unix /data/exec/h/inst.sock: bind: address already in use")
	rt := testRoute("ledgerpay.bde.oncarlos.com")
	rt.App = "ledgerpay"
	rt.Slug = ""
	if _, err := a.beginRequest(context.Background(), rt); err == nil {
		t.Fatal("wake should have failed")
	}
	var wakeFails []eventRec
	for _, e := range sink.events {
		if strings.Contains(e.msg, "wake failed") {
			wakeFails = append(wakeFails, e)
		}
	}
	if len(wakeFails) != 1 {
		t.Fatalf("wake-failure events: %d (%v)", len(wakeFails), sink.events)
	}
	ev := wakeFails[0]
	if ev.level != "error" || ev.host != "ledgerpay.bde.oncarlos.com" || ev.app != "ledgerpay" {
		t.Fatalf("event mis-tagged: %+v", ev)
	}
	if strings.Contains(ev.msg, "/data") || !strings.Contains(ev.msg, "socket already in use") {
		t.Fatalf("event not member-safe: %q", ev.msg)
	}

	// Success: a woke event, tagged the same way.
	a2, _, _, _ := testActivator(t, time.Hour)
	sink2 := &fakeSink{}
	a2.Logs = sink2
	rel, err := a2.beginRequest(context.Background(), rt)
	if err != nil {
		t.Fatalf("wake failed: %v", err)
	}
	rel()
	var woke bool
	for _, e := range sink2.events {
		if strings.Contains(e.msg, "instance woke") && e.level == "info" {
			woke = true
		}
	}
	if !woke {
		t.Fatalf("no woke event: %+v", sink2.events)
	}
}
