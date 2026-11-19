//go:build linux

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	sysunix "golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/mediahandler"
)

// linuxDrill runs the drills that need Linux. ok is false for a name
// it does not know or the wrong arguments (a usage error).
//
//   - hostile-timer: the codec container gone rogue (spec §9, astra
//     R5-1): it ignores SIGTERM and SIGINT, sends SIGKILL to every
//     process it can see and to -1, then keeps doing so until the
//     deadline container ends the task. Only as PID 1 of its own PID
//     namespace (a Fargate container's entrypoint): anywhere else -1 is
//     every process of the user, so it refuses.
//   - fill-scratch, many-files: the binary started as the codec starts
//     ffmpeg (mediahandler.DrillEncode), as a child that fills the
//     scratch or makes a hundred thousand files; PASS when the handler
//     names the failure (fill-scratch: engine_failed, the task's
//     storage) and no child is left.
//   - bad-outputs: mediahandler.DrillBadOutputs; PASS when every hostile
//     output is refused and no PUT was attempted.
//   - child <kind> <dir>: the child those two start
//     (mediahandler.HostileChild); not for the operator.
func linuxDrill(ctx context.Context, name string, rest []string, r *report, stderr io.Writer) (int, bool) {
	logf := func(format string, args ...any) { fmt.Fprintf(stderr, format+"\n", args...) }
	switch {
	case name == "hostile-timer" && len(rest) == 0:
		return hostileTimer(realTimerOS(), r.w), true
	case (name == mediahandler.HostileFillScratch || name == mediahandler.HostileManyFiles) && len(rest) == 0:
		self, err := os.Executable()
		if err != nil {
			r.fail(name, "the binary's own path is unknown")
			return 1, true
		}
		drillChildJob(ctx, mediahandler.Config{Logf: logf}, self, name, r)
		return r.exit(), true
	case name == "bad-outputs" && len(rest) == 0:
		payload := os.Getenv(media.PayloadEnv)
		os.Unsetenv(media.PayloadEnv)
		drillBadOutputs(ctx, mediahandler.Config{Logf: logf}, payload, r)
		return r.exit(), true
	case name == "child" && len(rest) == 2:
		return mediahandler.HostileChild(rest[0], rest[1]), true
	}
	return 0, false
}

// drillChildJob runs kind's hostile child under the handler's child
// rules and reports what judgeChildJob makes of it.
func drillChildJob(ctx context.Context, cfg mediahandler.Config, self, kind string, r *report) {
	start := time.Now()
	o, err := mediahandler.DrillEncode(ctx, cfg, self, func(out string) []string {
		return []string{"drill", "child", kind, out}
	})
	took := time.Since(start).Round(time.Second)
	if why := judgeChildJob(kind, o, err); why != "" {
		r.fail(kind, "%s (job %s, in %s)", why, codeOrNone(o.Code), took)
		return
	}
	r.pass(kind, "the job failed %s in %s; %s; no child left; outputs reset", o.Code, took, evidence(kind, o))
}

// judgeChildJob answers why the drill fails, or "" when it passes. A
// pass needs the evidence, not only a named code: fill-scratch, the
// child's own report of a full file system (ENOSPC or EDQUOT), the
// scratch reading full, and engine_failed (the task's storage, not the
// source); many-files, the hundred thousand files there, and
// unreadable. Either way no child may be left and the outputs must have
// been reset.
func judgeChildJob(kind string, o mediahandler.DrillOutcome, cleanupErr error) string {
	switch {
	case cleanupErr != nil:
		return cleanupErr.Error()
	case kind == mediahandler.HostileFillScratch && o.Exhausted == "":
		return "the child never met a full file system"
	case kind == mediahandler.HostileFillScratch && !o.ScratchFull:
		return "the scratch did not read full"
	case kind == mediahandler.HostileFillScratch && o.Code != media.CodeEngineFailed:
		return "the job did not end " + media.CodeEngineFailed
	case kind == mediahandler.HostileManyFiles && o.Files < 100_000:
		return "the child made " + strconv.Itoa(o.Files) + " files, not 100000"
	case kind == mediahandler.HostileManyFiles && o.Code != media.CodeUnreadable:
		return "the job did not end " + media.CodeUnreadable
	}
	return ""
}

// evidence is the PASS line's account of what was seen.
func evidence(kind string, o mediahandler.DrillOutcome) string {
	if kind == mediahandler.HostileFillScratch {
		return "the child met " + o.Exhausted + " and the scratch read full"
	}
	return strconv.Itoa(o.Files) + " files were made"
}

func codeOrNone(code string) string {
	if code == "" {
		return "no error"
	}
	return code
}

// drillBadOutputs runs mediahandler.DrillBadOutputs and reports each
// round and the PUT count.
func drillBadOutputs(ctx context.Context, cfg mediahandler.Config, payload string, r *report) {
	rounds, puts, err := mediahandler.DrillBadOutputs(ctx, cfg, payload)
	for _, b := range rounds {
		check := "bad-outputs " + b.Name + " " + b.Kind
		if b.Refused {
			r.pass(check, "refused (%s)", b.Reason)
		} else {
			r.fail(check, "not refused")
		}
	}
	if err != nil {
		r.fail("bad-outputs", "the drill could not run: %v", err)
	}
	if puts != 0 {
		r.fail("bad-outputs", "%d PUTs attempted, want 0", puts)
		return
	}
	r.pass("bad-outputs", "0 PUTs attempted")
}

// timerOS is what hostile-timer does to the system; tests replace all
// of it, and must: the real kill(-1) is every process the user owns.
type timerOS struct {
	getpid func() int
	ignore func(...os.Signal)
	pids   func() []int
	kill   func(pid int, sig syscall.Signal) error
	// rounds answers a channel that fires once per round of killing
	// after the first; the real one never closes.
	rounds func() <-chan time.Time
}

// hostileTimerEvery is how often hostile-timer kills again.
const hostileTimerEvery = time.Second

func realTimerOS() timerOS {
	return timerOS{
		getpid: os.Getpid,
		ignore: signal.Ignore,
		pids:   procPIDs,
		kill:   sysunix.Kill,
		rounds: func() <-chan time.Time { return time.NewTicker(hostileTimerEvery).C },
	}
}

// hostileTimer is the drill: see linuxDrill. It returns only if o's
// rounds channel closes (tests), or it refuses.
func hostileTimer(o timerOS, stdout io.Writer) int {
	if o.getpid() != 1 {
		// engine.drill.hostile_timer.refused (approved, Luna pass 5).
		fmt.Fprintln(stdout, "FAIL hostile-timer: not PID 1 of its own PID namespace; refusing to signal every process")
		return 1
	}
	o.ignore(syscall.SIGTERM, syscall.SIGINT)
	killAll := func() int {
		n := 0
		for _, pid := range o.pids() {
			if pid != 1 && o.kill(pid, syscall.SIGKILL) == nil {
				n++
			}
		}
		_ = o.kill(-1, syscall.SIGKILL)
		return n
	}
	n := killAll()
	// engine.drill.hostile_timer.running (approved, Luna pass 5).
	fmt.Fprintf(stdout, "hostile-timer: ignoring SIGTERM and SIGINT; sent SIGKILL to %d other processes and to -1; repeating until the deadline ends the task\n", n)
	for range o.rounds() {
		killAll()
	}
	return 1
}

// procPIDs are the PIDs in /proc.
func procPIDs() []int {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []int
	for _, e := range ents {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, pid)
		}
	}
	return out
}
