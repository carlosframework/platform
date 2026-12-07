package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/pusher"
)

const pusherUsage = `usage: carlos pusher serve

  serve   run the box-local pusher (what carlos-pusher.service execs; not
          typed by hand). It takes its socket from systemd and admits only
          the agent's main process.`

// pusherCommand is `carlos pusher`: the box-local pusher of the platform
// push submission design. Its one verb is the unit's entry point. It
// returns its errors (AGENTS.md, "Writing Go here").
func pusherCommand() *clireg.Node {
	const box = clireg.BoxLocal
	return &clireg.Node{
		Name:     "pusher",
		Audience: box,
		Children: []*clireg.Node{
			noHint(skipGolden(rawErr("serve", box, runPusherServe), "starts the pusher server; it reads no arguments, -h included")),
		},
		FallbackErr: func(args, _ []string) error {
			if len(args) > 0 {
				switch args[0] {
				case "-h", "--help", "help":
					fmt.Println(pusherUsage)
					return nil
				}
			}
			fmt.Fprintln(os.Stderr, pusherUsage)
			return exitCode(2)
		},
	}
}

// runPusherServe is carlos-pusher.service's ExecStart. It refuses to start,
// with one line, without a socket from systemd. The unit restarts it every
// 5 s and the socket stays up, so the agent's dial is answered 503
// PUSHER_UNAVAILABLE and the box reports the pusher not armed until the
// cause is fixed.
func runPusherServe(_ []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return pusherServe(ctx, os.Getenv, os.Getpid())
}

// pusherServe takes the socket first, so a pusher started by hand with
// none refuses before it reads a key; then it loads the key and grant
// file (a load that fails is reported by every send and by health, and
// retried every pusher.WatchEvery), reloads them on SIGHUP, and serves.
func pusherServe(ctx context.Context, getenv func(string) string, pid int) error {
	ln, err := pusher.ActivatedListener(getenv, pid)
	if err != nil {
		return err
	}
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	send, healthy, run := pusher.Build(pusher.ConfDir, log.Printf)
	go run(ctx, hup)
	return pusher.Serve(ctx, pusher.Config{
		Listener: ln,
		PeerOK:   instancectl.EdgeMainPIDPeer(),
		Handler:  pusher.NewHandler(send, healthy),
		Logf:     log.Printf,
	})
}
