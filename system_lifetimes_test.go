package main

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"
)

// cutoverReplies answers each door call with the next reply, recording the
// path and the sleeps between calls.
type cutoverReplies struct {
	replies []struct {
		status int
		body   string
	}
	paths  []string
	sleeps []time.Duration
}

func (c *cutoverReplies) post(_ context.Context, path string, _ any) (int, []byte, error) {
	c.paths = append(c.paths, path)
	r := c.replies[0]
	if len(c.replies) > 1 {
		c.replies = c.replies[1:]
	}
	return r.status, []byte(r.body), nil
}

func (c *cutoverReplies) reply(status int, body string) *cutoverReplies {
	c.replies = append(c.replies, struct {
		status int
		body   string
	}{status, body})
	return c
}

func TestSystemLifetimesCutoverCLI(t *testing.T) {
	if verb, rest, _ := systemVerb([]string{"lifetimes", "cutover", "--no-wait"}); verb != "lifetimes" || len(rest) != 2 || rest[0] != "cutover" {
		t.Fatalf("systemVerb = %q %q", verb, rest)
	}

	// The client call.
	c := (&cutoverReplies{}).reply(http.StatusOK, `{"state":"draining","at":"2026-10-22T12:00:00Z","pending":2}`)
	st, err := systemLifetimesCutover(context.Background(), c.post)
	if err != nil || st.State != "draining" || st.Pending != 2 || !st.At.Equal(time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("status = %+v, %v", st, err)
	}
	if len(c.paths) != 1 || c.paths[0] != "/api/cli/system/lifetimes/cutover" {
		t.Fatalf("asked %v", c.paths)
	}
	c = (&cutoverReplies{}).reply(http.StatusConflict, `{"error":"this console runs host claims; lifetimes are not for it"}`)
	if _, err := systemLifetimesCutover(context.Background(), c.post); err == nil || err.Error() != "this console runs host claims; lifetimes are not for it" {
		t.Fatalf("a refusal = %v", err)
	}

	// Waiting: the switching line while work finishes, once per change,
	// then the on line, polling every 5 s.
	c = (&cutoverReplies{}).
		reply(http.StatusOK, `{"state":"draining","at":"2026-10-22T12:00:00Z","pending":2}`).
		reply(http.StatusOK, `{"state":"draining","at":"2026-10-22T12:00:00Z","pending":2}`).
		reply(http.StatusOK, `{"state":"draining","at":"2026-10-22T12:00:00Z","pending":0}`).
		reply(http.StatusOK, `{"state":"on","at":"2026-10-22T12:01:30Z","pending":0}`)
	var out bytes.Buffer
	if err := waitLifetimesCutover(context.Background(), c.post, &out, true, func(d time.Duration) { c.sleeps = append(c.sleeps, d) }); err != nil {
		t.Fatal(err)
	}
	want := "instance lifetimes: switching on; 2 unit(s) of earlier work still finishing\n" +
		"instance lifetimes: switching on; 0 unit(s) of earlier work still finishing\n" +
		"instance lifetimes: on since 2026-10-22T12:01:30Z\n"
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}
	if len(c.sleeps) != 3 || c.sleeps[0] != 5*time.Second {
		t.Fatalf("sleeps = %v, want three of 5 s", c.sleeps)
	}

	// --no-wait: one call, one line.
	c = (&cutoverReplies{}).reply(http.StatusOK, `{"state":"draining","at":"2026-10-22T12:00:00Z","pending":1}`)
	out.Reset()
	if err := waitLifetimesCutover(context.Background(), c.post, &out, false, func(time.Duration) { t.Fatal("--no-wait slept") }); err != nil {
		t.Fatal(err)
	}
	if out.String() != "instance lifetimes: switching on; 1 unit(s) of earlier work still finishing\n" || len(c.paths) != 1 {
		t.Fatalf("--no-wait printed %q after %d calls", out.String(), len(c.paths))
	}
}

// A failed poll is asked again: the door is idempotent. Up to five failures
// in a row are retried; a sixth is not needed, and the fifth is returned. A
// refusal is final at once.
func TestSystemLifetimesCutoverRetriesFailedPolls(t *testing.T) {
	flaky := &cutoverReplies{}
	flaky.reply(http.StatusBadGateway, `{"error":"could not write the cutover marker. try again"}`).
		reply(http.StatusBadGateway, `{"error":"could not write the cutover marker. try again"}`).
		reply(http.StatusOK, `{"state":"on","at":"2026-10-22T12:01:30Z","pending":0}`)
	var out bytes.Buffer
	if err := waitLifetimesCutover(context.Background(), flaky.post, &out, true, func(d time.Duration) { flaky.sleeps = append(flaky.sleeps, d) }); err != nil {
		t.Fatalf("two failed polls then on = %v, want on", err)
	}
	if out.String() != "instance lifetimes: on since 2026-10-22T12:01:30Z\n" || len(flaky.paths) != 3 || len(flaky.sleeps) != 2 {
		t.Fatalf("printed %q after %d calls and %d sleeps", out.String(), len(flaky.paths), len(flaky.sleeps))
	}

	down := (&cutoverReplies{}).reply(http.StatusServiceUnavailable, `{"error":"the bucket did not answer"}`)
	if err := waitLifetimesCutover(context.Background(), down.post, &out, true, func(time.Duration) {}); err == nil || err.Error() != "the bucket did not answer" {
		t.Fatalf("five failed polls = %v, want the last error", err)
	}
	if len(down.paths) != lifetimesCutoverRetries {
		t.Fatalf("asked %d times, want %d", len(down.paths), lifetimesCutoverRetries)
	}

	refused := (&cutoverReplies{}).reply(http.StatusConflict, `{"error":"this console runs host claims; lifetimes are not for it"}`)
	if err := waitLifetimesCutover(context.Background(), refused.post, &out, true, func(time.Duration) { t.Fatal("a refusal was retried") }); err == nil || len(refused.paths) != 1 {
		t.Fatalf("a refusal = %v after %d calls, want final at once", err, len(refused.paths))
	}
}
