package main

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The drill's phases. Warm-up and probe traffic is never measured: it is
// sent before readiness, or to check readiness, and the hub's own health
// probes are not drill traffic at all. State reads (GET /drill/state) and
// websocket dials are samples too, never a window's: the hub counts them
// in its minutes like any other response (judgeEvidence).
const (
	phaseState     = "state"
	phaseSocket    = "socket"
	phaseWarmup    = "warmup"
	phaseProbe     = "probe"
	phaseSpread    = "spread"
	phaseStop      = "stop"
	phaseReturn    = "return"
	phaseDeploy    = "deploy"
	phaseFailing   = "failing"
	phaseScaleDown = "scaledown"
)

// sampleID is the unique request id of request n of phase. It rides on
// the request as a query parameter, so no cache can answer it, and every
// sample can be traced to its phase.
func sampleID(phase string, n int) string {
	return "drill-" + phase + "-" + strconv.Itoa(n)
}

// sample is one request the drill sent, as the client saw it.
type sample struct {
	ID    string    `json:"id"`
	Phase string    `json:"phase"`
	At    time.Time `json:"at"`
	// Done is when the client finished with it: its body read, or its
	// error. The hub files a response in the minute it finished, so the
	// minute counts are reconciled by Done.
	Done time.Time `json:"done"`
	// Status is the response status, 0 when no response header arrived.
	Status int `json:"status"`
	// Started: the response headers arrived. Complete: the whole body did,
	// ending with the fixture's end marker.
	Started  bool `json:"started"`
	Complete bool `json:"complete"`
	// Stream: the request asked the fixture for a streamed response.
	Stream bool `json:"stream,omitempty"`
	// Box and Build are what the fixture's response headers named.
	Box   string `json:"box,omitempty"`
	Build string `json:"build,omitempty"`
	Err   string `json:"err,omitempty"`
}

// ok2xx is whether status is a success.
func ok2xx(status int) bool { return status >= 200 && status < 300 }

// tally is one measured window: the client's samples of one phase,
// reconciled with the requests the drill issued.
type tally struct {
	Phase string
	// Samples is the complete 2xx reads; ByBox splits them by the box the
	// response named.
	Samples int
	ByBox   map[string]int
	// PreHeaderFailures is reads that failed before a response started, or
	// that the hub answered with a server error.
	PreHeaderFailures int
	// HTTPErrors is any other answer that is not 2xx.
	HTTPErrors int
	// Truncated is a 2xx answer that was not streamed and was cut.
	Truncated int
	// StreamCuts is a streamed 2xx answer that started and was cut before
	// its end, reported on its own and never a failure.
	StreamCuts int
	// Lost is a request the drill issued that has no sample at all.
	Lost int
	// ProbeRequests is warm-up, probe or other non-window traffic tagged as
	// the window's. It must be zero.
	ProbeRequests int
	// Problems is every way the client's table and the issued requests
	// disagree.
	Problems []string
}

// account tallies the window of phase, whose requests 0 to issued-1 the
// drill sent. Only samples of that phase count; every issued request must
// have exactly one sample, so a request the client lost cannot leave a
// passing window behind. Each complete read must name one of the two drill
// boxes. The hub's per-minute counts and the boxes' generation events are
// reconciled over every window together (judgeEvidence).
func account(samples []sample, issued int, cfg drillConfig, phase string) tally {
	t := tally{Phase: phase, ByBox: map[string]int{}}
	prefix := strings.TrimSuffix(sampleID(phase, 0), "0")
	seen := map[string]bool{}
	problem := func(format string, args ...any) { t.Problems = append(t.Problems, fmt.Sprintf(format, args...)) }
	for _, s := range samples {
		if s.Phase != phase {
			continue
		}
		if !strings.HasPrefix(s.ID, prefix) {
			// Warm-up or probe traffic tagged as the window's: never
			// measured, and the window fails.
			t.ProbeRequests++
			problem("sample %s is not a %s request", s.ID, phase)
			continue
		}
		if seen[s.ID] {
			problem("sample %s appears twice", s.ID)
			continue
		}
		seen[s.ID] = true
		if n, err := strconv.Atoi(strings.TrimPrefix(s.ID, prefix)); err != nil || n < 0 || n >= issued {
			problem("sample %s was never issued", s.ID)
			continue
		}
		switch {
		case !s.Started || s.Status == 0 || s.Status >= 500:
			t.PreHeaderFailures++
			continue
		case !ok2xx(s.Status):
			t.HTTPErrors++
			continue
		case !s.Complete && s.Stream:
			t.StreamCuts++
			continue
		case !s.Complete:
			t.Truncated++
			continue
		}
		t.Samples++
		if s.Box != cfg.BoxA && s.Box != cfg.BoxB {
			problem("sample %s names box %q, not %s or %s", s.ID, s.Box, cfg.BoxA, cfg.BoxB)
		}
		t.ByBox[s.Box]++
	}
	for n := 0; n < issued; n++ {
		if id := sampleID(phase, n); !seen[id] {
			t.Lost++
			problem("request %s was issued and has no sample", id)
		}
	}
	sort.Strings(t.Problems)
	return t
}

// spreadBounds are the even-spread window's limits on each box's share.
const spreadLow, spreadHigh = 0.45, 0.55

// windowRule is what one measured window must show to pass.
type windowRule struct {
	Phase string
	// MinReads is the fewest complete 2xx reads the window counts over; a
	// window always needs at least one.
	MinReads int
	// Spread: each drill box served 45%-55% of the complete reads.
	Spread bool
	// Survivor, when set, must serve at least MinSurvivor complete reads
	// sent at or after Since (the stop window: the box still running).
	Survivor    string
	Since       time.Time
	MinSurvivor int
	// SingleBox: every complete read came from one box (scale-down to 1).
	SingleBox bool
	// Builds, when set, is every build a complete read may name.
	Builds []string
}

// minWindowReads is the fewest complete reads a stop, deploy, failing or
// scale-down window counts over.
const minWindowReads = 20

// drillRules is every measured window's rule. stopAt is when the operator
// confirmed box B stopped; from and to are the good deploy's builds.
func drillRules(cfg drillConfig, stopAt time.Time, from, to string) []windowRule {
	return []windowRule{
		{Phase: phaseSpread, MinReads: minSpreadReads, Spread: true},
		{Phase: phaseStop, MinReads: minWindowReads, Survivor: cfg.BoxA, Since: stopAt, MinSurvivor: minWindowReads},
		{Phase: phaseReturn, MinReads: minSpreadReads, Spread: true},
		{Phase: phaseDeploy, MinReads: minWindowReads, Builds: []string{from, to}},
		{Phase: phaseFailing, MinReads: minWindowReads, Builds: []string{to}},
		{Phase: phaseScaleDown, MinReads: minWindowReads, SingleBox: true},
	}
}

// judgeWindow accounts r's window and says whether it passed: nil, or why
// not. A missing, failed, erroneous or cut read fails it, except a cut
// stream; so do too few complete reads, any table problem, and whatever
// the rule asks that the reads do not show.
func judgeWindow(samples []sample, issued int, cfg drillConfig, r windowRule) (tally, error) {
	t := account(samples, issued, cfg, r.Phase)
	min := max(r.MinReads, 1)
	switch {
	case len(t.Problems) > 0:
		return t, fmt.Errorf("%s: %d sample problems, first: %s", r.Phase, len(t.Problems), t.Problems[0])
	case t.ProbeRequests != 0:
		return t, fmt.Errorf("%s: %d probe requests were counted", r.Phase, t.ProbeRequests)
	case t.PreHeaderFailures != 0:
		return t, fmt.Errorf("%s: %d reads failed before their headers", r.Phase, t.PreHeaderFailures)
	case t.HTTPErrors != 0:
		return t, fmt.Errorf("%s: %d reads were answered with an error", r.Phase, t.HTTPErrors)
	case t.Truncated != 0:
		return t, fmt.Errorf("%s: %d responses that were not streamed were cut", r.Phase, t.Truncated)
	case t.Samples < min:
		return t, fmt.Errorf("%s: %d complete reads, fewer than %d", r.Phase, t.Samples, min)
	}
	if r.Spread {
		for _, box := range []string{cfg.BoxA, cfg.BoxB} {
			share := float64(t.ByBox[box]) / float64(t.Samples)
			if share < spreadLow || share > spreadHigh {
				return t, fmt.Errorf("%s: %s served %.1f%% of reads", r.Phase, box, 100*share)
			}
		}
	}
	if r.SingleBox && len(t.ByBox) != 1 {
		return t, fmt.Errorf("%s: %d boxes served reads, not one", r.Phase, len(t.ByBox))
	}
	survivor, builds := 0, map[string]bool{}
	for _, b := range r.Builds {
		builds[b] = true
	}
	for _, s := range samples {
		if s.Phase != r.Phase || !s.Complete || !ok2xx(s.Status) {
			continue
		}
		if r.Survivor != "" && s.Box == r.Survivor && !s.At.Before(r.Since) {
			survivor++
		}
		if len(builds) > 0 && !builds[s.Build] {
			return t, fmt.Errorf("%s: read %s served build %q", r.Phase, s.ID, s.Build)
		}
	}
	if r.Survivor != "" && (r.Since.IsZero() || survivor < max(r.MinSurvivor, 1)) {
		return t, fmt.Errorf("%s: %s served %d complete reads after the stop, fewer than %d", r.Phase, r.Survivor, survivor, max(r.MinSurvivor, 1))
	}
	return t, nil
}

// genEvent is one box's generation transition, from that box's own
// journal (the authoritative evidence of a switch): Build started serving
// ("serving") or stopped ("retired") At, by the box's clock.
type genEvent struct {
	Box   string    `json:"box"`
	Build string    `json:"build"`
	Event string    `json:"event"`
	At    time.Time `json:"at"`
}

// orderedSwitch is whether the boxes' generation events show a deploy's
// copies switching from build from to build to one box at a time
// (controller ruling, fix round 2). Ordered by when each box started
// serving to, with A before B:
//
//	A.newStart < A.oldRetire <= B.newStart < B.oldRetire
//
// Each box overlaps its own two generations (it starts the new one before
// it retires the old), and the boxes switch strictly one after the other:
// a box starts the new build only once the box before it has retired the
// old one. Two boxes starting together, a box that retires its old build
// before starting the new one, or missing evidence is not ordered.
func orderedSwitch(events []genEvent, boxes []string, from, to string) (bool, string) {
	started, retired := map[string]time.Time{}, map[string]time.Time{}
	for _, e := range events {
		switch {
		case e.Event == "serving" && e.Build == to:
			if s, ok := started[e.Box]; !ok || e.At.Before(s) {
				started[e.Box] = e.At
			}
		case e.Event == "retired" && e.Build == from:
			if r, ok := retired[e.Box]; !ok || e.At.After(r) {
				retired[e.Box] = e.At
			}
		}
	}
	for _, box := range boxes {
		if _, ok := started[box]; !ok {
			return false, fmt.Sprintf("%s never started serving %s", box, to)
		}
		if _, ok := retired[box]; !ok {
			return false, fmt.Sprintf("%s never retired %s", box, from)
		}
		if !started[box].Before(retired[box]) {
			return false, fmt.Sprintf("%s retired %s at %s, not after it started %s at %s", box, from,
				retired[box].Format(time.RFC3339Nano), to, started[box].Format(time.RFC3339Nano))
		}
	}
	order := append([]string(nil), boxes...)
	sort.SliceStable(order, func(i, j int) bool { return started[order[i]].Before(started[order[j]]) })
	for i := 1; i < len(order); i++ {
		prev, next := order[i-1], order[i]
		if !started[prev].Before(started[next]) {
			return false, fmt.Sprintf("%s and %s started %s together at %s", prev, next, to, started[next].Format(time.RFC3339Nano))
		}
		if retired[prev].After(started[next]) {
			return false, fmt.Sprintf("%s retired %s at %s, after %s started %s at %s", prev, from,
				retired[prev].Format(time.RFC3339Nano), next, to, started[next].Format(time.RFC3339Nano))
		}
	}
	return true, ""
}

// errNotFound is a live-view check that never saw the state it waited for.
var errNotFound = errors.New("not found")
