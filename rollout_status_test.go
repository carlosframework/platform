package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// fakeRollout is a console holding one app. Builds in rels are shipped.
type fakeRollout struct {
	list    watchList
	chans   []apiChannel
	rels    []string
	listErr error
	chanErr error
}

func (f *fakeRollout) instances(context.Context, string) (watchList, error) { return f.list, f.listErr }

func (f *fakeRollout) channels(context.Context, string) (apiChannelsResult, error) {
	return apiChannelsResult{Channels: f.chans}, f.chanErr
}

func (f *fakeRollout) shipped(_ context.Context, _, build string) error {
	for _, r := range f.rels {
		if r == build {
			return nil
		}
	}
	return errors.New("release not found")
}

var rolloutNow = time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)

// onStable is a console whose stable channel serves v2 to recs.
func onStable(recs ...apiInstanceRecord) *fakeRollout {
	return &fakeRollout{
		list:  watchList{recs: recs},
		chans: []apiChannel{{Channel: "stable", Version: "v2", PromotedAt: "2026-12-14T11:00:00Z"}},
		rels:  []string{"v1", "v2"},
	}
}

func following(host string, r *apiRollout) apiInstanceRecord {
	return apiInstanceRecord{Host: host, Channel: "stable", Rollout: r}
}

func swappedTo(ver string) *apiRollout {
	return &apiRollout{Box: "b1", Installed: ver, Serving: ver, Awake: true, SchedulerIdle: true}
}

func failedOn(ver, reason string) *apiRollout {
	return &apiRollout{Box: "b2", Installed: ver, Serving: "v1", Good: "v1", Awake: true, SchedulerIdle: true,
		Attempt: status.AttemptFailed, AttemptBuild: ver, Reason: reason}
}

func TestRolloutStatusOutcomes(t *testing.T) {
	installing := &apiRollout{Box: "b1", Installed: "v1", Serving: "v1", Awake: true, SchedulerIdle: true}
	busy := swappedTo("v2")
	busy.SchedulerIdle = false
	declined := &apiRollout{Box: "b1", Unavailable: "generations-off"}
	static := following("www.shop", nil)
	static.Kind = "static"
	service := following("svc.shop", nil)
	service.Kind = "service"
	copies := following("c.shop", swappedTo("v2"))
	copies.DesiredCopies, copies.Copies = 2, []replicas.Copy{{}, {}}

	for _, tc := range []struct {
		name  string
		recs  []apiInstanceRecord
		state rolloutOutcome
		final bool
		exit  int
	}{
		{"every instance swapped or asleep with it installed",
			[]apiInstanceRecord{following("a", swappedTo("v2")), following("b", &apiRollout{Installed: "v2", SchedulerIdle: true})}, outcomeSucceeded, true, 0},
		{"one still installing, though another failed",
			[]apiInstanceRecord{following("a", failedOn("v2", "x")), following("b", installing)}, outcomeRunning, false, 3},
		{"swapped, but its box is still working", []apiInstanceRecord{following("a", busy)}, outcomeRunning, false, 3},
		{"one failed", []apiInstanceRecord{following("a", failedOn("v2", "x")), following("b", swappedTo("v2"))}, outcomeFailed, true, 5},
		{"one held", []apiInstanceRecord{following("a", &apiRollout{Installed: "v2", Serving: "v1", Awake: true, HeldBy: "v2", SchedulerIdle: true})}, outcomeFailed, true, 5},
		{"one still installing, one unreported", []apiInstanceRecord{following("a", installing), following("b", nil)}, outcomeUnknown, false, 3},
		{"one failed, one unreported", []apiInstanceRecord{following("a", failedOn("v2", "x")), following("b", nil)}, outcomeUnknown, false, 3},
		{"one unreported, one untracked", []apiInstanceRecord{static, following("b", nil)}, outcomeUntracked, true, 1},
		{"one failed, one untracked", []apiInstanceRecord{following("a", failedOn("v2", "x")), static}, outcomeUntracked, true, 1},
		{"one unreported", []apiInstanceRecord{following("a", swappedTo("v2")), following("b", nil)}, outcomeUnknown, false, 3},
		{"a static site", []apiInstanceRecord{static}, outcomeUntracked, true, 1},
		{"a static site beside a swapped instance", []apiInstanceRecord{static, following("a", swappedTo("v2"))}, outcomeUntracked, true, 1},
		{"a service", []apiInstanceRecord{service}, outcomeUntracked, true, 1},
		{"copies", []apiInstanceRecord{copies}, outcomeUntracked, true, 1},
		{"a box that does not report", []apiInstanceRecord{following("a", declined)}, outcomeUntracked, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := readRolloutStatus(t.Context(), onStable(tc.recs...), rolloutQuery{app: "shop", build: "v2"}, rolloutNow)
			if err != nil {
				t.Fatal(err)
			}
			if st.State != tc.state || st.Final != tc.final || st.State.exitCode() != tc.exit {
				t.Fatalf("got %s final=%v exit %d (%+v)", st.State, st.Final, st.State.exitCode(), st)
			}
			if len(st.Instances) != len(tc.recs) {
				t.Fatalf("%d instances listed, want %d", len(st.Instances), len(tc.recs))
			}
			if (st.Reason == "") != (tc.state == outcomeSucceeded) {
				t.Fatalf("reason %q", st.Reason)
			}
		})
	}
}

// A channel that serves another build is the same answer whichever came
// first: nothing the console sends says which.
func TestRolloutStatusNotCurrent(t *testing.T) {
	st, err := readRolloutStatus(t.Context(), onStable(following("a", swappedTo("v2"))), rolloutQuery{app: "shop", build: "v1"}, rolloutNow)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != outcomeNotCurrent || !st.Final || st.State.exitCode() != 4 || st.Serving != "v2" || len(st.Instances) != 0 {
		t.Fatalf("got %+v", st)
	}
}

// A console that could not read every box's report says so, and a host with
// no report may then have one: never final, whatever the instance is.
func TestRolloutStatusOfAnIncompleteRead(t *testing.T) {
	service := following("svc", nil)
	service.Kind = "service"
	for _, rec := range []apiInstanceRecord{service, following("a", nil), following("a", &apiRollout{Unavailable: "generations-off"})} {
		f := onStable(rec, following("b", failedOn("v2", "x")))
		f.list.incomplete = true
		st, err := readRolloutStatus(t.Context(), f, rolloutQuery{app: "shop", build: "v2"}, rolloutNow)
		if err != nil || st.State != outcomeUnknown || st.Final || st.Instances[0].Reason != watchPendingUnread {
			t.Errorf("%s: got %+v, %v", rec.Host, st, err)
		}
	}
}

// The rule the whole command rests on, over every mix of up to three
// instances (#1974): an outcome, succeeded or failed, is only ever said when
// the deploy watch could follow every instance and has nothing left to wait
// for; and an answer that is not final is one a later read can change.
func TestRolloutOutcomeNeedsEveryInstanceSeen(t *testing.T) {
	with := func(r *apiRollout, f func(*apiInstanceRecord)) apiInstanceRecord {
		rec := following("a", r)
		if f != nil {
			f(&rec)
		}
		return rec
	}
	busy := func(r *apiRollout) *apiRollout { r.SchedulerIdle = false; return r }
	recs := map[string]apiInstanceRecord{
		"swapped":       with(swappedTo("v2"), nil),
		"swapped, busy": with(busy(swappedTo("v2")), nil),
		"asleep":        with(&apiRollout{Installed: "v2", SchedulerIdle: true}, nil),
		"failed":        with(failedOn("v2", "x"), nil),
		"failed, busy":  with(busy(failedOn("v2", "x")), nil),
		"held":          with(&apiRollout{Installed: "v2", Serving: "v1", Awake: true, HeldBy: "v2", SchedulerIdle: true}, nil),
		"installing":    with(&apiRollout{Installed: "v1", Serving: "v1", Awake: true, SchedulerIdle: true}, nil),
		"refusing box":  with(&apiRollout{Unavailable: "a-newer-code"}, nil),
		"declined":      with(&apiRollout{Unavailable: "generations-off"}, nil),
		"no report":     with(nil, nil),
		"static":        with(nil, func(r *apiInstanceRecord) { r.Kind = "static" }),
		"service":       with(nil, func(r *apiInstanceRecord) { r.Kind = "service" }),
		"copies":        with(swappedTo("v2"), func(r *apiInstanceRecord) { r.DesiredCopies = 2 }),
	}
	names := slices.Sorted(maps.Keys(recs))
	check := func(incomplete bool, mix ...string) {
		list := watchList{incomplete: incomplete}
		seen, settled, failed, forGood := true, true, false, false
		for _, n := range mix {
			rec := recs[n]
			list.recs = append(list.recs, rec)
			plain := rec.Kind == "" && rec.DesiredCopies == 0
			if !plain || !follows(rec.Rollout) {
				seen = false
				forGood = forGood || rec.Kind == "static" || rec.DesiredCopies > 0 || !incomplete && n != "no report"
				continue
			}
			st := classifyRollout(rec.Rollout, "v2")
			settled = settled && st.final() && rec.Rollout.SchedulerIdle
			failed = failed || st == rolloutFailed || st == rolloutHeld
		}
		want := outcomeSucceeded
		switch {
		case forGood:
			want = outcomeUntracked
		case !seen:
			want = outcomeUnknown
		case !settled:
			want = outcomeRunning
		case failed:
			want = outcomeFailed
		}
		f := onStable()
		f.list = list
		st, err := readRolloutStatus(t.Context(), f, rolloutQuery{app: "shop", build: "v2", channel: "stable"}, rolloutNow)
		if err != nil || st.State != want {
			t.Errorf("%v, incomplete=%v: got %s (%v), want %s", mix, incomplete, st.State, err, want)
		}
		if (st.State == outcomeSucceeded || st.State == outcomeFailed) && !(seen && settled) {
			t.Errorf("%v, incomplete=%v: %s said of a rollout not seen through", mix, incomplete, st.State)
		}
		if st.Final != (forGood || seen && settled) {
			t.Errorf("%v, incomplete=%v: %s is final=%v", mix, incomplete, st.State, st.Final)
		}
	}
	for _, incomplete := range []bool{false, true} {
		for _, a := range names {
			check(incomplete, a)
			for _, b := range names {
				check(incomplete, a, b)
				for _, c := range names {
					check(incomplete, a, b, c)
				}
			}
		}
	}
}

func TestRolloutStatusWithoutABuildReadsTheChannels(t *testing.T) {
	st, err := readRolloutStatus(t.Context(), onStable(following("a", swappedTo("v2"))), rolloutQuery{app: "shop"}, rolloutNow)
	if err != nil || st.Build != "v2" || st.State != outcomeSucceeded {
		t.Fatalf("got %+v, %v", st, err)
	}
}

// What cannot be read is an error, never an outcome that a caller could take
// for the deploy's, and never one it would go on asking about.
func TestRolloutStatusUnreadableIsAnError(t *testing.T) {
	down := errors.New("console down")
	cut := func(recs ...apiInstanceRecord) *fakeRollout {
		f := onStable(recs...)
		f.list.truncated = true
		return f
	}
	badChannel := onStable(following("a", swappedTo("v2")))
	badChannel.chans[0] = apiChannel{Channel: "stable", Err: "bad signature"}
	empty := onStable(following("a", swappedTo("v2")))
	empty.chans[0].Version = ""

	for _, tc := range []struct {
		name string
		src  *fakeRollout
		q    rolloutQuery
		want string
	}{
		{"the list", &fakeRollout{listErr: down}, rolloutQuery{}, "console down"},
		{"the channels", &fakeRollout{list: watchList{recs: []apiInstanceRecord{following("a", nil)}}, chanErr: down}, rolloutQuery{}, "console down"},
		{"a list cut short", cut(following("a", swappedTo("v2"))), rolloutQuery{build: "v2"}, "--host"},
		{"a host past the cut", cut(following("a", swappedTo("v2"))), rolloutQuery{build: "v2", host: "z"}, "--host"},
		{"a build never shipped", onStable(following("a", swappedTo("v2"))), rolloutQuery{build: "typo"}, "typo: release not found"},
		{"a channel it does not have", onStable(following("a", swappedTo("v2"))), rolloutQuery{build: "v2", channel: "stabel"}, "stabel"},
		{"a channel the console cannot read", badChannel, rolloutQuery{build: "v2"}, "bad signature"},
		{"a channel serving nothing", empty, rolloutQuery{build: "v2"}, "stable"},
		{"no instance on the channel", onStable(apiInstanceRecord{Host: "a", Channel: "beta"}), rolloutQuery{build: "v2", channel: "stable"}, "no instance follows stable"},
		{"a host on another channel, and an old build", onStable(apiInstanceRecord{Host: "a", Channel: "beta"}), rolloutQuery{build: "v1", channel: "stable", host: "a"}, "a does not follow stable"},
		{"a host on another channel", onStable(apiInstanceRecord{Host: "a", Channel: "beta"}), rolloutQuery{build: "v2", channel: "stable", host: "a"}, "a does not follow stable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.q.app = "shop"
			st, err := readRolloutStatus(t.Context(), tc.src, tc.q, rolloutNow)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q in it (status %+v)", err, tc.want, st)
			}
		})
	}
}

func TestRolloutStatusOfAListedHostIgnoresTheCut(t *testing.T) {
	f := onStable(following("a", swappedTo("v2")), following("b", failedOn("v2", "x")))
	f.list.truncated = true
	st, err := readRolloutStatus(t.Context(), f, rolloutQuery{app: "shop", build: "v2", host: "a"}, rolloutNow)
	if err != nil || st.State != outcomeSucceeded || len(st.Instances) != 1 {
		t.Fatalf("got %+v, %v", st, err)
	}
}

func TestRolloutStatusSaysWhyAnInstanceWaits(t *testing.T) {
	old := &apiRollout{Box: "b1", Installed: "v1", Serving: "v1", Awake: true, SchedulerIdle: true}
	pinned := following("a", old)
	pinned.Updates = &apiUpdatesJoin{Reason: "pin", Detail: "v1", Enforced: true}
	if got := readRolloutInstance(pinned, "v2", false).Reason; got != updatesReason(pinned.Updates, false) || got == "" {
		t.Errorf("a pinned instance's reason is %q", got)
	}
	if got := readRolloutInstance(following("a", old), "v2", false).Reason; got != pendingReason(old, "v2") || got == "" {
		t.Errorf("a waiting instance's reason is %q", got)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestDeployAnnounce(t *testing.T) {
	two := deployedBuild{sess: &apiSession{console: "https://c.test"}, acct: apiAcct{Seg: "bab", Exact: true},
		app: "shop", build: "v2", channel: "stable", instances: 2}
	with := func(f func(*deployedBuild)) deployedBuild { b := two; f(&b); return b }

	for _, tc := range []struct {
		name  string
		flags []string
		b     deployedBuild
		res   apiPromoteResult
		err   error
		stop  bool
		want  *deployAnswer
	}{
		{"a plain deploy goes on to watch", nil, two, apiPromoteResult{}, nil, false, nil},
		{"--json watches too", []string{"--json"}, two, apiPromoteResult{}, nil, false,
			&deployAnswer{Result: "promoted"}},
		{"--no-wait stops", []string{"--json", "--no-wait"}, two, apiPromoteResult{}, nil, true,
			&deployAnswer{Result: "promoted"}},
		{"the build and channel as the console has them", []string{"--json"}, with(func(b *deployedBuild) { b.build, b.stored, b.channel = " v2 ", "v2", " stable " }), apiPromoteResult{}, nil, false,
			&deployAnswer{Result: "promoted"}},
		{"a static site", []string{"--json", "--no-wait"}, with(func(b *deployedBuild) { b.static = true }), apiPromoteResult{}, nil, true,
			&deployAnswer{Result: "promoted"}},
		{"a channel without instances", []string{"--json"}, with(func(b *deployedBuild) { b.instances = 0 }), apiPromoteResult{}, nil, true,
			&deployAnswer{Result: "promoted"}},
		{"a held promote", []string{"--json"}, two, apiPromoteResult{Held: true, HeldUntil: "2026-12-14T13:00:00Z"}, nil, true,
			&deployAnswer{Result: "held", HeldUntil: "2026-12-14T13:00:00Z"}},
		{"a proposed promote", []string{"--json"}, two, apiPromoteResult{}, &apiProposedError{PendingID: "p1", Needed: 1, ConsoleURL: "https://c.test/p1"}, true,
			&deployAnswer{Result: "proposed", PendingID: "p1", ConsoleURL: "https://c.test/p1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
			d := addDeployAnnounceFlags(fs)
			if err := fs.Parse(tc.flags); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			d.out = &out
			stop, err := d.answered(tc.b, tc.res, tc.err, rolloutNow)
			if err != nil || stop != tc.stop {
				t.Fatalf("stop %v, err %v", stop, err)
			}
			if tc.want == nil {
				if out.Len() != 0 {
					t.Fatalf("printed %q without --json", out.String())
				}
				return
			}
			want := *tc.want
			want.App, want.Build, want.Channel = "shop", "v2", "stable"
			var got deployAnswer
			if err := json.Unmarshal(out.Bytes(), &got); err != nil || strings.Count(out.String(), "\n") != 1 {
				t.Fatalf("not one JSON line: %q (%v)", out.String(), err)
			}
			if got != want {
				t.Fatalf("got  %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestDeployAnnounceErrors(t *testing.T) {
	yes, no := true, false
	b := deployedBuild{sess: &apiSession{console: "https://c.test"}, acct: apiAcct{Seg: "bab", Exact: true}, app: "shop", build: "v2", channel: "stable", instances: 1}
	d := &deployAnnounce{asJSON: &yes, noWait: &no, out: failingWriter{}}
	if _, err := d.answered(b, apiPromoteResult{}, nil, rolloutNow); err == nil || !strings.Contains(err.Error(), "v2 is promoted on stable") {
		t.Errorf("an unwritten line: %v", err)
	}
	refused := errors.New("refused")
	if _, err := d.answered(b, apiPromoteResult{}, refused, rolloutNow); !errors.Is(err, refused) {
		t.Errorf("a refused promote: %v", err)
	}
}

// rolloutConsole is the deploy tests' fake console with the reads a rollout
// status makes added, signed in to: app shop, one instance on stable.
func rolloutConsole(t *testing.T, r *apiRollout) *deployFakeConsole {
	t.Helper()
	useTempCredentials(t)
	clearDeploymentEnv(t)
	fc := newDeployFakeConsole(t, "v2")
	fc.setInstances([]apiInstanceRecord{following("shop.example.test", r)})
	inner := fc.ts.Config.Handler
	mux := http.NewServeMux()
	mux.Handle("/", inner)
	mux.HandleFunc("GET /api/cli/apps", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"accounts":[{"sqid":"bab","name":"ops","apps":["shop"]}]}`)
	})
	mux.HandleFunc("GET /api/cli/apps/{account}/{app}/channels", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"channels":[{"channel":"stable","version":"v2","promoted_at":"2026-12-14T11:00:00Z"}]}`)
	})
	mux.HandleFunc("GET /api/cli/apps/{account}/{app}/releases/{version}/manifest", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("version") != "v1" {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":"release not found"}`)
		}
	})
	fc.ts.Config.Handler = mux
	creds, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	creds.put(credential{Console: fc.ts.URL, Address: "paul@keymail.dev", Token: "cli-token", ExpiresAt: time.Now().Add(time.Hour)})
	if err := creds.save(); err != nil {
		t.Fatal(err)
	}
	return fc
}

// carlosRun runs the built binary, so that dispatch, the exit code and which
// stream each line lands on are the real ones.
func carlosRun(t *testing.T, words ...string) (stdout, stderr string, exit int) {
	t.Helper()
	cmd := exec.Command(sharedCarlos(t), words...)
	cmd.Dir = t.TempDir()
	cmd.Env = os.Environ() // useTempCredentials and clearDeploymentEnv masked it
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	var ee *exec.ExitError
	if err := cmd.Run(); err != nil && !errors.As(err, &ee) {
		t.Fatal(err)
	}
	return out.String(), errOut.String(), cmd.ProcessState.ExitCode()
}

// oneLine is the one JSON line out must be, decoded.
func oneLine(t *testing.T, out string) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil || strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		t.Fatalf("stdout is not one JSON line: %q (%v)", out, err)
	}
	return got
}

// What deploy --json puts on stdout, whether it goes on to watch, and the
// rollout status a script would ask for with what the line gave it.
func TestDeployJSONThenRolloutStatus(t *testing.T) {
	const instances = "GET /api/cli/apps/ops/shop/instances"
	for _, tc := range []struct {
		name            string
		args            []string
		set             func(*deployFakeConsole)
		result, channel string
		watched         bool
		status          bool // the line is enough to ask rollout status with
	}{
		{"watched", nil, nil, "promoted", "stable", true, true},
		{"not watched", []string{"--no-wait"}, nil, "promoted", "stable", false, true},
		{"held", nil, func(fc *deployFakeConsole) { fc.setPromoteHeld(true) }, "held", "stable", false, true},
		{"proposed", nil, func(fc *deployFakeConsole) { fc.setPromoteProposed(true) }, "proposed", "stable", false, false},
		{"no instance on the channel", []string{"--channel", "beta"}, nil, "promoted", "beta", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := rolloutConsole(t, swappedTo("v2"))
			if tc.set != nil {
				tc.set(fc)
			}
			bin := filepath.Join(t.TempDir(), "shop")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			words := append([]string{"deploy", "--app", "shop", "--account", "ops", "--version", "v2", "--timeout", "10s", "--json"}, tc.args...)
			out, errOut, exit := carlosRun(t, append(words, bin)...)
			if exit != 0 {
				t.Fatalf("exit %d: %s", exit, errOut)
			}
			got := oneLine(t, out)
			if got["app"] != "shop" || got["build"] != "v2" || got["channel"] != tc.channel || got["result"] != tc.result || !strings.Contains(errOut, "shipped shop") {
				t.Fatalf("got %v, stderr %q", got, errOut)
			}
			fc.mu.Lock()
			calls := slices.Clone(fc.calls)
			fc.mu.Unlock()
			promoted := slices.Index(calls, "POST /api/cli/apps/ops/shop/promote")
			if promoted < 0 {
				t.Fatalf("not promoted: %v", calls)
			}
			if watched := slices.Contains(calls[promoted:], instances); watched != tc.watched {
				t.Fatalf("watched=%v, want %v: %v", watched, tc.watched, calls)
			}
			if !tc.status {
				return
			}
			follow := []string{"rollout", "status", "--account", "ops", "--app", got["app"].(string), "--channel", got["channel"].(string), got["build"].(string)}
			if out, _, exit := carlosRun(t, follow...); exit != 0 || !strings.Contains(out, "succeeded shop v2 on stable") {
				t.Fatalf("exit %d, a person reads %q", exit, out)
			}
			out, _, exit = carlosRun(t, slices.Insert(follow, 2, "--json")...)
			if st := oneLine(t, out); exit != 0 || st["state"] != "succeeded" || st["final"] != true || st["serving"] != "v2" {
				t.Fatalf("exit %d, got %v", exit, st)
			}
		})
	}
}

// Nothing that prints after a --json deploy reaches stdout either: the
// update hint runs once the verb has returned, at a terminal.
func TestDeployJSONKeepsTheUpdateHintOffStdout(t *testing.T) {
	rolloutConsole(t, swappedTo("v2"))
	useVersion(t, "v0.7.0")
	hits := latestServer(t, "v0.8.0")
	forceTerminal(t, true)
	bin := filepath.Join(t.TempDir(), "shop")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t)
	if code := runCommand([]string{"deploy", "--app", "shop", "--account", "ops", "--version", "v2", "--channel", "stable", "--json", "--no-wait", bin}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if *hits != 1 {
		t.Fatalf("the hint was not looked up (%d), so this proves nothing", *hits)
	}
	oneLine(t, out.String())
}

// An outcome that is not success still prints its line, and ends with its
// own code; an error prints none.
func TestRolloutStatusExit(t *testing.T) {
	for _, tc := range []struct {
		build, state string
		code         int
	}{{"v2", "failed", 5}, {"v1", "not_current", 4}, {"typo", "", 1}} {
		t.Run(tc.build, func(t *testing.T) {
			rolloutConsole(t, failedOn("v2", "x"))
			out, errOut, exit := carlosRun(t, "rollout", "status", "--json", "-a", "shop", "-c", "stable", "--account", "ops", tc.build)
			if exit != tc.code {
				t.Fatalf("exit %d, want %d: %s", exit, tc.code, errOut)
			}
			if tc.state == "" {
				if out != "" || !strings.Contains(errOut, "typo: release not found") {
					t.Fatalf("stdout %q, stderr %q", out, errOut)
				}
				return
			}
			if got := oneLine(t, out); got["state"] != tc.state {
				t.Fatalf("got %v", got)
			}
		})
	}
}
