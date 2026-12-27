// `carlos protection` — an app's two protection switches from a terminal.
// With record only on (the probe-burst spec §5a) the edge records what
// protection would have refused on the app and refuses nothing. With block
// probes on (§5b) it refuses requests for software the app doesn't run. API
// mode only; owners only, as the Protection tab's control. The words are the
// approved burst copy deck's
// (docs/superpowers/plans/2026-10-31-probe-burst-limit-copy.md).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/carlosframework/platform/internal/telemetry"
)

// protectionUsage is the deck's help line (PB-C10).
const protectionUsage = `carlos protection [--account a] [--app x] [--record-only on|off] [--block-probes on|off]: show or set what protection does on this app
`

// The answers (PB-C11, PB-C12, PB-C18, PB-C19), {app} filled by
// protectionAnswer.
const (
	protectionOnCopy     = "Protection records only on {app}. Nothing is blocked."
	protectionOffCopy    = "Protection can block on {app} again."
	protectionProbesOn   = "Requests for software {app} doesn't run, such as WordPress and PHP pages, get a 404 and never reach it."
	protectionProbesOff  = "Requests for software {app} doesn't run, such as WordPress and PHP pages, are recorded and let through."
	protectionOldConsole = "%s predates --block-probes, so that switch is not set; upgrade the console"
)

func runProtection(args []string) {
	fs := flag.NewFlagSet("protection", flag.ExitOnError)
	app := appFlag(fs, "")
	recordOnly := fs.String("record-only", "", "on | off")
	blockProbes := fs.String("block-probes", "", "on | off")
	consoleFlag := consoleOption(fs, "console to read through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, protectionUsage)
	fs.Parse(args)

	change, err := protectionFlags(*recordOnly, *blockProbes)
	if err != nil {
		log.Fatalf("protection: %v", err)
	}
	sess := requireAPISession("protection", *consoleFlag)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, protectionUsage)
	answer, err := protection(context.Background(), sess, acct, app2, change)
	if err != nil {
		log.Fatalf("protection: %v", err)
	}
	fmt.Fprint(stdout, answer)
}

// protectionFlags reads the two flags as the switches somebody named, "mode"
// and "probes": none at all means show, not set.
func protectionFlags(recordOnly, blockProbes string) (map[string]string, error) {
	change := map[string]string{}
	for _, f := range []struct{ name, val, key, on string }{
		{"--record-only", recordOnly, "mode", telemetry.ProtectRecordOnly},
		{"--block-probes", blockProbes, "probes", telemetry.ProbesBlock},
	} {
		switch f.val {
		case "":
		case "on":
			change[f.key] = f.on
		case "off":
			change[f.key] = ""
		default:
			return nil, fmt.Errorf("%s wants on or off", f.name)
		}
	}
	return change, nil
}

// protection makes change to app's switches, if there is one, and answers
// with what protection then does on the app.
func protection(ctx context.Context, sess *apiSession, acct apiAcct, app string, change map[string]string) (string, error) {
	mode, modeSet := change["mode"]
	var st telemetry.Settings
	if !modeSet {
		// The answer depends on record only. It is read before the change, so
		// a failed read leaves nothing set.
		var err error
		if st, err = sess.telemetryGet(ctx, acct, app); err != nil {
			return "", err
		}
		mode = ""
		if telemetry.RecordOnly(st) {
			mode = telemetry.ProtectRecordOnly
		}
	}
	probes, probesSet := change["probes"]
	if len(change) > 0 {
		if err := protectionPut(ctx, sess, acct, app, change); err != nil {
			return "", err
		}
	} else if telemetry.BlockProbes(st) {
		probes = telemetry.ProbesBlock
	}
	if mode == telemetry.ProtectRecordOnly {
		return protectionAnswer(app, protectionOnCopy), nil
	}
	var lines []string
	if modeSet || !probesSet {
		lines = append(lines, protectionOffCopy)
	}
	if probes == telemetry.ProbesBlock {
		lines = append(lines, protectionProbesOn)
	} else if probesSet {
		lines = append(lines, protectionProbesOff)
	}
	return protectionAnswer(app, lines...), nil
}

// protectionPut sends change, each switch under its own key. A console from
// before block probes answers a body holding only that switch with "nothing
// to set", and ignores it beside record only, so that answer, or a reply
// that doesn't name the switch back, is an older console with it not set.
func protectionPut(ctx context.Context, sess *apiSession, acct apiAcct, app string, change map[string]string) error {
	put := map[string]any{}
	mode, modeSet := change["mode"]
	if modeSet {
		put["protection"] = map[string]string{"mode": mode}
	}
	probes, probesSet := change["probes"]
	if probesSet {
		put["protection_probes"] = probes
	}
	status, body, err := sess.putJSON(ctx, apiPath(acct, app, "/telemetry"), put)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		err := apiErrorFromBody(status, body)
		if probesSet && status == http.StatusBadRequest && strings.Contains(err.Error(), "nothing to set") {
			return fmt.Errorf(protectionOldConsole, sess.console)
		}
		return err
	}
	var set map[string]string
	if err := json.Unmarshal(body, &set); err != nil {
		return fmt.Errorf("unreadable response: %w", err)
	}
	if got, ok := set["protection_probes"]; probesSet && (!ok || got != probes) {
		return fmt.Errorf(protectionOldConsole, sess.console)
	}
	return nil
}

// protectionAnswer is lines about app, one to a line.
func protectionAnswer(app string, lines ...string) string {
	return strings.ReplaceAll(strings.Join(lines, "\n")+"\n", "{app}", app)
}
