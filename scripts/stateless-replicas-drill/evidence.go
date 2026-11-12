package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The hub keeps no record of each request (#511 B3). What it files is one
// count record per app and minute (internal/reqrec, kind "minute"): the
// responses it served that minute by status class, stamped by its own
// clock when each response finished. The edge that forwards a request
// over a box's tunnel files it, and the box's edge files nothing, so each
// drill request is counted once. The drill reads them through the
// operator's CLI (carlos logs --stream edge --field kind=minute) and
// corroborates the client's own table with them, minute by minute,
// together with the boxes' generation events (judgeEvidence).
//
// The counts are per app, not per host: the drill's fixture app holds only
// the drill host, so any other traffic to it makes the hub's counts larger
// than the client's, and the drill fails. The drill starts on a fresh
// minute (cleanStart), so traffic stopped before it started is in an
// earlier minute. A websocket dial is filed when its socket ends, as its
// 101, which no status class counts.

// clockSkew is how far apart the operator's clock (the client's Done
// times) and the hub's or a box's clock may be when the drill compares
// them, one-way latency included. Both are NTP-synchronised, which keeps
// them well under a second apart; 2 s leaves room for that and for a
// response the hub finished just before the client read its last byte.
// Only a response that finished within clockSkew of a minute's edge may be
// counted in the minute beside the client's; every other response must be
// in the client's minute, so this is the whole of the counts' tolerance.
const clockSkew = 2 * time.Second

// hubMinute is the hub's count record for one minute of the app.
type hubMinute struct {
	Minute     time.Time
	S2xx, S5xx int
	// Other is the responses of every other class (3xx, 4xx).
	Other int
}

// parseHubMinutes reads carlos logs output for the app's edge minute
// records: one line a record, its fields printed as key=value after the
// message. Every kind=minute line must name its minute and its s2xx and
// s5xx counts; a line that does not, a minute recorded twice, or the CLI's
// note that it left lines out, is an error: the counts are evidence.
func parseHubMinutes(out string) (map[time.Time]hubMinute, error) {
	minutes := map[time.Time]hubMinute{}
	for n, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "(showing the newest") {
			return nil, fmt.Errorf("the hub's minute counts were cut short: %s", strings.TrimSpace(line))
		}
		fields := map[string]string{}
		for _, tok := range strings.Fields(line) {
			if k, v, ok := strings.Cut(tok, "="); ok {
				fields[k] = v
			}
		}
		if fields["kind"] != "minute" {
			continue
		}
		at, err := time.Parse(time.RFC3339, fields["minute"])
		if err != nil || !at.Equal(at.Truncate(time.Minute)) {
			return nil, fmt.Errorf("line %d: a minute record with no minute: %s", n+1, line)
		}
		count := func(k string) (int, error) {
			v, ok := fields[k]
			if !ok {
				return 0, fmt.Errorf("line %d: a minute record with no %s count: %s", n+1, k, line)
			}
			x, err := strconv.Atoi(v)
			if err != nil || x < 0 {
				return 0, fmt.Errorf("line %d: %s=%q is not a count", n+1, k, v)
			}
			return x, nil
		}
		m := hubMinute{Minute: at.UTC()}
		if m.S2xx, err = count("s2xx"); err != nil {
			return nil, err
		}
		if m.S5xx, err = count("s5xx"); err != nil {
			return nil, err
		}
		for _, k := range []string{"s3xx", "s4xx", "s404"} {
			if _, ok := fields[k]; ok {
				x, err := count(k)
				if err != nil {
					return nil, err
				}
				m.Other += x
			}
		}
		if _, dup := minutes[m.Minute]; dup {
			return nil, fmt.Errorf("line %d: minute %s recorded twice", n+1, m.Minute.Format(time.RFC3339))
		}
		minutes[m.Minute] = m
	}
	return minutes, nil
}

// minuteOf is the UTC minute t falls in.
func minuteOf(t time.Time) time.Time { return t.UTC().Truncate(time.Minute) }

// cleanStart is when a drill started at now sends its first request: the
// next minute's start plus clockSkew, so every minute a response can be
// filed in (judgeEvidence) begins after now, when the operator has stopped
// every other request to the host. A first request sent at or after it
// finishes after it too, and its minute less clockSkew is that minute.
func cleanStart(now time.Time) time.Time { return minuteOf(now).Add(time.Minute + clockSkew) }

// nearEdge is whether t is within clockSkew of the start or the end of
// its own minute.
func nearEdge(t time.Time) bool {
	m := minuteOf(t)
	return t.Sub(m) < clockSkew || m.Add(time.Minute).Sub(t) <= clockSkew
}

// clientMinute is the client's counts for one minute: every response it
// finished in the minute (lo is those well inside it, which the hub must
// count in this minute too), and those it finished within clockSkew of
// the minute's edges in the minutes beside it (out, which the hub may
// count here).
type clientMinute struct {
	lo2xx, in2xx, out2xx      int
	socket5xxIn, socket5xxOut int
	loAny                     int
}

// judgeEvidence corroborates the client's table with the hub's minute
// counts and the boxes' generation events. It returns every disagreement;
// none is a pass.
//
// Minutes: every minute in which a measured window's request finished is
// checked, counting every response the client saw in it, whatever its
// phase (warm-up, probe, state reads and websocket dials included). In
// each:
//   - the hub must have a record, unless every response the client
//     finished in it is within clockSkew of an edge;
//   - the hub's 2xx count must be at least the client's 2xx responses well
//     inside the minute, and at most every 2xx the client finished in it
//     or within clockSkew of its edges;
//   - every 5xx the hub counted must be a websocket dial the client saw
//     answered with a server error, in or within clockSkew of the minute.
//     A read the hub answered with a server error is never excused: the
//     client may not have seen it as one.
//
// Totals: a shift at a minute's edge moves a count between two minutes but
// never makes or loses one, so over every minute the client's responses
// can have been filed in (each response's minute, give or take clockSkew)
// the hub's 2xx count must equal the client's exactly, and its 5xx count
// must not exceed the websocket dials the client saw fail. One request
// more or fewer anywhere fails, whatever minute it was filed in.
//
// Generations: a complete read that names a box and a build must not come
// from a generation its box had retired more than clockSkew before the
// read was sent and not started again by the time it finished; and a read
// of a build in fresh (one that first ran during the drill: the good
// deploy's target) must not finish more than clockSkew before its box
// first started serving that build.
func judgeEvidence(samples []sample, hub map[time.Time]hubMinute, events []genEvent, measured map[string]bool, fresh []string) []string {
	var problems []string
	problem := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	checked := map[time.Time]bool{}
	counts := map[time.Time]*clientMinute{}
	at := func(m time.Time) *clientMinute {
		c := counts[m]
		if c == nil {
			c = &clientMinute{}
			counts[m] = c
		}
		return c
	}
	for _, s := range samples {
		if s.Done.IsZero() {
			if measured[s.Phase] {
				problem("sample %s has no finish time", s.ID)
			}
			continue
		}
		m := minuteOf(s.Done)
		if measured[s.Phase] {
			checked[m] = true
		}
		if !s.Started || s.Status < 200 {
			continue // no response the hub counts in a class
		}
		c := at(m)
		edge := nearEdge(s.Done)
		if !edge {
			c.loAny++
		}
		switch {
		case ok2xx(s.Status):
			c.in2xx++
			if !edge {
				c.lo2xx++
			}
		case s.Status >= 500 && s.Phase == phaseSocket:
			c.socket5xxIn++
		}
		if !edge {
			continue
		}
		// Within clockSkew of an edge: the hub may have counted it in the
		// minute beside.
		beside := m.Add(-time.Minute)
		if s.Done.Sub(m) >= clockSkew {
			beside = m.Add(time.Minute)
		}
		b := at(beside)
		switch {
		case ok2xx(s.Status):
			b.out2xx++
		case s.Status >= 500 && s.Phase == phaseSocket:
			b.socket5xxOut++
		}
	}
	minutes := make([]time.Time, 0, len(checked))
	for m := range checked {
		minutes = append(minutes, m)
	}
	sort.Slice(minutes, func(i, j int) bool { return minutes[i].Before(minutes[j]) })
	for _, m := range minutes {
		c := at(m)
		h, ok := hub[m]
		when := m.Format(time.RFC3339)
		if !ok {
			if c.loAny > 0 {
				problem("minute %s: the hub has no count record, and the client finished %d responses in it", when, c.loAny)
			}
			continue
		}
		if lo, hi := c.lo2xx, c.in2xx+c.out2xx; h.S2xx < lo || h.S2xx > hi {
			problem("minute %s: the hub counted %d 2xx responses, the client %d (%d to %d within %s of the minute's edges)", when, h.S2xx, c.in2xx, lo, hi, clockSkew)
		}
		if allowed := c.socket5xxIn + c.socket5xxOut; h.S5xx > allowed {
			problem("minute %s: the hub answered %d server errors, %d of them websocket dials the client saw fail", when, h.S5xx, allowed)
		}
	}
	if len(checked) > 0 {
		var client2xx, socket5xx, hub2xx, hub5xx int
		span := map[time.Time]bool{}
		for _, s := range samples {
			if s.Done.IsZero() || !s.Started || s.Status < 200 {
				continue
			}
			span[minuteOf(s.Done.Add(-clockSkew))] = true
			span[minuteOf(s.Done.Add(clockSkew))] = true
			switch {
			case ok2xx(s.Status):
				client2xx++
			case s.Status >= 500 && s.Phase == phaseSocket:
				socket5xx++
			}
		}
		for m := range span {
			hub2xx += hub[m].S2xx
			hub5xx += hub[m].S5xx
		}
		if hub2xx != client2xx {
			problem("over the drill the hub counted %d 2xx responses and the client %d", hub2xx, client2xx)
		}
		if hub5xx > socket5xx {
			problem("over the drill the hub answered %d server errors, %d of them websocket dials the client saw fail", hub5xx, socket5xx)
		}
	}
	problems = append(problems, judgeGenerations(samples, events, measured, fresh)...)
	sort.Strings(problems)
	return problems
}

// judgeGenerations is judgeEvidence's generation check.
func judgeGenerations(samples []sample, events []genEvent, measured map[string]bool, fresh []string) []string {
	type key struct{ box, build string }
	byGen := map[key][]genEvent{}
	for _, e := range events {
		k := key{e.Box, e.Build}
		byGen[k] = append(byGen[k], e)
	}
	for k := range byGen {
		sort.SliceStable(byGen[k], func(i, j int) bool { return byGen[k][i].At.Before(byGen[k][j].At) })
	}
	var problems []string
	for _, s := range samples {
		if !measured[s.Phase] || !s.Complete || !ok2xx(s.Status) || s.Box == "" || s.Build == "" {
			continue
		}
		evs := byGen[key{s.Box, s.Build}]
		var last *genEvent
		for i := range evs {
			if evs[i].At.After(s.Done.Add(clockSkew)) {
				break
			}
			last = &evs[i]
		}
		switch {
		case last != nil && last.Event == "retired" && last.At.Before(s.At.Add(-clockSkew)):
			problems = append(problems, fmt.Sprintf("read %s: %s served %s, which it retired at %s, before the read was sent at %s",
				s.ID, s.Box, s.Build, last.At.Format(time.RFC3339Nano), s.At.Format(time.RFC3339Nano)))
		case last == nil && contains(fresh, s.Build):
			problems = append(problems, fmt.Sprintf("read %s: %s served %s before its generation events show it serving that build", s.ID, s.Box, s.Build))
		}
	}
	return problems
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
