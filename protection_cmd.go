// `carlos protection` — an app's record-only switch from a terminal (the
// probe-burst spec §5a): with it on, the edge records what protection would
// have refused on the app and refuses nothing. API mode only; owners only,
// as the Protection tab's control. The words are the approved burst copy
// deck's (docs/superpowers/plans/2026-10-31-probe-burst-limit-copy.md).
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"strings"

	"github.com/carlosframework/platform/internal/telemetry"
)

// protectionUsage is the deck's help line (PB-C10).
const protectionUsage = `carlos protection [--account a] [--app x] [--record-only on|off]: show or set whether protection only records on this app
`

// The two answers (PB-C11, PB-C12), {app} filled by protectionResult.
const (
	protectionOnCopy  = "Protection records only on {app}. Nothing is blocked."
	protectionOffCopy = "Protection can block on {app} again."
)

func runProtection(args []string) {
	fs := flag.NewFlagSet("protection", flag.ExitOnError)
	app := appFlag(fs, "")
	recordOnly := fs.String("record-only", "", "on | off")
	consoleFlag := consoleOption(fs, "console to read through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, protectionUsage)
	fs.Parse(args)

	mode, set, err := protectionMode(*recordOnly)
	if err != nil {
		log.Fatalf("protection: %v", err)
	}
	sess := requireAPISession("protection", *consoleFlag)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, protectionUsage)
	ctx := context.Background()

	if set {
		if err := sess.telemetryPut(ctx, acct, app2, map[string]any{"protection": map[string]string{"mode": mode}}); err != nil {
			log.Fatalf("protection: %v", err)
		}
		fmt.Fprintln(stdout, protectionResult(app2, mode == telemetry.ProtectRecordOnly))
		return
	}
	st, err := sess.telemetryGet(ctx, acct, app2)
	if err != nil {
		log.Fatalf("protection: %v", err)
	}
	fmt.Fprintln(stdout, protectionResult(app2, telemetry.RecordOnly(st)))
}

// protectionMode reads --record-only: on is the record-only mode, off the
// default (""), and empty means show, not set.
func protectionMode(flagVal string) (mode string, set bool, err error) {
	switch flagVal {
	case "":
		return "", false, nil
	case "on":
		return telemetry.ProtectRecordOnly, true, nil
	case "off":
		return "", true, nil
	}
	return "", false, fmt.Errorf("--record-only wants on or off")
}

// protectionResult is the deck's answer for app's switch.
func protectionResult(app string, on bool) string {
	if on {
		return strings.ReplaceAll(protectionOnCopy, "{app}", app)
	}
	return strings.ReplaceAll(protectionOffCopy, "{app}", app)
}
