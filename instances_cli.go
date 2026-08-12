// The `carlos instances` verb family beyond the bare box-side listing:
//
//   - `enable` — the app's opt-in to instance provisioning (spec §3.1).
//     Two modes, resolved credential-first like ship/promote (apimode.go):
//     store mode writes apps/<sqid>/<app>/instances.json via
//     provision.PutManifest with every field under the operator's hand;
//     API mode (issue #66) asks the console, which pins the manifest's
//     domain to the account's own platform subdomain — so a member can
//     bring an app live on <app>.<sqid>.<apps-domain> with a login alone,
//     and custom domains stay an operator act.
//   - `create` / `list` / `delete` — the CLI front over the console's
//     instance-record verbs (spec §9's "natural follow-up slice", built
//     here because the records were otherwise API-only: the one
//     day-to-day surface with no carlos command). API mode ONLY: a
//     record is a console-authorized write, and the box-side operator
//     equivalent has always been `carlos add`.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

const instancesEnableUsage = `usage: carlos instances enable -app <a> [flags]

Signed-in mode (carlos auth login; no CARLOS_DEPLOYMENT_* env): the console
writes the manifest, and pins its domain to your account's own platform
subdomain (<sqid>.<apps-domain>). -domain, -pool and -regions are operator,
store-mode flags and are refused here.

Store mode (CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR set): every field
is the operator's call, and -domain is required.

flags:
  -app        <a>         app whose instances this enables (required)
  -domain     <d>          every instance host must be exactly one DNS label
                           + "." + this domain (store mode: required;
                           signed-in mode: refused — the console pins it)
  -pool       <p>          pool stamped into every record at create (store
                           mode only; default: "", the shared pool)
  -channel    <c>          release channel stamped into every record at
                           create (store-mode default "stable"; signed-in
                           mode: omitted = preserve what the manifest holds)
  -regions    <r1,r2,...>  allow-list for a record's region (store mode
                           only); empty (default) = any shape-valid region
  -seed       "args..."    argv of the app's first-boot init command,
                           whitespace-split via strings.Fields — shell-word
                           semantics (quoting, escaping) are deliberately NOT
                           supported here; anything richer belongs in the app
  -account    <a>          account (sqid or name) the app belongs to
                           (default "ops")
  -account-id <id>         account sqid, matched as a sqid ONLY — supersedes
                           -account
  -console    <origin>     console to enable through (signed-in mode only;
                           default: the only logged-in one)

Writing this manifest is the app's opt-in to instance provisioning: absence
means the feature does not exist for the app, and the API refuses creates
until this is set (spec §3.1).
`

func runInstancesEnable(args []string) {
	fs := flag.NewFlagSet("instances enable", flag.ExitOnError)
	app := fs.String("app", "", "app whose instances this enables")
	domain := fs.String("domain", "", "instance host domain suffix (store mode only)")
	pool := fs.String("pool", "", "pool stamped into every record at create (store mode only)")
	// Default "" so signed-in mode can tell "unset" from "asked for": an
	// omitted -channel must preserve whatever the manifest already carries,
	// not silently reset it to stable. Store mode applies the documented
	// "stable" default below, so its behaviour is unchanged.
	channel := fs.String("channel", "", "release channel stamped into every record at create")
	regions := fs.String("regions", "", "comma-separated region allow-list (store mode only); empty = any shape-valid region")
	seed := fs.String("seed", "", "argv of the app's first-boot init command, whitespace-split (strings.Fields)")
	consoleFlag := fs.String("console", "", "console to enable through (signed-in mode only; default: the only logged-in one)")
	acctRaw, acctIDRaw, acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" {
		log.Fatal(instancesEnableUsage)
	}
	if !release.ValidApp(*app) {
		log.Fatalf("carlos instances enable: %q is not a valid app name", *app)
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess != nil {
		// Signed-in mode. The three operator fields are refused rather than
		// ignored — a flag that silently did nothing would read as policy
		// applied.
		for _, f := range []string{"domain", "pool", "regions"} {
			if set[f] {
				log.Fatalf("carlos instances enable: -%s is an operator, store-mode flag — the console pins the manifest to your account's platform subdomain. Set CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR to enable in store mode instead", f)
			}
		}
		var channelReq *string
		if set["channel"] {
			channelReq = channel
		}
		var seedReq *[]string
		if set["seed"] {
			// parseSeed("") is an empty (non-nil after this) argv: an explicit
			// -seed "" clears the manifest's seed, matching -channel's
			// explicit-vs-absent split.
			argv := parseSeed(*seed)
			if argv == nil {
				argv = []string{}
			}
			seedReq = &argv
		}
		acct := resolvedAccount(sess, acctRaw, acctIDRaw)
		printUsing(stdout, sess)
		m, err := sess.instancesEnable(context.Background(), acct, *app, channelReq, seedReq)
		if err != nil {
			log.Fatalf("instances enable: %v", err)
		}
		fmt.Fprintf(stdout, "%s for %s under %s\n", colorFor(stdout).ok("enabled instances"), m.App, m.Domain)
		mutedf(stdout, "  first instance: carlos instances create -app %s -host <label>.%s\n", m.App, m.Domain)
		return
	}

	// Store mode — the operator path, unchanged: an ABSENT -channel takes
	// the documented "stable" default, while an explicitly empty one stays
	// the "not a valid channel" refusal it has always been (the flag's
	// default moved from "stable" to "" for the signed-in mode's
	// preserve-vs-replace split; set[] is what keeps the two cases apart).
	if *domain == "" {
		log.Fatal(instancesEnableUsage)
	}
	if *channel == "" && !set["channel"] {
		*channel = "stable"
	}
	// A domain is dot-joined labels with no suffix of its own to check
	// against (unlike a host, which is validated against ITS domain by
	// provision.ValidHost) — ValidHostShape is exactly that shape check,
	// refusing a hostile domain before it is ever stamped into a manifest
	// every future host gets checked against.
	if !provision.ValidHostShape(*domain) {
		log.Fatalf("carlos instances enable: %q is not a valid domain", *domain)
	}
	if !provision.ValidPool(*pool) {
		log.Fatalf("carlos instances enable: %q is not a valid pool", *pool)
	}
	if !release.ValidChannel(*channel) {
		log.Fatalf("carlos instances enable: %q is not a valid channel", *channel)
	}
	var regionList []string
	if *regions != "" {
		for _, r := range strings.Split(*regions, ",") {
			r = strings.TrimSpace(r)
			if r == "" || !provision.ValidRegion(r) {
				log.Fatalf("carlos instances enable: %q is not a valid region", r)
			}
			regionList = append(regionList, r)
		}
	}
	m := provision.Manifest{
		Schema:  1,
		App:     *app,
		Domain:  *domain,
		Pool:    *pool,
		Channel: *channel,
		Regions: regionList,
		Seed:    parseSeed(*seed),
	}
	if err := instancesEnable(context.Background(), openStore(), acctOf(), *app, m); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s for %s under %s\n", colorFor(os.Stdout).ok("enabled instances"), *app, *domain)
}

// parseSeed splits -seed's raw value on whitespace (strings.Fields) into the
// manifest's Seed argv. Shell-word semantics — quoting, escaping, anything
// beyond a flat whitespace-separated argv — are deliberately NOT supported:
// this flag is shell-word-free by contract, and anything richer belongs in
// the app's own first-boot init command, not in this flag's parsing.
func parseSeed(raw string) []string {
	return strings.Fields(raw)
}

// instancesEnable is the core store-mode `carlos instances enable` writes
// through — separated from flag parsing/validation above so a test can call
// it directly against a release.Store, the same shape provision_test.go's
// TestManifestRoundTrip exercises PutManifest with.
func instancesEnable(ctx context.Context, s release.Store, acct, app string, m provision.Manifest) error {
	return provision.PutManifest(ctx, s, acct, app, m)
}

const instancesRecordsUsage = `usage: carlos instances create -app <a> -host <h> [-region <r>] [-channel <c>]
       carlos instances list   -app <a> [-match <substr>] [-health <slug>]
       carlos instances delete -app <a> -host <h>

Signed-in only (carlos auth login): instance records are console-authorized
writes — the console checks the host against the app's manifest and the
box's reconcile pass materializes the route. Common flags:

  -account    <a>       account (sqid or name; default "ops")
  -account-id <id>      account sqid, matched as a sqid ONLY
  -console    <origin>  console to act through (default: the only logged-in one)

list-only flags:

  -match  <substr>  only hosts containing this substring
  -health <slug>    only this state: running, serving, setting-up, asleep,
                     no-readings, not-responding, failed

Operators placing routes by hand on a box use carlos add, not this.
`

// requireAPISession resolves signed-in mode for the record verbs, refusing
// direct mode by name: there IS no store-mode record write (the console is
// the door, spec §9), and the operator equivalent is a different verb.
func requireAPISession(verb, consoleFlag string) *apiSession {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatalf("carlos instances %s works through a console, and this shell is in direct bucket mode\n"+
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). Instance records are\n"+
			"console-authorized writes; unset the store env and run: carlos auth login -console <url>.\n"+
			"To place a route by hand on THIS box, use carlos add instead", verb)
	}
	return sess
}

func runInstancesCreate(args []string) {
	fs := flag.NewFlagSet("instances create", flag.ExitOnError)
	app := fs.String("app", "", "app the instance belongs to")
	host := fs.String("host", "", "instance host — one DNS label + \".\" + the app's instance domain")
	region := fs.String("region", "", "region code for the record (subject to the manifest's allow-list)")
	channel := fs.String("channel", "", "release channel the instance follows (default: the manifest's, then stable)")
	consoleFlag := fs.String("console", "", "console to create through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes -account")
	fs.Parse(args)
	if *app == "" || *host == "" {
		log.Fatal(instancesRecordsUsage)
	}
	sess := requireAPISession("create", *consoleFlag)
	printUsing(stdout, sess)
	rec, err := sess.instanceCreate(context.Background(), resolvedAccount(sess, acctRaw, acctIDRaw), *app,
		strings.TrimSpace(*host), strings.TrimSpace(*region), strings.TrimSpace(*channel))
	if err != nil {
		log.Fatalf("instances create: %v", err)
	}
	fmt.Fprintf(stdout, "%s %s (channel %s)\n", colorFor(stdout).ok("created instance"), rec.Host, rec.Channel)
	mutedf(stdout, "  the host comes live on the next reconcile pass on its box")
}

func runInstancesList(args []string) {
	fs := flag.NewFlagSet("instances list", flag.ExitOnError)
	app := fs.String("app", "", "app whose instance records to list")
	match := fs.String("match", "", "only hosts containing this substring")
	health := fs.String("health", "", "only this state: running, serving, setting-up, asleep, no-readings, not-responding, failed")
	consoleFlag := fs.String("console", "", "console to list through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes -account")
	fs.Parse(args)
	if *app == "" {
		log.Fatal(instancesRecordsUsage)
	}
	sess := requireAPISession("list", *consoleFlag)
	recs, truncated, total, err := sess.instanceList(context.Background(), resolvedAccount(sess, acctRaw, acctIDRaw), *app, *match, *health)
	if err != nil {
		log.Fatalf("instances list: %v", err)
	}
	w := newTable(stdout)
	fmt.Fprintln(w, "HOST\tREGION\tCHANNEL\tPOOL\tVERSION\tHEALTH\tCREATED\tBY")
	for _, r := range recs {
		rowHealth := r.Health
		if rowHealth == "" {
			rowHealth = "—" // an old console: the field predates it, not "unhealthy"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Host, r.Region, r.Channel, r.Pool, r.StagedVersion, rowHealth, r.CreatedAt, r.CreatedBy)
	}
	w.Flush()
	if truncated {
		mutedf(stdout, "(truncated at 500 records)")
	}
	// total is the server's count of every record matching -match/-health, not
	// just the page returned above — worth a line only when a filter is
	// active AND the console actually reported one (a pre-Task-9 console
	// sends no "total" field, which decodes as 0; treated as unknown here
	// rather than "zero matches", since len(recs) itself already proves that
	// wrong whenever recs is non-empty).
	if (*match != "" || *health != "") && total > len(recs) {
		mutedf(stdout, "(showing %d of %d matches)", len(recs), total)
	}
}

func runInstancesDelete(args []string) {
	fs := flag.NewFlagSet("instances delete", flag.ExitOnError)
	app := fs.String("app", "", "app the instance belongs to")
	host := fs.String("host", "", "instance host whose record to retire")
	consoleFlag := fs.String("console", "", "console to delete through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes -account")
	fs.Parse(args)
	if *app == "" || *host == "" {
		log.Fatal(instancesRecordsUsage)
	}
	sess := requireAPISession("delete", *consoleFlag)
	printUsing(stdout, sess)
	if err := sess.instanceDelete(context.Background(), resolvedAccount(sess, acctRaw, acctIDRaw), *app, strings.TrimSpace(*host)); err != nil {
		log.Fatalf("instances delete: %v", err)
	}
	fmt.Fprintf(stdout, "%s %s — its route retires on the next reconcile pass; parked data stays\n",
		colorFor(stdout).ok("deleted instance"), *host)
}
