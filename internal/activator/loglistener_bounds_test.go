package activator

import (
	"bytes"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// stallWriter is a journal that has stopped reading: every Write blocks
// until unstall. entered is signalled when a Write is waiting.
type stallWriter struct {
	release chan struct{}
	entered chan struct{}
	once    sync.Once
	mu      sync.Mutex
	got     bytes.Buffer
}

func newStallWriter() *stallWriter {
	return &stallWriter{release: make(chan struct{}), entered: make(chan struct{}, 1)}
}

func (s *stallWriter) Write(p []byte) (int, error) {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	<-s.release
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got.Write(p)
}

func (s *stallWriter) unstall() { s.once.Do(func() { close(s.release) }) }

func (s *stallWriter) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got.String()
}

// returnsWithin fails the test unless f returns inside d.
func returnsWithin(t *testing.T, what string, d time.Duration, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not return within %s", what, d)
	}
}

// A journal that stops reading (journald stalled, the agent's stdout pipe
// full) must not stop the listener draining a flood, must not hold back
// another instance's tenant lines, and must not hold Close: the journal
// copy is lossy and nothing waits on it (Astra F9 R1 P1).
func TestLogListenerStalledJournalBlocksNoDrainNoTenantNoClose(t *testing.T) {
	t.Parallel()
	journal := newStallWriter()
	gotA, gotB := &capCapture{}, &capCapture{}
	a, pathA, _ := capListenerTo(t, true, gotA, journal)
	_, pathB, _ := capListenerTo(t, true, gotB, journal)
	// Cleanups run last first: the journal is released before the
	// listeners close, so a listener stuck on it still ends the test.
	t.Cleanup(journal.unstall)

	ca, err := net.Dial("unix", pathA)
	if err != nil {
		t.Fatal(err)
	}
	defer ca.Close()
	writeAll(t, ca, floodLines("flood", 3*logCapBurst))
	select {
	case <-journal.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("nothing reached the journal")
	}

	cb, err := net.Dial("unix", pathB)
	if err != nil {
		t.Fatal(err)
	}
	defer cb.Close()
	writeAll(t, cb, []byte("b-line\n"))
	waitFor(t, "listener B's tenant line", func() bool {
		_, lines, _ := gotB.snapshot()
		return len(lines) == 1 && lines[0] == "b-line"
	})

	// A's drop notice reaches its tenant through the stalled journal's
	// lossy path, and Close does not wait for the journal.
	ca.Close()
	waitFor(t, "listener A's drop notice", func() bool { _, _, n := gotA.snapshot(); return len(n) == 1 })
	returnsWithin(t, "Close of the flooded listener", 5*time.Second, func() { a.Close() })
	_, lines, _ := gotA.snapshot()
	if len(lines) != logCapBurst/1024 {
		t.Fatalf("listener A's tenant got %d lines, want the %d-line burst", len(lines), logCapBurst/1024)
	}
}

// The line-start recovery after a cut belongs to each connection, while
// the byte budget stays shared (Astra F9 R1 P2): another connection's
// newline must not end this one's dropped partial line, and this one's
// partial line must not cost another connection a complete line.
func TestLogListenerCapRecoversLineStartPerConnection(t *testing.T) {
	t.Parallel()
	burst := floodLines("a", logCapBurst)
	tail := func(got *capCapture) []string {
		_, lines, _ := got.snapshot()
		return lines[min(len(lines), len(burst)/1024):]
	}
	// The budget counts a read's dropped bytes before the tee writes out
	// the same read's kept ones, so capDropped can return while the
	// burst's last lines are still on their way to the sink. Wait for
	// all of them, or another connection's line can land among them.
	burstIn := func(t *testing.T, got *capCapture) {
		t.Helper()
		waitFor(t, "the burst's lines", func() bool { _, lines, _ := got.snapshot(); return len(lines) == len(burst)/1024 })
	}
	t.Run("another connection's newline does not end a partial line", func(t *testing.T) {
		t.Parallel()
		l, path, got, clock := capListener(t, true)
		ca, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer ca.Close()
		cb, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer cb.Close()
		writeAll(t, ca, append(append([]byte(nil), burst...), "a-partial-"...))
		capDropped(t, l, int64(len("a-partial-")))
		burstIn(t, got)
		writeAll(t, cb, []byte("b-dropped\n"))
		capDropped(t, l, int64(len("a-partial-")+len("b-dropped\n")))
		clock.add(61 * time.Second)
		writeAll(t, ca, []byte("a-rest\na-next\n"))
		waitFor(t, "a-next", func() bool { tl := tail(got); return len(tl) > 0 && tl[len(tl)-1] == "a-next" })
		if tl := tail(got); len(tl) != 1 {
			t.Fatalf("lines after the cut = %q, want [a-next]: a-rest is the end of a dropped line", tl)
		}
	})
	t.Run("a partial line does not cost another connection a line", func(t *testing.T) {
		t.Parallel()
		l, path, got, clock := capListener(t, true)
		ca, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer ca.Close()
		cb, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer cb.Close()
		writeAll(t, ca, append(append([]byte(nil), burst...), "a-partial-"...))
		capDropped(t, l, int64(len("a-partial-")))
		burstIn(t, got)
		clock.add(61 * time.Second)
		writeAll(t, cb, []byte("b-line\n"))
		waitFor(t, "b-line", func() bool { tl := tail(got); return len(tl) == 1 && tl[0] == "b-line" })
		writeAll(t, ca, []byte("a-rest\na-next\n"))
		waitFor(t, "a-next", func() bool { tl := tail(got); return len(tl) == 2 })
		if tl := tail(got); tl[1] != "a-next" {
			t.Fatalf("lines after the cut = %q, want [b-line a-next]", tl)
		}
	})
}

// A flood of short lines is held to a line cap in the journal copy alone,
// so it cannot turn 1 MiB a minute into half a million journal entries
// (Fable F9 R1 N1); journald's default per-unit limit is 10,000 messages
// in 30 seconds. The app log has its own budgets and gets every line the
// byte cap keeps, with no "dropped" notice; the journal says what it
// left out in an agent-only line.
func TestLogListenerJournalLineCapLeavesTheAppLogWhole(t *testing.T) {
	t.Parallel()
	_, path, got, _ := capListener(t, true)
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	const n = 100_000
	flood := bytes.Repeat([]byte("x\n"), n)
	writeAll(t, c, flood)
	c.Close()
	want := fmt.Sprintf("h.example.com: dropped %d byte(s) of app output (journal line cap)", 2*(n-logJournalLineBurst))
	waitFor(t, "the journal's line-cap notice", func() bool { s, _, _ := got.snapshot(); return strings.HasSuffix(s, want+"\n") })
	waitFor(t, "every line in the app log", func() bool { _, lines, _ := got.snapshot(); return len(lines) == n })
	stdout, _, notices := got.snapshot()
	if len(notices) != 0 {
		t.Fatalf("tenant notices = %q, want none: the byte cap dropped nothing", notices)
	}
	if entries := strings.Count(stdout, "\n"); entries != logJournalLineBurst+1 {
		t.Fatalf("journal got %d lines, want %d and the notice", entries, logJournalLineBurst)
	}
}

// The agent's journal writer holds every listener together to its own
// line budget, so many instances cannot together pass journald's
// per-unit limit; each listener's app log is untouched.
func TestLogJournalLineCapCoversEveryListener(t *testing.T) {
	t.Parallel()
	stdout := &capCapture{}
	j := newLogJournal(stdout, 64<<20)
	t.Cleanup(j.stop)
	clock := &capClock{now: time.Unix(1_700_000_000, 0)}
	j.lines = newLineCap(logJournalAgentLinesPerMin, logJournalAgentLineBurst, clock.Now)
	const listeners = 5
	each := logJournalLineBurst - 24 // inside one listener's own cap
	var tenants [listeners]*capCapture
	var conns [listeners]net.Conn
	for i := range tenants {
		tenants[i] = &capCapture{}
		_, path, _ := capListenerWith(t, tenants[i], logJournalTo(j))
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		conns[i] = c
		writeAll(t, c, bytes.Repeat([]byte(fmt.Sprintf("%c\n", 'a'+i)), each))
		waitFor(t, "the app log's lines", func() bool { _, lines, _ := tenants[i].snapshot(); return len(lines) == each })
	}
	waitFor(t, "every line through the writer", func() bool { return journalDrained(j) })
	clock.add(61 * time.Second)
	writeAll(t, conns[1], []byte("after\n"))
	want := fmt.Sprintf("log listener: dropped %d journal line(s) (agent journal line cap)\nafter\n", listeners*each-logJournalAgentLineBurst)
	waitFor(t, "the agent's line-cap notice", func() bool { s, _, _ := stdout.snapshot(); return strings.HasSuffix(s, want) })
	s, _, _ := stdout.snapshot()
	if lines := strings.Count(s, "\n"); lines != logJournalAgentLineBurst+2 {
		t.Fatalf("journal got %d lines, want the agent's burst of %d, the notice and the line after", lines, logJournalAgentLineBurst)
	}
	for i, tenant := range tenants {
		if _, _, notices := tenant.snapshot(); len(notices) != 0 {
			t.Fatalf("tenant %d notices = %q, want none", i, notices)
		}
	}
}

// A cut that ended mid-line waits for the line's end before it resumes,
// but only for a bounded run of bytes (execLogLineMax, counted from the
// last newline it dropped): output that never prints a newline is not cut
// for good (Fable F9 R1 N2).
func TestLogListenerCapResumesAfterABoundedRunWithoutNewline(t *testing.T) {
	t.Parallel()
	l, path, got, clock := capListener(t, false)
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	burst := floodLines("a", logCapBurst)
	writeAll(t, c, append(append([]byte(nil), burst...), "partial-"...))
	capDropped(t, l, int64(len("partial-")))
	clock.add(61 * time.Second)
	writeAll(t, c, []byte(strings.Repeat("y", execLogLineMax+100)+"\nnext\n"))
	waitFor(t, "next", func() bool { _, lines, _ := got.snapshot(); return lines[len(lines)-1] == "next" })
	_, lines, notices := got.snapshot()
	tail := lines[len(burst)/1024:]
	// The run is "partial-" and the y's; execLogLineMax of it is skipped.
	kept := len("partial-") + execLogLineMax + 100 - execLogLineMax
	if len(tail) != 2 || tail[0] != strings.Repeat("y", kept) {
		t.Fatalf("lines after the cut: %d, first %d bytes; want %d y's then next", len(tail), len(tail[0]), kept)
	}
	want := fmt.Sprintf("dropped %d byte(s) of app output (rate cap)", execLogLineMax)
	if len(notices) != 1 || notices[0] != want {
		t.Fatalf("notices = %q, want [%q]", notices, want)
	}
}

// The journal queue is bounded and lossy: with its writer stuck in a
// write, lines past its bound are dropped and counted, and neither
// putLine nor stop waits. Once the write returns, the queue is written
// out, then one line with the count, and the writer exits.
func TestLogJournalIsBoundedLossyAndNeverWaitedOn(t *testing.T) {
	t.Parallel()
	w := newStallWriter()
	t.Cleanup(w.unstall)
	j := newLogJournal(w, 10*logJournalCost(journalEntry("one")))
	j.putLine("one")
	select {
	case <-w.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the writer never wrote")
	}
	// "one" is charged until its write returns, so nine more fit.
	returnsWithin(t, "putLine with the writer stalled", 5*time.Second, func() {
		for i := 0; i < 100; i++ {
			j.putLine(fmt.Sprintf("%03d", i))
		}
	})
	returnsWithin(t, "stop with the writer stalled", 5*time.Second, j.stop)
	w.unstall()
	want := "one\n"
	for i := 0; i < 9; i++ {
		want += fmt.Sprintf("%03d\n", i)
	}
	want += fmt.Sprintf("log listener: dropped %d byte(s) of app output (journal behind)\n", 91*len("000\n"))
	waitFor(t, "the queue written out", func() bool { return w.String() == want })
}
