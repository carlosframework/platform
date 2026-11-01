package reqrec

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type memSink struct {
	recs         []map[string]string
	msgs, levels []string
	summaries    int // how many of recs came through EdgeSummary
}

func (m *memSink) Edge(acct, app, host, level, msg string, f map[string]string) {
	m.recs, m.msgs, m.levels = append(m.recs, f), append(m.msgs, msg), append(m.levels, level)
}

func (m *memSink) EdgeSummary(acct, app, host, level, msg string, f map[string]string) {
	m.summaries++
	m.Edge(acct, app, host, level, msg, f)
}

func TestRecorderNotFoundSampledAndCounted(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 0, 0, time.UTC)
	s := &memSink{}
	r := NewRecorder(s, func(string) []byte { return bytes.Repeat([]byte{7}, 32) }, func() time.Time { return now })
	for i := 0; i < 10000; i++ {
		r.Response(Response{Acct: "a1", App: "shop", Host: "shop.example.com", Method: "GET",
			Path: "/wp-login.php", UA: "curl/8.7.1", ClientIP: "203.0.113.7", Status: 404, Woke: i == 0, WokeKnown: true, When: now})
	}
	r.Response(Response{Acct: "a1", App: "shop", Method: "GET", Path: "/", Status: 200, WokeKnown: true, When: now})
	r.Flush(now.Add(time.Minute))
	var notfound, minute int
	for _, f := range s.recs {
		switch f["kind"] {
		case "notfound":
			notfound++
			if f["client"] != "203.0.113.0/24" || f["ua"] != "tool" || f["status"] != "404" || len(f["cid"]) != 12 {
				t.Fatalf("bad notfound fields %v", f)
			}
		case "minute":
			minute++
			if f["s404"] != "10000" || f["s2xx"] != "1" || f["wakes"] != "1" || f["wakes404"] != "1" || f["dropped_notfound"] != "9940" {
				t.Fatalf("bad minute %v", f)
			}
		}
	}
	if notfound != NotFoundPerMin || minute != 1 {
		t.Fatalf("notfound=%d minute=%d", notfound, minute)
	}
}

func TestRecorderMatchRecordsAndCap(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 0, 0, time.UTC)
	s := &memSink{}
	r := NewRecorder(s, nil, func() time.Time { return now })
	m := Match{Response: Response{Acct: "a1", App: "shop", Method: "GET", Path: "/.env", Status: 404, When: now},
		Kind: KindBlock, Tier: TierHard, RuleID: "dotenv", Ref: "ref1"}
	for i := 0; i < BlockPerMin+5; i++ {
		r.Match(m)
	}
	r.Flush(now.Add(time.Minute))
	first := s.recs[0]
	if first["kind"] != "block" || first["tier"] != "hard" || first["rule"] != "dotenv" || first["ref"] != "ref1" || s.levels[0] != "warn" {
		t.Fatalf("bad match record %v level %s", first, s.levels[0])
	}
	if _, ok := first["woke"]; ok {
		t.Error("woke written while unknown")
	}
	if first["cid"] != "" {
		t.Error("cid written without a salt")
	}
	last := s.recs[len(s.recs)-1]
	if last["kind"] != "minute" || last["block"] != fmt.Sprint(BlockPerMin+5) || last["dropped_block"] != "5" || last["dropped_watch"] != "0" {
		t.Fatalf("bad minute %v", last)
	}
}

func TestRecorderFlushOnlyCompletedMinutes(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 30, 0, time.UTC)
	s := &memSink{}
	r := NewRecorder(s, nil, func() time.Time { return now })
	r.Response(Response{Acct: "a1", App: "shop", Status: 200, When: now})
	r.Flush(now) // minute 21:07 not complete
	if len(s.recs) != 0 {
		t.Fatal("flushed an open minute")
	}
	r.Flush(now.Add(31 * time.Second))
	if len(s.recs) != 1 || s.recs[0]["minute"] != "2026-10-24T21:07:00Z" {
		t.Fatalf("got %v", s.recs)
	}
}

func TestRecorderStatusClassesAndMatchCounts(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 0, 0, time.UTC)
	s := &memSink{}
	r := NewRecorder(s, nil, func() time.Time { return now })
	for _, st := range []int{200, 204, 301, 400, 403, 404, 500, 503} {
		r.Response(Response{Acct: "a1", App: "shop", Method: "GET", Path: "/x", Status: st, When: now})
	}
	// A watch match counts as a watch and in its status class, and makes no
	// not-found record of its own even for a 404.
	r.Match(Match{Response: Response{Acct: "a1", App: "shop", Method: "GET", Path: "/y", Status: 404, Woke: true, WokeKnown: true, When: now},
		Kind: KindWatch, Tier: TierProbe, RuleID: "r"})
	r.Flush(now.Add(time.Minute))
	var min map[string]string
	var kinds []string
	for _, f := range s.recs {
		kinds = append(kinds, f["kind"])
		if f["kind"] == "minute" {
			min = f
		}
	}
	want := map[string]string{"s2xx": "2", "s3xx": "1", "s4xx": "2", "s404": "2", "s5xx": "2",
		"wakes": "1", "wakes404": "1", "block": "0", "watch": "1", "dropped_notfound": "0", "dropped_block": "0", "dropped_watch": "0",
		"m_get": "9", "m_head": "0", "m_post": "0", "m_put": "0", "m_patch": "0", "m_delete": "0", "m_options": "0", "m_other": "0"}
	for k, v := range want {
		if min[k] != v {
			t.Errorf("%s = %q, want %q (%v)", k, min[k], v, min)
		}
	}
	if min["minute"] != "2026-10-24T21:07:00Z" || s.msgs[len(s.msgs)-1] != "minute 2026-10-24T21:07:00Z" {
		t.Errorf("bad minute label %v %q", min, s.msgs[len(s.msgs)-1])
	}
	nf, w := 0, 0
	for _, k := range kinds {
		if k == "notfound" {
			nf++
		}
		if k == "watch" {
			w++
		}
	}
	// The plain 404 gets a record, the watch match gets one, the 404 under a
	// match does not get a second.
	if nf != 1 || w != 1 {
		t.Errorf("kinds %v", kinds)
	}
}

func TestRecorderNotFoundMessageAndOmittedFields(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 0, 0, time.UTC)
	s := &memSink{}
	r := NewRecorder(s, nil, func() time.Time { return now })
	r.Response(Response{Acct: "a1", App: "shop", Method: "GET", Path: "/a", Status: 404, When: now})
	f := s.recs[0]
	if s.msgs[0] != "404 GET /a" || s.levels[0] != "info" {
		t.Errorf("msg %q level %q", s.msgs[0], s.levels[0])
	}
	for _, k := range []string{"country", "cid", "qnames", "woke", "client", "env"} {
		if v, ok := f[k]; ok {
			t.Errorf("%s present as %q, want omitted", k, v)
		}
	}
	m := Match{Response: Response{Acct: "a1", App: "shop", Method: "POST", Path: "/b", Status: 403, Woke: false, WokeKnown: true, When: now},
		Kind: KindWatch, Tier: TierProbe, RuleID: "r1", Fragment: "x"}
	r.Match(m)
	if s.msgs[1] != "watch probe r1 POST /b" || s.levels[1] != "info" || s.recs[1]["woke"] != "0" || s.recs[1]["frag"] != "x" {
		t.Errorf("match record %q %q %v", s.msgs[1], s.levels[1], s.recs[1])
	}
}

func TestRecorderSaltOncePerDayAndFlushOrder(t *testing.T) {
	now := time.Date(2026, 10, 24, 23, 59, 0, 0, time.UTC)
	s := &memSink{}
	var days []string
	r := NewRecorder(s, func(day string) []byte {
		days = append(days, day)
		return []byte("salt-" + day)
	}, func() time.Time { return now })
	for i := 0; i < 5; i++ {
		r.Response(Response{Acct: "a1", App: "shop", Method: "GET", Path: "/", ClientIP: "198.51.100.9", Status: 404, When: now})
	}
	next := now.Add(2 * time.Minute) // 00:01 the next day
	r.Response(Response{Acct: "a1", App: "shop", Method: "GET", Path: "/", ClientIP: "198.51.100.9", Status: 404, When: next})
	r.Response(Response{Acct: "a1", App: "blog", Method: "GET", Path: "/", Status: 200, When: now})
	if len(days) != 2 || days[0] != "2026-10-24" || days[1] != "2026-10-25" {
		t.Fatalf("salt days %v", days)
	}
	if s.recs[0]["cid"] == s.recs[5]["cid"] {
		t.Error("cid did not change across days")
	}
	s.recs, s.msgs = nil, nil
	r.Flush(next.Add(time.Minute))
	if len(s.msgs) != 3 || s.msgs[0] != "minute 2026-10-24T23:59:00Z" || s.msgs[2] != "minute 2026-10-25T00:01:00Z" {
		t.Fatalf("flush order %v", s.msgs)
	}
	r.Flush(next.Add(time.Hour))
	if len(s.msgs) != 3 {
		t.Fatal("flushed minutes were not forgotten")
	}
}

func TestRecorderNil(t *testing.T) {
	var r *Recorder
	r.Response(Response{})
	r.Match(Match{})
	r.Flush(time.Now())
}

func TestRecorderConcurrentResponses(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 0, 0, time.UTC)
	s := &lockedSink{}
	r := NewRecorder(s, func(string) []byte { return []byte("salt") }, func() time.Time { return now })
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				r.Response(Response{Acct: "a1", App: fmt.Sprint("app", g%3), Method: "GET", Path: "/p",
					ClientIP: "203.0.113.7", Status: 404, When: now})
				if i%50 == 0 {
					r.Flush(now.Add(time.Minute))
				}
			}
		}(g)
	}
	wg.Wait()
	r.Flush(now.Add(time.Minute))
	var total int
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.recs {
		if f["kind"] == "minute" {
			var n int
			fmt.Sscan(f["s404"], &n)
			total += n
		}
	}
	if total != 16*200 {
		t.Fatalf("counted %d 404s, want %d", total, 16*200)
	}
}

type lockedSink struct {
	mu   sync.Mutex
	recs []map[string]string
}

func (l *lockedSink) Edge(acct, app, host, level, msg string, f map[string]string) {
	l.mu.Lock()
	l.recs = append(l.recs, f)
	l.mu.Unlock()
}

func (l *lockedSink) EdgeSummary(acct, app, host, level, msg string, f map[string]string) {
	l.Edge(acct, app, host, level, msg, f)
}

func TestRecorderSlowSaltDoesNotStallCounting(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 0, 0, time.UTC)
	release := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	s := &lockedSink{}
	r := NewRecorder(s, func(string) []byte {
		once.Do(func() { close(entered) })
		<-release
		return []byte("salt")
	}, func() time.Time { return now })

	slow := make(chan struct{})
	go func() {
		r.Response(Response{Acct: "a1", App: "shop", Method: "GET", Path: "/x", ClientIP: "203.0.113.7", Status: 404, When: now})
		close(slow)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("salt func never called")
	}
	fast := make(chan struct{})
	go func() {
		r.Response(Response{Acct: "a1", App: "shop", Method: "GET", Path: "/", Status: 200, When: now})
		r.Flush(now.Add(time.Minute)) // counters and flush are free of the salt wait too
		close(fast)
	}()
	select {
	case <-fast:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("a 200 response waited on the salt func")
	}
	close(release)
	select {
	case <-slow:
	case <-time.After(5 * time.Second):
		t.Fatal("the 404 never finished")
	}
}

func TestRecorderEmptySaltRetriedAfterAMinute(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 0, 0, time.UTC)
	s := &memSink{}
	calls := 0
	r := NewRecorder(s, func(string) []byte {
		calls++
		if calls == 1 {
			return nil
		}
		return []byte("salt")
	}, func() time.Time { return now })
	nf := func() {
		r.Response(Response{Acct: "a1", App: "shop", Method: "GET", Path: "/", ClientIP: "203.0.113.7", Status: 404, When: now})
	}
	nf()
	now = now.Add(30 * time.Second)
	nf() // inside the retry window: no new call
	if calls != 1 || s.recs[0]["cid"] != "" || s.recs[1]["cid"] != "" {
		t.Fatalf("calls=%d recs=%v", calls, s.recs)
	}
	now = now.Add(31 * time.Second)
	nf()
	if calls != 2 || len(s.recs[2]["cid"]) != 12 {
		t.Fatalf("calls=%d rec=%v", calls, s.recs[2])
	}
	now = now.Add(time.Hour)
	nf() // a salt that arrived is kept
	if calls != 2 {
		t.Fatalf("salt asked again: %d calls", calls)
	}
}

// TestRecorderMethodBounded: the stored method is one of a fixed few words, so
// a request line's extension method (any length, any token characters) costs
// at most "OTHER" in a record's field and message.
func TestRecorderMethodBounded(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 0, 0, time.UTC)
	s := &memSink{}
	r := NewRecorder(s, nil, func() time.Time { return now })
	huge := strings.Repeat("&", 100000)
	in := []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE", "get", "PROPFIND", huge, ""}
	want := []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE", "OTHER", "OTHER", "OTHER", "OTHER"}
	for i, m := range in {
		r.Response(Response{Acct: "a1", App: "shop", Method: m, Path: "/x", Status: 404, When: now})
		if got := s.recs[i]["method"]; got != want[i] {
			t.Errorf("method %.20q stored as %q, want %q", m, got, want[i])
		}
		if got := s.msgs[i]; got != "404 "+want[i]+" /x" {
			t.Errorf("message %.40q", got)
		}
	}
	r.Match(Match{Response: Response{Acct: "a1", App: "shop", Method: huge, Path: "/y", Status: 403, When: now},
		Kind: KindBlock, Tier: TierHard, RuleID: "r"})
	if got := s.msgs[len(s.msgs)-1]; got != "block hard r OTHER /y" || s.recs[len(s.recs)-1]["method"] != "OTHER" {
		t.Errorf("match message %.60q", got)
	}
	r.Flush(now.Add(time.Minute))
	min := s.recs[len(s.recs)-1]
	wantCounts := map[string]string{"m_get": "1", "m_head": "1", "m_post": "1", "m_put": "1", "m_patch": "1",
		"m_delete": "1", "m_options": "1", "m_other": "7"}
	for k, v := range wantCounts {
		if min[k] != v {
			t.Errorf("%s = %q, want %q", k, min[k], v)
		}
	}
}

// TestRecorderEnvironment: a record names the route's environment, which a
// route can later change, so it cannot be worked out afterwards.
func TestRecorderEnvironment(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 0, 0, time.UTC)
	s := &memSink{}
	r := NewRecorder(s, nil, func() time.Time { return now })
	r.Response(Response{Acct: "a1", App: "shop", Environment: "staging", Method: "GET", Path: "/x", Status: 404, When: now})
	r.Match(Match{Response: Response{Acct: "a1", App: "shop", Environment: "staging", Method: "GET", Path: "/y", Status: 403, When: now},
		Kind: KindWatch, Tier: TierAttack, RuleID: "r"})
	for i, f := range s.recs {
		if f["env"] != "staging" {
			t.Errorf("record %d env = %q: %v", i, f["env"], f)
		}
	}
}

// TestRecorderBlocksNotCrowdedOutByWatches: blocks and watches have their own
// allowances, so a minute of watch matches cannot take a block's record.
func TestRecorderBlocksNotCrowdedOutByWatches(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 0, 0, time.UTC)
	s := &memSink{}
	r := NewRecorder(s, nil, func() time.Time { return now })
	watch := Match{Response: Response{Acct: "a1", App: "shop", Method: "GET", Path: "/w", Status: 200, When: now},
		Kind: KindWatch, Tier: TierAttack, RuleID: "w"}
	for i := 0; i < WatchPerMin+10; i++ {
		r.Match(watch)
	}
	block := watch
	block.Kind, block.RuleID, block.Path = KindBlock, "b", "/b"
	r.Match(block)
	r.Flush(now.Add(time.Minute))
	var watches, blocks int
	var min map[string]string
	for _, f := range s.recs {
		switch f["kind"] {
		case "watch":
			watches++
		case "block":
			blocks++
		case "minute":
			min = f
		}
	}
	if watches != WatchPerMin || blocks != 1 {
		t.Fatalf("watch records %d (cap %d), block records %d", watches, WatchPerMin, blocks)
	}
	if min["dropped_watch"] != "10" || min["dropped_block"] != "0" || min["watch"] != fmt.Sprint(WatchPerMin+10) || min["block"] != "1" {
		t.Fatalf("minute %v", min)
	}
}

// TestRecorderSummariesGoThroughEdgeSummary: minute records take the sink's
// summary door, which no rate budget can refuse, and request records the
// ordinary one.
func TestRecorderSummariesGoThroughEdgeSummary(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 0, 0, time.UTC)
	s := &memSink{}
	r := NewRecorder(s, nil, func() time.Time { return now })
	r.Response(Response{Acct: "a1", App: "shop", Method: "GET", Path: "/x", Status: 404, When: now})
	r.Response(Response{Acct: "a1", App: "blog", Method: "GET", Path: "/x", Status: 200, When: now})
	if s.summaries != 0 {
		t.Fatalf("a request record went through EdgeSummary")
	}
	r.Flush(now.Add(time.Minute))
	if s.summaries != 2 || len(s.recs) != 3 {
		t.Fatalf("summaries %d of %d records", s.summaries, len(s.recs))
	}
}

// TestRecorderStampsZeroWhen: the edge leaves When unset and the recorder
// stamps it with its own clock, so the minute a request lands in is the
// recorder's minute.
func TestRecorderStampsZeroWhen(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 59, 0, time.UTC)
	s := &memSink{}
	r := NewRecorder(s, func(day string) []byte { return []byte("salt-" + day) }, func() time.Time { return now })
	for i := 0; i < NotFoundPerMin+5; i++ {
		r.Response(Response{Acct: "a1", App: "shop", Method: "GET", Path: "/x", ClientIP: "203.0.113.7", Status: 404})
	}
	// The clock crosses the minute: a new minute, with its own allowance.
	now = now.Add(time.Second)
	for i := 0; i < 3; i++ {
		r.Response(Response{Acct: "a1", App: "shop", Method: "GET", Path: "/x", ClientIP: "203.0.113.7", Status: 404})
	}
	r.Flush(now.Add(time.Minute))
	var nf int
	var mins []map[string]string
	for _, f := range s.recs {
		switch f["kind"] {
		case "notfound":
			nf++
			if len(f["cid"]) != 12 {
				t.Fatalf("no client hash: the stamped time found no salt day: %v", f)
			}
		case "minute":
			mins = append(mins, f)
		}
	}
	if nf != NotFoundPerMin+3 || len(mins) != 2 {
		t.Fatalf("notfound %d, minutes %d", nf, len(mins))
	}
	if mins[0]["minute"] != "2026-10-24T21:07:00Z" || mins[0]["s404"] != fmt.Sprint(NotFoundPerMin+5) || mins[0]["dropped_notfound"] != "5" ||
		mins[1]["minute"] != "2026-10-24T21:08:00Z" || mins[1]["s404"] != "3" || mins[1]["dropped_notfound"] != "0" {
		t.Fatalf("minutes %v", mins)
	}
}

// TestRecorderFragmentControlsEscaped: the fragment a caller hands in is
// request text too, so the record boundary escapes its controls whatever the
// caller did.
func TestRecorderFragmentControlsEscaped(t *testing.T) {
	now := time.Date(2026, 10, 24, 21, 7, 0, 0, time.UTC)
	s := &memSink{}
	r := NewRecorder(s, nil, func() time.Time { return now })
	r.Match(Match{Response: Response{Acct: "a1", App: "shop", Method: "GET", Path: "/p\x1b[2J", Status: 403, When: now},
		Kind: KindBlock, Tier: TierAttack, RuleID: "r", Fragment: "x\ny\x1b"})
	f := s.recs[0]
	if f["frag"] != `x\x0ay\x1b` || f["path"] != `/p\x1b[2J` || strings.ContainsAny(s.msgs[0], "\x1b\n") {
		t.Fatalf("frag %q path %q msg %q", f["frag"], f["path"], s.msgs[0])
	}
}

// A trip is one record of its own, beside the request's own record: kind
// trip, tier burst, the burst rule, the trip's code and when the cool-down
// ends. At most TripPerMin are written per app and minute. A trip is not a
// response, so it changes no status or method count.
func TestTripRecordAndCap(t *testing.T) {
	now := time.Date(2026, 10, 31, 9, 4, 0, 0, time.UTC)
	until := now.Add(10 * time.Minute)
	s := &memSink{}
	r := NewRecorder(s, nil, func() time.Time { return now })
	for i := 0; i < 25; i++ {
		r.Trip(Trip{Response: Response{Acct: "bdk", App: "shop", Host: "shop.example.com", Method: "GET",
			Path: "/wp-login.php", UA: "curl/8.7.1", ClientIP: "203.0.113.7", Status: 404}, Until: until, Ref: fmt.Sprintf("REF%d", i)})
	}
	if len(s.recs) != TripPerMin || TripPerMin != 10 {
		t.Fatalf("%d trip records, want %d (TripPerMin = %d, want 10)", len(s.recs), 10, TripPerMin)
	}
	f := s.recs[0]
	want := map[string]string{"kind": "trip", "tier": "burst", "rule": "burst.probe-burst.cooldown", "ref": "REF0",
		"cooldown_until": until.Format(time.RFC3339), "client": "203.0.113.0/24", "path": "/wp-login.php", "status": "404"}
	for k, v := range want {
		if f[k] != v {
			t.Fatalf("field %s = %q, want %q (%v)", k, f[k], v, f)
		}
	}
	if s.msgs[0] != "trip burst 203.0.113.0/24 until "+until.Format(time.RFC3339) {
		t.Fatalf("msg %q", s.msgs[0])
	}
	// The next minute has its own allowance.
	later := now.Add(time.Minute)
	r.Trip(Trip{Response: Response{Acct: "bdk", App: "shop", ClientIP: "203.0.113.7", Status: 404, When: later}, Until: until, Ref: "NEXT"})
	if len(s.recs) != TripPerMin+1 {
		t.Fatalf("%d records, want the next minute's trip too", len(s.recs))
	}
	// No status or method was counted for the trips.
	r.Flush(later.Add(2 * time.Minute))
	for _, f := range s.recs {
		if f["kind"] == "minute" && (f["s404"] != "0" || f["m_get"] != "0") {
			t.Fatalf("a trip was counted as a response: %v", f)
		}
	}
}

// A burst match says where its cool-down came from and when it ends; no
// other tier carries those fields.
func TestBurstMatchCooldownFields(t *testing.T) {
	now := time.Date(2026, 10, 31, 9, 4, 0, 0, time.UTC)
	until := now.Add(7 * time.Minute)
	s := &memSink{}
	r := NewRecorder(s, nil, func() time.Time { return now })
	base := Response{Acct: "bdk", App: "shop", Method: "GET", Path: "/wp-login.php", ClientIP: "203.0.113.7", Status: 429}
	r.Match(Match{Response: base, Kind: KindBlock, Tier: TierBurst, RuleID: "burst.probe-burst.cooldown", Ref: "R1",
		CooldownFrom: CooldownFromOtherApp, CooldownUntil: until})
	r.Match(Match{Response: base, Kind: KindWatch, Tier: TierBurst, RuleID: "burst.probe-burst.cooldown",
		CooldownFrom: CooldownFromThisApp, CooldownUntil: until})
	r.Match(Match{Response: base, Kind: KindWatch, Tier: TierProbe, RuleID: "probe.wordpress.wp-login",
		CooldownFrom: CooldownFromThisApp, CooldownUntil: until})
	if len(s.recs) != 3 {
		t.Fatalf("%d records", len(s.recs))
	}
	if f := s.recs[0]; f["cooldown_from"] != "another app on the platform" || f["cooldown_until"] != until.Format(time.RFC3339) || f["tier"] != "burst" {
		t.Fatalf("block: %v", f)
	}
	if f := s.recs[1]; f["cooldown_from"] != "this app" || f["cooldown_until"] != until.Format(time.RFC3339) {
		t.Fatalf("watch: %v", f)
	}
	if f := s.recs[2]; f["cooldown_from"] != "" || f["cooldown_until"] != "" {
		t.Fatalf("a probe match carried cool-down fields: %v", f)
	}
}
