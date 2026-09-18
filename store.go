// store.go is `carlos store`: declare, inspect, grant and rotate an app's
// object-storage estate (issue #55). API mode ONLY, like restart and apps
// create — the record lives in the console's database (well, its deployment
// bucket, but there is no local copy to write bucket-direct against) and the
// grant/rotate walks spend money in the deployment's own cloud account, so
// there is nothing a headless box could do here that this CLI could
// meaningfully drive on its own.
//
// Four sub-verbs, one flag family:
//
//	create   declare that an app wants a store, under an env prefix. A
//	         REQUEST, not a provision — see printStoreCreate.
//	status   the record's three blocks plus drift (missing_vars) and any
//	         half-finished rotation (pending_finish) — the two facts a
//	         member with no box access cannot see any other way.
//	grant    operator-only: provision the declared store and deliver its
//	         credentials. The one verb here that spends the deployment's
//	         own money.
//	rotate   mint a fresh credential; --finish retires the previous one.
//
// The output-honesty rule every line here follows is restart.go's: say what
// was REQUESTED or RECORDED, never what a box has since done with it. A grant
// or a rotate is answered by the console's own walk (it already ran, inline,
// before this process gets its 200), so those two verbs get to say more than
// restart can — but delivery into a running instance's environment is still a
// converge a box does on its own schedule, which is why grant's own line
// says "pick them up within seconds" rather than claiming they already have.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"
)

const storeUsage = `usage: carlos store <create|status|grant|rotate> [flags]

  create --app <a> [--env-prefix <PREFIX>]
                          declare that this app wants object storage, under
                          an env prefix (default CARLOS_STORE). A request,
                          not a provision: nothing exists in any cloud
                          account until an operator grants it.
  status --app <a>         show what's declared, granted and provisioned,
                          which delivered variables have not reached the
                          app's config yet, and whether a rotation is only
                          half finished.
  grant --app <a> [--bucket <name>] [--access-key <id> --secret-key <s>]
                          provision the declared store and deliver its
                          credentials. Needs a deployment operator
                          (CARLOS_STORE_OPERATORS) — a 403 for anyone else,
                          member or not. --bucket adopts an existing bucket
                          instead of minting one. --access-key/--secret-key
                          supply a key pair for a backend that has no API for
                          creating one (Hetzner); every other backend mints
                          its own and REFUSES a supplied pair.
  rotate --app <a> [--finish] [--access-key <id> --secret-key <s>]
                          mint a fresh credential, leaving the old one live
                          until --finish retires it. A member verb: spends
                          nothing new, so there is no operator gate here. On a
                          backend with no key API, pass the pair you just
                          created in your provider's console instead.

  --account <sqid|name>   account the app belongs to (default: your only
                         account, or the configured/chosen one) —
                         resolved by the console against your own
                         memberships; signed-in mode only.
  --account-id <sqid>     account sqid, matched as a sqid ONLY.
  --console <origin>      which logged-in console to use (only needed with
                         several)

Signed-in only (carlos auth login): the store record lives in the console's
own deployment bucket and its grant/rotate walks touch the deployment's own
cloud account — there is no direct-bucket equivalent for any of these four
verbs.
`

// runStore dispatches the store sub-verbs, mirroring RunApps's arg slicing
// (apps.go): args[0] is the sub-verb, the rest is that sub-verb's own flag
// set.
func runStore(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, storeUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "create":
		runStoreCreate(args[1:])
	case "status":
		runStoreStatus(args[1:])
	case "grant":
		runStoreGrant(args[1:])
	case "rotate":
		runStoreRotate(args[1:])
	default:
		fmt.Fprint(os.Stderr, storeUsage)
		os.Exit(1)
	}
}

// requireStoreAPISession resolves signed-in mode for every store sub-verb,
// refusing direct-bucket mode with store's OWN message — the pattern
// requireRestartAPISession sets (restart.go), and for the same reason: a
// refusal that names another verb's advice sends someone to a fix that
// cannot help them.
//
// There is no headless fallback, and for a stronger reason than restart's:
// restart's request is a console write a fleet listens for, but grant and
// rotate don't just write an object — they call out to the deployment's own
// cloud account (objstore.Grant/Rotate), an authority this binary has no
// other way to exercise. A bucket-mode operator asking for a store has no
// walk to drive bucket-direct at all.
func requireStoreAPISession(consoleFlag string) *apiSession {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal("carlos store works through a console, and this shell is in direct bucket mode\n" +
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). store is a member/operator verb with\n" +
			"no direct-bucket equivalent — the record lives in the console's deployment bucket, and grant\n" +
			"and rotate call out to the deployment's own cloud account, an authority only the console can\n" +
			"exercise. Unset the store env and run: carlos auth login --console <url>.")
	}
	return sess
}

func runStoreCreate(args []string) {
	fs := flag.NewFlagSet("store create", flag.ExitOnError)
	app := appFlag(fs, "app to declare a store for")
	envPrefix := fs.String("env-prefix", "", "env var prefix to deliver under (default CARLOS_STORE)")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := fs.String("console", "", "console origin to declare through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	name := strings.TrimSpace(*app)
	usage := "usage: carlos store create --app <a> [--env-prefix <PREFIX>] [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]"
	// Client-side gate before the server's, the same one every write verb in
	// this file applies: a name the console is certain to refuse should cost
	// a typo nothing.
	if name != "" {
		if err := validAppName(name); err != nil {
			log.Fatalf("store create: %v", err)
		}
	}

	sess := requireStoreAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	name = resolvedApp(sess, acct, name, usage)
	res, err := sess.storeCreate(context.Background(), acct, name, strings.TrimSpace(*envPrefix))
	if err != nil {
		log.Fatalf("store create: %v", err)
	}
	printStoreCreate(stdout, res)
}

func runStoreStatus(args []string) {
	fs := flag.NewFlagSet("store status", flag.ExitOnError)
	app := appFlag(fs, "app whose store to show")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := fs.String("console", "", "console origin to read through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	name := strings.TrimSpace(*app)
	usage := "usage: carlos store status --app <a> [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]"
	if name != "" {
		if err := validAppName(name); err != nil {
			log.Fatalf("store status: %v", err)
		}
	}

	sess := requireStoreAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	name = resolvedApp(sess, acct, name, usage)
	res, err := sess.storeGet(context.Background(), acct, name)
	if err != nil {
		log.Fatalf("store status: %v", err)
	}
	printStoreStatus(stdout, res)
}

// storeCredentialFlags registers --access-key/--secret-key on a sub-verb, and
// answers a reader for what the operator typed.
//
// They exist for exactly one deployment shape: a storage backend with no API
// for creating keys (Hetzner Object Storage above all, whose S3 keys are made
// by a person in its web console). On every other backend the console mints
// the key itself and these flags are REFUSED rather than ignored — a secret
// typed on a command line has already been exposed, and quietly accepting one
// would teach the habit.
//
// A secret on a command line is not something to encourage even where it is
// required, so the help text names the alternative: leaving --secret-key
// unset and letting it be read from CARLOS_STORE_SUPPLIED_SECRET, which keeps
// it out of the shell history and the process table.
func storeCredentialFlags(fs *flag.FlagSet, verb string) func() apiStoreCredential {
	accessKey := fs.String("access-key", "", "S3 access key id to "+verb+" (only for a backend with no key API, e.g. Hetzner)")
	secretKey := fs.String("secret-key", "", "its secret (or set CARLOS_STORE_SUPPLIED_SECRET, which keeps it out of your shell history)")
	return func() apiStoreCredential {
		secret := strings.TrimSpace(*secretKey)
		if secret == "" {
			secret = strings.TrimSpace(os.Getenv("CARLOS_STORE_SUPPLIED_SECRET"))
		}
		return apiStoreCredential{
			AccessKeyID: strings.TrimSpace(*accessKey),
			SecretKey:   secret,
		}
	}
}

func runStoreGrant(args []string) {
	fs := flag.NewFlagSet("store grant", flag.ExitOnError)
	app := appFlag(fs, "app to grant a store for")
	bucket := fs.String("bucket", "", "adopt this existing bucket instead of minting one")
	credFor := storeCredentialFlags(fs, "deliver to this app")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := fs.String("console", "", "console origin to grant through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	name := strings.TrimSpace(*app)
	usage := "usage: carlos store grant --app <a> [--bucket <name>] [--access-key <id> --secret-key <secret>] [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]"
	if name != "" {
		if err := validAppName(name); err != nil {
			log.Fatalf("store grant: %v", err)
		}
	}

	sess := requireStoreAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	name = resolvedApp(sess, acct, name, usage)
	res, err := sess.storeGrant(context.Background(), acct, name, strings.TrimSpace(*bucket), credFor())
	if err != nil {
		log.Fatalf("store grant: %v", err)
	}
	printStoreGrant(stdout, res)
}

func runStoreRotate(args []string) {
	fs := flag.NewFlagSet("store rotate", flag.ExitOnError)
	app := appFlag(fs, "app whose store credential to rotate")
	finish := fs.Bool("finish", false, "retire the previous key instead of minting a new one")
	credFor := storeCredentialFlags(fs, "rotate onto")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := fs.String("console", "", "console origin to rotate through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	name := strings.TrimSpace(*app)
	usage := "usage: carlos store rotate --app <a> [--finish] [--access-key <id> --secret-key <secret>] [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]"
	if name != "" {
		if err := validAppName(name); err != nil {
			log.Fatalf("store rotate: %v", err)
		}
	}

	sess := requireStoreAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	name = resolvedApp(sess, acct, name, usage)
	res, err := sess.storeRotate(context.Background(), acct, name, *finish, credFor())
	if err != nil {
		log.Fatalf("store rotate: %v", err)
	}
	printStoreRotate(stdout, res, *finish)
}

// ---- output -----------------------------------------------------------------
//
// Every function below takes the reply the console already sent and prints
// it — no field here is guessed or extrapolated, and no line claims a box has
// converged. That split (network in run*, rendering in print*) is what lets
// the honesty rules below be tested directly against a literal apiStoreReply,
// with no stub server or credential file in the loop at all.

// printStoreCreate answers `carlos store create`: the prefix now declared,
// the env names it will eventually deliver, and the one sentence that keeps
// this from reading like a provision — nothing exists in any cloud account
// yet. When the deployment itself has no backend at all (Backend == ""),
// that fact is added too: a member cannot see CARLOS_STORE_BACKEND for
// themselves, and "declared, nothing happening" with no way to tell a queued
// request from a deployment that will never grant one fails the no-infra-
// access rule (AGENTS.md) just as surely as a missing CLI command would.
func printStoreCreate(w io.Writer, res apiStoreReply) {
	c := colorFor(w)
	prefix := ""
	if res.Declared != nil {
		prefix = res.Declared.EnvPrefix
	}
	fmt.Fprintf(w, "%s %s under prefix %s — delivers %s\n",
		c.ok("declared a store for"), res.App, prefix, strings.Join(res.EnvNames, ", "))
	mutedf(w, "nothing is provisioned until a deployment operator grants it (carlos store grant --app %s)", res.App)
	if res.Backend == "" {
		warnf(w, "this deployment has no object storage backend configured yet (the operator sets "+
			"CARLOS_STORE_BACKEND) — the declaration will simply wait until one is")
	}
}

// printStoreGrant answers `carlos store grant`: the walk already ran inline
// (the console's handleAPIStoreGrant does not return 200 until it has),
// which is why this can name the bucket/region/user rather than hedging like
// create does. What it does NOT claim is that a running instance has the new
// credential yet — that is still a converge a box does on its own poll, spec
// unchanged by grant having succeeded here.
func printStoreGrant(w io.Writer, res apiStoreReply) {
	c := colorFor(w)
	if res.Provisioned == nil {
		// Defensive only: handleAPIStoreGrant never answers 200 without a
		// provisioned block. If a future console did, this is still an
		// honest thing to print — the record's own state, nothing invented.
		fmt.Fprintf(w, "%s %s\n", c.ok("store granted for"), res.App)
		return
	}
	p := res.Provisioned
	fmt.Fprintf(w, "%s %s — bucket %s in %s, credential %s\n",
		c.ok("store granted for"), res.App, p.Bucket, p.Region, p.Principal)
	mutedf(w, "credentials are sealed into the app's config — running instances pick them up within seconds")
	printStoreIsolation(w, res)
}

// printStoreIsolation is the one line that keeps a grant on a non-AWS backend
// from over-promising. On a backend that mints per-app keys there is nothing
// to say — the credential reaches this bucket and nothing else, which is what
// anyone would assume — so it prints nothing at all. It speaks only where the
// truth is narrower than the assumption:
//
//	bucket-policy  the key is confined by the BUCKET, not by itself. Every
//	               store CARLOS made denies it; a bucket CARLOS did not make
//	               does not, and the operator is the only person who can know
//	               what else is in that project.
//	none           the operator turned the policy off. The delivered key
//	               reaches whatever their own key reaches, and a member
//	               reading `store status` deserves to know that before they
//	               put anything in the bucket.
func printStoreIsolation(w io.Writer, res apiStoreReply) {
	switch res.Isolation {
	case "bucket-policy":
		mutedf(w, "this key is confined to this bucket by the bucket's own policy — every store CARLOS "+
			"provisions here denies every other app's key, but a bucket CARLOS did not create is not covered")
	case "none":
		warnf(w, "this deployment grants without per-bucket isolation (CARLOS_STORE_BUCKET_POLICY=off) — "+
			"this key reaches every bucket the deployment's own store credential reaches")
	}
}

// printStoreRotate answers both `carlos store rotate` and `carlos store
// rotate --finish` — two different confirmations of two different walks, kept
// in one function because they share the app name and the ok() styling and
// nothing else worth factoring further.
func printStoreRotate(w io.Writer, res apiStoreReply, finish bool) {
	c := colorFor(w)
	if finish {
		// The walk retires the previous key; the reply's own Provisioned
		// block (PrevKeyID now empty, PendingFinish now false) is the
		// record of that, not a claim this line re-derives.
		//
		// "deleted" is only true where the console could delete it. On a
		// backend with no key API the key was removed from the bucket's
		// policy — it can no longer reach this app's data, which is what
		// finish is for — but it still EXISTS in the operator's project, and
		// saying "deleted" would leave a live credential nobody goes back to
		// clean up.
		if res.Backend != "" && !res.MintsKeys {
			fmt.Fprintf(w, "%s for %s\n", c.ok("previous key revoked"), res.App)
			mutedf(w, "it can no longer reach this bucket — but this backend has no key API, so the key "+
				"itself still exists in your provider's account: delete it there")
			return
		}
		fmt.Fprintf(w, "%s for %s\n", c.ok("previous key deleted"), res.App)
		return
	}
	key := ""
	if res.Provisioned != nil {
		key = res.Provisioned.KeyID
	}
	fmt.Fprintf(w, "%s %s — new key %s\n", c.ok("rotated the store credential for"), res.App, key)
	mutedf(w, "the old key stays active until `carlos store rotate --finish --app %s`", res.App)
}

// printStoreStatus answers `carlos store status` — the one sub-verb a member
// with no box access has for seeing all three of a record's blocks, plus the
// two facts nothing else in the CLI surfaces: config-delivery drift
// (missing_vars) and a rotation stuck mid-window (pending_finish).
//
// The provisioned timestamp is labelled "last credential change", never
// "provisioned at" — review finding from the walk design: it MOVES on every
// rotate and every drift repair, so a fixed-sounding label would misdescribe
// it the very first time either happens.
// printStoreSize prints the bucket's size from the console's daily storage
// sweep, dated, because it is up to a day old: status reads the last sweep
// rather than listing the bucket on every call.
func printStoreSize(w io.Writer, sz *apiStoreSize) {
	switch {
	case sz == nil:
		mutedf(w, "  size: not measured yet — the console sizes stores once a day")
	case sz.Unswept:
		warnf(w, "size: the %s sweep could not read this bucket (credential or endpoint) — no size known", sz.AsOf)
	default:
		n := sz.StoreBytes
		fmt.Fprintf(w, "  size: %s (as of %s)\n", humanBytes(&n), sz.AsOf)
	}
}

func printStoreStatus(w io.Writer, res apiStoreReply) {
	c := colorFor(w)
	fmt.Fprintf(w, "%s %s\n", c.head("store for"), res.App)
	if res.Backend == "" {
		warnf(w, "this deployment has no object storage backend configured yet (the operator sets CARLOS_STORE_BACKEND)")
	}
	if res.Declared == nil {
		mutedf(w, "not declared — carlos store create --app %s", res.App)
		return
	}
	fmt.Fprintf(w, "  declared: prefix %s, by %s at %s\n",
		res.Declared.EnvPrefix, res.Declared.By, res.Declared.At.Format(time.RFC3339))

	if res.Grant != nil {
		fmt.Fprintf(w, "  grant: by %s at %s", res.Grant.By, res.Grant.At.Format(time.RFC3339))
		if res.Grant.Bucket != "" {
			// The walk always records the resolved bucket here — minted or
			// adopted, the record does not distinguish — so this is not a
			// claim about provenance, just the bucket the grant resolved to.
			fmt.Fprintf(w, " (bucket %s)", res.Grant.Bucket)
		}
		fmt.Fprintln(w)
	}

	if res.Provisioned != nil {
		p := res.Provisioned
		fmt.Fprintf(w, "  provisioned: bucket %s in %s, credential %s, key %s — last credential change %s\n",
			p.Bucket, p.Region, p.Principal, p.KeyID, p.At.Format(time.RFC3339))
		printStoreIsolation(w, res)
		printStoreSize(w, res.Size)
	} else {
		mutedf(w, "  nothing is provisioned yet — waiting on a deployment operator (carlos store grant --app %s)", res.App)
	}

	if len(res.EnvNames) > 0 {
		fmt.Fprintf(w, "  delivers: %s\n", strings.Join(res.EnvNames, ", "))
	}
	if res.PendingFinish {
		warnf(w, "a rotation is pending finish — the previous key is still live: carlos store rotate --finish --app %s", res.App)
	}
	// Rotation is normally the member's own verb, and the whole point of it
	// is that a leaked key can be cycled at 2am without finding anybody. On a
	// backend with no key API that is not true: someone has to make a key in
	// the provider's console first. A member who discovers that at the moment
	// they need it has discovered it too late, so status says it up front.
	if res.Backend != "" && !res.MintsKeys {
		mutedf(w, "this deployment's backend (%s) has no API for creating keys — rotating means creating one "+
			"in your provider's console and passing it to `carlos store rotate --access-key ... --app %s`",
			res.Backend, res.App)
	}
	if len(res.MissingVars) > 0 {
		// Named as drift, not as a fresh failure: this is the same state a
		// healthy store passes through for a few seconds after every grant
		// or rotate, until the config reaches the app. It only means
		// something is actually wrong once it persists — which this CLI has
		// no way to know from one snapshot, so the line names the repair
		// rather than pronouncing a verdict.
		warnf(w, "drift: %s not yet delivered to this app's config — re-run `carlos store grant --app %s` to "+
			"repair (this rotates the credential)", strings.Join(res.MissingVars, ", "), res.App)
	}
}
