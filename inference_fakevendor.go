package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/carlosframework/platform/internal/inference/fakevendor"
)

// The fake vendor's text. Dev only, and not in `carlos inference`'s usage:
// no customer or operator runs it.
const (
	infUsageFakeVendor = `usage: carlos inference fake-vendor -listen <ip:port> [-script <file>]

dev only: runs a fake model provider so a dev gateway can serve requests
without a real provider key; it answers every chat completion with the
same short reply and its token usage, never calls a real provider, and
listens only on a loopback address, such as 127.0.0.1:9911; Ctrl-C stops it

with -script, a request whose first user message contains
[fake-script:<name>] gets that script's replies instead: text, tool calls,
refusals, delays and failures, as the file sets them`
	infFlagFakeVendorListen = "the loopback address and port to listen on, such as 127.0.0.1:9911"
	infFlagFakeVendorScript = "a JSON file of named scripts for marked requests"
	infFakeVendorServing    = "dev only: fake model provider at http://%s/v1; use that as base_url in the vendor key file; Ctrl-C stops it"
)

// runInferenceFakeVendor is `carlos inference fake-vendor -listen
// <ip:port> [-script <file>]`: fakevendor's default answers, or the file's
// scripts, on a loopback address until SIGINT or SIGTERM. The address and
// the file are checked before anything binds.
func runInferenceFakeVendor(args []string) error {
	fs := flag.NewFlagSet("inference fake-vendor", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	listen := fs.String("listen", "", infFlagFakeVendorListen)
	script := fs.String("script", "", infFlagFakeVendorScript)
	fs.Usage = flagUsage(fs, infUsageFakeVendor)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return exitCode(2)
	}
	if fs.NArg() > 0 || *listen == "" || flagWasSet(fs, "script") && *script == "" {
		fs.Usage()
		return exitCode(2)
	}
	if _, err := fakevendor.CheckListen(*listen); err != nil {
		return err
	}
	var scripts *fakevendor.Scripts
	if *script != "" {
		var err error
		if scripts, err = fakevendor.ReadScripts(*script); err != nil {
			return err
		}
	}
	ln, err := fakevendor.Listen(*listen)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	fmt.Fprintf(os.Stderr, infFakeVendorServing+"\n", ln.Addr())
	return fakevendor.Serve(ctx, ln, scripts)
}
