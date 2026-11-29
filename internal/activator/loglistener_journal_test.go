package activator

import (
	"bytes"
	"fmt"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"
)

// journalDrained reports whether j holds nothing: every queued line is
// written out or discarded.
func journalDrained(j *logJournal) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.size == 0
}

// journald ends a stdout record at a NUL byte as well as at a newline, so
// a charged line with NULs in it would be many journal records (Astra F9
// R2 P2: 512 lines of 2,048 "x\x00" were a million records). The journal
// copy escapes NUL, so one line is one record; the app log keeps the
// tenant's bytes as written.
func TestLogListenerJournalEscapesNULAndTheAppLogKeepsIt(t *testing.T) {
	t.Parallel()
	_, path, got, _ := capListener(t, true)
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	const n = 512
	line := strings.Repeat("x\x00", 2048)
	writeAll(t, c, bytes.Repeat([]byte(line+"\n"), n))
	c.Close()
	waitFor(t, "every line in the app log", func() bool { _, lines, _ := got.snapshot(); return len(lines) == n })
	waitFor(t, "every line in the journal", func() bool { s, _, _ := got.snapshot(); return strings.Count(s, "\n") >= n })
	stdout, lines, notices := got.snapshot()
	if records := strings.Count(stdout, "\n") + strings.Count(stdout, "\x00"); records != n {
		t.Fatalf("the journal copy is %d journald records, want %d: one a line", records, n)
	}
	if want := strings.Repeat(strings.ReplaceAll(line, "\x00", `\x00`)+"\n", n); stdout != want {
		t.Fatalf("journal copy: %d bytes, want %d of escaped lines", len(stdout), len(want))
	}
	for i, l := range lines {
		if l != line {
			t.Fatalf("app log line %d is %d bytes, want the tenant's %d bytes unchanged", i, len(l), len(line))
		}
	}
	if len(notices) != 0 {
		t.Fatalf("tenant notices = %q, want none", notices)
	}
}

// The agent's line budget holds at the writer, on what it writes (Astra
// F9 R2 P2): bursts that each passed their caps while the writer was
// stalled are not written out together when it resumes. In any window it
// writes at most the budget, lines and notices alike, and counts the rest
// in one notice of its own when the budget is back.
func TestLogJournalWriterHoldsStalledBurstsToTheAgentBudget(t *testing.T) {
	t.Parallel()
	w := newStallWriter()
	t.Cleanup(w.unstall)
	clock := &capClock{now: time.Unix(1_700_000_000, 0)}
	j := newLogJournal(w, 64<<20)
	j.lines = newLineCap(logJournalAgentLinesPerMin, logJournalAgentLineBurst, clock.Now)
	t.Cleanup(j.stop)
	j.putLine("first")
	select {
	case <-w.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the writer never wrote")
	}
	// Three bursts a minute apart, each a notice after it: each fits the
	// agent's budget on its own.
	for burst := 0; burst < 3; burst++ {
		clock.add(time.Minute)
		for i := 0; i < logJournalAgentLineBurst; i++ {
			j.putLine("x")
		}
		j.putNotice(fmt.Sprintf("h%d.example.com: dropped 1 byte(s) of app output (rate cap)", burst))
	}
	w.unstall()
	waitFor(t, "the queue written out", func() bool { return journalDrained(j) })
	s := w.String()
	if got := strings.Count(s, "\n"); got != 1+logJournalAgentLineBurst {
		t.Fatalf("the writer wrote %d lines at once, want the first and the agent's burst of %d", got, logJournalAgentLineBurst)
	}
	if strings.Contains(s, "rate cap") {
		t.Fatal("a notice past the budget was written; notices count against it too")
	}
	// The other two bursts and all three notices were discarded, and the
	// count says so once the budget is back.
	clock.add(61 * time.Second)
	j.putLine("after")
	want := fmt.Sprintf("log listener: dropped %d journal line(s) (agent journal line cap)\nafter\n", 2*logJournalAgentLineBurst+3)
	waitFor(t, "the agent's notice", func() bool { return strings.HasSuffix(w.String(), want) })
}

// One listener flooding the journal takes no more than its own burst of
// the agent's budget, so another app's lines still reach the journal
// (Fable F9 R2 P3-1).
func TestLogJournalOneFloodingListenerLeavesOthersRoom(t *testing.T) {
	t.Parallel()
	stdout := &capCapture{}
	j := newLogJournal(stdout, 64<<20)
	t.Cleanup(j.stop)
	clock := &capClock{now: time.Unix(1_700_000_000, 0)}
	j.lines = newLineCap(logJournalAgentLinesPerMin, logJournalAgentLineBurst, clock.Now)
	tenantA, tenantB := &capCapture{}, &capCapture{}
	_, pathA, _ := capListenerWith(t, tenantA, logJournalTo(j))
	_, pathB, _ := capListenerWith(t, tenantB, logJournalTo(j))
	ca, err := net.Dial("unix", pathA)
	if err != nil {
		t.Fatal(err)
	}
	defer ca.Close()
	const n = 100_000
	writeAll(t, ca, bytes.Repeat([]byte("a\n"), n))
	waitFor(t, "the flood in A's app log", func() bool { _, lines, _ := tenantA.snapshot(); return len(lines) == n })
	waitFor(t, "the flood's journal copy written", func() bool { return journalDrained(j) })
	cb, err := net.Dial("unix", pathB)
	if err != nil {
		t.Fatal(err)
	}
	defer cb.Close()
	writeAll(t, cb, []byte("b-line\n"))
	waitFor(t, "B's line in the journal", func() bool { s, _, _ := stdout.snapshot(); return strings.HasSuffix(s, "b-line\n") })
}

// heapAfterGC is the live heap once a full collection has run.
func heapAfterGC() uint64 {
	var m runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// gateWriter blocks every Write until open, then throws the bytes away,
// so a test measuring the heap keeps none of what was written.
type gateWriter struct {
	open    chan struct{}
	entered chan struct{}
}

func (g *gateWriter) Write(p []byte) (int, error) {
	select {
	case g.entered <- struct{}{}:
	default:
	}
	<-g.open
	return len(p), nil
}

// The queue's bound is on the memory it really keeps (Astra F9 R2 P2):
// each line's backing array as the allocator sized it, with its newline,
// and the queue's own bookkeeping; the one write batch is apart from it.
// A 4,096-byte line is the case that grew past its charge: its newline
// took the backing array to the next size class. The heap is measured
// with the queue full and again once it has drained, both with the
// journal and its batch still live, so the difference is the queue's.
// Not parallel: it measures the heap.
func TestLogJournalRetainsNoMoreThanItsBound(t *testing.T) {
	w := &gateWriter{open: make(chan struct{}), entered: make(chan struct{}, 1)}
	j := newLogJournal(w, logJournalMax)
	j.putLine("first")
	select {
	case <-w.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the writer never wrote")
	}
	line := strings.Repeat("y", 4096)
	for i := 0; i < 2*logJournalMax/len(line); i++ {
		j.putLine(line)
	}
	full := heapAfterGC()
	j.mu.Lock()
	size := j.size
	j.mu.Unlock()
	close(w.open)
	waitFor(t, "the queue written out", func() bool { return journalDrained(j) })
	j.stop()
	drained := heapAfterGC()
	runtime.KeepAlive(j)
	if size > logJournalMax {
		t.Fatalf("queue charged %d bytes, over its bound %d", size, logJournalMax)
	}
	held := int64(full) - int64(drained)
	t.Logf("queue charged %d bytes and held %d", size, held)
	// The slack is for the runtime's own churn between the two readings.
	const slack = 64 << 10
	if held > logJournalMax+slack {
		t.Fatalf("the full queue kept %d bytes live, over its bound of %d", held, logJournalMax)
	}
}
