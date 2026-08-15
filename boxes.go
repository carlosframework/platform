// The `carlos boxes` verbs: rent, list and remove CARLOS-managed cloud
// instances — the CLI door onto Task 10's console doors
// (internal/console/boxes.go). A managed box is CARLOS's own cloud
// instance, provisioned on the member's behalf at the deployment's catalog
// rate and billed against their account; it dials this console over the
// same "<fleet>/<label>" channel identity a bring-your-own fleet's box
// does (fleets.go), but the fleet, its instance profile and its data
// bucket are all created and torn down by the console — there is nothing
// bucket-direct here, the same posture fleets.go's package doc states.
//
// create is the one verb with real work after its POST: the console
// answers as soon as the launch call returns, before the box has booted,
// installed itself or dialed home — so create POLLS `carlos boxes ls`
// until a fresh heartbeat joins (or gives up and says so). Every other
// carlos command answers once and is done; this one is honest that the
// cloud is still catching up, per CLAUDE.md's rule that a command must
// say exactly what is still pending rather than send anyone to SSM or the
// AWS console to find out.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

const boxesUsage = `usage: carlos boxes <create|ls|rm> [flags]

  create -fleet <name> -region <r> -type <t> [-count n] [-account <sqid|name>]
                  rent n (default 1) managed boxes into fleet <name>
                  (created if it does not already exist), <r>/<t> chosen
                  from the deployment's instance catalog. Waits for each
                  box to report a fresh heartbeat (polling every 5s, up to
                  5 minutes) before printing success and a placement hint —
                  if the wait times out the box may still be booting; the
                  command says so and points at "carlos boxes ls" to
                  re-check, never at an SSM session or the AWS console.

  ls [-account <sqid|name>]
                  list every managed box the account holds, live and
                  terminated, with its type, region, hourly rate and
                  heartbeat freshness.

  rm -fleet <name> -label <l> [-account <sqid|name>]
                  terminate one managed box now. Its fleet's data bucket is
                  PARKED (kept, not deleted) until the date this prints —
                  only once every box in the fleet is gone AND that window
                  has passed is the bucket actually reaped, so there is
                  time to pull data back off first.

  -account <sqid|name>  account the box(es) belong to (default: your only
                        account, or the configured/chosen one) —
                        resolved by the console against your own
                        memberships.
  -account-id <sqid>    account sqid, matched as a sqid ONLY — supersedes
                        -account
  -console <origin>     which logged-in console to use (only needed with
                        several)

Every verb here is signed-in only (carlos auth login) — managed boxes are
console-tracked state, with no bucket-direct fallback.
`

// RunBoxes dispatches the boxes sub-verbs.
func RunBoxes(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, boxesUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "create":
		runBoxesCreate(args[1:])
	case "ls":
		runBoxesList(args[1:])
	case "rm":
		runBoxesRm(args[1:])
	default:
		fmt.Fprint(os.Stderr, boxesUsage)
		os.Exit(1)
	}
}

// boxCreatePollInterval and boxCreatePollTimeout are create's poll cadence
// (5s) and ceiling (5 minutes) — package VARS, not constants, so a test can
// shrink both and observe the timeout path without an actual 5-minute
// sleep. Same injectable-seam pattern shipHTTPClientTimeout uses (auth.go,
// pinned by TestScopedKeysCLI's kind of override in apimode_test.go): save,
// overwrite, restore on cleanup.
var (
	boxCreatePollInterval = 5 * time.Second
	boxCreatePollTimeout  = 5 * time.Minute
)

// boxFreshWindow is the heartbeat age create's poll treats as "up". The
// console can only ever REPORT age at minute resolution (humanAge,
// internal/console/view.go, deliberately: "never seconds" — a snapshot is
// only stale after missed five-minute ticks). "0m" — under a minute old —
// is therefore the freshest bucket this client can ever observe, and the
// nearest available proxy for "just joined" the design's under-30s intent
// can be checked against over the wire.
const boxFreshWindow = time.Minute

func runBoxesCreate(args []string) {
	fs := flag.NewFlagSet("boxes create", flag.ExitOnError)
	fleet := fs.String("fleet", "", "fleet to create the box(es) in (created if it does not already exist)")
	region := fs.String("region", "", "cloud region, from the deployment's instance catalog")
	instanceType := fs.String("type", "", "instance type, from the deployment's instance catalog")
	count := fs.Int("count", 1, "how many boxes to rent")
	acctRaw := fs.String("account", "", "account (sqid or name) to own the box(es) (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes -account")
	consoleFlag := fs.String("console", "", "console to create through (default: the only logged-in one)")
	fs.Parse(args)
	const usage = "usage: carlos boxes create -fleet <name> -region <r> -type <t> [-count n] " +
		"[-account <sqid|name>] [-account-id <sqid>] [-console <origin>]"
	if strings.TrimSpace(*fleet) == "" || strings.TrimSpace(*region) == "" || strings.TrimSpace(*instanceType) == "" {
		log.Fatal(usage)
	}
	if err := validFleetName(*fleet); err != nil {
		log.Fatalf("boxes create: %v", err)
	}
	if *count < 1 {
		log.Fatal("boxes create: -count must be at least 1")
	}
	fleetV, regionV, typeV := strings.TrimSpace(*fleet), strings.TrimSpace(*region), strings.TrimSpace(*instanceType)

	sess := fleetsSignedInSession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	ctx := context.Background()

	created, err := sess.boxesCreate(ctx, acct, fleetV, regionV, typeV, *count)
	if err != nil {
		log.Fatalf("boxes create: %v", err)
	}
	labels := make([]string, 0, len(created))
	for _, b := range created {
		labels = append(labels, b.Label)
	}
	sort.Strings(labels)
	fmt.Fprintf(stdout, "provisioning %d box(es) in %s — waiting for a heartbeat...\n", len(labels), fleetV)

	fresh, err := pollBoxesFresh(ctx, sess, acct, fleetV, labels, boxCreatePollTimeout, boxCreatePollInterval)
	if err != nil {
		log.Fatalf("boxes create: %v", err)
	}

	var missing []string
	for _, l := range labels {
		b, ok := fresh[l]
		if !ok {
			missing = append(missing, l)
			continue
		}
		fmt.Fprintf(stdout, "%s/%s is up (%s in %s, $%.4f/hr)\n", fleetV, l, b.InstanceType, b.Region, b.HourlyUSD)
	}
	if len(missing) == 0 {
		fmt.Fprintf(stdout, "place an app on it: carlos apps place -app <app> -target fleet/%s\n", fleetV)
		return
	}
	// Not an error: the box(es) are provisioned and billing regardless of
	// whether this wait saw a heartbeat — the create call itself already
	// succeeded. Say exactly what was checked and how to check again,
	// never send anyone to SSM or the AWS console (CLAUDE.md).
	fmt.Fprintf(stdout, "%d of %d box(es) in %s reported a heartbeat within %s; still waiting on: %s\n",
		len(fresh), len(labels), fleetV, boxCreatePollTimeout, strings.Join(missing, ", "))
	fmt.Fprintln(stdout, "the box may still be booting — re-check with: carlos boxes ls")
}

// pollBoxesFresh polls `carlos boxes ls` every interval until every label in
// want reports a heartbeat age under boxFreshWindow (or is already gone from
// the account's own listing, e.g. a filtered account — an ordinary GET
// error still aborts loudly), or timeout elapses. Parameterized exactly the
// way watchVersion's own (timeout, interval) pair is (deploy.go) so a test
// drives it directly with millisecond-scale values, no package-level state
// needed for THIS function (runBoxesCreate is what reads the injectable
// package vars above and passes them in).
func pollBoxesFresh(ctx context.Context, sess *apiSession, acct apiAcct, fleet string, want []string, timeout, interval time.Duration) (map[string]apiBoxView, error) {
	need := map[string]bool{}
	for _, l := range want {
		need[l] = true
	}
	fresh := map[string]apiBoxView{}
	deadline := time.Now().Add(timeout)
	for {
		boxes, err := sess.boxesList(ctx, acct)
		if err != nil {
			return fresh, err
		}
		for _, b := range boxes {
			if b.Fleet != fleet || b.Terminated || !need[b.Label] {
				continue
			}
			if age, ok := parseHeartbeatAge(b.HeartbeatAge); ok && age < boxFreshWindow {
				fresh[b.Label] = b
			}
		}
		if len(fresh) == len(need) {
			return fresh, nil
		}
		if time.Now().After(deadline) {
			return fresh, nil
		}
		time.Sleep(interval)
	}
}

// parseHeartbeatAge parses the console's humanAge format ("0m", "1h30m",
// "2d3h" — internal/console/view.go) back into a duration. Its three shapes
// are tried most-specific first (a "d" string always has an "h" after it
// too, so checking "d" before "h" is what keeps "2d3h" from being misread
// as a bare hours string). ("", false) for anything that doesn't parse,
// including the empty string a box with no heartbeat yet reports.
func parseHeartbeatAge(s string) (time.Duration, bool) {
	if s == "" {
		return 0, false
	}
	if i := strings.IndexByte(s, 'd'); i >= 0 {
		days, err := strconv.Atoi(s[:i])
		if err != nil {
			return 0, false
		}
		rest := s[i+1:]
		hj := strings.IndexByte(rest, 'h')
		if hj < 0 {
			return 0, false
		}
		hours, err := strconv.Atoi(rest[:hj])
		if err != nil {
			return 0, false
		}
		return time.Duration(days)*24*time.Hour + time.Duration(hours)*time.Hour, true
	}
	if i := strings.IndexByte(s, 'h'); i >= 0 {
		hours, err := strconv.Atoi(s[:i])
		if err != nil {
			return 0, false
		}
		rest := s[i+1:]
		mj := strings.IndexByte(rest, 'm')
		if mj < 0 {
			return 0, false
		}
		mins, err := strconv.Atoi(rest[:mj])
		if err != nil {
			return 0, false
		}
		return time.Duration(hours)*time.Hour + time.Duration(mins)*time.Minute, true
	}
	if i := strings.IndexByte(s, 'm'); i >= 0 {
		mins, err := strconv.Atoi(s[:i])
		if err != nil {
			return 0, false
		}
		return time.Duration(mins) * time.Minute, true
	}
	return 0, false
}

func runBoxesList(args []string) {
	fs := flag.NewFlagSet("boxes ls", flag.ExitOnError)
	acctRaw := fs.String("account", "", "account (sqid or name) to list boxes for (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes -account")
	consoleFlag := fs.String("console", "", "console to list through (default: the only logged-in one)")
	fs.Parse(args)

	sess := fleetsSignedInSession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	boxes, err := sess.boxesList(context.Background(), acct)
	if err != nil {
		log.Fatalf("boxes ls: %v", err)
	}
	if len(boxes) == 0 {
		fmt.Fprintln(stdout, "no boxes")
		return
	}
	w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "FLEET\tLABEL\tTYPE\tREGION\tRATE\tAGE")
	for _, b := range boxes {
		age := b.HeartbeatAge
		switch {
		case b.Terminated:
			age = "terminated"
		case age == "":
			age = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t$%.4f/hr\t%s\n", b.Fleet, b.Label, b.InstanceType, b.Region, b.HourlyUSD, age)
	}
	w.Flush()
}

func runBoxesRm(args []string) {
	fs := flag.NewFlagSet("boxes rm", flag.ExitOnError)
	fleet := fs.String("fleet", "", "fleet the box belongs to")
	label := fs.String("label", "", "box label to remove")
	acctRaw := fs.String("account", "", "account (sqid or name) the box belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes -account")
	consoleFlag := fs.String("console", "", "console to remove through (default: the only logged-in one)")
	fs.Parse(args)
	const usage = "usage: carlos boxes rm -fleet <name> -label <l> [-account <sqid|name>] " +
		"[-account-id <sqid>] [-console <origin>]"
	if strings.TrimSpace(*fleet) == "" || strings.TrimSpace(*label) == "" {
		log.Fatal(usage)
	}
	if err := validFleetName(*fleet); err != nil {
		log.Fatalf("boxes rm: %v", err)
	}
	if err := validBoxLabel(*label); err != nil {
		log.Fatalf("boxes rm: %v", err)
	}
	fleetV, labelV := strings.TrimSpace(*fleet), strings.TrimSpace(*label)

	sess := fleetsSignedInSession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	res, err := sess.boxesRm(context.Background(), acct, fleetV, labelV)
	if err != nil {
		log.Fatalf("boxes rm: %v", err)
	}
	// Both facts, always — a member acting on only one of these could either
	// think a still-billing box is gone, or go looking for data that is
	// still sitting in the parked bucket.
	if res.Terminated {
		fmt.Fprintf(stdout, "terminated %s/%s\n", fleetV, labelV)
	} else {
		fmt.Fprintf(stdout, "%s/%s had no live instance to terminate (already stopped)\n", fleetV, labelV)
	}
	fmt.Fprintf(stdout, "its fleet's data bucket is parked — kept until %s\n", parkedUntilText(res.ParkedUntil))
}

// parkedUntilText renders the door's RFC3339 parked_until as a plain date
// when it parses, and falls back to the raw string otherwise (an older or
// mismatched console is still worth showing verbatim, not swallowed).
func parkedUntilText(raw string) string {
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return raw
	}
	return t.UTC().Format("2006-01-02")
}
