package main

import (
	"bytes"
	"strings"
	"testing"
)

// The status leads with the pause, then a line a box, then the grants
// line; an armed box on an ungranted app is "set up", never a readiness
// claim (PPS-C4, PPS-C12).
func TestPushStatusOutput(t *testing.T) {
	var b bytes.Buffer
	printPushStatus(&b, apiPushStatus{App: "equipo", Boxes: []apiPushBox{{"box-a", true}, {"box-b", false}}})
	got := b.String()
	want := cliPushNotPaused + "\n\nbox-a  set up\nbox-b  not set up: push notifications from instances on this box fail until a platform operator sets it up\n\n" + cliPushNoGrants + "\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	for _, word := range []string{"ready", "can send", " on\n"} {
		if strings.Contains(got, word) {
			t.Fatalf("status says %q", word)
		}
	}
	b.Reset()
	printPushStatus(&b, apiPushStatus{App: "equipo", Paused: true, By: "paul@example.com", At: "2026-11-28T12:00:00Z"})
	if !strings.HasPrefix(b.String(), "Push: paused by paul@example.com at 2026-11-28T12:00:00Z\n\nNo box hosts this app yet\n") {
		t.Fatalf("paused: %q", b.String())
	}
}

// The verbs return their errors: a status with no console is an error,
// never a log.Fatal (AGENTS.md, "Writing Go here").
func TestPushCLIReturnsErrors(t *testing.T) {
	if _, err := decodePushStatus(403, []byte(`{"error":"only a platform operator can pause or resume push notifications"}`)); err == nil ||
		err.Error() != "only a platform operator can pause or resume push notifications" {
		t.Fatalf("err = %v", err)
	}
	if _, err := decodePushStatus(200, []byte(`not json`)); err == nil {
		t.Fatal("an unreadable answer is not an error")
	}
	st, err := decodePushStatus(200, []byte(`{"app":"equipo","paused":true,"by":"a@b.c","at":"x","boxes":[{"label":"b","armed":true}]}`))
	if err != nil || !st.Paused || len(st.Boxes) != 1 || !st.Boxes[0].Armed {
		t.Fatalf("%+v %v", st, err)
	}
}
