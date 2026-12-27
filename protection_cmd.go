// `carlos protection` — an app's two protection switches from a terminal.
// With record only on (the probe-burst spec §5a) the edge records what
// protection would have refused on the app and refuses nothing. With block
// probes on (§5b) it refuses requests for software the app doesn't run, but
// for the addresses --except names (§5c). API mode only; owners only, as the Protection tab's control. The words are the
// approved burst copy deck's
// (docs/superpowers/plans/2026-10-31-probe-burst-limit-copy.md).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/telemetry"
)

// protectionUsage is the deck's help line (PB-C10).
const protectionUsage = `carlos protection [--account a] [--app x] [--record-only on|off] [--block-probes on|off] [--except /path,/path|none]: show or set what protection does on this app
`

// protectionExceptHelp is the deck's help for --except (PB-C25).
const protectionExceptHelp = "addresses --block-probes leaves alone, such as /wordpress,/blog | none"

// The answers (PB-C11, PB-C12, PB-C18, PB-C19, PB-C26 to PB-C28), {app} and
// {paths} filled by protectionAnswer.
const (
	protectionOnCopy     = "Protection records only on {app}. Nothing is blocked."
	protectionOffCopy    = "Protection can block on {app} again."
	protectionProbesOn   = "Requests for software {app} doesn't run, such as WordPress and PHP pages, get a 404 and never reach it."
	protectionProbesOff  = "Requests for software {app} doesn't run, such as WordPress and PHP pages, are recorded and let through."
	protectionExcept     = "Requests under {paths} still reach it."
	protectionExceptOff  = "Requests under {paths} will still reach {app} once you turn on --block-probes."
	protectionExceptNone = "{app} has no exceptions."
	protectionLost       = "the exceptions on %s are missing, because an older console rewrote its settings; name them with --except, or use --except none"
	protectionOldConsole = "%s predates %s, so that is not set; upgrade the console"
)

func runProtection(args []string) {
	fs := flag.NewFlagSet("protection", flag.ExitOnError)
	app := appFlag(fs, "")
	recordOnly := fs.String("record-only", "", "on | off")
	blockProbes := fs.String("block-probes", "", "on | off")
	except := fs.String("except", "", protectionExceptHelp)
	consoleFlag := consoleOption(fs, "console to read through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, protectionUsage)
	fs.Parse(args)

	change, err := protectionFlags(*recordOnly, *blockProbes)
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "except" && err == nil {
			err = protectionExceptFlag(change, *except)
		}
	})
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

// protectionExceptFlag adds a given --except to change: the list, or "" for
// none. The console checks the addresses. An empty value is refused, since a
// script whose variable came out empty would otherwise block a page its
// owner meant to except.
func protectionExceptFlag(change map[string]string, list string) error {
	switch strings.TrimSpace(list) {
	case "":
		return fmt.Errorf("--except wants addresses, such as /blog, or none")
	case "none":
		list = ""
	}
	if change != nil {
		change["except"] = list
	}
	return nil
}

// protection makes change to app's protection, if there is one, and answers
// with what protection then does on the app.
func protection(ctx context.Context, sess *apiSession, acct apiAcct, app string, change map[string]string) (string, error) {
	mode, modeSet := change["mode"]
	probes, probesSet := change["probes"]
	_, exceptSet := change["except"]
	var st telemetry.Settings
	if !modeSet || probesSet || exceptSet {
		// The answer depends on what isn't being changed. It is read before
		// the change, so a failed read leaves nothing set.
		var err error
		if st, err = sess.telemetryGet(ctx, acct, app); err != nil {
			return "", err
		}
	}
	lost := telemetry.ExceptionsLost(st)
	if lost && probesSet && !exceptSet {
		return "", fmt.Errorf(protectionLost, app)
	}
	set, err := protectionSet(ctx, sess, acct, app, change, lost)
	if err != nil {
		return "", err
	}
	if mode == telemetry.ProtectRecordOnly || !modeSet && telemetry.RecordOnly(st) {
		return protectionAnswer(app, "", protectionOnCopy), nil
	}
	blocking, except := telemetry.BlockProbes(st), telemetry.ProbesExcept(st)
	if probesSet {
		blocking = probes == telemetry.ProbesBlock
	}
	if exceptSet {
		except = set["protection_probes_except"]
	}
	var lines []string
	if modeSet || len(change) == 0 {
		lines = append(lines, protectionOffCopy)
	}
	if blocking {
		lines = append(lines, protectionProbesOn)
	} else if probesSet {
		lines = append(lines, protectionProbesOff)
	}
	switch {
	case except != "" && blocking:
		lines = append(lines, protectionExcept)
	case except != "":
		lines = append(lines, protectionExceptOff)
	case exceptSet:
		lines = append(lines, protectionExceptNone)
	}
	return protectionAnswer(app, except, lines...), nil
}

// protectionStep is one PUT: its body, and the flags it carries for an error.
type protectionStep struct {
	flags []string
	body  map[string]any
}

func (p *protectionStep) add(flag, key string, value any) {
	if p.body == nil {
		p.body = map[string]any{}
	}
	p.flags, p.body[key] = append(p.flags, flag), value
}

// protectionSteps is change as the PUTs to make, in order. With no exceptions
// in it that is one. The exceptions go in a PUT of their own: a console from
// before them would ignore them beside block probes and turn that on without
// them. What blocks less goes before them and what blocks more after, so no
// page is refused part way that was served before and will be after. When
// the exceptions were lost nothing is being refused as a probe, so they go
// first: an older console then refuses them before it can rewrite anything.
func protectionSteps(change map[string]string, lost bool) []protectionStep {
	var down, except, up protectionStep
	list, exceptSet := change["except"]
	if exceptSet {
		except.add("--except", "protection_probes_except", list)
	}
	step := func(blocksLess bool) *protectionStep {
		if exceptSet && blocksLess && !lost {
			return &down
		}
		return &up
	}
	if mode, ok := change["mode"]; ok {
		step(mode == telemetry.ProtectRecordOnly).add("--record-only", "protection", map[string]string{"mode": mode})
	}
	if probes, ok := change["probes"]; ok {
		step(probes == "").add("--block-probes", "protection_probes", probes)
	}
	return slices.DeleteFunc([]protectionStep{down, except, up}, func(p protectionStep) bool { return p.body == nil })
}

// protectionSet makes change's PUTs and returns what the console said it set.
func protectionSet(ctx context.Context, sess *apiSession, acct apiAcct, app string, change map[string]string, lost bool) (map[string]string, error) {
	set, done := map[string]string{}, []string(nil)
	for _, p := range protectionSteps(change, lost) {
		got, err := protectionPut(ctx, sess, acct, app, p.body)
		if err != nil && done != nil {
			return nil, fmt.Errorf("%s is set, but %s is not: %w", strings.Join(done, " and "), strings.Join(p.flags, " and "), err)
		} else if err != nil {
			return nil, err
		}
		maps.Copy(set, got)
		done = append(done, p.flags...)
	}
	return set, nil
}

// protectionPut sends one body and returns the reply. A console from before
// block probes or its exceptions answers a body holding only that with
// "nothing to set", and ignores it beside something it knows, so that
// answer, or a reply that doesn't name it back, is an older console.
func protectionPut(ctx context.Context, sess *apiSession, acct apiAcct, app string, put map[string]any) (map[string]string, error) {
	flag, key := "--block-probes", "protection_probes"
	if _, ok := put["protection_probes_except"]; ok {
		flag, key = "--except", "protection_probes_except"
	}
	_, named := put[key]
	status, body, err := sess.putJSON(ctx, apiPath(acct, app, "/telemetry"), put)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		err := apiErrorFromBody(status, body)
		if named && status == http.StatusBadRequest && strings.Contains(err.Error(), "nothing to set") {
			return nil, fmt.Errorf(protectionOldConsole, sess.console, flag)
		}
		return nil, err
	}
	var set map[string]string
	if err := json.Unmarshal(body, &set); err != nil {
		return nil, fmt.Errorf("unreadable response: %w", err)
	}
	if _, ok := set[key]; named && !ok {
		return nil, fmt.Errorf(protectionOldConsole, sess.console, flag)
	}
	return set, nil
}

// protectionAnswer is lines about app and its exceptions, one to a line.
func protectionAnswer(app, except string, lines ...string) string {
	return strings.NewReplacer("{app}", app, "{paths}", strings.ReplaceAll(except, ",", ", ")).Replace(strings.Join(lines, "\n") + "\n")
}
