// The `carlos instances enable` verb: an operator's opt-in for the
// per-app instance-provisioning feature (spec §3.1). Writes
// apps/<sqid>/<app>/instances.json via provision.PutManifest, the
// "carlos env set" pattern applied to the provisioning manifest — same
// CAS-upsert discipline, not create-only, so re-running with a changed
// value updates the manifest in place. Everything else instance-shaped
// (create/list/delete of records themselves) is API-only per spec §9; no
// CLI front for those is built here.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"strings"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

const instancesEnableUsage = `usage: carlos instances enable -app <a> -domain <d> [flags]

flags:
  -app        <a>         app whose instances this enables (required)
  -domain     <d>          every instance host must be exactly one DNS label
                           + "." + this domain (required)
  -pool       <p>          pool stamped into every record at create (default:
                           "", the shared pool)
  -channel    <c>          release channel stamped into every record at
                           create (default "stable"); the request may
                           override channel, never pool
  -regions    <r1,r2,...>  allow-list for a record's region; empty (default)
                           = any shape-valid region
  -seed       "args..."    argv of the app's first-boot init command,
                           whitespace-split via strings.Fields — shell-word
                           semantics (quoting, escaping) are deliberately NOT
                           supported here; anything richer belongs in the app
  -account    <a>          account (sqid or name) the app belongs to
                           (default "ops")
  -account-id <id>         account sqid, matched as a sqid ONLY — supersedes
                           -account

Writing this manifest is the app's opt-in to instance provisioning: absence
means the feature does not exist for the app, and the API refuses creates
until this is set (spec §3.1).
`

func runInstancesEnable(args []string) {
	fs := flag.NewFlagSet("instances enable", flag.ExitOnError)
	app := fs.String("app", "", "app whose instances this enables")
	domain := fs.String("domain", "", "instance host domain suffix")
	pool := fs.String("pool", "", "pool stamped into every record at create")
	channel := fs.String("channel", "stable", "release channel stamped into every record at create")
	regions := fs.String("regions", "", "comma-separated region allow-list; empty = any shape-valid region")
	seed := fs.String("seed", "", "argv of the app's first-boot init command, whitespace-split (strings.Fields)")
	_, _, acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" || *domain == "" {
		log.Fatal(instancesEnableUsage)
	}
	if !release.ValidApp(*app) {
		log.Fatalf("carlos instances enable: %q is not a valid app name", *app)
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
	fmt.Printf("enabled instances for %s under %s\n", *app, *domain)
}

// parseSeed splits -seed's raw value on whitespace (strings.Fields) into the
// manifest's Seed argv. Shell-word semantics — quoting, escaping, anything
// beyond a flat whitespace-separated argv — are deliberately NOT supported:
// this flag is shell-word-free by contract, and anything richer belongs in
// the app's own first-boot init command, not in this flag's parsing.
func parseSeed(raw string) []string {
	return strings.Fields(raw)
}

// instancesEnable is the core `carlos instances enable` writes through —
// separated from flag parsing/validation above so a test can call it
// directly against a release.Store, the same shape provision_test.go's
// TestManifestRoundTrip exercises PutManifest with.
func instancesEnable(ctx context.Context, s release.Store, acct, app string, m provision.Manifest) error {
	return provision.PutManifest(ctx, s, acct, app, m)
}
