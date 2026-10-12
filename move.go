package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/awsinv"
	"github.com/carlosframework/platform/internal/hostfence"
	"github.com/carlosframework/platform/internal/hostresolve"
	"github.com/carlosframework/platform/internal/moves"
)

// `carlos move` (spec §12, moves Phase 1 Plan 6 Task 1a): request a move of
// one instance to another region, read its state, cut, abort, and retry a
// stuck one. Operators only, through the console, with
// CARLOS_MOVES_PHASE1 on there. The verb refuses to send anything to a
// console whose move answer lacks the Phase 1 marker (preflight L4), so it
// can never start a legacy move.
//
// Waiting is the default. The wait polls the flat view every two seconds and
// reads detail=1 only when the state or the phase changes (L19). A 429, on a
// read or on a mutation, backs off to ten seconds, is said once, and never
// ends the command: the doors' rate limit answers before any handler, so the
// same call is sent again. The outcome is read only from `last`, bound to the
// id the console gave the move (L2, Review Focus 1), and its regions are that
// move's own, bound from its own answers; a region the wait never learnt is
// never guessed. Exit codes (L24): 0 done, or a command accepted with
// --no-wait (which reads nothing after the acceptance); 3 rolled back or
// aborted; 4 stuck, rolling back past its release deadline, relocating,
// ready for a manual cut, or an outcome not recorded; 5 refused (by the
// console, or before anything was sent); 1 the console not reached, its
// answer unreadable, or a 5xx; 2 a usage error.
//
// What the operator reads is this file's own copy, through moveSay (the copy
// gate's sink, movesLocalSinks), or text the console wrote, as serverText
// through saySpoken. serverText is made only in roundTrip, from the body of a
// response the HTTP client returned (movesServerText). Go's own errors are
// never shown. The flag help is said by moveFlagHelp (movesSinkAllow).

const (
	moveExitDone     = 0
	moveExitError    = 1
	moveExitUsage    = 2
	moveExitRolled   = 3
	moveExitWaiting  = 4
	moveExitRefused  = 5
	moveProtocolMark = "phase1"
)

// The sentences this file adds (copy record MV-N350 to MV-N379, pending).
const (
	moveNotEnabled  = "Moves are not enabled on this console."
	moveNoApp       = "carlos move needs --app: name the app the instance belongs to."
	moveAsRoot      = "Run carlos move as yourself, not as root. It uses your own credentials."
	moveDirectMode  = "carlos move works through a console. Unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR and run carlos auth login."
	moveNotRecorded = "This move's outcome is not recorded."
	moveLimited     = "The console is limiting requests. Checking every 10 seconds."
	moveNeedsHost   = "carlos move needs --host <host>."
	moveNeedsTo     = "carlos move needs --to <region>."
	moveNeedsRetry  = "carlos move resolve needs --retry or --declare-lost <box>."
	moveUnreachable = "Could not reach the console. Check the connection and try again."
	moveUnreadable  = "The console's answer could not be read."
	moveNotFound    = "Not found. Check --account and --app, and that you are a member of the instance's account."
	moveNoSession   = "carlos move could not sign in to a console. Run carlos auth login, or check --console, CARLOS_CONSOLE and CARLOS_SERVICE_TOKEN."
	moveStopped     = "Stopped waiting."
	moveRetryOrLost = "carlos move resolve takes --retry or --declare-lost, not both."
	moveNoAWS       = "declare-lost needs your AWS credentials to confirm the box is stopped or terminated."
	moveNoFlipTime  = "The move's flip time could not be read, so its target cannot be declared lost from here."
	moveOtherLoss   = "The console asks to confirm a loss carlos move does not know. Use carlos ops host resolve."
	moveLossChanged = "The move changed since it was read. Nothing was declared. Run the command again."
)

func moveSay(out io.Writer, line string) {
	fmt.Fprintln(out, line)
}

// serverText is text the console wrote: its refusal sentence, or the stuck
// reason its detail answer carries from the record (a sentence a provision
// transition recorded). It is made only in roundTrip, from the body of a
// response the HTTP client returned, and said only through saySpoken. The
// copy gate holds both (TestMovesServerTextHasOneMaker).
type serverText struct{ spoken string }

// saySpoken says text the console wrote, as it wrote it.
func saySpoken(out io.Writer, t serverText) {
	fmt.Fprintln(out, t.spoken)
}

func runMove(args []string) {
	deps := moveDeps{session: resolveMode, euid: os.Geteuid, poll: 2 * time.Second, stdin: os.Stdin, ec2: awsinv.NewEC2Reader}
	os.Exit(moveMain(context.Background(), args, os.Stdout, deps))
}

// moveDeps are what moveMain reaches outside itself, so a test can run it
// against an httptest console.
type moveDeps struct {
	session func(consoleFlag string) (*apiSession, error)
	euid    func() int
	poll    time.Duration
	// stdin is where a declare-lost confirmation is read; ec2 is the
	// operator's own read-only EC2 seam (awsinv.NewEC2Reader).
	stdin io.Reader
	ec2   func(ctx context.Context, region string) (awsinv.ExactEC2API, error)
}

type moveArgs struct {
	verb                    string // request | status | cut | abort | resolve
	host, to, app           string
	account, accountID      string
	console                 string
	manualCut, noWait, wait bool
	retry                   bool
	lostBox                 string // the box to declare lost (Task 1b)
}

// parseMoveArgs reads `carlos move [status|cut|abort|resolve] <flags>`. Each
// verb takes only its own flags; a flag another verb owns is a usage error.
// Usage problems are said on out and returned as an error.
func parseMoveArgs(args []string, out io.Writer) (moveArgs, error) {
	a := moveArgs{verb: "request"}
	if len(args) > 0 {
		switch args[0] {
		case "status", "cut", "abort", "resolve":
			a.verb, args = args[0], args[1:]
		}
	}
	fs := flag.NewFlagSet("move "+a.verb, flag.ContinueOnError)
	var parsed strings.Builder
	fs.SetOutput(&parsed)
	fs.Usage = func() {} // the help is said by moveFlagHelp
	fs.StringVar(&a.host, "host", "", "the instance's host name")
	fs.StringVar(&a.app, "app", "", "the app the instance belongs to")
	fs.StringVar(&a.app, "a", "", "shorthand for --app")
	fs.StringVar(&a.account, "account", "", "the account the app belongs to (default: your default account)")
	fs.StringVar(&a.accountID, "account-id", "", "the account, by its id")
	fs.StringVar(&a.console, "console", "", "the console to work through (default: the only logged-in one)")
	switch a.verb {
	case "request":
		fs.StringVar(&a.to, "to", "", "the region to move the instance to")
		fs.BoolVar(&a.manualCut, "manual-cut", false, "stop when the move is ready, and cut with carlos move cut")
		fs.BoolVar(&a.noWait, "no-wait", false, "return once the console has accepted the request")
	case "status":
		fs.BoolVar(&a.wait, "wait", false, "wait for the move in flight, or the last one, to finish")
	case "cut", "abort":
		fs.BoolVar(&a.noWait, "no-wait", false, "return once the console has accepted it")
	case "resolve":
		fs.BoolVar(&a.retry, "retry", false, "retry a stuck move once its cause is fixed")
		fs.StringVar(&a.lostBox, "declare-lost", "", "declare the move's target box lost, once AWS shows it stopped or terminated")
		fs.BoolVar(&a.noWait, "no-wait", false, "return once the console has accepted it")
	}
	if err := fs.Parse(args); err != nil {
		moveFlagHelp(out, fs, &parsed)
		return moveArgs{}, err
	}
	if fs.NArg() > 0 {
		moveSay(out, moveNeedsHost)
		return moveArgs{}, errors.New("unexpected arguments")
	}
	switch {
	case a.host == "":
		moveSay(out, moveNeedsHost)
		return moveArgs{}, errors.New("no --host")
	case a.verb == "request" && a.to == "":
		moveSay(out, moveNeedsTo)
		return moveArgs{}, errors.New("no --to")
	case a.verb == "resolve" && a.retry && a.lostBox != "":
		moveSay(out, moveRetryOrLost)
		return moveArgs{}, errors.New("--retry and --declare-lost")
	case a.verb == "resolve" && !a.retry && a.lostBox == "":
		moveSay(out, moveNeedsRetry)
		return moveArgs{}, errors.New("no --retry or --declare-lost")
	}
	if a.verb != "status" {
		a.wait = !a.noWait
	}
	return a, nil
}

// moveFlagHelp says the flag help: what the flag package wrote while parsing
// (its error for a bad flag, if any) and its rendering of the verb's flags
// and their usage strings. It is the copy gate's one help emission
// (movesSinkAllow); the usage strings go to copy review with the CLI page.
func moveFlagHelp(out io.Writer, fs *flag.FlagSet, parsed *strings.Builder) {
	fs.SetOutput(parsed)
	fs.PrintDefaults()
	moveSay(out, strings.TrimRight(parsed.String(), "\n"))
}

// moveMain runs one `carlos move` and returns its exit code.
func moveMain(ctx context.Context, args []string, out io.Writer, d moveDeps) int {
	a, err := parseMoveArgs(args, out)
	if errors.Is(err, flag.ErrHelp) {
		return moveExitDone
	}
	if err != nil {
		return moveExitUsage
	}
	// L25: the operator's own credentials are what count (declare-lost reads
	// the cloud with them), and run as root rootaws replaces them. One rule
	// for the whole verb.
	if d.euid() == 0 {
		moveSay(out, moveAsRoot)
		return moveExitRefused
	}
	// resolveMode's own sentences are in no copy record (the general record
	// is the nearest-region plan's), so carlos move says its own.
	sess, err := d.session(a.console)
	if err != nil {
		moveSay(out, moveNoSession)
		return moveExitError
	}
	if sess == nil {
		moveSay(out, moveDirectMode)
		return moveExitRefused
	}
	acct := resolvedAccount(sess, &a.account, &a.accountID)
	app := resolvedApp(sess, acct, a.app, moveNoApp)
	m := &mover{sess: sess, out: out, host: a.host, poll: d.poll,
		path: apiPath(acct, app, "/instances/"+url.PathEscape(a.host)+"/move")}

	// L4: read the status first, and send nothing to a console that does
	// not answer as Phase 1.
	view, code := m.readFlat(ctx)
	if code >= 0 {
		return code
	}
	if view.Protocol != moveProtocolMark {
		moveSay(out, moveNotEnabled)
		return moveExitRefused
	}

	switch a.verb {
	case "status":
		return m.status(ctx, view, a.wait)
	case "request":
		cut := "auto"
		if a.manualCut {
			cut = "manual"
		}
		return m.mutate(ctx, http.MethodPost, "", map[string]string{"region": a.to, "cut": cut}, a.wait, true)
	case "cut":
		return m.mutate(ctx, http.MethodPost, "/cut", struct{}{}, a.wait, false)
	case "abort":
		return m.mutate(ctx, http.MethodDelete, "", nil, a.wait, false)
	default: // resolve
		if a.lostBox != "" {
			return m.declareLost(ctx, a.lostBox, d, a.wait)
		}
		return m.mutate(ctx, http.MethodPost, "/resolve", map[string]bool{"retry": true}, a.wait, false)
	}
}

// The console's answers, as this CLI reads them (Task 2's shapes, copied
// here as the CLI convention is).
type moveFlat struct {
	State     string       `json:"state"`
	Phase     string       `json:"phase"`
	Target    string       `json:"target"`
	UpdatedAt int64        `json:"updated_at"`
	ID        string       `json:"id"`
	Last      *moveOutcome `json:"last"`
	Protocol  string       `json:"protocol"`
}

// moveOutcome is the record's last close (D11). Reason is read when the
// console's answer carries one; today's record does not, and the CLI never
// makes one up.
type moveOutcome struct {
	ID       string    `json:"id"`
	Outcome  string    `json:"outcome"`
	At       time.Time `json:"at"`
	OfflineS float64   `json:"offline_s"`
	Reason   string    `json:"reason"`
}

type moveAnswer struct {
	moveFlat
	Detail *moveDetailView `json:"detail"`
	// stuck is the journal's stuck reason as server text, set by roundTrip
	// (hasStuck when there is one).
	stuck    serverText
	hasStuck bool
}

type moveDetailView struct {
	From          string       `json:"from"`
	Region        string       `json:"region"`
	Move          *moveJournal `json:"move"`
	Claim         *moveClaim   `json:"claim"`
	TargetReport  *moveReport  `json:"target_report"`
	WaitingForBox string       `json:"waiting_for_box"`
}

type moveJournal struct {
	Incarnation string        `json:"incarnation"`
	ID          string        `json:"id"`
	To          string        `json:"to"`
	Cut         string        `json:"cut"`
	State       string        `json:"state"`
	CutPhase    string        `json:"cut_phase"`
	CutBudgetS  int           `json:"cut_budget_s"`
	FlippedAt   *time.Time    `json:"flipped_at"`
	Reason      string        `json:"reason"`
	WireStuck   string        `json:"stuck_reason"` // read only by roundTrip
	Rollback    *moveRollback `json:"rollback"`
}

type moveRollback struct {
	Reason          string     `json:"reason"`
	TargetPhase     string     `json:"target_phase"`
	ReleaseDeadline *time.Time `json:"release_deadline"`
}

type moveClaim struct {
	Kind  string `json:"kind"`
	MvBox string `json:"target"`
}

type moveReport struct {
	Checks map[string]struct {
		OK     bool   `json:"ok"`
		Reason string `json:"reason"`
	} `json:"checks"`
}

// mover is one invocation's conversation with the move door.
type mover struct {
	sess *apiSession
	out  io.Writer
	host string
	path string
	poll time.Duration
	// limited: a 429 was answered, so the command waits 10 seconds between
	// calls now and has said so (once).
	limited bool
}

func (m *mover) withDetail() string {
	if strings.Contains(m.path, "?") {
		return m.path + "&detail=1"
	}
	return m.path + "?detail=1"
}

// moveTransient is how many failed reads in a row the wait rides out before
// it gives up with exit 1: a console restart is not a failed move.
const moveTransient = 5

// moveReply is one response from the move door, as roundTrip read it.
type moveReply struct {
	status  int
	answer  moveAnswer // decoded, on a 2xx
	body    []byte     // the 2xx body as read (a declare-lost inspection)
	refusal serverText // the console's own sentence, on another status
	refused bool       // refusal holds one
	moved   string     // the console's new origin, on a console-shaped redirect
	failed  bool       // the console was not reached, or its answer not read
	unread  bool       // ... and it was the answer that could not be read
	stopped bool       // the context ended the call
}

// roundTrip sends one request to the move door and reads its response. It is
// the one maker of serverText (movesServerText): the refusal's "error"
// sentence, and the stuck reason of a detail answer, read from the body of
// the response the HTTP client returned.
func (m *mover) roundTrip(ctx context.Context, method, path string, in any) moveReply {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return moveReply{failed: true, unread: true}
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, m.sess.c.base+path, body)
	if err != nil {
		return moveReply{failed: true}
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if m.sess.c.token != "" {
		req.Header.Set("Authorization", "Bearer "+m.sess.c.token)
	}
	res, err := m.sess.c.httpc.Do(req)
	if err != nil {
		return moveReply{failed: true, stopped: ctx.Err() != nil}
	}
	defer res.Body.Close()
	r := moveReply{status: res.StatusCode}
	if moved := consoleMoved(m.sess.c.base, res.StatusCode, res.Header.Get("Location")); moved != nil {
		r.moved = moved.To
		return r
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		r.failed = true
		return r
	}
	if res.StatusCode/100 == 2 {
		r.body = raw
		if json.Unmarshal(raw, &r.answer) != nil {
			r.failed, r.unread = true, true
			return r
		}
		if d := r.answer.Detail; d != nil && d.Move != nil && d.Move.WireStuck != "" {
			r.answer.stuck, r.answer.hasStuck = serverText{spoken: d.Move.WireStuck}, true
		}
		return r
	}
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Error != "" {
		r.refusal, r.refused = serverText{spoken: e.Error}, true
	}
	return r
}

// flat is the reply's flat view.
func (r moveReply) flat() moveFlat {
	return r.answer.moveFlat
}

// sayReply says why a reply ended the command: the console's own sentence
// when it gave one, else this file's.
func (m *mover) sayReply(r moveReply) {
	switch {
	case r.moved != "":
		moveSay(m.out, fmt.Sprintf("This console has moved to %s. Run carlos auth login --console %s, then run the command again.", r.moved, r.moved))
	case r.stopped:
		moveSay(m.out, moveStopped)
	case r.unread:
		moveSay(m.out, moveUnreadable)
	case r.failed:
		moveSay(m.out, moveUnreachable)
	case r.refused:
		saySpoken(m.out, r.refusal)
	case r.status == http.StatusNotFound:
		moveSay(m.out, moveNotFound)
	default:
		moveSay(m.out, fmt.Sprintf("The console answered %d and gave no reason.", r.status))
	}
}

// limit notes a 429: from now on the command waits 10 seconds between calls,
// and says so the first time.
func (m *mover) limit() {
	if !m.limited {
		m.limited = true
		moveSay(m.out, moveLimited)
	}
}

// get reads one answer, riding out 429s (backing off, said once) and a few
// transient failures. code is -1 on success, else the exit code to return.
func (m *mover) get(ctx context.Context, path string) (moveAnswer, int) {
	failures := 0
	for {
		r := m.roundTrip(ctx, http.MethodGet, path, nil)
		ok := !r.failed && r.moved == ""
		switch {
		case ok && r.status == http.StatusOK:
			return r.answer, -1
		case r.moved != "" || r.stopped:
			m.sayReply(r)
			return moveAnswer{}, moveExitError
		case ok && r.status == http.StatusTooManyRequests:
			m.limit()
		case ok && r.status >= 400 && r.status < 500:
			m.sayReply(r)
			return moveAnswer{}, moveExitRefused
		default:
			failures++
			if failures >= moveTransient {
				m.sayReply(r)
				return moveAnswer{}, moveExitError
			}
		}
		if !m.sleep(ctx) {
			moveSay(m.out, moveStopped)
			return moveAnswer{}, moveExitError
		}
	}
}

func (m *mover) interval() time.Duration {
	if m.limited {
		return 5 * m.poll // 10 s at the production 2 s poll
	}
	return m.poll
}

// sleep waits one interval; false when the context ended first.
func (m *mover) sleep(ctx context.Context) bool {
	t := time.NewTimer(m.interval())
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (m *mover) readFlat(ctx context.Context) (moveFlat, int) {
	a, code := m.get(ctx, m.path)
	return a.moveFlat, code
}

func (m *mover) readDetail(ctx context.Context) (moveAnswer, int) {
	a, code := m.get(ctx, m.withDetail())
	if code < 0 && a.Detail == nil {
		a.Detail = &moveDetailView{}
	}
	return a, code
}

// send sends one mutation, sending the same call again after the back-off
// while the doors' rate limit answers 429 (fix round 1, ruling 1: the limit
// answers before any handler, so nothing was done).
func (m *mover) send(ctx context.Context, method, tail string, body any) moveReply {
	for {
		r := m.roundTrip(ctx, method, m.path+tail, body)
		if r.failed || r.moved != "" || r.status != http.StatusTooManyRequests {
			return r
		}
		m.limit()
		if !m.sleep(ctx) {
			return moveReply{failed: true, stopped: true}
		}
	}
}

// mutate sends one move mutation. A refusal is the console's own sentence
// and exit 5. On acceptance the answer names the move (Task 2). With
// --no-wait that answer is all: its state is said, and nothing more is read
// (fix round 2, ruling 2). Else the move's detail, read once now, binds its
// regions, a request says M-C1, and the wait follows the move's id.
func (m *mover) mutate(ctx context.Context, method, tail string, body any, wait, request bool) int {
	return m.accepted(ctx, m.send(ctx, method, tail, body), wait, request)
}

// accepted ends a mutation from the console's reply: a refusal or a failure
// is said and ends it; an acceptance is said (--no-wait) or waited on.
func (m *mover) accepted(ctx context.Context, r moveReply, wait, request bool) int {
	if code := m.refusal(r); code >= 0 {
		return code
	}
	view := r.flat()
	if view.ID == "" || view.Protocol != moveProtocolMark {
		moveSay(m.out, moveNotEnabled)
		return moveExitRefused
	}
	if !wait {
		moveSay(m.out, fmt.Sprintf("Move %s of %s is %s.", view.ID, m.host, view.State))
		return moveExitDone
	}
	w := newMoveWatch(m, view.ID)
	w.toRegion = view.Target
	a, code := m.readDetail(ctx)
	if code >= 0 {
		return code
	}
	w.learn(a)
	if request && w.first("start") {
		moveSay(m.out, moves.MoveStartingLine(m.host, w.fromRegion, w.toRegion))
	}
	return w.run(ctx)
}

// status answers `carlos move status`: without --wait, one line for the
// move in flight (and what the wait would say of its state), or the last
// move's outcome; with --wait, the wait for the move in flight, or the
// outcome of the last one when nothing is in flight.
func (m *mover) status(ctx context.Context, view moveFlat, wait bool) int {
	id := view.ID
	if id == "" && view.Last != nil {
		id = view.Last.ID
	}
	if id == "" {
		moveSay(m.out, fmt.Sprintf("No move is in flight for %s.", m.host))
		return moveExitDone
	}
	w := newMoveWatch(m, id)
	if wait {
		return w.run(ctx)
	}
	a, code := m.readDetail(ctx)
	if code >= 0 {
		return code
	}
	if a.ID == id {
		moveSay(m.out, fmt.Sprintf("Move %s of %s is %s.", id, m.host, a.State))
	}
	// The state's own sentence, and its exit code when it is one the wait
	// would end on (an outcome, stuck, waiting); else 0.
	if code := w.observe(a); code >= 0 {
		return code
	}
	return moveExitDone
}

// moveWatch is the plan's moveWait: it follows one move, by id, and prints
// each sentence once.
type moveWatch struct {
	m                    *mover
	id                   string
	fromRegion, toRegion string // this move's, from its own answers only
	said                 map[string]bool
	lastKey              string
	last                 moveAnswer // the detail read last
}

func newMoveWatch(m *mover, id string) *moveWatch {
	return &moveWatch{m: m, id: id, said: map[string]bool{}}
}

// first reports whether key's sentence is due: true the first time only.
func (w *moveWatch) first(key string) bool {
	if w.said[key] {
		return false
	}
	w.said[key] = true
	return true
}

// learn binds the move's regions from an answer about this move, and only
// such an answer: another move's record never names this one's regions.
func (w *moveWatch) learn(a moveAnswer) {
	if a.ID != w.id {
		return
	}
	if a.Detail.From != "" {
		w.fromRegion = a.Detail.From
	}
	if a.Target != "" {
		w.toRegion = a.Target
	}
}

// run polls until this move ends or needs an operator, and returns the exit
// code. The detail is read only when the state or the phase changes (L19);
// between reads, the detail already read is looked at again, so a release
// deadline that passes while nothing changes is still seen. The outcome is
// never inferred from a state seen: it is last, bound to this move's id.
func (w *moveWatch) run(ctx context.Context) int {
	for first := true; ; first = false {
		if !first && !w.m.sleep(ctx) {
			moveSay(w.m.out, moveStopped)
			return moveExitError
		}
		view, code := w.m.readFlat(ctx)
		if code >= 0 {
			return code
		}
		a := w.last
		if key := view.State + "|" + view.Phase + "|" + view.ID; key != w.lastKey {
			if a, code = w.m.readDetail(ctx); code >= 0 {
				return code
			}
			w.lastKey, w.last = key, a
		}
		if code := w.observe(a); code >= 0 {
			return code
		}
	}
}

// observe prints what one detail answer says of this move, and returns an
// exit code when the wait ends here (else -1).
func (w *moveWatch) observe(a moveAnswer) int {
	w.learn(a)
	host, from, to := w.m.host, w.fromRegion, w.toRegion
	if a.ID != w.id {
		// This move is not in flight: its outcome is last, or it is not
		// recorded (Review Focus 1).
		return w.outcome(a)
	}
	j := a.Detail.Move
	if j == nil {
		j = &moveJournal{}
	}
	if w.first("start") {
		moveSay(w.m.out, moves.MoveStartingLine(host, from, to))
	}
	switch a.State {
	case "preparing":
		if w.first("preparing") {
			moveSay(w.m.out, fmt.Sprintf("Copying data. %s keeps serving while this runs.", host))
		}
		if r := a.Detail.TargetReport; r != nil {
			if w.first("checking") {
				moveSay(w.m.out, fmt.Sprintf("Checking that %s can run %s.", to, host))
			}
			ids := make([]string, 0, len(r.Checks))
			for id := range r.Checks {
				ids = append(ids, id)
			}
			slices.Sort(ids)
			for _, id := range ids {
				if c := r.Checks[id]; !c.OK && c.Reason != "" {
					if w.first("check:" + c.Reason) {
						moveSay(w.m.out, fmt.Sprintf("%s cannot take this move yet: %s.", to, c.Reason))
					}
				}
			}
		}
	case "ready":
		// A cut the source refused (the cut guard, a replica layout it
		// cannot cut) is back at ready with the reason recorded, unpinned
		// until the cause is gone and a repin clears the reason. Until then
		// it is not ready to cut, so M-C12 is not said (fix round 1).
		if j.Reason != "" {
			if w.first("refused:" + j.Reason) {
				moveSay(w.m.out, fmt.Sprintf("The cut did not start: %s.", j.Reason))
			}
			if j.Cut == "manual" {
				return moveExitWaiting
			}
			break
		}
		if j.Cut == "manual" {
			moveSay(w.m.out, fmt.Sprintf("Ready to cut. Run carlos move cut --host %s when you are ready.", host))
			return moveExitWaiting
		}
	case "cutting":
		if j.CutPhase != "" && j.CutPhase != "requested" && j.CutBudgetS > 0 {
			if w.first("cut") {
				moveSay(w.m.out, moves.CutStartingLine(to, host, moves.CutBudgetText(j.CutBudgetS)))
			}
		}
	case "landing", "committed":
		if w.first("landing") {
			moveSay(w.m.out, moves.FlippedLine(from, to))
		}
	case "rolling_back", "reverting":
		reason := j.Reason
		if j.Rollback != nil && j.Rollback.Reason != "" {
			reason = j.Rollback.Reason
		}
		if reason != "" {
			if w.first("rollback") {
				moveSay(w.m.out, moves.MovingBackLine(to, host, reason, from))
			}
		}
		if rb := j.Rollback; rb != nil && rb.ReleaseDeadline != nil && time.Now().After(*rb.ReleaseDeadline) && rb.TargetPhase == "releasing" {
			box := "the target box"
			if c := a.Detail.Claim; c != nil && c.MvBox != "" {
				box = c.MvBox
			}
			moveSay(w.m.out, fmt.Sprintf("Waiting for %s in %s to confirm it has stopped %s. %s is offline.", box, to, host, host))
			return moveExitWaiting
		}
	case "stuck":
		moveSay(w.m.out, fmt.Sprintf("%s could not start in %s or in %s. It is offline. Run carlos move resolve --host %s --retry once the cause is fixed.", host, to, from, host))
		if a.hasStuck {
			saySpoken(w.m.out, a.stuck)
		}
		return moveExitWaiting
	case "relocating":
		if region := a.Detail.WaitingForBox; region != "" {
			moveSay(w.m.out, fmt.Sprintf("%s is waiting for a box in %s. Its last box was terminated before the move finished. Its data up to the last completed upload is kept in %s. It will start when a box joins the region, and any writes after that upload will be reported then.", host, region, region))
			return moveExitWaiting
		}
		moveSay(w.m.out, fmt.Sprintf("%s is relocating after its box was terminated. This move will not finish.", host))
		return moveExitWaiting
	}
	return -1
}

// outcome is the end of a move that is no longer in flight: last, if it is
// this move's, else not recorded. Its regions are the move's own, as the
// wait learnt them; one it never learnt is never filled in from the record
// (fix round 2, ruling 3). Without its region a sentence that names it gives
// way: M-C9 alone for M-C8 (whose destination is unknown), and the outcome
// line for M-C7, M-C9 and the aborted line.
func (w *moveWatch) outcome(a moveAnswer) int {
	host := w.m.host
	l := a.Last
	if l == nil || l.ID != w.id {
		moveSay(w.m.out, moveNotRecorded)
		return moveExitWaiting
	}
	from, to := w.fromRegion, w.toRegion
	switch l.Outcome {
	case "done":
		if to == "" {
			return w.outcomeLine(l, moveExitDone)
		}
		moveSay(w.m.out, moves.MovedLine(host, to, int(math.Round(l.OfflineS))))
		return moveExitDone
	case "rolled_back":
		if from == "" {
			return w.outcomeLine(l, moveExitRolled)
		}
		// M-C8 for a rollback the wait missed only when the outcome carries
		// its reason (ruling 4), and only with its destination known.
		if l.Reason != "" && to != "" && w.first("rollback") {
			moveSay(w.m.out, moves.MovingBackLine(to, host, l.Reason, from))
		}
		moveSay(w.m.out, moves.MovedBackLine(host, from))
		return moveExitRolled
	case "aborted":
		if from == "" {
			return w.outcomeLine(l, moveExitRolled)
		}
		moveSay(w.m.out, fmt.Sprintf("The move was aborted. %s stays in %s.", host, from))
		return moveExitRolled
	}
	moveSay(w.m.out, moveNotRecorded)
	return moveExitWaiting
}

// outcomeLine says the outcome without a region, when the wait never learnt
// the move's own.
func (w *moveWatch) outcomeLine(l *moveOutcome, code int) int {
	moveSay(w.m.out, fmt.Sprintf("Move %s of %s is %s.", l.ID, w.m.host, l.Outcome))
	return code
}

// declareLost is carlos move resolve --declare-lost <box> (Task 1b): claim
// Plan 10's move door, inspect then declare, through declareHostLoss, the
// half carlos ops host resolve shares. The operator types the host name to
// confirm (Paul's ruling of 2026-10-10); the declaration carries the
// challenge's own ID. M-C18 is said for a move-target-lost inspection, with
// the move's flip time from detail=1; a destroyed-local-only one has its own
// sentence. The box is read through the operator's own EC2 credentials,
// never the console's.
func (m *mover) declareLost(ctx context.Context, box string, d moveDeps, wait bool) int {
	a, code := m.readDetail(ctx)
	if code >= 0 {
		return code
	}
	read := a.Detail.Move // the move M-C18 describes
	var flipped *time.Time
	if read != nil {
		flipped = read.FlippedAt
	}
	refused := -1 // the exit code a refusal already said, if any
	stdin := bufio.NewReader(d.stdin)
	door := hostLossDoor{
		inspect: func(ctx context.Context) (hostresolve.Inspection, error) {
			var in hostresolve.Inspection
			r := m.send(ctx, http.MethodPost, "/resolve", map[string]string{"declare_lost": box})
			if code := m.refusal(r); code >= 0 {
				refused = code
				return in, errHostLossNotConfirmed
			}
			if err := json.Unmarshal(r.body, &in); err != nil {
				moveSay(m.out, moveUnreadable)
				refused = moveExitError
				return in, err
			}
			return in, nil
		},
		confirm: func(in hostresolve.Inspection) bool {
			switch in.Details.Consequences.Transition {
			case "move-target-lost":
				// M-C18 describes the move read above: the challenge must
				// name that move, and its incarnation when both carry one
				// (fix round 1, finding 1). Otherwise nothing is shown or
				// declared, and nothing is tried again.
				if read == nil || read.ID != in.Details.Op.ID ||
					(read.Incarnation != "" && in.Details.HolderIncarnation != "" && read.Incarnation != in.Details.HolderIncarnation) {
					moveSay(m.out, moveLossChanged)
					return false
				}
				if flipped == nil {
					moveSay(m.out, moveNoFlipTime)
					return false
				}
				moveSay(m.out, fmt.Sprintf("This declares %s lost. Anything %s wrote on %s after %s is lost. Type the host name to confirm.", box, m.host, box, flipped.UTC().Format("2006-01-02 15:04:05 UTC")))
			case "destroyed-local-only":
				moveSay(m.out, fmt.Sprintf("This records that %s is gone with its disks. %s keeps nothing there that it still needs. Type the host name to confirm.", box, m.host))
			default:
				moveSay(m.out, moveOtherLoss)
				return false
			}
			line, _ := stdin.ReadString('\n')
			if strings.TrimSpace(line) != m.host {
				moveSay(m.out, fmt.Sprintf("That is not %s. Nothing was declared.", m.host))
				return false
			}
			return true
		},
		reader: d.ec2,
		now:    time.Now,
	}
	var declared moveReply
	door.declare = func(ctx context.Context, sub hostfence.Submission) error {
		declared = m.send(ctx, http.MethodPost, "/resolve", map[string]any{"declare_lost": box, "submission": sub})
		return nil
	}
	stage, _ := declareHostLoss(ctx, door)
	switch {
	case refused >= 0:
		return refused
	case stage == hostLossConfirm:
		return moveExitRefused
	case stage == hostLossReader:
		moveSay(m.out, moveNoAWS)
		return moveExitRefused
	case stage == hostLossObserve:
		moveSay(m.out, fmt.Sprintf("AWS does not show %s stopped or terminated, so it cannot be declared lost.", box))
		return moveExitRefused
	}
	return m.accepted(ctx, declared, wait, false)
}

// refusal says a reply that is not an acceptance and returns its exit code,
// or -1 for a 2xx.
func (m *mover) refusal(r moveReply) int {
	switch {
	case r.failed || r.moved != "":
		m.sayReply(r)
		return moveExitError
	case r.status >= 400 && r.status < 500:
		m.sayReply(r)
		return moveExitRefused
	case r.status < 200 || r.status > 299:
		m.sayReply(r)
		return moveExitError
	}
	return -1
}
