package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/tabwriter"
	"time"
)

var drillT0 = time.Unix(1_800_000_000, 0)

// drillFixture is a deterministic measured window over boxes a and b:
// warm-up and probe traffic, 40 complete reads split 20/20, one read that
// failed before any header, and one stream cut after its headers. It
// returns how many spread requests were issued.
func drillFixture() ([]sample, int) {
	var samples []sample
	add := func(s sample) {
		s.At = drillT0.Add(time.Duration(len(samples)) * 50 * time.Millisecond)
		s.Done = s.At.Add(20 * time.Millisecond)
		samples = append(samples, s)
	}
	for i := 0; i < 5; i++ {
		add(sample{ID: sampleID(phaseWarmup, i), Phase: phaseWarmup, Status: 200, Started: true, Complete: true, Box: "a"})
	}
	for i := 0; i < 40; i++ {
		box := []string{"a", "b"}[i%2]
		add(sample{ID: sampleID(phaseSpread, i), Phase: phaseSpread, Status: 200, Started: true, Complete: true, Box: box})
	}
	add(sample{ID: sampleID(phaseSpread, 40), Phase: phaseSpread, Err: "connection reset before headers"})
	add(sample{ID: sampleID(phaseSpread, 41), Phase: phaseSpread, Status: 200, Started: true, Stream: true, Box: "b", Err: "unexpected EOF"})
	add(sample{ID: sampleID(phaseProbe, 0), Phase: phaseProbe, Status: 200, Started: true, Complete: true, Box: "b"})
	return samples, 42
}

func TestReplicaDrillAccounting(t *testing.T) {
	cfg := drillConfig{BoxA: "a", BoxB: "b"}
	spread := windowRule{Phase: phaseSpread, MinReads: 40, Spread: true}
	samples, issued := drillFixture()
	got := account(samples, issued, cfg, phaseSpread)
	preHeaderFailures, streamCuts, probeRequests := got.PreHeaderFailures, got.StreamCuts, got.ProbeRequests
	// TestReplicaDrillAccounting
	if preHeaderFailures != 1 || streamCuts != 1 || probeRequests != 0 {
		t.Fatal("drill hid failures or counted probe traffic")
	}
	if got.Samples != 40 || got.ByBox["a"] != 20 || got.ByBox["b"] != 20 || len(got.Problems) != 0 || got.Lost != 0 {
		t.Fatalf("window = %+v", got)
	}
	// A failed read fails the window, though the spread is even.
	if _, err := judgeWindow(samples, issued, cfg, spread); err == nil || !strings.Contains(err.Error(), "failed before") {
		t.Fatalf("a pre-header failure passed: %v", err)
	}

	// The clean window: the failed read made good. Each table error,
	// missing sample, error answer or cut never turns into a pass.
	clean := func() ([]sample, int) {
		s, n := drillFixture()
		for i := range s {
			if s[i].ID == sampleID(phaseSpread, 40) {
				s[i] = sample{ID: s[i].ID, Phase: phaseSpread, At: s[i].At, Done: s[i].Done, Status: 200, Started: true, Complete: true, Box: "a"}
			}
		}
		return s, n
	}
	s, n := clean()
	if _, err := judgeWindow(s, n, cfg, spread); err != nil {
		t.Fatalf("the clean window failed: %v", err)
	}
	// The clean window reconciles with hub minutes that count it.
	if p := judgeEvidence(s, hubCounts(s), nil, map[string]bool{phaseSpread: true}, nil); len(p) != 0 {
		t.Fatalf("the clean window's evidence disagrees: %v", p)
	}
	type edit func(s *[]sample, n *int)
	at := func(s []sample, id string) *sample {
		for i := range s {
			if s[i].ID == id {
				return &s[i]
			}
		}
		panic(id)
	}
	for name, e := range map[string]edit{
		// The drill issued a request whose sample is gone: only the
		// issued count shows it.
		"lost sample":         func(s *[]sample, _ *int) { *s = dropSample(*s, sampleID(phaseSpread, 12)) },
		"sample never issued": func(_ *[]sample, n *int) { *n = 40 },
		"sample twice": func(s *[]sample, _ *int) {
			*s = append(*s, *at(*s, sampleID(phaseSpread, 3)))
		},
		"unknown box": func(s *[]sample, _ *int) { at(*s, sampleID(phaseSpread, 10)).Box = "c" },
		"a 404 answer": func(s *[]sample, _ *int) {
			at(*s, sampleID(phaseSpread, 13)).Status = 404
		},
		"a 429 cut stream": func(s *[]sample, _ *int) {
			at(*s, sampleID(phaseSpread, 41)).Status = 429
		},
		"a cut that was not streamed": func(s *[]sample, _ *int) {
			at(*s, sampleID(phaseSpread, 14)).Complete = false
		},
		"a 503 from the hub": func(s *[]sample, _ *int) {
			at(*s, sampleID(phaseSpread, 15)).Status = 503
		},
		"too few samples": func(s *[]sample, n *int) {
			*s, *n = (*s)[:20], 15
		},
		"uneven spread":        func(s *[]sample, _ *int) { unevenSpread(*s) },
		"empty table":          func(s *[]sample, n *int) { *s, *n = nil, 0 },
		"stream cut, no reads": func(s *[]sample, _ *int) { onlyCuts(*s) },
		"probe tagged as the window": func(s *[]sample, _ *int) {
			*s = append(*s, sample{ID: sampleID(phaseProbe, 9), Phase: phaseSpread, Status: 200, Started: true, Complete: true, Box: "a"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, n := clean()
			e(&s, &n)
			if _, err := judgeWindow(s, n, cfg, spread); err == nil {
				t.Fatalf("passed with %s", name)
			}
		})
	}
}

// hubCounts is the hub's minute records for samples, each response filed
// in the minute the client finished it.
func hubCounts(samples []sample) map[time.Time]hubMinute {
	out := map[time.Time]hubMinute{}
	for _, s := range samples {
		if !s.Started || s.Status < 200 {
			continue
		}
		m := minuteOf(s.Done)
		h := out[m]
		h.Minute = m
		switch {
		case ok2xx(s.Status):
			h.S2xx++
		case s.Status >= 500:
			h.S5xx++
		default:
			h.Other++
		}
		out[m] = h
	}
	return out
}

// minuteLoad is a steady load over three whole minutes from drillT1, one
// read a second of phase on alternating boxes, each finished 300 ms after
// it was sent, with a state read and a websocket dial in the middle minute.
var drillT1 = time.Date(2026, 11, 11, 22, 0, 0, 0, time.UTC)

func minuteLoad(phase string) []sample {
	var s []sample
	for i := 0; i < 180; i++ {
		at := drillT1.Add(time.Duration(i) * time.Second)
		s = append(s, sample{ID: sampleID(phase, i), Phase: phase, At: at, Done: at.Add(300 * time.Millisecond),
			Status: 200, Started: true, Complete: true, Box: []string{"a", "b"}[i%2], Build: "v1"})
	}
	mid := drillT1.Add(90 * time.Second)
	s = append(s, sample{ID: sampleID(phaseState, 0), Phase: phaseState, At: mid, Done: mid.Add(time.Second), Status: 200, Started: true})
	s = append(s, sample{ID: sampleID(phaseSocket, 0), Phase: phaseSocket, At: mid, Done: mid.Add(time.Second), Status: 101, Started: true, Box: "a"})
	return s
}

// TestReplicaDrillHubMinutes (B3): the hub keeps no record of each
// request, so the client's table is corroborated by the hub's per-minute
// 2xx and 5xx counts. They must reconcile minute by minute within
// clockSkew of a minute's edge; a missing minute, a server error the
// client cannot account for, or counts outside the tolerance fail.
func TestReplicaDrillHubMinutes(t *testing.T) {
	measured := map[string]bool{phaseSpread: true}
	m0, m1, m2 := drillT1, drillT1.Add(time.Minute), drillT1.Add(2*time.Minute)
	for _, c := range []struct {
		name string
		edit func(s []sample, hub map[time.Time]hubMinute) []sample
		pass bool
	}{
		{"reconciled minutes", nil, true},
		{"a response near a minute's edge counted in the next minute", func(s []sample, hub map[time.Time]hubMinute) []sample {
			// Read 59 finished at 59.3 s; at 59.9 s it is within clockSkew
			// of the edge, and the hub may file it at 1:00.
			s[59].Done = m0.Add(59900 * time.Millisecond)
			h0, h1 := hub[m0], hub[m1]
			h0.S2xx--
			h1.S2xx++
			hub[m0], hub[m1] = h0, h1
			return s
		}, true},
		{"more responses moved to the next minute than finished near the edge", func(s []sample, hub map[time.Time]hubMinute) []sample {
			// Reads 0, 1, 58 and 59 of the first minute finished within
			// clockSkew of an edge; five counts moved is one too many.
			h0, h1 := hub[m0], hub[m1]
			h0.S2xx -= 5
			h1.S2xx += 5
			hub[m0], hub[m1] = h0, h1
			return s
		}, false},
		{"responses near the edge moved to the next minute", func(s []sample, hub map[time.Time]hubMinute) []sample {
			h0, h1 := hub[m0], hub[m1]
			h0.S2xx -= 2
			h1.S2xx += 2
			hub[m0], hub[m1] = h0, h1
			return s
		}, true},
		{"one 2xx more in an unmeasured minute of the drill", func(s []sample, hub map[time.Time]hubMinute) []sample {
			for i := range s {
				if s[i].Phase == phaseSpread && s[i].At.Before(m1) {
					s[i].Phase = phaseWarmup
				}
			}
			h := hub[m0]
			h.S2xx++
			hub[m0] = h
			return s
		}, false},
		{"a missing minute", func(s []sample, hub map[time.Time]hubMinute) []sample {
			delete(hub, m1)
			return s
		}, false},
		{"the last minute missing", func(s []sample, hub map[time.Time]hubMinute) []sample {
			delete(hub, m2)
			return s
		}, false},
		{"one 2xx more at the hub", func(s []sample, hub map[time.Time]hubMinute) []sample {
			h := hub[m1]
			h.S2xx++
			hub[m1] = h
			return s
		}, false},
		{"one 2xx fewer at the hub", func(s []sample, hub map[time.Time]hubMinute) []sample {
			h := hub[m1]
			h.S2xx--
			hub[m1] = h
			return s
		}, false},
		{"a 5xx in a hub minute the client never saw", func(s []sample, hub map[time.Time]hubMinute) []sample {
			h := hub[m1]
			h.S5xx++
			hub[m1] = h
			return s
		}, false},
		{"a read answered 5xx, counted by the hub", func(s []sample, hub map[time.Time]hubMinute) []sample {
			s[100].Status, s[100].Complete = 503, false
			h := hub[m1]
			h.S2xx--
			h.S5xx++
			hub[m1] = h
			return s
		}, false},
		{"a websocket dial the client saw answered 5xx", func(s []sample, hub map[time.Time]hubMinute) []sample {
			s[len(s)-1].Status = 502
			h := hub[m1]
			h.S5xx++
			hub[m1] = h
			return s
		}, true},
		{"a measured response with no finish time", func(s []sample, hub map[time.Time]hubMinute) []sample {
			s[10].Done = time.Time{}
			return s
		}, false},
		{"no hub records at all", func(s []sample, hub map[time.Time]hubMinute) []sample {
			clear(hub)
			return s
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := minuteLoad(phaseSpread)
			hub := hubCounts(s)
			if c.edit != nil {
				s = c.edit(s, hub)
			}
			problems := judgeEvidence(s, hub, nil, measured, nil)
			if (len(problems) == 0) != c.pass {
				t.Fatalf("%s: pass %v, want %v: %v", c.name, len(problems) == 0, c.pass, problems)
			}
		})
	}
	// Minutes with no measured traffic are not judged: warm-up only.
	warm := minuteLoad(phaseWarmup)
	if p := judgeEvidence(warm, nil, nil, measured, nil); len(p) != 0 {
		t.Fatalf("unmeasured minutes were judged: %v", p)
	}
}

// TestReplicaDrillCleanStart is drill 3's H2 tool half: the operator's
// 1/s probe ran until 13:02:37 and the drill started at 13:02:49, in the
// same minute, so the hub's 13:02 count held 36 2xx the client never sent
// and the totals were 36 over (with 5 websocket dials, filed by the hub as
// 2xx, the other 5 of 41). Started at cleanStart, the drill's first minute
// is a fresh one: the operator's minute is outside every minute a response
// of the drill can have been filed in, and the counts reconcile exactly.
func TestReplicaDrillCleanStart(t *testing.T) {
	stopped := time.Date(2026, 11, 12, 13, 2, 37, 500_000_000, time.UTC)
	if got, want := cleanStart(stopped), time.Date(2026, 11, 12, 13, 3, 2, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("cleanStart(%s) = %s, want %s", stopped, got, want)
	}
	if got := cleanStart(time.Date(2026, 11, 12, 13, 2, 59, 999_000_000, time.UTC)); !got.Equal(time.Date(2026, 11, 12, 13, 3, 2, 0, time.UTC)) {
		t.Fatalf("a start just before a minute's end: %s", got)
	}
	measured := map[string]bool{phaseSpread: true}
	operatorMinute := minuteOf(stopped)
	drill := func(from time.Time) []sample {
		var s []sample
		for i := 0; i < 180; i++ {
			at := from.Add(time.Duration(i) * time.Second)
			s = append(s, sample{ID: sampleID(phaseSpread, i), Phase: phaseSpread, At: at, Done: at.Add(300 * time.Millisecond),
				Status: 200, Started: true, Complete: true, Box: []string{"a", "b"}[i%2], Build: "v1"})
		}
		return s
	}
	withProbe := func(s []sample) map[time.Time]hubMinute {
		hub := hubCounts(s)
		h := hub[operatorMinute]
		h.Minute = operatorMinute
		h.S2xx += 36
		hub[operatorMinute] = h
		return hub
	}
	same := drill(time.Date(2026, 11, 12, 13, 2, 49, 0, time.UTC))
	if p := judgeEvidence(same, withProbe(same), nil, measured, nil); len(p) == 0 {
		t.Fatal("a drill sharing its first minute with the operator's probe reconciled")
	}
	clean := drill(cleanStart(stopped))
	// TestReplicaDrillCleanStart
	if p := judgeEvidence(clean, withProbe(clean), nil, measured, nil); len(p) != 0 {
		t.Fatalf("a drill started on a fresh minute did not reconcile: %v", p)
	}
}

// TestReplicaDrillParseHubMinutes: the counts are read from carlos logs'
// own lines; a record missing a count, a minute twice or a cut listing is
// an error, never fewer minutes.
func TestReplicaDrillParseHubMinutes(t *testing.T) {
	line := func(minute string, s2xx, s5xx int) string {
		return fmt.Sprintf("2026-11-11 22:01:05 [edge]   minute %s kind=minute m_get=%d minute=%s s2xx=%d s3xx=0 s404=0 s4xx=0 s5xx=%d wakes=0", minute, s2xx+s5xx, minute, s2xx, s5xx)
	}
	out := line("2026-11-11T22:00:00Z", 58, 0) + "\n" + line("2026-11-11T22:01:00Z", 60, 1) + "\n"
	got, err := parseHubMinutes(out)
	if err != nil {
		t.Fatal(err)
	}
	if h := got[drillT1.Add(time.Minute)]; len(got) != 2 || h.S2xx != 60 || h.S5xx != 1 || got[drillT1].S2xx != 58 {
		t.Fatalf("minutes %+v", got)
	}
	if got, err := parseHubMinutes("no log lines in this window\n"); err != nil || len(got) != 0 {
		t.Fatalf("an empty window: %v %v", got, err)
	}
	for name, bad := range map[string]string{
		"no s2xx":      "2026-11-11 22:01:05 [edge]   minute x kind=minute minute=2026-11-11T22:00:00Z s5xx=0",
		"no s5xx":      "2026-11-11 22:01:05 [edge]   minute x kind=minute minute=2026-11-11T22:00:00Z s2xx=4",
		"no minute":    "2026-11-11 22:01:05 [edge]   minute x kind=minute s2xx=4 s5xx=0",
		"not a minute": "2026-11-11 22:01:05 [edge]   minute x kind=minute minute=2026-11-11T22:00:30Z s2xx=4 s5xx=0",
		"bad count":    "2026-11-11 22:01:05 [edge]   minute x kind=minute minute=2026-11-11T22:00:00Z s2xx=-1 s5xx=0",
		"minute twice": line("2026-11-11T22:00:00Z", 1, 0) + "\n" + line("2026-11-11T22:00:00Z", 1, 0),
		"cut short":    line("2026-11-11T22:00:00Z", 1, 0) + "\n(showing the newest 5000 lines of this window — narrow it, or raise -n)",
	} {
		if _, err := parseHubMinutes(bad); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

// TestReplicaDrillGenerations: each read's box and build is corroborated
// by that box's own generation events.
func TestReplicaDrillGenerations(t *testing.T) {
	measured := map[string]bool{phaseDeploy: true}
	read := func(sec int, box, build string) sample {
		at := drillT1.Add(time.Duration(sec) * time.Second)
		return sample{ID: sampleID(phaseDeploy, sec), Phase: phaseDeploy, At: at, Done: at.Add(300 * time.Millisecond), Status: 200, Started: true, Complete: true, Box: box, Build: build}
	}
	ev := func(sec int, box, build, event string) genEvent {
		return genEvent{Box: box, Build: build, Event: event, At: drillT1.Add(time.Duration(sec) * time.Second)}
	}
	events := []genEvent{ev(10, "a", "v2", "serving"), ev(12, "a", "v1", "retired"), ev(20, "b", "v2", "serving"), ev(22, "b", "v1", "retired")}
	for _, c := range []struct {
		name string
		s    sample
		pass bool
	}{
		{"old build before the switch (no earlier event)", read(5, "a", "v1"), true},
		{"old build as it retires", read(11, "a", "v1"), true},
		{"new build after it started", read(15, "a", "v2"), true},
		{"old build long after its box retired it", read(30, "a", "v1"), false},
		{"new build before its box started it", read(5, "b", "v2"), false},
		{"new build on a box with no events for it", read(5, "c", "v2"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := judgeEvidence([]sample{c.s}, map[time.Time]hubMinute{drillT1: {Minute: drillT1, S2xx: 1}}, events, measured, []string{"v2"})
			if (len(p) == 0) != c.pass {
				t.Fatalf("pass %v, want %v: %v", len(p) == 0, c.pass, p)
			}
		})
	}
}

// TestReplicaDrillWindowRules: the stop, deploy, failing and scale-down
// windows' rules (drillRules) refuse what they must, over the clean
// window's reads.
func TestReplicaDrillWindowRules(t *testing.T) {
	cfg := drillConfig{BoxA: "a", BoxB: "b"}
	stopAt := drillT0.Add(10 * time.Second)
	rules := map[string]windowRule{}
	for _, r := range drillRules(cfg, stopAt, "v1", "v2") {
		rules[r.Phase] = r
	}
	// window is n complete reads of phase, alternating boxes before at and
	// on box a from at, all on build.
	window := func(phase string, n int, build string) ([]sample, int) {
		var s []sample
		for i := 0; i < n; i++ {
			when := drillT0.Add(time.Duration(i) * time.Second)
			box := []string{"a", "b"}[i%2]
			if !when.Before(stopAt) {
				box = "a"
			}
			s = append(s, sample{ID: sampleID(phase, i), Phase: phase, At: when, Status: 200, Started: true, Complete: true, Box: box, Build: build})
		}
		return s, n
	}
	for _, c := range []struct {
		name  string
		phase string
		edit  func(s []sample, n *int) []sample
		pass  bool
	}{
		{"stop window passes", phaseStop, nil, true},
		{"stop window empty", phaseStop, func(s []sample, n *int) []sample { *n = 0; return nil }, false},
		{"stop window all cut", phaseStop, func(s []sample, _ *int) []sample {
			for i := range s {
				s[i].Complete, s[i].Stream = false, true
			}
			return s
		}, false},
		{"stop window all 404", phaseStop, func(s []sample, _ *int) []sample {
			for i := range s {
				s[i].Status = 404
			}
			return s
		}, false},
		{"stop window, no survivor reads after the stop", phaseStop, func(s []sample, n *int) []sample {
			var kept []sample
			for _, x := range s {
				if x.At.Before(stopAt) {
					kept = append(kept, x)
				}
			}
			*n = len(kept)
			return kept
		}, false},
		{"deploy window passes", phaseDeploy, nil, true},
		{"deploy window, a third build", phaseDeploy, func(s []sample, _ *int) []sample {
			s[3].Build = "v3"
			return s
		}, false},
		{"failing window, the failing build served", phaseFailing, func(s []sample, _ *int) []sample {
			s[5].Build = "v3"
			return s
		}, false},
		{"failing window empty", phaseFailing, func(s []sample, n *int) []sample { *n = 0; return nil }, false},
		{"scale-down from both boxes", phaseScaleDown, nil, false},
		{"scale-down from one box", phaseScaleDown, func(s []sample, _ *int) []sample {
			for i := range s {
				s[i].Box = "a"
			}
			return s
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			build := "v2"
			if c.phase == phaseDeploy {
				build = "v1"
			}
			s, n := window(c.phase, 40, build)
			if c.edit != nil {
				s = c.edit(s, &n)
			}
			_, err := judgeWindow(s, n, cfg, rules[c.phase])
			if (err == nil) != c.pass {
				t.Fatalf("%s: pass %v, want %v (%v)", c.name, err == nil, c.pass, err)
			}
		})
	}
}

func dropSample(s []sample, id string) []sample {
	for i, x := range s {
		if x.ID == id {
			return append(s[:i:i], s[i+1:]...)
		}
	}
	return s
}

// unevenSpread moves the window's reads to 70% on a.
func unevenSpread(s []sample) {
	n := 0
	for i := range s {
		if s[i].Phase == phaseSpread && s[i].Complete && s[i].Box == "b" && n < 8 {
			s[i].Box = "a"
			n++
		}
	}
}

// onlyCuts makes every read of the window a cut stream.
func onlyCuts(s []sample) {
	for i := range s {
		if s[i].Phase == phaseSpread {
			s[i].Complete, s[i].Stream = false, true
		}
	}
}

// TestReplicaDrillOrderedSwitch: the boxes' own generation events decide
// whether a deploy's copies switched one box at a time. Two boxes that
// start the new build together are not ordered, however the client's
// reads fell.
func TestReplicaDrillOrderedSwitch(t *testing.T) {
	ev := func(sec int, box, build, event string) genEvent {
		return genEvent{Box: box, Build: build, Event: event, At: drillT0.Add(time.Duration(sec) * time.Second)}
	}
	boxes := []string{"a", "b"}
	ordered := []genEvent{ev(2, "a", "v2", "serving"), ev(3, "a", "v1", "retired"), ev(5, "b", "v2", "serving"), ev(6, "b", "v1", "retired")}
	if ok, why := orderedSwitch(ordered, boxes, "v1", "v2"); !ok {
		t.Fatalf("ordered switch refused: %s", why)
	}
	simultaneous := []genEvent{ev(2, "a", "v2", "serving"), ev(2, "b", "v2", "serving"), ev(3, "a", "v1", "retired"), ev(3, "b", "v1", "retired")}
	if ok, _ := orderedSwitch(simultaneous, boxes, "v1", "v2"); ok {
		t.Fatal("both boxes switched at once and passed")
	}
	overlapping := []genEvent{ev(2, "a", "v2", "serving"), ev(4, "b", "v2", "serving"), ev(5, "a", "v1", "retired"), ev(6, "b", "v1", "retired")}
	if ok, _ := orderedSwitch(overlapping, boxes, "v1", "v2"); ok {
		t.Fatal("b started before a retired its old build and passed")
	}
	// The boundary the ruling allows: B starts as A retires.
	boundary := []genEvent{ev(2, "a", "v2", "serving"), ev(3, "a", "v1", "retired"), ev(3, "b", "v2", "serving"), ev(4, "b", "v1", "retired")}
	if ok, why := orderedSwitch(boundary, boxes, "v1", "v2"); !ok {
		t.Fatalf("B starting as A retires refused: %s", why)
	}
	// Astra's counterexample: both old builds retire at T1, both new
	// builds start together at T2.
	astra := []genEvent{ev(1, "a", "v1", "retired"), ev(1, "b", "v1", "retired"), ev(2, "a", "v2", "serving"), ev(2, "b", "v2", "serving")}
	if ok, _ := orderedSwitch(astra, boxes, "v1", "v2"); ok {
		t.Fatal("both retired at T1 and both started at T2, and passed")
	}
	// Sequential starts, but a box retired its old build before its new
	// one started: no overlap on that box.
	gap := []genEvent{ev(1, "a", "v1", "retired"), ev(2, "a", "v2", "serving"), ev(3, "b", "v2", "serving"), ev(4, "b", "v1", "retired")}
	if ok, _ := orderedSwitch(gap, boxes, "v1", "v2"); ok {
		t.Fatal("a box with no overlap passed")
	}
	if ok, _ := orderedSwitch(ordered[:2], boxes, "v1", "v2"); ok {
		t.Fatal("a deploy that never reached b passed")
	}
	if ok, _ := orderedSwitch(nil, boxes, "v1", "v2"); ok {
		t.Fatal("no evidence passed")
	}
}

// TestReplicaDrillInput: a closed operator input is an error, never a
// confirmation; evidence the drill cannot save fails it.
func TestReplicaDrillInput(t *testing.T) {
	d := &drill{in: bufio.NewReader(strings.NewReader("")), log: devNull(t)}
	if err := d.operator(context.Background(), "hard-stop b"); err == nil || !errors.Is(err, io.EOF) {
		t.Fatalf("closed input confirmed: %v", err)
	}
	// Cancellation never waits on stdin.
	pr, pw := io.Pipe()
	defer pw.Close()
	d = &drill{in: bufio.NewReader(pr), log: devNull(t)}
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, 1)
	go func() { got <- d.operator(ctx, "hard-stop b") }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-got:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled operator wait = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("operator() held up cancellation")
	}
	// runDrill stops at the first missing piece and still cannot pass:
	// here the boxes' build cannot be read (no carlos CLI on PATH), and an
	// output directory that is a file cannot hold the evidence.
	t.Setenv("PATH", t.TempDir())
	out := t.TempDir()
	rep, err := runDrill(context.Background(), drillConfig{Host: "shop.example.com", Fleet: "pi", BoxA: "a", BoxB: "b", OutputDir: out, Rate: 1, Duration: time.Second}, strings.NewReader(""))
	if err == nil || rep.Passed {
		t.Fatalf("a drill that could not read the build passed: %v %+v", err, rep)
	}
	if _, serr := os.Stat(filepath.Join(out, "report.json")); serr != nil {
		t.Fatalf("the failed drill saved no report: %v", serr)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if rep, err := runDrill(context.Background(), drillConfig{Host: "shop.example.com", Fleet: "pi", BoxA: "a", BoxB: "b", OutputDir: file, Rate: 1, Duration: time.Second}, strings.NewReader("")); err == nil || rep.Passed {
		t.Fatal("a drill with nowhere to save its evidence passed")
	}
}

func devNull(t *testing.T) *os.File {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// TestReplicaDrillSocketEvidence: only a drop that happens after the stop,
// on a connection to the stopped box, followed by a reconnect to the
// survivor within reconnectBound, exercises the stop. Every upgrade must
// name a drill box.
func TestReplicaDrillSocketEvidence(t *testing.T) {
	cfg := drillConfig{BoxA: "a", BoxB: "b"}
	stopAt := drillT0.Add(time.Minute)
	at := func(sec int) time.Time { return drillT0.Add(time.Duration(sec) * time.Second) }
	conn := func(box string, from, drop int) socketConn {
		c := socketConn{Box: box, Connected: at(from)}
		if drop >= 0 {
			c.Dropped = at(drop)
		}
		return c
	}
	for _, c := range []struct {
		name string
		r    socketResult
		pass bool
	}{
		{"drop after the stop, back on the survivor", socketResult{Pinned: "b", Conns: []socketConn{conn("b", 0, 61), conn("a", 63, -1)}}, true},
		{"drop before the stop only", socketResult{Pinned: "b", Conns: []socketConn{conn("b", 0, 30), conn("a", 32, -1)}}, false},
		{"drop after the stop, back on the stopped box", socketResult{Pinned: "b", Conns: []socketConn{conn("b", 0, 61), conn("b", 63, -1)}}, false},
		{"drop after the stop, reconnect too late", socketResult{Pinned: "b", Conns: []socketConn{conn("b", 0, 61), conn("a", 61+int(reconnectBound/time.Second)+1, -1)}}, false},
		{"pre-stop move to the survivor, then nothing", socketResult{Pinned: "b", Conns: []socketConn{conn("b", 0, 10), conn("a", 11, -1)}}, false},
		{"never reconnected", socketResult{Pinned: "b", Conns: []socketConn{conn("b", 0, 61)}}, false},
		{"never connected", socketResult{Pinned: "b"}, false},
		{"pinned elsewhere first", socketResult{Pinned: "b", Conns: []socketConn{conn("a", 0, -1)}}, false},
		{"survivor socket held throughout", socketResult{Pinned: "a", Conns: []socketConn{conn("a", 0, -1)}}, true},
		{"survivor socket dropped and never came back", socketResult{Pinned: "a", Conns: []socketConn{conn("a", 0, 70)}}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			why := c.r.verdict(cfg, stopAt)
			if (why == "") != c.pass {
				t.Fatalf("verdict %q, want pass %v", why, c.pass)
			}
		})
	}
	// W1 (controller ruling, round 3): the disruption window opens at the
	// stop prompt, not at the operator's confirmation. Prompt at T5, the
	// box stops and the socket drops at T10, reconnects at T12, the
	// operator presses Enter at T15: a real recovery, and it passes. A
	// drop before the prompt still does not count.
	prompt := at(5)
	reviewer := socketResult{Pinned: "b", Conns: []socketConn{conn("b", 0, 10), conn("a", 12, -1)}}
	if why := reviewer.verdict(cfg, prompt); why != "" {
		t.Fatalf("stop at T10, reconnect at T12, Enter at T15: %s", why)
	}
	early := socketResult{Pinned: "b", Conns: []socketConn{conn("b", 0, 3), conn("a", 4, -1)}}
	if why := early.verdict(cfg, prompt); why == "" {
		t.Fatal("a drop before the stop prompt counted")
	}
	// N3: an upgrade naming no drill box is a failed dial.
	for _, named := range []string{"a", "", "c"} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hj, _ := w.(http.Hijacker)
			c, buf, err := hj.Hijack()
			if err != nil {
				return
			}
			defer c.Close()
			buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nX-Drill-Box: " + named + "\r\n\r\n")
			buf.Flush()
		}))
		pool := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
		d := &drill{cfg: drillConfig{Host: "example.com", BoxA: "a", BoxB: "b"}, socketAddr: srv.Listener.Addr().String(),
			socketTLS: &tls.Config{ServerName: "example.com", RootCAs: pool}}
		c, box, err := d.dialSocket(context.Background())
		if c != nil {
			c.Close()
		}
		srv.Close()
		if (err == nil) != (named == "a") || (err == nil && box != "a") {
			t.Fatalf("upgrade naming %q: box %q err %v", named, box, err)
		}
	}
}

// TestReplicaDrillFleetVersions: the tip is read from the rows of the BOX
// STATE VERSION table only. carlos fleets show prints each box's checks
// under it ("  <box> <key>: <state> <reason>"); those never stand in for a
// version.
func TestReplicaDrillFleetVersions(t *testing.T) {
	var out strings.Builder
	out.WriteString("pi\n")
	tw := tabwriter.NewWriter(&out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "BOX\tSTATE\tVERSION\tLAST ERROR")
	fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", "box-a", "active", "v0.35.0", "")
	fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", "box-b", "active", "unknown", "")
	tw.Flush()
	fmt.Fprintf(&out, "  %s %s: %s %s\n", "box-a", "version", "pass", "")
	fmt.Fprintf(&out, "  %s %s: %s %s\n", "box-b", "version", "pass", "v0.35.0")
	v := fleetVersions(out.String())
	if v["box-a"] != "v0.35.0" || v["box-b"] != "unknown" || len(v) != 2 {
		t.Fatalf("versions %v from\n%s", v, out.String())
	}
	// W2: while an operation is open the CLI prints successive snapshots;
	// the last complete table decides.
	var follow strings.Builder
	snapshot := func(a, b string) {
		follow.WriteString("pi\nOperation op-1: open\n")
		tw := tabwriter.NewWriter(&follow, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "BOX\tSTATE\tVERSION\tLAST ERROR")
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", "box-a", "active", a, "")
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", "box-b", "active", b, "")
		tw.Flush()
		fmt.Fprintf(&follow, "  %s %s: %s %s\n", "box-a", "version", "pass", "")
	}
	snapshot("v0.34.46", "v0.34.46")
	snapshot("v0.35.0", "unknown")
	if v := fleetVersions(follow.String()); v["box-a"] != "v0.35.0" || v["box-b"] != "unknown" {
		t.Fatalf("an obsolete snapshot decided: %v", v)
	}
	follow.WriteString("BOX  STATE  VERSION  LAST ERROR\n")
	if v := fleetVersions(follow.String()); v["box-a"] != "v0.35.0" {
		t.Fatalf("a trailing header with no rows replaced the last table: %v", v)
	}
	if got := fleetVersions("box-a version: pass\nbox-b version: pass\n"); len(got) != 0 {
		t.Fatalf("lines outside the table read as versions: %v", got)
	}
}

// TestReplicaDrillArgv: every carlos command line puts its flags, the
// drill's account and console included, before its positional arguments.
func TestReplicaDrillArgv(t *testing.T) {
	d := &drill{cfg: drillConfig{App: "shop", Host: "shop.example.com", Fleet: "pi", Account: "bab", Console: "https://console.example.com"}}
	for _, c := range []struct {
		got, want []string
	}{
		{d.argv([]string{"fleets", "show"}, nil, "pi"), []string{"fleets", "show", "--account", "bab", "--console", "https://console.example.com", "pi"}},
		{d.argv([]string{"instances", "list"}, []string{"--app", "shop", "--match", "shop.example.com"}),
			[]string{"instances", "list", "--app", "shop", "--match", "shop.example.com", "--account", "bab", "--console", "https://console.example.com"}},
	} {
		if strings.Join(c.got, " ") != strings.Join(c.want, " ") {
			t.Fatalf("argv %q, want %q", c.got, c.want)
		}
	}
}
