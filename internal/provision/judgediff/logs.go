package judgediff

import (
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Logs is what the standard logger printed during one run. Readers log
// through log.Printf; CaptureLogs redirects it.
type Logs struct {
	mu    sync.Mutex
	b     strings.Builder
	prev  func()
	done  bool
	lines []string
}

// CaptureLogs redirects the standard logger, without timestamps, until Stop
// or the test's end. Captures do not nest; Run's two runs take one each in
// turn. A test using it must not run in parallel with another that logs.
func CaptureLogs(t testing.TB) *Logs {
	l := &Logs{}
	out, flags := log.Writer(), log.Flags()
	log.SetOutput(logWriter{l})
	log.SetFlags(0)
	l.prev = func() { log.SetOutput(out); log.SetFlags(flags) }
	t.Cleanup(l.Stop)
	return l
}

type logWriter struct{ l *Logs }

func (w logWriter) Write(p []byte) (int, error) {
	w.l.mu.Lock()
	defer w.l.mu.Unlock()
	return w.l.b.Write(p)
}

// Stop restores the logger. It is safe to call twice.
func (l *Logs) Stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done {
		return
	}
	l.done = true
	l.prev()
	for _, line := range strings.Split(l.b.String(), "\n") {
		if line != "" {
			l.lines = append(l.lines, line)
		}
	}
}

// Lines stops the capture and returns its lines, in print order.
func (l *Logs) Lines() []string {
	l.Stop()
	return append([]string(nil), l.lines...)
}

// PassFacts is what an allowance may condition on: facts of the filtered
// (on) run. Run fills SkippedFailures; the rest comes from the reader's
// Outcome when it implements FactsOutcome.
type PassFacts struct {
	Housekeeping    bool
	Snapshots       int
	SeedBodies      int
	SkippedFailures int
	App             string // for per-app lines
	EmptyPrunable   map[string]bool
}

// Allowed is one diagnostic G2 lets disappear with a read the filtered run
// no longer makes. A line present in the filter-off run and missing from the
// filtered one is allowed only by an entry whose Pattern matches it, whose
// When (nil: always) holds, which for PerRecord names a skipped key or host
// in the line, and which for NeedsSkippedFailure has facts.SkippedFailures >
// 0. Why cites G2.
//
// App, when set, makes the entry per app: it names the app a line is about
// (as the reader keys PassFacts.EmptyPrunable, e.g. "<acct>/<app>"), and
// When sees the facts with App set to it, so one pass over several apps is
// judged line by line (retention, plan R3-3). An App that names no app
// ("") refuses the line.
type Allowed struct {
	Pattern             *regexp.Regexp
	PerRecord           bool
	NeedsSkippedFailure bool
	When                func(PassFacts) bool
	App                 func(line string) string
	Why                 string
}

// AllowanceTable holds every reader's allowances, keyed by the reader name
// Run is given. It is the one definition of the diagnostic oracle.
type AllowanceTable map[string][]Allowed

// Allowances is the table. Each task's test file declares its allowlist as
// a named slice and registers it with Register from an init func.
var Allowances = AllowanceTable{}

// Register adds a reader's allowlist; registering one reader twice panics.
func (a AllowanceTable) Register(reader string, allow []Allowed) {
	if _, dup := a[reader]; dup {
		panic("judgediff: allowances registered twice for " + reader)
	}
	for _, e := range allow {
		if e.Pattern == nil || e.Why == "" {
			panic("judgediff: an allowance for " + reader + " has no pattern or no why")
		}
	}
	a[reader] = allow
}

// DiffLogs is the G2 diagnostic oracle. Lines are compared as multisets
// (a reader judges a chunk concurrently). Every line in on must be in off
// at least as many times; every line off has more of must be allowed by an
// entry of allow (see Allowed), with skipped the keys and hosts the
// filtered run did not judge.
func DiffLogs(off, on *Logs, skipped map[string]bool, facts PassFacts, allow []Allowed) error {
	count := map[string]int{}
	for _, l := range off.Lines() {
		count[l]++
	}
	for _, l := range on.Lines() {
		count[l]--
	}
	var problems []string
	keys := make([]string, 0, len(count))
	for l := range count {
		keys = append(keys, l)
	}
	sort.Strings(keys)
	for _, line := range keys {
		switch n := count[line]; {
		case n < 0:
			problems = append(problems, fmt.Sprintf("only in the filtered run (x%d): %s", -n, line))
		case n > 0 && !allowedLine(line, skipped, facts, allow):
			problems = append(problems, fmt.Sprintf("missing from the filtered run (x%d), no allowance: %s", n, line))
		}
	}
	if len(problems) > 0 {
		return errors.New("judgediff: log lines differ:\n  " + strings.Join(problems, "\n  "))
	}
	return nil
}

func allowedLine(line string, skipped map[string]bool, facts PassFacts, allow []Allowed) bool {
	for _, a := range allow {
		if !a.Pattern.MatchString(line) {
			continue
		}
		f := facts
		if a.App != nil {
			if f.App = a.App(line); f.App == "" {
				continue
			}
		}
		if a.When != nil && !a.When(f) {
			continue
		}
		if a.NeedsSkippedFailure && facts.SkippedFailures == 0 {
			continue
		}
		if a.PerRecord && !namesAny(line, skipped) {
			continue
		}
		return true
	}
	return false
}

// namesAny reports whether s names one of names as a whole token: not as
// part of a longer host or key (h1.example.com is not h11.example.com).
func namesAny(s string, names map[string]bool) bool {
	for n := range names {
		if Names(s, n) {
			return true
		}
	}
	return false
}

// Names reports whether s mentions name bounded on both sides by a character
// that cannot continue a host or key.
func Names(s, name string) bool {
	if name == "" {
		return false
	}
	for from := 0; ; {
		i := strings.Index(s[from:], name)
		if i < 0 {
			return false
		}
		i += from
		end := i + len(name)
		if (i == 0 || !nameByte(s[i-1])) && (end == len(s) || !nameByte(s[end]) || (s[end] == '.' && (end+1 == len(s) || !nameByte(s[end+1])))) {
			return true
		}
		from = i + 1
	}
}

func nameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_' || c == '/'
}

// StrictErrorAllowed is the strict readers' one outcome rule (plan R3-1)
// when the test has no reference for the filtered run: equal errors (by
// text) pass, and the off run's error may be absent from the on run only
// when it names a skipped key or host and the on run succeeds. A
// replacement error (the on run failing differently) is refused here; a
// test that can predict it uses StrictErrorAllowedWithReference. Every other
// difference fails.
func StrictErrorAllowed(offErr, onErr error, skipped map[string]bool) error {
	switch {
	case errText(offErr) == errText(onErr):
		return nil
	case offErr == nil:
		return fmt.Errorf("judgediff: the filtered run failed where the full run did not: %v", onErr)
	case !namesAny(offErr.Error(), skipped):
		return fmt.Errorf("judgediff: the full run's error names no skipped record: off %v, on %v", offErr, onErr)
	case onErr != nil:
		return fmt.Errorf("judgediff: the filtered run replaced the full run's error (%v) with %v, and there is no reference to check it against", offErr, onErr)
	}
	return nil
}

// StrictErrorAllowedWithReference is StrictErrorAllowed with want, the error
// the filtered run must return as the test established it independently of
// both runs (for example from a full tolerant reference walk: the first
// failing key the filtered run judges, or nil). The on run's error must be
// want, by text. When it differs from the off run's, the off run's error
// must name a skipped key or host, and the off run must not have succeeded.
func StrictErrorAllowedWithReference(offErr, onErr, want error, skipped map[string]bool) error {
	switch {
	case errText(onErr) != errText(want):
		return fmt.Errorf("judgediff: the filtered run's error is %v, the reference predicts %v", onErr, want)
	case errText(offErr) == errText(onErr):
		return nil
	case offErr == nil:
		return fmt.Errorf("judgediff: the filtered run failed where the full run did not: %v", onErr)
	case !namesAny(offErr.Error(), skipped):
		return fmt.Errorf("judgediff: the full run's error names no skipped record: off %v, on %v", offErr, onErr)
	}
	return nil
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return "error: " + err.Error()
}

// LogsOf is a finished capture holding lines, for tests of DiffLogs.
func LogsOf(lines ...string) *Logs {
	return &Logs{done: true, lines: append([]string(nil), lines...)}
}
