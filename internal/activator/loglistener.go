package activator

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/edge"
)

// logListener is the agent's end of a unit's stdout (design §6.4): the
// unit's StandardOutput=file: connects to this AF_UNIX socket, and every
// line is teed to the agent's own stdout (journald) and to the app log
// sink, exactly as teeStd does for an exec child.
//
// systemd opens StandardOutput=file: afresh for EVERY command of the unit,
// so each ExecStartPre, ExecStart, ExecStop and ExecStopPost connects on
// its own. A unit whose ExecStart is its first command (every systemd
// family template) needs one connection: the first is the main process's,
// and any later one is closed unread. The accepted flag never resets by
// design: a listener belongs to one invocation, and a re-exec of the unit
// gets a fresh listener from prepare.
//
// The gVisor run unit was different: its ExecStartPre (runsc delete -force)
// connected first and exited, so the one-connection rule handed that
// connection the tee and closed runsc run's unread. The guest app's first
// write to stdout or stderr then failed with EPIPE and SIGPIPE killed it,
// a clean exit to systemd (SuccessExitStatus 141), so a Rastrillo app that
// logs "rastrillo: serving" right after it binds its socket died before it
// answered one request. listenLogsEach is that unit's listener: it tees
// every connection of the invocation, up to logEachMax. Since F9 only the
// unit's ExecStart connects, through OpenFile=; its other commands write
// to the journal.
//
// EOF ends a connection's log collection and nothing else: it is never a
// sign the process is gone (codex R1-4).
//
// Every byte read passes one budget (logBudget) before either sink: the
// agent's own stdout, which is its journal, and the app log. Over the
// budget the listener keeps reading, so the unit's writes never block,
// and counts what it throws away in a "dropped" line to both (F9).
//
// The journal copy never holds the listener up (F9 R1): lines go to the
// agent's logJournal, a bounded queue one goroutine writes out, and a
// line that does not fit is dropped and counted there. A stalled journald
// therefore stops neither the drain, nor any instance's app log, nor
// Close. The journal copy alone also has line caps, this listener's
// (journalCap) as lines are queued and the agent's (logJournal.lines) as
// they are written, because journald limits carlos-edge's messages; the
// app log keeps only the byte budget.
type logListener struct {
	ln   net.Listener
	emit func(string)
	each bool // tee every connection, up to logEachMax (listenLogsEach)
	// notice reports dropped output to the app log as a platform event;
	// label names the unit's output in the agent's own stdout. journal is
	// the agent's (agentJournal) outside tests; a test's own one is
	// stopped by Close (ownJournal), without waiting for it.
	notice     func(string)
	label      string
	journal    *logJournal
	ownJournal bool
	budget     logBudget
	journalCap lineCap // this listener's lines into the journal
	// admitted counts the connections given a tee. Only the accept loop
	// touches it, and it grows only on admission, so it stops at the limit
	// and a refused connection can never wrap it back under (Astra census
	// review of gvisor-empty-execstart, P2).
	admitted int
	closed   atomic.Bool
	// conns are the accepted connections, kept so Close can shut them and
	// unblock their tees; wg covers the accept loop and the tees.
	mu    sync.Mutex
	conns []net.Conn
	wg    sync.WaitGroup
}

// logEachMax bounds the connections listenLogsEach tees for one invocation.
// A gVisor run unit from before F9 made at most five (ExecStartPre,
// ExecStart, ExecStop and two ExecStopPost); since F9 it makes one. The
// rest of the bound is slack, not a budget.
const logEachMax = 8

// listenLogs is the listener for a unit whose ExecStart is its first
// command: it tees the first connection and closes any later one unread.
func listenLogs(path string, emit func(string), opts ...logOption) (*logListener, error) {
	return listenLogsMode(path, emit, false, opts)
}

// listenLogsEach is the listener for a unit that may connect more than
// once per invocation: it tees every connection, up to logEachMax, so the
// main process's is never the one refused. The gVisor run unit connects
// once, through OpenFile= for its ExecStart (F9), and is kept on this
// listener so a unit started from an older drop-in, whose every command
// connected, still has its guest's stdout teed.
func listenLogsEach(path string, emit func(string), opts ...logOption) (*logListener, error) {
	return listenLogsMode(path, emit, true, opts)
}

// logOption sets what the listener reports dropped output to, or, in
// tests, its stdout and clock. Options apply before the accept loop runs.
type logOption func(*logListener)

// logNotice names the unit's output in the agent's own stdout (label) and
// sends the "dropped" line to the app log through notice, nil for none.
func logNotice(label string, notice func(string)) logOption {
	return func(l *logListener) { l.label, l.notice = label, notice }
}

// logStdout gives a test listener its own journal over w, large enough
// that a test reading w back sees every line.
func logStdout(w io.Writer) logOption {
	return func(l *logListener) { l.journal, l.ownJournal = newLogJournal(w, 64<<20), true }
}

// logJournalTo makes a test listener write to j, shared with other test
// listeners as the agent's is; the test stops j.
func logJournalTo(j *logJournal) logOption {
	return func(l *logListener) { l.journal, l.ownJournal = j, false }
}
func logClock(now func() time.Time) logOption { return func(l *logListener) { l.budget.now = now } }

func listenLogsMode(path string, emit func(string), each bool, opts []logOption) (*logListener, error) {
	l := &logListener{emit: emit, each: each, journal: agentJournal(), budget: logBudget{now: time.Now}}
	for _, o := range opts {
		o(l)
	}
	l.budget.tokens, l.budget.last = logCapBurst, l.budget.now()
	l.journalCap = newLineCap(logJournalLinesPerMin, logJournalLineBurst, l.budget.now)
	ln, err := edge.SecureUnixListen(path)
	if err != nil {
		if l.ownJournal {
			l.journal.stop()
		}
		return nil, err
	}
	l.ln = ln
	l.wg.Add(1)
	go l.accept()
	return l, nil
}

func (l *logListener) accept() {
	defer l.wg.Done()
	for {
		c, err := l.ln.Accept()
		if err != nil {
			return
		}
		if !l.admit() {
			c.Close()
			continue
		}
		l.mu.Lock()
		if l.closed.Load() {
			// Close ran between Accept and here; nothing may outlive it.
			l.mu.Unlock()
			c.Close()
			continue
		}
		l.conns = append(l.conns, c)
		l.wg.Add(1)
		l.mu.Unlock()
		go l.tee(c)
	}
}

// admit reports whether the next connection gets a tee: the first only for
// listenLogs, up to logEachMax for listenLogsEach. Once the limit is reached
// every later call refuses, however many connections arrive. Called only
// from the accept loop.
func (l *logListener) admit() bool {
	limit := 1
	if l.each {
		limit = logEachMax
	}
	if l.admitted >= limit {
		return false
	}
	l.admitted++
	return true
}

func (l *logListener) tee(c net.Conn) {
	defer l.wg.Done()
	defer c.Close()
	var line *applog.LineWriter
	if l.emit != nil {
		// applog.LineWriter owns line assembly and the length cap, so no
		// buffering layer is needed between the connection and the sink.
		line = applog.NewLineWriter(execLogLineMax, l.emit)
	}
	// The journal copy is cut into lines as the app log's is, so a line
	// the journal queue drops goes whole and two connections' lines never
	// join in the agent's stdout.
	journal := applog.NewLineWriter(execLogLineMax, l.journalLine)
	var rec logRecovery // this connection's way back to a line start
	midLine := false    // the last byte this tee passed on was not a newline
	write := func(p []byte) {
		_, _ = journal.Write(p)
		if line != nil {
			_, _ = line.Write(p)
		}
		midLine = p[len(p)-1] != '\n'
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := c.Read(buf)
		if n > 0 {
			skip, keep, report := l.budget.pass(&rec, buf[:n])
			// A cut ends the line it interrupts, in both sinks, so later
			// kept bytes and the "dropped" line never join it.
			if skip > 0 && midLine {
				write([]byte{'\n'})
			}
			if report > 0 {
				l.report(report)
			}
			if keep > 0 {
				write(buf[skip : skip+keep])
			}
			if skip+keep < n && midLine {
				write([]byte{'\n'})
			}
		}
		if err != nil {
			break
		}
	}
	journal.Close()
	if line != nil {
		line.Close()
	}
	if report := l.budget.flush(); report > 0 {
		l.report(report)
	}
	if report := l.journalCap.flush(); report > 0 {
		l.reportJournal(report)
	}
}

// journalLine is one line of the journal copy: past this listener's line
// cap it is dropped and counted, and the count is reported to the journal
// alone, never to the app log, which kept the line.
func (l *logListener) journalLine(line string) {
	ok, report := l.journalCap.admit(len(line) + 1)
	if report > 0 {
		l.reportJournal(report)
	}
	if ok {
		l.journal.putLine(line)
	}
}

// reportJournal writes the agent-only line for n bytes of app output this
// listener kept out of the journal by its line cap.
func (l *logListener) reportJournal(n int64) {
	l.journal.putNotice(fmt.Sprintf("%s: dropped %d byte(s) of app output (journal line cap)", l.labelOr(), n))
}

func (l *logListener) labelOr() string {
	if l.label == "" {
		return "log listener"
	}
	return l.label
}

// report writes the "dropped" line for n bytes to the agent's own stdout,
// naming the unit's output, and to the app log as a platform event. Its
// text ends as applog's own drop notice does, so the app's availability
// view leaves it out too (applog.IsDropNotice). The journal's copy takes
// the same lossy queue as the output it reports on.
func (l *logListener) report(n int64) {
	msg := fmt.Sprintf("dropped %d byte(s) of app output (rate cap)", n)
	l.journal.putNotice(l.labelOr() + ": " + msg)
	if l.notice != nil {
		l.notice(msg)
	}
}

// The listener's budget mirrors the app log's own per-app budget
// (applog.NewSink): 1 MiB a minute sustained, 4 MiB of burst. It sits in
// front of both sinks, so a flood can no longer fill the agent's journal,
// which had no cap of its own.
const (
	logCapRatePerMin = 1 << 20
	logCapBurst      = 4 << 20
	// Once cut, output stays cut until a full minute of budget is back,
	// and an unbroken flood is reported at least this often.
	logCapResume      = logCapRatePerMin
	logCapReportEvery = time.Minute
	// logCapResumeRun bounds how long a connection whose cut ended mid-line
	// waits for that line's end after the cut is over: once this many bytes
	// of it have gone by with no newline, counted from the last newline it
	// dropped, it resumes mid-line (Fable N2). That is the app log's longest
	// line, so a line this long was going to be cut there anyway.
	logCapResumeRun = execLogLineMax
)

// The journal copy's line caps (F9 R1, Fable N1). journald holds a unit
// to 10,000 messages in 30 seconds by default, and every instance's
// journal copy is a line of carlos-edge's: 1 MiB of two-byte lines would
// be half a million. Each listener may queue 4096 lines a minute with a
// burst of 1024, at most 3,072 in any 30 seconds, so one flooding app
// takes a quarter of the agent's burst and leaves the rest to others
// (F9 R2, Fable P3-1). The agent's writer writes 8192 lines a minute from
// all of them together, its own notices included, with a burst of 4096:
// at most 8,192 in any 30 seconds, however long it was stalled, which
// leaves the agent's own lines room under journald's limit. The app log
// has its own budgets and is not held to these.
const (
	logJournalLinesPerMin      = 4096
	logJournalLineBurst        = 1024
	logJournalAgentLinesPerMin = 8192
	logJournalAgentLineBurst   = 4096
)

// logBudget is a token bucket over bytes, shared by every connection of
// one listener. Bytes over it are counted, not kept.
type logBudget struct {
	mu      sync.Mutex
	now     func() time.Time
	tokens  float64
	last    time.Time
	cut     bool  // dropping until logCapResume tokens are back
	dropped int64 // dropped since the last report
	since   time.Time
}

// logRecovery is one connection's way back to the start of a line after
// its output was dropped (F9 R1, Astra P2). It belongs to the connection,
// not the budget: another connection's newline ends none of this one's
// lines, and this one's half line costs no other connection a line.
type logRecovery struct {
	// run is how many bytes of a dropped line this connection has seen
	// since its last newline, up to logCapResumeRun. While it is not zero,
	// the connection skips to its next newline before it keeps anything.
	run int
}

// pass takes one read of the connection rec belongs to: the first skip
// bytes are dropped, the next keep bytes are kept, the rest are dropped.
// report, when not zero, is a dropped count to report now, before the
// kept bytes. A connection resumes only at the start of one of its own
// lines, or after logCapResumeRun bytes with no newline.
func (b *logBudget) pass(rec *logRecovery, p []byte) (skip, keep int, report int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if elapsed := now.Sub(b.last); elapsed > 0 {
		b.tokens = min(logCapBurst, b.tokens+elapsed.Minutes()*logCapRatePerMin)
	}
	b.last = now
	if b.cut && b.tokens >= logCapResume {
		b.cut = false
	}
	if b.cut {
		b.drop(rec, p, now)
		return len(p), 0, b.due(now)
	}
	if rec.run > 0 {
		skip = rec.skip(p)
		if skip > 0 {
			if b.dropped == 0 {
				b.since = now
			}
			b.dropped += int64(skip)
		}
		if skip == len(p) {
			return skip, 0, b.due(now)
		}
	}
	keep = min(len(p)-skip, int(b.tokens))
	b.tokens -= float64(keep)
	if keep > 0 && b.dropped > 0 {
		report, b.dropped = b.dropped, 0
	}
	if rest := p[skip+keep:]; len(rest) > 0 {
		b.cut = true
		b.drop(rec, rest, now)
	}
	if report == 0 {
		report = b.due(now)
	}
	return skip, keep, report
}

// skip is how much of p the connection drops on its way back to a line
// start: up to and including its next newline, or what is left of
// logCapResumeRun. It clears run once the way back is over.
func (r *logRecovery) skip(p []byte) int {
	need := logCapResumeRun - r.run
	switch i := bytes.IndexByte(p, '\n'); {
	case i >= 0 && i < need:
		r.run = 0
		return i + 1
	case len(p) < need:
		r.run += len(p)
		return len(p)
	default:
		r.run = 0
		return need
	}
}

func (b *logBudget) drop(rec *logRecovery, p []byte, now time.Time) {
	if b.dropped == 0 {
		b.since = now
	}
	b.dropped += int64(len(p))
	if i := bytes.LastIndexByte(p, '\n'); i >= 0 {
		rec.run = len(p) - 1 - i
	} else {
		rec.run += len(p)
	}
	rec.run = min(rec.run, logCapResumeRun)
}

// due is the dropped count when a report is a full logCapReportEvery
// overdue, and zero otherwise.
func (b *logBudget) due(now time.Time) int64 {
	if b.dropped == 0 || now.Sub(b.since) < logCapReportEvery {
		return 0
	}
	n := b.dropped
	b.dropped, b.since = 0, now
	return n
}

// flush returns the count not yet reported, for a connection's end.
func (b *logBudget) flush() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.dropped
	b.dropped = 0
	return n
}

// lineCap is a token bucket over lines, for the journal copy alone. Once
// a line is refused it refuses until a minute's lines, or its whole burst
// if that is less, are back, so a sustained flood is not let through one line in every few,
// each with a report. The bytes it refuses are counted for one report
// when it resumes, and at least every logCapReportEvery while it refuses.
type lineCap struct {
	mu      sync.Mutex
	now     func() time.Time
	rate    float64 // lines a minute, and what a resume needs
	burst   float64
	tokens  float64
	last    time.Time
	cut     bool
	dropped int64
	since   time.Time
}

func newLineCap(rate, burst float64, now func() time.Time) lineCap {
	return lineCap{now: now, rate: rate, burst: burst, tokens: burst, last: now()}
}

// admit takes one line of n bytes: ok says whether to keep it, and report,
// when not zero, is a dropped count to report now, before the line.
func (c *lineCap) admit(n int) (ok bool, report int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.refill()
	if c.cut && c.tokens >= min(c.rate, c.burst) {
		c.cut = false
		report, c.dropped = c.dropped, 0
	}
	if !c.cut && c.tokens >= 1 {
		c.tokens--
		return true, report
	}
	if !c.cut {
		c.cut = true
	}
	if c.dropped == 0 {
		c.since = now
	}
	c.dropped += int64(n)
	if now.Sub(c.since) >= logCapReportEvery {
		report, c.dropped, c.since = c.dropped, 0, now
	}
	return false, report
}

// refill adds the tokens due since the last call and returns now. The
// caller holds c.mu.
func (c *lineCap) refill() time.Time {
	now := c.now()
	if elapsed := now.Sub(c.last); elapsed > 0 {
		c.tokens = min(c.burst, c.tokens+elapsed.Minutes()*c.rate)
	}
	c.last = now
	return now
}

// spend takes a token, if there is one, for a line the cap does not
// count: the journal writer's own notice. It reports whether it took one.
func (c *lineCap) spend() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refill()
	if c.tokens < 1 {
		return false
	}
	c.tokens--
	return true
}

// restore puts back a count admit reported that could not be written, to
// be reported again later.
func (c *lineCap) restore(n int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dropped == 0 {
		c.since = c.now()
	}
	c.dropped += n
}

// flush returns the count not yet reported.
func (c *lineCap) flush() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.dropped
	c.dropped = 0
	return n
}

// logJournal is the agent's own stdout as the log listeners write to it:
// bounded, lossy and never waited on (F9 R1, Astra P1). put queues a line
// and returns at once; one goroutine writes the queue out. A line that
// would take the queue past max bytes is dropped and counted, and the
// count is written as one line when the writer next catches up. If the
// writer is stuck in a write, the queue fills, later lines are dropped,
// and nothing else waits.
//
// The writer is the journal's one record boundary (F9 R2): every line it
// writes, app output and notices alike, takes a token of the agent's line
// budget (lines) as it is written, and a line with no token is discarded
// there and counted. Lines that queued up while the writer was stalled
// therefore come out no faster than the budget allows, and neither the
// listeners nor the app log wait for it. Each queued line is one journald
// record: put escapes NUL, which journald also ends a record at, and keeps
// a line under journald's LineMax (48K by default).
type logJournal struct {
	w      io.Writer
	max    int
	mu     sync.Mutex
	head   *logEntry // the queue, oldest first
	tail   *logEntry
	size   int     // bytes held by queued and being-written lines (logJournalCost)
	behind int64   // bytes refused for want of room since the last notice
	lines  lineCap // the agent's line budget, taken as lines are written
	batch  []byte  // the one write buffer, logJournalWriteMax and never grown
	wake   chan struct{}
	done   chan struct{}
	once   sync.Once
}

// logEntry is one queued line: its bytes, newline included, as the
// journal gets them.
type logEntry struct {
	b    []byte
	next *logEntry
}

const (
	// logJournalMax is the agent's queue for every listener together: one
	// listener's burst, logCapBurst.
	logJournalMax = logCapBurst
	// logJournalLineCost is charged for each queued line on top of its
	// backing array: its logEntry (32 bytes on 64-bit) with room to spare.
	logJournalLineCost = 64
	// logJournalLineMax is the longest line put keeps, before escaping:
	// a LineWriter line and its truncation marker, with room. Escaped,
	// four times that is still under journald's LineMax and leaves a
	// notice room in the batch.
	logJournalLineMax = execLogLineMax + 64
	// logJournalWriteMax is the write batch, allocated once: at most this
	// much is written in one write.
	logJournalWriteMax = 64 << 10
	// logJournalNoticeRoom is kept free in the batch for the writer's own
	// notice ahead of a line.
	logJournalNoticeRoom = 128
)

// logJournalCost is what a queued line's bytes keep alive: their backing
// array's capacity, which journalEntry sizes to the allocator's own, and
// logJournalLineCost for the entry around it.
func logJournalCost(b []byte) int { return cap(b) + logJournalLineCost }

// agentJournal is the agent's one logJournal over os.Stdout, shared by
// every listener. Its writer lives as long as the agent.
var agentJournal = sync.OnceValue(func() *logJournal { return newLogJournal(os.Stdout, logJournalMax) })

func newLogJournal(w io.Writer, max int) *logJournal {
	j := &logJournal{w: w, max: max, batch: make([]byte, 0, logJournalWriteMax), wake: make(chan struct{}, 1), done: make(chan struct{})}
	j.lines = newLineCap(logJournalAgentLinesPerMin, logJournalAgentLineBurst, time.Now)
	go j.run()
	return j
}

// putLine queues a line of app output for the journal; putNotice queues
// one of the listeners' own report lines. Both are held to the queue's
// bound now and to the agent's line budget when written. Neither blocks
// on the writer.
func (j *logJournal) putLine(line string)   { j.put(line) }
func (j *logJournal) putNotice(line string) { j.put(line) }

// put queues line as journalEntry makes it, or counts it dropped when the
// queue has no room for what the entry keeps alive.
func (j *logJournal) put(line string) {
	if len(line) > logJournalLineMax {
		line = line[:logJournalLineMax]
	}
	e := &logEntry{b: journalEntry(line)}
	cost := logJournalCost(e.b)
	j.mu.Lock()
	if j.size+cost > j.max {
		j.behind += int64(len(line) + 1)
		j.mu.Unlock()
		return
	}
	if j.tail == nil {
		j.head = e
	} else {
		j.tail.next = e
	}
	j.tail = e
	j.size += cost
	j.mu.Unlock()
	select { // a pending wake already says there is work
	case j.wake <- struct{}{}:
	default:
	}
}

// journalEntry is line as one journald record: each NUL, which would end
// the record, written as the four characters \x00, and a newline. Its
// backing array is grown as append grows one, so its capacity is the
// allocation's real size, the allocator's size class, and the queue's
// bound charges for all of it.
func journalEntry(line string) []byte {
	b := slices.Grow([]byte(nil), len(line)+1+3*strings.Count(line, "\x00"))
	for {
		i := strings.IndexByte(line, 0)
		if i < 0 {
			break
		}
		b = append(append(b, line[:i]...), `\x00`...)
		line = line[i+1:]
	}
	return append(append(b, line...), '\n')
}

// run writes the queue out until stop, then writes what is left and
// returns. A write that never returns leaves this goroutine, and only it,
// waiting.
func (j *logJournal) run() {
	for {
		for j.writeNext() {
		}
		select {
		case <-j.wake:
		case <-j.done:
			for j.writeNext() {
			}
			return
		}
	}
}

// writeNext takes the next lines off the queue, as many as fit the batch,
// keeps those the agent's line budget lets through and writes them in one
// write. With the queue empty it writes the count of lines the queue had
// no room for, if any and if the budget has a line for it. It reports
// whether the queue had lines.
func (j *logJournal) writeNext() bool {
	j.mu.Lock()
	if j.head == nil {
		n := j.behind
		j.behind = 0
		j.mu.Unlock()
		if n > 0 {
			if !j.lines.spend() {
				j.mu.Lock()
				j.behind += n
				j.mu.Unlock()
				return false
			}
			_, _ = fmt.Fprintf(j.w, "log listener: dropped %d byte(s) of app output (journal behind)\n", n)
		}
		return false
	}
	b, cost := j.batch[:0], 0
	for e := j.head; e != nil && len(b)+len(e.b)+logJournalNoticeRoom <= cap(b); e = j.head {
		j.head = e.next
		if j.head == nil {
			j.tail = nil
		}
		cost += logJournalCost(e.b)
		ok, report := j.lines.admit(1)
		if report > 0 {
			if j.lines.spend() {
				b = fmt.Appendf(b, "log listener: dropped %d journal line(s) (agent journal line cap)\n", report)
			} else {
				j.lines.restore(report)
			}
		}
		if ok {
			b = append(b, e.b...)
		}
	}
	j.mu.Unlock()
	if len(b) > 0 {
		_, _ = j.w.Write(b)
	}
	j.mu.Lock()
	j.size -= cost
	j.mu.Unlock()
	return true
}

// stop ends run once the queue is written out. It does not wait.
func (j *logJournal) stop() { j.once.Do(func() { close(j.done) }) }

// Exited always reports false: a log listener knows nothing about process
// state, and this method exists so a caller cannot mistake it for one.
func (l *logListener) Exited() bool { return false }

// Close stops accepting, shuts the accepted connections so blocked tees
// return, and waits for every goroutine. Nothing spawned by the listener
// outlives Close: the process it belonged to is gone or being replaced,
// and a late line must not reach the sink under the old invocation.
func (l *logListener) Close() error {
	if l.closed.Swap(true) {
		return nil
	}
	err := l.ln.Close()
	l.mu.Lock()
	for _, c := range l.conns {
		c.Close()
	}
	l.mu.Unlock()
	l.wg.Wait()
	if l.ownJournal {
		l.journal.stop()
	}
	return err
}
