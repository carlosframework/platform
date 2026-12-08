package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/host"
	"github.com/carlosframework/platform/internal/inferencebox"
	"github.com/carlosframework/platform/internal/ops"
)

// The replicator's tick (confirm checks, as replicate.waiting promises)
// and -flush's bounds: 12 tries 2 s apart inside a 30 s deadline, inside
// the unit's TimeoutStopSec=35 for ExecStop=.
const (
	inferenceReplicateEvery = 10 * time.Second
	inferenceFlushEvery     = 2 * time.Second
	inferenceFlushTries     = 12
	inferenceFlushDeadline  = 30 * time.Second
)

// runInferenceServe is `carlos inference serve`, carlos-inference.service's
// ExecStart. It reads no arguments. SIGTERM is systemd's stop and must reach
// Serve, which drains (R21) before it returns; an error is printed after
// "carlos inference serve: " and exits 1, and the unit restarts.
func runInferenceServe(_ []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	tick := time.NewTicker(inferencebox.KeyWatchEvery)
	defer tick.Stop()
	d := inferencebox.DefaultServeDeps(host.OpenDeployStore, host.BoxLabel)
	d.KeyTick = tick.C
	return inferencebox.Serve(ctx, d)
}

// runInferenceReplicate is `carlos inference replicate [-flush]`:
// carlos-inference-litestream.service's ExecStart, which waits for a
// confirmed database and then execs litestream, and with -flush its
// ExecStop, which proves the replica holds the final write (exit 1 if
// not, so the unit's Result is not success).
func runInferenceReplicate(args []string) error {
	fs := flag.NewFlagSet("inference replicate", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	flush := fs.Bool("flush", false, inferencebox.FlagFlush)
	fs.Usage = flagUsage(fs, inferencebox.UsageInference)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return exitCode(2)
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return exitCode(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if *flush {
		ctx, cancel := context.WithTimeout(ctx, inferenceFlushDeadline)
		defer cancel()
		confirmed := func() (bool, error) { return inferencebox.Confirmed(ctx, inferencebox.DBPath) }
		tick := time.NewTicker(inferenceFlushEvery)
		defer tick.Stop()
		return inferencebox.Flush(ctx, inferencebox.FlushDeps{
			Getenv:     os.Getenv,
			Euid:       os.Geteuid(),
			Confirmed:  confirmed,
			WriteSeq:   inferencebox.ReadWriteSeq,
			Run:        inferencebox.RunCommand,
			Tick:       tick.C,
			Tries:      inferenceFlushTries,
			RuntimeDir: os.Getenv("RUNTIME_DIRECTORY"),
			Logf:       log.Printf,
		})
	}
	confirmed := func() (bool, error) { return inferencebox.Confirmed(ctx, inferencebox.DBPath) }
	tick := time.NewTicker(inferenceReplicateEvery)
	defer tick.Stop()
	return inferencebox.Replicate(ctx, inferencebox.ReplicateDeps{
		Getenv:     os.Getenv,
		Euid:       os.Geteuid(),
		Version:    ops.LitestreamVersionOutput,
		Confirmed:  confirmed,
		Tick:       tick.C,
		RuntimeDir: os.Getenv("RUNTIME_DIRECTORY"),
		Exec:       execInferenceReplicator,
		Logf:       log.Printf,
	})
}

// runInferenceRestoreConfirm is `carlos inference restore confirm
// [-accept <fingerprint>]`, typed as root on the gateway box. It asks the
// running gateway over its root-only control socket: with no flag it
// prints what the pending database holds and the exact -accept line; with
// -accept it confirms that database. The gateway does the write, so no
// root process touches the database (plan 3 D5). It sits under
// `carlos inference restore` (inferenceCommand).
func runInferenceRestoreConfirm(args []string) error {
	return inferenceRestoreConfirm(context.Background(), args, os.Stdout, os.Stderr,
		os.Geteuid(), inferencebox.DialControl)
}

// inferenceRestoreConfirm is runInferenceRestoreConfirm with its seams.
// A refusal or a failed confirm is returned as the approved line, which
// main prints after "carlos inference restore confirm: " (exit 1); a usage
// error exits 2.
func inferenceRestoreConfirm(ctx context.Context, args []string, stdout, stderr io.Writer,
	euid int, dial func(context.Context) (net.Conn, error)) error {
	fs := flag.NewFlagSet("inference restore confirm", flag.ContinueOnError)
	fs.SetOutput(stderr)
	accept := fs.String("accept", "", inferencebox.FlagAccept)
	fs.Usage = flagUsage(fs, inferencebox.UsageRestore)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return exitCode(2)
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return exitCode(2)
	}
	return inferencebox.RestoreConfirm(ctx, inferencebox.ConfirmRequest{
		Euid:   euid,
		Accept: *accept,
		Out:    stdout,
		Dial:   dial,
	})
}
