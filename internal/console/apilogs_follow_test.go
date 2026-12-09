package console

// #1830 slice A: a follow reads back to its cursor and no further, and an
// answer fits what a CLI reads.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/release"
)

// countLogGets counts the log chunk GETs fx's store serves.
func countLogGets(t *testing.T, fx *consoleFixture) *atomic.Int64 {
	t.Helper()
	st := fx.rel
	if d, ok := st.(*deletableStore); ok {
		st = d.Store
	}
	ds, ok := st.(*release.DirStore)
	if !ok {
		t.Fatalf("fixture store is %T, want *release.DirStore", st)
	}
	var n atomic.Int64
	ds.GetHook = func(key string) error {
		if strings.Contains(key, "/logs/") {
			n.Add(1)
		}
		return nil
	}
	t.Cleanup(func() { ds.GetHook = nil })
	return &n
}

func putLogChunk(t *testing.T, fx *consoleFixture, recs []applog.Record) {
	t.Helper()
	body, err := applog.EncodeChunk(recs)
	if err != nil {
		t.Fatal(err)
	}
	key := mustKey(t)(applog.ChunkKey(release.OpsAccount, "titogo", recs[0].Box, applog.HourOf(recs[0].TS), recs[0].Seq, len(body)))
	if _, err := fx.rel.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
}

func followLine(box string, ts time.Time, msg string) applog.Record {
	return applog.Record{TS: ts, Box: box, Host: "titogo.example.com", Stream: applog.StreamApp, Msg: msg, Seq: uint64(ts.UnixNano() / 1000)}
}

func getLogs(t *testing.T, fx *consoleFixture, token, query string) (logsResponse, int) {
	t.Helper()
	status, _, body := rawReq(t, http.MethodGet, logsURL(fx, fx.sqid, "titogo", query), token, "")
	if status != http.StatusOK {
		t.Fatalf("GET logs?%s = %d: %s", query, status, body)
	}
	var resp logsResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("bad JSON: %v", err)
	}
	return resp, len(body)
}

// A follow sends a cursor and no since. Before #1830 that read every
// retained hour on every poll; now it reads back to the cursor.
func TestAPILogsFollowReadsOnlyNearItsCursor(t *testing.T) {
	fx, token := instanceFixture(t, "code-logs-follow")
	now := time.Now().UTC()
	for i := 0; i < 30; i++ { // three hours back: never read by a follow
		putLogChunk(t, fx, []applog.Record{followLine("box1", now.Add(-3*time.Hour).Add(time.Duration(i)*time.Second), "old")})
	}
	putLogChunk(t, fx, []applog.Record{followLine("box1", now.Add(-20*time.Second), "recent")})
	tail, _ := getLogs(t, fx, token, "")
	gets := countLogGets(t, fx)
	putLogChunk(t, fx, []applog.Record{followLine("box1", now.Add(-5*time.Second), "new")})
	fr, _ := getLogs(t, fx, token, "cursor="+tail.Cursor)
	if len(fr.Records) != 1 || fr.Records[0].Msg != "new" || fr.Gap {
		t.Fatalf("follow: %+v gap=%t", fr.Records, fr.Gap)
	}
	if g := gets.Load(); g > 3 {
		t.Fatalf("a follow poll read %d chunks; the 30 old ones must not be read", g)
	}
}

// fixLogsClock pins the logs API's clock for one test.
func fixLogsClock(t *testing.T, at time.Time) {
	t.Helper()
	old := logsNow
	logsNow = func() time.Time { return at }
	t.Cleanup(func() { logsNow = old })
}

// A chunk filed under the hour before the turn carries lines past it; a
// follow from just after the turn still sees them.
func TestAPILogsFollowAcrossTheHourTurn(t *testing.T) {
	fx, token := instanceFixture(t, "code-logs-follow-turn")
	turn := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	fixLogsClock(t, turn.Add(30*time.Second))
	putLogChunk(t, fx, []applog.Record{followLine("box-a", turn.Add(2*time.Second), "a after the turn")})
	var b []applog.Record
	for i := 0; i < 6; i++ {
		b = append(b, followLine("box-b", turn.Add(-2*time.Second+time.Duration(i)*time.Second), "b"))
	}
	putLogChunk(t, fx, b) // filed under the hour before; two lines after the cursor (box-b at +2s sorts after box-a, and +3s)
	cur := applog.EncodeCursor(followLine("box-a", turn.Add(2*time.Second), ""))
	fr, _ := getLogs(t, fx, token, "cursor="+cur)
	if len(fr.Records) != 2 {
		t.Fatalf("follow across the turn: %d records, want 2", len(fr.Records))
	}
}

// A batch held across failed flushes ships late under the hour of its
// first line and can run minutes past the turn (Astra, slice A round 1):
// a follow well past the turn still sees its lines.
func TestAPILogsFollowSeesARetriedBatchPastTheTurn(t *testing.T) {
	fx, token := instanceFixture(t, "code-logs-follow-retry")
	turn := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	fixLogsClock(t, turn.Add(10*time.Minute))
	putLogChunk(t, fx, []applog.Record{followLine("box-a", turn.Add(5*time.Minute), "a")})
	var held []applog.Record
	for i := 0; i < 8; i++ { // 11:59 to 12:06, held, shipped under 11
		held = append(held, followLine("box-b", turn.Add(-time.Minute+time.Duration(i)*time.Minute), "held"))
	}
	putLogChunk(t, fx, held)
	cur := applog.EncodeCursor(followLine("box-a", turn.Add(5*time.Minute), ""))
	fr, _ := getLogs(t, fx, token, "cursor="+cur)
	if len(fr.Records) != 2 || fr.Gap {
		t.Fatalf("follow past a retried batch: %d records gap=%t, want the 12:05 and 12:06 lines", len(fr.Records), fr.Gap)
	}
}

// A follower more than an hour behind reads only the last hour and says
// gap; one 59 minutes behind does not; one whose filter matched nothing
// moves its cursor up, but never past the until it read to.
func TestAPILogsFollowFarBehindAndIdle(t *testing.T) {
	fx, token := instanceFixture(t, "code-logs-follow-behind")
	now := time.Now().UTC()
	fixLogsClock(t, now)
	putLogChunk(t, fx, []applog.Record{followLine("box1", now.Add(-30*time.Second), "recent")})
	old := applog.EncodeCursor(followLine("box1", now.Add(-5*time.Hour), ""))
	fr, _ := getLogs(t, fx, token, "cursor="+old)
	if !fr.Gap || len(fr.Records) != 1 {
		t.Fatalf("five hours behind: gap=%t records=%d", fr.Gap, len(fr.Records))
	}
	near := applog.EncodeCursor(followLine("box1", now.Add(-59*time.Minute), ""))
	if fr, _ := getLogs(t, fx, token, "cursor="+near); fr.Gap {
		t.Fatal("59 minutes behind skipped nothing and must not say gap")
	}
	idle, _ := getLogs(t, fx, token, "level=error&cursor="+old)
	c, ok := applog.DecodeCursor(idle.Cursor)
	if len(idle.Records) != 0 || !ok || !c.TS.Equal(now.Add(-followIdleAdvance)) {
		t.Fatalf("an idle follow kept an old cursor: %+v", c)
	}
	capped, _ := getLogs(t, fx, token, "level=error&until=2h&cursor="+old)
	if c, _ := applog.DecodeCursor(capped.Cursor); c.TS.After(now.Add(-2 * time.Hour)) {
		t.Fatalf("an idle follow moved past its until: %v", c.TS)
	}
	recent := applog.EncodeCursor(followLine("box1", now.Add(-time.Minute), ""))
	if c, _ := applog.DecodeCursor(mustGetCursor(t, fx, token, "level=error&cursor="+recent)); !c.TS.Equal(now.Add(-time.Minute)) {
		t.Fatalf("an idle follow moved a recent cursor: %v", c.TS)
	}
}

func mustGetCursor(t *testing.T, fx *consoleFixture, token, q string) string {
	t.Helper()
	r, _ := getLogs(t, fx, token, q)
	return r.Cursor
}

// Every CLI so far reads 1 MiB of an answer. With no max_bytes the console
// keeps under it and says truncated; max_bytes lifts the bound.
func TestAPILogsAnswerFitsWhatCLIsRead(t *testing.T) {
	fx, token := instanceFixture(t, "code-logs-bytes")
	now := time.Now().UTC()
	long := strings.Repeat("x", 1000)
	recs := make([]applog.Record, 3000)
	for i := range recs {
		recs[i] = applog.Record{TS: now.Add(-time.Minute).Add(time.Duration(i) * time.Millisecond), Box: "box1",
			Host: "titogo.example.com", Stream: applog.StreamApp, Msg: fmt.Sprintf("%d %s", i, long), Seq: uint64(1000 + i)}
	}
	putLogChunk(t, fx, recs)
	resp, size := getLogs(t, fx, token, "limit=5000")
	if size > 1<<20 || !resp.Truncated || len(resp.Records) == 0 || resp.Records[len(resp.Records)-1].Seq != 3999 {
		t.Fatalf("default answer: %d bytes, truncated=%t, %d records", size, resp.Truncated, len(resp.Records))
	}
	full, _ := getLogs(t, fx, token, "limit=5000&max_bytes=16777216")
	if len(full.Records) != 3000 || full.Truncated {
		t.Fatalf("max_bytes answer: %d records, truncated=%t", len(full.Records), full.Truncated)
	}
	small, _ := getLogs(t, fx, token, "limit=5000&max_bytes=10") // floored to 64 KiB
	if len(small.Records) == 0 || len(small.Records) > 64 || !small.Truncated {
		t.Fatalf("max_bytes under the floor answers the floor's worth: %d records", len(small.Records))
	}
}

// A follow over the byte cap keeps its oldest lines and the next poll
// carries on from the last one; a record that cannot fit is skipped so
// the cursor still moves; max_bytes clamps.
func TestAPILogsFollowPagesUnderTheByteCap(t *testing.T) {
	fx, token := instanceFixture(t, "code-logs-follow-bytes")
	now := time.Now().UTC()
	long := strings.Repeat("y", 1000)
	recs := make([]applog.Record, 1500)
	for i := range recs {
		recs[i] = applog.Record{TS: now.Add(-time.Minute).Add(time.Duration(i) * time.Millisecond), Box: "box1",
			Host: "titogo.example.com", Stream: applog.StreamApp, Msg: fmt.Sprintf("%d %s", i, long), Seq: uint64(1000 + i)}
	}
	putLogChunk(t, fx, recs)
	start := applog.EncodeCursor(applog.Record{TS: now.Add(-2 * time.Minute)})
	seen := 0
	cur := start
	for page := 0; page < 4 && seen < 1500; page++ {
		fr, size := getLogs(t, fx, token, "limit=5000&cursor="+cur)
		if size > 1<<20 {
			t.Fatalf("page %d is %d bytes", page, size)
		}
		for i, r := range fr.Records {
			if r.Seq != uint64(1000+seen+i) {
				t.Fatalf("page %d record %d has seq %d, want %d", page, i, r.Seq, 1000+seen+i)
			}
		}
		seen += len(fr.Records)
		cur = fr.Cursor
	}
	if seen != 1500 {
		t.Fatalf("follow under the cap delivered %d of 1500", seen)
	}
	for v, want := range map[string]int{"": logsDefaultMaxBytes, "0": logsDefaultMaxBytes, "-5": logsDefaultMaxBytes, "x": logsDefaultMaxBytes, "2048": logsMinMaxBytes, "200000": 200000, "999999999": logsMaxMaxBytes} {
		if got := logsMaxBytesFromQuery(v); got != want {
			t.Errorf("max_bytes %q = %d, want %d", v, got, want)
		}
	}
}

// A record larger than any bound a box writes (only a forged chunk) is
// skipped with gap set and the cursor past it, so a follow keeps moving.
func TestAPILogsOversizedRecordIsSkippedWithGap(t *testing.T) {
	fx, token := instanceFixture(t, "code-logs-oversized")
	now := time.Now().UTC()
	big := followLine("box1", now.Add(-30*time.Second), strings.Repeat("z", 70<<10))
	putLogChunk(t, fx, []applog.Record{big})
	start := applog.EncodeCursor(applog.Record{TS: now.Add(-time.Minute)})
	fr, _ := getLogs(t, fx, token, "max_bytes=65536&cursor="+start)
	c, _ := applog.DecodeCursor(fr.Cursor)
	if len(fr.Records) != 0 || !fr.Gap || !fr.Truncated || c.Seq != big.Seq {
		t.Fatalf("oversized record: records=%d gap=%t cursor seq %d want %d", len(fr.Records), fr.Gap, c.Seq, big.Seq)
	}
}

// The one-hour floor is exact: a line at the floor is kept, one a second
// older is not.
func TestAPILogsFollowFloorIsExact(t *testing.T) {
	fx, token := instanceFixture(t, "code-logs-floor")
	now := time.Now().UTC().Truncate(time.Second)
	fixLogsClock(t, now)
	floor := now.Add(-followMaxBehind)
	putLogChunk(t, fx, []applog.Record{followLine("box1", floor.Add(-time.Second), "before"), followLine("box1", floor, "at")})
	old := applog.EncodeCursor(followLine("box1", now.Add(-5*time.Hour), ""))
	fr, _ := getLogs(t, fx, token, "cursor="+old)
	if !fr.Gap || len(fr.Records) != 1 || fr.Records[0].Msg != "at" {
		t.Fatalf("floor: gap=%t records=%+v", fr.Gap, fr.Records)
	}
}

// A spill chunk that does not decode fails the read, as the window's own
// chunks do; it is never a clean empty poll.
func TestAPILogsCorruptSpillChunkFails(t *testing.T) {
	fx, token := instanceFixture(t, "code-logs-spill-corrupt")
	turn := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	fixLogsClock(t, turn.Add(30*time.Second))
	key := mustKey(t)(applog.ChunkKey(release.OpsAccount, "titogo", "box-b", applog.HourOf(turn.Add(-time.Second)), 7, 9))
	if _, err := fx.rel.Put(context.Background(), key, []byte("not gzip!"), ""); err != nil {
		t.Fatal(err)
	}
	putLogChunk(t, fx, []applog.Record{followLine("box-a", turn.Add(2*time.Second), "a")})
	cur := applog.EncodeCursor(followLine("box-a", turn.Add(time.Second), ""))
	status, _, _ := rawReq(t, http.MethodGet, logsURL(fx, fx.sqid, "titogo", "cursor="+cur), token, "")
	if status != http.StatusBadGateway {
		t.Fatalf("a corrupt spill chunk answered %d, want 502", status)
	}
}
