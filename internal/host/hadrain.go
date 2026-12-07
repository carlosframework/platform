package host

// The drain driver (region HA spec §25.4 steps 1 to 5, H5, §25.15 R3.1):
// the agent-side orchestration of a planned handover of this box. The
// group-maintenance drain verb (root, through a child running as the
// agent's user, hadrain_call.go) asks for it over the agent's drain
// socket (hadrain_socket.go) in two steps:
//
//  1. withdraw: publish the drain state and wait until every live box of
//     the deployment acknowledges it (step 1);
//  2. the verb installs the start fence for the transaction
//     (hadrainfence.go), which closes the tenant start gate;
//  3. move: check the fence, then quiesce (step 2), move each awake host
//     (step 3), publish drained and wait for its acknowledgement, drain the
//     connections (step 4), and report (step 5).
//
// The report carries this agent's incarnation, which changes at every
// restart, and stays in memory until the agent exits. A restarted agent
// has no drain state and no report, so the tool's pre-action check sees
// the drain void (H5); the fence, on disk, still refuses every start.
//
// On a failure every hold still waiting ends with today's answer
// (SetMoveLeft), release work already running goes on under the
// activator's own budgets and obligations, and the drain state and the
// fence stay until drain --cancel. There is no override.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
)

// The drain's bounds (§25.4).
var (
	drainAckEvery      = 5 * time.Second
	drainAckBound      = 2 * time.Minute
	drainInflightBound = 10 * time.Second
	drainConnBound     = 60 * time.Second
	drainTakeBound     = 40 * time.Second
	drainDeadlineBase  = 15 * time.Minute
	drainDeadlinePer20 = time.Minute
	drainQuietPoll     = 100 * time.Millisecond
	// drainQuietBound is how long quiesce and settle wait for the box to
	// settle before the move gives up (#1062), well inside the verb's own
	// timeout, and drainQuietLogEvery how often they say what they wait on.
	drainQuietBound     = 5 * time.Minute
	drainQuietLogEvery  = time.Minute
	drainMovesAtOnce    = 4
	drainPublishTimeout = 2 * time.Minute
)

// agentIncarnation is this process's start identity: new at every agent
// start, never reused (§25.3 H5: an agent restart voids the drain).
var agentIncarnation = newIncarnation()

func newIncarnation() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("t%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// drainDeadline is 15 minutes plus 1 minute per 20 awake hosts: per
// whole 20, rounded down (45 hosts get 17 minutes).
func drainDeadline(awake int) time.Duration {
	return drainDeadlineBase + time.Duration(awake/20)*drainDeadlinePer20
}

// drainActivator is the activator's half (internal/activator hadrainmove.go
// and handover.go).
type drainActivator interface {
	DrainQuietNow() activator.DrainQuiet
	DrainQuietNamed() (activator.DrainQuiet, activator.DrainQuietHosts)
	DrainHosts() []activator.DrainHost
	DrainHeld() []string
	BeginMove(host string) error
	EndMoveStreams(host string) int
	WaitMoveTickets(ctx context.Context, host string) error
	WaitDrainInflight(ctx context.Context, host string) error
	SetMoveReleasing(host string) error
	DrainStop(ctx context.Context, host string) (activator.DrainRelease, error)
	SetMoveTaken(host, holderRef string, lockGen int64) error
	SetMoveLeft(host, reason string)
	EndDrainMoves()
	DrainTakeOwner(ctx context.Context, rt registry.Route) (string, int64, bool)
	ResetDrainHoldStats()
	DrainHoldStatsNow() activator.DrainHoldStats
	BeginDrainReleases()
	DrainReleases() []activator.DrainOutcome
	EndDrainReleases()
}

// drainEdge is the edge's half (internal/edge hadrain.go, hatake.go,
// hadrainconns.go).
type drainEdge interface {
	DrainAckPeers() []string
	AskDrainSeen(ctx context.Context, peer, txn, phase string, id uint64) (bool, error)
	PeerTakes(ref string) bool
	PeerDraining(ref string) bool
	DrainSnapshot(rt registry.Route) boxchoice.WakeSnapshot
	Take(ctx context.Context, peer, host, lifetime string, markerGen int64, txn string) (string, int64, error)
	DrainConnections(ctx context.Context, bound time.Duration) (int, error)
	EndConnectionDrain()
	CloseHeldHost(host string)
}

// drainMarks is the box's drain state (hadrainstate.go).
type drainMarks interface {
	begin(txn string) error
	setDrained() error
	// closeStarts closes the agent's own start gate, from the acknowledged
	// withdrawal until clear (the fence's twin in memory, hadrain_call.go).
	closeStarts()
	clear()
	waitPublished(ctx context.Context) (haDrainMark, error)
}

// drainReport is the drain's JSON report (§25.4 step 5), the contract the
// roll tool reads (Task 6).
type drainReport struct {
	V           int    `json:"v"`
	Transaction string `json:"transaction"`
	// Incarnation is the agent process that made the report.
	Incarnation string `json:"incarnation"`
	// Step is the last step run: "withdraw" or "move".
	Step string `json:"step"`
	// Result is "running", "ok" or "failed".
	Result  string   `json:"result"`
	Reasons []string `json:"reasons"`
	// Fence is the start fence's transaction as the move step read it,
	// at its start and again at its end.
	Fence      string     `json:"fence"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	Acked      []string   `json:"acked"`
	// Departed is the listed peers not waited for: group members whose
	// departure this box has enrolled, termination proven (#1192).
	Departed []string      `json:"departed,omitempty"`
	Moved    []drainMoved  `json:"moved"`
	Released []drainLeft   `json:"released"`
	Unclean  []string      `json:"unclean"`
	Left     []drainLeft   `json:"left"`
	Holds    drainHolds    `json:"holds"`
	Closed   int           `json:"connections_closed_at_bound"`
	Quiet    drainQuietOut `json:"quiet"`
}

// drainMoved is one host moved: its confirmed holder and lock generation.
type drainMoved struct {
	Host   string `json:"host"`
	Holder string `json:"holder"`
	Gen    int64  `json:"gen"`
	// Confirmed is "take", or "lock" when the take timed out and the one
	// lock re-read named the holder (build ruling, Task 4).
	Confirmed string `json:"confirmed"`
}

// drainLeft is a host released without a move, or left by a failed one.
type drainLeft struct {
	Host string `json:"host"`
	// Kind is "worker" (an always-on worker: released with its marker,
	// resumes at departure), "other" (awake, not an HA instance) or, for
	// Left, the failure.
	Kind   string `json:"kind"`
	Marker bool   `json:"marker"`
	Clean  bool   `json:"clean"`
	Reason string `json:"reason,omitempty"`
}

type drainHolds struct {
	LongestMS     int64 `json:"longest_ms"`
	Todays        int   `json:"todays_answer"`
	RefusedAtOnce int   `json:"refused_at_once"`
}

type drainQuietOut struct {
	activator.DrainQuiet
	Held []string `json:"held"`
}

// drainDriver is one agent's drains: at most one transaction at a time.
type drainDriver struct {
	act   drainActivator
	edge  drainEdge
	marks drainMarks
	fence func() fenceState
	now   func() time.Time
	// quietTick is the quiesce and settle poll (a ticker, and its stop),
	// and logf their log: seams for tests.
	quietTick func() (<-chan time.Time, func())
	logf      func(format string, args ...any)
	// departed reports a peer that is a group member whose departure this
	// box has enrolled (Controller.PeerDeparted): terminated, proven, and
	// never coming back under that reference. Nil waits for every peer.
	departed func(ctx context.Context, ref string) bool

	mu sync.Mutex
	// txn is the drain transaction this agent is in, "" for none.
	txn string
	// run is the step running or last run, and report its report.
	run      *drainRun
	report   *drainReport
	deadline time.Time
	// withdrawn is set once the withdraw step succeeded for txn.
	withdrawn bool
	// cancelling is set while cancel joins and clears: no step starts.
	cancelling bool
	// waiting is what quiesce or settle waits on, while it waits and after
	// it gave up; nil once the box settled (#1062).
	waiting *drainWaiting
}

type drainRun struct {
	step string
	// peers is the step's acknowledgement population as the verb passed
	// it (§25.4 step 1).
	peers  []string
	cancel context.CancelFunc
	done   chan struct{}
}

var (
	errDrainOtherTxn = errors.New("another drain transaction is in progress")
	errDrainNoFence  = errors.New("the start fence for this transaction is not installed")
	errDrainStep     = errors.New("withdraw must succeed before move")
	errDrainUnknown  = errors.New("unknown drain step")
	errDrainNoPeers  = errors.New("the drain request names no acknowledgement peers; the operator's tool is older than this agent")
	errDrainCancel   = errors.New("the drain is being cancelled")
)

func newDrainDriver(act drainActivator, e drainEdge, marks drainMarks, fence func() fenceState) *drainDriver {
	return &drainDriver{act: act, edge: e, marks: marks, fence: fence, now: time.Now, logf: log.Printf,
		quietTick: func() (<-chan time.Time, func()) {
			t := time.NewTicker(drainQuietPoll)
			return t.C, t.Stop
		}}
}

// start runs step for txn, or joins the same step already running, and
// returns its completion and report. A finished move that succeeded is
// answered again as it was.
func (d *drainDriver) start(txn, step string, peers []string) (<-chan struct{}, error) {
	if !groupTransactionID.MatchString(txn) {
		return nil, errGroupMaintenance
	}
	if step != "withdraw" && step != "move" {
		return nil, errDrainUnknown
	}
	// The verb's list is the acknowledgement population, read once from
	// its listing of control/edges/ (held floor capability ruling,
	// 2026-11-10). Without it nothing runs: no move is made on this box's
	// own fold alone.
	if !validDrainPeers(peers) {
		return nil, errDrainNoPeers
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cancelling {
		return nil, errDrainCancel
	}
	if d.txn != "" && d.txn != txn {
		return nil, errDrainOtherTxn
	}
	if r := d.run; r != nil {
		select {
		case <-r.done:
		default:
			if r.step != step {
				return nil, fmt.Errorf("the %s step is running", r.step)
			}
			return r.done, nil
		}
	}
	if step == "move" && d.report != nil && d.report.Step == "move" && d.report.Result == "ok" {
		done := make(chan struct{})
		close(done)
		return done, nil
	}
	if step == "move" && !d.withdrawn {
		return nil, errDrainStep
	}
	if step == "move" {
		if f := d.fence(); !f.Present || f.Err != nil || f.Transaction != txn {
			return nil, errDrainNoFence
		}
	}
	now := d.now()
	if step == "withdraw" || d.deadline.IsZero() {
		d.deadline = now.Add(drainDeadline(len(d.act.DrainHosts())))
	}
	if step == "withdraw" {
		d.withdrawn = false
		// The transaction's release log (R2.11): every stop that finishes
		// from here to the report is checked, whichever path ran it.
		d.act.BeginDrainReleases()
	}
	d.txn = txn
	ctx, cancel := context.WithDeadline(context.Background(), d.deadline)
	r := &drainRun{step: step, peers: append([]string{}, peers...), cancel: cancel, done: make(chan struct{})}
	rep := &drainReport{V: 1, Transaction: txn, Incarnation: agentIncarnation, Step: step, Result: "running", StartedAt: now,
		Reasons: []string{}, Acked: []string{}, Moved: []drainMoved{}, Released: []drainLeft{}, Unclean: []string{}, Left: []drainLeft{}}
	d.run, d.report, d.waiting = r, rep, nil
	go func() {
		defer close(r.done)
		defer cancel()
		var reasons []string
		if step == "withdraw" {
			reasons = d.withdraw(ctx, txn, rep, r.peers)
		} else {
			reasons = d.move(ctx, txn, rep, r.peers)
		}
		if ctx.Err() == context.DeadlineExceeded {
			reasons = append(reasons, "the drain deadline passed")
		}
		end := d.now()
		d.mu.Lock()
		defer d.mu.Unlock()
		rep.FinishedAt = &end
		rep.Reasons = append(rep.Reasons, reasons...)
		rep.Result = "ok"
		if len(rep.Reasons) > 0 {
			rep.Result = "failed"
		}
		if step == "withdraw" {
			d.withdrawn = rep.Result == "ok"
			if d.withdrawn {
				// The agent's own start gate closes with the withdrawal,
				// as the fence the verb installs next does, and stays
				// closed until drain --cancel, whatever happens to the
				// fence (hadrain_call.go).
				d.marks.closeStarts()
			}
		}
	}()
	return r.done, nil
}

// snapshot is a copy of the report, or nil.
func (d *drainDriver) snapshot() *drainReport {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.report == nil {
		return nil
	}
	c := *d.report
	c.Reasons = append([]string(nil), c.Reasons...)
	c.Acked = append([]string(nil), c.Acked...)
	c.Departed = append([]string(nil), c.Departed...)
	c.Moved = append([]drainMoved(nil), c.Moved...)
	c.Released = append([]drainLeft(nil), c.Released...)
	c.Unclean = append([]string(nil), c.Unclean...)
	c.Left = append([]drainLeft(nil), c.Left...)
	c.Quiet.Held = append([]string(nil), c.Quiet.Held...)
	return &c
}

// cancel ends the drain of txn: a step running is cancelled and joined,
// holds and redirects are dropped, the connection drain is undone and the
// drain state cleared. The report goes. No drain is success; another
// transaction refuses.
func (d *drainDriver) cancel(ctx context.Context, txn string) error {
	if !groupTransactionID.MatchString(txn) {
		return errGroupMaintenance
	}
	d.mu.Lock()
	if d.cancelling {
		d.mu.Unlock()
		return errDrainCancel
	}
	if d.txn != "" && d.txn != txn {
		d.mu.Unlock()
		return errDrainOtherTxn
	}
	d.cancelling = true
	r := d.run
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.cancelling = false
		d.mu.Unlock()
	}()
	if r != nil {
		r.cancel()
		select {
		case <-r.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	d.act.EndDrainMoves()
	d.act.EndDrainReleases()
	d.edge.EndConnectionDrain()
	d.marks.clear()
	d.mu.Lock()
	d.txn, d.run, d.report, d.withdrawn, d.deadline, d.waiting = "", nil, nil, false, time.Time{}, nil
	d.mu.Unlock()
	return nil
}

// drainStatus is the drain socket's status answer and the verb's status
// field (H5's pre-action check).
type drainStatus struct {
	Incarnation string `json:"incarnation"`
	Transaction string `json:"transaction"`
	Step        string `json:"step"`
	Result      string `json:"result"`
	Reasons     int    `json:"reasons"`
	// Waiting is what the move's quiesce or settle step waits on, or gave
	// up waiting on (#1062); absent when it is not waiting.
	Waiting *drainWaiting `json:"waiting,omitempty"`
}

// drainWaiting is what quiesce or settle is waiting on (#1062): the
// counts, and the hosts behind each, at most drainNamesMax per count.
type drainWaiting struct {
	// Step is "quiesce" (before the moves) or "settle" (after them).
	Step  string    `json:"step"`
	Since time.Time `json:"since"`
	// GaveUp is set once the wait passed drainQuietBound and the move
	// failed.
	GaveUp bool                      `json:"gave_up"`
	Quiet  activator.DrainQuiet      `json:"quiet"`
	Hosts  activator.DrainQuietHosts `json:"hosts"`
	// Held is settle's entries still here, by host.
	Held      []string `json:"held"`
	HeldCount int      `json:"held_count"`
	// Truncated is set when a name was cut short or left out to keep the
	// block within drainWaitingMaxBytes; the counts are always whole.
	Truncated bool `json:"truncated"`
}

// drainNamesMax is how many hosts the log, the refusal and the status
// name per count; the counts themselves are whole. drainNameMaxBytes
// bounds each name (an owed key that is not a lock's is named whole), and
// drainWaitingMaxBytes the waiting block's JSON, well inside the status
// verb's 8192-byte answer.
const (
	drainNamesMax        = 3
	drainNameMaxBytes    = 128
	drainWaitingMaxBytes = 2048
	// draft for copy review (D1062-5)
	drainNameCut = "(cut)"
)

// firstNames is the first drainNamesMax names, each cut at
// drainNameMaxBytes (on a rune boundary, marked drainNameCut).
func firstNames(names []string, cut *bool) []string {
	if len(names) > drainNamesMax {
		names = names[:drainNamesMax]
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		if len(n) > drainNameMaxBytes {
			i := drainNameMaxBytes
			for i > 0 && !utf8.RuneStart(n[i]) {
				i--
			}
			n = n[:i] + drainNameCut
			*cut = true
		}
		out = append(out, n)
	}
	return out
}

// newDrainWaiting is the projection the log, the refusal and the status
// share: at most drainNamesMax names per count, each bounded, and names
// dropped from the last count first until the encoded block fits
// drainWaitingMaxBytes. The counts stay whole.
func newDrainWaiting(step string, since time.Time, q activator.DrainQuiet, names activator.DrainQuietHosts, held []string) *drainWaiting {
	w := &drainWaiting{Step: step, Since: since, Quiet: q, HeldCount: len(held)}
	w.Held = firstNames(held, &w.Truncated)
	w.Hosts = activator.DrainQuietHosts{Waking: firstNames(names.Waking, &w.Truncated), Stopping: firstNames(names.Stopping, &w.Truncated),
		Recovering: firstNames(names.Recovering, &w.Truncated), Owed: firstNames(names.Owed, &w.Truncated)}
	lists := []*[]string{&w.Held, &w.Hosts.Waking, &w.Hosts.Stopping, &w.Hosts.Recovering, &w.Hosts.Owed}
	for {
		b, err := json.Marshal(w)
		if err == nil && len(b) <= drainWaitingMaxBytes {
			return w
		}
		dropped := false
		for i := len(lists) - 1; i >= 0; i-- {
			if l := lists[i]; len(*l) > 0 {
				*l = (*l)[:len(*l)-1]
				dropped = true
				break
			}
		}
		w.Truncated = true
		if !dropped {
			return w
		}
	}
}

// describe is the waiting counts that are not zero, each with its hosts:
// "recovering 1 (shop.example.com); owed 2 (a.example.com, b.example.com)".
func (w *drainWaiting) describe() string {
	var parts []string
	add := func(name string, n int, hosts []string) {
		if n == 0 {
			return
		}
		named := strings.Join(hosts, ", ")
		if more := n - len(hosts); more > 0 && len(hosts) > 0 {
			// draft for copy review (D1062-3)
			named = fmt.Sprintf("%s and %d more", named, more)
		}
		if named == "" {
			parts = append(parts, fmt.Sprintf("%s %d", name, n))
			return
		}
		parts = append(parts, fmt.Sprintf("%s %d (%s)", name, n, named))
	}
	add("held", w.HeldCount, w.Held)
	add("waking", w.Quiet.Waking, w.Hosts.Waking)
	add("stopping", w.Quiet.Stopping, w.Hosts.Stopping)
	add("recovering", w.Quiet.Recovering, w.Hosts.Recovering)
	add("owed", w.Quiet.Owed, w.Hosts.Owed)
	return strings.Join(parts, "; ")
}

func (w *drainWaiting) copy() *drainWaiting {
	if w == nil {
		return nil
	}
	c := *w
	c.Held = append([]string{}, w.Held...)
	c.Hosts = activator.DrainQuietHosts{Waking: append([]string{}, w.Hosts.Waking...), Stopping: append([]string{}, w.Hosts.Stopping...),
		Recovering: append([]string{}, w.Hosts.Recovering...), Owed: append([]string{}, w.Hosts.Owed...)}
	return &c
}

func (d *drainDriver) status() drainStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := drainStatus{Incarnation: agentIncarnation, Transaction: d.txn, Result: "none", Waiting: d.waiting.copy()}
	if d.report != nil {
		s.Step, s.Result, s.Reasons = d.report.Step, d.report.Result, len(d.report.Reasons)
	}
	return s
}

func (d *drainDriver) note(f func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f()
}

// withdraw is step 1: the drain state published and acknowledged.
func (d *drainDriver) withdraw(ctx context.Context, txn string, rep *drainReport, listed []string) []string {
	if err := d.marks.begin(txn); err != nil {
		return []string{err.Error()}
	}
	return d.publishAndAck(ctx, txn, edge.DrainPhaseDraining, rep, listed)
}

// publishAndAck waits for the wanted drain state to be published, then
// asks every box on listed, the verb's population (§25.4 step 1), until
// each has given a signed answer that it has seen it: every 5 s, failing
// after 2 minutes, naming each box that did not. The edge's fold may only
// add boxes, never remove one: a box in the fold that the list lacks (one
// that published after the verb's listing) is asked too, re-read each
// round. The fold's completeness is never evidence (held floor capability
// ruling, 2026-11-10: one population, read once, by the party that
// decides).
func (d *drainDriver) publishAndAck(ctx context.Context, txn, phase string, rep *drainReport, listed []string) []string {
	pctx, cancel := context.WithTimeout(ctx, drainPublishTimeout)
	mark, err := d.marks.waitPublished(pctx)
	cancel()
	if err != nil {
		return []string{fmt.Sprintf("the %s state was not published: %v", phase, err)}
	}
	actx, acancel := context.WithTimeout(ctx, drainAckBound)
	defer acancel()
	tick := time.NewTicker(drainAckEvery)
	defer tick.Stop()
	peers := append([]string{}, listed...)
	known := make(map[string]bool, len(peers))
	for _, p := range peers {
		known[p] = true
	}
	// Only this goroutine reads or writes seen and why; the askers send
	// their answers back on a channel.
	seen := map[string]bool{}
	why := map[string]string{}
	// gone: peers proven departed (#1192). A dead member cannot answer,
	// and its edges record stays published until its departure finishes,
	// so waiting for it only fails the drain at the bound.
	gone := map[string]bool{}
	type answer struct {
		peer string
		ok   bool
		err  error
	}
	for {
		for _, p := range d.edge.DrainAckPeers() {
			if !known[p] {
				known[p] = true
				peers = append(peers, p)
			}
		}
		var pending []string
		for _, p := range peers {
			if !seen[p] && !gone[p] && d.departed != nil && d.departed(actx, p) {
				gone[p] = true
				d.logf("ha-drain: %s is a departed group member (termination proven); its acknowledgement is not awaited", p)
			}
			if !seen[p] && !gone[p] {
				pending = append(pending, p)
			}
		}
		if len(pending) == 0 {
			var acked, departed []string
			for _, p := range peers {
				if gone[p] && !seen[p] {
					departed = append(departed, p)
				} else {
					acked = append(acked, p)
				}
			}
			sort.Strings(acked)
			sort.Strings(departed)
			d.note(func() { rep.Acked, rep.Departed = acked, departed })
			return nil
		}
		answers := make(chan answer, len(pending))
		for _, p := range pending {
			go func(p string) {
				rctx, rcancel := context.WithTimeout(actx, drainAckEvery)
				defer rcancel()
				ok, err := d.edge.AskDrainSeen(rctx, p, txn, phase, mark.ID)
				answers <- answer{p, ok, err}
			}(p)
		}
		for range pending {
			a := <-answers
			switch {
			case a.err == nil && a.ok:
				seen[a.peer] = true
			case a.err != nil:
				why[a.peer] = a.err.Error()
			default:
				why[a.peer] = "not seen yet"
			}
		}
		if allSeen(pending, seen) {
			continue
		}
		var missing []string
		for _, p := range pending {
			if !seen[p] {
				missing = append(missing, p+" ("+why[p]+")")
			}
		}
		select {
		case <-actx.Done():
			return []string{fmt.Sprintf("the %s state was not acknowledged by %v", phase, missing)}
		case <-tick.C:
		}
	}
}

func allSeen(peers []string, seen map[string]bool) bool {
	for _, p := range peers {
		if !seen[p] {
			return false
		}
	}
	return true
}

// move is steps 2 to 5, then the transaction's release audit and the
// hold statistics, both read after the connection barrier has joined
// every request (so every held request's outcome is counted).
func (d *drainDriver) move(ctx context.Context, txn string, rep *drainReport, listed []string) []string {
	reasons := d.moveSteps(ctx, txn, rep, listed)
	reasons = append(reasons, d.auditReleases(rep)...)
	d.note(func() {
		st := d.act.DrainHoldStatsNow()
		rep.Holds = drainHolds{LongestMS: st.Longest.Milliseconds(), Todays: st.Todays, RefusedAtOnce: st.RefusedAtOnce}
	})
	return reasons
}

// auditReleases checks every release recorded since the withdraw (R2.11):
// any stop that finished without a marker, or with an unclean one, fails
// the drain, whatever path ran it (an idle sleep during quiescence or
// between the host list and its move, a retried pending stop, the drain's
// own stop). A host released outside the drain's own stops is listed as
// released, kind "idle".
func (d *drainDriver) auditReleases(rep *drainReport) []string {
	var reasons []string
	outcomes := d.act.DrainReleases()
	d.note(func() {
		known := map[string]bool{}
		for _, m := range rep.Moved {
			known[m.Host] = true
		}
		for _, r := range rep.Released {
			known[r.Host] = true
		}
		flagged := map[string]bool{}
		for _, h := range rep.Unclean {
			flagged[h] = true
		}
		for _, l := range rep.Left {
			flagged[l.Host] = true
		}
		for _, o := range outcomes {
			bad := !o.Marker || !o.Clean
			if bad && !flagged[o.Host] {
				flagged[o.Host] = true
				if o.Marker {
					rep.Unclean = append(rep.Unclean, o.Host)
					reasons = append(reasons, o.Host+": a release in this drain was unclean")
				} else {
					reasons = append(reasons, o.Host+": a release in this drain wrote no marker")
				}
			}
			if !known[o.Host] && !flagged[o.Host] {
				known[o.Host] = true
				rep.Released = append(rep.Released, drainLeft{Host: o.Host, Kind: "idle", Marker: o.Marker, Clean: o.Clean})
			}
		}
	})
	return reasons
}

// moveSteps is steps 2 to 5.
func (d *drainDriver) moveSteps(ctx context.Context, txn string, rep *drainReport, listed []string) []string {
	fence := func() bool {
		f := d.fence()
		return f.Present && f.Err == nil && f.Transaction == txn
	}
	if !fence() {
		return []string{errDrainNoFence.Error()}
	}
	d.note(func() { rep.Fence = txn })
	// Step 2: the fence has closed the start gate; settle what crossed it.
	if err := d.quiesce(ctx); err != nil {
		return []string{fmt.Sprintf("the box did not settle: %v", err)}
	}
	// Step 3: the moves and releases, busiest first, at most 4 at a time.
	d.act.ResetDrainHoldStats()
	var reasons []string
	var rmu sync.Mutex
	fail := func(s string) {
		rmu.Lock()
		reasons = append(reasons, s)
		rmu.Unlock()
	}
	sem := make(chan struct{}, drainMovesAtOnce)
	var wg sync.WaitGroup
	for _, h := range d.act.DrainHosts() {
		h := h
		sem <- struct{}{}
		var began error
		if h.Movable {
			// Begun here, in order, so the busiest host is held first.
			began = d.act.BeginMove(h.Route.Host)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			var s string
			if h.Movable {
				s = d.moveOne(ctx, txn, h, began, rep)
			} else {
				s = d.releaseOne(ctx, h, rep)
			}
			if s != "" {
				fail(s)
			}
		}()
	}
	wg.Wait()
	if len(reasons) > 0 {
		sort.Strings(reasons)
		return reasons
	}
	// No lease may name this box now: nothing held, nothing settling. An
	// idle stop that began meanwhile is waited for (the audit reads its
	// outcome); anything left at the deadline fails the drain.
	if err := d.settle(ctx); err != nil {
		return []string{fmt.Sprintf("the box did not settle after the moves: %v", err)}
	}
	// Step 4: drained, acknowledged; then the connections.
	if err := d.marks.setDrained(); err != nil {
		return []string{err.Error()}
	}
	if r := d.publishAndAck(ctx, txn, edge.DrainPhaseDrained, rep, listed); len(r) > 0 {
		return r
	}
	d.act.EndDrainMoves()
	closed, err := d.edge.DrainConnections(ctx, drainConnBound)
	d.note(func() { rep.Closed = closed })
	if err != nil {
		return []string{fmt.Sprintf("the connections did not drain: %v", err)}
	}
	// Step 5: certify (H5) from this incarnation.
	q := d.act.DrainQuietNow()
	held := d.act.DrainHeld()
	d.note(func() { rep.Quiet = drainQuietOut{DrainQuiet: q, Held: held} })
	switch {
	case !q.Zero() || len(held) > 0:
		return []string{fmt.Sprintf("the box is not quiet at the report: %+v %v", q, held)}
	case !fence():
		return []string{"the start fence for this transaction is gone"}
	}
	return nil
}

// releaseOne releases an always-on worker, or a host that is not HA, with
// its marker through the normal stop: never taken (build ruling, spec
// §25.4 step 3.4). A host already gone is left to the release audit.
func (d *drainDriver) releaseOne(ctx context.Context, h activator.DrainHost, rep *drainReport) string {
	host := h.Route.Host
	rel, err := d.act.DrainStop(ctx, host)
	if errors.Is(err, activator.ErrDrainStopGone) {
		return ""
	}
	kind := "other"
	if h.Worker {
		kind = "worker"
	}
	left := drainLeft{Host: host, Kind: kind, Marker: rel.Marker, Clean: rel.Clean}
	var reason string
	switch {
	case err != nil:
		left.Reason = err.Error()
		reason = fmt.Sprintf("%s: the release did not finish: %v", host, err)
	case !rel.Marker:
		reason = host + ": released without a marker"
	case !rel.Clean:
		reason = host + ": the release was unclean"
	}
	d.note(func() {
		rep.Released = append(rep.Released, left)
		if err == nil && rel.Marker && !rel.Clean {
			rep.Unclean = append(rep.Unclean, host)
		}
	})
	return reason
}

// quiesce waits, memory only, until nothing is settling: wakes restoring,
// acquires on their PUT, recoveries, pending stops and owed markers.
func (d *drainDriver) quiesce(ctx context.Context) error {
	return d.waitQuiet(ctx, "quiesce", false)
}

// settle waits, memory only, until no entry is held here and nothing is
// settling.
func (d *drainDriver) settle(ctx context.Context) error {
	return d.waitQuiet(ctx, "settle", true)
}

// errDrainQuietBound is a quiesce or settle that gave up at
// drainQuietBound (#1062).
var errDrainQuietBound = errors.New("gave up waiting")

// waitQuiet is quiesce (held false) and settle (held true). While the box
// is not quiet it logs, once a minute, what it waits on and for which
// hosts, and keeps that for the status op; at drainQuietBound it gives up,
// naming the counts that did not clear and their hosts, and the move
// fails as any failed move does (#1062).
func (d *drainDriver) waitQuiet(ctx context.Context, step string, held bool) error {
	tick, stop := d.quietTick()
	defer stop()
	start := d.now()
	logged := start
	for {
		var h []string
		if held {
			h = d.act.DrainHeld()
		}
		q, names := d.act.DrainQuietNamed()
		if len(h) == 0 && q.Zero() {
			d.note(func() { d.waiting = nil })
			return nil
		}
		w := newDrainWaiting(step, start, q, names, h)
		now := d.now()
		waited := now.Sub(start)
		if waited >= drainQuietBound {
			w.GaveUp = true
			d.note(func() { d.waiting = w })
			// draft for copy review (D1062-2)
			err := fmt.Errorf("%w after %s: %s", errDrainQuietBound, drainQuietBound, w.describe())
			// draft for copy review (D1062-4)
			d.logf("agent: drain %s: %v", step, err)
			return err
		}
		d.note(func() { d.waiting = w })
		if now.Sub(logged) >= drainQuietLogEvery {
			logged = now
			// draft for copy review (D1062-1)
			d.logf("agent: drain %s: waiting %s for the box to settle: %s", step, waited.Round(time.Second), w.describe())
		}
		select {
		case <-ctx.Done():
			if held {
				return fmt.Errorf("%w: held %v, %+v", ctx.Err(), h, q)
			}
			return fmt.Errorf("%w: %+v", ctx.Err(), q)
		case <-tick:
		}
	}
}

// moveOne is step 3 for one host. It answers a failure, or "".
func (d *drainDriver) moveOne(ctx context.Context, txn string, h activator.DrainHost, began error, rep *drainReport) string {
	host := h.Route.Host
	leave := func(kind, reason string, rel activator.DrainRelease) string {
		d.act.SetMoveLeft(host, reason)
		d.note(func() {
			rep.Left = append(rep.Left, drainLeft{Host: host, Kind: kind, Marker: rel.Marker, Clean: rel.Clean, Reason: reason})
		})
		return host + ": " + reason
	}
	if err := began; err != nil {
		if errors.Is(err, activator.ErrMoveNotHeld) {
			// It stopped on its own meanwhile (an idle sleep): the check
			// after the moves waits for that stop, and the release audit
			// fails the drain if its marker is missing or unclean.
			return ""
		}
		return leave("begin", err.Error(), activator.DrainRelease{})
	}
	// A generations host that no peer can take is left awake, before
	// anything is cut or stopped (#1767): stopping it first would leave it
	// down on a fenced box until cancel-drain.
	if h.Generations {
		if cands, _ := d.takeCandidates(h); len(cands) == 0 {
			return leave("take", "no successor takes the host (a storage-generations lock)", activator.DrainRelease{})
		}
	}
	// 3.1: the host's long-lived responses here are cut now, at the
	// move's start, not at the take: SSE streams and upgraded connections
	// (their request contexts cancelled), and edge-held streams. None ends
	// on its own, so each would hold the wait below to its bound. Their
	// clients reconnect and are held like any other request until the take
	// (§25.8), as at today's connection drain.
	d.act.EndMoveStreams(host)
	d.edge.CloseHeldHost(host)
	// 3.2: tickets and the in-flight drain share today's 10 s bound for
	// every other request. At the bound the stop ends what is left, as a
	// shutdown stop does.
	ictx, icancel := context.WithTimeout(ctx, drainInflightBound)
	_ = d.act.WaitMoveTickets(ictx, host)
	_ = d.act.WaitDrainInflight(ictx, host)
	icancel()
	if err := d.act.SetMoveReleasing(host); err != nil {
		return leave("release", err.Error(), activator.DrainRelease{})
	}
	// 3.3: the stop and its marker, through finishStop.
	rel, err := d.act.DrainStop(ctx, host)
	switch {
	case err != nil:
		return leave("release", fmt.Sprintf("the release did not finish: %v", err), rel)
	case !rel.Marker:
		return leave("release", "released without a marker", rel)
	case !rel.Clean:
		d.note(func() { rep.Unclean = append(rep.Unclean, host) })
		return leave("unclean", "the release was unclean", rel)
	}
	// 3.4: the take.
	holder, gen, how, err := d.take(ctx, txn, h)
	if err != nil {
		return leave("take", err.Error(), rel)
	}
	// 3.5: release the holds to the confirmed holder.
	if err := d.act.SetMoveTaken(host, holder, gen); err != nil {
		return leave("take", err.Error(), rel)
	}
	// Its edge-held streams were closed at the move's start (3.1). Any
	// opened here since then reconnect to the holder now, at an event
	// boundary, not at the end of the drain (R3.5). Idempotent.
	d.edge.CloseHeldHost(host)
	d.note(func() {
		rep.Moved = append(rep.Moved, drainMoved{Host: host, Holder: holder, Gen: gen, Confirmed: how})
	})
	return ""
}

// take chooses successors with ChooseRoomiest among the serving peers
// that answer takes (takeCandidates), and asks them in turn while they refuse before any
// acquire. A take that times out, here (the transport's bound) or at the
// receiver (its wake wait, edge.ErrTakeWakeTimeout), is checked with one
// lock re-read: a non-draining owner in view is the confirmed holder. Any
// other failure, a wake that failed included, fails the move.
func (d *drainDriver) take(ctx context.Context, txn string, h activator.DrainHost) (string, int64, string, error) {
	rt := h.Route
	cands, s := d.takeCandidates(h)
	for len(cands) > 0 {
		pool := boxchoice.Placeable(cands, nil, d.now())
		if len(pool) == 0 {
			pool = cands // wakes are never refused for headroom (A20)
		}
		c, ok := boxchoice.ChooseRoomiest(rt.Host, pool, s.Running, rt.App)
		if !ok {
			break
		}
		tctx, cancel := context.WithTimeout(ctx, drainTakeBound)
		holder, gen, err := d.edge.Take(tctx, c.BoxID, rt.Host, h.Lifetime, h.Gen, txn)
		timedOut := tctx.Err() == context.DeadlineExceeded
		cancel()
		if err == nil {
			return holder, gen, "take", nil
		}
		var refused *edge.TakeRefusedError
		if errors.As(err, &refused) {
			cands = slicesDeleteCandidate(cands, c.BoxID)
			continue
		}
		if timedOut || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, edge.ErrTakeWakeTimeout) {
			if ref, g, ok := d.act.DrainTakeOwner(ctx, rt); ok && ref != s.Self && s.Peers[ref] && !d.edge.PeerDraining(ref) {
				return ref, g, "lock", nil
			}
		}
		return "", 0, "", fmt.Errorf("the take by %s failed: %v", c.BoxID, err)
	}
	return "", 0, "", errors.New("no successor takes the host")
}

// takeCandidates is the peers take may ask for h: serving, not this box,
// answering takes and not draining, and for a generations lock not one
// that publishes refuses-generations-lock-1 (#1767: it would refuse the
// lock at its acquire). A peer on an older release, which publishes
// neither way, is asked as before.
func (d *drainDriver) takeCandidates(h activator.DrainHost) ([]boxchoice.Candidate, boxchoice.WakeSnapshot) {
	s := d.edge.DrainSnapshot(h.Route)
	var cands []boxchoice.Candidate
	for _, c := range s.Serving {
		if h.Generations && c.RefusesGenerationsLock {
			continue
		}
		if c.BoxID != s.Self && d.edge.PeerTakes(c.BoxID) && !d.edge.PeerDraining(c.BoxID) {
			cands = append(cands, c)
		}
	}
	return cands, s
}

func slicesDeleteCandidate(cands []boxchoice.Candidate, box string) []boxchoice.Candidate {
	out := cands[:0:0]
	for _, c := range cands {
		if c.BoxID != box {
			out = append(out, c)
		}
	}
	return out
}
