// The `carlos ratelimit` verb family: the per-instance rate limits an owner
// sets on their own app (spec docs/superpowers/specs/2026-10-24-edge-rate-limit-design.md
// §5.4). API mode only, like `carlos gate`: a limit is a console-authorized
// write with an audit row.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/ratelimit"
)

// Every string this verb prints, each named by its approved copy id. The
// {name} words are filled in by ratelimitCopy.
const (
	// cli.ratelimit.usage
	ratelimitUsage = `usage: carlos ratelimit <show|set|clear> [flags]

  show  -app <a> [-host <h>]
                  the limits on the app's instances (or one host), the
                  plan's ceiling if there is one, and the last day's refusals
  set   -app <a> [-host <h>] [-busy-at N] [-share N] [-rate N] [-burst N]
        [-path /prefix:share=N,rate=N,burst=N]... [-remove-path /prefix]...
                  change only the values you name; the rest stay as they are
  clear -app <a> [-host <h>]
                  go back to the platform's defaults

  -busy-at N      the app counts as busy at N requests in flight (default 64)
  -share N        while busy, each address may have N in flight (default 16)
  -rate N         backstop: N requests a second from one address (default 300)
  -burst N        backstop: bursts of up to N on top of the rate (default 1000)
  -path           different numbers for one path prefix, such as /api/

  -account    <a>       account (sqid or name; default "ops")
  -account-id <id>      account sqid, matched as a sqid ONLY
  -console    <origin>  console to act through (default: the only logged-in one)

Signed-in only (carlos auth login). A quiet app is never limited except by
the backstop, which only a flood from one address reaches. When the app is
busy, the addresses with the most requests in flight are turned away first.
The box picks a change up within seconds of the next converge tick.
`
	ratelimitShowBusyAt  = "busy at              {n} requests in flight"                                                    // cli.ratelimit.show.busyAt
	ratelimitShowShare   = "per address, busy    {n} requests in flight"                                                    // cli.ratelimit.show.share
	ratelimitShowBackstp = "backstop             {rate} a second, bursts of {burst}"                                        // cli.ratelimit.show.backstop
	ratelimitShowPath    = "{prefix}  {share} in flight per address when busy, backstop {rate} a second, bursts of {burst}" // cli.ratelimit.show.path
	ratelimitShowDefault = "(default)"                                                                                      // cli.ratelimit.show.default
	ratelimitShowCapped  = "(the plan caps this; you set {set})"                                                            // cli.ratelimit.show.capped
	ratelimitShowCounts  = "last 24 hours        {shed} turned away while busy, {ceiling} over the backstop"                // cli.ratelimit.show.counts
	ratelimitShowCeiling = "plan ceiling         {parts}"                                                                   // cli.ratelimit.show.ceiling
	ratelimitCeilShare   = "share {n}"                                                                                      // cli.ratelimit.show.ceiling.share
	ratelimitCeilRate    = "{n} a second"                                                                                   // cli.ratelimit.show.ceiling.rate
	ratelimitCeilBurst   = "bursts of {n}"                                                                                  // cli.ratelimit.show.ceiling.burst
	ratelimitSetOK       = "rate limit set on"                                                                              // cli.ratelimit.set.ok
	ratelimitSetBad      = "rate limit not set on"                                                                          // cli.ratelimit.set.bad
	ratelimitClearOK     = "rate limit back to defaults on"                                                                 // cli.ratelimit.clear.ok
	ratelimitClearBad    = "rate limit not cleared on"                                                                      // cli.ratelimit.clear.bad
	ratelimitPickup      = "the box picks it up within seconds of the next converge tick"                                   // cli.ratelimit.pickup
	ratelimitBadPath     = "-path {value}: want /prefix:share=N,rate=N,burst=N, naming any of the three"                    // cli.ratelimit.badPath
	ratelimitConsoleOld  = "this console does not know about rate limits yet. It needs a newer carlos."                     // cli.ratelimit.consoleTooOld
)

// ratelimitCopy fills the {name} words of an approved string.
func ratelimitCopy(text string, pairs ...string) string {
	for i := 0; i+1 < len(pairs); i += 2 {
		text = strings.ReplaceAll(text, "{"+pairs[i]+"}", pairs[i+1])
	}
	return text
}

// ratelimitCommand is `carlos ratelimit`: show, set and clear, and
// log.Fatal(ratelimitUsage) bare or for any other word.
func ratelimitCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "ratelimit",
		Audience: cust,
		Children: []*clireg.Node{
			raw("show", cust, runRatelimitShow),
			raw("set", cust, runRatelimitSet),
			raw("clear", cust, runRatelimitClear),
		},
		Fallback: func(args, consumed []string) {
			log.Fatal(ratelimitUsage)
		},
	}
}

func requireRatelimitAPISession(consoleFlag string) *apiSession {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal("carlos ratelimit works through a console, and this shell is in direct bucket mode\n" +
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). A rate limit is a console write with an\n" +
			"audit row. Unset the store env and run: carlos auth login -console <url>.")
	}
	return sess
}

func ratelimitFlags(name string) (*flag.FlagSet, *string, *string, *string, *string, *string) {
	fs := flag.NewFlagSet("ratelimit "+name, flag.ExitOnError)
	// -h and a bad flag print the approved usage text and nothing the flag
	// package would generate from descriptions.
	fs.Usage = func() { fmt.Fprint(fs.Output(), ratelimitUsage) }
	app := appFlag(fs, "")
	host := fs.String("host", "", "")
	consoleFlag := consoleOption(fs, "")
	acctRaw := fs.String("account", "", "")
	acctIDRaw := fs.String("account-id", "", "")
	return fs, app, host, consoleFlag, acctRaw, acctIDRaw
}

// ratelimitHosts is the hosts a verb acts on: -host alone, else every
// instance record of the app, from the same lister the gate verb uses.
//
// truncated is the console's word that the list stopped at its record cap
// (paging cannot go past it), so the hosts returned are not all of them.
func ratelimitHosts(sess *apiSession, acct apiAcct, app, host string) (hosts []string, truncated bool) {
	if host != "" {
		return []string{host}, false
	}
	recs, truncated, _, err := sess.instanceList(context.Background(), acct, app, "", "")
	if err != nil {
		log.Fatalf("ratelimit: list instances: %v", err)
	}
	if len(recs) == 0 {
		log.Fatalf("ratelimit: %s has no instances", app)
	}
	hosts = make([]string, 0, len(recs))
	for _, r := range recs {
		hosts = append(hosts, r.Host)
	}
	return hosts, truncated
}

// ratelimitTruncatedNote ends a fan-out that did not cover every instance:
// it says the list was cut (the same note `carlos instances list` gives),
// and counts as a failure so the exit status is not a clean 0.
func ratelimitTruncatedNote(w io.Writer, truncated bool) (failed int) {
	if truncated {
		mutedf(w, "%s", instancesTruncatedNote)
		return 1
	}
	return 0
}

func runRatelimitShow(args []string) {
	fs, app, host, consoleFlag, acctRaw, acctIDRaw := ratelimitFlags("show")
	fs.Parse(args)
	sess := requireRatelimitAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, ratelimitUsage)
	hosts, truncated := ratelimitHosts(sess, acct, app2, strings.TrimSpace(*host))
	failed := ratelimitShow(sess, acct, app2, hosts, stdout)
	failed += ratelimitTruncatedNote(stdout, truncated)
	if failed > 0 {
		os.Exit(1)
	}
}

// ratelimitShow prints each host's limits and returns how many it could not
// read. A host that fails does not stop the rest.
func ratelimitShow(sess *apiSession, acct apiAcct, app string, hosts []string, w io.Writer) (failed int) {
	for _, h := range hosts {
		rl, err := sess.instanceRateLimit(context.Background(), acct, app, h)
		if err != nil {
			failed++
			fmt.Fprintf(w, "%s: %v\n", h, err)
			continue
		}
		printRateLimit(w, rl)
	}
	return failed
}

// printRateLimit is one host: its name on its own line, then the busy
// point, the per-address share, the backstop, one line per path rule and the
// counts, each indented two spaces. A value the owner left unset is marked
// as the default; one the plan ceiling lowered carries what the owner set.
func printRateLimit(w io.Writer, rl apiRateLimit) {
	n := func(v int) string { return strconv.Itoa(v) }
	set, eff := rl.Settings, rl.Effective
	lines := []string{}

	busy := ratelimitCopy(ratelimitShowBusyAt, "n", n(eff.BusyAt))
	if set.BusyAt == 0 {
		busy += " " + ratelimitShowDefault
	}
	lines = append(lines, busy)

	share := ratelimitCopy(ratelimitShowShare, "n", n(eff.Base.ClientShare))
	switch {
	case set.ClientShare == 0:
		share += " " + ratelimitShowDefault
	case eff.Base.ClientShare < set.ClientShare:
		share += " " + ratelimitCopy(ratelimitShowCapped, "set", n(set.ClientShare))
	}
	lines = append(lines, share)

	backstop := ratelimitCopy(ratelimitShowBackstp, "rate", n(eff.Base.Rate), "burst", n(eff.Base.Burst))
	switch {
	case set.Rate == 0 && set.Burst == 0:
		backstop += " " + ratelimitShowDefault
	case (set.Rate != 0 && eff.Base.Rate < set.Rate) || (set.Burst != 0 && eff.Base.Burst < set.Burst):
		// What the owner asked for: their own numbers, the default where
		// they named only one of the two.
		asked := ratelimit.Defaults.Rule
		if set.Rate != 0 {
			asked.Rate = set.Rate
		}
		if set.Burst != 0 {
			asked.Burst = set.Burst
		}
		// The numbers in the backstop line's own words, without its label.
		words := ratelimitShowBackstp[strings.Index(ratelimitShowBackstp, "{rate}"):]
		backstop += " " + ratelimitCopy(ratelimitShowCapped, "set",
			ratelimitCopy(words, "rate", n(asked.Rate), "burst", n(asked.Burst)))
	}
	lines = append(lines, backstop)

	if c := ratelimitCeilingLine(rl.Ceiling); c != "" {
		lines = append(lines, c)
	}

	for _, p := range eff.Paths {
		lines = append(lines, ratelimitCopy(ratelimitShowPath, "prefix", p.Prefix,
			"share", n(p.ClientShare), "rate", n(p.Rate), "burst", n(p.Burst)))
	}
	lines = append(lines, ratelimitCopy(ratelimitShowCounts,
		"shed", strconv.FormatInt(rl.Counts.Shed, 10), "ceiling", strconv.FormatInt(rl.Counts.Ceiling, 10)))

	fmt.Fprintln(w, rl.Host)
	for _, l := range lines {
		fmt.Fprintln(w, "  "+l)
	}
}

// ratelimitCeilingLine is the plan ceiling's one line: the numbers the plan
// sets, in the order share, rate, burst, and nothing when the plan sets none
// (a null ceiling, or one whose fields are all zero).
func ratelimitCeilingLine(c *ratelimit.Rule) string {
	if c == nil {
		return ""
	}
	var parts []string
	if c.ClientShare != 0 {
		parts = append(parts, ratelimitCopy(ratelimitCeilShare, "n", strconv.Itoa(c.ClientShare)))
	}
	if c.Rate != 0 {
		parts = append(parts, ratelimitCopy(ratelimitCeilRate, "n", strconv.Itoa(c.Rate)))
	}
	if c.Burst != 0 {
		parts = append(parts, ratelimitCopy(ratelimitCeilBurst, "n", strconv.Itoa(c.Burst)))
	}
	if len(parts) == 0 {
		return ""
	}
	return ratelimitCopy(ratelimitShowCeiling, "parts", strings.Join(parts, ", "))
}

// pathFlags collects the repeatable -path and -remove-path values.
type pathFlags []string

func (p *pathFlags) String() string     { return strings.Join(*p, " ") }
func (p *pathFlags) Set(v string) error { *p = append(*p, v); return nil }

// pathEdit is one parsed -path: the rule's numbers and which of them the
// owner named, because a named zero is a reset (the field inherits the base
// rule again) and must not be mistaken for an omitted field.
type pathEdit struct {
	ratelimit.PathRule
	share, rate, burst bool
}

// parseRatelimitPath reads one -path value, /prefix:share=N,rate=N,burst=N,
// naming any non-empty subset of the three.
func parseRatelimitPath(v string) (pathEdit, bool) {
	var p pathEdit
	i := strings.LastIndex(v, ":")
	if i < 0 || !strings.HasPrefix(v, "/") {
		return p, false
	}
	p.Prefix = v[:i]
	seen := map[string]bool{}
	for _, kv := range strings.Split(v[i+1:], ",") {
		k, val, ok := strings.Cut(kv, "=")
		if !ok || seen[k] {
			return p, false
		}
		seen[k] = true
		num, err := strconv.Atoi(val)
		if err != nil || num < 0 {
			return p, false
		}
		switch k {
		case "share":
			p.ClientShare, p.share = num, true
		case "rate":
			p.Rate, p.rate = num, true
		case "burst":
			p.Burst, p.burst = num, true
		default:
			return p, false
		}
	}
	return p, true
}

// overlayRatelimit is cur with only the values the owner named changed. A
// -path naming a prefix that already has a rule changes only the numbers it
// names; the last -path for one prefix wins over an earlier one. Removals
// go first, so a prefix named in both is added fresh. Paths come back in
// prefix order so the PATCH body does not depend on flag order.
func overlayRatelimit(cur ratelimit.Settings, busyAt, share, rate, burst *int, add []pathEdit, remove []string) ratelimit.Settings {
	out := cur
	if busyAt != nil {
		out.BusyAt = *busyAt
	}
	if share != nil {
		out.ClientShare = *share
	}
	if rate != nil {
		out.Rate = *rate
	}
	if burst != nil {
		out.Burst = *burst
	}
	byPrefix := map[string]ratelimit.PathRule{}
	for _, p := range cur.Paths {
		byPrefix[p.Prefix] = p
	}
	for _, pre := range remove {
		delete(byPrefix, pre)
	}
	last := map[string]pathEdit{}
	for _, p := range add {
		last[p.Prefix] = p
	}
	for pre, e := range last {
		r := byPrefix[pre] // the zero rule when the prefix is new
		r.Prefix = pre
		if e.share {
			r.ClientShare = e.ClientShare
		}
		if e.rate {
			r.Rate = e.Rate
		}
		if e.burst {
			r.Burst = e.Burst
		}
		byPrefix[pre] = r
	}
	out.Paths = nil
	for _, p := range byPrefix {
		out.Paths = append(out.Paths, p)
	}
	sort.Slice(out.Paths, func(i, j int) bool { return out.Paths[i].Prefix < out.Paths[j].Prefix })
	return out
}

func runRatelimitSet(args []string) {
	fs, app, host, consoleFlag, acctRaw, acctIDRaw := ratelimitFlags("set")
	busyAt := fs.Int("busy-at", 0, "")
	share := fs.Int("share", 0, "")
	rate := fs.Int("rate", 0, "")
	burst := fs.Int("burst", 0, "")
	var paths, removes pathFlags
	fs.Var(&paths, "path", "")
	fs.Var(&removes, "remove-path", "")
	fs.Parse(args)

	given := map[string]*int{}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "busy-at":
			given[f.Name] = busyAt
		case "share":
			given[f.Name] = share
		case "rate":
			given[f.Name] = rate
		case "burst":
			given[f.Name] = burst
		}
	})
	// A malformed -path is refused before anything is read or sent.
	var add []pathEdit
	for _, v := range paths {
		p, ok := parseRatelimitPath(v)
		if !ok {
			fmt.Fprintln(os.Stderr, ratelimitCopy(ratelimitBadPath, "value", v))
			os.Exit(2)
		}
		add = append(add, p)
	}
	if len(given) == 0 && len(add) == 0 && len(removes) == 0 {
		log.Fatal(ratelimitUsage)
	}

	sess := requireRatelimitAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, ratelimitUsage)
	hosts, truncated := ratelimitHosts(sess, acct, app2, strings.TrimSpace(*host))
	failed := ratelimitApply(sess, acct, app2, hosts, func(cur ratelimit.Settings) ratelimit.Settings {
		return overlayRatelimit(cur, given["busy-at"], given["share"], given["rate"], given["burst"], add, removes)
	}, stdout)
	ratelimitPickupLine(stdout, len(hosts), failed)
	failed += ratelimitTruncatedNote(stdout, truncated)
	if failed > 0 {
		os.Exit(1)
	}
}

func runRatelimitClear(args []string) {
	fs, app, host, consoleFlag, acctRaw, acctIDRaw := ratelimitFlags("clear")
	fs.Parse(args)
	sess := requireRatelimitAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, ratelimitUsage)
	hosts, truncated := ratelimitHosts(sess, acct, app2, strings.TrimSpace(*host))
	failed := ratelimitApply(sess, acct, app2, hosts, nil, stdout)
	ratelimitPickupLine(stdout, len(hosts), failed)
	failed += ratelimitTruncatedNote(stdout, truncated)
	if failed > 0 {
		os.Exit(1)
	}
}

// ratelimitPickupLine says when the change lands, once, and only if it
// landed anywhere.
func ratelimitPickupLine(w io.Writer, hosts, failed int) {
	if failed < hosts {
		mutedf(w, "%s", ratelimitPickup)
	}
}

// ratelimitApply is the set/clear loop: one line per host, and the number
// that failed, which the callers turn into the exit code. A failure on one
// host does not stop the others. change == nil is the clear; otherwise each
// host's current settings are read from its record, not the counts-bearing
// rate-limit GET that show uses, and change returns what to store.
func ratelimitApply(sess *apiSession, acct apiAcct, app string, hosts []string, change func(ratelimit.Settings) ratelimit.Settings, w io.Writer) (failed int) {
	bad, ok := ratelimitSetBad, ratelimitSetOK
	if change == nil {
		bad, ok = ratelimitClearBad, ratelimitClearOK
	}
	ctx := context.Background()
	for _, h := range hosts {
		var next ratelimit.Settings
		var err error
		if change != nil {
			var cur ratelimit.Settings
			if cur, err = sess.instanceRateLimitSettings(ctx, acct, app, h); err == nil {
				next = change(cur)
			}
		}
		if err == nil {
			_, err = sess.instanceSetRateLimit(ctx, acct, app, h, next)
		}
		if err != nil {
			failed++
			fmt.Fprintf(w, "%s %s: %v\n", colorFor(w).bad(bad), h, err)
			continue
		}
		fmt.Fprintf(w, "%s %s\n", colorFor(w).ok(ok), h)
	}
	return failed
}
