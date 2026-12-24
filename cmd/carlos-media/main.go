// Command carlos-media is the media engine image's one binary, installed
// at media.EngineEntryPoint (/usr/local/bin/carlos-media). Its first
// argument picks the role (spec §5.5; internal/media/gate.go):
//
//   - deadline: the task's timer (deadline.go). It reads its two values
//     from the environment, media.DeadlineEnv and media.ExpiryEnv, and
//     takes no argument.
//   - codec: the conversion handler (internal/mediahandler), reading
//     media.PayloadEnv and media.ProgressEnv and taking no argument.
//   - selftest <video|audio>, drill <name>: rollout checks (plan 3
//     Task 7; selftest.go in internal/mediahandler, drill.go here).
//   - version: prints the build.
//
// The refusal gate requires each container's entry point and command to
// be exactly [EngineEntryPoint] and [DeadlineCommand] or [CodecCommand],
// and every per-run value arrives as an environment override, never as
// an argument.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	// The engine image is a Debian base with no CA bundle, and its
	// packages' maintainer scripts never run, so the task has no system
	// roots: every transfer to S3 would fail x509 verification. This
	// embeds Mozilla's roots, which Go uses only when the system has none
	// (branch review round 1, P1-B). mediaimage refuses a carlos-media
	// that does not link it (checkTLSRoots), and selftest verifies a real
	// S3 chain against the roots the binary ends up with.
	_ "golang.org/x/crypto/x509roots/fallback"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/mediahandler"
	"github.com/carlosframework/platform/internal/version"
)

// exitUsage is the exit for an unknown command or none.
const exitUsage = 2

// usageLine is copy deck row engine.usage (approved, Luna pass 5).
const usageLine = "usage: carlos-media <deadline|codec|selftest|drill|version>"

func main() {
	os.Exit(dispatch(os.Args[1:], os.Stdout, os.Stderr))
}

// dispatch runs the command named by args[0] and answers its exit code.
func dispatch(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usageLine)
		return exitUsage
	}
	switch args[0] {
	case media.DeadlineCommand:
		return deadlineCommand(args[1:])
	case media.CodecCommand:
		return codecCommand(args[1:], stderr)
	case "selftest":
		return selftestCommand(args[1:], stdout, stderr)
	case "drill":
		return drillCommand(args[1:], stdout, stderr)
	case "version":
		fmt.Fprintln(stdout, version.Build)
		return 0
	}
	fmt.Fprintln(stderr, usageLine)
	return exitUsage
}

// deadlineCommand is the deadline container's entry: it takes no
// argument (the gate compares the command whole), catches SIGTERM before
// it reads anything, and prints nothing.
func deadlineCommand(rest []string) int {
	if len(rest) != 0 {
		return media.DeadlineExitBadInput
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	defer signal.Stop(stop)
	signalsReady()
	return runDeadline(os.Getenv, time.Now, stop)
}

// codecCommand is the codec container's entry. It takes no argument
// (the gate compares the command whole), reads the payload and the
// progress transfer and removes them from the environment, so the job is
// not inherited by the children the handler starts, and answers
// mediahandler.Run's exit. Log lines go to stderr, the task's log.
//
// mediahandler.Run catches SIGTERM (ECS stopping the task): it kills
// ffmpeg and every descendant, writes no result and exits 143.
func codecCommand(rest []string, stderr io.Writer) int {
	if len(rest) != 0 {
		return media.ExitFailed
	}
	if !hardened(stderr) {
		return media.ExitFailed
	}
	payload := os.Getenv(media.PayloadEnv)
	os.Unsetenv(media.PayloadEnv)
	progress := os.Getenv(media.ProgressEnv)
	os.Unsetenv(media.ProgressEnv)
	cfg := mediahandler.Config{Progress: progress, Logf: func(format string, args ...any) {
		fmt.Fprintf(stderr, format+"\n", args...)
	}}
	// Background: the task's own end (the deadline container, or ECS
	// stopping it) is what bounds the run; nothing above this cancels.
	return mediahandler.Run(context.Background(), cfg, payload)
}

// selftestUsage is copy deck row engine.selftest.usage (pending Luna
// pass).
const selftestUsage = "usage: carlos-media selftest <video|audio>"

// selftestCommand is `selftest video|audio` (plan 3 Task 7, preflight
// F25): mediahandler.Selftest's cases for one preset, run on the
// image's own ffmpeg, as a one-off task of that preset's class. One
// PASS or FAIL line per case on stdout; the handler's log lines on
// stderr. Exit 0 when every case passed, 1 otherwise, 2 for a usage
// error.
func selftestCommand(rest []string, stdout, stderr io.Writer) int {
	if len(rest) != 1 || (rest[0] != mediahandler.SelftestVideo && rest[0] != mediahandler.SelftestAudio) {
		fmt.Fprintln(stderr, selftestUsage)
		return exitUsage
	}
	if !hardened(stderr) {
		return 1
	}
	cfg := mediahandler.Config{Logf: func(format string, args ...any) {
		fmt.Fprintf(stderr, format+"\n", args...)
	}}
	// Background: as codec, the task's end bounds the run.
	if err := mediahandler.Selftest(context.Background(), cfg, rest[0], stdout); err != nil {
		return 1
	}
	return 0
}

// harden is notDumpable; tests replace it to see it called.
var harden = notDumpable

// hardened makes the process non-dumpable before it reads a payload,
// a drill input or anything a child could steal, and reports whether it
// could. A process it could not harden stops: copy deck row
// engine.harden.failed (approved, Luna pass 5).
func hardened(stderr io.Writer) bool {
	if err := harden(); err != nil {
		fmt.Fprintf(stderr, "carlos-media: cannot make the process non-dumpable: %v\n", err)
		return false
	}
	return true
}

// signalsReady runs once SIGTERM is caught. It does nothing in the
// binary; TestDeadlineSIGTERMProcess's child sets it to tell the parent
// when a SIGTERM will reach runDeadline rather than kill the process.
var signalsReady = func() {}
