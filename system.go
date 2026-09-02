// system.go is `carlos system`: deployment-wide settings an operator owns,
// as against `carlos store` and `carlos apps`, which are about one app.
//
// Today that is antivirus. The verb exists as its own family because the
// question it answers is a different question: not "what is true of my app"
// but "what is this deployment doing at all", and the answer to that should
// not require logging into a box to read a unit file.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"time"
)

const systemUsage = `usage: carlos system antivirus <status|enable|disable> [flags]

  antivirus status    is object scanning wired, switched on, and answering?
                      Reports wiring and policy separately, because they fail
                      separately.
  antivirus enable    turn object scanning on for this deployment. Refused if
                      no engine is wired: a record claiming enabled with
                      nothing behind it would report health where no scan can
                      run.
  antivirus disable   turn it off. Takes effect on the next tick — no restart,
                      which is the point of the switch living in a record
                      rather than in the unit file.

Deployment operators only (CARLOS_STORE_OPERATORS). This does not scan
anything by itself: a member still requests scanning for their app, and an
operator still grants it per store.
`

func runSystem(args []string) {
	if len(args) == 0 || args[0] != "antivirus" {
		fmt.Fprint(os.Stderr, systemUsage)
		os.Exit(1)
	}
	rest := args[1:]
	if len(rest) == 0 {
		fmt.Fprint(os.Stderr, systemUsage)
		os.Exit(1)
	}
	switch rest[0] {
	case "status":
		runSystemAntivirus(rest[1:], "status")
	case "enable":
		runSystemAntivirus(rest[1:], "enable")
	case "disable":
		runSystemAntivirus(rest[1:], "disable")
	default:
		fmt.Fprint(os.Stderr, systemUsage)
		os.Exit(1)
	}
}

func runSystemAntivirus(args []string, verb string) {
	fs := flag.NewFlagSet("system antivirus "+verb, flag.ExitOnError)
	consoleFlag := fs.String("console", "", "console to act through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)

	sess := requireStoreAPISession(*consoleFlag)
	printUsing(stdout, sess)

	ctx := context.Background()
	var res apiSystemAntivirusReply
	var err error
	switch verb {
	case "status":
		res, err = sess.systemAntivirusStatus(ctx)
	case "enable":
		res, err = sess.systemAntivirusSet(ctx, true)
	case "disable":
		res, err = sess.systemAntivirusSet(ctx, false)
	}
	if err != nil {
		log.Fatalf("system antivirus %s: %v", verb, err)
	}
	printSystemAntivirus(stdout, res)
}

// printSystemAntivirus reports wiring and policy as the two separate facts
// they are. An operator debugging "why is nothing scanning" needs to know
// which half is missing, and a single "healthy" line would send half of them
// to the wrong place.
func printSystemAntivirus(w io.Writer, res apiSystemAntivirusReply) {
	c := colorFor(w)
	fmt.Fprintf(w, "%s\n", c.head("object scanning, deployment-wide"))

	if !res.Wired {
		warnf(w, "no engine is wired on this deployment — an operator sets CARLOS_CLAMD_ADDR")
	} else if res.EngineError != "" {
		warnf(w, "the engine is wired but not answering: %s", res.EngineError)
	} else {
		fmt.Fprintf(w, "  engine: %s\n", res.EngineWired)
		if res.Signature != "" {
			fmt.Fprintf(w, "  engine database now: %s\n", res.Signature)
			if age, ok := signatureAge(res.Signature, time.Now()); ok {
				max := time.Duration(res.MaxSignatureAgeSeconds) * time.Second
				if max > 0 && age > max {
					warnf(w, "those definitions are %d days old — update the engine's database",
						int(age.Hours()/24))
				}
			}
		}
	}

	if res.RecordError != "" {
		warnf(w, "the scanning record could not be read: %s", res.RecordError)
		return
	}

	if !res.Enabled {
		mutedf(w, "  scanning is OFF for this deployment — carlos system antivirus enable")
		if res.By != "" {
			mutedf(w, "  turned off by %s at %s", res.By, res.At)
		}
		return
	}
	fmt.Fprintf(w, "  scanning is ON, enabled by %s at %s\n", res.By, res.At)
	mutedf(w, "  this alone scans nothing: a member requests scanning for their app,")
	mutedf(w, "  and an operator grants it per store (carlos store scan grant)")
}
