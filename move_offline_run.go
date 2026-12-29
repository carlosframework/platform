package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/moves/offlinerun"
	"github.com/carlosframework/platform/internal/provision"
)

// `carlos move offline run` (plan 2026-11-15-offline-move-run, Task 5):
// one offline move carried through from the operator's terminal. It is a
// loop over the same doors the hand verbs post (offlinerun.Runner): read
// status, decide, do at most one thing, sleep 2 s. That loop is the only
// one: it makes every wait and takes every Ctrl-C, its gate makes every
// POST, and each request the run makes is one roundTrip (runWire) that the
// loop decided from a fresh view. Nothing here sends a request again by
// itself, not even after the rate limit's 429: the loop waits 10 s, reads
// status and decides again. Before open any failure,
// limit or first Ctrl-C aborts and follows the move back through finish;
// after open nothing is undone. The only state is the console's record and
// this process's memory, so a dead terminal is picked up with status and
// --resume.
//
// Output (the UX pass in docs/drafts/offline-move-run): one line per
// action, `<HH:MM:SSZ>  <step>  <fact>`, written before the POST goes out
// and completed with its answer; the console's waiting sentence, indented,
// when it changes; --log appends the same bytes as they are written. The
// copy is the OR rows of the moves copy record. Sentences go through
// moveSay (a whole line) or runPiece (part of one); the console's own text
// through saySpoken. The time and step columns (runWatcher.column), the
// separators between pieces (runSep) and the commands printed under a
// sentence (sayRunCommand) are not sentences.

// runLogTrouble is why --log could not be opened or written: the OS's own
// error, shown as OR45's <system error> (a diagnostic, not copy).
type runLogTrouble struct {
	path      string
	logReason string
}

// sayLogTrouble is OR45 for the log at path and the OS's error.
func sayLogTrouble(out io.Writer, path string, err error) {
	t := runLogTrouble{path: path, logReason: err.Error()}
	moveSay(out, fmt.Sprintf("cannot write the log %s: %v", t.path, t.logReason))
}

// runOutput is what run writes to: the terminal and, with --log, the file,
// each written on its own (Astra branch round 1, finding 4). A terminal
// that fails (a session gone) never keeps a line from the file, and a file
// that fails never stops the move: OR45 is said once on standard error
// and the run carries on, still offering the file each line. Write never
// fails, so nothing the run says can end it.
type runOutput struct {
	term   io.Writer
	log    io.Writer // nil without --log
	path   string
	stderr io.Writer
	failed bool // OR45 was said
}

func (o *runOutput) Write(p []byte) (int, error) {
	_, _ = o.term.Write(p)
	if o.log != nil {
		if _, err := o.log.Write(p); err != nil && !o.failed {
			o.failed = true
			sayLogTrouble(o.stderr, o.path, err)
		}
	}
	return len(p), nil
}

// runPiece says part of a line, with no newline: a copy gate sink, like
// moveSay.
func runPiece(out io.Writer, piece string) {
	fmt.Fprint(out, piece)
}

// runSep writes the punctuation between two pieces of a line.
func runSep(out io.Writer, sep string) {
	fmt.Fprint(out, sep)
}

// sayRunCommand prints a command under the sentence that names it,
// indented two spaces.
func sayRunCommand(out io.Writer, verb, host string, extra ...string) {
	fmt.Fprintf(out, "  carlos move offline %s --host %s%s\n", verb, host, strings.Join(extra, ""))
}

// sayRunUsage is OR01 and OR02, before run's flags in its help.
func sayRunUsage(out io.Writer) {
	moveSay(out, "carlos move offline run --host <host> --to <region> [--resume <move-id>] [--no-finish] [--max-offline <duration>] [--probe-path <path>] [--log <file>]")
	moveSay(out, "run carries the move through each step: it stages the data, takes the instance offline, copies it, starts it in the new region and checks that it answers. If a step fails or takes too long before it opens, it moves the instance back.")
}

// runDuration is a duration as the run's lines say it: 30 s, 2 min,
// 3 min 12 s.
func runDuration(d time.Duration) string {
	s := int(d.Round(time.Second) / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%d s", s)
	case s%60 == 0:
		return fmt.Sprintf("%d min", s/60)
	}
	return fmt.Sprintf("%d min %d s", s/60, s%60)
}

// runClock is a UTC time of day as the run's lines say it: 06:12:03Z.
func runClock(t time.Time) string { return t.UTC().Format("15:04:05Z") }

// offlineRun carries one `carlos move offline run`.
func (m *mover) offlineRun(ctx context.Context, a moveArgs, d moveDeps) int {
	stderr := d.stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	out := &runOutput{term: m.out, stderr: stderr}
	if a.logPath != "" {
		f, err := os.OpenFile(a.logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			sayLogTrouble(m.out, a.logPath, err)
			return moveExitError
		}
		defer f.Close()
		// Every write goes to the file as it is made: os.File is
		// unbuffered, and the file is opened to append.
		out.log, out.path = f, a.logPath
	}
	m.out = out
	now, after, probe, interrupts := d.now, d.after, d.probe, d.interrupts
	if now == nil {
		now = time.Now
	}
	if after == nil {
		after = time.After
	}
	if probe == nil {
		probe = probeOnce
	}
	if interrupts == nil {
		interrupts = ctrlC
	}
	policy := offlinerun.DefaultPolicy()
	if a.maxOffline > 0 {
		policy.Offline = a.maxOffline
	}
	policy.NoFinish = a.noFinish
	path := a.probePath
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	ints := offlinerun.NewInterrupts()
	w := &offlineRun{m: m, id: a.resume, said: map[string]bool{}}
	m.sendOnce = true
	wire := &runWire{m: m}
	start := now()
	watch := &runWatcher{w: w, wire: wire, now: now, policy: policy,
		resume: a.resume, bound: a.resume, url: "https://" + m.host + path}
	watch.clock = func() time.Duration { return now().Sub(start) }
	doors := &offlinerun.HTTPDoors{
		Wire:       wire,
		Region:     a.to,
		Interrupts: ints,
		// The run's lines read more of a status view than Decide does:
		// the classifier decodes both, and a body that is not both is
		// not a status view.
		Also:   func() any { return &offlineView{} },
		Viewed: func(_ offlinerun.View, also any) { watch.read(*also.(*offlineView)) },
	}
	fromApp := false
	r := &offlinerun.Runner{
		Doors: doors,
		Probe: func(ctx context.Context) (status int) {
			status, fromApp = probe(ctx, watch.url)
			return status
		},
		FromApp:    func() bool { return fromApp },
		Policy:     policy,
		Clock:      watch.clock,
		After:      after,
		Poll:       offlinerun.DefaultPoll,
		Backoff:    offlinerun.DefaultBackoff,
		FirstReads: moveTransient,
		Watch:      watch,
		Interrupts: ints,
	}
	doors.ServedAgo = r.ServedAgo
	stop := interrupts(ints.Add)
	defer stop()
	done, _, err := r.Run(ctx, offlinerun.NewMemory(a.resume))
	if err != nil {
		return watch.unread(err)
	}
	return watch.end(done)
}

// ctrlC is the real Ctrl-C source: each SIGINT is one add. A hangup, and
// a write to a standard output nobody reads (the SSH session dropped), are
// ignored, so the move goes on (unix only, ignoreDetach).
func ctrlC(add func()) func() {
	ignoreDetach()
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt)
	quit := make(chan struct{})
	go func() {
		for {
			select {
			case <-sig:
				add()
			case <-quit:
				return
			}
		}
	}()
	return func() {
		signal.Stop(sig)
		close(quit)
	}
}

// probeOnce GETs url once and answers its status, 0 when nothing answered.
// fromApp is false for an answer the moved app did not give: one a redirect
// fetched from another host, or one an edge had stored. An edge marks a page
// or an asset from its store with Carlos-Cache: hit and with Age. An edge that
// forwards that answer takes Carlos-Cache off (scrubBackhaulResponse), so Age
// alone counts too. An app that sends its own Age is not told apart from that.
// An edge's shared response cache marks nothing, so its hits still pass as the
// app's.
func probeOnce(ctx context.Context, url string) (status int, fromApp bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, false
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, false
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
	// res.Request is the request that got this answer, the last of any
	// redirects.
	sameHost := strings.EqualFold(res.Request.URL.Hostname(), req.URL.Hostname())
	stored := res.Header.Get("Carlos-Cache") == "hit" || len(res.Header.Values("Age")) > 0
	return res.StatusCode, sameHost && !stored
}

// runWire is the run's offlinerun.Transport: the mover's door, one
// roundTrip a call. It never sends a request again, never waits and never
// prints (TestRunDoorsWireIsSingleShot): the doors over it (offlinerun.HTTPDoors)
// and the Runner's loop own what is sent and when. It keeps the latest
// reply of each kind for the run's lines, which say the console's own
// sentences (server text, said by saySpoken).
type runWire struct {
	m    *mover
	get  moveReply // the latest status read's reply
	post moveReply // the latest POST's
}

func (w *runWire) Do(ctx context.Context, method, tail string, body any) offlinerun.Exchange {
	r := w.m.roundTrip(ctx, method, w.m.door(tail), body)
	if method == http.MethodGet {
		w.get = r
	} else {
		w.post = r
	}
	x := offlinerun.Exchange{Status: r.status}
	switch {
	case r.status/100 == 2 && r.body != nil:
		// A 2xx body that read is handed on as it came, whatever
		// roundTrip's own decoder made of it: offlinerun.ClassifyStatus
		// alone judges it (branch review round 4).
		x.Body = r.body
	case !r.failed:
		x.Body = r.body
	case r.unread:
		// No body to hand on.
	case r.status != 0:
		x.Cut = true // the answer came; its body did not read
	}
	return x
}

// runStatusNotice is how long later status reads may fail before run says
// so (once an outage).
const runStatusNotice = 2 * time.Minute

// sayStatusRefused says a status read the classifier refused for good
// (offlinerun.ClassifyStatus), in the mover's own sentences (sayReply):
// the console's sentence when it gave one; for a reply judged by its
// status, that status, whether or not a body came with it; for a 2xx that
// is not a status view, that its answer could not be read.
func sayStatusRefused(m *mover, r moveReply) {
	if r.status/100 != 2 {
		r.failed, r.unread = false, false
	} else {
		r.failed, r.unread = true, true
	}
	m.sayReply(r)
}

// runWatcher prints the run (offlinerun.Watcher).
type runWatcher struct {
	w      *offlineRun
	wire   *runWire
	last   offlineReply // the latest status view
	now    func() time.Time
	clock  func() time.Duration
	policy offlinerun.Policy
	resume string
	url    string // the probe's

	posted    bool   // a POST went out
	bound     string // the move the run is bound to (--resume's, or its stage's reply's)
	id        string // the move this run carries, once the header named it
	stageSaid int64  // the staged_at whose round was said
	abortSaid bool   // why the run aborts was said
	downSaid  bool   // the outage notice was said for this outage
}

func (rw *runWatcher) out() io.Writer { return rw.w.m.out }

// column starts a step line: the time and the step.
func (rw *runWatcher) column(step string) {
	fmt.Fprintf(rw.out(), "%s  %-7s  ", runClock(rw.now()), step)
}

// sayHeader is M-C1 and OR10, once, when a view first names the move this
// run is bound to: the one its stage created, or --resume's.
func (rw *runWatcher) sayHeader(v offlineView) {
	if rw.id != "" || v.ID == "" || v.ID != rw.bound {
		return
	}
	rw.id = v.ID
	runPiece(rw.out(), moves.MoveStartingLine(rw.w.m.host, v.fromPlace(), v.toPlace()))
	runSep(rw.out(), " ")
	moveSay(rw.out(), fmt.Sprintf("Move %s.", v.ID))
}

// read keeps a status view that answered (the doors' Viewed), before Saw.
func (rw *runWatcher) read(v offlineView) {
	rw.w.learn(v)
	a := rw.wire.get.answer
	rw.last = offlineReply{v: v, waiting: a.waiting, hasWaiting: a.hasWaiting}
	rw.downSaid = false
}

// Unread is a status read that got no view and may yet (finding 6 of the
// branch review). The rate limit's is said once (the mover's sentence);
// the rest are silent until they have gone on for runStatusNotice, said
// once an outage.
func (rw *runWatcher) Unread(limited bool, down time.Duration) {
	if limited {
		rw.w.m.limit()
	}
	if down >= runStatusNotice && !rw.downSaid {
		rw.downSaid = true
		moveSay(rw.out(), fmt.Sprintf("No status from the console for %s. run keeps asking. To see where the move is, run:", runDuration(runStatusNotice)))
		sayRunCommand(rw.out(), "status", rw.w.m.host)
	}
}

// unread ends a run whose status reads never gave a view (the Runner's
// error): refused for good, or failed moveTransient times in a row. A 4xx
// is the console refusing this run before it wrote anything (exit 5); any
// other is an error (exit 1). The class is the classifier's
// (offlinerun.ClassifyStatus); this only says it.
func (rw *runWatcher) unread(err error) int {
	m, r := rw.w.m, rw.wire.get
	switch {
	case errors.Is(err, offlinerun.ErrStatusRefused):
		sayStatusRefused(m, r)
		if r.status >= 400 && r.status <= 499 {
			return moveExitRefused
		}
	case errors.Is(err, offlinerun.ErrNoStatus):
		m.sayReply(r)
	default:
		moveSay(m.out, moveStopped)
	}
	return moveExitError
}

func (rw *runWatcher) Saw(offlinerun.View) {
	r := rw.last
	v := r.v
	rw.sayHeader(v)
	if v.ID == "" || v.ID != rw.id {
		return // another move's view, or none: Decide says what it means
	}
	if r.hasWaiting && r.waiting != rw.w.lastWaiting {
		runSep(rw.out(), "  ")
		saySpoken(rw.out(), r.waiting)
		rw.w.lastWaiting = r.waiting
	}
	rw.w.sayAwaited(v)
	if c := v.Copying; v.State == provision.OfflineStaging && c != nil && c.Answered != 0 && c.Answered == v.StagedAt &&
		c.Answered != rw.stageSaid && c.Phase != moves.OfflinePhaseFailed {
		rw.stageSaid = c.Answered
		rw.column(offlinerun.VerbStage)
		moveSay(rw.out(), fmt.Sprintf("%d of %d objects (%s of %s MB)", c.Done, c.Total, megabytes(c.DoneBytes), megabytes(c.TotalBytes)))
	}
}

// stepOver is the step a step budget belongs to, as OR21 names it, and
// the budget.
func stepOver(reason string, p offlinerun.Policy) (string, time.Duration, bool) {
	switch reason {
	case offlinerun.ReasonBudgetStop:
		return offlinerun.VerbStart, p.Stop, true
	case offlinerun.ReasonBudgetSeal:
		return offlinerun.VerbSeal, p.Seal, true
	case offlinerun.ReasonBudgetLanding:
		return offlinerun.VerbFlip, p.Landing, true
	case offlinerun.ReasonBudgetOpenCheck:
		return offlinerun.VerbOpen, p.OpenCheck, true
	}
	return "", 0, false
}

// sayWhy says, once, why the run moves the instance back.
func (rw *runWatcher) sayWhy(reason string) {
	if rw.abortSaid {
		return
	}
	rw.abortSaid = true
	v, host := rw.last.v, rw.w.m.host
	from := v.fromPlace()
	p := rw.policy
	switch reason {
	case offlinerun.ReasonInterrupted:
		// OR28 was said at the Ctrl-C.
	case offlinerun.ReasonFailed:
		// What failed, in words that fit what run does next (finding 7 of
		// the branch review): never MV-O6's, MV-O9's or MV-O185's advice to
		// run abort or stage, since run is aborting by itself.
		kind, why, failed := v.failure()
		c := v.Copying
		switch {
		case v.State == provision.OfflineStaging && c != nil && c.Phase == moves.OfflinePhaseFailed:
			rw.column(offlinerun.VerbAbort)
			moveSay(rw.out(), fmt.Sprintf("The last staging round failed: %s. %s keeps serving and nothing went offline.", c.Trouble, host))
		case failed && kind == failTarget:
			rw.column(offlinerun.VerbAbort)
			moveSay(rw.out(), moves.MovingBackLine(v.toPlace(), host, why, from))
		case failed:
			moveSay(rw.out(), fmt.Sprintf("The move could not finish a step: %s.", why))
			rw.column(offlinerun.VerbAbort)
			moveSay(rw.out(), fmt.Sprintf("Moving it back to %s.", from))
		default:
			rw.column(offlinerun.VerbAbort)
			moveSay(rw.out(), fmt.Sprintf("Moving it back to %s.", from))
		}
	case offlinerun.ReasonStageRounds:
		rw.column("limit")
		moveSay(rw.out(), fmt.Sprintf("Stopped staging after %d rounds: each still copied over 1 MB. %s keeps serving and nothing went offline.", p.MaxStageRounds, host))
	case offlinerun.ReasonStageAttempts:
		rw.column("limit")
		moveSay(rw.out(), fmt.Sprintf("Stopped staging after %d tries without starting a round. %s keeps serving and nothing went offline.", p.MaxStageAttempts, host))
	case offlinerun.ReasonBudgetOffline:
		rw.column("limit")
		moveSay(rw.out(), fmt.Sprintf("offline for %s, over the limit. Moving it back to %s.", runDuration(p.Offline), from))
	default:
		step, limit, ok := stepOver(reason, p)
		if !ok {
			return
		}
		rw.column("limit")
		moveSay(rw.out(), fmt.Sprintf("The %s step took over %s. Moving it back to %s.", step, runDuration(limit), from))
	}
}

// Acting is everything said before the gate dispatches a POST: why an
// abort was decided, and the step line's time and step, which the log
// keeps even if the process dies with the request in flight. "sent" comes
// with the answer (Acted), so a POST the gate withdraws (a Ctrl-C was
// pending) was never said to be sent.
func (rw *runWatcher) Acting(a offlinerun.Action, _ offlinerun.Memory) {
	p, ok := a.(offlinerun.Post)
	if !ok {
		return
	}
	if p.Verb == offlinerun.VerbAbort && p.Reason != "" {
		rw.sayWhy(p.Reason)
	}
	rw.column(p.Verb)
}

// Withdrawn ends the step line of a POST the gate did not send.
func (rw *runWatcher) Withdrawn(a offlinerun.Action) {
	if _, ok := a.(offlinerun.Post); ok {
		runSep(rw.out(), "\n")
	}
}

// sayAnswer completes a step line with how the door answered.
func (rw *runWatcher) sayAnswer(verb string, ans offlinerun.Answer) {
	out := rw.out()
	runSep(out, ", ")
	r := rw.wire.post
	switch {
	case ans.Accepted:
		runPiece(out, "accepted")
		if verb == offlinerun.VerbStart {
			runSep(out, ". ")
			runPiece(out, "Offline from now.")
		}
		runSep(out, "\n")
	case r.refused:
		// The console's own sentence: a refusal, or a 5xx that says why
		// (whose write the next status read decides).
		runPiece(out, "refused: ")
		saySpoken(out, r.refusal)
	case ans.Refused || ans.Limited:
		runPiece(out, "refused: ")
		moveSay(out, fmt.Sprintf("The console answered %d and gave no reason.", r.status))
	default:
		moveSay(out, "no answer, checking where the move stands")
	}
}

func (rw *runWatcher) Acted(a offlinerun.Action, res offlinerun.Result, m offlinerun.Memory) {
	rw.bound = m.Bound()
	switch a := a.(type) {
	case offlinerun.Post:
		// A POST the rate limit answered reached no door: the line says
		// the console's answer, and the run has still posted nothing.
		rw.posted = rw.posted || !res.Limited
		runPiece(rw.out(), "sent")
		rw.sayAnswer(a.Verb, res.Answer)
		rw.w.learn(rw.lastPostView())
		rw.sayHeader(rw.lastPostView())
		rw.sayLimited(res.Answer)
	case offlinerun.Nudge:
		rw.column("waiting")
		rw.w.learn(rw.lastPostView())
		if res.Accepted {
			moveSay(rw.out(), fmt.Sprintf("no change for %s, woke the boxes", runDuration(m.QuietFor(rw.clock()))))
			return
		}
		runPiece(rw.out(), "sent")
		rw.sayAnswer("nudge", res.Answer)
		rw.sayLimited(res.Answer)
	case offlinerun.Probe:
		if res.Status >= 200 && res.Status <= 299 {
			rw.column("check")
			moveSay(rw.out(), fmt.Sprintf("%s answered %d", rw.url, res.Status))
		}
	}
}

// sayLimited says, once, that the rate limit answered a POST (the mover's
// sentence): the loop waits its back-off, reads status and decides again.
func (rw *runWatcher) sayLimited(ans offlinerun.Answer) {
	if ans.Limited {
		rw.w.m.limit()
	}
}

// lastPostView is the view the last accepted POST answered with.
func (rw *runWatcher) lastPostView() offlineView {
	var v offlineView
	if r := rw.wire.post; !r.failed && r.status >= 200 && r.status <= 299 {
		_ = json.Unmarshal(r.body, &v)
	}
	return v
}

// Interrupted says what a Ctrl-C did. InterruptAbort is OR28, and the
// Runner says it only with the bound move's own view in hand, in a state
// abort still applies to (offlinerun's judge, invariant C): rw.last is that
// view, so the region is that move's. It is never put off to a later view,
// which might be an opened move or someone else's (Astra round 3, P2 3).
func (rw *runWatcher) Interrupted(i offlinerun.Interrupt, _ offlinerun.Memory) {
	host, v := rw.w.m.host, rw.last.v
	switch i {
	case offlinerun.InterruptAbort:
		if from := v.fromPlace(); v.ID == rw.bound && from != "" {
			moveSay(rw.out(), fmt.Sprintf("Moving %s back to %s. Press Ctrl-C again to stop watching.", host, from))
		}
	case offlinerun.InterruptStop:
		moveSay(rw.out(), "Stopped watching. The move is still running. To see where it is, run:")
		sayRunCommand(rw.out(), "status", host)
	case offlinerun.InterruptAfterOpen:
		moveSay(rw.out(), fmt.Sprintf("%s is already served from %s, so the move is not undone. Stopped watching.", host, rw.to(v)))
	case offlinerun.InterruptOpenUncertain:
		// The open got no answer: it may or may not be served yet, so
		// OR40's "already served" would be a guess. status says.
		moveSay(rw.out(), "Stopped watching. The move is still running. To see where it is, run:")
		sayRunCommand(rw.out(), "status", host)
	case offlinerun.InterruptNothingSent:
		moveSay(rw.out(), "Stopped. Nothing was sent.")
	}
}

// from and to are the move's regions as a line names them: the last view's,
// else what the run learnt.
func (rw *runWatcher) from(v offlineView) string {
	if p := v.fromPlace(); p != "" {
		return p
	}
	return rw.w.from
}

func (rw *runWatcher) to(v offlineView) string {
	if p := v.toPlace(); p != "" {
		return p
	}
	return rw.w.to
}

// end says how the run ended and answers its exit code.
func (rw *runWatcher) end(d offlinerun.Done) int {
	host, r := rw.w.m.host, rw.last
	v := r.v
	switch d.Reason {
	case offlinerun.ReasonDone, offlinerun.ReasonAborted:
		rw.w.ended(v)
	case offlinerun.ReasonOpenNoFinish:
		rw.w.sayServed(v)
	case offlinerun.ReasonOtherMove:
		if !rw.posted && rw.resume != "" {
			moveSay(rw.out(), fmt.Sprintf("%s's move is %s, not %s. Nothing was sent.", host, v.ID, rw.resume))
		} else {
			moveSay(rw.out(), fmt.Sprintf("%s now has a different move (%s). This run sent nothing for that move and stopped.", host, v.ID))
		}
		if l := v.Last; l != nil && l.ID == rw.w.id {
			rw.w.sayMayHold(l) // how this run's own move ended
		}
	case offlinerun.ReasonHostHasMove, offlinerun.ReasonStageUncertain:
		// A move this run did not stage, or one it cannot tell is its own
		// (its first stage's reply was lost): never adopted.
		moveSay(rw.out(), fmt.Sprintf("%s already has a move in flight (%s). See where it is, then carry it on:", host, v.ID))
		sayRunCommand(rw.out(), "status", host)
		sayRunCommand(rw.out(), "run", host, " --resume ", v.ID)
	case offlinerun.ReasonStageNotWritten:
		moveSay(rw.out(), fmt.Sprintf("No move is in flight for %s.", host))
	case offlinerun.ReasonMoveGone:
		if rw.posted {
			moveSay(rw.out(), moveNotRecorded)
		} else {
			moveSay(rw.out(), fmt.Sprintf("No move is in flight for %s.", host))
		}
	case offlinerun.ReasonProbeFailed:
		rw.column("check")
		moveSay(rw.out(), fmt.Sprintf("%s did not answer within %s", rw.url, runDuration(rw.policy.Probe)))
		moveSay(rw.out(), fmt.Sprintf("%s is open in %s but not finished. Check the site, then run:", host, rw.to(v)))
		sayRunCommand(rw.out(), "finish", host)
	case offlinerun.ReasonUnexpectedState:
		rw.w.headline(r)
	case offlinerun.ReasonStoppedWatching, offlinerun.ReasonNothingSent:
		// said at the Ctrl-C
	case offlinerun.ReasonStatusRefused:
		// The console's own sentence for it, then where to look.
		sayStatusRefused(rw.w.m, rw.wire.get)
		moveSay(rw.out(), "Stopped watching. The move is still running. To see where it is, run:")
		sayRunCommand(rw.out(), "status", host)
	}
	return d.Exit
}
