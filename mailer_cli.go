package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/host"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/mailer"
)

const mailerUsage = `usage: carlos mailer serve

  serve   run the box-local mailer (what carlos-mailer.service execs; not
          typed by hand). It takes its socket from systemd and admits only
          the agent's main process.`

// mailerCommand is `carlos mailer`: the box-local mailer of the platform
// mail submission design. Its one verb is the unit's entry point.
func mailerCommand() *clireg.Node {
	const box = clireg.BoxLocal
	return &clireg.Node{
		Name:     "mailer",
		Audience: box,
		Children: []*clireg.Node{
			noHint(skipGolden(raw("serve", box, runMailerServe), "starts the mailer server; it reads no arguments, -h included")),
		},
		Fallback: func(args, consumed []string) {
			if len(args) > 0 {
				switch args[0] {
				case "-h", "--help", "help":
					fmt.Println(mailerUsage)
					return
				}
			}
			fmt.Fprintln(os.Stderr, mailerUsage)
			os.Exit(2)
		},
	}
}

// runMailerServe is carlos-mailer.service's ExecStart. It refuses to start,
// with one line, without the deployment bucket, either AWS region, its
// state directory, a socket from systemd, or a loadable key. The unit
// restarts it every 5 s and the socket stays up, so the agent's dial is
// answered 503 MAILER_UNAVAILABLE and the box reports the mailer not
// armed until the cause is fixed (plan Task 5).
func runMailerServe(_ []string) {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := mailerServe(ctx, os.Getenv, os.Getpid()); err != nil {
		fmt.Fprintf(os.Stderr, "mailer serve: %v\n", err)
		os.Exit(1)
	}
}

// mailerEnv is the mailer's configuration from host.env, through the
// unit's EnvironmentFile=: the bucket, and the two AWS regions named
// explicitly (round 1 P2-3). CARLOS_REGION is a placement label, used only
// for "on this box", never as an AWS region.
type mailerEnv struct {
	bucket, mailRegion, deployRegion, stateDir string
}

func readMailerEnv(getenv func(string) string) (mailerEnv, error) {
	e := mailerEnv{
		bucket:       strings.TrimSpace(getenv("CARLOS_DEPLOYMENT_BUCKET")),
		mailRegion:   strings.TrimSpace(getenv("CARLOS_MAIL_REGION")),
		deployRegion: strings.TrimSpace(getenv("CARLOS_DEPLOYMENT_REGION")),
		stateDir:     strings.TrimSpace(getenv("STATE_DIRECTORY")),
	}
	for _, need := range []struct{ name, val string }{
		{"CARLOS_DEPLOYMENT_BUCKET", e.bucket},
		{"CARLOS_MAIL_REGION", e.mailRegion},
		{"CARLOS_DEPLOYMENT_REGION", e.deployRegion},
	} {
		if need.val == "" {
			return e, fmt.Errorf("%s is not set; add it to /etc/carlos/host.env, then restart carlos-mailer.service", need.name)
		}
	}
	if e.stateDir == "" {
		return e, errors.New("STATE_DIRECTORY is not set; carlos-mailer.service's StateDirectory= sets it")
	}
	return e, nil
}

func mailerServe(ctx context.Context, getenv func(string) string, pid int) error {
	env, err := readMailerEnv(getenv)
	if err != nil {
		return err
	}
	ln, err := mailer.ActivatedListener(getenv, pid)
	if err != nil {
		return err
	}
	keys, err := mailer.OpenKeyFile(mailer.KeyPath)
	if err != nil {
		return err
	}
	counter, err := mailer.OpenCounter(env.stateDir, time.Now(), log.Printf)
	if err != nil {
		return err
	}
	m, err := mailer.New(ctx, mailer.Options{
		Scope:      host.BoxScopeFromEnv(getenv),
		MailRegion: env.mailRegion,
		Keys:       keys,
		Counter:    counter,
		Clients:    mailer.AWSClients(env.mailRegion, env.deployRegion, env.bucket),
		Logf:       log.Printf,
	})
	if err != nil {
		return err
	}
	return mailer.Serve(ctx, mailer.Config{
		Listener: ln,
		PeerOK:   instancectl.EdgeMainPIDPeer(),
		Handler:  mailer.NewHandler(m, m.Healthy),
		Logf:     log.Printf,
	})
}
