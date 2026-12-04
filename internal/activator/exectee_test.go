package activator

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// teeSink is an EventSink that several tee goroutines may call at once.
type teeSink struct {
	mu     sync.Mutex
	lines  map[string][]string // host -> app lines
	events []string
}

func (s *teeSink) App(acct, app, host, line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lines == nil {
		s.lines = map[string][]string{}
	}
	s.lines[host] = append(s.lines[host], line)
}

func (s *teeSink) Event(acct, app, host, level, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, host+": "+msg)
}

func (s *teeSink) of(host string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.lines[host]...)
}

// execTeeFloodLines is the flood child's stdout: three bursts of the
// journal queue's bound, in 1 KiB lines.
const execTeeFloodLines = 3 * logJournalMax / 1024

// TestExecTeeChild is the exec children of the tee tests, run from this
// test binary; it does nothing in a normal run.
func TestExecTeeChild(t *testing.T) {
	switch os.Getenv("CARLOS_EXEC_TEE_CHILD") {
	case "":
		t.Skip("the tee tests' child")
	case "flood":
		w := bufio.NewWriterSize(os.Stdout, 64<<10)
		line := "flood" + strings.Repeat("x", 1018) + "\n"
		for range execTeeFloodLines {
			w.WriteString(line)
		}
		w.Flush()
		os.Stderr.WriteString("flood-err\n")
	case "line":
		os.Stdout.WriteString("b-line\n")
	case "partial":
		os.Stdout.WriteString("whole\nno newline at exit")
	}
	os.Exit(0)
}

func execTeeChild(t *testing.T, mode string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestExecTeeChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), "CARLOS_EXEC_TEE_CHILD="+mode)
	return cmd
}

// stallAgentStreams makes the agent's own stdout and stderr, and its
// journal queue's writer, a journal that has stopped reading: a pipe
// nobody reads, and journal, which blocks every write. The test's
// cleanups put both back.
func stallAgentStreams(t *testing.T, journal *stallWriter) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, agent := os.Stdout, os.Stderr, agentJournal
	j := newLogJournal(journal, logJournalMax)
	os.Stdout, os.Stderr = w, w
	agentJournal = func() *logJournal { return j }
	t.Cleanup(func() {
		os.Stdout, os.Stderr, agentJournal = stdout, stderr, agent
		journal.unstall()
		j.stop()
		// A writer still blocked on the pipe gets EPIPE.
		r.Close()
		w.Close()
	})
}

// A journal that stops reading (journald stalled, the agent's stdout pipe
// full) must not stop the agent draining an exec child's flood, must not
// hold back another child's tenant lines, and must not keep Wait from
// returning: the exec tee's journal copy takes the listener's bounded,
// lossy queue (gvisor follow-ups). The tenant sink gets every line, as
// it always has.
func TestExecTeeStalledJournalBlocksNoDrainNoTenantNoWait(t *testing.T) {
	journal := newStallWriter()
	stallAgentStreams(t, journal)
	sink := &teeSink{}
	b := &ExecBackend{Logs: sink}

	flood := execTeeChild(t, "flood")
	b.teeStd(flood, testRoute("flood.example.com"))
	if err := flood.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { flood.Process.Kill() })
	waited := make(chan error, 1)
	returnsWithin(t, "Wait of the flooding child", 20*time.Second, func() { waited <- flood.Wait() })
	if err := <-waited; err != nil {
		t.Fatalf("flooding child: %v", err)
	}
	// The journal's writer runs on its own: give it a bounded time to
	// reach the stalled write, which holds it from then on.
	select {
	case <-journal.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("nothing reached the journal: the stall was never in the way")
	}

	second := execTeeChild(t, "line")
	b.teeStd(second, testRoute("second.example.com"))
	if err := second.Start(); err != nil {
		t.Fatal(err)
	}
	waited = make(chan error, 1)
	returnsWithin(t, "Wait of the second child", 20*time.Second, func() { waited <- second.Wait() })
	if err := <-waited; err != nil {
		t.Fatalf("second child: %v", err)
	}
	if got := sink.of("second.example.com"); len(got) != 1 || got[0] != "b-line" {
		t.Fatalf("second child's tenant lines: %q", got)
	}
	got := sink.of("flood.example.com")
	if len(got) != execTeeFloodLines+1 || !slices.Contains(got, "flood-err") {
		t.Fatalf("flooding child's tenant got %d lines, want every one of %d", len(got), execTeeFloodLines+1)
	}
}

// The journal copy is whole lines, each child held to the listener's
// journal line cap with its drop counted once its streams end, and the
// last line flushed even without a newline; the tenant sink is as it
// always was: complete lines, an unterminated tail left out.
func TestExecTeeJournalCopyIsCappedLinesPerChild(t *testing.T) {
	out := &stallWriter{release: make(chan struct{}), entered: make(chan struct{}, 1)}
	out.unstall()
	agent, now := agentJournal, execTeeNow
	j := newLogJournal(out, 64<<20)
	agentJournal = func() *logJournal { return j }
	// A fixed clock: each child's cap gets its burst and no refill.
	fixed := time.Unix(1_700_000_000, 0)
	execTeeNow = func() time.Time { return fixed }
	t.Cleanup(func() { agentJournal, execTeeNow = agent, now; j.stop() })
	sink := &teeSink{}
	b := &ExecBackend{Logs: sink}

	for _, mode := range []string{"partial", "flood"} {
		cmd := execTeeChild(t, mode)
		b.teeStd(cmd, testRoute(mode+".example.com"))
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s child: %v", mode, err)
		}
	}
	// Run returns once both streams are copied, so every line and notice
	// is queued; the journal is drained once its writer has written them
	// all out (logJournal.size counts what it has not finished writing).
	waitFor(t, "the journal drained", func() bool {
		j.mu.Lock()
		defer j.mu.Unlock()
		return j.head == nil && j.size == 0
	})
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	// The flooding child's lines (stdout's and its one stderr line share
	// the cap) that reached the journal, and their bytes.
	floods, kept := 0, 0
	for _, line := range lines {
		if strings.HasPrefix(line, "flood") && !strings.Contains(line, "dropped") {
			floods++
			kept += len(line) + 1
		}
	}
	if floods != logJournalLineBurst {
		t.Errorf("journal got %d flood lines, want the per-child burst %d", floods, logJournalLineBurst)
	}
	if !strings.Contains(out.String(), "no newline at exit\n") {
		t.Error("the journal copy's last line, with no newline, was not flushed at the stream's end")
	}
	// The two streams share the cap; each reports what it took from it at
	// its end, so the notices add up to every flood line the cap dropped.
	var dropped int
	for _, line := range lines {
		var n int
		if _, err := fmt.Sscanf(line, "flood.example.com: dropped %d byte(s) of app output (journal line cap)", &n); err == nil {
			dropped += n
		}
	}
	if want := execTeeFloodLines*1024 + len("flood-err\n") - kept; dropped != want {
		t.Errorf("journal line cap notices count %d bytes, want %d (all the child wrote less what the journal kept)", dropped, want)
	}
	if got := sink.of("partial.example.com"); len(got) != 1 || got[0] != "whole" {
		t.Errorf("tenant lines %q: the tenant sink keeps only complete lines, as before", got)
	}
	if got := sink.of("flood.example.com"); len(got) != execTeeFloodLines+1 {
		t.Errorf("tenant got %d flood lines, want all %d", len(got), execTeeFloodLines+1)
	}
	for _, e := range sink.events {
		t.Errorf("tenant event %q: the journal cap is the journal's alone", e)
	}
}

var _ io.Writer = (*stallWriter)(nil)
