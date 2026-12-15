// The `carlos fleets` verbs: mint an account-owned fleet, add/rotate/detach
// its boxes, and list what an account owns. A fleet is a named group of
// remote boxes (customer-fleets plan) that dial this console over a channel
// identified by "<fleet>/<label>" — console-tracked state
// (internal/registry's fleets/fleet_boxes tables), reached only through the
// console's API doors (internal/console/fleets.go). There is no
// bucket-direct fallback, the same posture `carlos apps create` takes: a
// fleet cannot exist without a console to claim its name and mint its
// boxes' tokens.
//
// `carlos apps place` — which repoints an EXISTING app onto a fleet, and
// apps create's --place flag, which does the same at create time — live in
// apps.go, not here: their subject is an app, and a fleet name is only ever
// data in their request body (mirroring where the console itself put the
// /place route — see fleets.go's package doc there).
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/registry"
)

// COPY: managed create, boxes add and show help additions.
const fleetsUsage = `usage: carlos fleets <create|boxes|remove|add-box|rotate-token|tag-box|drain|detach-box|secrets-key|show|ls> [flags]

  create --bucket <bucket> [--account <sqid|name>] <name>
                  mint an account-owned fleet: a named group of remote boxes
                  that dial this console over a channel identified by
                  "<fleet>/<label>". <bucket> is the customer's OWN data
                  bucket, taken on trust that it already exists. The fleets
                  namespace is flat and global across every account — a name
                  once taken (by ANY account) cannot be reused, so the "that
                  name is taken" refusal on a retry does not necessarily mean
                  YOU took it.

  create --managed --region <region> --size <size> --boxes <count> <name>
                  preview a managed fleet request and follow its progress.

  boxes add --boxes <count> [--account <sqid|name>] <fleet>
                  add managed boxes in the fleet's original region and size.

  boxes remove [--account <sqid|name>] <fleet> <label>
                  move the box's instances to the fleet's other boxes, wait up
                  to 15 minutes for them to stop, then terminate its machine
                  and detach it. the fleet's bucket is kept.

  remove [--account <sqid|name>] <fleet>
                  remove every box of a managed fleet. refused while any app
                  is placed on it. the fleet and its bucket are kept, so
                  carlos fleets boxes add brings it back.

  add-box [--account <sqid|name>] <fleet> <label>
                  register one box to a fleet and mint its bearer token. THE
                  TOKEN IS PRINTED EXACTLY ONCE, HERE — the console never
                  stores or re-shows the plaintext, so losing this output
                  means rotate-token, not a re-run of add-box (which just
                  409s on the label). Put it in the box's credential store
                  right away.
                  ROTATION IS NOT REVOCATION: rotating a token later (below)
                  refuses the box's NEXT dial-in with the OLD token but does
                  NOT evict a channel it already holds — a box whose
                  credential may be COMPROMISED needs detach-box, not
                  rotate-token.

  rotate-token [--account <sqid|name>] <fleet> <label>
                  mint a FRESH token for a box that already exists, printed
                  exactly once, same as add-box. THIS REFUSES THE BOX'S NEXT
                  DIAL-IN with the old token, but does NOT evict a channel it
                  is already connected on — a box whose credential may be
                  COMPROMISED needs detach-box, not this.

  tag-box --tags <tags> [--account <sqid|name>] <fleet> <label>
                  replace a box's tags IN FULL: comma-separated segments of
                  1-24 lowercase a-z/0-9/hyphen characters each (hyphens
                  interior only, never leading or trailing), max 8 tags.
                  --tags "" clears every tag. This is a full replace, not a
                  merge — the tags sent are exactly the tags that land.

  drain [--account <sqid|name>] <fleet> <label>
                  move every instance on the box to the fleet's other boxes
                  and give it no new ones. if any instance has nowhere to go,
                  nothing changes and the apps are named. the box keeps its
                  access while its instances leave. once they have moved,
                  terminate its machine and detach it with
                  detach-box --terminated.

  maintenance start [--account <sqid|name>] <fleet> <label>
                  take a box out of service and keep it in the fleet. its
                  instances move to the fleet's other boxes, and its copies
                  of apps that run several stop one at a time, so each app
                  keeps all but one copy serving. the box keeps its label
                  and token. follows until the box is empty; Ctrl-C stops
                  only the following.

  maintenance end [--account <sqid|name>] <fleet> <label>
                  put a box back in service once its machine reports again.
                  the instances maintenance moved go back to it, and the
                  copies it stopped start there again.

  detach-box [--terminated] [--account <sqid|name>] <fleet> <label>
                  the hard revocation rotate-token is not: flips the box to
                  "detached", which refuses its next dial-in AND closes any
                  channel it already holds. a box that has ever run an
                  instance placed on it by the console is detached only with
                  --terminated, which confirms its machine is gone. drain it
                  before you terminate the machine. writes the box never
                  uploaded are lost if its machine is terminated before its
                  instances have moved.

  secrets-key [--account <sqid|name>] [--file <path>] <fleet> [<pubkey>]
                  register the public half of the fleet's secrets key. every secret
                  and credential for an app placed on the fleet is sealed to it.
                  keep the private half in each box's host.env as CARLOS_SECRETS_KEY
                  and nowhere else. make a pair with "carlos secrets genkey". only an
                  account owner can run this. --file reads a CARLOS_SECRETS_PUBKEY=
                  line or a bare key.

  ls [--account <sqid|name>]
                  list every fleet the account owns, with its secrets key fingerprint and each box's label,
                  status and tags. STALE counts the sealed values its boxes cannot
                  open yet. LABELS PAUSED is yes while a box runs a release too old
                  for the console to move instances between boxes, unknown when the
                  console could not read every box's report, and - otherwise.

  show [--account <sqid|name>] <fleet>
                  show each box's status, reported version and readiness checks.
                  follow operations in progress; Ctrl-C stops following only.

  --account <sqid|name>  account the fleet belongs to (default: your only
                        account, or the configured/chosen one) —
                        resolved by the console against your own
                        memberships.
  --account-id <sqid>    account sqid, matched as a sqid ONLY — supersedes
                        --account
  --console <origin>     which logged-in console to use (only needed with
                        several)

Every verb here is signed-in only (carlos auth login) — fleets are
console-tracked state, with no bucket-direct fallback.
`

// RunFleets runs `carlos fleets` from its subtree; tests call it directly.
func RunFleets(args []string) {
	clireg.Dispatch(fleetsCommand(), args)
}

// fleetsCommand is `carlos fleets`: its sub-verbs (boxes with its one
// word, add), and fleetsUsage (stderr, exit 1) bare or for any other word.
func fleetsCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "fleets",
		Audience: cust,
		Children: []*clireg.Node{
			raw("create", cust, runFleetsCreate),
			{
				Name:     "boxes",
				Audience: cust,
				Children: []*clireg.Node{raw("add", cust, runFleetsManagedAdd), rawErr("remove", cust, runFleetsManagedRemove)},
				Fallback: func(args, consumed []string) {
					log.Fatal(fleetsBoxesUsage)
				},
			},
			rawErr("remove", cust, runFleetsRemove),
			raw("add-box", cust, runFleetsAddBox),
			raw("rotate-token", cust, runFleetsRotateToken),
			raw("tag-box", cust, runFleetsTagBox),
			raw("drain", cust, runFleetsDrain),
			fleetsMaintenanceCommand(),
			raw("detach-box", cust, runFleetsDetachBox),
			raw("secrets-key", cust, runFleetsSecretsKey),
			raw("show", cust, runFleetsShow),
			raw("ls", cust, runFleetsList),
		},
		Fallback: func(args, consumed []string) {
			fmt.Fprint(os.Stderr, fleetsUsage)
			os.Exit(1)
		},
	}
}

// fleetsSignedInSession resolves API mode and fatals with a fleets-specific
// message when this shell is in direct bucket mode — every fleets verb is
// console-API-only, the same posture apps create takes (apps.go's
// runAppsCreate): a fleet is console-tracked state with nothing in the
// bucket to fall back to.
func fleetsSignedInSession(consoleFlag string) *apiSession {
	sess, err := fleetsSession(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	return sess
}

// fleetsSession is fleetsSignedInSession for a verb that returns its
// error rather than exiting.
func fleetsSession(consoleFlag string) (*apiSession, error) {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, errors.New("fleets works through a console, and this shell is in direct bucket mode\n" +
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). Fleets are console-tracked\n" +
			"state with no bucket-direct fallback: unset the store env and run\n" +
			"carlos auth login --console <url> instead.")
	}
	return sess, nil
}

// validFleetName and validBoxLabel are the client-side gates for the two
// name shapes every fleets verb below takes — checked BEFORE any API call,
// on the same "a shape the server is certain to refuse should cost nothing"
// principle apps.go's validAppName states. Both use
// registry.ValidTunnelName: a fleet name and a box label are the two halves
// of the "<fleet>/<label>" channel identity, and share its grammar exactly.
func validFleetName(name string) error {
	if registry.ValidTunnelName(name) {
		return nil
	}
	return fmt.Errorf("%q is not a usable fleet name — 1-32 characters of a-z, 0-9 and hyphen", name)
}

func validBoxLabel(label string) error {
	if registry.ValidTunnelName(label) {
		return nil
	}
	return fmt.Errorf("%q is not a usable box label — 1-32 characters of a-z, 0-9 and hyphen", label)
}

func runFleetsCreate(args []string) {
	fs := flag.NewFlagSet("fleets create", flag.ExitOnError)
	// COPY: managed create flags.
	managed := fs.Bool("managed", false, "create a managed fleet")
	region := fs.String("region", "", "managed fleet region")
	size := fs.String("size", "", "managed box size")
	boxes := fs.Int("boxes", 0, "number of managed boxes")
	bucket := fs.String("bucket", "", "the customer's own data bucket (must already exist)")
	acctRaw := fs.String("account", "", "account (sqid or name) to own the fleet (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	consoleFlag := consoleOption(fs, "console to create it through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	if fs.NArg() != 1 || (!*managed && strings.TrimSpace(*bucket) == "") {
		log.Fatal("usage: carlos fleets create --bucket <bucket> [--account <sqid|name>] " +
			"[--account-id <sqid>] [--console <origin>] <name>")
	}
	name := strings.TrimSpace(fs.Arg(0))
	if err := validFleetName(name); err != nil {
		log.Fatalf("fleets create: %v", err)
	}
	if *managed {
		if *bucket != "" || *region == "" || *size == "" || *boxes <= 0 {
			log.Fatal("managed fleet creation requires --region, --size and --boxes greater than zero. remove --bucket")
		} // COPY
		sess := fleetsSignedInSession(*consoleFlag)
		acct := resolvedAccount(sess, acctRaw, acctIDRaw)
		runManagedFleetCommand(sess, acct, name, "create", *region, *size, *boxes)
		return
	}
	if *region != "" || *size != "" || *boxes != 0 {
		log.Fatal("--region, --size and --boxes require --managed")
	} // COPY
	bucketV := strings.TrimSpace(*bucket)

	sess := fleetsSignedInSession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	f, err := sess.createFleet(context.Background(), acct, name, bucketV)
	if err != nil {
		log.Fatalf("fleets create: %v", err)
	}
	fmt.Fprintf(stdout, "created fleet %s (bucket %s)\n", f.Name, f.Bucket)
	fmt.Fprintf(stdout, "  add a box: carlos fleets add-box %s <label>\n", f.Name)
}

func runFleetsAddBox(args []string) {
	fs := flag.NewFlagSet("fleets add-box", flag.ExitOnError)
	acctRaw := fs.String("account", "", "account (sqid or name) the fleet belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	consoleFlag := consoleOption(fs, "console to add the box through (default: the only logged-in one)")
	accept := acceptUnsavedFlag(fs)
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	if fs.NArg() != 2 {
		log.Fatal("usage: carlos fleets add-box [--account <sqid|name>] [--account-id <sqid>] " +
			"[--console <origin>] <fleet> <label>")
	}
	fleet, label := strings.TrimSpace(fs.Arg(0)), strings.TrimSpace(fs.Arg(1))
	if err := validFleetName(fleet); err != nil {
		log.Fatalf("fleets add-box: %v", err)
	}
	if err := validBoxLabel(label); err != nil {
		log.Fatalf("fleets add-box: %v", err)
	}

	sess := fleetsSignedInSession(*consoleFlag)
	sess.acceptUnsaved = *accept
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	token, err := sess.addFleetBox(context.Background(), acct, fleet, label)
	if err != nil {
		log.Fatalf("fleets add-box: %v", err)
	}
	printFleetToken(fleet, label, token, false)
}

func runFleetsRotateToken(args []string) {
	fs := flag.NewFlagSet("fleets rotate-token", flag.ExitOnError)
	acctRaw := fs.String("account", "", "account (sqid or name) the fleet belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	consoleFlag := consoleOption(fs, "console to rotate through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	if fs.NArg() != 2 {
		log.Fatal("usage: carlos fleets rotate-token [--account <sqid|name>] [--account-id <sqid>] " +
			"[--console <origin>] <fleet> <label>")
	}
	fleet, label := strings.TrimSpace(fs.Arg(0)), strings.TrimSpace(fs.Arg(1))
	if err := validFleetName(fleet); err != nil {
		log.Fatalf("fleets rotate-token: %v", err)
	}
	if err := validBoxLabel(label); err != nil {
		log.Fatalf("fleets rotate-token: %v", err)
	}

	sess := fleetsSignedInSession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	token, err := sess.rotateFleetBoxToken(context.Background(), acct, fleet, label)
	if err != nil {
		log.Fatalf("fleets rotate-token: %v", err)
	}
	printFleetToken(fleet, label, token, true)
}

// printFleetToken is the ONE place a fleet box token reaches stdout — for
// both add-box and rotate-token, so the two verbs can never drift apart on
// the warning that matters most (carried from Task 3's review, per this
// task's brief): rotating (or minting) a token refuses a box's NEXT dial-in
// with the credential just replaced, but does NOT evict a channel the box
// already holds — a COMPROMISED box needs `fleets detach-box`, not
// rotate-token. Printed exactly once, immediately after the token itself,
// on every call — never logged, never re-shown.
func printFleetToken(fleet, label, token string, rotated bool) {
	fmt.Fprintf(stdout, "%s/%s token: %s\n", fleet, label, token)
	fmt.Fprintln(stdout, "  (shown once — the console does not store or re-show the plaintext)")
	if rotated {
		fmt.Fprintln(stdout, "  ROTATION IS NOT REVOCATION: this refuses the box's NEXT dial-in with the OLD")
		fmt.Fprintln(stdout, "  token, but does NOT evict a channel it already holds — a COMPROMISED box needs")
		fmt.Fprintln(stdout, "  `carlos fleets detach-box`, not another rotate-token.")
		return
	}
	fmt.Fprintln(stdout, "  NOTE: rotating this token later (rotate-token) refuses the box's next dial-in but")
	fmt.Fprintln(stdout, "  does NOT evict a live session — a COMPROMISED box needs `fleets detach-box` instead.")
}

// runFleetsTagBox implements `carlos fleets tag-box`: a full replace of a
// box's tags, checked client-side with registry.ValidBoxTags BEFORE the API
// call — the same "a shape the server is certain to refuse should cost
// nothing" principle validFleetName/validBoxLabel already state above.
//
// --tags is TRI-state, the exact hazard runAppsPlace's --target comment
// documents (apps.go): "" is a LEGAL, meaningful value here — it clears
// every tag — so a flag left unmentioned and one explicitly set to "" are
// not the same request, and the flag's own zero value cannot tell them
// apart. Without a positive check, a forgotten `--tags` would silently wipe
// a box's tags and print "cleared" as if that were asked for. fs.Visit
// reports only flags actually present on the command line, so — exactly
// like runAppsPlace's targetSet — that is what decides "not named" from
// "named, empty", not the value in *tags.
func runFleetsTagBox(args []string) {
	fs := flag.NewFlagSet("fleets tag-box", flag.ExitOnError)
	acctRaw := fs.String("account", "", "account (sqid or name) the fleet belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	consoleFlag := consoleOption(fs, "console to tag through (default: the only logged-in one)")
	tags := fs.String("tags", "", `comma-separated tags, full replace ("" clears every tag) — required`)
	const tagBoxUsage = "usage: carlos fleets tag-box --tags <tags> [--account <sqid|name>] [--account-id <sqid>] " +
		"[--console <origin>] <fleet> <label>"
	fs.Usage = flagUsage(fs, tagBoxUsage)
	fs.Parse(args)
	if fs.NArg() != 2 {
		log.Fatal(tagBoxUsage)
	}
	tagsSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "tags" {
			tagsSet = true
		}
	})
	if !tagsSet {
		log.Fatal(tagBoxUsage)
	}
	fleet, label := strings.TrimSpace(fs.Arg(0)), strings.TrimSpace(fs.Arg(1))
	if err := validFleetName(fleet); err != nil {
		log.Fatalf("fleets tag-box: %v", err)
	}
	if err := validBoxLabel(label); err != nil {
		log.Fatalf("fleets tag-box: %v", err)
	}
	tagsV := strings.TrimSpace(*tags)
	if !registry.ValidBoxTags(tagsV) {
		log.Fatal("fleets tag-box: invalid tags — comma-separated [a-z0-9-] (hyphens interior), max 8")
	}

	sess := fleetsSignedInSession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	if err := sess.tagFleetBox(context.Background(), acct, fleet, label, tagsV); err != nil {
		log.Fatalf("fleets tag-box: %v", err)
	}
	if tagsV == "" {
		fmt.Fprintf(stdout, "cleared tags for %s/%s\n", fleet, label)
	} else {
		fmt.Fprintf(stdout, "tagged %s/%s [%s]\n", fleet, label, tagsV)
	}
}

// runFleetsDrain is `carlos fleets drain`, the first of the two steps that
// take a box out of a fleet (managed fleets 1b, rule 5): the console moves
// every instance on the box to another box, or refuses naming the apps
// with nowhere to go. detach-box is the second step.
func runFleetsDrain(args []string) {
	fs := flag.NewFlagSet("fleets drain", flag.ExitOnError)
	acctRaw := fs.String("account", "", "account (sqid or name) the fleet belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid only. supersedes --account")
	consoleFlag := consoleOption(fs, "console to drain through (default: the only logged-in one)")
	const drainUsage = "usage: carlos fleets drain [--account <sqid|name>] [--account-id <sqid>] [--console <origin>] <fleet> <label>"
	accept := acceptUnsavedFlag(fs)
	fs.Usage = flagUsage(fs, drainUsage)
	fs.Parse(args)
	if fs.NArg() != 2 {
		log.Fatal(drainUsage)
	}
	fleet, label := strings.TrimSpace(fs.Arg(0)), strings.TrimSpace(fs.Arg(1))
	if err := validFleetName(fleet); err != nil {
		log.Fatalf("fleets drain: %v", err)
	}
	if err := validBoxLabel(label); err != nil {
		log.Fatalf("fleets drain: %v", err)
	}

	sess := fleetsSignedInSession(*consoleFlag)
	sess.acceptUnsaved = *accept
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	if err := sess.drainFleetBox(context.Background(), acct, fleet, label); err != nil {
		log.Fatalf("fleets drain: %v", err)
	}
	fmt.Fprintf(stdout, "draining %s/%s. its instances are moving to the fleet's other boxes\n", fleet, label)
	fmt.Fprintf(stdout, "  once they have moved, terminate its machine and detach it: carlos fleets detach-box --terminated %s %s\n", fleet, label)
}

func runFleetsDetachBox(args []string) {
	fs := flag.NewFlagSet("fleets detach-box", flag.ExitOnError)
	acctRaw := fs.String("account", "", "account (sqid or name) the fleet belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	consoleFlag := consoleOption(fs, "console to detach through (default: the only logged-in one)")
	terminated := fs.Bool("terminated", false, "confirm that the box's machine is terminated. a box that has ever run an instance is detached only with this flag")
	accept := acceptUnsavedFlag(fs)
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	if fs.NArg() != 2 {
		log.Fatal("usage: carlos fleets detach-box [--terminated] [--account <sqid|name>] [--account-id <sqid>] " +
			"[--console <origin>] <fleet> <label>")
	}
	fleet, label := strings.TrimSpace(fs.Arg(0)), strings.TrimSpace(fs.Arg(1))
	if err := validFleetName(fleet); err != nil {
		log.Fatalf("fleets detach-box: %v", err)
	}
	if err := validBoxLabel(label); err != nil {
		log.Fatalf("fleets detach-box: %v", err)
	}

	sess := fleetsSignedInSession(*consoleFlag)
	sess.acceptUnsaved = *accept
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	warnings, err := sess.detachFleetBox(context.Background(), acct, fleet, label, *terminated)
	if err != nil {
		log.Fatalf("fleets detach-box: %v", err)
	}
	fmt.Fprintf(stdout, "detached %s/%s — its next dial-in is refused and any live channel is closed\n", fleet, label)
	for _, warning := range warnings {
		fmt.Fprintln(stdout, warning)
	}
}

func runFleetsList(args []string) {
	fs := flag.NewFlagSet("fleets ls", flag.ExitOnError)
	acctRaw := fs.String("account", "", "account (sqid or name) to list fleets for (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	consoleFlag := consoleOption(fs, "console to list through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)

	sess := fleetsSignedInSession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	fleets, err := sess.listFleets(context.Background(), acct)
	if err != nil {
		log.Fatalf("fleets ls: %v", err)
	}
	if len(fleets) == 0 {
		fmt.Fprintln(stdout, "no fleets")
		return
	}
	w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "FLEET\tBUCKET\tSECRETS KEY\tSTALE\tLABELS PAUSED\tBOX\tSTATUS\tTAGS")
	for _, f := range fleets {
		key, stale, paused := "-", "-", "-"
		if hex := strings.TrimPrefix(f.SecretsKeyFP, "sha256:"); hex != "" {
			key = hex[:min(len(hex), 12)]
		}
		if f.StaleSecrets > 0 {
			stale = strconv.Itoa(f.StaleSecrets)
		}
		switch f.LabelsPaused {
		case "paused":
			paused = "yes"
		case "":
		default:
			// "unknown", or a state this CLI does not know: never "-".
			paused = "unknown"
		}
		if len(f.Boxes) == 0 {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t-\t-\t-\n", f.Name, f.Bucket, key, stale, paused)
			continue
		}
		for _, b := range f.Boxes {
			tags := b.Tags
			if tags == "" {
				tags = "-"
			}
			st := b.Status
			if b.Draining && st == "active" {
				st = "draining"
			}
			if b.Maintenance && b.Status == "active" {
				st = msgMaintenanceLsStatus
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", f.Name, f.Bucket, key, stale, paused, b.Label, st, tags)
		}
	}
	w.Flush()
}

// fleetPubKeyEnvName is the line `carlos secrets genkey` prints for the public
// half, and the one `fleets secrets-key --file` looks for.
const fleetPubKeyEnvName = "CARLOS_SECRETS_PUBKEY"

// envFileValue is the value of the first NAME=value line of a host.env-style
// file: blank lines and # comments skipped, an `export ` prefix and one pair
// of surrounding quotes dropped. ok is false when no line sets NAME.
func envFileValue(raw []byte, name string) (value string, ok bool) {
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		v, found := strings.CutPrefix(line, name+"=")
		if !found {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		return v, true
	}
	return "", false
}

// readFleetPubKeyFile is the base64 public key in path: its
// CARLOS_SECRETS_PUBKEY= line, or, when the file has no such line and holds
// exactly one non-blank, non-comment line, that line as a bare key. The
// caller parses what comes back; an empty string is a file with no key in it.
func readFleetPubKeyFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("cannot read %s. check the path, or pass the key as <pubkey>", path)
	}
	if v, ok := envFileValue(raw, fleetPubKeyEnvName); ok {
		return v, nil
	}
	var lines []string
	for _, line := range strings.Split(string(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		return "", nil
	}
	return lines[0], nil
}

// runFleetsSecretsKey is `carlos fleets secrets-key`: register the public
// half of a fleet's secrets key. The key is parsed here first, so a key the
// console is certain to refuse costs no request; the fingerprint printed is
// the console's own, computed from the key it parsed.
func runFleetsSecretsKey(args []string) {
	fs := flag.NewFlagSet("fleets secrets-key", flag.ExitOnError)
	acctRaw := fs.String("account", "", "account (sqid or name) the fleet belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	consoleFlag := consoleOption(fs, "console to register through (default: the only logged-in one)")
	file := fs.String("file", "", "read the public key from this file")
	const keyUsage = "usage: carlos fleets secrets-key [--account <sqid|name>] [--file <path>] <fleet> [<pubkey>]"
	fs.Usage = flagUsage(fs, keyUsage)
	fs.Parse(args)
	if fs.NArg() < 1 || fs.NArg() > 2 || (*file != "" && fs.NArg() != 1) {
		log.Fatal(keyUsage)
	}
	fleet := strings.TrimSpace(fs.Arg(0))
	if err := validFleetName(fleet); err != nil {
		log.Fatalf("fleets secrets-key: %v", err)
	}
	raw := ""
	switch {
	case *file != "":
		var err error
		if raw, err = readFleetPubKeyFile(*file); err != nil {
			log.Fatal(err)
		}
	case fs.NArg() == 2:
		raw = fs.Arg(1)
	default:
		log.Fatal("pass the public key as <pubkey> or with --file <path>")
	}
	key, err := appconfig.ParsePublicKey(raw, fleetPubKeyEnvName)
	if err != nil {
		log.Fatal("that is not a public secrets key. use the CARLOS_SECRETS_PUBKEY value that carlos secrets genkey prints")
	}

	sess := fleetsSignedInSession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	ans, err := sess.setFleetSecretsKey(context.Background(), acct, fleet, base64.StdEncoding.EncodeToString(key.Bytes()))
	if errors.Is(err, errFleetKeyNoFleet) {
		log.Fatalf("no fleet called %s in this account. run carlos fleets ls to see yours", fleet)
	}
	if err != nil {
		log.Fatalf("fleets secrets-key: %v", err)
	}
	if ans.Changed {
		fmt.Fprintf(stdout, "registered the secrets key for %s. fingerprint %s\n", fleet, ans.Fingerprint)
	} else {
		fmt.Fprintln(stdout, fmt.Sprintf("%s already has this secrets key. fingerprint %s. nothing changed", fleet, ans.Fingerprint))
	}
	printFleetKeyStale(fleet, ans.Stale)
}

// printFleetKeyStale prints the key door's stale list: each app's values the
// fleet's boxes cannot open yet, the ones the console minted on their own
// line, then how to fix both. Nothing is printed for an empty list, and
// nothing for an absent one: the console says it could not list them, and the
// deck has no sentence for that.
func printFleetKeyStale(fleet string, stale []fleetKeyStale) {
	if len(stale) == 0 {
		return
	}
	fmt.Fprintln(stdout, fmt.Sprintf("these apps on %s hold values its boxes cannot open yet:", fleet))
	for _, a := range stale {
		if len(a.Vars) > 0 {
			fmt.Fprintln(stdout, fmt.Sprintf("%s: %s", a.App, strings.Join(a.Vars, ", ")))
		}
		if len(a.Minted) > 0 {
			fmt.Fprintln(stdout, fmt.Sprintf("%s: %s (minted by the console)", a.App, strings.Join(a.Minted, ", ")))
		}
	}
	fmt.Fprintln(stdout, "set each secret again with carlos secrets set --app <app> <var>=<value>. for a credential the console minted, run carlos store rotate --app <app> or carlos email rotate --app <app>")
	for _, a := range stale {
		if slices.Contains(a.Minted, fleetKeyInferenceVar) || slices.Contains(a.Vars, fleetKeyInferenceVar) {
			fmt.Fprintln(stdout, fleetKeyStaleInference)
			break
		}
	}
}

// fleetKeyInferenceVar is the var carrying an app's inference key, which the
// console files with its minted credentials. It cannot be sealed again, so
// the fix is a disable and an enable: fleetKeyStaleInference, the approved
// c.fleet_stale_key line (docs/superpowers/notes/inference-console-copy.md),
// printed once after the fix line when any app lists it.
const (
	fleetKeyInferenceVar   = "CARLOS_INFERENCE"
	fleetKeyStaleInference = "for CARLOS_INFERENCE, run carlos inference disable --app <app>, then carlos inference enable --app <app>; the app gets a new key"
)
