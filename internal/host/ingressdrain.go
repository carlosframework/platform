package host

// The fixed box's ingress drain driver (W6 spec §4.1, §4.2): before a
// planned stop of the edge, fail the load balancer health check while
// serving on, wait until the target groups report the box withdrawn, then
// close the public listeners gracefully, and answer a report. It runs on
// the agent, not on the request: the drain unit's ExecStop and the root
// verbs reach it through the drain socket (hadrain_socket.go), a caller
// that goes away leaves it running, and a second caller joins it. One
// drain per agent process.
//
// Group members never run it: their planned paths go through §25's Standby
// transaction (hadrain.go), and they answer group_member.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/ingresshealth"
	"github.com/carlosframework/platform/internal/ingresshealth/awstg"
)

// The drain's timings (spec §4.2), every deadline counted from the
// request on the drain's own clock, so slow reads, a slow Shutdown or a
// slow join cannot push the report past the route's bound:
//
//   - step 2 ends by the cap plus the settle (100 s). No settle starts at
//     or after the cap, a read is bounded by what is left of the 100 s, and
//     a read still out at 100 s is abandoned;
//   - step 3 ends by ingressCloseBy (140 s): the 30 s connection wait, then
//     the edge's join of what it cut (10 s), within one context;
//   - the report is final then, before the route answers at 150 s.
//
// The drain unit's TimeoutStopSec=170 outlasts the helper's 155 s.
var (
	ingressPollEvery = 2 * time.Second
	ingressSettle    = 10 * time.Second
	ingressCap       = 90 * time.Second
	ingressConnWait  = 30 * time.Second
	ingressExitAfter = 3 * time.Minute
	// ingressReadBound bounds one read of the target groups, so a hung
	// call cannot hold the drain past its cap by more than this.
	ingressReadBound = 5 * time.Second
	// ingressCloseBy is when step 3 must have ended, from the request.
	ingressCloseBy = 140 * time.Second
	// ingressCallBound is how long POST /v1/ingress/drain waits for the
	// report before answering the drain as it stands.
	ingressCallBound = 150 * time.Second
)

// ingressPorts are the ports the box is registered on in its target
// groups: the edge's :80 and :443.
var ingressPorts = []int32{80, 443}

// The key that names the box's target groups (spec §4.1).
const ingressTargetGroupsKey = "CARLOS_INGRESS_TARGET_GROUPS"

// Arming answers.
const (
	ingressArmed       = "armed"
	ingressNotArmed    = "not_armed"
	ingressGroupMember = "group_member"
)

// Verdicts.
const (
	ingressWithdrawn  = "withdrawn"
	ingressUnverified = "unverified"
)

// ingressEdge is the edge's half of the drain (internal/edge
// ingressdrain.go): step 1's Connection: close switch and step 3's
// graceful close.
type ingressEdge interface {
	BeginIngressDrain() error
	CloseIngress(ctx context.Context, wait time.Duration) (edge.IngressClose, error)
}

// ingressHealth is the load balancer health answer's drain condition
// (lbhealth.State).
type ingressHealth interface {
	SetIngressDrain(on bool)
}

// ingressReaderFunc builds the target-health reader for groups in region.
type ingressReaderFunc func(ctx context.Context, region string, groups []string) (ingresshealth.Reader, error)

// newIngressReader is the AWS adapter, from the box's own credentials.
var newIngressReader ingressReaderFunc = func(ctx context.Context, region string, groups []string) (ingresshealth.Reader, error) {
	return awstg.Load(ctx, region, groups)
}

// ingressClock is the drain's time, a seam so tests run the whole state
// machine on a fake clock.
type ingressClock struct {
	now   func() time.Time
	sleep func(time.Duration)
	// after runs f after d, and returns a stop that cancels it.
	after func(d time.Duration, f func()) (stop func() bool)
}

var realIngressClock = ingressClock{
	now:   time.Now,
	sleep: time.Sleep,
	after: func(d time.Duration, f func()) func() bool { return time.AfterFunc(d, f).Stop },
}

// ingressArming is whether this box has a drain (spec §4.1), and with
// what.
type ingressArming struct {
	Answer string
	Reason string
	Groups []string
	Region string
	Self   ingresshealth.Self
}

// ingressDrainArming decides §4.1 for this box: armed only on a fixed box
// (tenant admission the fixed kind, not a group member) whose load
// balancer health answer is armed (CARLOS_REGION_HA on) and whose
// CARLOS_INGRESS_TARGET_GROUPS names target groups in its own account and
// region. A box with no tenant admission is not_armed: it never answers
// the health check 200, so it cannot be a target taking flows.
func ingressDrainArming(getenv func(string) string, admission *fixedAdmission, self hafresh.Self) ingressArming {
	no := func(reason string) ingressArming { return ingressArming{Answer: ingressNotArmed, Reason: reason} }
	switch {
	case admission != nil && admission.group:
		return ingressArming{Answer: ingressGroupMember, Reason: "a group member leaves the load balancer through the region HA drain"}
	case !regionHAEnabled(getenv):
		return no("region HA is off (CARLOS_REGION_HA)")
	case admission == nil:
		return no("the box has no tenant admission (CARLOS_GROUP_ADMISSION)")
	}
	value := getenv(ingressTargetGroupsKey)
	if strings.TrimSpace(value) == "" {
		return no("no target groups are named (" + ingressTargetGroupsKey + ")")
	}
	if self.IID == "" {
		return no("the box's instance id is not known")
	}
	groups, err := ingresshealth.ParseTargetGroups(value, self.Account, self.Region)
	if err != nil {
		return no(err.Error())
	}
	return ingressArming{Answer: ingressArmed, Groups: groups, Region: self.Region,
		Self: ingresshealth.Self{InstanceID: self.IID, Ports: slices.Clone(ingressPorts)}}
}

// ingressDrainServed is whether a box that is not a group member serves
// the drain socket: a fixed box with region HA on whose host.env names
// target groups. The names are checked when a drain is asked for, against
// the box's identity then, and a box whose names do not check answers
// not_armed with the reason.
func ingressDrainServed(getenv func(string) string, admission *fixedAdmission) bool {
	return admission != nil && !admission.group && regionHAEnabled(getenv) && strings.TrimSpace(getenv(ingressTargetGroupsKey)) != ""
}

// ingressReport is the drain's answer (spec §4.2 step 4).
type ingressReport struct {
	V           int    `json:"v"`
	Incarnation string `json:"incarnation"`
	// Result is running or done for a drain; not_armed, group_member or
	// refused when none ran, with Reason saying why.
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
	// Verdict is withdrawn or unverified once step 2 has ended; Reasons
	// says why it is unverified.
	Verdict      string   `json:"verdict,omitempty"`
	Reasons      []string `json:"reasons,omitempty"`
	TargetGroups []string `json:"target_groups,omitempty"`
	// When the drain started and each step ended. ListenersClosedAt stays
	// unset on a hub, which keeps its listeners open (hub HA spec §3.2).
	StartedAt         *time.Time `json:"started_at,omitempty"`
	HealthFailedAt    *time.Time `json:"health_failed_at,omitempty"`
	WaitEndedAt       *time.Time `json:"wait_ended_at,omitempty"`
	ListenersClosedAt *time.Time `json:"listeners_closed_at,omitempty"`
	FinishedAt        *time.Time `json:"finished_at,omitempty"`
	// Reads counts the target-health reads; Polls keeps the first and
	// every one that differs from the one before (the states over time).
	Reads int           `json:"reads"`
	Polls []ingressPoll `json:"polls,omitempty"`
	// Step 3: edge-held streams closed, requests finished during the
	// connection wait, requests cut at its bound, and any error.
	HeldClosed int    `json:"held_closed"`
	Finished   int    `json:"finished"`
	Closed     int    `json:"closed"`
	CloseError string `json:"close_error,omitempty"`
}

type ingressPoll struct {
	At     time.Time          `json:"at"`
	Error  string             `json:"error,omitempty"`
	Groups []ingressPollGroup `json:"groups,omitempty"`
}

type ingressPollGroup struct {
	TargetGroup  string              `json:"target_group"`
	Self         []ingressPollTarget `json:"self"`
	OtherHealthy int                 `json:"other_healthy"`
}

type ingressPollTarget struct {
	Port   int32               `json:"port"`
	State  ingresshealth.State `json:"state"`
	Reason string              `json:"reason,omitempty"`
}

func (p ingressPoll) same(q ingressPoll) bool {
	if p.Error != q.Error || len(p.Groups) != len(q.Groups) {
		return false
	}
	for i := range p.Groups {
		a, b := p.Groups[i], q.Groups[i]
		if a.TargetGroup != b.TargetGroup || a.OtherHealthy != b.OtherHealthy || !slices.Equal(a.Self, b.Self) {
			return false
		}
	}
	return true
}

func (r *ingressReport) clone() *ingressReport {
	if r == nil {
		return nil
	}
	c := *r
	c.Reasons = slices.Clone(r.Reasons)
	c.TargetGroups = slices.Clone(r.TargetGroups)
	c.Polls = slices.Clone(r.Polls)
	return &c
}

// ingressStatus answers GET /v1/ingress/status.
type ingressStatus struct {
	Incarnation  string         `json:"incarnation"`
	Armed        string         `json:"armed"`
	Reason       string         `json:"reason,omitempty"`
	TargetGroups []string       `json:"target_groups,omitempty"`
	Report       *ingressReport `json:"report"`
}

// ingressDrain is the driver.
type ingressDrain struct {
	arm    func() ingressArming
	health ingressHealth
	reader ingressReaderFunc
	clock  ingressClock
	// terminate sends SIGTERM to the agent's own process (terminateSelf);
	// exit ends it at once (os.Exit), the backstop.
	terminate func() error
	exit      func(code int)
	// closeStarts closes the box's tenant starts at step 1, for good
	// (fixedAdmission.closeStartsForIngressDrain). Nil closes nothing.
	closeStarts func()

	mu   sync.Mutex
	edge ingressEdge
	// armed, report and done are set once, by the drain that runs.
	armed  ingressArming
	report *ingressReport
	done   chan struct{}
	// stopExit cancels the 3-minute exit; stopping is set once the
	// agent's own shutdown has begun, after which the exit never runs.
	stopExit func() bool
	stopping bool
}

func newIngressDrain(arm func() ingressArming, health ingressHealth) *ingressDrain {
	return &ingressDrain{arm: arm, health: health, reader: newIngressReader, clock: realIngressClock, terminate: terminateSelf, exit: os.Exit}
}

// terminateSelf sends SIGTERM to this process, so the agent's own
// shutdown runs as at a systemd stop.
func terminateSelf() error {
	p, err := os.FindProcess(os.Getpid())
	if err != nil {
		return err
	}
	return p.Signal(syscall.SIGTERM)
}

// setEdge hands the driver the running edge. A drain asked for before is
// not_armed.
func (d *ingressDrain) setEdge(e ingressEdge) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.edge = e
}

// shutdownStarted is the agent's SIGTERM: the stop the drain was for has
// come, so the 3-minute exit must not cut the shutdown short.
func (d *ingressDrain) shutdownStarted() {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stopping = true
	if d.stopExit != nil {
		d.stopExit()
	}
}

// start starts the drain, or joins the one already started (running or
// done), and returns its completion. When no drain runs it returns nil
// and the answer saying why.
func (d *ingressDrain) start() (<-chan struct{}, *ingressReport) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.done != nil {
		return d.done, nil
	}
	arm := d.arm()
	if arm.Answer == ingressArmed && d.edge == nil {
		arm = ingressArming{Answer: ingressNotArmed, Reason: "the edge is not running"}
	}
	if arm.Answer != ingressArmed {
		return nil, &ingressReport{V: 1, Incarnation: agentIncarnation, Result: arm.Answer, Reason: arm.Reason}
	}
	now := d.clock.now()
	d.armed = arm
	d.report = &ingressReport{V: 1, Incarnation: agentIncarnation, Result: "running", StartedAt: &now, TargetGroups: slices.Clone(arm.Groups)}
	d.done = make(chan struct{})
	go d.run(d.edge, arm, d.report, now, d.done)
	return d.done, nil
}

// snapshot is a copy of the drain's report, nil before one started.
func (d *ingressDrain) snapshot() *ingressReport {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.report.clone()
}

func (d *ingressDrain) status() ingressStatus {
	d.mu.Lock()
	arm, rep := d.armed, d.report.clone()
	d.mu.Unlock()
	if rep == nil {
		arm = d.arm()
	}
	return ingressStatus{Incarnation: agentIncarnation, Armed: arm.Answer, Reason: arm.Reason, TargetGroups: arm.Groups, Report: rep}
}

// note changes the report under the lock, so status reads a whole one.
func (d *ingressDrain) note(f func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f()
}

// at is the time now, in a variable of its own: each step's time in the
// report points at its own value, never rewritten.
func (d *ingressDrain) at() *time.Time {
	t := d.clock.now()
	return &t
}

func (d *ingressDrain) run(e ingressEdge, arm ingressArming, rep *ingressReport, started time.Time, done chan struct{}) {
	defer close(done)
	// Step 1: Connection: close on every response, no tenant unit starts
	// from here on (spec §3), then the health check fails. No request is
	// refused for being one; one that needs a wake gets 503 Retry-After.
	// The edge refuses while a region HA connection drain is on, and then
	// nothing changes.
	if err := e.BeginIngressDrain(); err != nil {
		t := d.at()
		d.note(func() { rep.Result, rep.Reason, rep.FinishedAt = "refused", err.Error(), t })
		log.Printf("agent: ingress drain refused: %v", err)
		return
	}
	if d.closeStarts != nil {
		d.closeStarts()
	}
	d.health.SetIngressDrain(true)
	failed := d.at()
	d.note(func() { rep.HealthFailedAt = failed })
	log.Printf("agent: ingress drain: health check failing; waiting for %d target group(s) to withdraw the box", len(arm.Groups))

	// Step 2.
	verdict, reasons := d.wait(arm, rep, started)
	waited := d.at()
	d.note(func() { rep.Verdict, rep.Reasons, rep.WaitEndedAt = verdict, slices.Clone(reasons), waited })

	// Step 3. From here the box serves nothing on its public ports (a
	// hub keeps them open and serves hops, hub HA spec §3.2), and the
	// agent ends itself if the stop does not come. Its deadline is
	// absolute, from the request: the connection wait and the edge's join
	// both end inside it.
	ctx, cancel := context.WithTimeout(context.Background(), started.Add(ingressCloseBy).Sub(d.clock.now()))
	out, err := e.CloseIngress(ctx, ingressConnWait)
	cancel()
	closed := d.at()
	d.note(func() {
		if !out.KeptListening {
			rep.ListenersClosedAt = closed
		}
		rep.HeldClosed, rep.Finished, rep.Closed = out.HeldClosed, out.Finished, out.Closed
		if err != nil {
			rep.CloseError = err.Error()
		}
		if errors.Is(err, edge.ErrNoPublicListeners) {
			// Nothing was closed (dev mode's plain HTTP): the box still
			// serves on its port, so the drain cannot say it withdrew.
			reasons = append(reasons, err.Error())
			verdict, rep.Verdict, rep.Reasons = ingressUnverified, ingressUnverified, slices.Clone(reasons)
		}
	})
	d.mu.Lock()
	if !d.stopping {
		d.stopExit = d.clock.after(ingressExitAfter, d.exitWithoutStop)
	}
	d.mu.Unlock()

	// Step 4.
	finished := d.at()
	d.note(func() { rep.Result, rep.FinishedAt = "done", finished })
	why := ""
	if len(reasons) > 0 {
		why = ": " + strings.Join(reasons, "; ")
	}
	listeners := "listeners closed"
	if out.KeptListening {
		listeners = "listeners kept open (hub)"
	}
	log.Printf("agent: ingress drain done: %s%s; %s, %d request(s) finished, %d cut, %d held stream(s) closed", verdict, why, listeners, out.Finished, out.Closed, out.HeldClosed)
	if err != nil {
		log.Printf("agent: ingress drain: closing the listeners: %v", err)
	}
}

// exitWithoutStop is the 3-minute exit (spec §4.2): the drain closed the
// listeners and no stop followed, so the agent ends itself and systemd
// restarts it through admission and two passing health checks. It sends
// its own process SIGTERM, so the normal shutdown runs: on a fixed HA box
// that writes the clean marker and releases the lease, which os.Exit
// would skip. os.Exit(1) stays as the backstop, at once if the signal
// cannot be sent, and agentShutdownBudget later if the process is still
// alive; the shutdown the signal starts does not cancel it.
//
// The decision holds the lock shutdownStarted takes: once the shutdown has
// begun the exit never runs, and once the exit has been decided the
// shutdown waits until the signal is sent.
func (d *ingressDrain) exitWithoutStop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopping {
		return
	}
	log.Printf("agent: ingress drain ended without a stop; exiting")
	if err := d.terminate(); err != nil {
		log.Printf("agent: ingress drain: SIGTERM to the agent itself: %v; exiting at once", err)
		d.exit(1)
		return
	}
	d.clock.after(agentShutdownBudget, func() {
		log.Printf("agent: ingress drain: the agent is still running %s after its own SIGTERM; exiting", agentShutdownBudget)
		d.exit(1)
	})
}

// wait is step 2: poll the target groups until every one reports the box
// withdrawn with another target healthy, and that holds through the
// settle; or until the cap. It never refuses: the stop is coming either
// way, so it answers a verdict and the drain goes on.
//
// The cap counts from the request (started), so building the reader and
// the retention read spend it too. A settle starts only on an answer read
// before the cap; one begun before it may end up to the settle after it,
// and no later: step 2 ends by the cap plus the settle (waitEnd). Each
// read is bounded by what is left of that, and a read whose answer comes
// at or after it is abandoned, as one cut by its bound would be.
func (d *ingressDrain) wait(arm ingressArming, rep *ingressReport, started time.Time) (string, []string) {
	capAt := started.Add(ingressCap)
	waitEnd := capAt.Add(ingressSettle)
	late := fmt.Errorf("no answer within %s of the request", ingressCap+ingressSettle)
	var reasons []string

	rd, buildErr := boundedCall(ingressReadBound, func(ctx context.Context) (ingresshealth.Reader, error) {
		return d.reader(ctx, arm.Region, arm.Groups)
	})
	read := func() (ingresshealth.Verdict, error) {
		if buildErr != nil {
			return ingresshealth.Verdict{}, fmt.Errorf("target health reader: %w", buildErr)
		}
		bound := min(ingressReadBound, waitEnd.Sub(d.clock.now()))
		if bound <= 0 {
			return ingresshealth.Verdict{}, late
		}
		return boundedCall(bound, func(ctx context.Context) (ingresshealth.Verdict, error) {
			return rd.Withdrawn(ctx, arm.Self)
		})
	}

	// Retention, once, before the first poll (spec §8): with connections
	// reset at the unhealthy mark the drain cannot claim withdrawn. It
	// still waits for the withdrawal, which keeps new flows away.
	if buildErr != nil {
		reasons = append(reasons, fmt.Sprintf("target group retention: target health reader: %v", buildErr))
	} else {
		rets, err := boundedCall(ingressReadBound, rd.Retention)
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("target group retention: %v", err))
		}
		for _, r := range rets {
			if p := r.Problem(); p != "" {
				reasons = append(reasons, fmt.Sprintf("target group retention: target group %s: %s", r.TargetGroup, p))
			}
		}
	}

	checkedStart := false
	var settleFrom time.Time
	for {
		v, err := read()
		now := d.clock.now()
		if !now.Before(waitEnd) {
			// Out at the wait's end: whatever it says comes too late.
			v, err = ingresshealth.Verdict{}, late
		}
		d.record(rep, now, v, err)
		if err == nil && !checkedStart {
			// The first answer: a box already not healthy has been so for
			// an unknown time, and its retention may be running out.
			checkedStart = true
			for _, g := range v.Groups {
				if !g.Healthy() {
					reasons = append(reasons, fmt.Sprintf("not healthy at start: target group %s reports %s", g.TargetGroup, g.State()))
				}
			}
		}
		if err == nil && v.Withdrawn() && v.OthersHealthy() {
			if settleFrom.IsZero() {
				if !now.Before(capAt) {
					// Withdrawn, but first seen at or after the cap: no
					// settle starts now.
					return ingressUnverified, append(reasons, "the target groups withdrew the box only after the cap")
				}
				settleFrom = now
			}
			if now.Sub(settleFrom) >= ingressSettle {
				if len(reasons) > 0 {
					return ingressUnverified, reasons
				}
				return ingressWithdrawn, nil
			}
		} else {
			// Not withdrawn, or it did not hold: the settle starts again
			// from the next withdrawn answer, if one comes before the cap.
			if !settleFrom.IsZero() && !now.Before(waitEnd) {
				return ingressUnverified, append(reasons, fmt.Sprintf("the settle did not end within %s of the request", ingressCap+ingressSettle))
			}
			settleFrom = time.Time{}
			if !now.Before(capAt) {
				return ingressUnverified, append(reasons, capReasons(v, err)...)
			}
		}
		// Never past the wait's end: a read there answers late at once.
		d.clock.sleep(max(0, min(ingressPollEvery, waitEnd.Sub(d.clock.now()))))
	}
}

// boundedCall runs f with a context that ends after bound, and answers
// within bound whether or not f heeds it: a hung call cannot hold the
// drain. A call left running finishes on its own; its answer is dropped.
func boundedCall[T any](bound time.Duration, f func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := f(ctx)
		ch <- result{v, err}
	}()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-ctx.Done():
		var zero T
		return zero, fmt.Errorf("no answer within %s", bound)
	}
}

// capReasons names what held the drain at the cap: the read error, each
// target group that has not withdrawn the box with its state, and each
// with no other healthy target (the load balancer fails open, spec §8).
func capReasons(v ingresshealth.Verdict, err error) []string {
	if err != nil {
		return []string{fmt.Sprintf("read failed: %v", err)}
	}
	var out []string
	for _, g := range v.Groups {
		if !g.Withdrawn() {
			out = append(out, fmt.Sprintf("target group %s reports %s", g.TargetGroup, g.State()))
		}
	}
	for _, g := range v.Groups {
		if g.OtherHealthy < 1 {
			out = append(out, fmt.Sprintf("no other healthy target: target group %s", g.TargetGroup))
		}
	}
	if len(out) == 0 {
		// Unreachable with the reader's contract (an empty verdict comes
		// only with an error), kept so a verdict is never silent.
		out = append(out, "no target group answered")
	}
	return out
}

// record counts a read and keeps it if it differs from the last kept.
func (d *ingressDrain) record(rep *ingressReport, at time.Time, v ingresshealth.Verdict, err error) {
	p := ingressPoll{At: at}
	if err != nil {
		p.Error = err.Error()
	}
	for _, g := range v.Groups {
		pg := ingressPollGroup{TargetGroup: g.TargetGroup, OtherHealthy: g.OtherHealthy, Self: []ingressPollTarget{}}
		for _, e := range g.Self {
			pg.Self = append(pg.Self, ingressPollTarget{Port: e.Port, State: e.State, Reason: e.Reason})
		}
		p.Groups = append(p.Groups, pg)
	}
	d.note(func() {
		rep.Reads++
		if n := len(rep.Polls); n == 0 || !rep.Polls[n-1].same(p) {
			rep.Polls = append(rep.Polls, p)
		}
	})
}

// handler serves the drain's routes on the drain socket:
//
//	POST /v1/ingress/drain   start or join; answers the report when the
//	                         drain ends, or as it stands after 150 s
//	GET  /v1/ingress/status  arming and the report so far
//
// Both answer 200 with JSON. A box with no drain answers the drain with
// result not_armed or group_member and the reason.
func (d *ingressDrain) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/ingress/status":
			_ = json.NewEncoder(w).Encode(d.status())
		case r.Method == http.MethodPost && r.URL.Path == "/v1/ingress/drain":
			done, answer := d.start()
			if done == nil {
				_ = json.NewEncoder(w).Encode(answer)
				return
			}
			t := time.NewTimer(ingressCallBound)
			defer t.Stop()
			select {
			case <-done:
			case <-t.C:
			case <-r.Context().Done():
				// The caller went away; the drain goes on here.
				return
			}
			_ = json.NewEncoder(w).Encode(d.snapshot())
		default:
			http.NotFound(w, r)
		}
	})
}
