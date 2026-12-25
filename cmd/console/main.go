// Command console is the CARLOS platform console — the app behind
// https://platform.carlosframework.com. Sign up / sign in with Keymail, see
// your apps and their live platform state; with a signing key configured,
// promote, roll back, and run canaries from the browser. Registry access
// stays read-only; the only platform state the console writes is signed
// channel pointers in the deployment bucket.
//
// Verbs:
//
//	console serve                      run the HTTP server
//	console grant <address> <app>      make address an owner of app
//	console revoke <address> <app>     remove that ownership
//	console grant -operator <address>  make address a fleet operator
//	console revoke -operator <address> remove that operator role
//	console owners                     list every owner and their apps
//	console member -add <address> <account-sqid> [-role owner|member]
//	console member -remove <address> <account-sqid>
//	console member -list <account-sqid>
//	                                   membership IS authorization in the
//	                                   accounts model — a member can deploy
//	                                   every app in the account — so adding
//	                                   and REMOVING one is box-side authority
//	console migrate-app -app <a> -to <sqid>
//	                                   re-home an app onto another account —
//	                                   the console half of
//	                                   `carlos accounts migrate`
//
// serve reads: CONSOLE_ADDR (default 127.0.0.1:8090), CONSOLE_DB (default
// /data/console/console.db), CONSOLE_ORIGIN (required, e.g.
// https://platform.carlosframework.com), CONSOLE_KEYMAIL (default
// https://keymail.dev), CARLOS_REGISTRY (default /data/registry.db),
// CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR, CARLOS_RELEASE_PUBKEY,
// and optionally CARLOS_RELEASE_KEY (enables promote/rollback from the
// console; unset = read-only), CARLOS_SECRETS_PUBKEY (SERVED to CLI
// clients so `carlos secrets set` can seal with a login alone; never used
// here), PLATFORM_APPS_DOMAIN (the same variable the edge and agent read;
// enables the CLI's member-facing `carlos instances enable`, whose manifest
// domain is pinned to <sqid>.<this domain>), and CONSOLE_REDIRECT_HOSTS
// (comma-separated retired hostnames this console 301/308s to CONSOLE_ORIGIN
// — opt-in per host, so a host the API must keep answering on, like
// platform.carlosframework.com for CLI tokens, is simply left off).
//
// Object storage (issue #55) is off unless CARLOS_STORE_BACKEND is set, in
// which case it must be "aws" and CARLOS_STORE_REGION,
// CARLOS_STORE_BUCKET_PREFIX and CARLOS_STORE_USER_BOUNDARY are required
// (CARLOS_STORE_ENDPOINT is optional — set it for an S3-compatible backend). CARLOS_STORE_OPERATORS
// (comma-separated addresses) gates the GRANT door only — rotate is the
// member's own verb and destroy is the account owner's browser ceremony;
// it is read whether or not a backend is configured.
//
// Media conversion is off unless CARLOS_MEDIA_ENGINE is set to the
// media-engine module's output, which needs CARLOS_STORE_CONVERSION=1 and a
// store backend in the engine's region, account and bucket prefix, with no
// CARLOS_STORE_ENDPOINT.
// CARLOS_STORE_VERSIONING=1 lets members version their stores (store
// versioning spec §8.1); it needs CARLOS_STORE_BACKEND, refuses
// CARLOS_STORE_ENDPOINT, and is the console's half of the region-host
// module's store_versioning grant.
// CARLOS_STORE_WRITE_CREDENTIALS=1 lets apps mint write credentials (store
// write credential spec, 2026-11-25); it needs CARLOS_STORE_BACKEND, refuses
// CARLOS_STORE_ENDPOINT, and is the console's half of the region-host
// module's store_write_credentials grant. This release is phase 1: its doors
// refuse whatever the variable says.
// CARLOS_STORE_CONVERSION=1 alone turns on browser uploads. CARLOS_MEDIA_LIMITS
// overrides the engine's limits. See media.go.
//
// CARLOS_TEMPORARY_APPS=1 turns on temporary apps (carlos deploy
// --temporary); off by default, see the temporary static sites rollout.
//
// CARLOS_LIFETIMES_MIGRATE=1 turns on the incarnation migration pass, which
// moves fieldless instance records into slot-governed lifetimes; off by
// default until every box of the deployment runs this release.
//
// CARLOS_SIDECAR_ACCOUNTS (comma-separated account sqids) pauses native
// sidecars for every account it does not name: enabling sidecars and
// creating one answer 403 sidecars-paused, while list, get, wake and delete
// keep working and existing sidecars keep running. Native sidecars run on
// the flat tier, outside the nested tenants' isolation, until discussion
// #370 lands. Unset or empty is no gate. An entry that is not a sqid, or a
// value that names no sqid at all, stops the console at startup.
//
// CONSOLE_HA_POOL_ACCOUNTS (comma-separated account sqids) names the accounts
// that may put a record into a restricted pool: any pool named in any
// region's ha_pools in CONSOLE_HA_CAPACITY_CONFIG, whatever the record's
// region or kind (internal/console/hapool.go). Four doors gate on it and
// refuse every other account (403 ha-pool-not-allowed at a JSON door, a
// flash on the browser form): the instance create door, the standalone
// sidecar create door, app create with "ha" (the API's and the browser
// form's), and the instance enable door's first create of a born-HA app's
// manifest. Unset or empty is NOBODY, the opposite of
// CARLOS_SIDECAR_ACCOUNTS on purpose, and operators are not exempt: an
// operator account must be listed too. The list is read once at startup, so
// changing it is a console restart. It parses like CARLOS_SIDECAR_ACCOUNTS:
// an entry that is not a sqid, or a value that names no sqid at all, stops
// the console at startup.
//
// Tenant email (task 17) reads CARLOS_MAIL_OPERATORS (comma-separated
// addresses; narrows the fleet-operator bit further for the pause/cap
// door only — see mailOperators' doc comment), CARLOS_MAIL_REGION,
// CARLOS_MAIL_PLATFORM_SUFFIX, CARLOS_MAIL_DMARC_RUA,
// CARLOS_MAIL_SNS_TOPIC_ARN and CARLOS_MAIL_USER_BOUNDARY (below). All six
// are read regardless of whether a mail Provisioner is wired.
// CARLOS_MAIL_REGION set turns it on: mailBackends
// constructs a real AWS SES/IAM Provisioner, and every email door stops
// 404ing (mailProvisionerGate); unset leaves the Provisioner nil, same
// "config costs nothing to hold ahead of the backend" reasoning as
// CARLOS_STORE_OPERATORS above. CARLOS_MAIL_PLATFORM_SUFFIX set additionally
// turns on a Route53 DNS Writer, so CARLOS publishes DNS for domains under
// that suffix itself rather than handing the member records to publish by
// hand. Unlike object storage, a construction failure for either (bad
// region, no AWS credentials, an AWS outage) is logged and leaves the
// field nil rather than stopping the console from booting — see
// mailBackends' doc comment.
//
// CARLOS_MAIL_USER_BOUNDARY is the one mail setting that IS fatal. With
// CARLOS_MAIL_REGION set it is required: the ARN of the IAM managed policy
// every sending user (/carlos-mail/ path) is created under, as
// CARLOS_STORE_USER_BOUNDARY is for store users (mailUserBoundary). The
// boundary should allow ses:SendRawEmail (the one action the inline policy,
// mail.SendPolicyJSON, grants) and nothing else; each user's inline policy
// narrows it to that app's identities. A user created before the boundary
// existed is given it the next time EnsureUser or MintKey runs for it
// (`carlos email enable`, a standalone credential, a domain change
// refreshing the app's policies, or a key rotation), and
// CARLOS_MAIL_BOUNDARY_SWEEP=1 sweeps every /carlos-mail/ user once at
// start (sweepMailBoundaries) for the ones no walk reaches. So the console
// role needs iam:PutUserPermissionsBoundary on user/carlos-mail/* beside
// CreateUser, GetUser, PutUserPolicy and the key calls, and iam:ListUsers
// (account-wide, Resource "*") for the sweep. Condition
// PutUserPermissionsBoundary on iam:PermissionsBoundary equal to this ARN
// from the start, or the role can set any boundary at all. Once every
// console runs a build that sets the boundary and the sweep reports every
// user bounded, condition CreateUser and PutUserPolicy on it as well.
// EnsureUser sets the boundary before it writes the policy, so a
// conditioned PutUserPolicy does not block the backfill. The rollout order
// is in README.md.
// Never grant iam:DeleteUserPermissionsBoundary; nothing here calls it.
//
// The console's own email (the invite fallback when Keymail cannot deliver)
// sends From CARLOS_CONSOLE_MAIL_FROM, defaulting to
// noreply@console-mail.bab.<CARLOS_MAIL_PLATFORM_SUFFIX> when the suffix is set.
// It needs CARLOS_MAIL_REGION (a mail Provisioner) and the host role's
// ses:SendEmail grant from infra/modules/region-host's console_mail_from and
// console_mail_region variables, which must equal the resolved From and
// CARLOS_MAIL_REGION. With neither a From nor a suffix there is no console
// email, and invites go by Keymail or by hand. If the domain is already an
// SES identity the console did not create, mail.EnsureDomain refuses it
// until a _carlos-mail.<domain> TXT proof is published (#216). There is no
// console email while CARLOS_HOST_CLAIM is on, because the console mailer
// does not yet go through the claim mail gate (#250).
// CARLOS_CONSOLE_NAME is how the console's emails name it ("Your sign-in link
// for <name>"); unset, they say "the CARLOS platform".
// CARLOS_CONSOLE_THEME is the brand the sign-in and approval pages wear: unset
// for the neutral look, or "carloku". Any other value stops the console from
// starting.
//
// grant/revoke/owners need only CONSOLE_DB.
package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/awsmanaged"
	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/dnsrec"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/geo"
	"github.com/carlosframework/platform/internal/geoip"
	"github.com/carlosframework/platform/internal/identity"
	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/perf"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/registrar/openprovider"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootaws"
	"github.com/carlosframework/platform/internal/s3meter"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/steering"
	"github.com/carlosframework/platform/internal/zonehost/route53zones"
)

func main() {
	rootaws.ScrubEnvironment()
	log.SetFlags(0)
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case console.GeoipVerifyVerb:
		// The GeoIP verifier child (internal/console/geoipverify.go): parses
		// an untrusted .mmdb so the serving process never has to.
		os.Exit(console.RunGeoipVerify(os.Args[2:], os.Stdout))
	case "serve":
		serve()
	case "grant", "revoke":
		verb := os.Args[1]
		fs := flag.NewFlagSet(verb, flag.ExitOnError)
		operator := fs.Bool("operator", false, "grant/revoke the fleet-operator role instead of an app")
		fs.Parse(os.Args[2:])
		args := fs.Args()
		if len(args) >= 1 && verb == "grant" {
			// The identity contract (internal/identity): a grant goes to
			// exactly the identity a sign-in produces, or to nobody.
			address, ok := identity.Canonical(args[0])
			if !ok {
				log.Fatalf("%q is not a keymail address: expected <user>@<host> in plain ASCII, e.g. paul@keymail.dev", args[0])
			}
			args[0] = address
		}
		// A revoke is NOT canonicalised: it acts on the exact stored row the
		// operator names, so a legacy row (Sam@..., or a non-ASCII one) is
		// revoked as itself and never confused with its lower-case twin. A
		// revoke that matches no row refuses rather than reporting success.
		st := openConsoleDB()
		var err error
		switch {
		case *operator:
			// Box-side only, exactly like an app grant: no app argument, and
			// it works whether or not the address has ever signed in.
			if len(args) != 1 {
				log.Fatalf("usage: console %s -operator <address>", verb)
			}
			if verb == "revoke" {
				if held, herr := st.IsOperator(args[0]); herr != nil {
					log.Fatal(herr)
				} else if !held {
					log.Fatalf("%q is not a fleet operator, so nothing was revoked. Name the address exactly as it is stored.", args[0])
				}
			}
			err = st.SetOperator(args[0], verb == "grant")
		default:
			if len(args) != 2 {
				log.Fatalf("usage: console %s <address> <app>", verb)
			}
			if verb == "grant" {
				err = st.Grant(args[0], args[1])
			} else {
				apps, aerr := st.AppsFor(args[0])
				if aerr != nil {
					log.Fatal(aerr)
				}
				if !slices.Contains(apps, args[1]) {
					log.Fatalf("%q does not hold %s, so nothing was revoked. Name the address exactly as it is stored.", args[0], args[1])
				}
				err = st.Revoke(args[0], args[1])
			}
		}
		if err != nil {
			log.Fatal(err)
		}
	case "member":
		runMember(os.Args[2:])
	case "migrate-app":
		migrateApp(os.Args[2:])
	case "hosts-used":
		runHostsUsed(os.Args[2:])
	case "restore":
		runRestore(os.Args[2:])
	case "owners":
		st := openConsoleDB()
		owners, err := st.Owners()
		if err != nil {
			log.Fatal(err)
		}
		addrs := make([]string, 0, len(owners))
		for a := range owners {
			addrs = append(addrs, a)
		}
		sort.Strings(addrs)
		for _, a := range addrs {
			fmt.Printf("%s\t%s\n", a, strings.Join(owners[a], " "))
		}
	default:
		usage()
	}
}

func usage() {
	log.Fatal("usage: console serve | grant [-operator] <address> [<app>] | revoke [-operator] <address> [<app>] | owners | " +
		"member -add|-remove <address> <account-sqid> [-role owner|member] | member -list <account-sqid> | " +
		"migrate-app -app <app> -to <sqid> [-from <sqid>] | " +
		"hosts-used roster -o <file> | hosts-used activate -roster <file> -listings <file> [-close-fleet <fleet>]... | hosts-used invalidate | hosts-used raise-floor -release <vX.Y.Z> -checkout <dir> | " +
		"restore [-at <time>] [-check] | restore -if-missing | restore -adopt")
}

// migrateApp completes the second half of `carlos accounts migrate`: that
// verb moves the app's bucket objects and re-stamps its registry routes, but
// the console's own app→account row is CONSOLE state, and the carlos binary
// has no business opening this database. So the move finishes here, box-side,
// exactly like `console grant`.
//
// Idempotent, so an operator who is unsure whether it landed can run it
// again; an unknown app or account is refused before anything is written.
func migrateApp(args []string) {
	fs := flag.NewFlagSet("migrate-app", flag.ExitOnError)
	app := fs.String("app", "", "app to move")
	to := fs.String("to", "", "destination account sqid")
	from := fs.String("from", "", "source account sqid (default: the one account that claims the app)")
	fs.Parse(args)
	if *app == "" || *to == "" {
		log.Fatal("usage: console migrate-app -app <app> -to <sqid> [-from <sqid>]")
	}
	st := openConsoleDB()
	defer st.Close()

	dst, err := st.AccountBySqid(*to)
	if err != nil {
		log.Fatal(err)
	}
	if dst == nil {
		log.Fatalf("no account %q in this console — create it first (the switcher's \"New account\", or carlos accounts create)", *to)
	}
	holders, err := st.AppAccounts(*app)
	if err != nil {
		log.Fatal(err)
	}
	if len(holders) == 0 {
		log.Fatalf("no app %q in this console", *app)
	}
	if len(holders) == 1 && holders[0] == dst.ID {
		fmt.Printf("%s is already in %s (%s) — nothing to do\n", *app, *to, dst.Name)
		return
	}

	var src int64
	switch {
	case *from != "":
		a, err := st.AccountBySqid(*from)
		if err != nil {
			log.Fatal(err)
		}
		if a == nil {
			log.Fatalf("no account %q in this console", *from)
		}
		src = a.ID
	case len(holders) == 1:
		src = holders[0]
	default:
		// Several accounts claim this name — legitimate, since names are
		// unique per account rather than globally. Picking one would re-home
		// the wrong tenant's app, so say which ones and stop.
		var names []string
		for _, id := range holders {
			if a, _ := st.AccountByID(id); a != nil {
				names = append(names, a.Sqid+" ("+a.Name+")")
			}
		}
		log.Fatalf("%q is claimed by several accounts — pass -from <sqid>: %s", *app, strings.Join(names, ", "))
	}
	if err := st.MoveApp(*app, src, dst.ID); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("moved %s to %s (%s)\n", *app, *to, dst.Name)
}

// startLogReports starts serve's workers that only log, on the stop's
// worker context: two claim workers through startClaimWorker, and the
// hourly S3 request line through work.
func startLogReports(work *workers, startClaimWorker func(name string)) {
	// Once, at boot: log any route already sitting at another app's platform
	// apex (internal/console/apex.go). Reports; repairs nothing.
	startClaimWorker("ReportApexSquats")
	// Spec §5.7: after any roll, list possible placement discrepancies for
	// operator review. Read-only; never blocks startup.
	startClaimWorker("LogPlacementDiscrepancies")
	// The hourly S3 request line (spec 2026-11-27-s3-polling-3 §3.3): what
	// this process's S3 clients asked for in the hour, by kind and key class;
	// requests to any bucket but the deployment bucket count as data.
	s3meter.SetDeploymentBucket(strings.TrimSpace(os.Getenv("CARLOS_DEPLOYMENT_BUCKET")))
	work.Go("LogS3Requests", func(ctx context.Context) { s3meter.LogEvery(ctx, time.Hour, log.Printf) })
}

// startFleetWorkers starts, through serve's startClaimWorker (so on the
// stop's worker context), the fleet workers. Each is off on a host-claim
// console.
func startFleetWorkers(startClaimWorker func(name string)) {
	// Managed fleets 1b (rules 2, 4, 5, 8): every 5 minutes, label existing
	// fleet records to the box their binding names, move records off lost
	// and draining boxes, and pause with an alert while a fleet box is below
	// the label floor.
	startClaimWorker("FleetRelabel")
	startClaimWorker("ManagedFleets")
	// Managed fleets 2c-lite (rule 14): the hourly report-only orphan sweep,
	// one machine listing per region (internal/console/managedsweep.go). Off
	// with no managed compute provider.
	startClaimWorker("ManagedOrphanSweep")
}

// startSignedObjectPasses starts, through serve's startClaimWorker, the
// passes that keep the console's signed objects fresh.
func startSignedObjectPasses(startClaimWorker func(name string)) {
	// Door keys (#175 P7): re-sign every app's record before its 72-hour
	// expiry, once at startup and then every 12 hours. Inert without a
	// signing key or a deployment bucket.
	startClaimWorker("StartDoorKeyResign")
	// The inference publisher (internal/console/inference_publish.go): signs
	// the authority object from the console tables on change and every 15
	// minutes, under the policy writer lease. Off on a host-claim console
	// and without CONSOLE_INFERENCE_URL, CONSOLE_INFERENCE_BOX or a key.
	startClaimWorker("StartInferencePublisher")
}

// startSignin is the sign-in gate's start (spec §5.2): the start-up
// transaction that makes the console's sign-in keys, or resets every gate
// and cuts every old pass off when the key was lost, runs first and
// before the console serves; a failure stops the console. Then, through
// serve's startClaimWorker, the sign-in workers. console.Open never makes
// the keys, so a verb that only opens the database (console member) cannot.
// srv is for the workers the later sign-in work adds here.
func startSignin(st *console.Store, srv *console.Server, startClaimWorker func(name string)) {
	// One bounded SQL transaction at start, before the console serves; the
	// stop's worker context is not passed in, and a start must not be cut
	// short by it, so it runs detached.
	if err := st.InitSigninSecret(context.Background()); err != nil {
		log.Fatalf("console: sign-in keys: %v", err)
	}
	// Every minute, the used sign-in attempts that have expired.
	startClaimWorker("SigninAttemptSweep")
	// Every hour, member removals stamped more than 12 hours and 5
	// minutes ago, for the accounts that never publish a list.
	startClaimWorker("SigninRevocationSweep")
	// Member removals to the edges within seconds: at once after a removal
	// this process commits, and every 5 seconds for removals committed by
	// another process; each publish is followed by one serial bump.
	startClaimWorker("SigninDrain")
	// Each account's revocation list, at start and then 3 minutes after
	// its last publish, so the edges keep admitting its sign-in apps.
	startClaimWorker("SigninRenew")
	// What makes a set or a clear of a sign-in gate take effect: every
	// unfinished one at start, when the lifetimes gate turns on and every 5
	// minutes, and each at once after the change that began it.
	startClaimWorker("SigninFinish")
}

// startStoreObjectPasses starts, through serve's startClaimWorker (so on
// the stop's worker context), the claim workers that work on objects in
// apps' stores.
func startStoreObjectPasses(startClaimWorker func(name string)) {
	// The object-storage scan pass advances each opted-in store's coverage
	// (internal/console/scanpass.go). It returns immediately when no engine
	// is configured, which is every deployment that has not opted in.
	startClaimWorker("StartScanPass")
	// The on-demand drain, on its own clock (spec §7.2). Separate goroutine
	// from the sweep above and not a phase inside it: a queue phase behind a
	// sequential per-app budget would starve for as long as the sweep takes.
	startClaimWorker("StartScanDrain")
	// The media conversion pass (internal/console/mediapass.go): recover,
	// track, dispatch, clean up and prune media_jobs every 5 seconds. It
	// returns immediately with no media engine configured, and on a
	// host-claim console.
	startClaimWorker("StartMediaPass")
}

// startAccountPasses starts, the same way, the passes over what an account
// may do.
func startAccountPasses(startClaimWorker func(name string)) {
	// The plan limits pass (internal/console/planlimits.go): publishes each
	// account's limits record. A no-op with CARLOS_PLAN_CATALOG unset.
	startClaimWorker("StartPlanLimitsPass")
	startClaimWorker("StartPlanGracePass")
	// The emails an operator's suspension owes
	// (internal/console/opactions_mail.go).
	startClaimWorker("StartOperatorEmails")
}

// notePriceBook records the price book this console starts with; with billing
// off there is none. A book edited under a version the console has started
// with refuses to start: approval is a new version (spec §3).
func notePriceBook(st *console.Store, billing *console.BillingConfig) {
	if billing == nil {
		return
	}
	book := billing.Book
	err := st.NotePriceBook(book.Version, book.Digest(), book.Status, time.Now())
	if errors.Is(err, console.ErrPriceBookEdited) {
		log.Fatalf("console: price book %s changed without a new version", book.Version)
	}
	if err != nil {
		log.Fatalf("console: recording price book %s: %v", book.Version, err)
	}
}

// scanCallbackSigner is the scan webhook's signer from
// CARLOS_SCAN_WEBHOOK_KEY (and _PREVIOUS while a key rolls), nil when no key
// is set. A previous key with no current one is a misconfiguration.
func scanCallbackSigner(getenv func(string) string) (*console.CallbackSigner, error) {
	key, previous := getenv("CARLOS_SCAN_WEBHOOK_KEY"), getenv("CARLOS_SCAN_WEBHOOK_KEY_PREVIOUS")
	if key == "" && previous != "" {
		return nil, errors.New("console: CARLOS_SCAN_WEBHOOK_KEY_PREVIOUS is set without CARLOS_SCAN_WEBHOOK_KEY")
	}
	if key == "" {
		return nil, nil
	}
	return console.NewCallbackSigner(key, previous)
}

func serve() {
	// The serve lock (servelock_*.go), held for the life of the process:
	// the offline hosts-used verbs need the console stopped, and refuse
	// while this is held; a second console on this database refuses here.
	// Any error refuses: a console serving without the lock is one an
	// offline verb could run under.
	lockDB := envOr("CONSOLE_DB", "/data/console/console.db")
	lock, err := takeServeLock(lockDB)
	if errors.Is(err, errServeLockHeld) {
		log.Fatalf(msgServeLockHeld, lockDB+".serve.lock")
	}
	if err != nil {
		log.Fatalf("console: take the serve lock %s: %v", lockDB+".serve.lock", err)
	}
	defer lock.Close()
	origin := strings.TrimSuffix(os.Getenv("CONSOLE_ORIGIN"), "/")
	if origin == "" {
		log.Fatal("set CONSOLE_ORIGIN (e.g. https://platform.carlosframework.com)")
	}
	pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		log.Fatal(err)
	}
	// The signing key is optional: without it the console runs read-only and
	// the promote/rollback surface is disabled. Never logged, never rendered.
	var key ed25519.PrivateKey
	if os.Getenv("CARLOS_RELEASE_KEY") != "" {
		// A SCOPED key here would be a silent trap: the console signs every
		// promotion as if it held the root key, so a scoped seed would produce
		// pointers with no grant attached, which nothing in the fleet accepts
		// — and the operator would learn about it from a box that stopped
		// adopting. Scoped keys are for automation; the console promotes with
		// the deployment's own authority or not at all.
		if release.IsScopedSeed(os.Getenv("CARLOS_RELEASE_KEY")) {
			log.Fatal("console: CARLOS_RELEASE_KEY holds a scoped key — the console promotes with the deployment's ROOT key or runs read-only with none; a scoped key would sign pointers the fleet refuses")
		}
		key, err = release.ParseSigningKey(os.Getenv("CARLOS_RELEASE_KEY"), "CARLOS_RELEASE_KEY")
		if err != nil {
			log.Fatal(err)
		}
	} else {
		log.Print("console: CARLOS_RELEASE_KEY unset — promotions disabled, running read-only")
	}
	// Before anything is opened: a typo in the allowlist must stop the
	// console rather than quietly pause, or unpause, the wrong accounts.
	sidecarAccts, err := sidecarAccounts(os.Getenv)
	if err != nil {
		log.Fatalf("console: %v", err)
	}
	haPoolAccts, err := haPoolAccounts(os.Getenv)
	if err != nil {
		log.Fatalf("console: %v", err)
	}
	hostClaim := hostClaimEnabled(os.Getenv)
	st := openServeDB(hostClaim)
	// One request-timing ring for the whole console: the server records
	// into it, and the S3 clients below count their calls into it, so a
	// page's S3 requests are charged to the page that made them (and a
	// background job's to the job).
	rec := new(perf.Recorder)
	storeProvisioner, storeDeployment := storeBackend(rec)
	storeScanner, seedAntivirus := storeScannerFor(storeDeployment)
	pdfLimits, pdfAddr, err := pdfSettings(os.Getenv)
	if err != nil {
		log.Fatalf("console: %v", err)
	}
	// Media conversion (media.go): off with its settings unset, and a wrong
	// setting stops the boot here.
	mediaCfg := mediaConfig(storeDeployment, rec)
	catalog, err := planCatalog()
	if err != nil {
		// A broken catalog must never quietly mean "no limits".
		log.Fatalf("console: CARLOS_PLAN_CATALOG: %v", err)
	}
	// The launch sponsorship (internal/console/plansponsor.go), settled
	// HERE: before NewServer materializes the bucket's accounts, and before
	// any worker or the listener. It records the rule every account insert
	// applies from then on. One that does not settle runs this start with
	// plans and billing off, never with plans on and the rule unrecorded.
	// An old rule that could not be removed stops the start: systemd
	// restarts the console, and no stale rule outlives a start.
	catalog, plansOff, err := sponsorAtStart(st, catalog, time.Now())
	if err != nil {
		log.Fatalf("console: launch sponsorship: %v", err)
	}
	// Billing (plans 6a): dormant unless CARLOS_BILLING is test or live.
	// Every failure names the variable, never its value.
	billingCfg, err := billingConfigFor(os.Getenv, catalog, plansOff)
	if err != nil {
		log.Fatal(err)
	}
	notePriceBook(st, billingCfg)
	callbackSigner, err := scanCallbackSigner(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	mailDep := mailDeployment()
	mailBoundary, err := mailUserBoundary(mailDep.Region, os.Getenv("CARLOS_MAIL_USER_BOUNDARY"))
	if err != nil {
		log.Fatal(err)
	}
	newMailProvisioner := func(ctx context.Context, region string) (mail.Provisioner, error) {
		return mail.NewAWSProvisioner(ctx, region, mailBoundary)
	}
	mailProvisioner, dnsWriter := mailBackends(mailDep, newMailProvisioner, dnsrec.NewRoute53Writer)
	domainRegistrar, domainZones, domainApex, domainCatalog, err := domainBackends(os.Getenv,
		func(cfg openprovider.Config) (registrar.Registrar, error) { return openprovider.New(cfg) },
		route53zones.New)
	if err != nil {
		log.Fatal(err)
	}
	// One release.Store, named, because the senders sweep below needs the
	// same one the server got.
	rel := openStore(rec)
	consoleMail, ensureConsoleMail := consoleMailer(mailDep, rel, mailProvisioner, dnsWriter, mail.NewSESEmailSender, hostClaim)
	dbBucket, dbRegion, dbPrefix, placement := dbDoorWiring()
	dbVersions, err := claimVersionedReader(hostClaim, dbBucket, dbRegion, os.Getenv)
	if err != nil {
		log.Fatalf("console: versioned database reader: %v", err)
	}
	// The seed doors write seeds/ at the root of the same data bucket the db
	// door reads and the box's activator writes (seeded-instances spec §3.1).
	var seedData release.Store
	if dbBucket != "" {
		if sd, err := release.NewS3StoreIn(context.Background(), dbBucket, dbRegion); err != nil {
			log.Printf("console: seed data store: %v (the seed doors will answer 503)", err)
		} else {
			seedData = console.TimeS3Store(sd, rec)
		}
	}
	retiredSecretsEnvelopeV2()
	// Every background loop the console runs, from the GeoIP reader's on,
	// runs on work's context, so a stop cancels them together and waits for
	// them (stop.go).
	work := newWorkers(context.Background(), time.Now)
	geoReader := consoleGeoReader(strings.TrimSpace(os.Getenv("CONSOLE_GEOIP_DB")), work)
	regionalIngress, err := regionIngress(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	demoConfig, err := demo.LoadConfig(os.Getenv)
	if err != nil {
		log.Fatalf("%v: %v", console.DemoConfigError(), err)
	}
	demoAlerts, err := console.LoadDemoAlertConfig(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	demoTermsURL, demoAbuseAddress := demoClaimFooterEnv(os.Getenv)
	costScope, err := costScopeFromEnv(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	cfg := console.Config{
		DemoAlerts:               demoAlerts,
		DemoAPIOrigin:            os.Getenv("CONSOLE_DEMO_API_ORIGIN"),
		Demo:                     demoConfig,
		DemoTermsURL:             demoTermsURL,
		DemoAbuseAddress:         demoAbuseAddress,
		Origin:                   origin,
		Keymail:                  envOr("CONSOLE_KEYMAIL", "https://keymail.dev"),
		SESEventsToken:           strings.TrimSpace(os.Getenv("CARLOS_SES_EVENTS_TOKEN")),
		Registry:                 envOr("CARLOS_REGISTRY", "/data/registry.db"),
		Releases:                 rel,
		AnalyticsRetentionDays:   os.Getenv("CARLOS_ANALYTICS_RETENTION_DAYS"),
		AnalyticsRetentionDryRun: os.Getenv("CARLOS_ANALYTICS_RETENTION_DRY_RUN"),
		// The deployment bucket's NAME, from the same variable openStore()
		// opens it with — /fleet/architecture draws the box -> bucket edge
		// from it. Empty on a CARLOS_DEPLOYMENT_DIR deployment, which
		// correctly draws no bucket node.
		Bucket:     os.Getenv("CARLOS_DEPLOYMENT_BUCKET"),
		HomeRegion: strings.TrimSpace(os.Getenv("CONSOLE_HOME_REGION")),
		RegionHA:   regionHAEnabled(os.Getenv),
		// The app policy writer lease (ruling 10), in the deployment bucket. A
		// CARLOS_DEPLOYMENT_DIR deployment has none: its console is the sole
		// writer.
		PolicyLease: policyLeaseFor(os.Getenv),
		// The deployment's AWS account id, the trust anchor of the Phase 1
		// move door's box identity check (unset: no box verifies).
		AWSAccount: strings.TrimSpace(os.Getenv("CARLOS_AWS_ACCOUNT")),
		// What the operator declares that AWS account holds: the bill pull
		// stamps each bill's basis from it.
		CostScope:  costScope,
		AppRegions: appRegionsSwitch(os.Getenv("CONSOLE_APP_REGIONS")),
		// Region HA P1a: hosts created in these regions are born HA.
		HARegions:           haRegionsList(os.Getenv("CONSOLE_HA_REGIONS")),
		HACapacityConfig:    os.Getenv("CONSOLE_HA_CAPACITY_CONFIG"),
		HACapacityDirectory: os.Getenv("CARLOS_DEPLOYMENT_DIR"),
		// GeoIP (geoip spec §11.3): the CONSOLE_GEOIP_DB override when set,
		// otherwise the follower of this box's own edge mirror.
		GeoIP:       geoLocator(geoReader),
		GeoIPReader: geoReader,
		// Next to CONSOLE_DB, on disk (an upload can be 1 GiB), and used
		// for nothing else: NewServer clears it (geoip spec §4.2).
		GeoipStagingDir: filepath.Join(filepath.Dir(envOr("CONSOLE_DB", "/data/console/console.db")), "geoip-staging"),
		// --from restores and import spools, next to CONSOLE_DB on disk;
		// NewServer clears the pool's own leftovers from it.
		SeedScratchDir: filepath.Join(filepath.Dir(envOr("CONSOLE_DB", "/data/console/console.db")), "scratch", "seeds"),
		// The alert connector seal's key, next to CONSOLE_DB and outside it
		// (fleet alerts spec §5.1).
		AlertSealKeyPath: filepath.Join(filepath.Dir(envOr("CONSOLE_DB", "/data/console/console.db")), "alert-connectors.key"),
		// The alert engine's beat, beside it: the console box's agent reads
		// it as CARLOS_ALERT_ENGINE_BEAT (fleet alerts spec §8).
		AlertEngineBeatPath: filepath.Join(filepath.Dir(envOr("CONSOLE_DB", "/data/console/console.db")), "alert-engine.beat"),
		SeedData:            seedData,
		// The feed (geoip spec §10.1). The key goes nowhere but MaxMind.
		GeoipFeed:           os.Getenv("CONSOLE_GEOIP_FEED"),
		GeoipMaxMindAccount: strings.TrimSpace(os.Getenv("CONSOLE_GEOIP_MAXMIND_ACCOUNT")),
		GeoipMaxMindKey:     strings.TrimSpace(os.Getenv("CONSOLE_GEOIP_MAXMIND_KEY")),
		BoxLabel:            consoleBoxLabel(),
		// The carlos db door's data bucket and this box's placement
		// (dbDoorWiring).
		HostClaim:                 hostClaim,
		RunKeysEnabled:            os.Getenv("CARLOS_RUN_KEYS") == "on", // keyed run creates, once every box carries run_keys
		HostConsoleID:             os.Getenv("CARLOS_CONSOLE_ID"),
		DBVersions:                dbVersions,
		HibernateBucket:           dbBucket,
		HibernateRegion:           dbRegion,
		HibernatePrefix:           dbPrefix,
		Region:                    placement,
		DBForward:                 dbForward(),
		ReleasePub:                pub,
		Key:                       key,
		EdgeIPs:                   edgeIPs(),
		RegionIngress:             regionalIngress,
		SecretsPub:                secretsPub(),
		RegionSecretsPub:          regionSecretsPub(),
		AppsDomain:                appsDomain(),
		AppsDomainAliasAccounts:   strings.FieldsFunc(os.Getenv("CONSOLE_APPS_DOMAIN_ALIAS_ACCOUNTS"), func(r rune) bool { return r == ',' || r == ' ' }),
		SteeringHost:              steeringHost(),
		RedirectHosts:             redirectHosts(),
		DenyDomains:               denyDomains(),
		TunnelHost:                tunnelHost(),
		Shares:                    shareSettings(),
		ReservePlatformDomains:    reservePlatformDomains(),
		DomainProof:               domainProof(),
		SignupsClosed:             signupsClosed(),
		ModeratorPolicy:           moderatorPolicy(),
		Registrar:                 domainRegistrar,
		ZoneHost:                  domainZones,
		DomainApex:                domainApex,
		DomainCatalog:             domainCatalog,
		StoreProvisioner:          storeProvisioner,
		StoreScanner:              storeScanner,
		PDFEngine:                 pdfAddr,
		PDFLimits:                 pdfLimits,
		MediaConfig:               mediaCfg,
		ScanSeedFromDeprecatedEnv: seedAntivirus,
		ScanBudget:                envDuration("CARLOS_STORE_SCAN_BUDGET", time.Minute),
		ScanInterval:              envDuration("CARLOS_STORE_SCAN_INTERVAL", 24*time.Hour),
		ScanMaxSigAge:             envDuration("CARLOS_CLAMD_MAX_SIG_AGE", 168*time.Hour),
		CallbackSigner:            callbackSigner,
		StoreDeployment:           storeDeployment,
		StoreMaxPerApp:            envCount("CARLOS_STORE_MAX_PER_APP", 0),
		StoreOperators:            storeOperators(),
		PlanCatalog:               catalog,
		Billing:                   billingCfg,
		TemporaryApps:             os.Getenv("CARLOS_TEMPORARY_APPS") == "1",
		LifetimesMigrate:          os.Getenv("CARLOS_LIFETIMES_MIGRATE") == "1",
		// CARLOS_ACME_DELEGATION_ZONE — the same variable the edge reads
		// (internal/edge/wildcard.go's newWildcardFromEnv) for the same
		// delegated-ACME story; NewServer normalizes it (lowercase, trim).
		// Deliberately independent of PLATFORM_APPS_DOMAIN (#167's blind
		// spot), so it is read raw here rather than folded into appsDomain().
		DelegationZone: os.Getenv("CARLOS_ACME_DELEGATION_ZONE"),
		// MailDeployment/MailOperators/MailProvisioner/DNSWriter
		// (tenant-email task 17): mailBackends above constructs the last
		// two, and only when the corresponding coordinate is configured —
		// CARLOS_MAIL_REGION for the SES/IAM Provisioner,
		// CARLOS_MAIL_PLATFORM_SUFFIX for the Route53 Writer. An unset
		// deployment (every deployment as of this change) gets both nil,
		// exactly as before this wiring: no AWS call at boot, every email
		// door still 404s (mailProvisionerGate). Once a region is set,
		// mailProvisionerGate opens and the doors route through a real SES
		// estate; a construction failure there (bad region, missing
		// credentials, an AWS outage) is logged loudly and leaves the
		// field nil rather than failing console boot — see mailBackends'
		// own doc comment for why that direction, unlike storeBackend's,
		// is deliberate. A nil DNSWriter with a platform suffix set is
		// also a supported, non-degraded shape on its own: platform email
		// domains emit records for the member to publish instead of
		// CARLOS publishing them (mailDeploymentFor's doc comment in
		// internal/console/apimail.go).
		MailDeployment:  mailDep,
		MailOperators:   mailOperators(),
		MailProvisioner: mailProvisioner,
		DNSWriter:       dnsWriter,
		// ConsoleMail is the console's own email sender, the invite fallback
		// when Keymail cannot deliver (consoleMailer above). nil on every
		// deployment with no From address or no mail Provisioner — invites
		// then fall through to the hand-off link.
		ConsoleMail: consoleMail,
		// ConsoleName is how the console's emails name it (CARLOS_CONSOLE_NAME).
		ConsoleName: os.Getenv("CARLOS_CONSOLE_NAME"),
		// ConsoleTheme is the sign-in and approval pages' brand.
		ConsoleTheme: os.Getenv("CARLOS_CONSOLE_THEME"),
		// The STUN/TURN relay (relay spec §5). The region list is the whole
		// switch: unset is every deployment until an operator arms one, and
		// it leaves the relay doors refusing and no background loop running.
		RelayRegions:   relayRegions(),
		RelayOperators: relayOperators(),
		// Who may roll the platform's own binary besides the ops account's
		// owners (discussion #176). Unset is the owner-only console.
		SystemOperators: systemOperators(),
		PlatformDomain:  platformDomain(),
		// The sidecar pause (internal/console/sidecarsgate.go). Unset is no
		// gate; set, only these accounts may enable or create a sidecar.
		SidecarAccounts: sidecarAccts,
		// The HA pool allowlist (internal/console/hapool.go). Unset is
		// nobody; set, only these accounts may create a record whose pool
		// is named in any region's ha_pools.
		HAPoolAccounts: haPoolAccts,
	}
	backup := consoleBackup(lockDB, &cfg)
	// The Phase 1 moves switch (CARLOS_MOVES_PHASE1, off by default, index
	// D13): applied after the literal so a test can prove it reaches the
	// config (applyMovesSwitch).
	applyMovesSwitch(&cfg, os.Getenv)
	// The instance usage switch (CONSOLE_INSTANCE_USAGE, off by default):
	// the usage read and the usage role's mint (applyInstanceUsageSwitch).
	applyInstanceUsageSwitch(&cfg, os.Getenv)
	// The inference gateway's origin and box (applyInferenceConfig); an
	// invalid value is logged and left unset, so inference stays off.
	applyInferenceConfig(&cfg, os.Getenv)
	// The single-tenant declaration (CARLOS_DEPLOYMENT_SINGLE_TENANT, rootfs
	// spec §5.7). A value the boxes would read differently stops the console
	// here rather than let it allow creates every box refuses.
	if err := applySingleTenant(&cfg, os.Getenv); err != nil {
		log.Fatal(err)
	}
	if cfg.HostClaim {
		cfg.WakeRetryReset = console.NewProductionWakeRetryReset()
	}
	cfg.Perf = rec
	// Managed fleets' cloud providers (2b-2 Task 6): configureManagedFleets.
	// Opted in but incomplete stops the console here.
	if err = configureManagedFleets(&cfg); err != nil {
		log.Fatal(err)
	}
	cfg.HADataStores = buildHADataStores(context.Background(), cfg, rec, release.NewS3StoreIn)
	srv, err := console.NewServer(cfg, st)
	if err != nil {
		log.Fatal(err)
	}
	srv.WarnSignupsClosed()
	// A build that is not a release version keeps every release floor off
	// (#1060): say so once, here, rather than leave each floor to fail
	// silently.
	if msg, ok := srv.NotReleaseBuildWarning(); ok {
		log.Print(msg)
	}
	capacityCtx, stopCapacity := context.WithCancel(work.ctx)
	defer stopCapacity()
	capacityDone := startHACapacity(capacityCtx, srv, cfg)
	// The graceful stop (stop.go): drain the requests, cancel and join the
	// workers and the capacity observer, then release the app policy writer
	// lease, so a rolled console's successor need not wait out its TTL (the
	// housekeeper's "graceful stand-down must be reachable"). The capacity
	// observer is joined before the lease is released. Armed here, before
	// the first worker starts; until serving begins a signal stops with no
	// requests to drain.
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGTERM, os.Interrupt)
	stop := &consoleStop{
		work:         work,
		stopCapacity: stopCapacity,
		capacityDone: capacityDone,
		release:      srv.ReleasePolicyWriter,
		drain:        stopDrainBound,
		cutGrace:     stopCutGrace,
		workerWait:   stopWorkerBound,
		backup:       backup,
		logf:         log.Printf,
		now:          time.Now,
	}
	handOff := stop.untilServing(sigs, os.Exit)
	// The startup steps below run on work's context, which an early stop
	// cancels. A step that then fails is the stop's doing, not a fault: it
	// waits for the stop to exit instead of exiting 1 under it.
	fatalUnlessStopping := func(format string, a ...any) {
		if work.ctx.Err() != nil {
			handOff() // a stop has begun: blocks until it exits
		}
		log.Fatalf(format, a...)
	}
	// The console mailer's identity ensure (consoleMailer above) — makes or
	// re-reads the sending domain's SES/DKIM identity. Started here, not in
	// NewServer, same reasoning as the alert watcher below: constructing a
	// Server never starts a goroutine or sends mail. Bounded: the AWS SDK has
	// no overall timeout, and an ensure that never returns would hold the
	// mailer for good (a send gives up at its own deadline, but every one
	// would).
	work.Go("ensureConsoleMail", func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		ensureConsoleMail(ctx)
	})
	// The senders migration's tail (tenant-email senders design §5): once a
	// release has passed with every console writing senders/app.json, an
	// operator sets CARLOS_MAIL_LEGACY_SWEEP=1 and the next start deletes the
	// email.json objects that have already been replaced. Off by default, and
	// it never touches an app that has not been migrated.
	if os.Getenv("CARLOS_MAIL_LEGACY_SWEEP") == "1" {
		work.Go("sweepLegacyMail", func(ctx context.Context) { sweepLegacyMail(ctx, cfg.HostClaim, rel, st) })
	}
	// The mail user boundary backfill (CARLOS_MAIL_USER_BOUNDARY): an
	// operator sets CARLOS_MAIL_BOUNDARY_SWEEP=1 and the next start puts the
	// boundary on every /carlos-mail/ user that lacks it, including users no
	// walk will reach again, and logs whether all of them now carry it. Off
	// by default. It only ever sets the configured boundary, never removes
	// one, and touches no bucket record. Refused under CARLOS_HOST_CLAIM, as
	// the legacy sweep is: it would act on IAM users outside the claim mail
	// gate and the apps' permits.
	if os.Getenv("CARLOS_MAIL_BOUNDARY_SWEEP") == "1" {
		work.Go("sweepMailBoundaries", func(ctx context.Context) {
			sweepMailBoundaries(ctx, cfg.HostClaim, mailProvisioner, log.Printf)
		})
	}
	// The S3 change index's reader (CARLOS_CHANGE_INDEX=read, change-index
	// design §4.6): the run and seed sweeps read their records through a
	// view over the deployment store, rebuilt at start and every backstop.
	// The relay reconcile shares the view's watch (#336), so its quiet
	// ticks cost one conditional read of the index. Armed before any worker
	// starts. Unset is nil: every sweep walks the bucket and every relay
	// tick reconciles in full, as before.
	var edgesWatch *release.ChangeWatch
	var demoView *provision.RecordView
	if v, w := armChangeIndex(os.Getenv, cfg.HostClaim, rel); v != nil {
		srv.SetRecordView(v)
		srv.SetChangeWatch(w)
		demoView = v
		edgesWatch = w
	}
	if err := srv.SetManagedConfigWatch(work.ctx, edgesWatch); err != nil {
		log.Printf("console: managed configuration: %v", err)
	}
	recoveryCtx, recoveryCancel := context.WithTimeout(work.ctx, 10*time.Second)
	recoveryErr := srv.ReconcileDemoJobs(recoveryCtx, true)
	recoveryCancel()
	if recoveryErr != nil {
		fatalUnlessStopping("console: demo job recovery: %v", recoveryErr)
	}
	if demoView != nil || cfg.Demo.Enabled || cfg.Demo.BoxMode() {
		work.Go("recordViewBackstopLoop", func(ctx context.Context) { recordViewBackstopLoop(ctx, demoView, srv) })
	}
	work.Go("RunDemoJobs", func(ctx context.Context) { srv.RunDemoJobs(ctx, edgesWatch) })
	// The region labels' name map (region labels spec §3.2): one edges read
	// at start, then at most every 10 minutes on a generation change, else
	// every 30 (±10%).
	work.Go("RunRegionNames", func(ctx context.Context) { srv.RunRegionNames(ctx, edgesWatch) })
	// The restore-test reader (member backups slice 2b): every box's
	// control/verify/<ref>.json, read at start, then per moved scope while
	// the change index vouches, with a relist at most every 6 hours. Stored
	// synchronously, before the server listens; its tick runs in its own
	// goroutine, which the stop waits for like any worker.
	work.Spawn("StartVerifyReader", func(ctx context.Context) <-chan struct{} {
		return srv.StartVerifyReader(ctx, edgesWatch)
	})
	// The move pass's pages (moves Plan 5 Task 7): the console's alert sinks,
	// armed before the claim runtime binds the pass, so no pass runs unarmed.
	armMovesPaging(work.ctx, cfg, os.Getenv)
	if err := srv.ConfigureClaimRuntime(work.ctx); err != nil {
		fatalUnlessStopping("console: claim recovery: %v", err)
	}
	// The fleet owner record backfill (rootfs apps Plan 4 D7): once per
	// start, every fleet's accounts/<acct>/fleets/<fleet>.json, create-only,
	// so fleets made before the create door wrote it can run rootfs apps.
	// Started after ConfigureClaimRuntime, which swaps cfg.Releases for its
	// boundary, so the goroutine never races that swap. Bounded, and it
	// never holds up serving; a no-op with no store or registry.
	//
	// Then the app placement backfill (fleet secrets key plan ruling R-1):
	// the placement column from routes, for apps placed before the column
	// existed. Not before the first seal: sealKeyFor reads the same routes
	// until it lands.
	startPostClaimWork(work, cfg, srv)
	// Each claim worker runs on work's context under its own name.
	startClaimWorker := func(name string) {
		work.Go(name, func(ctx context.Context) { srv.RunClaimWorker(ctx, name) })
	}
	// The alert engine reads the alert signals every minute, steps the
	// incidents and sends what they owe (internal/console/alertwatch.go).
	// It refuses on a host-claim console and says so in its job status.
	// Started here rather than in NewServer so constructing a Server —
	// which every console test does — never starts a goroutine or sends
	// anything.
	startClaimWorker("StartHostReports")
	startClaimWorker("StartAlertEngine")
	// The geoip orphan sweep and D1 expiry, at startup and daily.
	startClaimWorker("StartGeoipJobs")
	// The moves console record (moves Task 13): with the switch on or a
	// secrets key, best-effort, logged by the method itself.
	startClaimWorker("PublishMovesConsole")
	// The economics pass writes the daily usage/census/storage/statement
	// objects and pulls the AWS bill (internal/console/economicspass.go).
	// Same placement rule as the alert engine: started here, never in
	// NewServer, so constructing a Server stays goroutine-free.
	startClaimWorker("StartClaimRecoveryPass")
	startClaimWorker("StartEconomicsPass")
	// The infrastructure inventory pass writes infra/inventory.json for
	// /fleet/architecture (internal/console/infrapass.go). Same placement
	// rule as the economics pass: started here, never in NewServer.
	startClaimWorker("StartInfraPass")
	// The store object passes: scanning and media conversion. Same
	// placement rule again: started here, never in NewServer.
	startStoreObjectPasses(startClaimWorker)
	// The temporary-app expiry pass (internal/console/expirypass.go). Same
	// placement rule as every pass above: started here, never in NewServer.
	startClaimWorker("StartExpiryPass")
	startAccountPasses(startClaimWorker)
	// Looks for apps' icons on their own sites as pages report them awake
	// (internal/console/appicon_find.go). Off on a host-claim console.
	startClaimWorker("IconFinder")
	// The billing sync (internal/console/billingpass.go, plans 6a): returns
	// at once with CARLOS_BILLING off.
	startClaimWorker("StartBillingSyncPass")
	startClaimWorker("StartDomainPurchasePass")
	// The plans deployment marker (internal/console/plansmarker.go): once per
	// start. Writes nothing on a deployment that never set a catalog.
	startClaimWorker("PublishPlansMarker")
	// The run sweep (internal/console/runsweep.go): expires queued runs,
	// ends lost ones, deletes a day-old run's objects. Same placement rule.
	startClaimWorker("StartRunSweep")
	// The seeds sweep (internal/console/seedsweep.go, seeded-instances spec
	// §3.1, §5.6): abandons stale reservations and imports, finishes
	// rolled-back seeds, deletes snapshots no live seed needs. Same
	// placement rule as every pass above.
	startClaimWorker("StartSeedsPass")
	// The lifetimes cutover watch (internal/console/lifetimes_cutover.go):
	// reads control/lifetimes-cutover.json every 10 seconds, turns instance
	// lifetimes on once the work admitted before it has drained, and runs the
	// claims-off app materialisation as its first admitted iteration. Off on
	// a host-claim console.
	startClaimWorker("StartLifetimesCutoverWatch")
	// The lifetime recovery pass (internal/console/lifetimes_recovery.go):
	// every 60 seconds, finishes or ends each create and orphan retirement
	// a crash or a failed write left pending. It does work only once
	// lifetimes are on, and is off on a host-claim console.
	startClaimWorker("StartLifetimeRecoveryPass")
	// The incarnation migration pass (internal/console/lifetimes_migrate.go):
	// every 60 seconds, moves up to 50 fieldless instance records into
	// slot-governed lifetimes, oldest first. Off unless
	// CARLOS_LIFETIMES_MIGRATE=1, it does work only once lifetimes are on,
	// and is off on a host-claim console.
	startClaimWorker("StartIncarnationMigrationPass")
	// The relay's writer lease and its converging reconcile
	// (internal/console/relayops.go). Same placement rule as every pass
	// above, and it returns immediately when CARLOS_RELAY_REGIONS is empty —
	// which is every deployment that has not armed a relay.
	startClaimWorker("StartRelay")
	// The email-events push (internal/console/mailpush.go): delivers the
	// SES outcomes an app asked to be told about. Same placement rule as
	// every pass above; with nothing queued, a pass is two indexed queries.
	startClaimWorker("StartMailEventPush")
	startSignedObjectPasses(startClaimWorker)
	// The fleet-address report (internal/console/egressfleet.go, #328):
	// re-checks every live egress allow against the boxes' published
	// addresses on an edges change and the 30-minute backstop, and alerts.
	// Read-only, on every console; idle with no allow.
	startClaimWorker("StartEgressReport")
	// The workers that only log, for an operator to read.
	startLogReports(work, startClaimWorker)
	startFleetWorkers(startClaimWorker)
	startSignin(st, srv, startClaimWorker)
	// The link sync (internal/console/links_sync.go): every 10 seconds,
	// and once at start, writes the hub registry's channel for each linked
	// deployment whose last write failed. Reads only the console database.
	startClaimWorker("LinkSync")
	addr := envOr("CONSOLE_ADDR", "127.0.0.1:8090")
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fatalUnlessStopping("console: listen %s: %v", addr, err)
	}
	log.Printf("console: %s listening on %s", origin, addr)
	// ReadHeaderTimeout guards against Slowloris-style slow-header connection
	// exhaustion — same value and reasoning as internal/edge's public
	// listeners (edge.go). This console holds no long-lived proxied
	// connections (no WebSockets), unlike the edge, so unlike the edge it
	// also sets ReadTimeout: a body-size cap (sesEventMaxBody,
	// apiShipMaxBytes, …) bounds BYTES, not TIME, and a connection trickling
	// one byte at a time never trips it. Task 15 added the console's first
	// unauthenticated body-reading route (sesevents.go) — the SES ingest
	// endpoint has no login to slow an attacker down before they reach it —
	// which is what makes a slow-body hold worth closing off here rather
	// than leaving it as a theoretical gap. 5 minutes is generous enough for
	// the largest `carlos ship` upload (apiShipMaxBytes, 256 MiB) over a
	// genuinely slow connection, while still bounding a connection that
	// would otherwise sit open forever.
	//
	// No Addr: the listener above is already open and Serve takes it
	// directly, so Addr would be a field nothing reads.
	httpSrv := console.NewHTTPServer(srv)
	// AFTER the listener is open and the store has migrated (openConsoleDB
	// and NewServer both ran above), so readiness means what it says. With
	// console.service declared Type=notify, a build that dies before this
	// line fails its restart — and the adopt pass rolls the symlink back and
	// starts the previous version, instead of stamping a build that never
	// served (internal/release/adopt.go).
	// The fleet socket too, answering only the box doors (fleetsocket.go).
	attachWithFleetSocket(stop, httpSrv)
	handOff()
	backup.Start()
	if err := NotifyReady(); err != nil {
		log.Printf("console: notifying systemd of readiness: %v", err)
	}
	os.Exit(stop.serve(ln, sigs))
}

// openServeDB is openConsoleDB for the serving console. With
// CARLOS_HOST_CLAIM on, the database opens gated: the schema migrates on the
// trusted boot seam, the table census runs, and every connection is armed
// before NewServer, so no handler or pass ever sees an unarmed connection.
// Flag-off it is openConsoleDB.
func openServeDB(hostClaim bool) *console.Store {
	if !hostClaim {
		return openConsoleDB()
	}
	st, err := console.OpenGated(envOr("CONSOLE_DB", "/data/console/console.db"))
	if err != nil {
		log.Fatal(err)
	}
	return st
}

func openConsoleDB() *console.Store {
	// Administrative verbs share the structural SQL boundary. Without an
	// app permit, legacy app grants and migration refuse in enabled mode.
	opener := console.Open
	if hostClaimEnabled(os.Getenv) {
		opener = console.OpenGated
	}
	db := envOr("CONSOLE_DB", "/data/console/console.db")
	lock, err := takeDirLock(db, false)
	if errors.Is(err, errServeLockHeld) {
		log.Fatal(msgRestoreRunning)
	}
	if err != nil {
		log.Fatal(err)
	}
	dbDirLock = lock
	st, err := opener(db)
	if err != nil {
		log.Fatal(err)
	}
	return st
}

// dbDirLock is held until the process ends.
var dbDirLock *os.File

// optionalStore is openStore for the verbs that would LIKE the deployment
// bucket but must work without it. `console member` reads account manifests
// out of it to catch up on accounts minted by `carlos accounts create`; a box
// with neither variable set is a legal deployment (grant/revoke/owners have
// always needed only CONSOLE_DB), and refusing to run there would take away
// the membership tooling on exactly the boxes least able to spare it.
func optionalStore() release.Store {
	if os.Getenv("CARLOS_DEPLOYMENT_BUCKET") == "" && os.Getenv("CARLOS_DEPLOYMENT_DIR") == "" {
		return nil
	}
	return openStore(nil)
}

// openStore mirrors the carlos CLI's ~10-line store-open helper (cli.go);
// duplicated here because cmd/console cannot import package main. An S3
// store's HTTP requests are timed and counted into rec (nil counts
// nothing): each in the console request that made it, or in rec's
// background counts.
func openStore(rec *perf.Recorder) release.Store {
	if b := os.Getenv("CARLOS_DEPLOYMENT_BUCKET"); b != "" {
		s, err := release.NewDeploymentS3Store(context.Background(), b)
		if err != nil {
			log.Fatal(err)
		}
		return console.TimeS3Store(s, rec)
	}
	if d := os.Getenv("CARLOS_DEPLOYMENT_DIR"); d != "" {
		ds := release.NewDirStore(d)
		ds.EnableChangeIndex()
		return ds
	}
	log.Fatal("set CARLOS_DEPLOYMENT_BUCKET (S3) or CARLOS_DEPLOYMENT_DIR (local)")
	return nil
}

// secretsPub reads CARLOS_SECRETS_PUBKEY for the console to SERVE to CLI
// clients (the config door) — never to USE. The console has no business
// sealing or opening anything: secrets are sealed on the operator's machine
// and opened on the box that holds CARLOS_SECRETS_KEY, and this half only
// encrypts, which is why it is safe to hand out at all.
//
// Optional, like CARLOS_RELEASE_KEY: unset simply omits the field from the
// config response and leaves every `carlos secrets set` needing the env var
// in its own environment. Garbage is refused HERE, at boot, rather than
// served to every CLI to choke on — a pubkey that doesn't parse would
// otherwise surface as a seal failure on somebody else's machine, hours
// later, with nothing pointing back at this variable.
func secretsPub() string {
	raw := strings.TrimSpace(os.Getenv("CARLOS_SECRETS_PUBKEY"))
	if raw == "" {
		return ""
	}
	if _, err := appconfig.ParsePublicKey(raw, "CARLOS_SECRETS_PUBKEY"); err != nil {
		log.Fatal(err)
	}
	return raw
}

// regionSecretsPub reads CONSOLE_REGION_SECRETS_PUBKEYS: the public half of
// each region's own secrets key, as <region>=<key> pairs separated by commas
// (region secrets key spec §3). Unset is every deployment before it: one
// key for every region. A list that does not parse stops the console here,
// like a CARLOS_SECRETS_PUBKEY that does not (secretsPub); what needs the
// rest of the configuration (the home region, the deployment key) is
// refused by console.NewServer.
func regionSecretsPub() map[string]string {
	keys, err := console.ParseRegionSecretsKeys(os.Getenv("CONSOLE_REGION_SECRETS_PUBKEYS"))
	if err != nil {
		log.Fatal(err)
	}
	return keys
}

// appsDomain reads PLATFORM_APPS_DOMAIN — the same variable the edge and
// the host agent read — for the CLI's member-facing `carlos instances
// enable` door, which pins manifests to <sqid>.<this domain>. Garbage is
// refused HERE, at boot, rather than stamped into a manifest every future
// instance host gets validated against (the secretsPub precedent): the
// suffix rides into bucket keys verbatim, so "*.oncarlos.com" copied off a
// DNS record would produce records the reconcile pass skips — and protects
// — forever. Unset is a legal deployment: the door answers 503 naming the
// store-mode operator act.
// steeringHost derives this deployment's DNS-steering hostname —
// edge.<apps-domain>, the name the steering converger keeps one latency A
// record per armed edge on (multi-region ingress spec, Part 4) — for the
// console's custom-domain guidance.
//
// The armed test is steering.SteeringZoneID(): the SAME read, with the same
// validation, that the converger itself performs on the box
// (internal/host/steering_loop.go). That is deliberate — it is what stops
// this console advertising a CNAME target no pass maintains. Unset (every
// deployment today) or malformed leaves this "" and every guidance string
// stays byte-for-byte the A-record sentence it has always been.
func steeringHost() string {
	if steering.SteeringZoneID() == "" {
		return ""
	}
	d := appsDomain()
	if d == "" {
		log.Print("console: CARLOS_STEERING_ZONE_ID is set but PLATFORM_APPS_DOMAIN is not — no steering hostname to advertise; custom-domain guidance keeps the A-record form")
		return ""
	}
	return "edge." + d
}

func appsDomain() string {
	d := strings.ToLower(strings.TrimSpace(os.Getenv("PLATFORM_APPS_DOMAIN")))
	if d == "" {
		return ""
	}
	if !provision.ValidHostShape(d) {
		log.Fatalf("console: PLATFORM_APPS_DOMAIN %q is not a valid domain (dot-joined DNS labels, no wildcard, no leading dot)", d)
	}
	return d
}

// storeBackend builds the object-storage half of the console's config from
// CARLOS_STORE_* (issue #55): the Provisioner that creates buckets and mints
// keys, and the deployment-wide coordinates every store inherits. Unset
// CARLOS_STORE_BACKEND is a legal deployment — members may still declare
// stores, and the operator doors refuse with a nil provisioner.
//
// EVERY DEFECT IS FATAL HERE, at boot, rather than surfaced as a refusal
// later, and the backend name most of all: a typo'd backend that fell back to
// "unconfigured" would boot a console that answers "this deployment has no
// object storage" to an operator who configured one — the single most
// confusing answer available, on the box least able to explain it. The
// coordinates are fatal for a harder reason: region and bucket prefix are
// stamped into the bucket names and IAM policies this console creates, so a
// console booted without them would create an estate somewhere the operator
// did not choose, and the RECORD would then say that is where the app's data
// lives. CARLOS_STORE_ENDPOINT stays optional: an empty endpoint is what
// "real AWS S3" means (objstore.NewAWSProvisioner).
func storeBackend(rec *perf.Recorder) (objstore.Provisioner, objstore.Deployment) {
	logConsoleCapabilities()
	// Read first, so a CARLOS_STORE_VERSIONING with no backend is refused
	// rather than ignored with the rest of an unset store config.
	versioning, err := storeVersioningOn(os.Getenv)
	if err != nil {
		log.Fatalf("console: %v", err)
	}
	writeCredentials, err := storeWriteCredentialsOn(os.Getenv)
	if err != nil {
		log.Fatalf("console: %v", err)
	}
	regions, err := storeRegionsFrom(os.Getenv)
	if err != nil {
		log.Fatalf("console: %v", err)
	}
	backend := strings.TrimSpace(os.Getenv("CARLOS_STORE_BACKEND"))
	if backend == "" {
		return nil, objstore.Deployment{}
	}
	if backend != "aws" {
		log.Fatalf("console: CARLOS_STORE_BACKEND %q is not a backend this build knows — the only value is \"aws\" (leave it unset for a deployment with no object storage)", backend)
	}
	region := strings.TrimSpace(os.Getenv("CARLOS_STORE_REGION"))
	if region == "" {
		log.Fatal("console: CARLOS_STORE_BACKEND is set — also set CARLOS_STORE_REGION (the region buckets are created in, e.g. eu-west-1)")
	}
	prefix := strings.TrimSpace(os.Getenv("CARLOS_STORE_BUCKET_PREFIX"))
	if prefix == "" {
		log.Fatal("console: CARLOS_STORE_BACKEND is set — also set CARLOS_STORE_BUCKET_PREFIX (bucket names are globally unique; e.g. carlos-)")
	}
	// The prefix is the head of every bucket name this console will ever mint
	// (objstore.MintedBucket), so a prefix that cannot BEGIN a legal S3 name —
	// "Carlos-", "carlos_", a leading dot — is a first grant that fails deep
	// inside the walk, against a live cloud account, for whoever tries first.
	// Checked against the shortest name it could produce (a 4-char account
	// sqid and a 1-char app), because that is the tightest case the same
	// function will judge later.
	if !objstore.ValidBucketName(prefix + "aaaa-a") {
		log.Fatalf("console: CARLOS_STORE_BUCKET_PREFIX %q cannot start an S3 bucket name — lowercase letters, digits, dots and hyphens only, starting alphanumeric (e.g. carlos-)", prefix)
	}
	// The permissions boundary is fatal for the hardest reason on this list.
	// Provisioning a store means CreateUser and PutUserPolicy, and a role
	// holding those two without a boundary can mint a principal wider than
	// itself — the console box's own credentials become a route to the whole
	// cloud account. The deployment's IAM conditions both calls on this ARN
	// (infra/modules/region-host publishes it as store_user_boundary_arn), so
	// a console booted without it would fail every grant at the CreateUser
	// step anyway. Failing here says why, once, instead of once per tenant.
	boundary := strings.TrimSpace(os.Getenv("CARLOS_STORE_USER_BOUNDARY"))
	if boundary == "" {
		log.Fatal("console: CARLOS_STORE_BACKEND is set — also set CARLOS_STORE_USER_BOUNDARY (the permissions-boundary policy ARN store users are created under; infra/modules/region-host outputs it as store_user_boundary_arn)")
	}
	endpoint := strings.TrimSpace(os.Getenv("CARLOS_STORE_ENDPOINT"))
	p, err := objstore.NewAWSProvisionerRegions(context.Background(), region, regions, endpoint, boundary, console.TimeS3HTTP(rec), console.TimeIAMHTTP(rec))
	if err != nil {
		log.Fatal(err)
	}
	return p, objstore.Deployment{Backend: backend, Region: region, Endpoint: endpoint, BucketPrefix: prefix, Versioning: versioning, WriteCredentials: writeCredentials}
}

// configureManagedFleets sets cfg's managed fleet providers (2b-2 Task 6),
// only on an explicit opt-in. Unset leaves both nil and admission answers
// 503; opted in but incomplete is an error that stops the console, as the
// app-store backend does. system/managed-fleets.json "enabled" stays the
// admission switch. Extracted from serve for the code-health ratchet; the
// errors are serve's fatal lines, word for word.
func configureManagedFleets(cfg *console.Config) error {
	var err error
	if cfg.ManagedCompute, cfg.ManagedStorage, cfg.ManagedDeployment, err = managedProvidersFromEnv(context.Background(), os.Getenv); err != nil {
		return fmt.Errorf("console: %v", err)
	}
	// The parsed Config is what boxes freeze and what signs their ready
	// records: opted in, both must be there.
	if cfg.ManagedCompute != nil && (cfg.TunnelHost == "" || len(cfg.Key) != ed25519.PrivateKeySize) {
		return errors.New("console: managed fleets are opted in, but the console has no fleet hub host or release signing key") // COPY
	}
	if cfg.ManagedCompute != nil && !cfg.ReleasePub.Equal(cfg.Key.Public()) {
		return errors.New("console: managed fleets are opted in, but CARLOS_RELEASE_KEY and CARLOS_RELEASE_PUBKEY are not one key pair") // COPY
	}
	return nil
}

// Managed fleet provider settings. The backend is the opt-in; every other
// variable is required once it is set.
var (
	managedAccountRE = regexp.MustCompile(`^[0-9]{12}$`)
	managedRegionRE  = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$`)
	managedTagRE     = regexp.MustCompile(`^[A-Za-z0-9._:/=+@-]{1,256}$`)
	managedPrefixRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,23}$`)
	managedPathRE    = regexp.MustCompile(`^/(?:[A-Za-z0-9+=,.@_-]+/)+$`)
	managedPolicyRE  = regexp.MustCompile(`^arn:aws:iam::([0-9]{12}):policy/(?:[A-Za-z0-9+=,.@_-]+/)*[A-Za-z0-9+=,.@_-]{1,128}$`)
)

// managedProvidersFromEnv builds the managed fleet compute and storage
// providers and names the deployment they own. CARLOS_MANAGED_FLEETS_BACKEND
// unset is nil, nil, "" with no error: managed fleets stay off and admission
// answers 503. "aws" requires every CARLOS_MANAGED_FLEET_* variable, a hub
// host (CARLOS_TUNNEL_HOST: boxes freeze it and probes go through it) and
// CARLOS_RELEASE_KEY (the key that signs each box's ready record); any
// missing or invalid one is an error naming it. Any other backend is an
// error: a fake is never substituted. No network call is made here.
func managedProvidersFromEnv(ctx context.Context, getenv func(string) string) (compute.Provisioner, fleetstore.Provisioner, string, error) {
	get := func(k string) string { return strings.TrimSpace(getenv(k)) }
	backend := get("CARLOS_MANAGED_FLEETS_BACKEND")
	if backend == "" {
		return nil, nil, "", nil
	}
	// COPY: every error below is shown to the operator at console start.
	if backend != "aws" {
		return nil, nil, "", fmt.Errorf("CARLOS_MANAGED_FLEETS_BACKEND %q is not a backend this build knows. the only value is \"aws\" (leave it unset to keep managed fleets off)", backend) // COPY
	}
	need := func(k, what string) (string, error) {
		v := get(k)
		if v == "" {
			return "", fmt.Errorf("CARLOS_MANAGED_FLEETS_BACKEND is set. also set %s (%s)", k, what) // COPY
		}
		return v, nil
	}
	deployment, err := need("CARLOS_MANAGED_FLEET_DEPLOYMENT", "the deployment name every managed box is tagged with, such as dev") // COPY
	if err != nil {
		return nil, nil, "", err
	}
	if !managedTagRE.MatchString(deployment) {
		return nil, nil, "", errors.New("CARLOS_MANAGED_FLEET_DEPLOYMENT must be letters, digits and . _ : / = + @ - only") // COPY
	}
	account, err := need("CARLOS_MANAGED_FLEET_ACCOUNT_ID", "the 12-digit AWS account managed boxes run in") // COPY
	if err != nil {
		return nil, nil, "", err
	}
	if !managedAccountRE.MatchString(account) {
		return nil, nil, "", errors.New("CARLOS_MANAGED_FLEET_ACCOUNT_ID must be a 12-digit AWS account ID") // COPY
	}
	rawRegions, err := need("CARLOS_MANAGED_FLEET_REGIONS", "the AWS regions managed boxes may run in, comma-separated, such as eu-west-1") // COPY
	if err != nil {
		return nil, nil, "", err
	}
	var regions []string
	seen := map[string]bool{}
	for _, r := range strings.Split(rawRegions, ",") {
		r = strings.TrimSpace(r)
		if !managedRegionRE.MatchString(r) || seen[r] {
			return nil, nil, "", fmt.Errorf("CARLOS_MANAGED_FLEET_REGIONS must list distinct AWS region names, such as eu-west-1; %q is not one", r) // COPY
		}
		seen[r] = true
		regions = append(regions, r)
	}
	iamRegion, err := need("CARLOS_MANAGED_FLEET_IAM_REGION", "the region the console calls IAM through, such as us-east-1") // COPY
	if err != nil {
		return nil, nil, "", err
	}
	if !managedRegionRE.MatchString(iamRegion) {
		return nil, nil, "", errors.New("CARLOS_MANAGED_FLEET_IAM_REGION must be an AWS region name, such as us-east-1") // COPY
	}
	prefix, err := need("CARLOS_MANAGED_FLEET_BUCKET_PREFIX", "the start of every fleet bucket name; the infrastructure module outputs it as managed_fleet_bucket_prefix") // COPY
	if err != nil {
		return nil, nil, "", err
	}
	if !managedPrefixRE.MatchString(prefix) || strings.HasPrefix(prefix, "xn--") || strings.HasPrefix(prefix, "sthree-") || strings.HasPrefix(prefix, "amzn-s3-demo-") {
		return nil, nil, "", errors.New("CARLOS_MANAGED_FLEET_BUCKET_PREFIX must be up to 24 lowercase letters, digits or hyphens, starting with a letter or digit, and must not start with xn--, sthree- or amzn-s3-demo-") // COPY
	}
	userPath, err := need("CARLOS_MANAGED_FLEET_USER_PATH", "the IAM path fleet users are created under; the infrastructure module outputs it as managed_fleet_user_path") // COPY
	if err != nil {
		return nil, nil, "", err
	}
	if len(userPath) > 512 || !managedPathRE.MatchString(userPath) {
		return nil, nil, "", errors.New("CARLOS_MANAGED_FLEET_USER_PATH must be an IAM path below the root, at most 512 characters, such as /carlos-managed-fleet/") // COPY
	}
	if strings.HasPrefix(userPath, "/carlos-store/") || strings.HasPrefix("/carlos-store/", userPath) {
		return nil, nil, "", errors.New("CARLOS_MANAGED_FLEET_USER_PATH must not overlap the object storage user path /carlos-store/") // COPY
	}
	boundary, err := need("CARLOS_MANAGED_FLEET_BOUNDARY", "the permissions boundary fleet users are created under; the infrastructure module outputs it as managed_fleet_user_boundary_arn") // COPY
	if err != nil {
		return nil, nil, "", err
	}
	if m := managedPolicyRE.FindStringSubmatch(boundary); m == nil || m[1] != account {
		return nil, nil, "", errors.New("CARLOS_MANAGED_FLEET_BOUNDARY must be an IAM policy ARN in the account CARLOS_MANAGED_FLEET_ACCOUNT_ID names") // COPY
	}
	// The hub host and the signing key are judged as the console parses
	// them for its own Config (tunnelHost, ParseSigningKey), not by raw
	// presence: "." or a URL is no host, and a scoped or malformed key
	// signs nothing a box accepts.
	switch host := tunnelHostFrom(getenv); {
	case host == "":
		return nil, nil, "", errors.New("CARLOS_MANAGED_FLEETS_BACKEND is set. also set CARLOS_TUNNEL_HOST: managed boxes connect to the fleet hub there, and the console checks them through it") // COPY
	case !managedHostname(host):
		return nil, nil, "", errors.New("CARLOS_TUNNEL_HOST must be a bare hostname such as tunnel.example.com, with no scheme, port or path") // COPY
	}
	switch raw := getenv("CARLOS_RELEASE_KEY"); {
	case raw == "":
		return nil, nil, "", errors.New("CARLOS_MANAGED_FLEETS_BACKEND is set. also set CARLOS_RELEASE_KEY: the console signs each managed box's ready record with it") // COPY
	case release.IsScopedSeed(raw):
		return nil, nil, "", errors.New("CARLOS_RELEASE_KEY holds a scoped key. managed boxes accept ready records signed only with the deployment's root key") // COPY
	default:
		key, err := release.ParseSigningKey(raw, "CARLOS_RELEASE_KEY")
		if err != nil {
			return nil, nil, "", err
		}
		// Boxes verify each ready record with the public key frozen from
		// CARLOS_RELEASE_PUBKEY; a record signed with another key would
		// never admit a box.
		pub, err := release.ParsePublicKey(getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
		if err != nil || !pub.Equal(key.Public()) {
			return nil, nil, "", errors.New("CARLOS_RELEASE_KEY and CARLOS_RELEASE_PUBKEY are not one key pair. managed boxes verify ready records signed with CARLOS_RELEASE_KEY using CARLOS_RELEASE_PUBKEY") // COPY
		}
	}
	// Both configurations are checked whole before either constructor runs.
	ccfg := awsmanaged.ComputeConfig{Deployment: deployment, AccountID: account, Regions: regions}
	scfg := awsmanaged.StorageConfig{Deployment: deployment, AccountID: account, IAMRegion: iamRegion, BucketPrefix: prefix, UserPath: userPath, BoundaryARN: boundary, Regions: regions}
	if err := awsmanaged.ValidateStorageConfig(scfg); err != nil {
		return nil, nil, "", fmt.Errorf("the CARLOS_MANAGED_FLEET_* settings are not usable: %w", err) // COPY
	}
	c, err := awsmanaged.NewCompute(ctx, ccfg)
	if err != nil {
		return nil, nil, "", fmt.Errorf("managed fleets: %w", err)
	}
	st, err := awsmanaged.NewStorage(ctx, scfg)
	if err != nil {
		return nil, nil, "", fmt.Errorf("managed fleets: %w", err)
	}
	return c, st, deployment, nil
}

var managedLabelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// managedHostname is a bare DNS name, as boxes freeze it
// (managedboot.Frozen's tunnel host rule).
func managedHostname(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if !managedLabelRE.MatchString(label) {
			return false
		}
	}
	return true
}

// storeOperators parses CARLOS_STORE_OPERATORS (comma-separated addresses) —
// who may drive the GRANT door for an app's store, and only that one door;
// rotate is the member's own verb and destroy is the account owner's browser
// ceremony. Read REGARDLESS of the backend, and deliberately so: the list is
// an authority statement about people, it costs nothing to hold, and an
// operator who sets it before wiring the backend should not have to remember
// to come back for it.
//
// Unset is fail-closed rather than fail-open — no operators means no grants —
// which is the right direction for a list whose whole purpose is to gate
// spending money in the deployment's own cloud account.
func storeOperators() []string {
	var out []string
	for _, a := range strings.Split(os.Getenv("CARLOS_STORE_OPERATORS"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// relayRegions parses CARLOS_RELAY_REGIONS (comma-separated AWS region
// names, e.g. "eu-west-1,us-east-1") — the regions this deployment runs a
// STUN/TURN relay in, IN THE ORDER an enabled app's CARLOS_RELAY lists them.
// The order is the operator's, verbatim: it is the order every browser tries
// the relays in, so sorting it here would quietly re-home calls.
//
// Unset is the ordinary shape and means this deployment has no relay: the
// enable door refuses with a sentence naming this variable, and no relay
// background loop starts at all. Nothing here is fatal — an unknown region
// name costs an app a relay it cannot reach, not an estate somewhere the
// operator did not choose, which is the line storeBackend's fatals draw.
func relayRegions() []string {
	var out []string
	for _, r := range strings.Split(os.Getenv("CARLOS_RELAY_REGIONS"), ",") {
		if r = strings.ToLower(strings.TrimSpace(r)); r != "" {
			out = append(out, r)
		}
	}
	return out
}

// relayOperators parses CARLOS_RELAY_OPERATORS (comma-separated addresses) —
// who may run the relay's rotate verb, the one that moves a region's issuer
// pointer to a newly staged master and re-issues every enabled app's key.
//
// Same shape and same direction as storeOperators and mailOperators: unset is
// fail-closed. The authority here is over the DEPLOYMENT's relay key
// material, not over any one tenant's app, which is why it is its own list
// rather than account ownership.
func relayOperators() []string {
	var out []string
	for _, a := range strings.Split(os.Getenv("CARLOS_RELAY_OPERATORS"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// systemOperators parses CARLOS_SYSTEM_OPERATORS (comma-separated addresses):
// who may run `carlos system status`, `update` from the signed release feed
// and `rollback` without owning the ops account (discussion #176).
//
// The same shape as relayOperators, and unset is the same direction: the
// doors stay the owners' alone, exactly as before the list existed. Its own
// list rather than CARLOS_STORE_OPERATORS, because that one reads tenant bytes
// through store grants and scanning and rolling releases should not.
func systemOperators() []string {
	var out []string
	for _, a := range strings.Split(os.Getenv("CARLOS_SYSTEM_OPERATORS"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// sidecarAccounts parses CARLOS_SIDECAR_ACCOUNTS (comma-separated account
// sqids): the accounts that may still enable and create native sidecars
// while every other account is paused (internal/console/sidecarsgate.go,
// discussion #370). Each entry is trimmed and lower-cased, and must be a
// sqid (domains.ValidSqid), never an account name: "ops" is not one, and a
// name that matched nothing would pause the very account it meant to keep.
// An invalid entry is an error for serve to stop on.
//
// Unset or the empty string is nil, and nil is no gate: every account may
// enable and create sidecars, exactly as before the list existed. This is
// the opposite direction to the operator lists above on purpose, so a
// deployment that never sets it is unaffected. Any other value that names
// no sqid at all ("," or " , ") is an error too: it reads as a list, and
// parsing it to nil would quietly turn the gate off.
func sidecarAccounts(getenv func(string) string) ([]string, error) {
	raw := getenv("CARLOS_SIDECAR_ACCOUNTS")
	if raw == "" {
		return nil, nil
	}
	var out []string
	for _, a := range strings.Split(raw, ",") {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == "" {
			continue
		}
		if !domains.ValidSqid(a) {
			return nil, fmt.Errorf("CARLOS_SIDECAR_ACCOUNTS: %q is not an account sqid (the account's id, e.g. bab, never its name)", a)
		}
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("CARLOS_SIDECAR_ACCOUNTS: %q names no account sqid; unset it for no gate, or list at least one sqid", raw)
	}
	return out, nil
}

// haPoolAccounts parses CONSOLE_HA_POOL_ACCOUNTS (comma-separated account
// sqids): the accounts that may create a record in a restricted pool, a
// pool named in any region's ha_pools (internal/console/hapool.go). Each
// entry is trimmed and lower-cased and must be a sqid (domains.ValidSqid),
// exactly as sidecarAccounts; an invalid entry is an error for serve to
// stop on.
//
// Unset or the empty string is nil, and nil is NOBODY: no account may use a
// restricted pool. That is the opposite of sidecarAccounts on purpose, so a
// deployment that never sets it never hands an HA pool to anyone. Any other
// value that names no sqid at all ("," or " , ") is an error too: it reads
// as a list someone meant to fill in.
func haPoolAccounts(getenv func(string) string) ([]string, error) {
	raw := getenv("CONSOLE_HA_POOL_ACCOUNTS")
	if raw == "" {
		return nil, nil
	}
	var out []string
	for _, a := range strings.Split(raw, ",") {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == "" {
			continue
		}
		if !domains.ValidSqid(a) {
			return nil, fmt.Errorf("CONSOLE_HA_POOL_ACCOUNTS: %q is not an account sqid (the account's id, e.g. bab, never its name)", a)
		}
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("CONSOLE_HA_POOL_ACCOUNTS: %q names no account sqid; unset it for nobody, or list at least one sqid", raw)
	}
	return out, nil
}

// platformDomain reads CARLOS_PLATFORM_DOMAIN — the domain the relay's own
// hostnames hang off (relay.<region>.<domain>), which an enabled app is
// handed as its ICE server URLs.
//
// Its own variable rather than PLATFORM_APPS_DOMAIN, for the caution
// DelegationZone and mailDeployment both already state (#167's blind spot):
// the apps domain is the edge's routing zone, and a deployment may perfectly
// well serve apps under one name and run its relay under another. Unset is
// legal and falls back to the apps domain with a leading "apps." label
// stripped (console.Server.relayDomain) — the one relationship between the
// two this console can derive without guessing.
//
// Shape-checked at boot, like appsDomain and for the same reason: the value
// rides verbatim into every enabled app's config, where a typo would be a
// STUN URL that resolves to nothing and a call that silently never connects.
func platformDomain() string {
	d := strings.ToLower(strings.TrimSpace(os.Getenv("CARLOS_PLATFORM_DOMAIN")))
	if d == "" {
		return ""
	}
	if !provision.ValidHostShape(d) {
		log.Fatalf("console: CARLOS_PLATFORM_DOMAIN %q is not a valid domain (dot-joined DNS labels, no wildcard, no leading dot)", d)
	}
	return d
}

// mailOperators parses CARLOS_MAIL_OPERATORS (comma-separated addresses) —
// who may drive the email pause/cap door (apimail.go's handleAPIEmailPause
// and mailOperator's own doc comment explain why this is a SEPARATE list
// from the fleet-operator bit console grant -operator sets, not a
// replacement for it: pausing a tenant's shared sending reputation is a
// narrower authority than "can see the fleet bill," and a deployment may
// want to grant the two to different people).
//
// Same shape as storeOperators, for the same reason: unset is fail-closed,
// not fail-open — no addresses means NO fleet operator may drive this
// door, not "any fleet operator may." That is the right direction for a
// list whose purpose is a per-tenant abuse brake, not merely a spending
// gate.
func mailOperators() []string {
	var out []string
	for _, a := range strings.Split(os.Getenv("CARLOS_MAIL_OPERATORS"), ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// mailDeployment builds the tenant-email half of the console's config from
// CARLOS_MAIL_* (tenant-email spec §7, §9): the region and platform suffix
// every mail walk needs, plus the optional DMARC aggregate-report address
// and SNS topic ARN that feed the bounce/complaint counts mailcounts.go
// enforces caps against.
//
// DELIBERATELY INDEPENDENT OF PLATFORM_APPS_DOMAIN, the same caution
// DelegationZone's own comment above already applies to a different zone
// (#167's blind spot): PLATFORM_APPS_DOMAIN is the edge's routing zone,
// and conflating it with the zone SES sending identities are verified
// under would repeat the exact class of bug #167 already cost this
// codebase once, just for a new pair of variables.
//
// NOTHING HERE IS FATAL, unlike storeBackend's coordinates (the user
// boundary, CARLOS_MAIL_USER_BOUNDARY, is read and checked separately by
// mailUserBoundary, and that one is fatal), and — unlike
// the reasoning that used to sit in this comment — that stays true even
// now that mailBackends actually constructs a Provisioner and DNS writer
// from Region and PlatformSuffix. A store deployment booted with the wrong
// region stamps that region into bucket names and IAM policies it then
// actually creates — a real, misplaced estate the operator is stuck with.
// A blank or wrong mail Region/PlatformSuffix cannot do that: blank simply
// leaves mailBackends' constructors uncalled (MailProvisioner/DNSWriter
// stay nil, mailProvisionerGate's 404 covers the rest, same as a
// deployment with no mail estate at all), and a WRONG-but-set region fails
// the SES/STS call inside NewAWSProvisioner instead of silently creating
// anything — mailBackends logs that failure and leaves the field nil
// rather than crashing console boot (unlike storeBackend's
// log.Fatal — see mailBackends' own doc comment for why mail chose the
// other direction). Garbage still costs an operator a debugging session,
// just never an AWS estate in the wrong place, which is the asymmetry that
// keeps these fields non-fatal where storeBackend's are not.
func mailDeployment() mail.Deployment {
	return mail.Deployment{
		Region:         strings.TrimSpace(os.Getenv("CARLOS_MAIL_REGION")),
		PlatformSuffix: strings.ToLower(strings.TrimSpace(os.Getenv("CARLOS_MAIL_PLATFORM_SUFFIX"))),
		DMARCRua:       strings.TrimSpace(os.Getenv("CARLOS_MAIL_DMARC_RUA")),
		SNSTopicARN:    strings.TrimSpace(os.Getenv("CARLOS_MAIL_SNS_TOPIC_ARN")),
		// The proof-of-control lookup for a domain whose SES identity this
		// account did not create (#216). Read-only DNS, no AWS.
		Resolver: net.DefaultResolver,
	}
}

// mailUserBoundary checks CARLOS_MAIL_USER_BOUNDARY (raw) against the mail
// region and returns it trimmed. It is the one mail setting that IS fatal,
// for storeBackend's CARLOS_STORE_USER_BOUNDARY reason: the mail provisioner
// calls CreateUser and PutUserPolicy, and a role holding those without a
// boundary can make a user wider than itself, which turns the console's
// credentials into a route to the whole AWS account. Without a region there
// is no provisioner, so the boundary is not needed and not checked.
func mailUserBoundary(region, raw string) (string, error) {
	if region == "" {
		return "", nil
	}
	boundary := strings.TrimSpace(raw)
	if boundary == "" {
		return "", errors.New("console: CARLOS_MAIL_REGION is set, so also set CARLOS_MAIL_USER_BOUNDARY (the ARN of the permissions-boundary policy that email sending users are created under; leave CARLOS_MAIL_REGION unset for a console with no tenant email)")
	}
	if err := mail.CheckUserBoundary(boundary); err != nil {
		return "", fmt.Errorf("console: CARLOS_MAIL_USER_BOUNDARY: %w", err)
	}
	return boundary, nil
}

// mailBackends constructs the tenant-email Provisioner and DNS Writer from
// dep's coordinates — the wiring storeBackend has had since issue #55, now
// extended to mail (task 17, "the last code step before the feature can be
// exercised against real AWS"). newProvisioner and newWriter are seams for
// tests: production always passes mail.NewAWSProvisioner and
// dnsrec.NewRoute53Writer, a test passes a fake that never touches the
// network.
//
// Each half switches on ITS OWN coordinate, independently:
//
//   - dep.Region == "" means no SES estate this deployment owns — leave
//     MailProvisioner nil, call newProvisioner not at all. Every email door
//     keeps 404ing via mailProvisionerGate, exactly as before this function
//     existed.
//   - dep.PlatformSuffix == "" means no zone CARLOS owns to publish into —
//     leave DNSWriter nil, call newWriter not at all. Platform domains then
//     emit records for the member to publish themselves instead of CARLOS
//     publishing them, which is a supported shape
//     (mailDeploymentFor's doc comment in internal/console/apimail.go), not
//     a degraded one — so a deployment can have a Provisioner and no
//     Writer on purpose.
//
// A CONSTRUCTION FAILURE IS NOT FATAL, unlike storeBackend's log.Fatal on
// the same kind of error. Both constructors do network I/O (SES/STS,
// Route53) and can fail for reasons that have nothing to do with whether
// the console itself is healthy: no AWS credentials on this box, a bad
// region, an AWS outage. storeBackend's coordinates get baked into bucket
// names and IAM policies the moment they are used, so a console that boots
// with the wrong ones would go on to create a real, misplaced estate —
// log.Fatal there stops that before it happens. Mail has no equivalent: a
// failed construction here simply means email stays unavailable, which
// mailProvisionerGate already reports as a clean 404 to every caller. A
// console that refuses to start at all because SES was briefly
// unreachable would take down every OTHER door — apps, domains, routes,
// billing — over one feature's dependency, which is a far worse outage
// than email alone being down. So: log loudly, naming what failed and the
// consequence, leave the field nil, and keep booting.
func mailBackends(
	dep mail.Deployment,
	newProvisioner func(context.Context, string) (mail.Provisioner, error),
	newWriter func(context.Context) (dnsrec.Writer, error),
) (mail.Provisioner, dnsrec.Writer) {
	var provisioner mail.Provisioner
	if dep.Region != "" {
		p, err := newProvisioner(context.Background(), dep.Region)
		if err != nil {
			log.Printf("console: email doors will refuse — SES provisioner unavailable (region %s): %v", dep.Region, err)
		} else {
			provisioner = p
		}
	}
	var writer dnsrec.Writer
	if dep.PlatformSuffix != "" {
		w, err := newWriter(context.Background())
		if err != nil {
			log.Printf("console: platform email domains will emit records for the member instead of CARLOS publishing them — Route53 DNS writer unavailable: %v", err)
		} else {
			writer = w
		}
	}
	return provisioner, writer
}

// consoleMailer builds the console's own email sender, the invite fallback
// when Keymail cannot deliver (internal/console/consolemail.go). From is
// CARLOS_CONSOLE_MAIL_FROM, else noreply on the ops account's platform name.
// Like mailBackends, nothing here is fatal: no From, no provisioner or no
// SES client leaves invites on Keymail and the hand-off link.
func consoleMailer(dep mail.Deployment, releases release.Store, p mail.Provisioner, w dnsrec.Writer,
	newSES func(context.Context, string) (mail.EmailSender, error), hostClaim bool) (console.ConsoleMailer, func(context.Context)) {
	if hostClaim {
		log.Print("console: no console email while CARLOS_HOST_CLAIM is on (the console mailer does not go through the claim mail gate yet; #250); invites go by Keymail or by hand")
		return nil, func(context.Context) {}
	}
	from := console.ConsoleMailFrom(os.Getenv("CARLOS_CONSOLE_MAIL_FROM"), dep.PlatformSuffix)
	if from == "" || p == nil {
		log.Printf("console: no console email (set CARLOS_CONSOLE_MAIL_FROM or CARLOS_MAIL_PLATFORM_SUFFIX, and CARLOS_MAIL_REGION); invites go by Keymail or by hand")
		return nil, func(context.Context) {}
	}
	ses, err := newSES(context.Background(), dep.Region)
	if err != nil {
		log.Printf("console: no console email, SES client unavailable: %v", err)
		return nil, func(context.Context) {}
	}
	return console.NewConsoleMailer(from, releases, p, w, dep, ses)
}

// edgeIPs parses PLATFORM_EDGE_IPS (comma-separated) — the SAME variable the
// agent's domains reconcile loop reads, so the console's point-your-DNS-here
// guidance and the agent's DNS health checks can never name different
// addresses. Unset is legal: guidance falls back to naming "this
// deployment's edge IP" in prose.
func edgeIPs() []string {
	var out []string
	for _, ip := range strings.Split(os.Getenv("PLATFORM_EDGE_IPS"), ",") {
		if ip = strings.TrimSpace(ip); ip != "" {
			out = append(out, ip)
		}
	}
	return out
}

// redirectHosts parses CONSOLE_REDIRECT_HOSTS (comma-separated) — retired
// hostnames this console answers with a permanent redirect to CONSOLE_ORIGIN
// (server.go's ServeHTTP), rather than serving the app in place. Opt-in per
// host on purpose: a host that must keep serving the API — CLI bearer
// tokens are host-agnostic, and a POST redirected through an unexpected hop
// is how clients break — is simply left off this list, unlike EdgeIPs above
// there's no single deployment-wide default to fall back to.
func redirectHosts() []string {
	var out []string
	for _, h := range strings.Split(os.Getenv("CONSOLE_REDIRECT_HOSTS"), ",") {
		if h = strings.TrimSpace(h); h != "" {
			out = append(out, h)
		}
	}
	return out
}

// retiredSecretsEnvelopeV2 notes a CONSOLE_SECRETS_ENVELOPE_V2 left in the
// environment. It used to choose whether secrets were sealed bound to their
// account and app (v2) or not (v1), off by default. Every seal is v2 now
// (hunt H3-M3: a v1 envelope opens in any tenant's config), so the setting
// does nothing, whatever its value, and a leftover one does not stop the
// boot.
func retiredSecretsEnvelopeV2() {
	if strings.TrimSpace(os.Getenv("CONSOLE_SECRETS_ENVELOPE_V2")) != "" {
		log.Printf("console: CONSOLE_SECRETS_ENVELOPE_V2 is no longer read: every secret is sealed to its own account and app")
	}
}

// dbForward parses CARLOS_DB_FORWARD: "1" turns on forwarding a carlos db
// read to the region that holds the data (db region forward spec §11.1).
// Unset, every db door answer is byte-identical to main. Anything else stops
// the boot, as for the other switches.
func dbForward() bool {
	switch v := strings.TrimSpace(os.Getenv("CARLOS_DB_FORWARD")); v {
	case "":
		return false
	case "1":
		return true
	default:
		log.Fatalf("console: CARLOS_DB_FORWARD %q is not 1 (or unset)", v)
		return false
	}
}

// reservePlatformDomains parses CONSOLE_RESERVE_PLATFORM_DOMAINS, the opt-in
// for a deployment that hosts apps for other people (the flagship, carloku).
// When it is set, `carlos domains attach` also refuses everything under
// PLATFORM_APPS_DOMAIN and under the console's own hostnames
// (console.Config.ReservePlatformDomains). Unset means false. A value that
// strconv.ParseBool cannot read stops the boot. A typo in a security setting
// must not run the console as if the setting were off.
func reservePlatformDomains() bool {
	v := strings.TrimSpace(os.Getenv("CONSOLE_RESERVE_PLATFORM_DOMAINS"))
	if v == "" {
		return false
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		log.Fatalf("console: CONSOLE_RESERVE_PLATFORM_DOMAINS %q is not a boolean (use true or false)", v)
	}
	return b
}

// domainProof parses CONSOLE_DOMAIN_PROOF, the opt-in for proof of control
// on custom hostnames (#215, console.Config.DomainProof). Unset means false;
// a value strconv.ParseBool cannot read stops the boot, for the reason
// reservePlatformDomains gives.
func domainProof() bool {
	v := strings.TrimSpace(os.Getenv("CONSOLE_DOMAIN_PROOF"))
	if v == "" {
		return false
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		log.Fatalf("console: CONSOLE_DOMAIN_PROOF %q is not a boolean (use true or false)", v)
	}
	return b
}

// signupsClosed parses CONSOLE_SIGNUPS, who can open an account
// (console.Config.SignupsClosed). Unset means open. Any other word stops the
// boot: a typo must not leave a console open that its operator meant to close.
func signupsClosed() bool {
	closed, err := parseSignups(os.Getenv("CONSOLE_SIGNUPS"))
	if err != nil {
		log.Fatalf("console: %v", err)
	}
	return closed
}

func parseSignups(v string) (closed bool, err error) {
	switch strings.TrimSpace(v) {
	case "", "open":
		return false, nil
	case "closed":
		return true, nil
	}
	return false, fmt.Errorf("CONSOLE_SIGNUPS is %q (use open or closed)", v)
}

// moderatorPolicy reads CONSOLE_MODERATOR_POLICY. A setting that can't be
// read stops moderator credentials from acting, never the console, and the
// log line does not repeat it: it is private.
func moderatorPolicy() *console.ModeratorPolicy {
	p, err := console.ParseModeratorPolicy(os.Getenv("CONSOLE_MODERATOR_POLICY"))
	if err != nil {
		log.Printf("console: CONSOLE_MODERATOR_POLICY: %v; moderator credentials can't act until it is fixed", err)
	}
	return p
}

// denyDomains parses CONSOLE_DENY_DOMAINS (comma-separated) — hostnames, and
// everything under them, that `carlos domains attach` refuses (issue #151).
// This is the operator's list of names the console cannot derive on its own:
// retired console origins, any other platform-managed domain. A platform
// operator may still attach one of these to an app with --platform (#209).
// The door itself adds the console's own hostnames, the tunnel host
// (tunnelHost) and, with CONSOLE_RESERVE_PLATFORM_DOMAINS,
// PLATFORM_APPS_DOMAIN (reservedDomains, internal/console/apidomains.go). An
// unset variable is therefore a legal deployment. Blank entries are dropped:
// an empty string in the list would be a deny entry no hostname could avoid
// matching.
func denyDomains() []string {
	var out []string
	for _, d := range strings.Split(os.Getenv("CONSOLE_DENY_DOMAINS"), ",") {
		if d = strings.ToLower(strings.TrimSpace(d)); d != "" {
			out = append(out, d)
		}
	}
	return out
}

// tunnelHost is the fleet hub's reserved hostname (CARLOS_TUNNEL_HOST — the
// edge's variable, but host.env is one file per box). The edge Allows it and
// no registry route names it, so no derived deny entry covers it; a tenant
// must not attach it. #151 made it the operator's job to list. Passing it
// to the console here makes the MUST hold without anyone remembering, and
// passing it apart from CONSOLE_DENY_DOMAINS keeps it out of reach of the
// operator's own --platform door (#209). Env is read at this layer only, as
// every other console setting is.
func tunnelHost() string { return tunnelHostFrom(os.Getenv) }

// tunnelHostFrom is CARLOS_TUNNEL_HOST as the console uses it: trimmed,
// lower-cased, one trailing dot removed.
func tunnelHostFrom(getenv func(string) string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(getenv("CARLOS_TUNNEL_HOST"))), ".")
}

// storeScannerFor builds the object-storage virus-scanning engine from the
// environment, or returns nil — which is the ordinary shape. Scanning is
// opt-in and off by default: a deployment that sets nothing gets a nil
// Scanner, no pass goroutine, and doors that refuse.
//
// CARLOS_CLAMD_ADDR      host:port, or a path when it begins "/"
// CARLOS_CLAMD_SOCKET    accepted alias for the same thing
// CARLOS_STORE_SCANNER   deprecated: "clamav" still wires the default socket
// CARLOS_CLAMD_MAX_BYTES default 25 MB — mirror clamd's own StreamMaxLength
//
// WIRING ONLY. Whether scanning is ON lives in system/antivirus.json, so an
// operator turns it on with `carlos system antivirus enable` rather than by
// editing a unit file and restarting the control plane.
func storeScannerFor(d objstore.Deployment) (objstore.Scanner, bool) {
	addr, seed, err := scannerWiring(os.Getenv)
	if err != nil {
		log.Fatalf("console: %v", err)
	}
	if addr == "" {
		return nil, false
	}
	// LOUDLY, on every boot, as the migration says. The variable still works,
	// which is exactly why it needs saying: a deployment can sit on it
	// indefinitely and nobody would learn that the seed only fires while it is
	// set, or that the switch is now a command rather than an edit to a unit
	// file. One line an operator greps for beats a release note nobody reads.
	if seed {
		log.Printf("console: CARLOS_STORE_SCANNER is DEPRECATED and is being read as the clamd address (%s). "+
			"Set CARLOS_CLAMD_ADDR instead, and use `carlos system antivirus enable|disable` for the switch — "+
			"the first tick seeds system/antivirus.json from this variable, and only while it is still set.", addr)
	}
	// A scanner with no store to scan is a misconfiguration, and one loud
	// failure at boot beats a pass that silently finds nothing forever.
	if d.Backend == "" {
		log.Fatal("console: a clamd address is configured but CARLOS_STORE_BACKEND is not — there are no object stores on this deployment to scan")
	}
	maxBytes := envBytes("CARLOS_CLAMD_MAX_BYTES", 25<<20)

	// THE TAG KEY IS NOT OPTIONAL, and a missing one is fatal here rather than
	// a scanner that runs without it.
	//
	// A verdict is only worth anything because it carries a signature this
	// deployment issued: on several S3 implementations an app can write the
	// carlos-scan tag on its own object whatever the IAM policy says (a
	// browser-direct POST-policy upload does it on MinIO), so authenticity is
	// the property and not write-permission. A scanner with no key would write
	// verdicts nothing can verify and read every forgery as genuine — strictly
	// worse than no scanner at all, because it would report them as clean.
	//
	// Fatal, and at boot: an operator who has wired clamd and not the key gets
	// one line naming the variable, before any tenant byte is read.
	signer, err := objstore.NewTagSigner(
		os.Getenv("CARLOS_SCAN_TAG_KEY"),
		os.Getenv("CARLOS_SCAN_TAG_KEY_PREVIOUS"),
	)
	if err != nil {
		log.Fatalf("console: a clamd address is configured but the scan tag key is not usable: %v — "+
			"generate one (32 random bytes is plenty), put it in the deployment's secret store as "+
			"CARLOS_SCAN_TAG_KEY, and keep it: every stored verdict is signed with it", err)
	}

	sc, err := objstore.NewClamAVScanner(context.Background(), d.Region, d.Endpoint, addr, maxBytes, signer)
	if err != nil {
		log.Fatal(err)
	}
	return sc, seed
}

// scannerWiring resolves the clamd address from the environment, and reports
// whether the deprecated variable was the thing that supplied it.
//
// Pure, and takes its own getenv, so the refusals are testable — a fatal path
// nobody can exercise is a fatal path nobody has checked.
//
// The deprecated variable REMAINS A WIRING SOURCE, retaining today's socket
// default. Without that, a deployment that set only CARLOS_STORE_SCANNER=clamav
// would get no address, no Scanner, no pass goroutine, and scanning would stop
// silently on upgrade — the exact failure this file already refuses to permit
// elsewhere. The second return is what lets the first pass tick seed
// system/antivirus.json and carry the operator's existing intent forward.
func scannerWiring(getenv func(string) string) (addr string, fromDeprecated bool, err error) {
	trimmed := func(k string) string { return strings.TrimSpace(getenv(k)) }

	explicit, socket := trimmed("CARLOS_CLAMD_ADDR"), trimmed("CARLOS_CLAMD_SOCKET")
	if explicit != "" && socket != "" && explicit != socket {
		return "", false, fmt.Errorf("CARLOS_CLAMD_ADDR (%s) and CARLOS_CLAMD_SOCKET (%s) disagree — set one", explicit, socket)
	}
	if explicit == "" {
		explicit = socket
	}

	switch engine := trimmed("CARLOS_STORE_SCANNER"); engine {
	case "":
		return explicit, false, nil
	case "clamav":
		// GuardDuty is deliberately not wired in this build: its
		// 25-protected-buckets-per-account-per-Region quota is not adjustable,
		// so it cannot be the primary engine for a platform whose unit of
		// tenancy is a bucket.
		if explicit == "" {
			explicit = "/run/clamav/clamd.ctl"
		}
		return explicit, true, nil
	default:
		return "", false, fmt.Errorf("CARLOS_STORE_SCANNER %q is not an engine this build knows — it is deprecated in favour of CARLOS_CLAMD_ADDR, and the only value it ever accepted is \"clamav\"", engine)
	}
}

// envDuration reads a Go duration ("90s", "12h"). A value that does not parse
// is fatal rather than silently defaulted: a deployment that meant to scan
// hourly and typed it wrong should be told, not quietly given 24h.
func envDuration(k string, def time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(k))
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		log.Fatalf("console: %s %q is not a duration (e.g. 90s, 30m, 24h): %v", k, v, err)
	}
	if d <= 0 {
		log.Fatalf("console: %s %q must be positive", k, v)
	}
	return d
}

// envCount reads a positive count. Zero from an UNSET variable means "the
// console's own default" (the caller supplies def = 0 and the server side
// substitutes); an explicitly set zero or negative is fatal, because a
// deployment that meant to cap something and typed it wrong should be told
// rather than quietly given the default it was trying to change.
func envCount(k string, def int) int {
	v := strings.TrimSpace(os.Getenv(k))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		log.Fatalf("console: %s %q must be a positive whole number", k, v)
	}
	return n
}

// envBytes reads a plain byte count. Same fatal-on-garbage posture.
func envBytes(k string, def int64) int64 {
	v := strings.TrimSpace(os.Getenv(k))
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		log.Fatalf("console: %s %q must be a positive number of bytes", k, v)
	}
	return n
}

// appRegionsSwitch reads CONSOLE_APP_REGIONS: exactly "on" (any case,
// trimmed) turns app regions on.
func appRegionsSwitch(v string) bool { return strings.EqualFold(strings.TrimSpace(v), "on") }

// haRegionsList reads CONSOLE_HA_REGIONS: comma-separated region codes, the
// regions whose new hosts are born HA (region HA P1a). Blanks are dropped;
// unset is none.
func haRegionsList(v string) []string {
	var out []string
	for _, r := range strings.Split(v, ",") {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, r)
		}
	}
	return out
}

// openGeoIP opens the optional CONSOLE_GEOIP_DB. Unset, unopenable or not
// an mmdb means the IP step is off, logged once and never fatal. Returns an
// untyped nil on every failure, never a nil *geo.MMDB in the interface.
//
// The mapping sits behind a geo.Swappable so D1 can close it (geoip spec §0
// D1, §11.3, codex R10-1): a GeoLite2 override already past its 30 days is
// refused here, and one that expires while the console runs is closed by
// watchGeoIPExpiry, run as one of work's workers. The file is the
// operator's; the platform never deletes it, and the log says to replace it.
func openGeoIP(path string, work *workers) geo.Locator {
	sw := openGeoIPAt(path, time.Now())
	if sw == nil {
		return nil
	}
	work.Go("watchGeoIPExpiry", func(ctx context.Context) { watchGeoIPExpiry(ctx, sw, path, time.Minute, time.Now) })
	return sw
}

func openGeoIPAt(path string, now time.Time) *geo.Swappable {
	if path == "" {
		return nil
	}
	// Parsed first in the verifier child: a malformed file must not crash
	// the console (code review R9), only turn the IP step off.
	vctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	err := console.VerifyGeoIPFile(vctx, path)
	cancel()
	var m *geo.MMDB
	if err == nil {
		m, err = geo.OpenMMDBTrusted(path)
	}
	if err != nil {
		log.Printf("console: CONSOLE_GEOIP_DB %s is unusable, so the IP step of region guesses is off: %v", path, firstLineCapped(err))
		return nil
	}
	if geoipExpired(m.Source(), m.BuildEpoch(), now) {
		m.Close()
		log.Printf("console: CONSOLE_GEOIP_DB %s is a GeoLite2 database more than 30 days old; it was not opened. replace it with a current edition and destroy the old file", path)
		return nil
	}
	log.Printf("console: GeoIP database loaded from %s", path)
	sw := geo.NewSwappable()
	sw.Swap(m)
	return sw
}

// watchGeoIPExpiry closes the override once D1 says so. It returns when it
// has closed it (nothing left to watch).
func watchGeoIPExpiry(ctx context.Context, sw *geo.Swappable, path string, every time.Duration, now func() time.Time) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if geoIPExpiryTick(sw, path, now()) {
			return
		}
	}
}

// geoipExpired is D1's rule; a var so a test can apply it to the GeoIP2
// fixtures, which never expire.
var geoipExpired = geoip.Expired

// geoIPExpiryTick is one check; true once the reader has been closed.
func geoIPExpiryTick(sw *geo.Swappable, path string, now time.Time) bool {
	src, build, ok := sw.Loaded()
	if !ok {
		return true
	}
	if !geoipExpired(src, build, now) {
		return false
	}
	sw.Swap(nil)
	log.Printf("console: CONSOLE_GEOIP_DB %s expired (GeoLite2, 30 days after build) and was closed. replace it with a current edition, destroy the old file, and restart", path)
	return true
}

// maxLoggedErrBytes caps what firstLineCapped returns.
const maxLoggedErrBytes = 200

// firstLineCapped reduces an error to its first line, at most
// maxLoggedErrBytes bytes (never splitting a rune). OpenMMDB's error can
// carry multi-line decoded database contents, which the log must not.
func firstLineCapped(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > maxLoggedErrBytes {
		cut := maxLoggedErrBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return s
}

// demoClaimFooterEnv reads the two optional claim page footer settings next
// to the other CARLOS_DEMO_* variables. A value that fails the console's checks
// is dropped, so the page renders without that item.
func demoClaimFooterEnv(getenv func(string) string) (terms, abuse string) {
	terms = getenv("CARLOS_DEMO_TERMS_URL")
	if terms != "" && !console.ValidDemoTermsURL(terms) {
		terms = ""
	}
	abuse = getenv("CARLOS_DEMO_ABUSE_ADDRESS")
	if abuse != "" && !console.ValidDemoAbuseAddress(abuse) {
		abuse = ""
	}
	return terms, abuse
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// dbDoorWiring reads what the `carlos db` door needs (internal/console
// apidb.go; spec 2026-09-02 §6): the region data bucket triple, parsed by
// the activator's own ConfigFromEnv so the console reads exactly the
// prefixes the agent on this box writes, plus CARLOS_REGION, this box's
// placement, which an instance record's region must equal. An empty bucket
// leaves the door answering 503. A config the agent itself would refuse
// turns the door off rather than failing console boot: the console's job is
// not to police the agent's idle timer.
func dbDoorWiring() (bucket, region, prefix, placement string) {
	placement = strings.TrimSpace(os.Getenv("CARLOS_REGION"))
	cfg, err := activator.ConfigFromEnv()
	if err != nil {
		log.Printf("console: %v; the carlos db door is off", err)
		return "", "", "", placement
	}
	if cfg == nil {
		return "", "", "", placement
	}
	return cfg.Bucket, cfg.Region, cfg.Prefix, placement
}

// recordViewWalkTimeout bounds one backstop rebuild, so a stuck index poll
// or listing never holds the record view (and with it the sweeps' refresh)
// for good. It is the run sweep's pass budget, which has always held one
// full record walk.
const recordViewWalkTimeout = 5 * time.Minute

// armChangeIndex returns the console's record view over rel, and the one
// change watch it polls, when CARLOS_CHANGE_INDEX is exactly "read"
// (change-index design §7), or nil, nil. The watch is built once and shared:
// serve hands it to the relay reconcile (Server.SetChangeWatch) and the
// other gated readers, so they read the view's observation. A host-claim
// console stays disarmed: the run and seed sweeps, the view's only readers,
// are off there, so a view would only cost its backstop walks.
func armChangeIndex(getenv func(string) string, hostClaim bool, rel release.Store) (*provision.RecordView, *release.ChangeWatch) {
	if getenv("CARLOS_CHANGE_INDEX") != "read" {
		return nil, nil
	}
	if hostClaim {
		log.Printf("console: change index: CARLOS_CHANGE_INDEX=read is ignored on a host-claim console, whose sweeps are off")
		return nil, nil
	}
	w := release.NewChangeWatch(rel)
	v := provision.NewRecordView(rel, w)
	log.Printf("console: change index armed: the run and seed sweeps read the record view, the relay reconcile skips quiet ticks (backstop %s)", release.ChangeIndexBackstop)
	return v, w
}

// recordViewBackstopLoop is the view's backstop (design §4.4): Rebuild at
// start and every release.ChangeIndexBackstop, jittered by +-10%, each
// bounded by recordViewWalkTimeout. A failed rebuild leaves the view unable
// to vouch, so the sweeps walk the bucket until one succeeds.
func recordViewBackstopLoop(ctx context.Context, v *provision.RecordView, servers ...*console.Server) {
	for {
		rctx, cancel := context.WithTimeout(ctx, recordViewWalkTimeout)
		if v != nil {
			if err := v.Rebuild(rctx); err != nil {
				log.Printf("console: record view backstop: %v", err)
			}
		}
		for _, srv := range servers {
			if err := srv.ReconcileDemoJobs(rctx, false); err != nil {
				log.Printf("console: demo backstop: %v", err)
			}
			var watch *release.ChangeWatch
			if v != nil {
				watch = v.Watch()
			}
			if err := srv.ObserveDemoJobs(rctx, watch); err != nil {
				log.Printf("console: demo backstop changes: %v", err)
			}
		}
		cancel()
		b := release.ChangeIndexBackstop
		select {
		case <-ctx.Done():
			return
		case <-time.After(b - b/10 + rand.N(b/5)):
		}
	}
}

// applyMovesSwitch sets console.Config.MovesEnabled from the Phase 1 moves
// switch, moves.SwitchEnv. Off (the default) leaves the console answering
// exactly as main does today.
func applyMovesSwitch(cfg *console.Config, getenv func(string) string) {
	cfg.MovesEnabled = moves.Enabled(getenv)
}

// startPostClaimWork starts the workers that must follow ConfigureClaimRuntime
// (it swaps cfg.Releases, so these never race that swap): the fleet owner and
// app placement backfills, bounded, and then, with the instance usage switch
// on, the attribution start (instance usage design §4), checked now and every
// minute until usage/instances/@from.json is held. That one also reads
// the hostname history's held state, so the history's start-up check is
// started first (startHostsCheck).
func startPostClaimWork(work *workers, cfg console.Config, srv *console.Server) {
	startHostsCheck(work, srv)
	work.Go("fleetBackfills", func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		srv.RunFleetOwnerBackfill(ctx)
		srv.RunAppPlacementBackfill(ctx)
	})
	if cfg.InstanceUsage {
		work.Go("RunUsageFrom", srv.RunUsageFrom)
	}
}

// hostsCheckStartWait is the most a start holds the listener for the
// hostname history's check. The console answers nothing until it listens,
// so on a deployment whose check takes longer it is added to every
// restart's outage (the flagship's took 49 s on 2026-12-14, when this was
// 20 s: #1948). A check that finishes sooner, as a small deployment's
// usually does, has settled creates before the first request.
const hostsCheckStartWait = 2 * time.Second

// startHostsCheck reads the hostname history's mode and, when it is
// active, starts its start-up check (nearest-region never-reuse spec §3a,
// §4). It runs under the workers' context, so a stop cancels and joins it, and after ConfigureClaimRuntime, so the
// store it reads and writes is the final one (#1789). The start waits
// hostsCheckStartWait for the check's first attempt, not longer: an attempt
// still running goes on, and data-kind creates are refused until it passes.
func startHostsCheck(work *workers, srv *console.Server) {
	work.Spawn("hostsCheck", func(ctx context.Context) <-chan struct{} {
		start, cancel := context.WithTimeout(ctx, hostsCheckStartWait)
		defer cancel()
		return srv.StartHostsCheck(ctx, start)
	})
}

// applyInstanceUsageSwitch sets console.Config.InstanceUsage from
// CONSOLE_INSTANCE_USAGE (instance usage design §12): exactly "true" is on,
// anything else, unset included, is off.
func applyInstanceUsageSwitch(cfg *console.Config, getenv func(string) string) {
	cfg.InstanceUsage = getenv("CONSOLE_INSTANCE_USAGE") == "true"
}

// claimVersionedReader is a host-claim console's versioned reader over the
// data bucket and the deployment's control bucket; nil on any other
// console. The control bucket's region matches release.NewS3Store's
// AWS region/default-config resolution.
func claimVersionedReader(hostClaim bool, dbBucket, dbRegion string, getenv func(string) string) (lease.VersionedStore, error) {
	if !hostClaim {
		return nil, nil
	}
	buckets := map[string]string{}
	if dbBucket != "" {
		buckets[dbBucket] = dbRegion
	}
	if controlBucket := strings.TrimSpace(getenv("CARLOS_DEPLOYMENT_BUCKET")); controlBucket != "" {
		if _, known := buckets[controlBucket]; !known {
			buckets[controlBucket] = strings.TrimSpace(getenv("AWS_REGION"))
		}
	}
	return lease.NewVersionedS3(context.Background(), buckets)
}

// applyInferenceConfig reads the inference gateway's settings (plan 4,
// spec §5.2). CONSOLE_INFERENCE_URL must be an https origin, https://host
// with an optional :443, an empty or "/" path and no query, fragment or
// userinfo; it is stored with no trailing slash (preflight F17), since the
// console delivers it plus "/v1". CONSOLE_INFERENCE_BOX must be a box label
// authority.Sign accepts (preflight F6). Anything else is logged and left
// unset, so inference stays off rather than publishing what no gateway
// reads.
func applyInferenceConfig(cfg *console.Config, getenv func(string) string) {
	if v := getenv("CONSOLE_INFERENCE_URL"); v != "" {
		if origin, ok := inferenceOrigin(v); ok {
			cfg.InferenceURL = origin
		} else {
			log.Printf(console.InferenceBadURLLog, v)
		}
	}
	if v := getenv("CONSOLE_INFERENCE_BOX"); v != "" {
		if authority.ValidBoxLabel(v) {
			cfg.InferenceBox = v
		} else {
			log.Printf(console.InferenceBadBoxLog, v)
		}
	}
}

// inferenceOrigin is raw as "https://host[:443]", or false.
func inferenceOrigin(raw string) (string, bool) {
	if strings.ContainsAny(raw, "?# \t\n") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Hostname() == "" ||
		(u.Path != "" && u.Path != "/") || u.RawPath != "" {
		return "", false
	}
	if p := u.Port(); (p != "" && p != "443") || strings.HasSuffix(u.Host, ":") {
		return "", false
	}
	return "https://" + u.Host, true
}

// singleTenantEnv is the operator's one-customer declaration (rootfs apps
// spec §5.7). Every box reads the same variable from its host.env
// (internal/host singleTenant).
const singleTenantEnv = "CARLOS_DEPLOYMENT_SINGLE_TENANT"

// parseSingleTenant reads the setting exactly as the box does (Plan 4 D6):
// "1" is on, "" and "0" are off. There is no trimming. The box reads any
// other value, " 1 " included, as off, so the console refuses it rather
// than run with a reading some box disagrees with.
func parseSingleTenant(v string) (bool, error) {
	switch v {
	case "1":
		return true, nil
	case "", "0":
		return false, nil
	}
	return false, fmt.Errorf("console: %s %q: want 0 or 1", singleTenantEnv, v)
}

// applySingleTenant sets console.Config.DeploymentSingleTenant from
// singleTenantEnv. On an error the field is left as it was and serve()
// stops.
func applySingleTenant(cfg *console.Config, getenv func(string) string) error {
	on, err := parseSingleTenant(getenv(singleTenantEnv))
	if err != nil {
		return err
	}
	cfg.DeploymentSingleTenant = on
	return nil
}

// armMovesPaging arms alerting's sinks from CARLOS_ALERT_WEBHOOK and
// CARLOS_ALERT_SNS_TOPIC_ARN for claim recovery and its optional move pass.
// Claim loss pages run even when moves are disabled.
func armMovesPaging(ctx context.Context, cfg console.Config, getenv func(string) string) bool {
	if !cfg.HostClaim {
		return false
	}
	alerting.Arm(alerting.FromEnv(ctx, getenv, nil))
	return true
}

func hostClaimEnabled(getenv func(string) string) bool {
	return strings.TrimSpace(getenv("CARLOS_HOST_CLAIM")) != ""
}

// consoleBoxLabel is the label this box's agent publishes its heartbeat
// and alerts under (status.Label of /etc/machine-id, as internal/host does
// for a platform box): the console names it in the geoip feed's status so
// exactly one box, this one, alerts on feed failure.
func consoleBoxLabel() string {
	b, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		return ""
	}
	return status.Label(strings.TrimSpace(string(b)))
}

// consoleGeoReader is the console's one GeoIP reader. With CONSOLE_GEOIP_DB
// set it is that override (opened once, D1-checked, closed at expiry);
// otherwise it follows the generation this box's edge mirrors, under
// CARLOS_DATA_DIR (default /data) as carlos/geoip, once a minute. Either
// loop runs as one of work's workers.
func consoleGeoReader(override string, work *workers) *geo.Swappable {
	if override != "" {
		if loc, ok := openGeoIP(override, work).(*geo.Swappable); ok {
			return loc
		}
		return nil
	}
	sw := geo.NewSwappable()
	f := console.NewGeoipFollower(filepath.Join(envOr("CARLOS_DATA_DIR", "/data"), "carlos", "geoip"), sw)
	work.Go("geoipFollower", f.Run)
	return sw
}

// geoLocator is sw as a geo.Locator, or an untyped nil: a nil *Swappable in
// the interface would be non-nil to every `GeoIP != nil` check and panic on
// the first Locate.
func geoLocator(sw *geo.Swappable) geo.Locator {
	if sw == nil {
		return nil
	}
	return sw
}

func sweepLegacyMail(ctx context.Context, claims bool, rel release.Store, st *console.Store) {
	if claims {
		log.Printf("console: mail legacy sweep: %v", mail.ErrClaimMailPending)
		return
	}
	n, err := mail.SweepLegacyRecords(ctx, rel, true)
	if err != nil {
		log.Printf("console: mail legacy sweep: %v", err)
		return
	}
	log.Printf("console: mail legacy sweep -> %d email.json objects removed", n)
	if err := st.DropLegacyMailCounts(true); err != nil {
		log.Printf("console: mail legacy sweep: dropping mail_counts -> %v", err)
	}
}

// sweepMailBoundaries runs the mail provisioner's user boundary sweep once
// and logs what it did: each user it set the boundary on, each it could not,
// and a last line saying either that all N mail users are bounded or which
// are not. The last line is what an operator reads before requiring the
// boundary on iam:CreateUser and iam:PutUserPolicy.
//
// Under host claims it refuses before any backend call, exactly as
// sweepLegacyMail does: p here is the raw provisioner, and every IAM change
// to a sending user in claim mode has to go through the shared mail gate
// and the owning app's permit (internal/console/claim_backends.go), which
// a fleet-wide sweep has neither of.
func sweepMailBoundaries(ctx context.Context, claims bool, p mail.Provisioner, logf func(string, ...any)) {
	if claims {
		logf("console: mail boundary sweep: refused while CARLOS_HOST_CLAIM is on: %v", mail.ErrClaimMailPending)
		return
	}
	sw, ok := p.(mail.UserBoundarySweeper)
	if !ok {
		logf("console: mail boundary sweep: skipped, no mail provisioner with user boundaries (set CARLOS_MAIL_REGION and CARLOS_MAIL_USER_BOUNDARY)")
		return
	}
	res, err := sw.SweepUserBoundaries(ctx)
	for _, u := range res.Fixed {
		logf("console: mail boundary sweep: set the boundary on %s", u)
	}
	var failed []string
	for _, f := range res.Failed {
		failed = append(failed, f.User)
		logf("console: mail boundary sweep: %s NOT bounded: %v", f.User, f.Err)
	}
	if err != nil {
		logf("console: mail boundary sweep: stopped after %d mail users (%d fixed, %d failed), the rest were not checked: %v", res.Total, len(res.Fixed), len(res.Failed), err)
		return
	}
	if len(failed) > 0 {
		logf("console: mail boundary sweep: %d of %d mail users NOT bounded: %s", len(failed), res.Total, strings.Join(failed, ", "))
		return
	}
	logf("console: mail boundary sweep: all %d mail users bounded (%d already, %d fixed)", res.Total, res.Bounded, len(res.Fixed))
}

// policyLeaseFor is the app policy writer's leaser: the production one on a
// deployment with a bucket (CARLOS_DEPLOYMENT_BUCKET), nil on a
// CARLOS_DEPLOYMENT_DIR deployment, whose console is the sole writer.
func policyLeaseFor(getenv func(string) string) console.PolicyLeaser {
	if getenv("CARLOS_DEPLOYMENT_BUCKET") == "" {
		return nil
	}
	return console.ProductionPolicyLeaser
}

// regionHAEnabled is CARLOS_REGION_HA as strconv.ParseBool reads it: on
// for "1", "t", "true" in any case, off for "", "0", "false" and anything
// unparseable. The same rule as the box's (internal/host/boxrecord.go).
func regionHAEnabled(getenv func(string) string) bool {
	on, err := strconv.ParseBool(strings.TrimSpace(getenv("CARLOS_REGION_HA")))
	return err == nil && on
}

// planCatalog loads the plan catalog named by CARLOS_PLAN_CATALOG
// (plans-caps-packs spec §4.1). Unset means plans are off: nil, nil.
func planCatalog() (*plans.Catalog, error) {
	path := strings.TrimSpace(os.Getenv("CARLOS_PLAN_CATALOG"))
	if path == "" {
		return nil, nil
	}
	return plans.LoadCatalog(path)
}

// regionIngress validates the complete DNS list before NewServer or a listener.
func regionIngress(getenv func(string) string) ([]string, error) {
	return console.ParseRegionIngress(getenv("CONSOLE_REGION_INGRESS"))
}

// startHACapacity keeps observation independent of claim-worker activation.
func startHACapacity(ctx context.Context, srv *console.Server, cfg console.Config) <-chan struct{} {
	if len(cfg.HARegions) > 0 || strings.TrimSpace(os.Getenv("CARLOS_REGION_METRICS")) == "cloudwatch" {
		return srv.StartHACapacity(ctx)
	}
	done := make(chan struct{})
	close(done)
	return done
}

func buildHADataStores(ctx context.Context, cfg console.Config, rec *perf.Recorder, open func(context.Context, string, string) (*release.S3Store, error)) map[string]release.Store {
	regions, err := console.HADataStoreRegions(cfg)
	if err != nil {
		return nil
	}
	stores := make(map[string]release.Store)
	for code, coords := range regions {
		store, err := open(ctx, coords.Bucket, coords.Region)
		if err != nil {
			log.Printf("console: HA data store for %s: %v", code, err)
			continue
		}
		stores[code] = console.TimeS3Store(store, rec)
	}
	return stores
}
