// This file is the timers.spec column's grammar: parse the three stored
// shapes ("every <duration>" with an optional " offset <seconds>s",
// "cron <5 fields>", "at <unix>"), compute each
// one's next fire from now (spec §6.1's coalescing — always from now, never
// from the scheduled time), and render the canonical text back for
// Converge and Runner to store and for `carlos schedule ls` to show.

package timerspec

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	KindSchedule = "schedule"
	KindOnce     = "once"

	MinEvery     = time.Minute
	MaxEvery     = 720 * time.Hour
	MaxOnceAhead = 400 * 24 * time.Hour

	// MaxOncePerHost bounds how many pending "at" jobs a single box may
	// hold at once — a later task's (the runner's) enforcement point, kept
	// here with the other schedule-wide limits.
	MaxOncePerHost = 1000
)

// Spec is the parsed timers.spec column — one of three shapes, and the only
// thing the runner needs to know to compute the next fire.
type Spec struct {
	Kind  string
	Every time.Duration
	// Offset is an every-row's phase: it fires at Offset past each
	// epoch-aligned boundary of Every. Zero is the boundary itself. Whole
	// seconds, 0 <= Offset < Every. It lives in the row's own spec text, so
	// whoever holds the row (the runner, the activator's residency rule, a
	// box the instance moved to) computes the same next fire with no other
	// input. Converge is what sets it, from SpreadOffset.
	Offset time.Duration
	Cron   *CronExpr
	At     time.Time
}

// SpreadOffset is the phase of host within an every-period: a hash of the
// host name alone, reduced to whole seconds in [0, every). The instances of
// one app land uniformly over the period and not all on its boundary, where
// each would be awake for the same idle window.
//
// A function of the host and the period only, so it is the same after an
// agent restart, on another box, and when the schedule is declared again.
// The schedule's name is left out on purpose: two schedules of one instance
// with the same period share a phase, and because one hash is reduced by
// each period, a period that divides another (1h and 6h) fires on one of
// the shorter one's ticks. An instance with several schedules is woken once
// for them, not once each.
func SpreadOffset(host string, every time.Duration) time.Duration {
	e := uint64(every / time.Second)
	if e == 0 {
		return 0
	}
	sum := sha256.Sum256([]byte(host))
	return time.Duration(binary.BigEndian.Uint64(sum[:8])%e) * time.Second
}

// ParseSpec reads the canonical column text: "every <duration>" or
// "every <duration> offset <seconds>s", "cron <5 fields>", "at <unix>".
// String is its inverse.
func ParseSpec(s string) (Spec, error) {
	kind, rest, _ := strings.Cut(strings.TrimSpace(s), " ")
	rest = strings.TrimSpace(rest)
	switch kind {
	case "every":
		fields := strings.Fields(rest)
		if len(fields) != 1 && (len(fields) != 3 || fields[1] != "offset") {
			return Spec{}, fmt.Errorf("every: %q: want <duration> or <duration> offset <seconds>s", rest)
		}
		d, err := time.ParseDuration(fields[0])
		if err != nil {
			return Spec{}, fmt.Errorf("every: %w", err)
		}
		if err := ValidEvery(d); err != nil {
			return Spec{}, err
		}
		sp := Spec{Kind: KindSchedule, Every: d}
		if len(fields) == 3 {
			off, err := time.ParseDuration(fields[2])
			if err != nil {
				return Spec{}, fmt.Errorf("every: offset: %w", err)
			}
			if off < 0 || off >= d || off%time.Second != 0 {
				return Spec{}, fmt.Errorf("every: offset %s: want whole seconds from 0 to less than %s", fields[2], shortEvery(d))
			}
			sp.Offset = off
		}
		return sp, nil
	case "cron":
		c, err := ParseCron(rest)
		if err != nil {
			return Spec{}, err
		}
		return Spec{Kind: KindSchedule, Cron: c}, nil
	case "at":
		n, err := strconv.ParseInt(rest, 10, 64)
		if err != nil {
			return Spec{}, fmt.Errorf("at: %q is not a unix time", rest)
		}
		return Spec{Kind: KindOnce, At: time.Unix(n, 0).UTC()}, nil
	}
	return Spec{}, fmt.Errorf("spec %q: want every|cron|at", s)
}

// ValidEvery is the member-facing bound: whole minutes, 1m to 30d.
func ValidEvery(d time.Duration) error {
	switch {
	case d < MinEvery:
		return errors.New("every: shortest interval is 1m")
	case d > MaxEvery:
		return errors.New("every: longest interval is 720h (30 days)")
	case d%time.Minute != 0:
		return errors.New("every: whole minutes only")
	}
	return nil
}

func (s Spec) String() string {
	switch {
	case s.Every > 0 && s.Offset > 0:
		return "every " + shortEvery(s.Every) + " offset " + strconv.FormatInt(int64(s.Offset/time.Second), 10) + "s"
	case s.Every > 0:
		return "every " + shortEvery(s.Every)
	case s.Cron != nil:
		return "cron " + s.Cron.String()
	default:
		return "at " + strconv.FormatInt(s.At.Unix(), 10)
	}
}

// shortEvery renders d the way a member typed it, not the way
// time.Duration.String does: stdlib always spells out hours, minutes AND
// seconds ("6h" comes back "6h0m0s"), which is what a box would have stored
// as the timers.spec column and what `carlos schedule ls` would have shown
// verbatim. ValidEvery only ever lets a whole number of minutes through, so
// d has no seconds component to render; this drops whichever of hours/
// minutes is zero instead of printing it.
func shortEvery(d time.Duration) string {
	h := d / time.Hour
	m := (d % time.Hour) / time.Minute
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	default:
		return fmt.Sprintf("%dh%dm", h, m)
	}
}

// Next is the first fire strictly after now — epoch-aligned for every and
// then shifted by the row's Offset, so one row's fires are always exactly
// Every apart, minute-stepped for cron, the instant itself for a pending once and the
// zero time for a once that has passed. Always from now, never from the
// scheduled time: that is what coalesces a missed run into one (spec §6.1).
func (s Spec) Next(now time.Time) time.Time {
	now = now.UTC()
	switch {
	case s.Every > 0:
		e := int64(s.Every / time.Second)
		o := int64(s.Offset / time.Second)
		n := now.Unix() - o
		k := n / e
		if n < 0 && n%e != 0 {
			k-- // floor, not truncation, for an instant before the first offset
		}
		return time.Unix((k+1)*e+o, 0).UTC()
	case s.Cron != nil:
		return s.Cron.Next(now)
	default:
		if !s.At.After(now) {
			return time.Time{}
		}
		return s.At.UTC()
	}
}
