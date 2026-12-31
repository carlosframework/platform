// The `carlos accounts` verb: create and list accounts from the command line,
// for CLI-only deployments (the console does its own minting), and the
// operator's commands on them. An app doesn't move between accounts from here:
// `carlos accounts migrate` is off.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/identity"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const accountsUsage = `usage: carlos accounts <create|list|migrate|plan|find|platform|subdomain>

  create --name <name>            mint an account: the next free id, its
                                 frozen sqid, and the bucket manifest every
                                 box materializes identity from
         [--owner <address>]      who owns it. On a box or in CI — no browser,
                                 no login — this is the path: it needs no
                                 identity of its own and takes precedence
                                 over any logged-in one.
         [--console <url>]        which logged-in console to mint through
                                 (only needed with several)
  list                           your accounts. Signed-in (the usual case):
                                 name, sqid and your role, from the console.
                                 On a box with a registry: sqid, name and
                                 app count from the registry itself.
         [--console <url>]        list through a console even where a
                                 registry exists (or: which logged-in
                                 console, with several)
  migrate                        switched off
  plan --account <sqid>           show or change an account's plan (deployment operators)
       [--set <plan>]             put the account on this plan. needs --reason
       [--pack <name=quantity>]   add a pack. repeat it for more than one
       [--sponsored <file.json>]  limits for a sponsored account, used where
                                 they are more generous than the plan's
       [--reason <text>]          why the plan is changing
       [--no-notify]              ` + cliNoticeCopyFlag + `
       [--console <url>]          which logged-in console to use
  find <email>                    ` + cliFindCopyWhat + `
  platform --account <sqid>       ` + cliPlatformCopyUsage + `
         [--grant]                ` + cliPlatformCopyFlagGrant + `
         [--max-customers <n>]    ` + cliPlatformCopyFlagMaxCustomers + `
         [--plans <a,b>]          ` + cliPlatformCopyFlagPlans + `
         [--default-plan <plan>]  ` + cliPlatformCopyFlagDefaultPlan + `
         [--revoke]               ` + cliPlatformCopyFlagRevoke + `
         [--reason <text>]        ` + cliPlatformCopyFlagReason + `
         [--console <url>]        which logged-in console to use
  subdomain <set|remove|show|inventory>
                                 ` + cliSubdomainCopyShort + `

plan only works where the console has a plan catalog (CARLOS_PLAN_CATALOG).

create always names an owner, one way or the other: log this terminal in with
"carlos auth login" and you become the owner, or pass --owner. It refuses
rather than mint an account nobody can open in the console.
`

// accountsCommand is `carlos accounts`: its sub-verbs, and accountsUsage
// (stderr, exit 1) bare or for any other word. plan maps its own errors
// (runAccountsPlan). platform returns its errors, and OnError prints one
// as "accounts platform: <error>" (stderr, exit 1). The usage and the
// error end at the branch's one exit.
func accountsCommand() *clireg.Node {
	const cust, op = clireg.Customer, clireg.Operator
	exit := func() { os.Exit(1) }
	return &clireg.Node{
		Name:     "accounts",
		Audience: cust,
		Children: []*clireg.Node{
			rawErr("create", cust, runAccountsCreate),
			raw("list", cust, runAccountsList),
			raw("migrate", op, runAccountsMigrate),
			raw("plan", op, runAccountsPlan),
			rawErr("find", op, runAccountsFind),
			{Name: "platform", Audience: op, Run: clireg.RawArgsErr(runAccountsPlatform)},
			accountsSubdomainCommand(),
		},
		Fallback: func(args, consumed []string) {
			fmt.Fprint(os.Stderr, accountsUsage)
			exit()
		},
		OnError: func(path []string, err error) {
			log.Printf("%s: %v", strings.Join(path, " "), err)
			exit()
		},
	}
}

// msgMigrateOff is all `carlos accounts migrate` does now, whatever it is given.
// The name stays, so that somebody following an old page is told.
const msgMigrateOff = "accounts migrate is switched off. Nothing was changed. " +
	"If you still have files from before accounts existed, ask at https://amadan.net/carlos/platform." // copy: approved

func runAccountsMigrate([]string) { log.Fatal(msgMigrateOff) }

// runAccountsCreate returns the owner's validation error to the command
// boundary (accountsCommand's OnError prints it as "accounts create: <error>"
// and exits 1).
func runAccountsCreate(args []string) error {
	fs := flag.NewFlagSet("accounts create", flag.ExitOnError)
	regPath := fs.String("registry", defaultRegistry(), "registry database")
	name := fs.String("name", "", "account name (a-z, 0-9, hyphen; need not be unique)")
	owner := fs.String("owner", "", "keymail address that owns the account — the box-side/headless path, "+
		"and what to use when this terminal is not logged in")
	console := consoleOption(fs, "which logged-in console to create it through (only needed with several)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	*name = strings.TrimSpace(*name)
	if *name == "" {
		log.Fatal("usage: carlos accounts create --name <name> [--owner <address>]")
	}
	if !domains.ValidAccountName(*name) {
		log.Fatalf("accounts create: %q is not a usable account name — 1-63 characters of a-z, 0-9\n"+
			"and hyphen, no leading or trailing hyphen. The name appears in console URLs and\n"+
			"resolves --account.", *name)
	}

	// An ownerless account is the failure this whole path exists to prevent:
	// it materializes into the console with no members, which means nobody can
	// open it, invite anyone to it, or see the apps migrated into it. So there
	// are exactly two ways to name an owner and no way to skip it.
	//
	// --owner WINS over the logged-in identity, deliberately: it is the explicit
	// instruction, it is the documented headless path, and an operator creating
	// an account FOR somebody else must not have their own address quietly
	// substituted.
	if addr := strings.TrimSpace(*owner); addr != "" {
		return createAccountInBucket(*regPath, *name, addr)
	}
	cred, credErr := loggedInCredential(*console)
	if credErr != nil {
		log.Fatalf("accounts create: this account would have no owner, and an ownerless account is one\n"+
			"nobody can open in the console. Name one, either way:\n\n"+
			"  carlos auth login --console <url>     log this terminal in; you become the owner\n"+
			"  carlos accounts create --owner <address> --name %q\n"+
			"                                      name the owner outright — the box-side and\n"+
			"                                      headless path, no browser or login needed\n\n"+
			"(%v)", *name, credErr)
	}
	createAccountViaConsole(cred, *regPath, *name)
	return nil
}

// createAccountInBucket is the original path, plus an owner: mint the id with
// a create-only manifest write, then materialize the registry row.
//
// The bucket first, and not just for ordering: the manifest write IS the
// allocator. domains.MintAccount picks the next free integer and claims it
// with a create-only Put, so this CLI and a console minting at the same moment
// cannot land on the same id — and the registry, which only ever materializes
// what the bucket says, never has to assign anything. The owner rides along in
// that same manifest, which is how the console learns who to admit.
func createAccountInBucket(regPath, name, owner string) error {
	// Canonicalise before anything is written OR printed. MintAccount stores
	// the canonical form, so printing the raw input would tell the operator
	// their membership is "Paul@Keymail.dev" when the row — and the session
	// that must match it — is lowercase. That mismatch is exactly the
	// confusion the `console member` verb was fixed for. An owner that cannot
	// be canonical (non-ASCII, malformed) is refused here, before the mint,
	// never lower-cased into somebody else's identity (internal/identity).
	if strings.TrimSpace(owner) != "" {
		canonical, ok := identity.Canonical(owner)
		if !ok {
			return fmt.Errorf("%q is not a keymail address: expected <user>@<host> in plain ASCII, e.g. paul@keymail.dev", owner)
		}
		owner = canonical
	}
	store := openStore()
	id, sqid, err := domains.MintAccount(context.Background(), store, name, owner, time.Now())
	if err != nil {
		log.Fatalf("accounts create: %v", err)
	}
	r, err := registry.Open(regPath)
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close()
	if err := r.PutAccount(id, sqid, name); err != nil {
		log.Fatalf("accounts create: materialize: %v", err)
	}
	fmt.Printf("%s %q\n  id:    %d\n  sqid:  %s\n  owner: %s\n",
		colorFor(os.Stdout).ok("created account"), name, id, sqid, owner)
	mutedf(os.Stdout, "use it with: carlos ship --account %s --app <app> ...\n", sqid)
	fmt.Printf("%s becomes its owner in the console the next time the console materializes\n"+
		"accounts from the bucket (on start, or on any `console member` command).\n", owner)
	return nil
}

// createAccountViaConsole mints through the console this terminal is logged in
// to, which makes the logged-in human the owner in one step.
//
// Through the console rather than straight into the bucket because the console
// is the identity authority: it writes the manifest AND the owner membership in
// its own database in one path, so the account is openable by its creator the
// instant it exists — rather than "once something materializes it", which is the
// gap that produced accounts nobody could reach.
func createAccountViaConsole(cred *credential, regPath, name string) {
	if warn := credentialPermWarning(); warn != "" {
		warnf(os.Stderr, "%s", warn)
	}
	c := newConsoleClient(cred.Console, cred.Token)
	var out struct {
		ID    int64  `json:"id"`
		Sqid  string `json:"sqid"`
		Name  string `json:"name"`
		Owner string `json:"owner"`
		URL   string `json:"url"`
	}
	if _, err := c.do(context.Background(), http.MethodPost, "/auth/cli/accounts",
		map[string]string{"name": name}, &out); err != nil {
		log.Fatalf("accounts create: %s: %v", cred.Console, err)
	}
	pal := colorFor(os.Stdout)
	fmt.Printf("%s %q\n  id:    %d\n  sqid:  %s\n  owner: %s (you)\n",
		pal.ok("created account"), out.Name, out.ID, out.Sqid, out.Owner)
	fmt.Printf("  open:  %s\n", pal.link(out.URL))
	mutedf(os.Stdout, "use it with: carlos ship --account %s --app <app> ...\n", out.Sqid)
	// The registry row is this box's local materialization of what the bucket
	// already says. Best-effort, unlike the bucket-mint path: the account
	// exists and is owned no matter what happens here, and a build machine
	// with no registry at all is a perfectly normal place to run this.
	r, err := registry.Open(regPath)
	if err != nil {
		mutedf(os.Stdout, "\n(no registry at %s, so nothing was materialized locally: %v —\n"+
			"harmless: the bucket is the control plane and every box reconciles from it.)", regPath, err)
		return
	}
	defer r.Close()
	if err := r.PutAccount(out.ID, out.Sqid, out.Name); err != nil {
		mutedf(os.Stdout, "\n(could not materialize the registry row here: %v — harmless: the account\n"+
			"exists in the bucket and every box reconciles from it.)", err)
	}
}

func runAccountsList(args []string) {
	fs := flag.NewFlagSet("accounts list", flag.ExitOnError)
	regPath := fs.String("registry", defaultRegistry(), "registry database (box mode)")
	consoleFlag := consoleOption(fs, "list through a console instead (default: the box registry when one exists, else your logged-in console)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	// Mode split by what exists, not by resolveMode: this verb predates the
	// console API and must keep working on a box that has a registry and no
	// bucket env, no credentials — while a laptop with neither registry nor
	// box access (the #157 case) asks its console. An explicit --console
	// skips the registry even where one exists; an explicit --registry is a
	// commitment, not a hint — a typo'd path or an EACCES must surface as
	// registry.Open's own error, never as a silent hop to console mode
	// answering "not logged in" to someone who asked about a database.
	explicitRegistry := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "registry" {
			explicitRegistry = true
		}
	})
	if *consoleFlag == "" {
		if explicitRegistry {
			runAccountsListRegistry(*regPath)
			return
		}
		if _, err := os.Stat(*regPath); err == nil {
			runAccountsListRegistry(*regPath)
			return
		}
	}
	if err := accountsListAPI(os.Stdout, *consoleFlag); err != nil {
		log.Fatal(err)
	}
}

// accountsListAPI is the signed-in form: the caller's own memberships from
// GET /api/cli/apps, as a NAME/SQID/ROLE table. The one 404 this path can
// see is a console too old to have the endpoint (no account/app segment
// here for the membership gate to refuse), so it gets a named refusal
// instead of notFoundErr's check-your-flags riddle.
func accountsListAPI(out io.Writer, consoleFlag string) error {
	cred, err := loggedInCredential(consoleFlag)
	if err != nil {
		return err
	}
	var acc struct {
		Accounts []apiAccountEntry `json:"accounts"`
	}
	status, err := newConsoleClient(cred.Console, cred.Token).
		do(context.Background(), http.MethodGet, "/api/cli/apps", nil, &acc)
	if status == http.StatusNotFound {
		return fmt.Errorf("%s predates account listing — upgrade the console, or run this on a box with --registry", cred.Console)
	}
	if err != nil {
		return err
	}
	w := newTable(out)
	fmt.Fprintln(w, "NAME\tSQID\tROLE")
	for _, a := range acc.Accounts {
		fmt.Fprintf(w, "%s\t%s\t%s\n", a.Name, a.Sqid, a.Role)
	}
	w.Flush()
	return nil
}

func runAccountsListRegistry(regPath string) {
	r, err := registry.Open(regPath)
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close()
	accts, err := r.Accounts()
	if err != nil {
		log.Fatal(err)
	}
	routes, err := r.List()
	if err != nil {
		log.Fatal(err)
	}
	// App count from the ROUTES, not the bucket: this verb must work on a box
	// with no deployment store configured at all.
	apps := map[string]map[string]bool{}
	for _, rt := range routes {
		if rt.App == "" {
			continue
		}
		acct := release.RouteAccount(rt)
		if apps[acct] == nil {
			apps[acct] = map[string]bool{}
		}
		apps[acct][rt.App] = true
	}
	w := newTable(os.Stdout)
	fmt.Fprintln(w, "SQID\tNAME\tAPPS\tID")
	for _, a := range accts {
		fmt.Fprintf(w, "%s\t%s\t%d\t%d\n", a.Sqid, a.Name, len(apps[a.Sqid]), a.ID)
	}
	w.Flush()
}

// pickAccount is resolveAccount's core, symmetric over the two identity
// spaces: want matches an account by sqid OR by name (case-insensitively),
// with NO precedence between them. Precedence is how a script's --account
// silently changes target the day a colliding account materializes; a
// conflict here is loud instead, and names --account-id, the reference that
// never guesses. A sqid-shaped want that matches nothing passes through (a
// fresh box may not have reconciled; CI has no registry at all).
func pickAccount(accts []registry.Account, want string) (string, error) {
	var candidates []registry.Account
	for _, a := range accts {
		if a.Sqid == want || strings.EqualFold(a.Name, want) {
			candidates = append(candidates, a)
		}
	}
	switch len(candidates) {
	case 1:
		return candidates[0].Sqid, nil
	case 0:
		// A sqid this registry hasn't materialized yet is still usable: the
		// bucket is the control plane, and a fresh box may simply not have
		// reconciled. A NAME, though, can only ever be resolved here.
		if release.ValidAccount(want) {
			return want, nil
		}
		return "", fmt.Errorf("no account %q here — `carlos accounts list` shows what this box knows", want)
	default:
		alts := make([]string, len(candidates))
		for i, a := range candidates {
			alts[i] = fmt.Sprintf("%s (%q)", a.Sqid, a.Name)
		}
		return "", fmt.Errorf("account %q is ambiguous — pass --account-id with one of: %s",
			want, strings.Join(alts, ", "))
	}
}

// checkAccountID is the ONE gate --account-id passes through, shared by
// resolveAccount (direct-bucket mode) and apiAccount (API mode) so the two
// modes can never disagree about what a sqid is. It returns the trimmed id,
// or "" when the flag was not given.
//
// The check is domains.ValidSqid, NOT release.ValidAccount. ValidAccount
// accepts any lowercase word because it gates bucket path segments, and
// every account NAME is one — so it accepts "ops", which the frozen encoder
// (no i, l, o) can never emit for any id. Waved through here, `--account-id
// ops` would have shipped to apps/ops/..., exited 0, and served nothing: the
// real ops account is "bab". A name in --account-id is a mistake with no
// honest reading, so it is refused by shape before anything else happens.
func checkAccountID(wantID string) string {
	id, err := checkAccountIDE(wantID)
	if err != nil {
		log.Fatalf("%v", err)
	}
	return id
}

// checkAccountIDE is checkAccountID returning its refusal, for a command
// that returns errors (AGENTS.md "Writing Go here").
func checkAccountIDE(wantID string) (string, error) {
	wantID = strings.TrimSpace(wantID)
	if wantID == "" || domains.ValidSqid(wantID) {
		return wantID, nil
	}
	// "ops" is THE trap: it is the default --account value, the one account
	// name every operator types, and it is name-shaped in a way that reads
	// exactly like a short sqid. Name its actual sqid rather than making
	// someone go look it up.
	if wantID == "ops" {
		return "", fmt.Errorf(`--account-id takes a sqid; "ops" is a name — use --account ops, or --account-id %s`, release.OpsAccount)
	}
	return "", fmt.Errorf("--account-id %q is not a sqid (sqids use only the letters %s — no i, l, o) — "+
		"it looks like a NAME; names go in --account", wantID, domains.SqidAlphabet)
}

// apiAccountErr is apiAccount (apimode.go) for a verb that returns its error: a
// malformed --account-id is an error, not an exit.
func apiAccountErr(raw, rawID *string) (apiAcct, error) {
	id, err := checkAccountIDE(*rawID)
	if err != nil {
		return apiAcct{}, err
	}
	if id != "" {
		return apiAcct{Seg: id, Exact: true}, nil
	}
	return apiAcct{Seg: strings.TrimSpace(*raw)}, nil
}

// resolveAccount turns a --account/--account-id pair into an account sqid.
// --account-id supersedes --account outright: it is a sqid, matched as a sqid
// only, never consulted against the registry at all — the reference that
// cannot be shadowed by a name. Otherwise --account resolves through
// pickAccount, symmetrically over sqids and names, and an ambiguity is fatal
// rather than guessed: picking the wrong account here would ship to the
// wrong tenant.
func resolveAccount(regPath, want, wantID string) string {
	if wantID = checkAccountID(wantID); wantID != "" {
		return wantID
	}
	want = strings.TrimSpace(want)
	if want == "" || want == "ops" {
		return release.OpsAccount
	}
	// The release verbs run from CI as often as from a box, and a build
	// machine has no registry at all. Not having one is only fatal if a NAME
	// actually needs resolving: "ops" is answered above without opening
	// anything, and a sqid is already the answer.
	r, err := registry.Open(regPath)
	if err != nil {
		if release.ValidAccount(want) {
			return want
		}
		log.Fatalf("cannot resolve account %q: no registry at %s (%v) — pass the sqid instead of the name", want, regPath, err)
	}
	defer r.Close()
	accts, err := r.Accounts()
	if err != nil {
		log.Fatal(err)
	}
	sqid, err := pickAccount(accts, want)
	if err != nil {
		log.Fatal(err)
	}
	return sqid
}
