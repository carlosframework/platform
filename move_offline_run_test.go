package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/awsinv"
	"github.com/carlosframework/platform/internal/moves/offlinerun"
)

// offlineSim is a model of one offline move behind the doors, for
// `carlos move offline run`: the console's record and what the boxes report,
// moved on by the doors' POSTs and by the status reads (each read is one
// tick of the boxes). Each state's box work takes two reads, and the door
// that follows it is ready after them.
type offlineSim struct {
	state    string // "none" or an offline state
	stagedAt int64  // the record's latest stage request
	answered int64  // the request the stager's report answers
	reads    int    // status reads since the state was entered
	never    bool   // the move was aborted from staging
	last     frame  // the outcome once the move ended

	failIn  string            // the state whose box work fails
	failBy  string            // the role whose report says it failed: "target" (the default) or "sealer"
	round   int64             // each staging round's round_bytes (10 when 0)
	stallIn string            // a state whose box work waits for a nudge
	holdIn  string            // a state whose box work never ends
	drop    string            // the verb whose reply is lost (once), after it commits
	refuse  map[string]string // verb: the console's refusal, nothing written
	nudged  bool
	started int64 // requested_at
	updated int64 // updated_at
	// beforePost, when set, runs as a POST arrives, before the door acts:
	// a second operator's hand between the run's status read and its POST.
	beforePost func(s *offlineSim, verb string)
	// onGet, when set, runs as a status read is answered: a Ctrl-C that
	// lands while the read is on the wire, say.
	onGet func(s *offlineSim)
	// limitGets is how many status reads the rate limit answers 429
	// first; limit how many POSTs of a door. onLimit runs at each.
	limitGets int
	limit     map[string]int
	onLimit   func()
	// onDrop runs as a reply is thrown away (drop).
	onDrop func()
	// getFault, when set, may answer a status read itself (ok true) with
	// a code and a body, before the boxes tick.
	getFault func(s *offlineSim) (code int, body frame, ok bool)
	// getRaw, when set, may answer a status read itself, any way at all.
	getRaw func(s *offlineSim, w http.ResponseWriter) bool
}

const simEpoch = int64(1794724320) // 2026-11-15T06:32:00Z

func (s *offlineSim) recordID() string {
	if s.state == "none" || s.state == "" {
		return ""
	}
	return tMoveID
}

func (s *offlineSim) enter(state string) {
	s.state, s.reads, s.nudged = state, 0, false
	s.updated++
}

// worked says the state's box work is done.
func (s *offlineSim) worked() bool {
	switch {
	case s.state == s.holdIn, s.state == s.failIn:
		return false
	case s.state == s.stallIn && !s.nudged:
		return false
	}
	return s.reads >= 2
}

// view is the status view as it stands.
func (s *offlineSim) view() frame {
	if s.state == "" || s.state == "none" {
		f := frame{"host": oHost, "state": "none"}
		if s.last != nil {
			f["last"] = s.last
		}
		return f
	}
	extra := frame{"requested_at": simEpoch + s.started, "updated_at": simEpoch + s.updated}
	ready := s.worked()
	switch s.state {
	case "offline-staging":
		extra["staged_at"] = s.stagedAt
		if s.answered != 0 {
			st := frame{"box": "ie-box", "phase": "staged", "at": simEpoch, "replica_objects": 1204, "replica_bytes": 48200000,
				"staged_objects": 1204, "staged_bytes": 48200000, "round_bytes": int64(10), "request": s.answered}
			if s.round != 0 {
				st["round_bytes"] = s.round
			}
			if s.failIn == s.state {
				st["phase"], st["error"] = "failed", "the staging bucket refused a write"
			}
			extra["stage"] = st
		}
		if s.answered == s.stagedAt && s.failIn != s.state {
			extra["next"] = "start"
		}
		extra["can_abort"] = true
	case "offline-stopping":
		if ready {
			extra["next"] = "seal"
		} else {
			extra["waiting"] = oWaitBox
		}
		extra["can_abort"] = true
	case "offline-sealed":
		extra["next"], extra["can_abort"] = "flip", true
	case "offline-landed":
		extra["next"], extra["can_abort"] = "open", true
	case "offline-sealing", "offline-landing":
		extra["can_abort"] = true
	case "offline-open", "offline-finishing", "offline-reverting":
		if ready {
			extra["next"] = "finish"
		}
	}
	if s.failIn == s.state && s.state != "offline-staging" {
		extra["failed"] = true
		extra["reports"] = []frame{{"box": "uk-box", "role": "target", "phase": "failed", "fresh": true,
			"items": frame{"release": frame{"ok": false, "reason": "the release did not unpack"}}}}
		if s.failBy == "sealer" {
			extra["reports"] = []frame{{"box": "ie-box", "role": "sealer", "phase": "failed", "fresh": true,
				"items": frame{"files": frame{"ok": false, "reason": "special file in the archive"}}}}
		}
		delete(extra, "next")
	}
	if s.never {
		extra["never_offline"] = true
	}
	return offView(s.state, extra)
}

// get is one status read: a tick of the boxes, then the view.
func (s *offlineSim) get() frame {
	s.reads++
	if s.state == "offline-staging" && s.reads >= 2 {
		s.answered = s.stagedAt
	}
	if s.worked() {
		switch s.state {
		case "offline-sealing":
			s.enter("offline-sealed")
		case "offline-landing":
			s.enter("offline-landed")
		}
	}
	return s.view()
}

// post is one POST of a door: its answer, and whether the reply is lost.
// createOnly is the body's "new": a stage that creates or is refused, as
// the console's door does; its reply says "new" when it created.
func (s *offlineSim) post(tail string, createOnly bool) (int, any, bool) {
	verb := strings.TrimPrefix(tail, "/")
	if tail == "" {
		verb = "start"
	}
	if s.beforePost != nil {
		s.beforePost(s, verb)
	}
	if why, ok := s.refuse[verb]; ok {
		return http.StatusConflict, frame{"error": why}, false
	}
	wrong := func() (int, any, bool) {
		return http.StatusConflict, frame{"error": "this move is " + s.state + ". run carlos move offline status --host " + oHost + " to see what it waits for"}, false
	}
	ready := s.worked()
	switch verb {
	case "nudge":
		if s.recordID() == "" {
			return wrong()
		}
		s.nudged = true
		return http.StatusAccepted, s.view(), false
	case "stage":
		switch s.state {
		case "", "none":
			s.enter("offline-staging")
		case "offline-staging", "offline-stopping", "offline-sealing", "offline-sealed", "offline-landing", "offline-landed",
			"offline-open", "offline-finishing", "offline-reverting":
			if createOnly {
				return http.StatusConflict, frame{"error": "a move to uk is already " + s.state}, false
			}
			if s.state != "offline-staging" {
				return wrong()
			}
			s.reads = 0
		default:
			return wrong()
		}
		s.stagedAt++
	case "start":
		if s.state != "offline-staging" || s.answered != s.stagedAt {
			return wrong()
		}
		s.enter("offline-stopping")
		s.started = s.updated
	case "seal":
		if s.state != "offline-stopping" || !ready {
			return wrong()
		}
		s.enter("offline-sealing")
	case "flip":
		if s.state != "offline-sealed" {
			return wrong()
		}
		s.enter("offline-landing")
	case "open":
		if s.state != "offline-landed" {
			return wrong()
		}
		s.enter("offline-open")
	case "abort":
		switch s.state {
		case "offline-staging":
			s.never = true
		case "offline-stopping", "offline-sealing", "offline-sealed", "offline-landing", "offline-landed":
		case "offline-reverting":
			return http.StatusAccepted, s.view(), false
		default:
			return wrong()
		}
		s.failIn, s.stallIn, s.holdIn = "", "", ""
		s.enter("offline-reverting")
	case "finish":
		if !ready {
			return wrong()
		}
		switch s.state {
		case "offline-open":
			s.enter("offline-finishing")
		case "offline-finishing":
			s.state, s.last = "none", frame{"id": tMoveID, "outcome": "done", "at": "2026-11-15T06:40:00Z", "offline_s": 78}
		case "offline-reverting":
			s.state, s.last = "none", frame{"id": tMoveID, "outcome": "aborted", "at": "2026-11-15T06:40:00Z"}
		default:
			return wrong()
		}
	default:
		return http.StatusNotFound, frame{}, false
	}
	drop := s.drop == verb
	if drop {
		s.drop = ""
	}
	v := s.view()
	if createOnly {
		v["new"] = true
	}
	return http.StatusAccepted, v, drop
}

// runSeams is what a run test controls: the probe's answers and Ctrl-C.
type runSeams struct {
	probe func() int
	// notApp: the probe's answers are not the moved app's.
	notApp bool
	// ctrlC, when set, says at which polls (1-based) a Ctrl-C arrives.
	ctrlC func(poll int) bool
	// press, when set, is filled with the Ctrl-C itself, for a test's
	// console hooks to press at any point.
	press *func()
	// term, when set, is the terminal the run writes to (else a buffer
	// whose bytes the run's output is); stderr is the run's standard error.
	term   io.Writer
	stderr io.Writer
	// acctFlag names the account: --account when empty, or --account-id.
	acctFlag string
}

// runOfflineRun runs `carlos move offline run` against c on a fake clock
// that starts at 06:12:00Z and moves on by each poll's 2 s.
func runOfflineRun(t *testing.T, c *fakeOfflineConsole, seams runSeams, args ...string) (int, string) {
	t.Helper()
	ts := httptest.NewServer(c)
	t.Cleanup(ts.Close)
	var out bytes.Buffer
	var term io.Writer = &out
	if seams.term != nil {
		term = seams.term
	}
	clock := time.Date(2026, 11, 15, 6, 12, 0, 0, time.UTC)
	var add func()
	polls := 0
	if seams.probe == nil {
		seams.probe = func() int { return 200 }
	}
	if seams.acctFlag == "" {
		seams.acctFlag = "--account"
	}
	deps := moveDeps{
		session: func(string) (*apiSession, error) {
			return &apiSession{c: newConsoleClient(ts.URL, "cli-token"), console: ts.URL, address: "op@keymail.dev"}, nil
		},
		euid:  func() int { return 1000 },
		poll:  time.Millisecond,
		stdin: strings.NewReader(""),
		ec2: func(context.Context, string) (awsinv.ExactEC2API, error) {
			t.Error("the EC2 reader was asked for")
			return nil, nil
		},
		now: func() time.Time { return clock },
		after: func(d time.Duration) <-chan time.Time {
			polls++
			clock = clock.Add(d)
			if seams.ctrlC != nil && seams.ctrlC(polls) {
				// The Ctrl-C lands during this poll's sleep: the
				// timer never fires, so the run takes the Ctrl-C.
				add()
				return nil
			}
			fired := make(chan time.Time, 1)
			fired <- clock
			return fired
		},
		probe: func(_ context.Context, url string) (int, bool) {
			if url != "https://"+oHost+"/" && !strings.HasPrefix(url, "https://"+oHost+"/") {
				t.Errorf("probed %q", url)
			}
			return seams.probe(), !seams.notApp
		},
		interrupts: func(a func()) func() {
			add = a
			if seams.press != nil {
				*seams.press = a
			}
			return func() {}
		},
		stderr: seams.stderr,
	}
	args = append([]string{"offline", "run"}, args...)
	args = append(args, "--host", oHost, seams.acctFlag, "bab", "--app", "shop")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	code := moveMain(ctx, args, term, deps)
	return code, out.String()
}

// posts lists the POSTs the console got, as "<door> <body>".
func (c *fakeOfflineConsole) postsSent() []string {
	var out []string
	for _, r := range c.requests() {
		if strings.HasPrefix(r, "POST ") {
			out = append(out, strings.TrimPrefix(strings.TrimPrefix(r, "POST "), "/offline"))
		}
	}
	return out
}

// doors is the doors of postsSent, without bodies.
func doorsOf(posts []string) string {
	var out []string
	for _, p := range posts {
		door, _, _ := strings.Cut(p, " ")
		if door == "" {
			door = "/start"
		}
		out = append(out, strings.TrimPrefix(door, "/"))
	}
	return strings.Join(out, ",")
}

const (
	orHeader = "Moving acme.shop.example.com from ie to uk. Move " + tMoveID + "."
	orMoved  = "Moved. acme.shop.example.com is served from uk. It was offline for 78 seconds."
	orBack   = "acme.shop.example.com is back in ie and serving. Nothing was lost."
)

// A probe answered for the app, by another host or an edge's store, still
// lets the run finish. It says nothing about when the app answered.
func TestMoveOfflineRunTimesOnlyTheAppsAnswer(t *testing.T) {
	c := &fakeOfflineConsole{sim: &offlineSim{}}
	code, out := runOfflineRun(t, c, runSeams{notApp: true}, "--to", "uk")
	if code != 0 || !strings.Contains(out, "answered 200") || !strings.Contains(out, orMoved) {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, p := range c.postsSent() {
		if strings.Contains(p, "served_ago_ms") {
			t.Errorf("POST %q times an answer that was not the app's", p)
		}
	}
}

func TestProbeKnowsTheAppsOwnAnswer(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "ok") }))
	defer other.Close()
	elsewhere := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away":
			http.Redirect(w, r, elsewhere, http.StatusFound)
		case "/login":
			http.Redirect(w, r, "/in", http.StatusFound)
		case "/hit", "/miss", "/bypass":
			w.Header().Set("Carlos-Cache", r.URL.Path[1:])
		case "/forwarded-hit":
			// Another edge's stored page or asset: the edge that forwards it
			// takes Carlos-Cache off (scrubBackhaulResponse) and leaves Age.
			w.Header().Set("Age", "0")
		case "/down":
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer app.Close()
	for path, want := range map[string]struct {
		status  int
		fromApp bool
	}{
		"/": {200, true}, "/login": {200, true}, "/miss": {200, true}, "/bypass": {200, true}, "/down": {503, true},
		"/away": {200, false}, "/hit": {200, false}, "/forwarded-hit": {200, false},
	} {
		if status, fromApp := probeOnce(context.Background(), app.URL+path); status != want.status || fromApp != want.fromApp {
			t.Errorf("%s: %d, from the app %v; want %d, %v", path, status, fromApp, want.status, want.fromApp)
		}
	}
	if status, fromApp := probeOnce(context.Background(), "http://127.0.0.1:1/"); status != 0 || fromApp {
		t.Errorf("nothing there: %d, %v", status, fromApp)
	}
}

// The pause a move ends with is never printed shorter than it was.
func TestMoveOfflineEndsRoundThePauseUp(t *testing.T) {
	for _, c := range []struct {
		seconds float64
		want    string
	}{{147, "147"}, {147.0004, "148"}, {147.4, "148"}, {147.6, "148"}} {
		var out bytes.Buffer
		w := &offlineRun{m: &mover{out: &out, host: oHost}, id: tMoveID, to: "uk"}
		w.ended(offlineView{Last: &moveOutcome{ID: tMoveID, Outcome: "done", OfflineS: c.seconds}})
		if want := "It was offline for " + c.want + " seconds."; !strings.Contains(out.String(), want) {
			t.Errorf("%v s offline: %q, want %q", c.seconds, out.String(), want)
		}
	}
}

func TestMoveOfflineRunHappyPath(t *testing.T) {
	c := &fakeOfflineConsole{sim: &offlineSim{}}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	posts := c.postsSent()
	if got := doorsOf(posts); got != "stage,start,seal,flip,open,finish,finish" {
		t.Fatalf("doors %s\n%s", got, out)
	}
	// The first stage names no move (there is none yet) and is create-only;
	// every later POST names this one, and start carries the region too.
	if posts[0] != `/stage {"new":true,"region":"uk"}` {
		t.Errorf("first POST %q", posts[0])
	}
	if posts[1] != ` {"id":"`+tMoveID+`","region":"uk"}` {
		t.Errorf("start POST %q", posts[1])
	}
	for _, p := range posts[2:5] {
		if !strings.HasSuffix(p, ` {"id":"`+tMoveID+`"}`) {
			t.Errorf("POST %q does not name the move", p)
		}
	}
	// Each finish also says how long before it the check first answered.
	for i, ago := range []string{"2000", "6000"} {
		if want := `/finish {"id":"` + tMoveID + `","served_ago_ms":` + ago + `}`; posts[5+i] != want {
			t.Errorf("finish POST %q, want %q", posts[5+i], want)
		}
	}
	wantLines(t, out,
		"06:12:00Z  stage    sent, accepted",
		orHeader,
		"06:12:04Z  stage    1204 of 1204 objects (48.2 of 48.2 MB)",
		"06:12:04Z  start    sent, accepted. Offline from now.",
		"  "+oWaitBox,
		"06:12:18Z  check    https://acme.shop.example.com/ answered 200",
		orMoved,
	)
	for _, verb := range []string{"seal", "flip", "open", "finish"} {
		if !strings.Contains(out, "  "+verb+strings.Repeat(" ", 7-len(verb))+"  sent, accepted\n") {
			t.Errorf("no %s line:\n%s", verb, out)
		}
	}
	// The header comes after the stage line that made the move, once.
	if strings.Count(out, orHeader) != 1 || strings.Index(out, orHeader) < strings.Index(out, "stage    sent") {
		t.Errorf("header:\n%s", out)
	}
}

func TestMoveOfflineRunDroppedSealReply(t *testing.T) {
	c := &fakeOfflineConsole{sim: &offlineSim{drop: "seal"}}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if n := c.posted("/seal"); n != 1 {
		t.Fatalf("seal posted %d times:\n%s", n, out)
	}
	wantLines(t, out, "seal     sent, no answer, checking where the move stands", orMoved)
	if got := doorsOf(c.postsSent()); got != "stage,start,seal,flip,open,finish,finish" {
		t.Fatalf("doors %s", got)
	}
}

// A box that fails before open: run aborts, follows the move back and
// exits 3. What it says of the failure fits what it does next (finding 7
// of the branch review): never a sentence that tells the operator to run
// abort or stage again, since run is doing it. A target's failure is M-C8
// (it moves back), a sealer's OR72 then OR22, a staging round's OR73.
func TestMoveOfflineRunFailureBeforeOpenAborts(t *testing.T) {
	const landing = "  abort    uk could not start acme.shop.example.com: the release did not unpack. Moving it back to ie.\n"
	for _, c := range []struct {
		state, by string
		say       []string
	}{
		{"offline-staging", "", []string{"  abort    The last staging round failed: the staging bucket refused a write. acme.shop.example.com keeps serving and nothing went offline.\n"}},
		{"offline-stopping", "", []string{landing}},
		{"offline-sealing", "", []string{landing}},
		{"offline-sealed", "", []string{landing}},
		{"offline-landing", "", []string{landing}},
		{"offline-landed", "", []string{landing}},
		{"offline-sealing", "sealer", []string{"\nThe move could not finish a step: special file in the archive.\n", "  abort    Moving it back to ie.\n"}},
	} {
		t.Run(c.state+" "+c.by, func(t *testing.T) {
			f := &fakeOfflineConsole{sim: &offlineSim{failIn: c.state, failBy: c.by}}
			code, out := runOfflineRun(t, f, runSeams{}, "--to", "uk")
			if code != 3 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			got := doorsOf(f.postsSent())
			if !strings.HasSuffix(got, ",abort,finish") || strings.Contains(got, "open") {
				t.Fatalf("doors %s:\n%s", got, out)
			}
			wantLines(t, out, orBack)
			for _, say := range c.say {
				if !strings.Contains(out, say) {
					t.Errorf("no %q:\n%s", say, out)
				}
			}
			for _, advice := range []string{"Run carlos move offline abort", "Run carlos move offline stage", "for each item"} {
				if strings.Contains(out, advice) {
					t.Errorf("run said %q while it aborts by itself:\n%s", advice, out)
				}
			}
		})
	}
}

func TestMoveOfflineRunFailedProbeStops(t *testing.T) {
	c := &fakeOfflineConsole{sim: &offlineSim{}}
	code, out := runOfflineRun(t, c, runSeams{probe: func() int { return 503 }}, "--to", "uk")
	if code != 4 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	// The probe's two minutes are a wait on the target: it is nudged at
	// 30 s and again at 90 s, and nothing is aborted or finished.
	got := doorsOf(c.postsSent())
	if got != "stage,start,seal,flip,open,nudge,nudge" {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	wantLines(t, out,
		"06:12:50Z  waiting  no change for 30 s, woke the boxes",
		"check    https://acme.shop.example.com/ did not answer within 2 min",
		"acme.shop.example.com is open in uk but not finished. Check the site, then run:",
		"  carlos move offline finish --host acme.shop.example.com",
	)
}

func TestMoveOfflineRunResumeWrongIDWritesNothing(t *testing.T) {
	sim := &offlineSim{}
	sim.enter("offline-stopping")
	c := &fakeOfflineConsole{sim: sim}
	code, out := runOfflineRun(t, c, runSeams{}, "--resume", "mv_other")
	if code != 4 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if posts := c.postsSent(); len(posts) != 0 {
		t.Fatalf("posted %q", posts)
	}
	if out != "acme.shop.example.com's move is "+tMoveID+", not mv_other. Nothing was sent.\n" {
		t.Fatalf("output:\n%s", out)
	}
}

func TestMoveOfflineRunResumeCarriesOn(t *testing.T) {
	sim := &offlineSim{}
	sim.enter("offline-stopping")
	c := &fakeOfflineConsole{sim: sim}
	code, out := runOfflineRun(t, c, runSeams{}, "--resume", tMoveID)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "seal,flip,open,finish,finish" {
		t.Fatalf("doors %s", got)
	}
	if !strings.HasPrefix(out, orHeader+"\n") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestMoveOfflineRunRefusesAMoveInFlight(t *testing.T) {
	sim := &offlineSim{}
	sim.enter("offline-sealing")
	c := &fakeOfflineConsole{sim: sim}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 4 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if posts := c.postsSent(); len(posts) != 0 {
		t.Fatalf("posted %q", posts)
	}
	want := "acme.shop.example.com already has a move in flight (" + tMoveID + "). See where it is, then carry it on:\n" +
		"  carlos move offline status --host acme.shop.example.com\n" +
		"  carlos move offline run --host acme.shop.example.com --resume " + tMoveID + "\n"
	if out != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out, want)
	}
}

func TestMoveOfflineRunStallNudges(t *testing.T) {
	c := &fakeOfflineConsole{sim: &offlineSim{stallIn: "offline-stopping"}}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if n := c.posted("/nudge"); n != 1 {
		t.Fatalf("nudged %d times:\n%s", n, out)
	}
	wantLines(t, out, "waiting  no change for 30 s, woke the boxes", orMoved)
	for _, p := range c.postsSent() {
		if strings.HasPrefix(p, "/nudge") && p != `/nudge {"id":"`+tMoveID+`"}` {
			t.Errorf("nudge %q", p)
		}
	}
}

func TestMoveOfflineRunFirstStageRefused(t *testing.T) {
	const why = "another offline move is in flight. try again shortly"
	c := &fakeOfflineConsole{sim: &offlineSim{refuse: map[string]string{"stage": why}}}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 5 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage" {
		t.Fatalf("doors %s", got)
	}
	if out != "06:12:00Z  stage    sent, refused: "+why+"\n" {
		t.Fatalf("output:\n%s", out)
	}
}

func TestMoveOfflineRunOverTheOfflineLimit(t *testing.T) {
	c := &fakeOfflineConsole{sim: &offlineSim{holdIn: "offline-sealing"}}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk", "--max-offline", "20s")
	if code != 3 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage,start,seal,abort,finish" {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	wantLines(t, out, "limit    offline for 20 s, over the limit. Moving it back to ie.", orBack)
}

func TestMoveOfflineRunCtrlC(t *testing.T) {
	// The first Ctrl-C before open moves it back and follows through.
	c := &fakeOfflineConsole{sim: &offlineSim{holdIn: "offline-sealing"}}
	code, out := runOfflineRun(t, c, runSeams{ctrlC: func(poll int) bool { return poll == 5 }}, "--to", "uk")
	if code != 3 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); !strings.HasSuffix(got, ",abort,finish") {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	wantLines(t, out, "Moving acme.shop.example.com back to ie. Press Ctrl-C again to stop watching.", orBack)

	// The second stops watching: the move goes on, nothing more is sent.
	c = &fakeOfflineConsole{sim: &offlineSim{holdIn: "offline-sealing"}}
	code, out = runOfflineRun(t, c, runSeams{ctrlC: func(poll int) bool { return poll == 5 || poll == 6 }}, "--to", "uk")
	if code != 4 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	wantLines(t, out,
		"Stopped watching. The move is still running. To see where it is, run:",
		"  carlos move offline status --host acme.shop.example.com",
	)

	// After open a Ctrl-C undoes nothing.
	c = &fakeOfflineConsole{sim: &offlineSim{holdIn: "offline-open"}}
	code, out = runOfflineRun(t, c, runSeams{probe: func() int { return 0 }, ctrlC: func(poll int) bool { return poll == 14 }}, "--to", "uk")
	if code != 4 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); strings.Contains(got, "abort") || strings.Contains(got, "finish") {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	wantLines(t, out, "acme.shop.example.com is already served from uk, so the move is not undone. Stopped watching.")
}

func TestMoveOfflineRunLog(t *testing.T) {
	log := filepath.Join(t.TempDir(), "run.log")
	if err := os.WriteFile(log, []byte("earlier\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &fakeOfflineConsole{sim: &offlineSim{}}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk", "--log", log)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "earlier\n"+out {
		t.Fatalf("log:\n%s\nwant the output appended:\n%s", got, out)
	}

	// A log that cannot be opened: OR45, exit 1, nothing sent.
	c = &fakeOfflineConsole{sim: &offlineSim{}}
	code, out = runOfflineRun(t, c, runSeams{}, "--to", "uk", "--log", filepath.Join(t.TempDir(), "no", "such", "dir", "run.log"))
	if code != 1 || !strings.HasPrefix(out, "cannot write the log ") || len(c.requests()) != 0 {
		t.Fatalf("exit %d, %d requests:\n%s", code, len(c.requests()), out)
	}
}

func TestParseMoveArgsOfflineRun(t *testing.T) {
	for _, c := range []struct {
		args []string
		ok   bool
	}{
		{[]string{"offline", "run", "--host", oHost, "--to", "uk"}, true},
		{[]string{"offline", "run", "--host", oHost, "--resume", tMoveID}, true},
		{[]string{"offline", "run", "--host", oHost}, false},
		{[]string{"offline", "run", "--host", oHost, "--to", "uk", "--no-finish", "--max-offline", "20m", "--probe-path", "/up", "--log", "x"}, true},
		{[]string{"offline", "run", "--host", oHost, "--to", "uk", "--max-offline", "soon"}, false},
		{[]string{"offline", "seal", "--host", oHost, "--resume", tMoveID}, false},
	} {
		got, err := parseMoveArgs(c.args, &bytes.Buffer{})
		if (err == nil) != c.ok || (c.ok && got.offline != "run") {
			t.Errorf("parseMoveArgs(%q) = %+v, %v; want ok %v", c.args, got, err, c.ok)
		}
	}
	got, _ := parseMoveArgs([]string{"offline", "run", "--host", oHost, "--to", "uk", "--no-finish", "--max-offline", "20m", "--probe-path", "/up", "--log", "x"}, &bytes.Buffer{})
	if !got.noFinish || got.maxOffline != 20*time.Minute || got.probePath != "/up" || got.logPath != "x" {
		t.Errorf("parsed %+v", got)
	}
	var out bytes.Buffer
	_, _ = parseMoveArgs([]string{"offline", "run", "-h"}, &out)
	wantLines(t, out.String(),
		"carlos move offline run --host <host> --to <region> [--resume <move-id>] [--no-finish] [--max-offline <duration>] [--probe-path <path>] [--log <file>]",
	)
	for _, usage := range []string{
		"carry on the move with this id from wherever it stands",
		"stop once the instance is served from the new region, before the old region is cleaned up",
		"when to move the instance back if it is still offline (default 15m)",
		"the path run checks after the instance opens (default /)",
		"also write each step to this file",
	} {
		if !strings.Contains(out.String(), usage) {
			t.Errorf("help lacks %q:\n%s", usage, out.String())
		}
	}
	if strings.Contains(out.String(), "(default 15m0s)") {
		t.Errorf("help says the default twice:\n%s", out.String())
	}
}

func TestMoveOfflineRunNoFinish(t *testing.T) {
	c := &fakeOfflineConsole{sim: &offlineSim{}}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk", "--no-finish")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage,start,seal,flip,open" {
		t.Fatalf("doors %s", got)
	}
	wantLines(t, out, oServed)
}

// runOfflineStatusAt is `carlos move offline status` against c with the
// wall clock stopped at now.
func runOfflineStatusAt(t *testing.T, c *fakeOfflineConsole, now time.Time) (int, string) {
	t.Helper()
	ts := httptest.NewServer(c)
	t.Cleanup(ts.Close)
	var out bytes.Buffer
	deps := moveDeps{
		session: func(string) (*apiSession, error) {
			return &apiSession{c: newConsoleClient(ts.URL, "cli-token"), console: ts.URL, address: "op@keymail.dev"}, nil
		},
		euid: func() int { return 1000 },
		poll: time.Millisecond,
		now:  func() time.Time { return now },
	}
	code := moveMain(context.Background(), []string{"offline", "status", "--host", oHost, "--account", "bab", "--app", "shop"}, &out, deps)
	return code, out.String()
}

// Task 6's acceptance: the state first, then the move's id, how long it has
// been offline (requested_at) and how long in this step (updated_at).
func TestMoveOfflineStatusLeadsWithTheState(t *testing.T) {
	now := time.Date(2026, 11, 15, 6, 15, 56, 0, time.UTC)
	const waiting = "the sealer has not reported the copy yet"
	c := &fakeOfflineConsole{gets: []frame{offView("offline-sealing", frame{
		"requested_at": now.Add(-192 * time.Second).Unix(), "updated_at": now.Add(-41 * time.Second).Unix(),
		"waiting": waiting, "can_abort": true,
		"items": []frame{{"id": "db", "owner": "seal", "status": "ok"}},
	})}}
	code, out := runOfflineStatusAt(t, c, now)
	want := "Copying\n" +
		"  move        " + tMoveID + ", ie to uk\n" +
		"  offline     3 min 12 s, since 06:12:44Z\n" +
		"  this step   41 s\n" +
		"  waiting     " + waiting + "\n" +
		"  forward     carlos move offline flip --host acme.shop.example.com, when ready\n" +
		"  back        carlos move offline abort --host acme.shop.example.com\n" +
		"Item db is ok.\n"
	if code != 0 || out != want {
		t.Fatalf("exit %d, output:\n%s\nwant:\n%s", code, out, want)
	}

	// Staging is not offline: no offline row, the step's time still shown.
	c = &fakeOfflineConsole{gets: []frame{stageView(200, 0, "", frame{
		"requested_at": now.Add(-time.Hour).Unix(), "updated_at": now.Add(-90 * time.Second).Unix()})}}
	_, out = runOfflineStatusAt(t, c, now)
	if !strings.HasPrefix(out, "Staging\n  move        "+tMoveID+", ie to uk\n  this step   1 min 30 s\n") || strings.Contains(out, "  offline ") {
		t.Fatalf("staging:\n%s", out)
	}

	// Once open, offline is the time until it opened.
	c = &fakeOfflineConsole{gets: []frame{offView("offline-open", frame{
		"requested_at": now.Add(-10 * time.Minute).Unix(), "opened_at": now.Add(-10*time.Minute + 78*time.Second).Unix(),
		"updated_at": now.Add(-5 * time.Second).Unix(), "next": "finish"})}}
	_, out = runOfflineStatusAt(t, c, now)
	want = "Open\n  move        " + tMoveID + ", ie to uk\n  offline     1 min 18 s, since 06:05:56Z\n  this step   5 s\n" +
		"  forward     carlos move offline finish --host acme.shop.example.com\n"
	if out != want {
		t.Fatalf("open:\n%s\nwant:\n%s", out, want)
	}

	// Finishing, offline is the time until the app first answered, once the
	// console knows it, rounded up as the move's last line rounds it.
	c = &fakeOfflineConsole{gets: []frame{offView("offline-finishing", frame{
		"requested_at": now.Add(-10 * time.Minute).Unix(), "opened_at": now.Add(-10*time.Minute + 78*time.Second).Unix(), "offline_s": 147.4,
		"updated_at": now.Add(-5 * time.Second).Unix(), "next": "finish"})}}
	_, out = runOfflineStatusAt(t, c, now)
	if !strings.Contains(out, "\n  offline     2 min 28 s, since 06:05:56Z\n") {
		t.Fatalf("finishing:\n%s", out)
	}

	// Each state's first line (OR30 to OR38).
	for state, name := range map[string]string{
		"offline-staging": "Staging", "offline-stopping": "Stopping", "offline-sealing": "Copying", "offline-sealed": "Copied",
		"offline-landing": "Starting in uk", "offline-open": "Open",
		"offline-finishing": "Finishing", "offline-reverting": "Moving back",
	} {
		c = &fakeOfflineConsole{gets: []frame{offView(state, nil)}}
		if _, out := runOfflineStatusAt(t, c, now); !strings.HasPrefix(out, name+"\n") {
			t.Errorf("%s: first line of:\n%s", state, out)
		}
	}
	// Landed leads with what it is ready for (finding 8 of the branch
	// review): "Ready to open" only when next is open; while the console
	// still checks the landing, "Checking the copy" (OR74); a landing a
	// box failed, "Copy failed" (OR75).
	for name, extra := range map[string]frame{
		"Ready to open":     {"next": "open", "can_abort": true},
		"Checking the copy": {"waiting": "the target has not reported the landing yet", "can_abort": true},
		"Copy failed": {"failed": true, "can_abort": true, "reports": []frame{{"box": "uk-box", "role": "target", "phase": "failed", "fresh": true,
			"items": frame{"db": frame{"ok": false, "reason": "the database does not match the seal"}}}}},
	} {
		c = &fakeOfflineConsole{gets: []frame{offView("offline-landed", extra)}}
		if _, out := runOfflineStatusAt(t, c, now); !strings.HasPrefix(out, name+"\n") {
			t.Errorf("landed, %s: first line of:\n%s", name, out)
		}
	}
}

// TestMoveOfflineRunBindsTheMoveItsStageMade: the run is bound to the move
// its stage's reply names, so a move someone else staged before the run's
// next read is another move: exit 4, nothing sent for it.
func TestMoveOfflineRunBindsTheMoveItsStageMade(t *testing.T) {
	theirs := offView("offline-staging", frame{"id": "mv_theirs", "staged_at": 5})
	c := &fakeOfflineConsole{
		moveID: "mv_theirs", // the record's move, which the doors check ids against
		gets:   []frame{{"host": oHost, "state": "none"}, theirs},
		posts:  map[string][]offPost{"/stage": {{202, offView("offline-staging", frame{"staged_at": 4, "new": true})}}},
	}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 4 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage" {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	wantLines(t, out, "acme.shop.example.com now has a different move (mv_theirs). This run sent nothing for that move and stopped.")
}

// TestMoveOfflineRunStagedByHandBeforeItsStage: a second operator stages
// between the run's first status read and its stage. The run's stage is
// create-only, so the door refuses it and their move is left as they made
// it: exit 5, the console's sentence, nothing more sent.
func TestMoveOfflineRunStagedByHandBeforeItsStage(t *testing.T) {
	var theirs offlineSim
	sim := &offlineSim{beforePost: func(s *offlineSim, verb string) {
		if verb == "stage" && s.recordID() == "" {
			s.enter("offline-staging")
			s.stagedAt = 7
			s.beforePost = nil
			theirs = *s
		}
	}}
	c := &fakeOfflineConsole{sim: sim}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 5 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage" {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	if out != "06:12:00Z  stage    sent, refused: a move to uk is already offline-staging\n" {
		t.Fatalf("output:\n%s", out)
	}
	if sim.state != theirs.state || sim.stagedAt != theirs.stagedAt || sim.updated != theirs.updated {
		t.Fatalf("their move changed: %+v, was %+v", *sim, theirs)
	}
}

// TestMoveOfflineRunLostFirstStageReply: the first stage committed and its
// reply was lost. The next read shows a move, which the run cannot tell is
// its own: it stops (exit 4) with OR27 and the two commands, and sends
// nothing more.
func TestMoveOfflineRunLostFirstStageReply(t *testing.T) {
	c := &fakeOfflineConsole{sim: &offlineSim{drop: "stage"}}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 4 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage" {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	want := "06:12:00Z  stage    sent, no answer, checking where the move stands\n" +
		"acme.shop.example.com already has a move in flight (" + tMoveID + "). See where it is, then carry it on:\n" +
		"  carlos move offline status --host acme.shop.example.com\n" +
		"  carlos move offline run --host acme.shop.example.com --resume " + tMoveID + "\n"
	if out != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out, want)
	}
}

// TestMoveOfflineRunCtrlCDuringStatusRead (finding 2): a Ctrl-C that lands
// while the read is on the wire, and that read says landed with next open:
// the run aborts, and open is never sent.
func TestMoveOfflineRunCtrlCDuringStatusRead(t *testing.T) {
	var press func()
	sim := &offlineSim{onGet: func(s *offlineSim) {
		if s.state == "offline-landed" {
			s.onGet = nil
			press()
		}
	}}
	c := &fakeOfflineConsole{sim: sim}
	code, out := runOfflineRun(t, c, runSeams{press: &press}, "--to", "uk")
	if code != 3 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage,start,seal,flip,abort,finish" {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	wantLines(t, out, "Moving acme.shop.example.com back to ie. Press Ctrl-C again to stop watching.", orBack)
}

// TestMoveOfflineRunCtrlCDuringRateLimit (finding 2): a Ctrl-C as the rate
// limit answers. On a POST: no door took it, so nothing was written, and
// it is not sent again; the first Ctrl-C aborts. On the first status read,
// a Ctrl-C as the limit answers ends the run: nothing was sent at all.
func TestMoveOfflineRunCtrlCDuringRateLimit(t *testing.T) {
	var press func()
	sim := &offlineSim{limit: map[string]int{"seal": 1}, onLimit: func() { press() }}
	c := &fakeOfflineConsole{sim: sim}
	code, out := runOfflineRun(t, c, runSeams{press: &press}, "--to", "uk")
	if code != 3 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if n := c.posted("/seal"); n != 0 {
		t.Fatalf("a door took %d seals:\n%s", n, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage,start,seal,abort,finish" {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	wantLines(t, out, "Moving acme.shop.example.com back to ie. Press Ctrl-C again to stop watching.", orBack)

	sim = &offlineSim{limitGets: 1, onLimit: func() { press() }}
	c = &fakeOfflineConsole{sim: sim}
	code, out = runOfflineRun(t, c, runSeams{press: &press}, "--to", "uk")
	if code != 4 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if posts := c.postsSent(); len(posts) != 0 {
		t.Fatalf("posted %q", posts)
	}
	if out != "Stopped. Nothing was sent.\n" {
		t.Fatalf("output:\n%s", out)
	}
}

// TestMoveOfflineRunCtrlCAfterUncertainOpen (finding 3): an open whose
// reply was lost, then Ctrl-C. Nothing is undone (it may have committed),
// and the run does not say the instance is served (it may not have): OR29
// and the status command.
func TestMoveOfflineRunCtrlCAfterUncertainOpen(t *testing.T) {
	var press func()
	c := &fakeOfflineConsole{sim: &offlineSim{drop: "open", onDrop: func() { press() }}}
	code, out := runOfflineRun(t, c, runSeams{press: &press}, "--to", "uk")
	if code != 4 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage,start,seal,flip,open" {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	wantLines(t, out,
		"open     sent, no answer, checking where the move stands",
		"Stopped watching. The move is still running. To see where it is, run:",
		"  carlos move offline status --host acme.shop.example.com",
	)
	if strings.Contains(out, "already served") {
		t.Fatalf("said served after an open with no answer:\n%s", out)
	}
}

// brokenTerm is a terminal that has gone away: every write fails.
type brokenTerm struct{ writes int }

func (b *brokenTerm) Write([]byte) (int, error) {
	b.writes++
	return 0, errors.New("write /dev/stdout: broken pipe")
}

// TestMoveOfflineRunLogStandsAlone (finding 4): the --log file is written
// on its own. A terminal that fails every write (a dropped session) never
// starves the log, and a log that fails mid-run never stops the move: OR45
// once on standard error, and the run carries on to the end.
func TestMoveOfflineRunLogStandsAlone(t *testing.T) {
	log := filepath.Join(t.TempDir(), "run.log")
	term := &brokenTerm{}
	c := &fakeOfflineConsole{sim: &offlineSim{}}
	code, _ := runOfflineRun(t, c, runSeams{term: term}, "--to", "uk", "--log", log)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if term.writes == 0 {
		t.Fatal("nothing was written to the terminal")
	}
	wantLines(t, string(got), "06:12:00Z  stage    sent, accepted", orHeader, "06:12:18Z  check    https://acme.shop.example.com/ answered 200", orMoved)

	// A log whose writes fail once the run is under way (a full disk).
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("no /dev/full to fail the log's writes with")
	}
	var stderr bytes.Buffer
	c = &fakeOfflineConsole{sim: &offlineSim{}}
	code, out := runOfflineRun(t, c, runSeams{stderr: &stderr}, "--to", "uk", "--log", "/dev/full")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	wantLines(t, out, orMoved)
	if want := "cannot write the log /dev/full: write /dev/full: no space left on device\n"; stderr.String() != want {
		t.Fatalf("standard error:\n%s\nwant OR45 once:\n%s", stderr.String(), want)
	}
	if got := doorsOf(c.postsSent()); got != "stage,start,seal,flip,open,finish,finish" {
		t.Fatalf("doors %s", got)
	}
}

// TestMoveOfflineRunStatusRefusedForGood (finding 6): once the move is
// under way, a status read the console refuses for good (a token it no
// longer lets in, a host it does not know) ends the run with exit 1: the
// console's own sentence, then OR29 and the status command. Nothing is
// sent after it.
func TestMoveOfflineRunStatusRefusedForGood(t *testing.T) {
	for _, c := range []struct {
		name string
		code int
		body frame
		say  string
	}{
		{"token revoked", http.StatusUnauthorized, frame{"error": "this token is no longer valid. run carlos auth login"}, "this token is no longer valid. run carlos auth login"},
		{"not allowed", http.StatusForbidden, frame{"error": "operators only"}, "operators only"},
		{"host unknown", http.StatusNotFound, frame{}, "Not found. Check --account and --app, and that you are a member of the instance's account."},
	} {
		t.Run(c.name, func(t *testing.T) {
			sim := &offlineSim{holdIn: "offline-sealing", getFault: func(s *offlineSim) (int, frame, bool) {
				return c.code, c.body, s.state == "offline-sealing"
			}}
			f := &fakeOfflineConsole{sim: sim}
			code, out := runOfflineRun(t, f, runSeams{}, "--to", "uk")
			if code != 1 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			if got := doorsOf(f.postsSent()); got != "stage,start,seal" {
				t.Fatalf("doors %s:\n%s", got, out)
			}
			if !strings.HasSuffix(out, c.say+"\n"+
				"Stopped watching. The move is still running. To see where it is, run:\n"+
				"  carlos move offline status --host acme.shop.example.com\n") {
				t.Fatalf("output:\n%s", out)
			}
		})
	}
}

// TestMoveOfflineRunStatusOutageNotice (finding 6): failures that may pass
// (no answer, a 5xx, a 429) are ridden out silently, but after 2 minutes
// without a status run says so once, with the status command, and goes on.
func TestMoveOfflineRunStatusOutageNotice(t *testing.T) {
	failures := 0
	sim := &offlineSim{getFault: func(s *offlineSim) (int, frame, bool) {
		if s.state == "offline-stopping" && failures < 70 {
			failures++
			if failures%2 == 0 {
				return http.StatusTooManyRequests, frame{"error": "too many requests"}, true
			}
			return http.StatusBadGateway, frame{"error": "could not read the instance"}, true
		}
		return 0, nil, false
	}}
	c := &fakeOfflineConsole{sim: sim}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	notice := "No status from the console for 2 min. run keeps asking. To see where the move is, run:\n" +
		"  carlos move offline status --host acme.shop.example.com\n"
	if strings.Count(out, notice) != 1 {
		t.Fatalf("want the notice once:\n%s", out)
	}
	wantLines(t, out, orMoved)
	if strings.Contains(out, "could not read the instance") {
		t.Fatalf("a passing failure was said:\n%s", out)
	}
}

// TestMoveOfflineRunStagingCaps (finding 9): five answered rounds over
// 1 MiB end staging with OR23, which says each copied over 1 MB; restages
// that come to nothing (here the console refuses each one) are bounded on
// their own and end with OR76. Both abandon the stage: exit 3, the
// instance never went offline.
func TestMoveOfflineRunStagingCaps(t *testing.T) {
	c := &fakeOfflineConsole{sim: &offlineSim{round: 2 << 20}}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 3 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage,stage,stage,stage,stage,abort,finish" {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	wantLines(t, out, "limit    Stopped staging after 5 rounds: each still copied over 1 MB. acme.shop.example.com keeps serving and nothing went offline.")

	sim := &offlineSim{round: 2 << 20}
	sim.beforePost = func(s *offlineSim, verb string) {
		if verb == "stage" && s.recordID() != "" {
			s.refuse = map[string]string{"stage": "the target publishes another data bucket"}
		}
		if verb == "abort" {
			s.refuse = nil
		}
	}
	c = &fakeOfflineConsole{sim: sim}
	code, out = runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 3 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage,"+strings.Repeat("stage,", 11)+"abort,finish" {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	wantLines(t, out, "limit    Stopped staging after 10 tries without starting a round. acme.shop.example.com keeps serving and nothing went offline.")
	if strings.Contains(out, "each still copied over 1 MB") {
		t.Fatalf("said OR23 for refused restages:\n%s", out)
	}
}

// TestRunStatusClasses is the one status classifier's table (Astra branch
// review round 2, R2-3; invariant B: a status failure that won't pass
// stops run), as run meets it: every reply comes off a real HTTP exchange
// through the run's own wire (runWire over roundTrip) into
// offlinerun.ClassifyStatus, decoding as the run does. Network errors, 5xx
// and 429 pass; everything else, every redirect, every other 4xx (a body
// that does not read included) and a 200 that is not a status view, is
// refused for good.
func TestRunStatusClasses(t *testing.T) {
	view := `{"host":"` + oHost + `","state":"offline-sealing","id":"` + tMoveID + `"}`
	for _, c := range []struct {
		name      string
		serve     func(w http.ResponseWriter)
		want      offlinerun.StatusClass
		failed    bool // roundTrip marks the reply failed (its body did not read, or is not JSON)
		wantFirst string
	}{
		{"200 view", func(w http.ResponseWriter) { w.WriteHeader(200); io.WriteString(w, view) }, offlinerun.StatusAnswered, false, ""},
		{"no response", nil, offlinerun.StatusPasses, false, ""},
		{"500", func(w http.ResponseWriter) { w.WriteHeader(500) }, offlinerun.StatusPasses, false, ""},
		{"502 with a sentence", func(w http.ResponseWriter) {
			w.WriteHeader(502)
			io.WriteString(w, `{"error":"could not read the instance"}`)
		}, offlinerun.StatusPasses, false, ""},
		{"503", func(w http.ResponseWriter) { w.WriteHeader(503) }, offlinerun.StatusPasses, false, ""},
		{"429", func(w http.ResponseWriter) { w.WriteHeader(429); io.WriteString(w, `{"error":"slow down"}`) }, offlinerun.StatusLimited, false, ""},
		{"200 cut short", func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "500")
			w.WriteHeader(200)
			io.WriteString(w, view[:20])
		}, offlinerun.StatusPasses, true, ""},
		{"200 not a view", func(w http.ResponseWriter) { w.WriteHeader(200); io.WriteString(w, "<html>") }, offlinerun.StatusRefused, true, "The console's answer could not be read."},
		{"200 next is a number", func(w http.ResponseWriter) {
			w.WriteHeader(200)
			io.WriteString(w, `{"host":"`+oHost+`","state":"offline-landed","id":"`+tMoveID+`","next":123}`)
		}, offlinerun.StatusRefused, false, "The console's answer could not be read."},
		{"200 a view Decide reads, not one run's lines do", func(w http.ResponseWriter) {
			w.WriteHeader(200)
			io.WriteString(w, `{"host":"`+oHost+`","state":"offline-landed","id":"`+tMoveID+`","boxes":7}`)
		}, offlinerun.StatusRefused, false, "The console's answer could not be read."},
		{"204", func(w http.ResponseWriter) { w.WriteHeader(204) }, offlinerun.StatusRefused, true, "The console's answer could not be read."},
		{"301 the console moved", func(w http.ResponseWriter) {
			w.Header().Set("Location", "https://console.example.net/api/cli/x")
			w.WriteHeader(301)
		}, offlinerun.StatusRefused, false, ""},
		{"302 to /login", func(w http.ResponseWriter) { w.Header().Set("Location", "/login"); w.WriteHeader(302) }, offlinerun.StatusRefused, false, "The console answered 302 and gave no reason."},
		{"307", func(w http.ResponseWriter) { w.Header().Set("Location", "/elsewhere"); w.WriteHeader(307) }, offlinerun.StatusRefused, false, "The console answered 307 and gave no reason."},
		{"400", func(w http.ResponseWriter) { w.WriteHeader(400); io.WriteString(w, `{"error":"bad request"}`) }, offlinerun.StatusRefused, false, "bad request"},
		{"401", func(w http.ResponseWriter) { w.WriteHeader(401); io.WriteString(w, `{"error":"sign in again"}`) }, offlinerun.StatusRefused, false, "sign in again"},
		{"401 cut short", func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "500")
			w.WriteHeader(401)
			io.WriteString(w, `{"error":"sign`)
		}, offlinerun.StatusRefused, true, "The console answered 401 and gave no reason."},
		{"403", func(w http.ResponseWriter) { w.WriteHeader(403) }, offlinerun.StatusRefused, false, "The console answered 403 and gave no reason."},
		{"404", func(w http.ResponseWriter) { w.WriteHeader(404) }, offlinerun.StatusRefused, false, "Not found. Check --account and --app, and that you are a member of the instance's account."},
		{"409", func(w http.ResponseWriter) { w.WriteHeader(409); io.WriteString(w, `{"error":"no"}`) }, offlinerun.StatusRefused, false, "no"},
		{"410", func(w http.ResponseWriter) { w.WriteHeader(410) }, offlinerun.StatusRefused, false, "The console answered 410 and gave no reason."},
		{"418", func(w http.ResponseWriter) { w.WriteHeader(418) }, offlinerun.StatusRefused, false, "The console answered 418 and gave no reason."},
	} {
		t.Run(c.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if c.serve == nil {
					hj, _ := w.(http.Hijacker)
					conn, _, _ := hj.Hijack()
					conn.Close()
					return
				}
				c.serve(w)
			}))
			defer ts.Close()
			var out bytes.Buffer
			m := &mover{sess: &apiSession{c: newConsoleClient(ts.URL, "t")}, out: &out, host: oHost, path: "/api/cli/x"}
			wire := &runWire{m: m}
			x := wire.Do(context.Background(), http.MethodGet, "", nil)
			r := wire.get
			if got, _ := offlinerun.ClassifyStatus(x, &offlineView{}); got != c.want {
				t.Fatalf("class %d, want %d (reply %+v)", got, c.want, r)
			}
			if c.failed != (r.failed && r.status != 0) {
				t.Fatalf("reply failed %v (status %d), the case wants %v", r.failed, r.status, c.failed)
			}
			if c.want != offlinerun.StatusRefused {
				return
			}
			sayStatusRefused(m, r)
			first, _, _ := strings.Cut(out.String(), "\n")
			if c.wantFirst != "" && first != c.wantFirst {
				t.Fatalf("said %q, want %q", first, c.wantFirst)
			}
			if first == "" || strings.Contains(out.String(), moveUnreachable) {
				t.Fatalf("said %q", out.String())
			}
		})
	}
}

// TestMoveOfflineRunStatusRefusedMidRun: the classes that used to poll for
// ever (R2-3), mid-run: a 302 to /login and a 401 whose body is cut short
// end the run with exit 1, OR29 and the status command, nothing posted.
func TestMoveOfflineRunStatusRefusedMidRun(t *testing.T) {
	for _, c := range []struct {
		name  string
		serve func(w http.ResponseWriter)
		say   string
	}{
		{"302 to /login", func(w http.ResponseWriter) { w.Header().Set("Location", "/login"); w.WriteHeader(302) }, "The console answered 302 and gave no reason."},
		{"401 cut short", func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "500")
			w.WriteHeader(401)
			io.WriteString(w, `{"error":"sign`)
		}, "The console answered 401 and gave no reason."},
	} {
		t.Run(c.name, func(t *testing.T) {
			sim := &offlineSim{holdIn: "offline-sealing"}
			sim.getRaw = func(s *offlineSim, w http.ResponseWriter) bool {
				if s.state != "offline-sealing" {
					return false
				}
				c.serve(w)
				return true
			}
			f := &fakeOfflineConsole{sim: sim}
			code, out := runOfflineRun(t, f, runSeams{}, "--to", "uk")
			if code != 1 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			if got := doorsOf(f.postsSent()); got != "stage,start,seal" {
				t.Fatalf("doors %s:\n%s", got, out)
			}
			if !strings.HasSuffix(out, c.say+"\n"+
				"Stopped watching. The move is still running. To see where it is, run:\n"+
				"  carlos move offline status --host acme.shop.example.com\n") {
				t.Fatalf("output:\n%s", out)
			}
		})
	}
}

// pressingTerm is a terminal that presses Ctrl-C while a write holding
// `at` is under way (once): the operator's key landing as run writes.
type pressingTerm struct {
	bytes.Buffer
	at    string
	press *func()
	done  bool
}

func (p *pressingTerm) Write(b []byte) (int, error) {
	if !p.done && strings.Contains(string(b), p.at) {
		p.done = true
		(*p.press)()
	}
	return p.Buffer.Write(b)
}

// The dispatch gate's boundaries as the CLI meets them (Astra branch
// review round 2, R2-1/R2-2; the gate is offlinerun.Runner.dispatch).
// Invariant: a pending pre-open interrupt prevents forward mutation, and
// the first pre-open interrupt on a bound move follows abort through
// completion.
func TestMoveOfflineRunGateBoundaries(t *testing.T) {
	t.Run("before output: during the stage round's line", func(t *testing.T) {
		var press func()
		term := &pressingTerm{at: "1204 of 1204 objects", press: &press}
		c := &fakeOfflineConsole{sim: &offlineSim{}}
		code, _ := runOfflineRun(t, c, runSeams{press: &press, term: term}, "--to", "uk")
		out := term.String()
		if code != 3 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		if got := doorsOf(c.postsSent()); got != "stage,abort,finish" {
			t.Fatalf("doors %s:\n%s", got, out)
		}
	})
	t.Run("after output: during open's own step line", func(t *testing.T) {
		var press func()
		term := &pressingTerm{at: "  open     ", press: &press}
		c := &fakeOfflineConsole{sim: &offlineSim{}}
		code, _ := runOfflineRun(t, c, runSeams{press: &press, term: term}, "--to", "uk")
		out := term.String()
		if code != 3 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		if got := doorsOf(c.postsSent()); got != "stage,start,seal,flip,abort,finish" {
			t.Fatalf("doors %s:\n%s", got, out)
		}
		// The withdrawn open was never said to be sent.
		if strings.Contains(out, "open     sent") {
			t.Fatalf("said open was sent:\n%s", out)
		}
		wantLines(t, out, "Moving acme.shop.example.com back to ie. Press Ctrl-C again to stop watching.", orBack)
	})
	t.Run("first read of a resumed run", func(t *testing.T) {
		var press func()
		sim := &offlineSim{}
		sim.enter("offline-landed")
		sim.onGet = func(s *offlineSim) {
			s.onGet = nil
			press() // the read is on the wire: it is cut short
		}
		c := &fakeOfflineConsole{sim: sim}
		code, out := runOfflineRun(t, c, runSeams{press: &press}, "--resume", tMoveID)
		if code != 3 {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		if got := doorsOf(c.postsSent()); got != "abort,finish" {
			t.Fatalf("doors %s:\n%s", got, out)
		}
		wantLines(t, out, "Moving acme.shop.example.com back to ie. Press Ctrl-C again to stop watching.", orBack)
	})
}

// TestRunDoorsWireIsSingleShot (invariant A, by construction, on the CLI's
// side): `carlos move offline run` reaches the console through one
// function, runWire.Do, which makes one roundTrip and has no loop; and
// roundTrip makes one HTTP request and has no loop. move_offline_run.go
// names no HTTP method but GET (the wire telling a read from a POST, and
// the probe of the instance), calls none of the mover's own
// retrying or waiting helpers, calls no door (only the Runner's gate
// does, in offlinerun: TestGateIsTheOnlyWayToPost) and waits nowhere: its
// one loop is the Ctrl-C source's. So a request the run makes was decided
// by the Runner's loop from a fresh view, every time. A retry or a wait
// added on this side fails here.
func TestRunDoorsWireIsSingleShot(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*ast.File{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = f
	}
	recv := func(fn *ast.FuncDecl) string {
		if fn.Recv == nil || len(fn.Recv.List) == 0 {
			return ""
		}
		if st, ok := fn.Recv.List[0].Type.(*ast.StarExpr); ok {
			if id, ok := st.X.(*ast.Ident); ok {
				return id.Name
			}
		}
		return ""
	}
	loop := func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			return true
		case *ast.BranchStmt:
			return n.Tok == token.GOTO
		}
		return false
	}
	roundTrips, httpDos := map[string]int{}, 0
	for name, f := range files {
		run := name == "move_offline_run.go"
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			where := recv(fn) + "." + fn.Name.Name
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if n == nil {
					return true
				}
				if loop(n) && ((run && where != ".ctrlC") || where == "mover.roundTrip") {
					t.Errorf("%s: %s has a loop", name, where)
				}
				switch n := n.(type) {
				case *ast.SelectStmt:
					if run && where != ".ctrlC" {
						t.Errorf("%s: %s selects: the run waits only in the Runner's loop", name, where)
					}
				case *ast.SelectorExpr:
					if id, ok := n.X.(*ast.Ident); run && ok && id.Name == "http" && strings.HasPrefix(n.Sel.Name, "Method") &&
						(n.Sel.Name != "MethodGet" || (where != "runWire.Do" && where != ".probeOnce")) {
						t.Errorf("%s: %s names http.%s: the doors choose what is sent", name, where, n.Sel.Name)
					}
				case *ast.CallExpr:
					sel, ok := n.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					if where == "mover.roundTrip" && sel.Sel.Name == "Do" {
						httpDos++
					}
					if !run {
						return true
					}
					switch sel.Sel.Name {
					case "roundTrip":
						roundTrips[where]++
					case "Post", "Nudge", "Status", "Do":
						if where == ".probeOnce" && sel.Sel.Name == "Do" {
							break // the probe's one GET of the instance, not a door
						}
						t.Errorf("%s: %s calls .%s: only the Runner's gate and the doors may", name, where, sel.Sel.Name)
					case "sleep", "interval", "get", "getReply", "send", "mutate", "poll", "post", "follow", "readFlat", "readDetail":
						t.Errorf("%s: %s calls the mover's .%s, which waits or sends again", name, where, sel.Sel.Name)
					case "Sleep", "After", "NewTimer", "NewTicker", "Tick", "AfterFunc":
						if id, ok := sel.X.(*ast.Ident); ok && id.Name == "time" {
							t.Errorf("%s: %s calls time.%s", name, where, sel.Sel.Name)
						}
					}
				case *ast.Ident:
					if n.Name == "runWire" && !run {
						t.Errorf("%s reaches runWire", name)
					}
				}
				return true
			})
		}
	}
	if len(roundTrips) != 1 || roundTrips["runWire.Do"] != 1 {
		t.Errorf("roundTrip is called in %v, want once in runWire.Do", roundTrips)
	}
	if httpDos != 1 {
		t.Errorf("roundTrip makes %d HTTP requests, want one", httpDos)
	}
}

// TestMoveOfflineRunLimitedPostGoesBackThroughTheGate is round 3's P1 as
// the CLI meets it: the rate limit answers open, and a Ctrl-C lands with
// the back-off's end. The open is not sent again; the run aborts. With no
// Ctrl-C, the open goes out again only after the back-off and a fresh
// status read.
func TestMoveOfflineRunLimitedPostGoesBackThroughTheGate(t *testing.T) {
	var press func()
	limited := false
	sim := &offlineSim{limit: map[string]int{"open": 1}, onLimit: func() { limited = true }}
	c := &fakeOfflineConsole{sim: sim}
	code, out := runOfflineRun(t, c, runSeams{press: &press, ctrlC: func(int) bool {
		if limited {
			limited = false
			return true // during the back-off after the limited open
		}
		return false
	}}, "--to", "uk")
	if code != 3 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage,start,seal,flip,open,abort,finish" {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	if n := c.posted("/open"); n != 0 {
		t.Fatalf("a door took %d opens:\n%s", n, out)
	}
	wantLines(t, out,
		"open     sent, refused: too many requests",
		"The console is limiting requests. Checking every 10 seconds.",
		"Moving acme.shop.example.com back to ie. Press Ctrl-C again to stop watching.", orBack)

	// No Ctrl-C: each limited POST is followed by a status read before
	// the door is posted again.
	c = &fakeOfflineConsole{sim: &offlineSim{limit: map[string]int{"seal": 2, "open": 1}}}
	code, out = runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage,start,seal,seal,seal,flip,open,open,finish,finish" {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	last := ""
	for _, r := range c.requests() {
		method, rest, _ := strings.Cut(r, " ")
		door, _, _ := strings.Cut(rest, " ")
		if method == "POST" && strings.HasPrefix(last, "POST "+door+" ") && (strings.HasSuffix(door, "/seal") || strings.HasSuffix(door, "/open")) {
			t.Fatalf("%s was posted twice with no status read between:\n%s", door, strings.Join(c.requests(), "\n"))
		}
		last = r
	}
	if strings.Count(out, "The console is limiting requests. Checking every 10 seconds.") != 1 {
		t.Fatalf("want the limit said once:\n%s", out)
	}
	wantLines(t, out, orMoved)
}

// TestMoveOfflineRunStatusNotAView is round 3's P2 2 as the CLI meets it: a
// 200 whose JSON is not a status view ("next" a number, which the mover's
// own reading of a reply lets through) is refused for good by the one
// classifier: exit 1 on the first read, nothing sent; exit 1 mid-run with
// OR29 and the status command, nothing more sent.
func TestMoveOfflineRunStatusNotAView(t *testing.T) {
	bad := func(w http.ResponseWriter) {
		w.WriteHeader(200)
		io.WriteString(w, `{"host":"`+oHost+`","state":"offline-landed","id":"`+tMoveID+`","next":123}`)
	}
	sim := &offlineSim{getRaw: func(_ *offlineSim, w http.ResponseWriter) bool { bad(w); return true }}
	c := &fakeOfflineConsole{sim: sim}
	code, out := runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 1 || len(c.postsSent()) != 0 || out != "The console's answer could not be read.\n" {
		t.Fatalf("first read: exit %d, posts %q:\n%s", code, c.postsSent(), out)
	}
	if n := len(c.requests()); n != 1 {
		t.Fatalf("first read: %d requests, want one", n)
	}

	sim = &offlineSim{holdIn: "offline-sealing"}
	sim.getRaw = func(s *offlineSim, w http.ResponseWriter) bool {
		if s.state != "offline-sealing" {
			return false
		}
		bad(w)
		return true
	}
	c = &fakeOfflineConsole{sim: sim}
	code, out = runOfflineRun(t, c, runSeams{}, "--to", "uk")
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := doorsOf(c.postsSent()); got != "stage,start,seal" {
		t.Fatalf("doors %s:\n%s", got, out)
	}
	if !strings.HasSuffix(out, "The console's answer could not be read.\n"+
		"Stopped watching. The move is still running. To see where it is, run:\n"+
		"  carlos move offline status --host acme.shop.example.com\n") {
		t.Fatalf("output:\n%s", out)
	}
}

// TestMoveOfflineRunCtrlCPromisesOnlyWhatItCanDo is round 3's P2 3 as the
// CLI meets it. A Ctrl-C cuts the first read of a resumed run short; by
// the next read someone else has opened the move, or the host has another
// move. OR28 ("Moving ... back") is not said for either: the opened move
// is said to be served and the run stops watching; the other move ends the
// run on its own sentence. Nothing is posted.
func TestMoveOfflineRunCtrlCPromisesOnlyWhatItCanDo(t *testing.T) {
	const or28 = "back to ie. Press Ctrl-C again to stop watching."
	t.Run("opened by someone else", func(t *testing.T) {
		var press func()
		sim := &offlineSim{}
		sim.enter("offline-landed")
		sim.getRaw = func(s *offlineSim, w http.ResponseWriter) bool {
			s.getRaw = nil
			press() // the read is on the wire: it is cut short, unanswered
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				conn.Close()
			}
			s.enter("offline-open") // and a second operator opens the move
			return true
		}
		c := &fakeOfflineConsole{sim: sim}
		code, out := runOfflineRun(t, c, runSeams{press: &press}, "--resume", tMoveID)
		if code != 4 || len(c.postsSent()) != 0 {
			t.Fatalf("exit %d, posts %q:\n%s", code, c.postsSent(), out)
		}
		if strings.Contains(out, or28) {
			t.Fatalf("promised to move an opened move back:\n%s", out)
		}
		wantLines(t, out, "acme.shop.example.com is already served from uk, so the move is not undone. Stopped watching.")
	})
	t.Run("replaced by another move", func(t *testing.T) {
		var press func()
		sim := &offlineSim{}
		sim.enter("offline-landed")
		sim.onGet = func(s *offlineSim) {
			s.onGet = nil
			press()
		}
		c := &fakeOfflineConsole{sim: sim}
		// The run resumes a move the host no longer has: the record's
		// (tMoveID) is someone else's, in ie to uk as it happens.
		const mine = "mv-20261115-0611-aaaa"
		code, out := runOfflineRun(t, c, runSeams{press: &press}, "--resume", mine)
		if code != 4 || len(c.postsSent()) != 0 {
			t.Fatalf("exit %d, posts %q:\n%s", code, c.postsSent(), out)
		}
		if strings.Contains(out, or28) || strings.Contains(out, "Moving acme.shop.example.com") {
			t.Fatalf("promised a rollback of someone else's move:\n%s", out)
		}
		if out != "acme.shop.example.com's move is "+tMoveID+", not "+mine+". Nothing was sent.\n" {
			t.Fatalf("output:\n%s", out)
		}
	})
}

// run's POSTs leave at most once per call: the transport is handed a body it
// cannot rewind, so it never resends one by itself (an HTTP/2 REFUSED_STREAM
// retry). Status reads are untouched (branch review round 4, finding 1).
func TestRunPostsCannotBeReplayedByTheTransport(t *testing.T) {
	var seen []string
	rt := runRoundTrip(func(r *http.Request) (*http.Response, error) {
		seen = append(seen, fmt.Sprintf("%s rewindable=%v", r.Method, r.GetBody != nil))
		return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(`{"host":"h","state":"none"}`)), Header: http.Header{}}, nil
	})
	c := newConsoleClient("https://console.example", "tok")
	c.httpc = &http.Client{Transport: rt}
	m := &mover{sess: &apiSession{c: c, console: c.base}, out: io.Discard, host: "h", path: "/p"}
	m.sendOnce = true
	w := &runWire{m: m}
	w.Do(context.Background(), http.MethodPost, "/seal", map[string]any{"id": "mv-1"})
	w.Do(context.Background(), http.MethodGet, "", nil)
	m.sendOnce = false
	m.roundTrip(context.Background(), http.MethodPost, "/p/seal", map[string]any{})
	want := []string{"POST rewindable=false", "GET rewindable=false", "POST rewindable=true"}
	if fmt.Sprint(seen) != fmt.Sprint(want) {
		t.Fatalf("requests %v, want %v", seen, want)
	}
}

// A 2xx body reaches the one classifier as it came, even when roundTrip's own
// decoder refused it (branch review round 4, finding 2).
func TestRunWireHandsOnTheRawStatusBody(t *testing.T) {
	const body = `{"state":"offline-landed","id":"mv-bound","next":"open","detail":7}`
	rt := runRoundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	})
	c := newConsoleClient("https://console.example", "tok")
	c.httpc = &http.Client{Transport: rt}
	w := &runWire{m: &mover{sess: &apiSession{c: c, console: c.base}, out: io.Discard, host: "h", path: "/p"}}
	x := w.Do(context.Background(), http.MethodGet, "", nil)
	if string(x.Body) != body || x.Cut {
		t.Fatalf("exchange body %q cut=%v, want the raw body", x.Body, x.Cut)
	}
}

type runRoundTrip func(*http.Request) (*http.Response, error)

func (f runRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const (
	orHeld    = "uk-box may still hold /data/x from move " + tMoveID + ": r.\n"
	orAwaited = "Waiting for uk-box to clean up acme.shop.example.com.\n"
)

func abortedLast() frame {
	return frame{"id": tMoveID, "outcome": "aborted", "at": "2026-11-15T06:40:00Z", "left": []frame{{"box": "uk-box", "path": "/data/x", "reason": "r"}}}
}

// A run that is going back names the target box it waits for, once, as finish
// does; status does too.
func TestMoveOfflineRunNamesTheBoxAnAbortWaitsFor(t *testing.T) {
	sim := &offlineSim{failIn: "offline-landing"}
	awaited := 0
	sim.getFault = func(s *offlineSim) (int, frame, bool) {
		if s.state != "offline-reverting" || awaited == 3 {
			return 0, nil, false
		}
		awaited++
		return http.StatusOK, offView("offline-reverting", frame{"awaited": []string{"uk-box"}}), true
	}
	code, out := runOfflineRun(t, &fakeOfflineConsole{sim: sim}, runSeams{}, "--to", "uk")
	if code != 3 || awaited != 3 || strings.Count(out, orAwaited) != 1 {
		t.Fatalf("exit %d after %d waits:\n%s", code, awaited, out)
	}
	c := &fakeOfflineConsole{gets: []frame{offView("offline-reverting", frame{"awaited": []string{"uk-box"}})}}
	if _, out := runOfflineAgainst(t, c, "status"); strings.Count(out, orAwaited) != 1 {
		t.Fatalf("status:\n%s", out)
	}
}

// A run resumed by a fresh process after its move ended says how it ended, and
// so does one whose host has another move by then.
func TestMoveOfflineRunResumeAfterTheEnd(t *testing.T) {
	c := &fakeOfflineConsole{sim: &offlineSim{state: "none", last: abortedLast()}}
	code, out := runOfflineRun(t, c, runSeams{}, "--resume", tMoveID)
	if code != 3 || out != "Move "+tMoveID+" of acme.shop.example.com is aborted.\n"+orHeld {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	c = &fakeOfflineConsole{gets: []frame{offView("offline-staging", frame{"id": "mv_next", "last": abortedLast()})}}
	code, out = runOfflineRun(t, c, runSeams{}, "--resume", tMoveID)
	if code != 4 || strings.Count(out, orHeld) != 1 || !strings.Contains(out, "'s move is mv_next, not "+tMoveID) {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if posts := c.postsSent(); len(posts) != 0 {
		t.Fatalf("posted %q", posts)
	}
}
