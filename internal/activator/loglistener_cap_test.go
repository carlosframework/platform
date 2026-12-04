package activator

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancectl"
)

// capCapture is what the capped listener hands each sink: the agent's own
// stdout, the tenant's app lines and the tenant's platform notices.
type capCapture struct {
	mu      sync.Mutex
	stdout  bytes.Buffer
	lines   []string
	notices []string
}

func (c *capCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stdout.Write(p)
}
func (c *capCapture) line(s string) {
	c.mu.Lock()
	c.lines = append(c.lines, s)
	c.mu.Unlock()
}
func (c *capCapture) notice(s string) {
	c.mu.Lock()
	c.notices = append(c.notices, s)
	c.mu.Unlock()
}
func (c *capCapture) snapshot() (string, []string, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stdout.String(), append([]string(nil), c.lines...), append([]string(nil), c.notices...)
}

type capClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *capClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *capClock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// capDropped waits until the listener has counted n bytes not yet reported.
func capDropped(t *testing.T, l *logListener, n int64) {
	t.Helper()
	waitFor(t, fmt.Sprint(n, " dropped bytes"), func() bool {
		l.budget.mu.Lock()
		defer l.budget.mu.Unlock()
		return l.budget.dropped == n
	})
}

func capListener(t *testing.T, each bool) (*logListener, string, *capCapture, *capClock) {
	t.Helper()
	got := &capCapture{}
	l, path, clock := capListenerTo(t, each, got, got)
	return l, path, got, clock
}

// capListenerTo is capListener with the agent's stdout written to stdout
// and the tenant's lines and notices to got.
func capListenerTo(t *testing.T, each bool, got *capCapture, stdout io.Writer) (*logListener, string, *capClock) {
	t.Helper()
	return capListenerOpts(t, each, got, logStdout(stdout))
}

// capListenerWith is a listenLogsEach test listener whose journal is set
// by journal (logJournalTo, say).
func capListenerWith(t *testing.T, got *capCapture, journal logOption) (*logListener, string, *capClock) {
	t.Helper()
	return capListenerOpts(t, true, got, journal)
}

func capListenerOpts(t *testing.T, each bool, got *capCapture, journal logOption) (*logListener, string, *capClock) {
	t.Helper()
	dir, err := os.MkdirTemp("", "ll")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "h.run.sock")
	clock := &capClock{now: time.Unix(1_700_000_000, 0)}
	opts := []logOption{logNotice("h.example.com", got.notice), journal, logClock(clock.Now)}
	listen := listenLogs
	if each {
		listen = listenLogsEach
	}
	l, err := listen(path, got.line, opts...)
	if err != nil {
		t.Skipf("cannot bind here (%v); run with TMPDIR=/tmp/g outside the sandbox", err)
	}
	t.Cleanup(func() { l.Close() })
	return l, path, clock
}

// floodLines is n bytes of complete 1 KiB lines.
func floodLines(tag string, n int) []byte {
	line := tag + strings.Repeat("x", 1023-len(tag)) + "\n"
	return bytes.Repeat([]byte(line), n/len(line))
}

// writeAll writes p to c and fails the test if the listener stops reading
// (the write blocks) instead of draining what it does not keep.
func writeAll(t *testing.T, c net.Conn, p []byte) {
	t.Helper()
	done := make(chan error, 1)
	go func() { _, err := c.Write(p); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("writer blocked: the listener stopped draining the flood")
	}
}

// A flood is drained, not left in the socket: the writer never blocks.
// Both sinks, the agent's own stdout and the tenant's lines, get at most
// the burst, and the rest is counted in one "dropped" line to each (F9).
func TestLogListenerCapDrainsAFloodAndReportsItDropped(t *testing.T) {
	t.Parallel()
	_, path, got, _ := capListener(t, true)
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	flood := floodLines("flood", 3*logCapBurst)
	writeAll(t, c, flood)
	c.Close()
	want := fmt.Sprintf("dropped %d byte(s) of app output (rate cap)", len(flood)-logCapBurst)
	waitFor(t, "the dropped notice", func() bool { _, _, n := got.snapshot(); return len(n) > 0 })
	// The journal copy is written out by its own goroutine.
	waitFor(t, "the journal's notices", func() bool {
		s, _, _ := got.snapshot()
		return strings.Contains(s, want+"\n") && strings.HasSuffix(s, "(journal line cap)\n")
	})
	stdout, lines, notices := got.snapshot()
	if len(notices) != 1 || notices[0] != want {
		t.Fatalf("tenant notices = %q, want [%q]", notices, want)
	}
	kept := 0
	for _, l := range lines {
		kept += len(l) + 1
	}
	if kept != logCapBurst || len(lines) != logCapBurst/1024 {
		t.Fatalf("tenant got %d bytes in %d lines, want the %d-byte burst", kept, len(lines), logCapBurst)
	}
	// The journal copy also has its own line cap, which keeps the first
	// of the kept lines and says, in the journal alone, what it left out.
	journalNote := fmt.Sprintf("h.example.com: dropped %d byte(s) of app output (journal line cap)", logCapBurst-logJournalLineBurst*1024)
	agent := strings.TrimSuffix(stdout, "h.example.com: "+want+"\n"+journalNote+"\n")
	if agent == stdout || len(agent) != logJournalLineBurst*1024 || !strings.HasSuffix(agent, "\n") {
		t.Fatalf("agent stdout: %d bytes kept, tail %q; want the journal's line burst then both notices", len(agent), stdout[max(0, len(stdout)-200):])
	}
}

// Over the cap the listener stays cut until a full minute's budget is
// back. It then reports what it dropped and resumes at the start of the
// next line, so a resumed sink never starts with half a line; the bytes
// it skips to reach that line are counted too.
func TestLogListenerCapResumesAtALineAfterReporting(t *testing.T) {
	t.Parallel()
	l, path, got, clock := capListener(t, false)
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	first := floodLines("a", logCapBurst)
	writeAll(t, c, append(first, []byte("partial-dropped-")...))
	capDropped(t, l, int64(len("partial-dropped-")))
	// Not yet a minute: still cut, nothing reported.
	clock.add(30 * time.Second)
	writeAll(t, c, []byte("still-cut-"))
	capDropped(t, l, int64(len("partial-dropped-")+len("still-cut-")))
	clock.add(31 * time.Second)
	writeAll(t, c, []byte("tail-of-a-line\nresumed\n"))
	waitFor(t, "the resumed line", func() bool { _, l, _ := got.snapshot(); return len(l) > len(first)/1024 })
	_, lines, notices := got.snapshot()
	dropped := len("partial-dropped-") + len("still-cut-") + len("tail-of-a-line\n")
	want := fmt.Sprintf("dropped %d byte(s) of app output (rate cap)", dropped)
	if len(notices) != 1 || notices[0] != want {
		t.Fatalf("notices = %q, want [%q]", notices, want)
	}
	if tail := lines[len(first)/1024:]; len(tail) != 1 || tail[0] != "resumed" {
		t.Fatalf("lines after the cut = %q, want [resumed]", tail)
	}
}

// The budget is the listener's, not each connection's: every connection
// of one invocation draws on it.
func TestLogListenerCapIsSharedByTheInvocationsConnections(t *testing.T) {
	t.Parallel()
	l, path, got, _ := capListener(t, true)
	for i := 0; i < 3; i++ {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		writeAll(t, c, floodLines(fmt.Sprint("c", i), logCapBurst))
		if i == 0 {
			waitFor(t, "the first burst", func() bool { _, lines, _ := got.snapshot(); return len(lines) == logCapBurst/1024 })
		} else {
			capDropped(t, l, logCapBurst)
		}
		c.Close()
		capDropped(t, l, 0)
		if i == 0 {
			// The first connection dropped nothing, so the wait above
			// passes before its tee ends; a tee's end flushes the shared
			// count, and a late one would report part of the next burst.
			// Its journal-cap notice is queued after that flush.
			waitFor(t, "the first connection's end", func() bool {
				s, _, _ := got.snapshot()
				return strings.Contains(s, "(journal line cap)\n")
			})
		}
	}
	droppedSum := func(notices []string) int {
		total := 0
		for _, n := range notices {
			var d int
			if _, err := fmt.Sscanf(n, "dropped %d byte(s)", &d); err != nil {
				t.Fatal(n, err)
			}
			total += d
		}
		return total
	}
	waitFor(t, "two bursts reported dropped", func() bool { _, _, n := got.snapshot(); return droppedSum(n) >= 2*logCapBurst })
	_, lines, notices := got.snapshot()
	if total := droppedSum(notices); len(lines)*1024 != logCapBurst || total != 2*logCapBurst {
		t.Fatalf("kept %d lines, dropped %d bytes; want one burst kept and two dropped", len(lines), total)
	}
}

// The listener production's prepare binds for a run reports dropped
// output into the app's own log as a platform warning that applog treats
// as its drop notice, so the app's availability view leaves it out.
func TestRunLogListenerReportsDroppedOutputToTheAppLog(t *testing.T) {
	t.Parallel()
	b, _ := newRootfsBackend(t)
	b.SandboxEffective = execsandbox.EffectiveGVisor
	rt := rootfsRoute(b)
	rt.Runtime = ""
	sink := applog.NewSink("box1", time.Now)
	b.Logs = sink
	_, ctl, logs, _, _, err := b.prepareKeyedAt(rt, instancectl.RoleRun, rt.Socket, 0, nil)
	if err != nil {
		t.Fatalf("prepareKeyedAt: %v", err)
	}
	if ctl != nil {
		t.Cleanup(func() { ctl.Close() })
	}
	t.Cleanup(func() { logs.Close() })
	if logs.label != rt.Host || logs.notice == nil {
		t.Fatalf("run listener label %q, notice set %t", logs.label, logs.notice != nil)
	}
	// The production listener writes to the agent's one journal queue.
	if logs.journal != agentJournal() || logs.ownJournal {
		t.Fatal("run listener does not write to the agent's journal queue")
	}
	stdout := &capCapture{}
	logs.journal = newLogJournal(stdout, logJournalMax) // no connection yet, so no tee writes to it
	t.Cleanup(logs.journal.stop)
	logs.report(4096)
	want := "dropped 4096 byte(s) of app output (rate cap)"
	waitFor(t, "the agent's journal line", func() bool { s, _, _ := stdout.snapshot(); return s != "" })
	if s, _, _ := stdout.snapshot(); s != rt.Host+": "+want+"\n" {
		t.Fatalf("agent stdout = %q", s)
	}
	var found []applog.Record
	for _, recs := range sink.Drain() {
		found = append(found, recs...)
	}
	if len(found) != 1 || found[0].Msg != want || found[0].Level != applog.LevelWarn || found[0].Host != rt.Host || !applog.IsDropNotice(found[0]) {
		t.Fatalf("app log = %+v, want one drop notice %q", found, want)
	}
}
