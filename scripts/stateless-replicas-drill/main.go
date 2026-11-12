// Command stateless-replicas-drill runs the two-box dev drill for
// stateless replicas (#511 Plan 4, rulings D12 and R17). It is isolated
// tooling: nothing in the platform imports it.
//
// It holds no provider credential. It reads state only through the
// operator's logged-in carlos CLI and the fixture app's public responses,
// and it stops for the operator at every point that changes anything: the
// hard-stop and return of a box, the deploys and the scale-down. Each
// action is confirmed on stdin; a closed stdin stops the drill as failed.
// A run is one booked window on a pre-approved drill fleet (D12); it never
// stops an HA group member or a fixed HA box.
//
// The fixture app (a small app with external state, a worker that records
// heartbeats, a repeat-safe release counter and a websocket endpoint)
// answers:
//
//	GET /drill?id=<id>            200, headers X-Drill-Box and X-Drill-Build,
//	                              a body ending "\nend\n"
//	GET /drill/stream?id=<id>     the same, streamed over about two seconds
//	GET /drill/state              JSON {"release_count": n,
//	                              "heartbeats": {"<box>": "<RFC 3339>"}}
//	GET /cable                    a websocket upgrade whose 101 answer
//	                              carries X-Drill-Box
//
// X-Drill-Box is the label of the fleet box the copy runs on, as given to
// the fixture's environment. The release counter counts every run of the
// release command, a failing one included: the failing build's release
// command adds its run to the counter and then exits non-zero. The app
// holds only the drill host.
//
// The hub keeps no record of each request (#511 B3); it files per-minute
// counts by status class (evidence.go). The drill reads those through the
// CLI (carlos logs) and, when it asks, the operator exports one file into
// the output directory, one JSON object per line:
//
//	generations.jsonl   {"box": ..., "build": ..., "event": "serving" or
//	                    "retired", "at": ...}    each box's generation
//	                                             transitions, from its own
//	                                             journal
//
// The client's table is corroborated by both (judgeEvidence): the hub's
// minute counts against every response the client saw, and each read's
// box and build against that box's generations.
//
// The drill measures the trimmed list (R17): the even spread; a hard-stop
// with zero failed reads, the live "1 of 2", worker heartbeats and
// websocket reconnect; the box's return and the spread evening again; one
// good deploy under load (the release runs once, the copies switch in
// order) and one failing release (its command runs exactly once, the
// deploy reaches failed, and no copy moves); and scale-down to one copy. The view and
// reconnect times are recorded as observations. A check that cannot be
// made, a missing sample, an error or a timeout fails the drill; it never
// passes.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// drillConfig names the drill's window: the console the operator's CLI is
// logged in to, the fixture's account, app and instance host, the drill
// fleet and its two boxes, where the evidence goes, and the load.
type drillConfig struct {
	Console, Account, App, Host, Fleet, BoxA, BoxB, OutputDir string
	Duration                                                  time.Duration
	Rate                                                      int
}

// drillReport is the drill's result. Tip is the platform build the drill
// boxes run, as the console reports it. Samples, PreHeaderFailures and
// StreamCuts sum every measured window; ReleaseRuns is how many times the
// good deploy's release command ran, FailingReleaseRuns the failing
// one's, and FailingReached whether the live view then showed that
// deploy failed; ByBox is the even-spread window's complete reads by box;
// HubMinutes is how many of the hub's minute count records were read;
// MaxReconnect is the longest websocket reconnect seen. Ordered is whether
// the good deploy's copies switched one box at a time, by the boxes' own
// generation events. Passed is true only when every check passed and the
// evidence was saved.
type drillReport struct {
	Tip                                                 string
	Samples, PreHeaderFailures, StreamCuts, ReleaseRuns int
	FailingReleaseRuns, HubMinutes                      int
	FailingReached                                      bool
	ByBox                                               map[string]int
	MaxReconnect                                        time.Duration
	Ordered, Passed                                     bool
}

// minSpreadReads is the fewest complete reads an even-spread window
// counts over.
const minSpreadReads = 2000

// The observation windows: load keeps running this long after the
// operator confirms an action.
const (
	stopObserve    = 2 * time.Minute
	deployObserve  = time.Minute
	scaleObserve   = time.Minute
	viewBound      = 10 * time.Minute
	handshakeBound = 10 * time.Second
	// hubMinuteWait bounds the wait for the hub's last minute count
	// record to reach the logs: it is filed after its minute ends and
	// shipped on the agent's log loop.
	hubMinuteWait = 5 * time.Minute
)

// drillSummary (SR-4-C32) takes box A's share, box A, box B's
// share, box B, the failed reads, the cut streams and the reconnect.
const drillSummary = "spread: %.0f%% on %s, %.0f%% on %s; failed reads before headers: %d; cut streams: %d; websocket reconnect: %.1fs"

// drillFailed (SR-4-C33) takes the reason.
const drillFailed = "the dev drill failed: %s. restore the stopped box and finish cleanup before closing this session"

func main() {
	var cfg drillConfig
	flag.StringVar(&cfg.Console, "console", "", "console the carlos CLI is logged in to")
	flag.StringVar(&cfg.Account, "account", "", "the fixture app's account")
	flag.StringVar(&cfg.App, "app", "shop", "the fixture app")
	flag.StringVar(&cfg.Host, "host", "", "the fixture instance's host, for example shop.example.com")
	flag.StringVar(&cfg.Fleet, "fleet", "", "the drill fleet")
	flag.StringVar(&cfg.BoxA, "box-a", "", "the first drill box's label, the one that keeps running")
	flag.StringVar(&cfg.BoxB, "box-b", "", "the second drill box's label, the one hard-stopped")
	flag.StringVar(&cfg.OutputDir, "out", "", "directory for the drill's evidence")
	flag.DurationVar(&cfg.Duration, "duration", 10*time.Minute, "length of each even-spread window")
	flag.IntVar(&cfg.Rate, "rate", 20, "GET requests a second")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	report, err := runDrill(ctx, cfg, os.Stdin)
	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, drillFailed+"\n", err)
		os.Exit(1)
	case !report.Passed:
		fmt.Fprintf(os.Stderr, drillFailed+"\n", "a check failed; see report.json and drill.log")
		os.Exit(1)
	}
}

// drill is one run's state: the configuration, the HTTP client, the
// operator's input, the evidence log and every sample sent.
type drill struct {
	cfg     drillConfig
	client  *http.Client
	in      *bufio.Reader
	mu      sync.Mutex
	samples []sample
	seq     map[string]int
	log     *os.File
	logErr  error
	failed  []string

	linesOnce sync.Once
	lines     chan operatorLine

	// socketAddr and socketTLS are test seams for dialSocket: the address
	// to dial (default <host>:443) and the TLS configuration (default:
	// the system roots, server name host).
	socketAddr string
	socketTLS  *tls.Config
	// baseURL and viewWait are test seams: the fixture's origin (default
	// https://<host>) and how long a live-view poll waits (default
	// viewBound).
	baseURL  string
	viewWait time.Duration
}

// origin is the fixture's origin.
func (d *drill) origin() string {
	if d.baseURL != "" {
		return d.baseURL
	}
	return "https://" + d.cfg.Host
}

// runDrill runs the whole drill. It returns an error for anything that
// stops the drill early, a closed operator input included; a check that
// fails is recorded and the report says Passed false. The report is
// written to report.json last; a run whose evidence (drill.log,
// samples.json, report.json) was not saved never passes.
func runDrill(ctx context.Context, cfg drillConfig, operatorInput io.Reader) (drillReport, error) {
	report := drillReport{ByBox: map[string]int{}}
	if cfg.Host == "" || cfg.Fleet == "" || cfg.BoxA == "" || cfg.BoxB == "" || cfg.BoxA == cfg.BoxB || cfg.OutputDir == "" || cfg.Rate < 1 || cfg.Duration <= 0 {
		return report, errors.New("set --host, --fleet, two different boxes, --out, a positive --rate and --duration")
	}
	if err := os.MkdirAll(cfg.OutputDir, 0o755); err != nil {
		return report, err
	}
	logf, err := os.Create(filepath.Join(cfg.OutputDir, "drill.log"))
	if err != nil {
		return report, err
	}
	defer logf.Close()
	d := &drill{cfg: cfg, client: &http.Client{Timeout: 30 * time.Second}, in: bufio.NewReader(operatorInput), seq: map[string]int{}, log: logf}
	err = d.run(ctx, &report)
	if err != nil {
		d.fail("%v", err)
	}
	if raw, jerr := json.Marshal(d.all()); jerr != nil {
		d.fail("samples.json: %v", jerr)
	} else if werr := os.WriteFile(filepath.Join(cfg.OutputDir, "samples.json"), raw, 0o644); werr != nil {
		d.fail("samples.json: %v", werr)
	}
	if serr := logf.Sync(); serr != nil && d.logErr == nil {
		d.logErr = serr
	}
	if d.logErr != nil {
		d.failed = append(d.failed, fmt.Sprintf("drill.log: %v", d.logErr))
	}
	report.Passed = len(d.failed) == 0
	raw, jerr := json.MarshalIndent(struct {
		drillReport
		Failed []string `json:"failed,omitempty"`
	}{report, d.failed}, "", "  ")
	if jerr == nil {
		jerr = os.WriteFile(filepath.Join(cfg.OutputDir, "report.json"), raw, 0o644)
	}
	if jerr != nil {
		report.Passed = false
		return report, fmt.Errorf("report.json was not saved: %w", jerr)
	}
	if err != nil {
		return report, err
	}
	return report, nil
}

// run is the drill's sequence. An error stops it; a failed check is noted
// (fail) and the drill goes on, so the evidence covers every step.
func (d *drill) run(ctx context.Context, report *drillReport) error {
	cfg := d.cfg
	tip, err := d.tip(ctx)
	if err != nil {
		return fmt.Errorf("the boxes' build: %w", err)
	}
	report.Tip = tip
	d.note("drill start: boxes run %s; %+v", tip, cfg)

	// The drill's first minute must hold only its own requests: the hub's
	// counts are per app and minute, and judgeEvidence's totals take every
	// minute a response can have been filed in, the first one whole (drill
	// 3's 36 extra 2xx were the operator's own probe, stopped 12 s before
	// the drill started in the same minute). Every other request to the
	// host must stop before the drill starts; the first one waits for a
	// fresh minute (cleanStart).
	start := cleanStart(time.Now())
	d.note("waiting until %s to start, so the hub's first minute for the drill holds no request sent before it", start.Format(time.RFC3339))
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Until(start)):
	}

	// Readiness: probe traffic until both boxes have answered, never
	// measured.
	if err := d.ready(ctx); err != nil {
		return err
	}
	d.load(ctx, phaseWarmup, 30*time.Second)

	// 1. The even spread.
	d.load(ctx, phaseSpread, cfg.Duration)

	// 2. Hard-stop box B under load: no failed read, the live view's 1 of
	// 2, the survivor's worker heartbeats, the websockets' reconnect.
	sockets := map[string]*socketWatch{}
	for _, box := range []string{cfg.BoxA, cfg.BoxB} {
		sockets[box] = d.watchSocket(ctx, box)
	}
	// promptAt opens the disruption window: the operator may stop the box
	// as soon as they are asked, before confirming. stopAt is the
	// confirmation, the end of the action: survivor reads, heartbeats and
	// the observation window measure from it (controller ruling, round 3).
	var promptAt, stopAt time.Time
	view := make(chan error, 1)
	err = d.loadAround(ctx, phaseStop, stopObserve, func() error {
		promptAt = time.Now()
		if err := d.operator(ctx, "hard-stop %s now through the approved operator action, then press enter", cfg.BoxB); err != nil {
			return err
		}
		stopAt = time.Now()
		go func() { view <- d.untilCopies(ctx, stopAt, 1, 2) }()
		return nil
	})
	if err != nil {
		return err
	}
	if verr := <-view; verr != nil {
		d.fail("the live view never showed 1 of 2 copies after the stop: %v", verr)
	}
	after, err := d.state(ctx)
	if err != nil {
		return err
	}
	if !after.Heartbeats[cfg.BoxA].After(stopAt) {
		d.fail("the worker on %s recorded no heartbeat after %s was stopped at %s (last %s)", cfg.BoxA, cfg.BoxB, stopAt.Format(time.RFC3339), after.Heartbeats[cfg.BoxA].Format(time.RFC3339))
	}
	for _, box := range []string{cfg.BoxA, cfg.BoxB} {
		res := sockets[box].stop()
		d.note("websocket pinned to %s: %+v", box, res)
		report.MaxReconnect = max(report.MaxReconnect, res.longest())
		if why := res.verdict(cfg, promptAt); why != "" {
			d.fail("websocket pinned to %s: %s", box, why)
		}
	}
	d.note("observation: the longest websocket reconnect was %s", report.MaxReconnect)

	// 3. Box B returns; the spread evens again.
	if err := d.operator(ctx, "start %s again through the approved operator action, and press enter once its agent and tunnel are back", cfg.BoxB); err != nil {
		return err
	}
	if verr := d.untilCopies(ctx, time.Now(), 2, 2); verr != nil {
		d.fail("the live view never showed 2 of 2 copies after the return: %v", verr)
	}
	d.load(ctx, phaseReturn, cfg.Duration)

	// 4. One good deploy under load: the release runs once, the copies
	// switch in order. Then one failing release: no copy moves.
	before, err := d.state(ctx)
	if err != nil {
		return err
	}
	from := d.lastBuild(phaseReturn)
	if err := d.loadAround(ctx, phaseDeploy, deployObserve, func() error {
		return d.operator(ctx, "deploy a new good build of %s now (carlos deploy), and press enter once the deploy has finished", cfg.App)
	}); err != nil {
		return err
	}
	deployed, err := d.state(ctx)
	if err != nil {
		return err
	}
	report.ReleaseRuns = deployed.ReleaseCount - before.ReleaseCount
	if report.ReleaseRuns != 1 {
		d.fail("the good deploy's release command ran %d times, not once", report.ReleaseRuns)
	}
	to := d.lastBuild(phaseDeploy)
	if to == "" || to == from {
		d.fail("the good deploy did not change the build (%q to %q)", from, to)
	}
	// The good deploy finished before the failing one starts, so a failed
	// state seen afterwards is the failing deploy's own.
	if verr := d.untilStatus(ctx, time.Now(), deployDoneStatus); verr != nil {
		d.fail("the live view never showed the good deploy complete: %v", verr)
	}
	if err := d.loadAround(ctx, phaseFailing, deployObserve, func() error {
		return d.operator(ctx, "deploy a build of %s whose release command fails, and press enter once that deploy has stopped", cfg.App)
	}); err != nil {
		return err
	}
	if err := d.failingRelease(ctx, report, deployed); err != nil {
		return err
	}

	// 5. Scale down to one copy, verified from the copies' state and from
	// the traffic: every read comes from one box.
	if err := d.operator(ctx, "run: carlos apps set %s --copies 1, then press enter", cfg.App); err != nil {
		return err
	}
	if verr := d.untilScaledDown(ctx, time.Now()); verr != nil {
		d.fail("the live view never showed one copy after the scale-down: %v", verr)
	}
	d.load(ctx, phaseScaleDown, scaleObserve)

	// The generation events, the hub's minute counts, then every window.
	if err := d.operator(ctx, "export the boxes' generation events to %s, then press enter", d.out("generations.jsonl")); err != nil {
		return err
	}
	events, gerr := readGenerations(d.out("generations.jsonl"))
	if gerr != nil {
		d.fail("generation events unreadable: %v", gerr)
	}
	all := d.all()
	hub, herr := d.hubMinutes(ctx, all)
	if herr != nil {
		d.fail("the hub's minute counts: %v", herr)
	}
	report.HubMinutes = len(hub)
	ordered, why := orderedSwitch(events, []string{cfg.BoxA, cfg.BoxB}, from, to)
	report.Ordered = ordered
	if !ordered {
		d.fail("the good deploy did not switch in order: %s", why)
	}
	rules := drillRules(cfg, stopAt, from, to)
	measured := map[string]bool{}
	for _, rule := range rules {
		measured[rule.Phase] = true
	}
	if herr == nil && gerr == nil {
		problems := judgeEvidence(all, hub, events, measured, []string{to})
		for _, p := range problems {
			d.note("  %s", p)
		}
		if len(problems) > 0 {
			d.fail("the hub's minute counts or the boxes' generations disagree with the client: %d problems, first: %s", len(problems), problems[0])
		}
	}
	for _, rule := range rules {
		t, jerr := judgeWindow(all, d.issued(rule.Phase), cfg, rule)
		report.Samples += t.Samples
		report.PreHeaderFailures += t.PreHeaderFailures
		report.StreamCuts += t.StreamCuts
		if rule.Phase == phaseSpread {
			report.ByBox = t.ByBox
		}
		d.note("window %s: %d reads %v, %d failed before headers, %d errors, %d cut, %d cut streams, %d lost, %d problems",
			rule.Phase, t.Samples, t.ByBox, t.PreHeaderFailures, t.HTTPErrors, t.Truncated, t.StreamCuts, t.Lost, len(t.Problems))
		for _, p := range t.Problems {
			d.note("  %s", p)
		}
		if jerr != nil {
			d.fail("%v", jerr)
		}
	}
	if n := report.ByBox[cfg.BoxA] + report.ByBox[cfg.BoxB]; n > 0 {
		d.note(drillSummary, 100*float64(report.ByBox[cfg.BoxA])/float64(n), cfg.BoxA, 100*float64(report.ByBox[cfg.BoxB])/float64(n), cfg.BoxB,
			report.PreHeaderFailures, report.StreamCuts, report.MaxReconnect.Seconds())
	}
	return nil
}

// out is a path in the output directory.
func (d *drill) out(name string) string { return filepath.Join(d.cfg.OutputDir, name) }

// note writes a timestamped line to drill.log and to the terminal. A
// failed write is kept: the drill cannot pass without its log.
func (d *drill) note(format string, args ...any) {
	line := time.Now().UTC().Format(time.RFC3339Nano) + " " + fmt.Sprintf(format, args...)
	fmt.Println(line)
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, err := fmt.Fprintln(d.log, line); err != nil && d.logErr == nil {
		d.logErr = err
	}
}

// fail records a failed check.
func (d *drill) fail(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	d.note("FAILED: %s", msg)
	d.mu.Lock()
	d.failed = append(d.failed, msg)
	d.mu.Unlock()
}

// operator waits for the operator's explicit confirmation. A closed or
// failed input is an error: the action was never confirmed. So is the
// drill's cancellation, which never waits on stdin: the input is read by
// one goroutine (operatorLines), and this selects on it and on ctx.
func (d *drill) operator(ctx context.Context, format string, args ...any) error {
	d.note("OPERATOR: "+format, args...)
	select {
	case <-ctx.Done():
		return fmt.Errorf("operator input: %w", ctx.Err())
	case l := <-d.operatorLines():
		if l.err != nil {
			return fmt.Errorf("operator input: %w", l.err)
		}
	}
	d.note("operator done")
	return nil
}

// operatorLine is one line of the operator's input, or why there is none.
type operatorLine struct {
	text string
	err  error
}

// operatorLines starts, once, the goroutine that reads the operator's
// input a line at a time and stops at its first error.
func (d *drill) operatorLines() <-chan operatorLine {
	d.linesOnce.Do(func() {
		d.lines = make(chan operatorLine)
		go func() {
			for {
				text, err := d.in.ReadString('\n')
				d.lines <- operatorLine{text, err}
				if err != nil {
					return
				}
			}
		}()
	})
	return d.lines
}

// tip is the build both drill boxes run, from carlos fleets show
// (fleetVersions). Boxes on different builds, or one the console cannot
// name, is an error, before any load.
func (d *drill) tip(ctx context.Context) (string, error) {
	out, err := d.carlos(ctx, d.argv([]string{"fleets", "show"}, nil, d.cfg.Fleet))
	if err != nil {
		return "", err
	}
	versions := fleetVersions(out)
	a, b := versions[d.cfg.BoxA], versions[d.cfg.BoxB]
	if a == "" || a == "unknown" || a != b {
		return "", fmt.Errorf("%s runs %q and %s runs %q", d.cfg.BoxA, a, d.cfg.BoxB, b)
	}
	return a, nil
}

// fleetVersions reads the last complete BOX STATE VERSION table of carlos
// fleets show, as box to version. While a managed operation is open the
// CLI prints a new snapshot each time the fleet changes, so earlier tables
// are obsolete. A table is its rows under that header, up to a blank or
// indented line (a box's check results, "  <box> <key>: ...") or the end
// of the output; a header with no rows is no table. Nothing outside a
// table is read.
func fleetVersions(out string) map[string]string {
	var last, cur map[string]string
	end := func() {
		if len(cur) > 0 {
			last = cur
		}
		cur = nil
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[0] == "BOX" && f[1] == "STATE" && f[2] == "VERSION" {
			end()
			cur = map[string]string{}
			continue
		}
		if cur == nil {
			continue
		}
		if len(f) == 0 || line[0] == ' ' || line[0] == '\t' {
			end()
			continue
		}
		if len(f) >= 3 {
			cur[f[0]] = f[2]
		}
	}
	end()
	if last == nil {
		last = map[string]string{}
	}
	return last
}

// argv is a carlos command line: the command, its flags, the drill's
// account and console, and only then the positional arguments, since the
// CLI's flag parser stops at the first positional one.
func (d *drill) argv(command, flags []string, positional ...string) []string {
	args := append(append([]string(nil), command...), flags...)
	if d.cfg.Account != "" {
		args = append(args, "--account", d.cfg.Account)
	}
	if d.cfg.Console != "" {
		args = append(args, "--console", d.cfg.Console)
	}
	return append(args, positional...)
}

// carlos runs the operator's logged-in CLI with args (argv), and returns
// its output.
func (d *drill) carlos(ctx context.Context, args []string) (string, error) {
	out, err := exec.CommandContext(ctx, "carlos", args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("carlos %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// ready sends probe reads until both boxes have answered one.
func (d *drill) ready(ctx context.Context) error {
	seen := map[string]bool{}
	deadline := time.Now().Add(5 * time.Minute)
	for !seen[d.cfg.BoxA] || !seen[d.cfg.BoxB] {
		if time.Now().After(deadline) {
			return fmt.Errorf("both boxes did not answer within 5 minutes (answered: %v)", seen)
		}
		if s := d.read(ctx, phaseProbe, false); s.Complete && ok2xx(s.Status) {
			seen[s.Box] = true
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return nil
}

// load sends Rate reads a second of phase for dur.
func (d *drill) load(ctx context.Context, phase string, dur time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, dur)
	defer cancel()
	d.loadUntil(ctx, phase)
}

// loadUntil sends Rate reads a second of phase until ctx ends, one in
// twenty streamed, and returns once every read it sent has a sample.
func (d *drill) loadUntil(ctx context.Context, phase string) {
	d.note("load %s at %d/s", phase, d.cfg.Rate)
	tick := time.NewTicker(time.Second / time.Duration(d.cfg.Rate))
	defer tick.Stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	for n := 0; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		wg.Add(1)
		go func(stream bool) {
			defer wg.Done()
			d.read(context.WithoutCancel(ctx), phase, stream)
		}(n%20 == 19)
	}
}

// loadAround keeps phase's load running while act, the operator's step,
// runs, and for observe after act confirms it. An error from act stops the
// load and is returned.
func (d *drill) loadAround(ctx context.Context, phase string, observe time.Duration, act func() error) error {
	lctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		d.loadUntil(lctx, phase)
		close(done)
	}()
	err := act()
	if err == nil {
		d.note("observing %s for %s", phase, observe)
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(observe):
		}
	}
	cancel()
	<-done
	return err
}

// read sends one uniquely named read and records how it went.
func (d *drill) read(ctx context.Context, phase string, stream bool) sample {
	id := d.nextID(phase)
	path := "/drill"
	if stream {
		path = "/drill/stream"
	}
	s := sample{ID: id, Phase: phase, At: time.Now(), Stream: stream}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.origin()+path+"?id="+id, nil)
	if err == nil {
		req.Header.Set("Cache-Control", "no-cache")
		var res *http.Response
		if res, err = d.client.Do(req); err == nil {
			s.Started, s.Status = true, res.StatusCode
			s.Box, s.Build = res.Header.Get("X-Drill-Box"), res.Header.Get("X-Drill-Build")
			var body []byte
			body, err = io.ReadAll(res.Body)
			res.Body.Close()
			s.Complete = err == nil && strings.HasSuffix(string(body), "\nend\n")
		}
	}
	if err != nil {
		s.Err = err.Error()
	}
	s.Done = time.Now()
	d.record(s)
	return s
}

// record keeps a sample.
func (d *drill) record(s sample) {
	d.mu.Lock()
	d.samples = append(d.samples, s)
	d.mu.Unlock()
}

// nextID names the next request of phase.
func (d *drill) nextID(phase string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seq == nil {
		d.seq = map[string]int{}
	}
	id := sampleID(phase, d.seq[phase])
	d.seq[phase]++
	return id
}

// issued is how many requests of phase the drill sent.
func (d *drill) issued(phase string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.seq[phase]
}

// all is every sample so far.
func (d *drill) all() []sample {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]sample(nil), d.samples...)
}

// lastBuild is the build the last complete read of phase served.
func (d *drill) lastBuild(phase string) string {
	all := d.all()
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Phase == phase && all[i].Complete && ok2xx(all[i].Status) {
			return all[i].Build
		}
	}
	return ""
}

// failingRelease is the failing deploy's evidence, after its window: its
// release command ran exactly once (the fixture's counter moved by one
// from deployed, read after the good deploy), and the attempt reached
// failed (the live view shows the failed deploy state; the good deploy
// showed complete before this one began, so the state is this attempt's).
// The window's rule checks that no copy moved. A failed check is noted;
// an unreadable counter is an error.
func (d *drill) failingRelease(ctx context.Context, report *drillReport, deployed fixtureState) error {
	failing, err := d.state(ctx)
	if err != nil {
		return err
	}
	report.FailingReleaseRuns = failing.ReleaseCount - deployed.ReleaseCount
	if report.FailingReleaseRuns != 1 {
		d.fail("the failing deploy's release command ran %d times, not once", report.FailingReleaseRuns)
	}
	if verr := d.untilStatus(ctx, time.Now(), deployFailedStatus); verr != nil {
		d.fail("the live view never showed the failing deploy as failed: %v", verr)
	} else {
		report.FailingReached = true
	}
	return nil
}

// fixtureState is the fixture's GET /drill/state.
type fixtureState struct {
	ReleaseCount int                  `json:"release_count"`
	Heartbeats   map[string]time.Time `json:"heartbeats"`
}

// state reads the fixture's release counter and worker heartbeats. The
// read is a sample of phaseState: the hub counts it in its minute.
func (d *drill) state(ctx context.Context) (fixtureState, error) {
	var st fixtureState
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.origin()+"/drill/state", nil)
	if err != nil {
		return st, err
	}
	req.Header.Set("Cache-Control", "no-cache")
	s := sample{ID: d.nextID(phaseState), Phase: phaseState, At: time.Now()}
	defer func() { s.Done = time.Now(); d.record(s) }()
	res, err := d.client.Do(req)
	if err != nil {
		s.Err = err.Error()
		return st, fmt.Errorf("fixture state: %w", err)
	}
	s.Started, s.Status = true, res.StatusCode
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return st, fmt.Errorf("fixture state: %s", res.Status)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&st); err != nil {
		return st, fmt.Errorf("fixture state: %w", err)
	}
	d.note("fixture state: %+v", st)
	return st, nil
}

// untilCopies polls carlos instances list until the host shows healthy of
// total copies (copiesOf), and notes how long after since that took, as an
// observation. It returns errNotFound, with the last CLI error, when the
// state never appears within viewBound. Every CLI error is noted.
func (d *drill) untilCopies(ctx context.Context, since time.Time, healthy, total int) error {
	return d.untilView(ctx, since, fmt.Sprintf("%d of %d copies", healthy, total), func(out string) bool {
		v := copiesOf(out, d.cfg.Host)
		return v.healthy == healthy && v.total == total
	})
}

// untilStatus polls until the host's REASON cell reads status: the
// replicated deploy's state, as the console says it.
func (d *drill) untilStatus(ctx context.Context, since time.Time, status string) error {
	return d.untilView(ctx, since, "the deploy state "+strconv.Quote(status), func(out string) bool {
		return copiesOf(out, d.cfg.Host).reason == status
	})
}

// untilScaledDown polls until the host has no copies table and its main
// row reads Running: one copy, from the console's own state.
func (d *drill) untilScaledDown(ctx context.Context, since time.Time) error {
	return d.untilView(ctx, since, "one running copy", func(out string) bool {
		v := copiesOf(out, d.cfg.Host)
		return v.total == 0 && v.mainRunning
	})
}

// untilView is the live-view poll behind untilCopies, untilStatus and
// untilScaledDown.
func (d *drill) untilView(ctx context.Context, since time.Time, want string, found func(string) bool) error {
	var last error
	bound := viewBound
	if d.viewWait > 0 {
		bound = d.viewWait
	}
	for time.Since(since) < bound {
		out, err := d.carlos(ctx, d.argv([]string{"instances", "list"}, []string{"--app", d.cfg.App, "--match", d.cfg.Host}))
		if err != nil {
			last = err
			d.note("live view: %v", err)
		} else if found(out) {
			d.note("observation: the live view showed %s %s after the action:\n%s", want, time.Since(since).Round(time.Millisecond), out)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	if last != nil {
		return fmt.Errorf("%w: %s within %s; last CLI error: %v", errNotFound, want, bound, last)
	}
	return fmt.Errorf("%w: %s within %s", errNotFound, want, bound)
}

// socketWatch holds a websocket to the fixture, first pinned to one box,
// reconnecting when it drops, until stopped.
type socketWatch struct {
	cancel context.CancelFunc
	done   chan socketResult
}

// socketConn is one connection a watch held: the drill box its upgrade
// named, when it connected, and when it dropped (zero: it was still open
// when the watch stopped, or the watch closed it).
type socketConn struct {
	Box       string    `json:"box"`
	Connected time.Time `json:"connected"`
	Dropped   time.Time `json:"dropped,omitzero"`
}

// socketResult is what one websocket watch saw.
type socketResult struct {
	Pinned string       // the box the watch pinned its first connection to
	Conns  []socketConn // every connection it held, in order
	Err    string       // the last dial or upgrade error
}

// reconnectBound is the longest a dropped websocket may take to reconnect
// to the surviving box for the stop to count as exercised. The time it
// took is recorded as an observation.
const reconnectBound = time.Minute

// stopReconnect is the reconnect that exercised the stop: a connection on
// stopped that dropped at or after since (the moment the operator was
// prompted to stop the box), followed by the next connection, on
// survivor, within reconnectBound. It returns that gap.
func (r socketResult) stopReconnect(stopped, survivor string, since time.Time) (time.Duration, bool) {
	for i := 0; i+1 < len(r.Conns); i++ {
		c, next := r.Conns[i], r.Conns[i+1]
		if c.Box != stopped || c.Dropped.IsZero() || c.Dropped.Before(since) || next.Box != survivor {
			continue
		}
		if gap := next.Connected.Sub(c.Dropped); gap <= reconnectBound {
			return gap, true
		}
	}
	return 0, false
}

// longest is the longest gap between a drop and the next connection.
func (r socketResult) longest() time.Duration {
	var l time.Duration
	for i := 0; i+1 < len(r.Conns); i++ {
		if !r.Conns[i].Dropped.IsZero() {
			l = max(l, r.Conns[i+1].Connected.Sub(r.Conns[i].Dropped))
		}
	}
	return l
}

// verdict is why the watch fails, or "": it never reached its pinned box,
// or its last connection dropped and never came back, or, for the socket
// pinned to the stopped box, no drop at or after since (the stop prompt)
// was followed by a reconnect to the survivor within reconnectBound.
func (r socketResult) verdict(cfg drillConfig, since time.Time) string {
	switch {
	case len(r.Conns) == 0 || r.Conns[0].Box != r.Pinned:
		return "never connected to its box: " + r.Err
	case !r.Conns[len(r.Conns)-1].Dropped.IsZero():
		return "dropped and never reconnected: " + r.Err
	}
	if r.Pinned == cfg.BoxB {
		if _, ok := r.stopReconnect(cfg.BoxB, cfg.BoxA, since); !ok {
			return fmt.Sprintf("no drop on %s after the stop prompt was followed by a reconnect to %s within %s", cfg.BoxB, cfg.BoxA, reconnectBound)
		}
	}
	return ""
}

// stop ends the watch and returns what it saw. It closes the open
// connection, so it never waits on a healthy socket.
func (w *socketWatch) stop() socketResult {
	w.cancel()
	select {
	case r := <-w.done:
		return r
	case <-time.After(2 * handshakeBound):
		return socketResult{Err: "the websocket watch did not stop"}
	}
}

// redial is the pause before the next dial: from 100 ms, doubling to 2 s,
// and back to 100 ms after a connection is held. It returns false when ctx
// ends first.
type redial struct{ wait time.Duration }

func (b *redial) pause(ctx context.Context) bool {
	b.wait = min(max(2*b.wait, 100*time.Millisecond), 2*time.Second)
	select {
	case <-ctx.Done():
		return false
	case <-time.After(b.wait):
		return true
	}
}

// watchSocket opens a websocket pinned to box: it dials /cable until an
// upgrade names box (for up to a minute), then holds it and reconnects, to
// whichever copy answers, whenever it drops. Every upgrade must name a
// drill box (dialSocket); one that does not is a failed dial.
func (d *drill) watchSocket(ctx context.Context, box string) *socketWatch {
	ctx, cancel := context.WithCancel(ctx)
	w := &socketWatch{cancel: cancel, done: make(chan socketResult, 1)}
	var mu sync.Mutex
	var current net.Conn
	go func() {
		<-ctx.Done()
		mu.Lock()
		if current != nil {
			current.Close()
		}
		mu.Unlock()
	}()
	go func() {
		r := socketResult{Pinned: box}
		var b redial
		pinBy := time.Now().Add(time.Minute)
		for ctx.Err() == nil {
			if len(r.Conns) == 0 && time.Now().After(pinBy) {
				break
			}
			c, got, err := d.dialSocket(ctx)
			if err != nil {
				r.Err = err.Error()
				if !b.pause(ctx) {
					break
				}
				continue
			}
			if len(r.Conns) == 0 && got != box {
				c.Close()
				if !b.pause(ctx) {
					break
				}
				continue
			}
			b = redial{}
			r.Conns = append(r.Conns, socketConn{Box: got, Connected: time.Now()})
			if n := len(r.Conns); n > 1 {
				d.note("observation: websocket pinned to %s reconnected to %s after %s", box, got, r.Conns[n-1].Connected.Sub(r.Conns[n-2].Dropped))
			} else {
				d.note("websocket connected to %s", got)
			}
			mu.Lock()
			current = c
			mu.Unlock()
			if ctx.Err() != nil {
				c.Close()
			}
			_, _ = io.Copy(io.Discard, c) // returns when the connection drops or is closed
			c.Close()
			mu.Lock()
			current = nil
			mu.Unlock()
			if ctx.Err() == nil {
				r.Conns[len(r.Conns)-1].Dropped = time.Now()
				d.note("websocket pinned to %s dropped its connection to %s", box, got)
			}
		}
		w.done <- r
	}()
	return w
}

// dialSocket opens a websocket to the fixture's /cable: a TLS connection,
// the upgrade request and a 101 answer, within handshakeBound. The answer
// must name one of the drill boxes in X-Drill-Box; an empty or other name
// is an error, so it never counts as a connection.
func (d *drill) dialSocket(ctx context.Context) (net.Conn, string, error) {
	dctx, cancel := context.WithTimeout(ctx, handshakeBound)
	defer cancel()
	// Each dial is a sample of phaseSocket: an upgrade the hub answered is
	// counted in its minute, a server error among them (judgeEvidence).
	s := sample{ID: d.nextID(phaseSocket), Phase: phaseSocket, At: time.Now()}
	defer func() { s.Done = time.Now(); d.record(s) }()
	cfg, addr := d.socketTLS, d.socketAddr
	if cfg == nil {
		cfg = &tls.Config{ServerName: d.cfg.Host}
	}
	if addr == "" {
		addr = d.cfg.Host + ":443"
	}
	dialer := &tls.Dialer{Config: cfg}
	conn, err := dialer.DialContext(dctx, "tcp", addr)
	if err != nil {
		return nil, "", err
	}
	if err := conn.SetDeadline(time.Now().Add(handshakeBound)); err != nil {
		conn.Close()
		return nil, "", err
	}
	key := make([]byte, 16)
	_, _ = rand.Read(key)
	if _, err := fmt.Fprintf(conn, "GET /cable HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
		d.cfg.Host, base64.StdEncoding.EncodeToString(key)); err != nil {
		conn.Close()
		return nil, "", err
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		conn.Close()
		s.Err = err.Error()
		return nil, "", err
	}
	s.Started, s.Status, s.Box = true, res.StatusCode, res.Header.Get("X-Drill-Box")
	if res.StatusCode != http.StatusSwitchingProtocols {
		conn.Close()
		return nil, "", fmt.Errorf("websocket upgrade: %s", res.Status)
	}
	box := res.Header.Get("X-Drill-Box")
	if box != d.cfg.BoxA && box != d.cfg.BoxB {
		conn.Close()
		return nil, "", fmt.Errorf("websocket upgrade named box %q, not %s or %s", box, d.cfg.BoxA, d.cfg.BoxB)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		conn.Close()
		return nil, "", err
	}
	return conn, box, nil
}

// hubMinutes reads the hub's minute count records for the app through the
// operator's CLI, from the minute before the first sample to the minute
// after the last, and keeps the output as hub-minutes.txt. It waits, up
// to hubMinuteWait, for the record of the last minute the client
// finished a response in; a minute still missing then is judged missing
// (judgeEvidence). A CLI error or output it cannot read is an error.
func (d *drill) hubMinutes(ctx context.Context, samples []sample) (map[time.Time]hubMinute, error) {
	var first, last time.Time
	for _, s := range samples {
		if s.Done.IsZero() {
			continue
		}
		if first.IsZero() || s.At.Before(first) {
			first = s.At
		}
		if s.Done.After(last) {
			last = s.Done
		}
	}
	if first.IsZero() {
		return nil, errors.New("no samples to reconcile")
	}
	since, until := minuteOf(first).Add(-time.Minute), minuteOf(last).Add(2*time.Minute)
	args := d.argv([]string{"logs"}, []string{"--app", d.cfg.App, "--stream", "edge", "--field", "kind=minute",
		"--since", since.Format(time.RFC3339), "--until", until.Format(time.RFC3339), "-n", "5000"})
	deadline := time.Now().Add(hubMinuteWait)
	for {
		out, err := d.carlos(ctx, args)
		if err != nil {
			return nil, err
		}
		minutes, perr := parseHubMinutes(out)
		if werr := os.WriteFile(d.out("hub-minutes.txt"), []byte(out), 0o644); werr != nil {
			return nil, fmt.Errorf("hub-minutes.txt: %w", werr)
		}
		if perr != nil {
			return nil, perr
		}
		if _, ok := minutes[minuteOf(last)]; ok || time.Now().After(deadline) {
			d.note("the hub's minute counts: %d records from %s to %s", len(minutes), since.Format(time.RFC3339), until.Format(time.RFC3339))
			return minutes, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(15 * time.Second):
		}
	}
}

// readGenerations reads the boxes' exported generation events.
func readGenerations(path string) ([]genEvent, error) {
	var out []genEvent
	err := readJSONLines(path, func(n int, line []byte) error {
		var e genEvent
		if err := json.Unmarshal(line, &e); err != nil || e.Box == "" || e.Build == "" || e.At.IsZero() || (e.Event != "serving" && e.Event != "retired") {
			return fmt.Errorf("%s:%d: not a generation event", path, n)
		}
		out = append(out, e)
		return nil
	})
	return out, err
}

// readJSONLines calls each for every non-blank line of path.
func readJSONLines(path string, each func(n int, line []byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if err := each(n, []byte(line)); err != nil {
			return err
		}
	}
	return sc.Err()
}
