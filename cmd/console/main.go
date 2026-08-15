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
// which case it must be "aws" and CARLOS_STORE_REGION and
// CARLOS_STORE_BUCKET_PREFIX are required (CARLOS_STORE_ENDPOINT is optional
// — set it for an S3-compatible backend). CARLOS_STORE_OPERATORS
// (comma-separated addresses) gates the GRANT door only — rotate is the
// member's own verb and destroy is the account owner's browser ceremony;
// it is read whether or not a backend is configured.
//
// grant/revoke/owners need only CONSOLE_DB.
package main

import (
	"context"
	"crypto/ed25519"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "serve":
		serve()
	case "grant", "revoke":
		verb := os.Args[1]
		fs := flag.NewFlagSet(verb, flag.ExitOnError)
		operator := fs.Bool("operator", false, "grant/revoke the fleet-operator role instead of an app")
		fs.Parse(os.Args[2:])
		args := fs.Args()
		st := openConsoleDB()
		var err error
		switch {
		case *operator:
			// Box-side only, exactly like an app grant: no app argument, and
			// it works whether or not the address has ever signed in.
			if len(args) != 1 {
				log.Fatalf("usage: console %s -operator <address>", verb)
			}
			err = st.SetOperator(args[0], verb == "grant")
		default:
			if len(args) != 2 {
				log.Fatalf("usage: console %s <address> <app>", verb)
			}
			if verb == "grant" {
				err = st.Grant(args[0], args[1])
			} else {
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
		"migrate-app -app <app> -to <sqid> [-from <sqid>]")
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

func serve() {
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
	st := openConsoleDB()
	storeProvisioner, storeDeployment := storeBackend()
	computeProvisioner, computeBucketPrefix := computeBackend()
	srv, err := console.NewServer(console.Config{
		Origin:           origin,
		Keymail:          envOr("CONSOLE_KEYMAIL", "https://keymail.dev"),
		Registry:         envOr("CARLOS_REGISTRY", "/data/registry.db"),
		Releases:         openStore(),
		ReleasePub:       pub,
		Key:              key,
		EdgeIPs:          edgeIPs(),
		SecretsPub:       secretsPub(),
		AppsDomain:       appsDomain(),
		RedirectHosts:    redirectHosts(),
		DenyDomains:      denyDomains(),
		StoreProvisioner: storeProvisioner,
		StoreDeployment:  storeDeployment,
		StoreOperators:   storeOperators(),
		// Managed private instances (Task 10): the compute provisioner, the
		// fleet-bucket prefix, and the per-account box quota default.
		Compute:             computeProvisioner,
		ComputeBucketPrefix: computeBucketPrefix,
		BoxQuotaDefault:     boxQuotaDefault(),
		// CARLOS_ACME_DELEGATION_ZONE — the same variable the edge reads
		// (internal/edge/wildcard.go's newWildcardFromEnv) for the same
		// delegated-ACME story; NewServer normalizes it (lowercase, trim).
		// Deliberately independent of PLATFORM_APPS_DOMAIN (#167's blind
		// spot), so it is read raw here rather than folded into appsDomain().
		DelegationZone: os.Getenv("CARLOS_ACME_DELEGATION_ZONE"),
	}, st)
	if err != nil {
		log.Fatal(err)
	}
	// The alert watcher polls alerts/boxes/*.json every minute and keymails
	// operators on each fire/clear (internal/console/alertwatch.go). Started
	// here rather than in NewServer so constructing a Server — which every
	// console test does — never starts a goroutine or sends mail.
	go srv.StartAlertWatcher(context.Background())
	// The economics pass writes the daily usage/census/storage/statement
	// objects and pulls the AWS bill (internal/console/economicspass.go).
	// Same placement rule as the alert watcher: started here, never in
	// NewServer, so constructing a Server stays goroutine-free.
	go srv.StartEconomicsPass(context.Background())
	addr := envOr("CONSOLE_ADDR", "127.0.0.1:8090")
	log.Printf("console: %s listening on %s", origin, addr)
	log.Fatal(http.ListenAndServe(addr, srv))
}

func openConsoleDB() *console.Store {
	st, err := console.Open(envOr("CONSOLE_DB", "/data/console/console.db"))
	if err != nil {
		log.Fatal(err)
	}
	return st
}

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
	return openStore()
}

// openStore mirrors the carlos CLI's ~10-line store-open helper (cli.go);
// duplicated here because cmd/console cannot import package main.
func openStore() release.Store {
	if b := os.Getenv("CARLOS_DEPLOYMENT_BUCKET"); b != "" {
		s, err := release.NewS3Store(context.Background(), b)
		if err != nil {
			log.Fatal(err)
		}
		return s
	}
	if d := os.Getenv("CARLOS_DEPLOYMENT_DIR"); d != "" {
		return release.NewDirStore(d)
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

// appsDomain reads PLATFORM_APPS_DOMAIN — the same variable the edge and
// the host agent read — for the CLI's member-facing `carlos instances
// enable` door, which pins manifests to <sqid>.<this domain>. Garbage is
// refused HERE, at boot, rather than stamped into a manifest every future
// instance host gets validated against (the secretsPub precedent): the
// suffix rides into bucket keys verbatim, so "*.oncarlos.com" copied off a
// DNS record would produce records the reconcile pass skips — and protects
// — forever. Unset is a legal deployment: the door answers 503 naming the
// store-mode operator act.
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
func storeBackend() (objstore.Provisioner, objstore.Deployment) {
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
	endpoint := strings.TrimSpace(os.Getenv("CARLOS_STORE_ENDPOINT"))
	p, err := objstore.NewAWSProvisioner(context.Background(), region, endpoint)
	if err != nil {
		log.Fatal(err)
	}
	return p, objstore.Deployment{Backend: backend, Region: region, Endpoint: endpoint, BucketPrefix: prefix}
}

// computeBackend builds the compute half of the console's config from
// CARLOS_COMPUTE_* (private-instances, Task 10): the Provisioner that launches
// and terminates managed boxes, plus the bucket-name prefix every fleet's data
// bucket carries. Unset CARLOS_COMPUTE_BACKEND is a legal deployment — box
// rental is simply unavailable and the doors refuse — exactly like an unset
// store backend.
//
// EVERY DEFECT IS FATAL HERE, at boot, for the same reason storeBackend's are:
// a typo'd backend that fell back to "unconfigured" would answer "this
// deployment cannot rent boxes" to an operator who configured one, and the
// bucket prefix is stamped into bucket names AND an IAM policy resource, so a
// console booted without a legal prefix would create an estate the record then
// points at wrongly.
func computeBackend() (compute.Provisioner, string) {
	backend := strings.TrimSpace(os.Getenv("CARLOS_COMPUTE_BACKEND"))
	if backend == "" {
		return nil, ""
	}
	if backend != "aws" {
		log.Fatalf("console: CARLOS_COMPUTE_BACKEND %q is not a backend this build knows — the only value is \"aws\" (leave it unset for a deployment that does not rent boxes)", backend)
	}
	prefix := strings.TrimSpace(os.Getenv("CARLOS_COMPUTE_BUCKET_PREFIX"))
	if prefix == "" {
		log.Fatal("console: CARLOS_COMPUTE_BACKEND is set — also set CARLOS_COMPUTE_BUCKET_PREFIX (fleet data buckets are <prefix>-<fleet>; e.g. carlos-fleet)")
	}
	// A fleet data bucket is "<prefix>-<fleet>"; the shortest legal fleet name
	// is one character, so the prefix must be able to begin an S3 bucket name
	// even then — the same tightest-case check storeBackend applies to its own
	// prefix.
	if !objstore.ValidBucketName(prefix + "-a") {
		log.Fatalf("console: CARLOS_COMPUTE_BUCKET_PREFIX %q cannot start an S3 bucket name — lowercase letters, digits, dots and hyphens only, starting alphanumeric (e.g. carlos-fleet)", prefix)
	}
	p, err := compute.NewAWS(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	return p, prefix
}

// boxQuotaDefault parses CARLOS_BOXES_QUOTA_DEFAULT — the fallback per-account
// managed-box quota. Unset (or 0) leaves the store's own small default (2). A
// non-numeric or negative value is fatal at boot rather than silently ignored:
// the number gates spending real money, so a typo must not quietly widen or
// disable it.
func boxQuotaDefault() int {
	v := strings.TrimSpace(os.Getenv("CARLOS_BOXES_QUOTA_DEFAULT"))
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		log.Fatalf("console: CARLOS_BOXES_QUOTA_DEFAULT %q must be a non-negative integer", v)
	}
	return n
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

// denyDomains parses CONSOLE_DENY_DOMAINS (comma-separated) — hostnames, and
// everything under them, that `carlos domains attach` refuses (issue #151).
// This is the operator's list of names the console cannot derive on its own:
// the edge's reserved tunnel hostname, retired console origins, any other
// platform-managed domain. The console's own origin host and
// PLATFORM_APPS_DOMAIN are added by the door itself (deniedDomains,
// internal/console/apidomains.go), so an unset variable is a legal — and
// still safe — deployment. Blank entries are dropped: an empty string in the
// list would be a deny entry no hostname could avoid matching.
func denyDomains() []string {
	var out []string
	for _, d := range strings.Split(os.Getenv("CONSOLE_DENY_DOMAINS"), ",") {
		if d = strings.ToLower(strings.TrimSpace(d)); d != "" {
			out = append(out, d)
		}
	}
	return out
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
