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
//   - `create` / `list` / `delete` / `set-upstreams` — the CLI front over
//     the console's instance-record verbs (spec §9's "natural follow-up
//     slice", built here because the records were otherwise API-only: the
//     one day-to-day surface with no carlos command). API mode ONLY: a
//     record is a console-authorized write, and the box-side operator
//     equivalent has always been `carlos add`. set-upstreams is the CLI
//     front over the multi-upstream repoint PATCH (HA design, issue #152):
//     `carlos add` remains the box-local, registry-direct way to place a
//     route by hand — this is its console-authorized, member-facing
//     counterpart for repointing an already-provisioned instance's upstream
//     set without a box shell.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/rolloutwords"
	"github.com/carlosframework/platform/internal/startwords"
	"github.com/carlosframework/platform/internal/updatewords"
)

const instancesEnableUsage = `usage: carlos instances enable --app <a> [flags]

Signed-in mode (carlos auth login; no CARLOS_DEPLOYMENT_* env): the console
writes the manifest, and pins its domain to your account's own platform
subdomain (<sqid>.<apps-domain>). --domain, --pool and --regions are operator,
store-mode flags and are refused here.

Store mode (CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR set): every field
is the operator's call, and --domain is required.

`

// instancesTruncatedNote is the line that says an instance list stopped at
// the console's 500-record cap. `carlos ratelimit` ends a cut fan-out with it too.
const instancesTruncatedNote = "(truncated at 500 records)"

func runInstancesEnable(args []string) {
	fs := flag.NewFlagSet("instances enable", flag.ExitOnError)
	app := appFlag(fs, "app whose instances this enables")
	domain := fs.String("domain", "", "instance host domain suffix (store mode: required; signed-in mode: refused — the console pins it)")
	pool := fs.String("pool", "", "pool stamped into every record at create (store mode only)")
	// Default "" so signed-in mode can tell "unset" from "asked for": an
	// omitted --channel must preserve whatever the manifest already carries,
	// not silently reset it to stable. Store mode applies the documented
	// "stable" default below, so its behaviour is unchanged.
	channel := channelFlag(fs, "release channel stamped into every record at create (store-mode default stable; signed-in mode: omitted preserves the manifest's)")
	regions := fs.String("regions", "", "comma-separated region allow-list (store mode only); empty = any shape-valid region")
	seed := fs.String("seed", "", "argv of the app's first-boot init command, whitespace-split (strings.Fields)")
	// A bool flag rather than a string, read through flagWasSet for the
	// same absent-vs-explicit split --channel and --seed use: omitting it
	// preserves whatever policy the manifest already carries, and
	// --private-storage=false turns the policy off.
	privateStorage := fs.Bool("private-storage", false, "give every instance of this app a config environment and an object store of its own (issue #412); --private-storage=false turns the policy off")
	storeVersioning := fs.Bool("store-versioning", false, "turn versioning on for every private store made from now on, keeping old versions for 30 days (see carlos store versioning); --store-versioning=false turns this policy off")
	consoleFlag := consoleOption(fs, "console to enable through (signed-in mode only; default: the only logged-in one)")
	acctRaw, acctIDRaw, acctOf := accountFlags(fs)
	fs.Usage = flagUsage(fs, instancesEnableUsage)
	fs.Parse(args)
	if *app != "" && !release.ValidApp(*app) {
		log.Fatalf("carlos instances enable: %q is not a valid app name", *app)
	}
	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess != nil {
		// Signed-in mode. The three operator fields are refused rather than
		// ignored — a flag that silently did nothing would read as policy
		// applied.
		for _, f := range []string{"domain", "pool", "regions"} {
			if flagWasSet(fs, f) {
				log.Fatalf("carlos instances enable: -%s is an operator, store-mode flag — the console pins the manifest to your account's platform subdomain. Set CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR to enable in store mode instead", f)
			}
		}
		var channelReq *string
		if flagWasSet(fs, "channel") {
			channelReq = channel
		}
		var privateStorageReq, storeVersioningReq *bool
		if flagWasSet(fs, "private-storage") {
			privateStorageReq = privateStorage
		}
		if flagWasSet(fs, "store-versioning") {
			storeVersioningReq = storeVersioning
		}
		var seedReq *[]string
		if flagWasSet(fs, "seed") {
			// parseSeed("") is an empty (non-nil after this) argv: an explicit
			// --seed "" clears the manifest's seed, matching --channel's
			// explicit-vs-absent split.
			argv := parseSeed(*seed)
			if argv == nil {
				argv = []string{}
			}
			seedReq = &argv
		}
		printUsing(stdout, sess)
		acct := resolvedAccount(sess, acctRaw, acctIDRaw)
		app2 := resolvedApp(sess, acct, *app, instancesEnableUsage)
		m, err := sess.instancesEnable(context.Background(), acct, app2, channelReq, seedReq, privateStorageReq, storeVersioningReq)
		if err == nil {
			err = storeVersioningEchoed(storeVersioningReq, m)
		}
		if err != nil {
			log.Fatalf("instances enable: %v", err)
		}
		fmt.Fprintf(stdout, "%s for %s under %s\n", colorFor(stdout).ok("enabled instances"), m.App, m.Domain)
		// The policy IN FORCE, from the door's echo, not the flag that was
		// typed: an enable that never mentioned storage still prints what
		// the app does, which is the fact the next create will act on.
		if m.PrivateStorage {
			mutedf(stdout, "  every instance gets its own config environment and object store\n")
		}
		if m.StoreVersioning {
			mutedf(stdout, "  every new private store keeps old versions for 30 days\n")
		}
		mutedf(stdout, "  first instance: carlos instances create --app %s --host <label>.%s\n", m.App, m.Domain)
		return
	}

	// Store mode — the operator path, unchanged: an ABSENT --channel takes
	// the documented "stable" default, while an explicitly empty one stays
	// the "not a valid channel" refusal it has always been (the flag's
	// default moved from "stable" to "" for the signed-in mode's
	// preserve-vs-replace split; flagWasSet is what keeps the two cases
	// apart, and it must be flagWasSet, not a raw fs.Visit set: Visit
	// reports the spelling typed, so -c would read as "absent" and the
	// user's explicit channel would be silently dropped).
	if *app == "" {
		log.Fatal(instancesEnableUsage)
	}
	if *domain == "" {
		log.Fatal(instancesEnableUsage)
	}
	if *channel == "" && !flagWasSet(fs, "channel") {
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
		Schema:         1,
		App:            *app,
		Domain:         *domain,
		Pool:           *pool,
		Channel:        *channel,
		Regions:        regionList,
		Seed:           parseSeed(*seed),
		PrivateStorage: *privateStorage,
	}
	if err := instancesEnable(context.Background(), openStore(), acctOf(), *app, m); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s for %s under %s\n", colorFor(os.Stdout).ok("enabled instances"), *app, *domain)
	if *privateStorage {
		// Store mode writes the manifest straight to the bucket, so nothing
		// checked that this deployment HAS object storage or that the
		// account is approved for it — the console's enable door does both
		// and refuses, but the operator path has no console to ask. Named
		// here so the policy is not discovered to be inert at the first
		// signup.
		mutedf(os.Stdout, "  every instance gets its own config environment and object store\n")
		mutedf(os.Stdout, "  the console minting them needs CARLOS_STORE_BACKEND and an approved store entitlement for this account\n")
	}
}

// parseSeed splits --seed's raw value on whitespace (strings.Fields) into the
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

var instancesRecordsUsage = `usage: carlos instances create --app <a> --host <h> [--region <r>] [--channel <c>]
                                [--kind instance|service|static] [--environment <e>] [--scope <s>]
                                [--addr <a:p,...>] [--health-path <p>] [--health-status <n>]
       carlos instances list            --app <a> [--match <substr>] [--health <slug>]
       carlos instances delete          --app <a> --host <h>
       carlos instances set-upstreams   --app <a> --host <h> [--addrs <a:p,...>]
                                         [--health-path <p>] [--health-status <n>]
       carlos instances set-channel     --app <a> --host <h> --channel <c>
       carlos instances set-environment --app <a> --host <h> --environment <e> [--scope <s>]
       carlos instances set-assets      --app <a> <host> on|off
       carlos instances set-pages       --app <a> <host> on|off
       carlos instances retry           --app <a> <host>
       ` + instancesLabelUsageLine + `
` + updatewords.Text("settings.cli.instances-usage-lines") + `

Signed-in only (carlos auth login): instance records are console-authorized
writes — the console checks the host against the app's manifest and the
box's reconcile pass materializes the route.

create stamps a channel on the record, and prints the one it chose. Named
with --channel it is yours; omitted, it is the app's own enable channel, else
the channel this app's other instances already follow, else its pipeline
entry — where "carlos deploy" lands, so a brand-new app's first instance is
deployable without a passkey. Instances that follow SEVERAL channels are
refused rather than guessed at: pass --channel.

set-channel moves ONE route onto a different release channel. The channel
lives in the instance record, which the box converges the route from every
pass — so this is the verb that changes it, not "carlos route --channel",
which edits a row the next reconcile overwrites. A move that the app's
pipeline gates is proposed and finished in the console, like a promote.

retry clears the failure hold on one instance: the build that failed on its
box is tried again there, as a canary. "carlos promote --retry <version>
<channel>" does the same on every box.

` + instancesLabelHelp + `

` + updatewords.Text("settings.cli.instances-usage-para") + `

--environment binds a route to one of the app's named config bundles
("carlos env environments" lists them; "carlos env --environment <e>" writes
them). Omitted, a route serves the app's default bundle — which matters most
when a route stands ALONGSIDE a live one: config is per-app, so a second
instance inherits values naming the first one's host, and anything the app
keys off a single origin (the Origin header it checks, magic-link URLs, a
WebAuthn RP ID, the cookie Secure flag) fails closed on the new host while
GETs look healthy. set-environment rebinds an existing route the same way,
and for the same reason set-channel exists rather than "carlos route
--environment": the reconciler reverts the box-side edit within seconds.
Restart the instance afterwards to pick the new values up.

set-upstreams-only flags:

  --addrs         <a:p,...>  comma-separated TCP upstream set, host:port each,
                             replacing the record's whole upstream set;
                             omitted leaves the existing set alone, an
                             explicit --addrs "" clears it to empty (refused
                             with a 400 for a kind:instance record — emptying
                             an addr-backed instance route reverts it to a
                             socket-backed shape, and the DerivesPaths rail
                             refuses that transition in place; delete and
                             re-create instead)
  --health-path   <p>        states the WHOLE probe block, replacing whatever
                             was there — NOT a per-field update: a field
                             neither flag names reverts to the platform's own
                             default, even if a prior probe had set it
  --health-status <n>        probe's expected response status; --health-path
                             and --health-status may be given together or
                             alone — either one, given at all, replaces the
                             whole probe (omitting both leaves the existing
                             probe untouched)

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
			"console-authorized writes; unset the store env and run: carlos auth login --console <url>.\n"+
			"To place a route by hand on THIS box, use carlos add instead", verb)
	}
	return sess
}

func runInstancesCreate(args []string) {
	fs := flag.NewFlagSet("instances create", flag.ExitOnError)
	messageFlags := addMutationMessageFlags(fs)
	app := appFlag(fs, "app the instance belongs to")
	host := fs.String("host", "", "instance host — one DNS label + \".\" + the app's instance domain")
	region := fs.String("region", "", flagRegionInstancesCreate)
	channel := channelFlag(fs, "release channel the instance follows (default: the manifest's, then this app's other instances, then its pipeline entry)")
	kind := fs.String("kind", "", "route class: instance (default) | service | static — a static record serves a file tree off the channel pointer and has no process")
	environment := fs.String("environment", "", "named config bundle this route binds to (default: the app's default bundle) — carlos env environments lists them")
	scope := fs.String("scope", "", "the team scope that owns --environment, named explicitly: binding an instance into an environment a team credential owns is a deliberate act (carlos env adopt)")
	addr := fs.String("addr", "", "comma-separated TCP upstream set, host:port each (e.g. 10.0.0.1:8090,10.0.0.2:8090); omitted means the platform's own default upstream")
	healthPath := fs.String("health-path", "", "states the whole probe alongside --health-status: request path (default \"/\"); honoured for a single --addr too")
	healthStatus := fs.Int("health-status", 0, "probe's expected response status (default 200); fields neither flag names take the platform's own defaults")
	consoleFlag := consoleOption(fs, "console to create through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	role := fs.String("role", "", "instance role (default: the serving home); \"replica\" provisions a second instance of the account holding a one-way mirror of it, selling near the buyer — needs --region naming the replica's placement")
	from := fs.String("from", "", "copy this instance's database into the new one. The source must be an instance of the same app, in this console's region")
	at := fs.Int64("at", 0, "with --from, the transaction id to copy at (default: the latest)")
	seedFile := fs.String("seed-file", "", cliSeedFileCopyFlag)
	replicas := fs.String("replicas", "", "comma-separated placement codes the account's replicas live in (the HOME record's opt-in; e.g. ie,uk) — this instance's own replica must be --role replica with --region")
	restore := fs.Bool("restore", false, "bring back a deleted instance on this host with the data it kept: the same app's plain instance, created and deleted after restore was available")
	fs.Usage = flagUsage(fs, instancesRecordsUsage)
	fs.Parse(args)
	if *host == "" {
		log.Fatal(instancesRecordsUsage)
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	addrs := parseAddrList(*addr, set["addr"])
	probe := parseProbeFlags(*healthPath, *healthStatus, set["health-path"], set["health-status"])
	if *restore && (*from != "" || *seedFile != "" || *kind != "" || set["addr"] || *role != "") {
		log.Fatalf("instances create: %s", restoreRefusal(*seedFile))
	}
	if set["at"] && (*at <= 0 || *from == "") {
		log.Fatalf("instances create: %s", "at must be a transaction id, a whole number above 0")
	}
	if msg := seededFlagsRefusal(*from, *seedFile, *kind, set["addr"], *role, *replicas); msg != "" {
		log.Fatalf("instances create: %s", msg)
	}
	sess := requireAPISession("create", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, instancesRecordsUsage)
	message, merr := resolveMutationMessage(fs, messageFlags)
	if merr != nil {
		log.Fatalf("instances create: %v", merr)
	}
	if *from != "" || *seedFile != "" {
		if err := sess.runSeededAny(context.Background(), stdout, acct, app2, strings.TrimSpace(*host), strings.TrimSpace(*region),
			strings.TrimSpace(*channel), strings.TrimSpace(*environment), strings.TrimSpace(*from), *seedFile, uint64(*at), message); err != nil {
			log.Fatalf("instances create: %v", err)
		}
		return
	}
	rec, err := sess.instanceCreateScoped(context.Background(), acct, app2,
		strings.TrimSpace(*host), strings.TrimSpace(*region), strings.TrimSpace(*channel),
		strings.TrimSpace(*kind), strings.TrimSpace(*environment), strings.TrimSpace(*scope), addrs, probe,
		replicaReqFromFlags(*role, *replicas, set["region"]), *restore, message)
	if err != nil {
		log.Fatalf("instances create: %v", err)
	}
	// Only the answer's own word says a restore was accepted: an older
	// console ignores the field and made an ordinary instance.
	accepted := "created instance"
	if *restore && rec.Restore {
		accepted = "restore accepted"
	}
	fmt.Fprintf(stdout, "%s %s\n", colorFor(stdout).ok(accepted),
		instanceCreatedLine(rec, environmentSuffix(rec.Environment)))
	if rec.PrivateStoreBucket != "" {
		mutedf(stdout, "  private storage: bucket %s\n", rec.PrivateStoreBucket)
	}
	if line := instanceRuntimeLine(rec); line != "" {
		mutedf(stdout, "  %s", line)
	}
	if *restore && rec.Restore {
		mutedf(stdout, "  it wakes with whatever data it kept when it was deleted\n")
	}
	mutedf(stdout, "  the host comes live on the next reconcile pass on its box")
}

// seedCopyingLine is what `instances create --from` says when the console
// has reserved the record and the copy begins.
func seedCopyingLine(source, host string) string {
	return fmt.Sprintf("copying %s into %s. A large database can take several minutes.", source, host)
}

// instanceCreatedLine is the text after "created instance" or "canary
// host": today's "host (channel X<env>)" byte for byte from an older
// console, C14 when the console names the place.
// instanceRegionCell is the REGION column (region labels §5 row 16): the
// console's label and its move phrase, else the record's code, which is
// what the column printed before.
func instanceRegionCell(r apiInstanceRecord) string {
	cell := placeOr(r.RegionName, r.Region)
	if p := cleanPlace(r.MovePhrase); p != "" && cleanPlace(r.RegionName) != "" {
		cell += ", " + p
	}
	return cell
}

func instanceCreatedLine(rec apiInstanceRecord, envSuffix string) string {
	// The console's label when it sent one fit to print (region labels §5
	// row 17), else the full place an older console sent.
	place := placeOr(rec.RegionLabel, rec.RegionName)
	if place == "" {
		return fmt.Sprintf("%s (channel %s%s)", rec.Host, rec.Channel, envSuffix)
	}
	return fmt.Sprintf("%s (%s%s)", rec.Host, instanceCreatedSuffix(rec.Channel, place), envSuffix)
}

// replicaReqFromFlags builds the create body's replica slice from the CLI's
// --role/--replicas pair, or nil when neither flag was given — a nil request
// sends neither key, byte-identical to every create before #162 existed.
// The refusals mirror the console door's (checkReplicaCreate): a replica's
// placement IS its --region, the placement set is the HOME record's opt-in
// and rides a PLAIN create, and a replica never carries a set of its own.
// Refusing here names what is missing without a console round trip.
func replicaReqFromFlags(role, replicas string, regionGiven bool) *instanceReplicaReq {
	if role == "" && replicas == "" {
		return nil
	}
	if role != "" && replicas != "" {
		log.Fatal("instances create: --role replica with --replicas: the placement set is the HOME record's opt-in — a replica does not carry one (drop --replicas, or drop --role)")
	}
	if role == "" {
		return &instanceReplicaReq{Set: parseAddrList(replicas, true)}
	}
	if !regionGiven {
		log.Fatal("instances create: --role replica needs --region naming the replica's placement")
	}
	return &instanceReplicaReq{Role: role}
}

// parseAddrList splits a comma-separated --addr/--addrs flag into the wire's
// []string, trimming whitespace and dropping empty elements the same way
// --regions' comma-split does (instances_cli.go's runInstancesEnable). given
// is fs.Visit's "was this flag on the command line at all" — an absent flag
// must return nil (the wire's "leave/default", not an empty, explicit list),
// which a bare `raw == ""` check cannot tell apart from `--addr ""`.
func parseAddrList(raw string, given bool) []string {
	if !given {
		return nil
	}
	var out []string
	for _, a := range strings.Split(raw, ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// parseProbeFlags builds the wire's optional probe block from --health-path/
// --health-status: nil when NEITHER flag was given (leave/default, matching
// parseAddrList's given-vs-absent split), populated when either was — a
// caller may set only the path, only the status, or both, and this is where
// that distinction is made before it reaches the request struct's `omitempty`
// pointer.
func parseProbeFlags(path string, status int, pathGiven, statusGiven bool) *instanceProbeReq {
	if !pathGiven && !statusGiven {
		return nil
	}
	return &instanceProbeReq{Path: strings.TrimSpace(path), Status: status}
}

// upstreamsCell renders the joined per-upstream probe state as "2/3"
// (up/total) — "-" when the record carries none, which is the ordinary case
// for a single-upstream record (the join is omitempty on the wire, so a
// pre-Task-8 console and a plain single-upstream record both decode to a nil
// slice here) and for a talking-to-an-old-console read.
func upstreamsCell(ups []apiUpstreamState) string {
	if len(ups) == 0 {
		return "-"
	}
	up := 0
	for _, u := range ups {
		if u.Up {
			up++
		}
	}
	return fmt.Sprintf("%d/%d", up, len(ups))
}

// apiEgress mirrors the console's apiEgress (internal/console/apistatuslayout.go):
// one host's egress allow as root read it back from its slice, plus the held
// addresses the console's fleet-address report found on a fleet box. The
// instance list sends the member projection instead (the console's
// memberEgress): Allowed, a member State and its fixed Reason, nothing else.
type apiEgress struct {
	Allowed   []string `json:"allowed,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"` // allowed addresses a fleet box now holds
	Refused   []string `json:"refused,omitempty"`
	State     string   `json:"state,omitempty"`
	Detail    string   `json:"detail,omitempty"`
	Reason    string   `json:"reason,omitempty"` // the member projection's fixed reason
	// Names is each granted name as the box resolved it (#1732); the
	// operator view only, absent from an older console.
	Names []apiEgressName `json:"names,omitempty"`
}

// apiEgressName mirrors status.EgressName.
type apiEgressName struct {
	Name         string   `json:"name"`
	Addrs        []string `json:"addrs,omitempty"`
	Error        string   `json:"error,omitempty"`
	FailingSince string   `json:"failing_since,omitempty"`
	Pending      bool     `json:"pending,omitempty"`
	Notes        []string `json:"notes,omitempty"`
}

// Copy for a name's line in the REASON cell (#1732; copy review pending):
// the name and what it opens, then its state when that is not simply in
// force.
const (
	egressNameLine    = "%s -> %s"
	egressNameNone    = "nothing yet"
	egressNameFailing = "%s since %s, keeping the last addresses"
	egressNamePending = "not looked up since the agent started"
)

// egressNameReason is one name's part of the REASON cell, "" for a name
// in force with nothing left out and no failure: the EGRESS cell already
// lists its addresses.
func egressNameReason(n apiEgressName) string {
	var extra []string
	switch {
	case n.Error != "":
		extra = append(extra, fmt.Sprintf(egressNameFailing, n.Error, n.FailingSince))
	case n.Pending:
		extra = append(extra, egressNamePending)
	}
	extra = append(extra, n.Notes...)
	if len(extra) == 0 {
		return ""
	}
	addrs := egressNameNone
	if len(n.Addrs) > 0 {
		addrs = strings.Join(n.Addrs, ",")
	}
	return fmt.Sprintf(egressNameLine, n.Name, addrs) + " (" + strings.Join(extra, "; ") + ")"
}

// Copy (approved by delegation, Luna pass 2026-10-26; #328). egressStateWords maps a
// box's state code (status.HostEgress.State) to the word the EGRESS cell
// shows after "!"; a code missing here shows as sent.
var egressStateWords = map[string]string{
	"failing":      "failing",
	"unreadable":   "policy unreadable",
	"unverifiable": "policy unverifiable",
	"expired":      "policy expired",
	"not_nested":   "box not wholly nested",
	"under_claims": "not yet supported under claims",
	// The member projection's words (instances list).
	"pending":       "pending",
	"not_available": "not available",
}

const (
	egressRefusedWord = "refused"
	egressReasonLabel = "egress: "
)

// egressCell is the EGRESS column (#328): the addresses the instance's slice
// holds, comma-joined, each one a fleet box holds marked "!", or "-" for
// none; then " !<word>" when the allow is not simply in force: the state
// word, else "refused" when the box dropped an entry. nil (an old console,
// or a box that reported nothing for the host) is "-".
func egressCell(e *apiEgress) string {
	if e == nil {
		return "-"
	}
	cell := "-"
	if len(e.Allowed) > 0 {
		held := make([]string, len(e.Allowed))
		for i, a := range e.Allowed {
			held[i] = a
			if slices.Contains(e.Conflicts, a) {
				held[i] = "!" + a
			}
		}
		cell = strings.Join(held, ",")
	}
	switch {
	case e.State != "":
		word, ok := egressStateWords[e.State]
		if !ok {
			word = e.State
		}
		cell += " !" + word
	case len(e.Refused) > 0:
		cell += " !" + egressRefusedWord
	}
	return cell
}

// egressReason is what a REASON cell adds for the host's egress: "egress: "
// and the entries the box refused, then its detail (status --layout), or the
// member projection's fixed reason (instances list); "" when there are none.
func egressReason(e *apiEgress) string {
	if e == nil {
		return ""
	}
	parts := slices.Clone(e.Refused)
	for _, n := range e.Names {
		if r := egressNameReason(n); r != "" {
			parts = append(parts, r)
		}
	}
	for _, p := range []string{e.Detail, e.Reason} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return egressReasonLabel + strings.Join(parts, "; ")
}

const (
	instancesListHeader    = "HOST\tREGION\tCHANNEL\tPOOL\tINSTALLED\tSERVING\tHEALTH\tUPSTREAMS\tDB\tEGRESS\tCREATED\tBY\tREASON"
	instancesListRetryHint = "a build that failed is tried again on every box with carlos promote --app %s --retry <version> <channel>, or on one instance with carlos instances retry --app %s <host>"
)

// installedCell is the build the instance's box has installed: the rollout
// report's when there is one, else the staged version VERSION always showed.
func installedCell(r apiInstanceRecord) string {
	if r.Rollout != nil && r.Rollout.Installed != "" {
		return r.Rollout.Installed
	}
	return r.StagedVersion
}

// servingCell is the build answering requests, or a dash where no box
// reports one: an older console, a box with CARLOS_SWAP off, or a box whose
// report is unavailable.
func servingCell(r apiInstanceRecord) string {
	if r.Rollout == nil || r.Rollout.Unavailable != "" || r.Rollout.Serving == "" {
		return "—"
	}
	return r.Rollout.Serving
}

// rolloutReason is the REASON cell (spec §9.1): why the serving build is not
// the installed one, or that new config waits for a process (§8.1). A held
// build says why it failed when the box reports a reason word. A box that
// cannot arm its scheduler says why first: its other fields are meaningless.
// An asleep instance serves nothing (plan 5 reports Serving "" for it), so its
// installed build is compared with Good, the build it last ran.
func rolloutReason(r *apiRollout) string {
	switch {
	case r == nil:
		return ""
	case r.Unavailable != "":
		return rolloutwords.Unavailable(r.Unavailable)
	case r.HeldBy != "" && r.Reason != "":
		return fmt.Sprintf(rolloutwords.StateHeldBecause, r.HeldBy, rolloutwords.Reason(r.Reason))
	case r.HeldBy != "":
		return fmt.Sprintf(rolloutwords.StateHeld, r.HeldBy)
	case r.Reason == replicas.ErrConsoleUnreachable.Error():
		return r.Reason
	case !r.Awake && r.Installed != r.Good:
		return fmt.Sprintf(rolloutwords.StateAsleep, r.Installed)
	case r.Awake && r.Installed != r.Serving:
		return rolloutwords.StateRollingOut
	case r.ConfigPending:
		return rolloutwords.StateConfigPending
	}
	return ""
}

// updatesReason is the settings half of REASON (spec §5): the EFFECTIVE
// reason the instance's box reports (Astra I1 #12), whether the record or the
// app's default set it: manual, pinned, held at major N (the number from the
// report), and the other reasons root reports, with a request waiting on bake
// named beside the reason, never instead of it. A reason word from a newer box
// renders nothing: updatewords.Text panics on an id nobody registered.
func updatesReason(u *apiUpdatesJoin, settingsDefault bool) string {
	if u == nil {
		return ""
	}
	if !u.Enforced {
		if settingsDefault {
			return ""
		}
		return updatewords.Text("settings.cli.not-enforced-reason")
	}
	var r string
	switch u.Reason {
	case "major":
		n := 0
		if u.Major != nil {
			n = *u.Major
		}
		r = fmt.Sprintf(updatewords.Text("settings.box.reason.major"), n, u.Detail)
	case "unknown", "new":
		r = updatewords.Text("settings.box.reason." + u.Reason)
	case "pin", "request", "manual", "failed":
		r = fmt.Sprintf(updatewords.Text("settings.box.reason."+u.Reason), u.Detail)
	}
	if u.Baking != "" {
		b := fmt.Sprintf(updatewords.Text("settings.box.reason.baking"), u.Baking)
		if r == "" {
			return b
		}
		return r + "; " + b
	}
	return r
}

// configRefusalReason is the REASON cell for a box's config refusal of the
// instance (fleet secrets key spec §5.7), or "" when there is none. A refusal
// is why the instance is not running, so it leads. The reason word is the
// box's, from a closed set; one that is not a plain word (a box a tenant runs
// can write anything into its snapshot) prints as "unknown" rather than put
// its bytes on a terminal.
func configRefusalReason(r apiInstanceRecord) string {
	if c := r.ConfigRefusal; c != nil {
		switch c.Reason {
		case "no_key":
			return "config refused: the box has no secrets key. add the fleet's private key to the box's host.env as CARLOS_SECRETS_KEY, then run systemctl restart carlos-edge"
		case "cannot_open":
			return "config refused: the box cannot open this app's secrets. run carlos secrets fingerprint on the box and compare it with carlos fleets ls. if they differ, fix CARLOS_SECRETS_KEY in host.env and run systemctl restart carlos-edge. if they match, run carlos secrets set for the listed values and rotate any credential the console minted"
		case "key_unparseable":
			return "config refused: the box's CARLOS_SECRETS_KEY is not a valid secrets key. put the fleet's private key in host.env and run systemctl restart carlos-edge"
		}
		word := c.Reason
		if !plainReasonWord.MatchString(word) {
			word = "unknown"
		}
		return fmt.Sprintf("config refused: %s. run journalctl -u carlos-edge and check for config guard lines", word)
	}
	if r.RefusalsCapped {
		return "this box refused more instances than it reports. run journalctl -u carlos-edge and check for config guard lines"
	}
	return ""
}

// routeHeldMaxBytes bounds the held-host sentence the CLI will print: FPR-C08
// with the longest fleet name fits several times over.
const routeHeldMaxBytes = 512

// plainReasonWord is what a config refusal's reason word may look like.
var plainReasonWord = regexp.MustCompile(`^[a-z0-9_]{1,40}$`)

// printStartAdvice prints, under the table, why each listed instance that
// won't start is refused and what its owner can do: startwords' advice, the
// same as the instance page's. The facts come from a console and end up in
// commands, so a word that is not a plain one drops every command.
func printStartAdvice(w io.Writer, recs []apiInstanceRecord) {
	for _, r := range recs {
		if r.StartRefusal == nil || r.StartRefusal.Reason == startwords.NotListed {
			continue
		}
		f := r.StartRefusal.Facts
		if slices.ContainsFunc(slices.Concat([]string{f.App, f.Host, f.Channel, f.Version, f.Pin}, f.Path, f.Untied),
			func(v string) bool { return v != "" && labelShellWord(v) != v }) {
			f = startwords.Facts{Host: r.Host, Channel: r.Channel}
		}
		f.Shown = r.shown()
		a, ok := startwords.For(r.StartRefusal.Reason, f)
		if !ok {
			continue
		}
		fmt.Fprintf(w, "\n%s\n%s\n", a.Why, a.Choice)
		for i, s := range a.Steps {
			fmt.Fprintf(w, "  %d. %s\n", i+1, s.Text)
			for _, c := range s.Commands {
				fmt.Fprintf(w, "       %s\n", c)
			}
		}
		fmt.Fprintln(w, a.Support)
	}
}

// startRefusalReason is the REASON cell for a refused start, or "". A word
// this command does not know prints as a refusal without its reason.
func startRefusalReason(r apiInstanceRecord) string {
	if r.StartRefusal == nil {
		return ""
	}
	if s := startwords.Short(r.StartRefusal.Reason); s != "" {
		return s
	}
	return startRefusalUnknown
}

const startRefusalUnknown = "won't start. update the carlos command to see why"

// reasonCell is the REASON column: a refused start (#1969), then a config refusal (it is why the
// instance is not running), then a held host (another route on the hub holds
// the instance's name, so requests do not reach its fleet; the console's
// FPR-C08 sentence, printed only when cleanConsoleText finds it fit for a
// terminal), then a replicated deploy's state, then a rollout reason (a failure hold outranks a preference),
// else the settings reason.
func reasonCell(r apiInstanceRecord) string {
	config, start := configRefusalReason(r), startRefusalReason(r)
	if start != "" && (config == "" || r.StartRefusal.Reason != startwords.NotListed) {
		return start
	}
	if config != "" {
		return config
	}
	if s := cleanConsoleText(r.RouteHeld, routeHeldMaxBytes); s != "" {
		return s
	}
	if s := cleanConsoleText(r.DeployStatus, routeHeldMaxBytes); s != "" {
		return s
	}
	if s := rolloutReason(r.Rollout); s != "" {
		return s
	}
	return updatesReason(r.Updates, r.SettingsDefault)
}

func anyHeld(recs []apiInstanceRecord) bool {
	for _, r := range recs {
		if r.Rollout != nil && r.Rollout.HeldBy != "" {
			return true
		}
	}
	return false
}

// printInstancesList is `carlos instances list`'s table.
// The two columns `carlos instances list` appends for an app with process
// sizes (#1743), after WORKERS, so every column a script reads stays where
// it was.
const (
	instancesColProcessSizes   = "PROCESS-SIZES"    // PZ-27
	instancesColProcessInForce = "PROCESS-IN-FORCE" // PZ-34
)

func printInstancesList(out io.Writer, recs []apiInstanceRecord) {
	w := newTable(out)
	// The process size columns only when a listed record has a size: a
	// list with none is the table it always was.
	sized := slices.ContainsFunc(recs, func(r apiInstanceRecord) bool { return len(r.ProcessSizes) > 0 })
	head := instancesListHeader + "\t" + "SEED" + "\t" + instancesColRuntime + "\t" + instancesColWorkers
	if sized {
		head += "\t" + instancesColProcessSizes + "\t" + instancesColProcessInForce
	}
	fmt.Fprintln(w, head)
	for _, r := range recs {
		rowHealth := r.Health
		if rowHealth == "" {
			rowHealth = "—" // an old console: the field predates it, not "unhealthy"
		}
		reason := reasonCell(r)
		if er := egressReason(r.Egress); er != "" {
			if reason != "" {
				reason += "; "
			}
			reason += er
		}
		row := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s", r.shown(), instanceRegionCell(r), r.Channel, r.Pool,
			installedCell(r), servingCell(r), rowHealth, upstreamsCell(r.Upstreams), humanBytes(r.DBBytes),
			egressCell(r.Egress), r.CreatedAt, r.CreatedBy, reason, seedCell(r), runtimeCell(r), workersCell(r))
		if sized {
			row += "\t" + processSizesCell(r) + "\t" + processInForceCell(r)
		}
		fmt.Fprintln(w, row)
	}
	w.Flush()
	printCopiesTable(out, recs)
}

func runInstancesList(args []string) {
	fs := flag.NewFlagSet("instances list", flag.ExitOnError)
	app := appFlag(fs, "app whose instance records to list")
	match := fs.String("match", "", "only hosts containing this substring")
	health := fs.String("health", "", "only this state: running, serving, setting-up, asleep, no-readings, not-responding, failed")
	consoleFlag := consoleOption(fs, "console to list through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, instancesRecordsUsage)
	fs.Parse(args)
	sess := requireAPISession("list", *consoleFlag)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, instancesRecordsUsage)
	recs, truncated, total, err := sess.instanceList(context.Background(), acct, app2, *match, *health)
	if err != nil {
		log.Fatalf("instances list: %v", err)
	}
	printInstancesList(stdout, recs)
	printStartAdvice(stdout, recs)
	// Spec §8.4: a held build is retried everywhere by `promote --retry`, or
	// on one instance by `instances retry`. Said once, under the table, only
	// when something is held.
	if anyHeld(recs) {
		mutedf(stdout, instancesListRetryHint, app2, app2)
	}
	if truncated {
		mutedf(stdout, "%s", instancesTruncatedNote)
	}
	// total is the server's count of every record matching --match/--health, not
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
	messageFlags := addMutationMessageFlags(fs)
	app := appFlag(fs, "app the instance belongs to")
	host := fs.String("host", "", "instance host whose record to retire")
	consoleFlag := consoleOption(fs, "console to delete through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, instancesRecordsUsage)
	fs.Parse(args)
	if *host == "" {
		log.Fatal(instancesRecordsUsage)
	}
	sess := requireAPISession("delete", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, instancesRecordsUsage)
	message, merr := resolveMutationMessage(fs, messageFlags)
	if merr != nil {
		log.Fatalf("instances delete: %v", merr)
	}
	pending, err := sess.instanceDeleteAnswer(context.Background(), acct, app2, strings.TrimSpace(*host), message)
	if err != nil {
		log.Fatalf("instances delete: %v", err)
	}
	printInstanceDeleted(stdout, *host, pending)
}

// runInstancesSetUpstreams is `carlos instances set-upstreams` — the CLI
// front over handleAPIInstanceUpdate's PATCH (Task 7, issue #152): repoint a
// live instance's upstream set and/or its probe without a box shell. Unlike
// create/list/delete this is an update to an ALREADY-provisioned record, so
// there is deliberately no --region/--channel here — those have their own
// doors (placement, and there is none for channel via this record; see
// spec §9).
//
// Neither --addrs nor a --health-* flag is required by this parser: the
// console's own refusal ("nothing to update — send addrs, probe, steering,
// or a combination") is left to fire when a caller gives neither, so that
// refusal's wording
// reaches the operator verbatim rather than being paraphrased here — the
// self-review rule this task carries (ValidateShape's own sentences are
// operator guidance, not something to summarize).
func runInstancesSetUpstreams(args []string) {
	fs := flag.NewFlagSet("instances set-upstreams", flag.ExitOnError)
	app := appFlag(fs, "app the instance belongs to")
	host := fs.String("host", "", "instance host whose upstream set to repoint")
	addrsFlag := fs.String("addrs", "", "comma-separated TCP upstream set, host:port each, replacing the record's whole upstream set; omitted leaves the existing set alone; an explicit --addrs \"\" clears it (400 for a kind:instance record — the DerivesPaths rail refuses that shape transition in place)")
	healthPath := fs.String("health-path", "", "states the WHOLE probe block, replacing whatever was there — not a per-field update; a field neither flag names reverts to the platform's own default")
	healthStatus := fs.Int("health-status", 0, "probe's expected response status; either --health-path or --health-status, given at all, replaces the whole probe")
	consoleFlag := consoleOption(fs, "console to update through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, instancesRecordsUsage)
	fs.Parse(args)
	if *host == "" {
		log.Fatal(instancesRecordsUsage)
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	var addrs *[]string
	if set["addrs"] {
		list := parseAddrList(*addrsFlag, true)
		if list == nil {
			// --addrs given but empty (or all-whitespace) — the wire's explicit
			// "clear the set" spelling ("addrs":[]), not "leave it alone"
			// (which is what a nil *[]string would mean). parseAddrList's
			// given=true already tells nil from absent for this caller;
			// this turns that nil into the non-nil empty slice the PATCH
			// door requires to see a clear rather than a no-op.
			list = []string{}
		}
		addrs = &list
	}
	probe := parseProbeFlags(*healthPath, *healthStatus, set["health-path"], set["health-status"])
	sess := requireAPISession("set-upstreams", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, instancesRecordsUsage)
	rec, err := sess.instanceSetUpstreams(context.Background(), acct, app2,
		strings.TrimSpace(*host), addrs, probe)
	if err != nil {
		log.Fatalf("instances set-upstreams: %v", err)
	}
	fmt.Fprintf(stdout, "%s %s\n", colorFor(stdout).ok("updated upstreams for"), rec.Host)
	mutedf(stdout, "  the change lands on its box within seconds of the next converge tick")
}

// requireSteeringAPISession resolves signed-in mode for `carlos steering`,
// refusing direct-bucket mode with THIS verb's own name in the message — the
// requireRestartAPISession precedent (restart.go), not requireAPISession's:
// steering is a top-level verb ("carlos steering", not "carlos instances
// steering"), so requireAPISession's hardcoded "carlos instances %s" would
// name a command that does not exist.
func requireSteeringAPISession(consoleFlag string) *apiSession {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal("carlos steering works through a console, and this shell is in direct bucket mode\n" +
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). Steering is a console-authorized\n" +
			"write, the same family instance records belong to; unset the store env and run:\n" +
			"carlos auth login --console <url>.")
	}
	return sess
}

const steeringUsage = `usage: carlos steering --app <a> --host <h> latency|off

Sets an instance's DNS steering opt-in — a top-level verb, not an
"instances" sub-verb, because unlike set-upstreams this is not repointing a
route's upstreams: it decides whether the host's DNS answer varies by
requester at all.

  latency   opt into a Route53 latency record per armed edge — the nearest
            edge answers, instead of today's single static answer
  off       clear the opt-in — back to today's static per-host answer

v1 constraint: steering requires the shared pool (--pool "" on the app's
instances manifest). A pool-scoped route is refused with a 409 naming this —
pool-scoped steering is a recorded future, not v1.

Signed-in only (carlos auth login): steering is a console-authorized write,
the same family create/list/delete/set-upstreams belong to.

SINGLE-BOX INERT: setting this field changes nothing on its own. It reaches
the record and the registry row and stops there until a deployment arms the
Route53 steering converger (CARLOS_STEERING_ZONE_ID) — this verb states the
opt-in, it does not turn steering ON for the fleet.
`

// runSteering is `carlos steering` — the CLI front over
// handleAPIInstanceUpdate's PATCH steering field (Task 3,
// multi-region-steering plan). It follows set-upstreams' shape (signed-in
// only, the same --app/--host/--account/--console flags) but resolves its
// session through requireSteeringAPISession rather than requireAPISession,
// since it is a top-level verb, not an "instances" sub-verb — see that
// function's own comment. The one other difference: the value is a bare
// trailing word, "latency" or "off", rather than a flag — this door has no
// "leave it alone" spelling to protect with a flag/no-flag distinction, so a
// positional argument reads plainer at the terminal than an always-required
// -steering flag would.
//
// The refusal text — the pool 409 or ValidateShape's 400 — is surfaced
// verbatim, exactly as set-upstreams' refusals are: it names the only thing
// an operator can act on (the constraint, or the bad value), and paraphrasing
// it here would throw that away.
func runSteering(args []string) {
	fs := flag.NewFlagSet("steering", flag.ExitOnError)
	app := appFlag(fs, "app the instance belongs to")
	host := fs.String("host", "", "instance host to steer")
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, steeringUsage)
	fs.Parse(args)
	if *host == "" || fs.NArg() != 1 {
		log.Fatal(steeringUsage)
	}
	var steering string
	switch fs.Arg(0) {
	case "latency":
		steering = "latency"
	case "off":
		steering = ""
	default:
		log.Fatal(steeringUsage)
	}
	sess := requireSteeringAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, steeringUsage)
	rec, err := sess.instanceSetSteering(context.Background(), acct, app2, strings.TrimSpace(*host), steering)
	if err != nil {
		log.Fatalf("steering: %v", err)
	}
	if steering == "" {
		fmt.Fprintf(stdout, "%s %s\n", colorFor(stdout).ok("steering turned off for"), rec.Host)
	} else {
		fmt.Fprintf(stdout, "%s %s\n", colorFor(stdout).ok("steering set to latency for"), rec.Host)
	}
	mutedf(stdout, "  the record and its registry row update within seconds of the next converge tick;")
	mutedf(stdout, "  the fleet only ACTS on this once a deployment arms its Route53 steering converger")
}

// runInstancesSetChannel is `carlos instances set-channel` — move one route
// onto a different release channel, the door that did not exist when
// hello.bdn landed on stable and could not be moved off it without a raw
// bucket write.
//
// The record is where a route's channel LIVES (the provisioning reconciler
// converges the registry row from it every pass), which is why this is an
// instances verb and not `carlos route --channel`: that one edits a row the
// next reconcile overwrites, and says so.
func runInstancesSetChannel(args []string) {
	fs := flag.NewFlagSet("instances set-channel", flag.ExitOnError)
	app := appFlag(fs, "app the instance belongs to")
	host := fs.String("host", "", "instance host whose channel to change")
	channel := channelFlag(fs, "release channel the route should follow")
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, instancesRecordsUsage)
	fs.Parse(args)
	if *host == "" || *channel == "" {
		log.Fatal(instancesRecordsUsage)
	}
	// Records and routes are keyed lowercase, so a host typed with capitals
	// would miss both and read as a typo (#264).
	*host = strings.ToLower(strings.TrimSpace(*host))
	sess := requireAPISession("set-channel", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, instancesRecordsUsage)
	if err := setInstanceChannel(context.Background(), sess, acct, app2, *host, *channel); err != nil {
		log.Fatal(err)
	}
}

// setInstanceChannel is the channel move both `carlos instances set-channel`
// and `carlos instances set --channel` make, through the one door. A gated
// move is not a failure: the change is recorded and waiting for people, so it
// returns nil after naming where to finish, the shape `carlos deploy` uses
// for a proposed promote. Any other refusal comes back as the error to print.
func setInstanceChannel(ctx context.Context, sess *apiSession, acct apiAcct, app2, host, channel string) error {
	host, channel = strings.TrimSpace(host), strings.TrimSpace(channel)
	rec, err := sess.instanceSetChannel(ctx, acct, app2, host, channel)
	if err != nil {
		var prop *apiProposedError
		if errors.As(err, &prop) {
			fmt.Fprintf(stdout, "moving %s to %s is proposed and needs %d confirmation(s) at %s\n",
				host, channel, prop.Needed, prop.ConsoleURL)
			return nil
		}
		err = recordNotFound(ctx, sess, acct, app2, host, err, func(h string) string {
			return fmt.Sprintf("%s is a box route with no instance record, so the console has nothing to move. until it is adopted as an instance, move it on its box: carlos route --host %s --channel %s", h, h, channel)
		})
		return fmt.Errorf("instances set-channel: %v", err)
	}
	fmt.Fprintf(stdout, "%s %s to %s\n", colorFor(stdout).ok("moved"), rec.Host, rec.Channel)
	if rec.Kind == "static" {
		// The one wait worth naming: a static route trusts a resolved
		// channel pointer for a while before re-reading it, so the URL can
		// lag the record.
		mutedf(stdout, "a static route re-checks its channel about every %ds, so the URL can take that long to flip\n",
			int(staticRecheckWindow.Seconds()))
	} else {
		mutedf(stdout, "  the change lands on its box within seconds of the next converge tick")
	}
	return nil
}

// recordNotFound narrows the membership 404 a record write answers when its
// host names no record (#264). The console answers "no such record" and "not
// your app" with the same bytes on purpose (handleAPIInstanceUpdate), so the
// write alone cannot tell them apart. The app's route list can: it sits
// behind the same membership gate, so an answer from it proves the account,
// app and membership right, and leaves the record as the thing missing.
//
// A host the list carries is a box route with no instance record, such as
// one a tenant's own tooling writes into the box registry. Those are rebound
// on the box until #261's adoption door gives them a
// record, and boxRoute says how, except for a platform canary, which
// `carlos route` refuses on both axes because the domains reconciler
// rebuilds its row. A host the list does not carry is most likely a typo,
// but the list is only the console's own box, so the message says no more
// than that. When the list does not answer either, the account or app
// really may be wrong, and the membership message stands.
func recordNotFound(ctx context.Context, sess *apiSession, a apiAcct, app, host string, err error, boxRoute func(host string) string) error {
	if !errors.Is(err, errMembershipNotFound) {
		return err
	}
	rows, _, lerr := sess.routeList(ctx, a, app)
	if lerr != nil {
		return err
	}
	for _, r := range rows {
		if r.Host != host {
			continue
		}
		if r.PlatformCanary {
			return fmt.Errorf("%s is a canary route the platform mints for %s, and the platform sets its channel and environment. neither can be changed by hand", host, app)
		}
		return errors.New(boxRoute(host))
	}
	return fmt.Errorf("%s has no instance named %s, and this console's box has no route by that name. your account and app are fine. carlos instances list --app %s shows its instances", app, host, app)
}

// environmentSuffix renders a record's config binding for a one-line
// confirmation, and renders NOTHING for the default bundle. The empty case
// is the common one and naming it ("environment default") on every create
// would train people to skim the parenthetical that matters.
func environmentSuffix(env string) string {
	if strings.TrimSpace(env) == "" {
		return ""
	}
	return ", environment " + env
}

// runInstancesSetEnvironment is `carlos instances set-environment` — rebind
// ONE route to a named config bundle.
//
// This is the door that did not exist until 2026-09-04, and its absence had
// a specific shape. Config in CARLOS is per-app, so a second instance
// standing alongside a live one inherits the default bundle. For any app
// whose framework keys behaviour off a single origin scalar — the Origin
// header it compares against, the magic-link base URL, the WebAuthn RP ID,
// the cookie Secure flag — that bundle names the OTHER host, and every POST
// to the new one fails closed while every GET looks perfectly healthy.
//
// It is an instances verb and not `carlos route --environment` for exactly
// the reason set-channel is: the record is where a provisioned route's
// Environment lives, and convergeOwned (internal/provision/reconcile.go)
// reverts a box-side edit within seconds of the next serial bump — that
// function's own doc comment names `carlos route -environment` as the write
// it undoes.
//
// An explicit empty --environment is a real request (return this route to
// the app's default bundle), so the flag's PRESENCE is what is required
// here, never a non-empty value.
func runInstancesSetEnvironment(args []string) {
	fs := flag.NewFlagSet("instances set-environment", flag.ExitOnError)
	app := appFlag(fs, "app the instance belongs to")
	host := fs.String("host", "", "instance host whose config binding to change")
	environment := fs.String("environment", "", "named config bundle to bind to; empty returns the route to the app's default bundle")
	scope := fs.String("scope", "", "the team scope that owns --environment, named explicitly (carlos env adopt)")
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, instancesRecordsUsage)
	fs.Parse(args)
	if *host == "" || !flagWasSet(fs, "environment") {
		log.Fatal(instancesRecordsUsage)
	}
	// Lowercased for set-channel's reason.
	*host = strings.ToLower(strings.TrimSpace(*host))
	env := strings.TrimSpace(*environment)
	// Checked here as well as at the door, so a typo costs a refusal rather
	// than a round trip. "default" is not a bundle name — it is the absence
	// of one, spelled by an empty string (appconfig.ValidEnvironmentName
	// refuses the literal for exactly this reason).
	if env != "" && !appconfig.ValidEnvironmentName(env) {
		log.Fatalf("carlos instances set-environment: %q is not a config environment — want [a-z0-9-]{1,32}; pass an empty --environment to return this route to the app's default bundle", env)
	}
	sess := requireAPISession("set-environment", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, instancesRecordsUsage)
	rec, err := sess.instanceSetEnvironmentScoped(context.Background(), acct, app2, strings.TrimSpace(*host), env, strings.TrimSpace(*scope))
	if err != nil {
		var prop *apiProposedError
		if errors.As(err, &prop) {
			fmt.Fprintf(stdout, "rebinding %s is proposed and needs %d confirmation(s) at %s\n",
				strings.TrimSpace(*host), prop.Needed, prop.ConsoleURL)
			return
		}
		err = recordNotFound(context.Background(), sess, acct, app2, strings.TrimSpace(*host), err, func(h string) string {
			// The box verb spells "back to the default bundle" as "-", where
			// this one spells it as an empty value.
			boxEnv := env
			if boxEnv == "" {
				boxEnv = "-"
			}
			return fmt.Sprintf("%s is a box route with no instance record, so the console has nothing to rebind. until it is adopted as an instance, bind it on its box: carlos route --host %s --environment %s", h, h, boxEnv)
		})
		log.Fatalf("instances set-environment: %v", err)
	}
	if rec.Environment == "" {
		fmt.Fprintf(stdout, "%s %s to the app's default bundle\n", colorFor(stdout).ok("bound"), rec.Host)
	} else {
		fmt.Fprintf(stdout, "%s %s to environment %s\n", colorFor(stdout).ok("bound"), rec.Host, rec.Environment)
	}
	// The config a process was started with is the config it keeps: this
	// changes which bundle the box DELIVERS, and the running process picks
	// it up when it is next started. Saying so is the difference between
	// "it didn't work" and "it needs a restart".
	mutedf(stdout, "  the binding lands within seconds; restart the instance to pick the new values up: carlos restart --app %s\n", app2)
}

const (
	instancesRetryDone       = "retry requested for %s: its next attempt at %s runs as a canary"
	instancesRetryOldConsole = "not found: either %s has no instance %s, or this console predates carlos instances retry (deploy a console built from current main)"
)

type apiRetryResult struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Host    string `json:"host"`
}

// instanceRetry is `carlos instances retry`'s request. A bare 404 is "not
// yours" or a console from before the door; the message names both.
func (s *apiSession) instanceRetry(ctx context.Context, a apiAcct, app, host string, messages ...string) (apiRetryResult, error) {
	in := struct {
		Message string `json:"message,omitempty"`
	}{firstMutationMessage(messages)}
	status, body, err := s.postJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)+"/retry"), in)
	if err != nil {
		return apiRetryResult{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound && !hasJSONError(body) {
			return apiRetryResult{}, fmt.Errorf(instancesRetryOldConsole, app, host)
		}
		return apiRetryResult{}, apiErrorFromBody(status, body)
	}
	var out apiRetryResult
	if err := json.Unmarshal(body, &out); err != nil {
		return apiRetryResult{}, fmt.Errorf("instances retry: unreadable response: %w", err)
	}
	return out, nil
}

// runInstancesRetry is `carlos instances retry <host>` (spec §8.4, §9.1).
// The host may come first, as the spec writes it, or after the flags.
func runInstancesRetry(args []string) {
	host, args := leadingArg(args)
	fs := flag.NewFlagSet("instances retry", flag.ExitOnError)
	messageFlags := addMutationMessageFlags(fs)
	app := appFlag(fs, "app the instance belongs to")
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	fs.Usage = flagUsage(fs, instancesRecordsUsage)
	fs.Parse(args)
	switch {
	case host == "" && fs.NArg() == 1:
		host = strings.TrimSpace(fs.Arg(0))
	case fs.NArg() != 0:
		log.Fatal(instancesRecordsUsage)
	}
	if host == "" {
		log.Fatal(instancesRecordsUsage)
	}
	host = strings.ToLower(host)
	sess := requireAPISession("retry", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, instancesRecordsUsage)
	message, err := resolveMutationMessage(fs, messageFlags)
	if err != nil {
		log.Fatalf("instances retry: %v", err)
	}
	res, err := sess.instanceRetry(context.Background(), acct, app2, host, message)
	if err != nil {
		log.Fatalf("instances retry: %v", err)
	}
	fmt.Fprintf(stdout, instancesRetryDone+"\n", host, res.Version)
}

// `carlos instances label` (fleet record labels spec §5 and §9, #1008
// option B): the client of the console's label door. Its strings are the
// spec's drafts, each marked with its key until Paul's copy review.
const (
	instancesLabelUsageLine  = "carlos instances label --app <a> <host> [--box <b>] [--dry-run]"                                                                                // approved copy (C01), Luna review by Paul's delegation 2026-11-14
	instancesLabelHelp       = "label ties an instance on a fleet to the box serving it now. without --box, or with --dry-run, it only shows what it found and changes nothing" // approved copy (C02), Luna review by Paul's delegation 2026-11-14
	instancesLabelFlagBox    = "the box to tie it to. it must be the box serving it now"                                                                                        // approved copy (C03), Luna review by Paul's delegation 2026-11-14
	instancesLabelFlagDry    = "show what would happen and change nothing"                                                                                                      // approved copy (C04), Luna review by Paul's delegation 2026-11-14
	instancesLabelOneHost    = "name one instance host"                                                                                                                         // approved copy (C05), Luna review by Paul's delegation 2026-11-14
	instancesLabelFlagAcctID = "account sqid, matched as a sqid only. it supersedes --account"                                                                                  // approved copy (C50), Luna review by Paul's delegation 2026-11-14

	labelNotTied        = "%s is not tied to a box of fleet %s"                                                                                        // approved copy (C06), Luna review by Paul's delegation 2026-11-14
	labelNothingToDo    = "%s is already tied to %s. nothing to do"                                                                                    // approved copy (C07), Luna review by Paul's delegation 2026-11-14
	labelBindingSeen    = "last report from %s (%s ago)"                                                                                               // approved copy (C08), Luna review by Paul's delegation 2026-11-14
	labelNoBinding      = "no box has reported running it since it was created"                                                                        // approved copy (C09), Luna review by Paul's delegation 2026-11-14
	labelHubBox         = "the hub sends its requests to %s"                                                                                           // approved copy (C10), Luna review by Paul's delegation 2026-11-14
	labelNoHubBox       = "the hub has no box for it yet"                                                                                              // approved copy (C10), Luna review by Paul's delegation 2026-11-14
	labelAgree          = "these agree: %s looks like the box serving it"                                                                              // approved copy (C11), Luna review by Paul's delegation 2026-11-14
	labelDisagree       = "these disagree. wait for it to settle, or open it once, then try again in about 10 minutes"                                 // approved copy (C12), Luna review by Paul's delegation 2026-11-14
	labelNotProof       = "this is what the boxes reported, not proof of which box runs it now"                                                        // approved copy (C13), Luna review by Paul's delegation 2026-11-14
	labelCanTake        = "%s can take it"                                                                                                             // approved copy (C14), Luna review by Paul's delegation 2026-11-14
	labelRunToTie       = "to tie it, run:"                                                                                                            // approved copy (C48), Luna review by Paul's delegation 2026-11-14
	labelIfWrong        = "if the report is wrong, tying it moves the instance. it stops on the serving box and starts on %s from its last saved copy" // approved copy (C15), Luna review by Paul's delegation 2026-11-14
	labelDryRun         = "dry run. nothing changed"                                                                                                   // approved copy (C16), Luna review by Paul's delegation 2026-11-14
	labelTied           = "tied %s to %s. the other boxes stop carrying it once they update, usually within seconds"                                   // approved copy (C17), Luna review by Paul's delegation 2026-11-14
	labelNotOnFleet     = "%s is not on a fleet"                                                                                                       // approved copy (C19), Luna review by Paul's delegation 2026-11-14
	labelAlreadyTied    = "%s is already tied to %s. to move it, drain that box with carlos fleets drain"                                              // approved copy (C20), Luna review by Paul's delegation 2026-11-14
	labelCopies         = "%s runs as copies, so placement chooses its boxes"                                                                          // approved copy (C21), Luna review by Paul's delegation 2026-11-14
	labelMoving         = "%s has a move in progress. finish it before tying it to a box"                                                              // approved copy (C22), Luna review by Paul's delegation 2026-11-14
	labelImporting      = "%s has an import in progress. finish it before tying it to a box"                                                           // approved copy (C23), Luna review by Paul's delegation 2026-11-14
	labelCoordinated    = "%s is being handled by %s right now. try again in a few minutes"                                                            // approved copy (C24), Luna review by Paul's delegation 2026-11-14
	labelNotActive      = "%s is not an active box of fleet %s"                                                                                        // approved copy (C25), Luna review by Paul's delegation 2026-11-14
	labelDraining       = "%s is draining. it cannot take an instance"                                                                                 // approved copy (C26), Luna review by Paul's delegation 2026-11-14
	labelStale          = "%s has not reported in recently"                                                                                            // approved copy (C27), Luna review by Paul's delegation 2026-11-14
	labelRuntime        = "%s cannot run this app's runtime yet"                                                                                       // approved copy (C28), Luna review by Paul's delegation 2026-11-14
	labelFloor          = "%s runs %s. tying instances to boxes needs %s or later on the console and every active box of fleet %s"                     // approved copy (C29), Luna review by Paul's delegation 2026-11-14
	labelNotServing     = "%s is not the box serving it now. only that box can be named for now"                                                       // approved copy (C30), Luna review by Paul's delegation 2026-11-14
	labelUnmovable      = "%s cannot be tied to one box: %s"                                                                                           // approved copy (C31), Luna review by Paul's delegation 2026-11-14
	labelSidecars       = "fleet %s has sidecars, so its instances cannot be tied to boxes yet"                                                        // approved copy (C32), Luna review by Paul's delegation 2026-11-14
	labelCompetingWrite = "another change tied %s to %s first. nothing more changed"                                                                   // approved copy (C34), Luna review by Paul's delegation 2026-11-14
	labelChanged        = "%s changed while it was being tied, so it was not tied. try again"                                                          // approved copy (C35), Luna review by Paul's delegation 2026-11-14
	labelMarkFailed     = "could not record that %s holds this instance, so it was not tied. try again"                                                // approved copy (C36), Luna review by Paul's delegation 2026-11-14
	labelReadFailed     = "could not read the instance or its fleet, so it was not tied. try again"                                                    // approved copy (C37), Luna review by Paul's delegation 2026-11-14
	labelUnknown        = "the result is unknown: it may or may not be tied. to see which, run:"                                                       // approved copy (C38), Luna review by Paul's delegation 2026-11-14
	labelNoEvidence     = "nothing shows which box serves it yet. open it once, then try again in about 10 minutes"                                    // approved copy (C47), Luna review by Paul's delegation 2026-11-14
)

// labelCommandLine is the command C14 and C38 hand back to run, indented on
// a line of its own so it can be copied: C01's syntax, not copy.
const labelCommandLine = "carlos instances label"

// labelUnmovableReasons are C31's reasons, by the door's unmovable:<reason>.
var labelUnmovableReasons = map[string]string{
	"static":    "every box serves a static site",                            // approved copy (C31), Luna review by Paul's delegation 2026-11-14
	"addr":      "it is served from an address the platform does not manage", // approved copy (C31), Luna review by Paul's delegation 2026-11-14
	"always_on": "it never sleeps and keeps a local database",                // approved copy (C31), Luna review by Paul's delegation 2026-11-14
	"unit":      "it runs as a system unit",                                  // approved copy (C31), Luna review by Paul's delegation 2026-11-14
	"ha":        "it is a high availability instance",                        // approved copy (C31), Luna review by Paul's delegation 2026-11-14
	"demo":      "it is a demo",                                              // approved copy (C31), Luna review by Paul's delegation 2026-11-14
}

// labelFloorConsole is C29's first blank when the door's floor_box is
// "console": it is this console that is below the floor.
const labelFloorConsole = "the console" // approved copy (C49), Luna review by Paul's delegation 2026-11-14

// labelFloorNotRelease is the floor refusal when the build that failed it is
// not a release version (#1060), so it cannot be ordered against the floor:
// who, build, floor, fleet. A release never reported keeps C29. copy SR-6-C04
const labelFloorNotRelease = "%s runs %s, which is not a release version. tying instances to boxes needs release %s or later on the console and every active box of fleet %s"

// instanceLabelBinding mirrors the door's labelBinding.
type instanceLabelBinding struct {
	Box         string `json:"box"`
	BoundAt     int64  `json:"bound_at"` // milliseconds
	AfterCreate bool   `json:"after_create"`
}

// instanceLabelAnswer mirrors the door's instanceLabelAnswer
// (internal/console/instancelabel.go), its one answer shape past the gate.
// Applied is true only after the record write committed: a 200 is not
// "applied".
type instanceLabelAnswer struct {
	Host       string                `json:"host"`
	Fleet      string                `json:"fleet"`
	Label      string                `json:"label"`
	Binding    *instanceLabelBinding `json:"binding"`
	HubBox     string                `json:"hub_box"`
	Agree      bool                  `json:"agree"`
	ServingBox string                `json:"serving_box"`
	Box        string                `json:"box"`
	Eligible   bool                  `json:"eligible"`
	WhyNot     string                `json:"why_not"`
	Applied    bool                  `json:"applied"`
	// Set only on their refusals: coordinated, and floor.
	CoordinatorBox string `json:"coordinator_box,omitempty"`
	FloorBox       string `json:"floor_box,omitempty"` // a box label, or "console"
	FloorRelease   string `json:"floor_release,omitempty"`
	Floor          string `json:"floor,omitempty"`
	// On an answer that says it can be tied: the instance, when no saved copy
	// of its database is known, and the boxes that cannot say.
	NoSavedCopy []unsavedInstance `json:"no_saved_copy,omitempty"`
	SilentBoxes []string          `json:"silent_boxes,omitempty"`
}

// instanceLabelHTTPTimeout outlasts the door's own 30-second bound
// (labelDoorTimeout), so the door, not this client, says when it gave up.
const instanceLabelHTTPTimeout = 40 * time.Second

// errLabelOutcomeUnknown is a write whose request was sent and whose answer
// never came: a timeout, a lost connection, an unreadable answer, or a
// gateway's 502 or 504. The record may or may not have changed.
var errLabelOutcomeUnknown = errors.New("label: outcome unknown")

// instanceLabel is the door's request. With box empty, or dryRun, nothing
// is written and the door says so (dry_run true). A write that was sent and
// got no readable answer is errLabelOutcomeUnknown; a request that never
// left (the dial failed) is its own error.
func (s *apiSession) instanceLabel(ctx context.Context, acct apiAcct, app, host, box string, dryRun bool) (*instanceLabelAnswer, error) {
	clone, client := *s, *s.c
	httpc := *s.c.httpc
	httpc.Timeout = instanceLabelHTTPTimeout
	client.httpc = &httpc
	clone.c = &client

	write := box != "" && !dryRun
	in := struct {
		Box    string `json:"box"`
		DryRun bool   `json:"dry_run"`
	}{box, !write}
	status, body, err := clone.postAsking(ctx, apiPath(acct, app, "/instances/"+url.PathEscape(host)+"/label"), in, askTie)
	switch {
	// A gateway status decides before any body-read error: its body may
	// be cut off, and the write may have landed either way.
	case write && (status == http.StatusBadGateway || status == http.StatusGatewayTimeout):
		return nil, errLabelOutcomeUnknown
	case err != nil && write && (status == http.StatusOK || status == 0 && !labelNotSent(err)):
		return nil, errLabelOutcomeUnknown
	case err != nil:
		return nil, err
	case status != http.StatusOK:
		return nil, apiErrorFromBody(status, body)
	}
	var out instanceLabelAnswer
	if err := json.Unmarshal(body, &out); err != nil {
		if write {
			return nil, errLabelOutcomeUnknown
		}
		return nil, fmt.Errorf("instances label: unreadable response: %w", err)
	}
	return &out, nil
}

// labelNotSent reports whether err is a request that never reached the
// console: the connection was never made.
func labelNotSent(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// instancesLabel asks the door and prints its answer to w. The error is the
// line the verb exits non-zero on: a refusal's copy, C38 for an unknown
// outcome, or the console's own refusal (owner only, not found). via is
// the --console, --destination, --account and --account-id the operator
// typed, as words, so the command C14 and C38 hand back reaches the same
// console and account.
func instancesLabel(ctx context.Context, w io.Writer, s *apiSession, acct apiAcct, app, host, box string, dryRun bool, via []string, now time.Time) error {
	ans, err := s.instanceLabel(ctx, acct, app, host, box, dryRun)
	if errors.Is(err, errLabelOutcomeUnknown) {
		return labelUnknownError(app, host, via)
	}
	if err != nil {
		return err
	}
	return renderInstanceLabel(w, app, host, box != "" && !dryRun, via, ans, now)
}

// labelUnknownError is C38 with the command that shows the outcome.
func labelUnknownError(app, host string, via []string) error {
	return errors.New(labelUnknown + "\n  " + labelCommand(app, host, "", via))
}

// labelCommand is `carlos instances label` for host, with the operator's
// own console and account flags, and --box when box is set.
func labelCommand(app, host, box string, via []string) string {
	words := append([]string{labelCommandLine}, via...)
	words = append(words, "--app", labelShellWord(app), labelShellWord(host))
	if box != "" {
		words = append(words, "--box", labelShellWord(box))
	}
	return strings.Join(words, " ")
}

// labelShellWord quotes s for a POSIX shell when it holds anything but the
// characters hosts, labels, URLs and account names usually carry.
func labelShellWord(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._:/@=+-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// labelVia is the console and account flags the operator set on fs, in a
// fixed order, as words to repeat in a command.
func labelVia(fs *flag.FlagSet) []string {
	set := map[string]string{}
	fs.Visit(func(f *flag.Flag) {
		name := f.Name
		if name == cliAliases["destination"] {
			name = "destination"
		}
		set[name] = f.Value.String()
	})
	var via []string
	for _, name := range []string{"console", "destination", "account", "account-id"} {
		if v, ok := set[name]; ok && strings.TrimSpace(v) != "" {
			via = append(via, "--"+name, labelShellWord(strings.TrimSpace(v)))
		}
	}
	return via
}

// renderInstanceLabel prints one answer. Tied (C17) is printed only when
// applied is true. The evidence (C06, C08-C11, C13) is printed for every
// answer the door judged; the record refusals it answers before reading
// the fleet carry none.
func renderInstanceLabel(w io.Writer, app, host string, write bool, via []string, a *instanceLabelAnswer, now time.Time) error {
	if a.Host != "" {
		host = a.Host
	}
	if a.Applied {
		fmt.Fprintf(w, labelTied+"\n", host, a.Label)
		return nil
	}
	switch a.WhyNot {
	case labelWhyLabelledFirst:
		// A competing label won the write (C34); Label names it.
		return fmt.Errorf(labelCompetingWrite, host, a.Label)
	case labelWhyLabelled:
		// The record was tied before the door read it.
		if a.Box != "" && a.Box != a.Label {
			return fmt.Errorf(labelAlreadyTied, host, a.Label)
		}
		fmt.Fprintf(w, labelNothingToDo+"\n", host, a.Label)
		return nil
	}
	if a.Fleet != "" && !(labelEarlyRefusal(a.WhyNot) && !a.Agree) {
		fmt.Fprintf(w, labelNotTied+"\n", host, a.Fleet)
		if b := a.Binding; b != nil && b.AfterCreate {
			age := now.Sub(time.UnixMilli(b.BoundAt))
			if age < 0 {
				age = 0
			}
			fmt.Fprintf(w, "  "+labelBindingSeen+"\n", b.Box, fmtDur(age))
		} else {
			fmt.Fprintln(w, "  "+labelNoBinding)
		}
		if a.HubBox != "" {
			fmt.Fprintf(w, "  "+labelHubBox+"\n", a.HubBox)
		} else {
			fmt.Fprintln(w, "  "+labelNoHubBox)
		}
		if a.Agree {
			fmt.Fprintf(w, "  "+labelAgree+"\n", a.ServingBox)
		}
		mutedf(w, "  "+labelNotProof+"\n")
	}
	if a.WhyNot != "" {
		return errors.New(labelRefusal(host, a))
	}
	if write {
		// Eligible and asked to write, yet not applied: the door's
		// contract never answers this, so the outcome is not known.
		return labelUnknownError(app, host, via)
	}
	// What it would do (C14, C15), then the command, on its own line to
	// copy (C48), then that nothing changed (C16).
	fmt.Fprintf(w, labelCanTake+"\n", a.Box)
	fmt.Fprintf(w, labelIfWrong+"\n", a.Box)
	if len(a.NoSavedCopy) > 0 {
		printUnsaved(w, a.NoSavedCopy, a.SilentBoxes, askTie)
	}
	fmt.Fprintln(w, labelRunToTie)
	fmt.Fprintln(w, "  "+labelCommand(app, host, a.Box, via))
	fmt.Fprintln(w, labelDryRun)
	return nil
}

// The door's why_not codes (internal/console/instancelabel.go), mirrored.
const (
	labelWhyLabelled      = "labelled"
	labelWhyLabelledFirst = "labelled_first"
	labelWhyUnmovPfx      = "unmovable:"
)

// labelEarlyRefusal is a code the door can answer from the record alone,
// before it reads the fleet's evidence. assigned, move and import are also
// the writer's refusals after a judged read; those carry agree.
func labelEarlyRefusal(code string) bool {
	switch code {
	case "not_fleet", labelWhyLabelled, "assigned", "move", "import", labelWhyUnmovPfx + "static":
		return true
	}
	return false
}

// labelRefusal is the copy for a why_not other than labelled. A code this
// binary does not know is named as it came.
func labelRefusal(host string, a *instanceLabelAnswer) string {
	switch a.WhyNot {
	case "not_fleet":
		return fmt.Sprintf(labelNotOnFleet, host)
	case "assigned":
		return fmt.Sprintf(labelCopies, host)
	case "move":
		return fmt.Sprintf(labelMoving, host)
	case "import":
		return fmt.Sprintf(labelImporting, host)
	case "coordinated":
		return fmt.Sprintf(labelCoordinated, host, a.CoordinatorBox)
	case "not_active":
		return fmt.Sprintf(labelNotActive, a.Box, a.Fleet)
	case "draining":
		return fmt.Sprintf(labelDraining, a.Box)
	case "stale":
		return fmt.Sprintf(labelStale, a.Box)
	case "runtime":
		return fmt.Sprintf(labelRuntime, a.Box)
	case "floor":
		who := a.FloorBox
		if who == "console" {
			who = labelFloorConsole
		}
		if release.NotReleaseBuild(a.FloorRelease) {
			return fmt.Sprintf(labelFloorNotRelease, who, a.FloorRelease, a.Floor, a.Fleet)
		}
		return fmt.Sprintf(labelFloor, who, a.FloorRelease, a.Floor, a.Fleet)
	case "not_serving":
		return fmt.Sprintf(labelNotServing, a.Box)
	case "disagree":
		return labelDisagree
	case "no_evidence":
		// The evidence block above already says which report is missing
		// (C09 or C10's second form), so the refusal says what to do.
		return labelNoEvidence
	case "sidecars":
		return fmt.Sprintf(labelSidecars, a.Fleet)
	case "incomplete":
		return labelReadFailed
	case "changed":
		return fmt.Sprintf(labelChanged, host)
	case "mark_failed":
		return fmt.Sprintf(labelMarkFailed, a.Box)
	}
	if reason, ok := strings.CutPrefix(a.WhyNot, labelWhyUnmovPfx); ok {
		if text, ok := labelUnmovableReasons[reason]; ok {
			reason = text
		}
		return fmt.Sprintf(labelUnmovable, host, reason)
	}
	return host + ": " + a.WhyNot
}

// runInstancesLabel is `carlos instances label <host>` (fleet record labels
// spec §5). The host may come before, between or after the flags, as C01
// and C14 write it. Without --box it is a dry run.
func runInstancesLabel(args []string) {
	fs := flag.NewFlagSet("instances label", flag.ExitOnError)
	app := appFlag(fs, "app the instance belongs to")
	box := fs.String("box", "", instancesLabelFlagBox)
	dryRun := fs.Bool("dry-run", false, instancesLabelFlagDry)
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", instancesLabelFlagAcctID)
	accept := acceptUnsavedFlag(fs)
	fs.Usage = flagUsage(fs, instancesRecordsUsage)
	words := interleavedArgs(fs, args)
	host := ""
	if len(words) == 1 {
		host = strings.TrimSpace(words[0])
	}
	if host == "" {
		log.Fatalf("%s\nusage: %s", instancesLabelOneHost, instancesLabelUsageLine)
	}
	host = strings.ToLower(host)
	sess := requireAPISession("label", *consoleFlag)
	sess.acceptUnsaved = *accept
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, instancesRecordsUsage)
	if err := instancesLabel(context.Background(), stdout, sess, acct, app2, host, strings.TrimSpace(*box), *dryRun, labelVia(fs), time.Now()); err != nil {
		log.Fatal(err)
	}
}

// interleavedArgs parses fs over args, reading flags on both sides of each
// positional word, and returns the positional words in order. A "--" where
// a flag would be ends the flags: every word after it is positional. The
// terminator is found by the word's position as the scan reaches it, so a
// value flag's own value "--" (--account --) is that flag's value (M2
// review P2). The flags and their values are then parsed by fs, which
// reports any error as before.
func interleavedArgs(fs *flag.FlagSet, args []string) []string {
	var flags, words []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			return parseInterleaved(fs, flags, append(words, args[i+1:]...))
		case len(a) > 1 && a[0] == '-':
			flags = append(flags, a)
			name := strings.TrimPrefix(strings.TrimPrefix(a, "-"), "-")
			if strings.Contains(name, "=") {
				continue
			}
			if f := fs.Lookup(name); f != nil && !isBoolFlag(f) && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		default:
			words = append(words, a)
		}
	}
	return parseInterleaved(fs, flags, words)
}

// parseInterleaved parses the flag words interleavedArgs collected and
// answers the positional words.
func parseInterleaved(fs *flag.FlagSet, flags, words []string) []string {
	fs.Parse(flags)
	return words
}

// isBoolFlag reports whether f takes no separate value, as package flag
// decides it.
func isBoolFlag(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}
