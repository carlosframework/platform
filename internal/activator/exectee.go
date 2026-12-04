package activator

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/carlosframework/platform/internal/applog"
)

// execTee is one stream, stdout or stderr, of an exec child whose output
// is teed (teeStd with Logs set). Every byte goes to the tenant's line
// writer, exactly as before. The journal copy no longer writes the
// agent's stdout itself: it goes, cut into lines, through the agent's
// journal queue (logJournal), the bounded and lossy path the gVisor log
// listener takes since F9 (gvisor follow-ups). A stalled journald
// therefore holds up neither this child's drain nor its Wait, nor any
// other child's output.
//
// Write never fails and never waits on the journal, so os/exec's copy
// keeps the child's pipe drained. os/exec copies through io.Copy, which
// calls ReadFrom when the destination has one: that is how the tee
// learns its stream has ended, and only then is the journal copy's last
// line flushed and the child's dropped count reported.
type execTee struct {
	tenant  *applog.LineWriter
	journal *applog.LineWriter
	child   *execJournalCopy
}

func (t *execTee) Write(p []byte) (int, error) {
	_, _ = t.journal.Write(p)
	_, _ = t.tenant.Write(p)
	return len(p), nil
}

// ReadFrom copies r into the tee until it ends, then closes the journal
// copy's stream. It returns r's error, if not EOF.
func (t *execTee) ReadFrom(r io.Reader) (n int64, err error) {
	defer t.end()
	buf := make([]byte, 32<<10)
	for {
		m, rerr := r.Read(buf)
		if m > 0 {
			t.Write(buf[:m])
			n += int64(m)
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return n, nil
			}
			return n, rerr
		}
	}
}

// end flushes the journal copy's last line and reports what the child's
// journal line cap dropped so far. The tenant's writer keeps its tail, as
// it always has.
func (t *execTee) end() {
	t.journal.Close()
	if n := t.child.cap.flush(); n > 0 {
		t.child.report(n)
	}
}

// execJournalCopy is one exec child's lines into the agent's journal,
// shared by its two streams and held to one line cap, as one log
// listener's are (logListener.journalLine): a flooding child cannot take
// the agent's whole journal budget from the others.
type execJournalCopy struct {
	journal *logJournal
	label   string
	cap     lineCap
}

// execTeeNow is the clock of each child's journal line cap; tests fix it.
var execTeeNow = time.Now

func newExecJournalCopy(label string) *execJournalCopy {
	return &execJournalCopy{journal: agentJournal(), label: label, cap: newLineCap(logJournalLinesPerMin, logJournalLineBurst, execTeeNow)}
}

func (c *execJournalCopy) line(line string) {
	ok, report := c.cap.admit(len(line) + 1)
	if report > 0 {
		c.report(report)
	}
	if ok {
		c.journal.putLine(line)
	}
}

// report is the agent-only line logListener.reportJournal writes.
func (c *execJournalCopy) report(n int64) {
	c.journal.putNotice(fmt.Sprintf("%s: dropped %d byte(s) of app output (journal line cap)", c.label, n))
}

func newExecTee(child *execJournalCopy, emit func(string)) *execTee {
	return &execTee{tenant: applog.NewLineWriter(execLogLineMax, emit), journal: applog.NewLineWriter(execLogLineMax, child.line), child: child}
}
