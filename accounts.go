// The `carlos accounts` verb: create, list, and migrate accounts from the
// command line — for CLI-only deployments (the console does its own minting)
// and for the one deliberate data move the multi-account rollout needs.
//
// The migration is a VERB, not a runbook: `carlos accounts migrate -app kass
// -to <sqid>` copies an app's bucket objects to the account-qualified prefix
// and re-stamps its routes. It NEVER deletes a legacy object — deletion is a
// separate operator step, behind the verification gate (every channel pointer
// resolves qualified with the fallback disabled, and one adopt pass is a
// no-op). See docs/superpowers/specs/2026-08-02-multi-account-design.md §5.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const accountsUsage = `usage: carlos accounts <create|list|migrate>

  create -name <name>            mint an account: a random 40-bit id, its
                                 frozen sqid, and the bucket manifest every
                                 box materializes identity from
  list                           sqid, name, and app count
  migrate -app <a> -to <sqid>    copy an app's objects to the account-
                                 qualified prefix and re-stamp its routes
         [-from <sqid>]          source account (default: the legacy,
                                 account-less keys)
         [-dry-run]              print the plan and touch nothing

migrate never deletes a legacy object. Deleting them is a separate operator
step, behind the verification gate: every channel pointer must resolve from
the qualified keys with the fallback disabled, and one adopt pass must be a
no-op, first.
`

// RunAccounts dispatches the accounts sub-verbs.
func RunAccounts(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, accountsUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "create":
		runAccountsCreate(args[1:])
	case "list":
		runAccountsList(args[1:])
	case "migrate":
		runAccountsMigrate(args[1:])
	default:
		fmt.Fprint(os.Stderr, accountsUsage)
		os.Exit(1)
	}
}

// newAccountID mints an account id the same way the console does: 40 random
// bits, never 0 or 1 (id 1 is the built-in ops account, pinned by registry
// migration). Duplicated rather than shared because internal/console is the
// console's own package and the CLI must not depend on it — the RULE, not the
// code, is what has to match, and both are pinned by tests.
func newAccountID() int64 {
	for {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			log.Fatalf("accounts: read randomness: %v", err)
		}
		id := int64(binary.BigEndian.Uint64(b[:]) & ((1 << 40) - 1))
		if id > 1 {
			return id
		}
	}
}

func runAccountsCreate(args []string) {
	fs := flag.NewFlagSet("accounts create", flag.ExitOnError)
	regPath := fs.String("registry", defaultRegistry(), "registry database")
	name := fs.String("name", "", "account name (free text, need not be unique)")
	fs.Parse(args)
	if strings.TrimSpace(*name) == "" {
		log.Fatal("usage: carlos accounts create -name <name>")
	}
	id := newAccountID()
	sqid := domains.Sqid(id)
	store := openStore()
	// The bucket first: identity lives there, and the registry only ever
	// materializes it. A registry row whose manifest never landed would be an
	// account that vanishes on the next rebuild.
	if err := writeAccountManifest(context.Background(), store, id, sqid, *name, time.Now()); err != nil {
		log.Fatalf("accounts create: write manifest: %v", err)
	}
	r, err := registry.Open(*regPath)
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close()
	if err := r.PutAccount(id, sqid, *name); err != nil {
		log.Fatalf("accounts create: materialize: %v", err)
	}
	fmt.Printf("created account %q\n  id:   %d\n  sqid: %s\n", *name, id, sqid)
	fmt.Printf("use it with: carlos ship -account %s -app <app> ...\n", sqid)
}

// writeAccountManifest publishes an account's identity into the bucket at
// accounts/<sqid>/account.json. Overwrite-safe (read etag, put, one retry),
// the same shape the console's writer uses.
func writeAccountManifest(ctx context.Context, s release.Store, id int64, sqid, name string, created time.Time) error {
	body := []byte(fmt.Sprintf(`{"id":%d,"sqid":%q,"name":%q,"created_at":%q}`,
		id, sqid, name, created.UTC().Format(time.RFC3339)))
	key := "accounts/" + sqid + "/account.json"
	put := func() error {
		etag := ""
		if _, cur, err := s.Get(ctx, key); err == nil {
			etag = cur
		}
		_, err := s.Put(ctx, key, body, etag)
		return err
	}
	if err := put(); err != nil {
		return put() // one retry on a lost race; a second loss surfaces
	}
	return nil
}

func runAccountsList(args []string) {
	fs := flag.NewFlagSet("accounts list", flag.ExitOnError)
	regPath := fs.String("registry", defaultRegistry(), "registry database")
	fs.Parse(args)
	r, err := registry.Open(*regPath)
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
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "SQID\tNAME\tAPPS\tID")
	for _, a := range accts {
		fmt.Fprintf(w, "%s\t%s\t%d\t%d\n", a.Sqid, a.Name, len(apps[a.Sqid]), a.ID)
	}
	w.Flush()
}

func runAccountsMigrate(args []string) {
	fs := flag.NewFlagSet("accounts migrate", flag.ExitOnError)
	regPath := fs.String("registry", defaultRegistry(), "registry database")
	app := fs.String("app", "", "app to move")
	to := fs.String("to", "", "destination account sqid")
	from := fs.String("from", "", "source account sqid (default: the legacy, account-less keys)")
	dryRun := fs.Bool("dry-run", false, "print the plan and touch nothing")
	fs.Parse(args)
	if *app == "" || *to == "" {
		log.Fatal("usage: carlos accounts migrate -app <a> -to <sqid> [-from <sqid>] [-dry-run]")
	}
	if !release.ValidAccount(*to) {
		log.Fatalf("accounts migrate: %q is not an account sqid", *to)
	}
	r, err := registry.Open(*regPath)
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close()
	// The destination must be MATERIALIZED first: moving an app into an
	// account the bucket has never described would put it at a prefix nothing
	// can resolve an identity for.
	if id, _, err := r.AccountBySqid(*to); err != nil {
		log.Fatal(err)
	} else if id == 0 {
		log.Fatalf("accounts migrate: no account %s is materialized here — run `carlos accounts create` (or reconcile) first", *to)
	}

	dst := release.AppPrefix(*to, *app)
	ctx := context.Background()
	store := openStore()

	// Where the app's objects are RIGHT NOW. This is the whole hazard of the
	// verb, so it is resolved the way the runtime resolves them and not by
	// assuming a prefix.
	plan, srcAcct := migrationPlan(ctx, store, *app, *from, *to, dst)
	if len(plan) == 0 {
		fmt.Printf("nothing under %s — nothing to copy\n", release.AppPrefix(srcAcct, *app))
	}
	for _, c := range plan {
		if *dryRun {
			fmt.Printf("would copy %s -> %s\n", c.from, c.to)
			continue
		}
		body, _, err := store.Get(ctx, c.from)
		if err != nil {
			log.Fatalf("accounts migrate: read %s: %v", c.from, err)
		}
		// Create-only, then verify: re-running the migration over identical
		// bytes is a no-op, and DIFFERENT bytes at a destination that already
		// exists is refused loudly rather than overwritten.
		if _, err := store.Put(ctx, c.to, body, ""); err != nil {
			cur, _, gerr := store.Get(ctx, c.to)
			if gerr != nil {
				log.Fatalf("accounts migrate: write %s: %v", c.to, err)
			}
			if string(cur) != string(body) {
				log.Fatalf("accounts migrate: %s already exists with different content — refusing to overwrite", c.to)
			}
			fmt.Printf("already copied %s -> %s\n", c.from, c.to)
			continue
		}
		fmt.Printf("copied %s -> %s\n", c.from, c.to)
	}
	if !*dryRun {
		verifyMigratedPointers(ctx, store, *app, srcAcct, *to)
	}

	// The routes' account column: what adopt and the edge build keys from.
	routes, err := r.List()
	if err != nil {
		log.Fatal(err)
	}
	for _, rt := range routes {
		if rt.App != *app || rt.Account == *to {
			continue
		}
		if *dryRun {
			fmt.Printf("would stamp account %s on route %s (was %q)\n", *to, rt.Host, rt.Account)
			continue
		}
		if err := r.SetAccount(rt.Host, *to); err != nil {
			log.Fatalf("accounts migrate: stamp %s: %v", rt.Host, err)
		}
		fmt.Printf("stamped account %s on route %s\n", *to, rt.Host)
	}

	// The console keeps its OWN app→account row, and this binary deliberately
	// does not open the console's database — console state is the console's
	// authority, exactly like grants. So the move is not finished until the
	// operator runs the box-side verb, and the exact command goes in the
	// output rather than in a runbook somebody has to find.
	followUp := fmt.Sprintf("console migrate-app -app %s -to %s", *app, *to)
	if *dryRun {
		fmt.Println("dry run: nothing was written")
		fmt.Printf("\nafterwards, on the console's box: %s\n", followUp)
		return
	}
	fmt.Printf("\n%s now lives under %s. Everything it was copied from is UNTOUCHED —\n", *app, dst)
	fmt.Println("verify first (every channel pointer resolves qualified, one adopt pass is a")
	fmt.Println("no-op), and only then delete the old objects by hand.")
	fmt.Printf("\nThe console keeps its own app→account row: run this on the console's box to\ncomplete the move:\n\n    %s\n", followUp)
}

// copy is one object the migration moves.
type copyOp struct{ from, to string }

// migrationPlan works out which objects to copy, and from where. This is the
// most dangerous decision the verb makes.
//
// Once this binary is adopted, every ship and promote writes to the
// account-qualified keys and every read resolves qualified-first — so an app
// that has not been migrated yet ends up with objects at BOTH prefixes, and
// its LEGACY pointer goes stale the first time anyone deploys. Copying the
// legacy prefix at that point would move a stale pointer into the new
// account, lose every post-adopt release, and let the next agent tick
// silently downgrade the app to a pre-adopt build.
//
// So the default source is not a prefix but the same PER-KEY PRECEDENCE the
// runtime uses (release.GetWithFallback): for each relative key, the
// ops-qualified object wins, and legacy-only objects still come across so no
// rollback target is lost. `-from` overrides it with a single explicit
// prefix, for moving between two non-ops accounts.
//
// Returns the copies to make and the account the app is being moved FROM (for
// the post-copy verification).
func migrationPlan(ctx context.Context, store release.Store, app, from, to, dst string) ([]copyOp, string) {
	if from != "" {
		if !release.ValidAccount(from) {
			log.Fatalf("accounts migrate: %q is not an account sqid", from)
		}
		src := release.AppPrefix(from, app)
		if src == dst {
			log.Fatalf("accounts migrate: %s is already under %s", app, to)
		}
		keys, err := store.List(ctx, src)
		if err != nil {
			log.Fatalf("accounts migrate: list %s: %v", src, err)
		}
		var out []copyOp
		for _, k := range keys {
			out = append(out, copyOp{k, dst + strings.TrimPrefix(k, src)})
		}
		return out, from
	}

	if to == release.OpsAccount {
		log.Fatalf("accounts migrate: moving into ops needs an explicit -from — ops is also the default SOURCE, and guessing which way you meant is not something this verb will do")
	}
	opsPrefix := release.AppPrefix(release.OpsAccount, app)
	legacyPrefix := release.LegacyAppPrefix(app)
	opsKeys, err := store.List(ctx, opsPrefix)
	if err != nil {
		log.Fatalf("accounts migrate: list %s: %v", opsPrefix, err)
	}
	legacyKeys, err := store.List(ctx, legacyPrefix)
	if err != nil {
		log.Fatalf("accounts migrate: list %s: %v", legacyPrefix, err)
	}
	if len(opsKeys) > 0 && len(legacyKeys) > 0 {
		fmt.Printf("%s has objects under BOTH %s and %s — this app was shipped to since the\n", app, opsPrefix, legacyPrefix)
		fmt.Printf("accounts build was adopted. Taking the qualified copy of every key that\n")
		fmt.Printf("exists in both (that is what the runtime reads), and the legacy copy of the\n")
		fmt.Printf("rest, so no rollback target is lost.\n")
	} else if len(opsKeys) > 0 {
		fmt.Printf("source: %s\n", opsPrefix)
	} else if len(legacyKeys) > 0 {
		fmt.Printf("source: %s\n", legacyPrefix)
	}

	// Qualified first, then legacy for anything it did not cover — the
	// per-key precedence GetWithFallback applies on every read.
	seen := map[string]bool{}
	var out []copyOp
	for _, k := range opsKeys {
		rel := strings.TrimPrefix(k, opsPrefix)
		seen[rel] = true
		out = append(out, copyOp{k, dst + rel})
	}
	for _, k := range legacyKeys {
		rel := strings.TrimPrefix(k, legacyPrefix)
		if seen[rel] {
			continue // the qualified copy is the live one
		}
		out = append(out, copyOp{k, dst + rel})
	}
	return out, release.OpsAccount
}

// verifyMigratedPointers re-reads every channel pointer after the copy and
// refuses if the destination does not now serve exactly what the source
// serves. Belt and braces over migrationPlan's precedence — and the one check
// that catches a promote landing DURING the migration, which would otherwise
// leave the new account one version behind with nothing to notice it.
//
// Byte comparison is the gate, so no signing key is needed. When
// CARLOS_RELEASE_PUBKEY is set the versions are resolved and printed too, so
// the operator sees what they just moved rather than a bare "ok".
func verifyMigratedPointers(ctx context.Context, store release.Store, app, srcAcct, dstAcct string) {
	prefix := release.ChannelsPrefix(dstAcct, app)
	keys, err := store.List(ctx, prefix)
	if err != nil {
		log.Fatalf("accounts migrate: verify: list %s: %v", prefix, err)
	}
	var pub ed25519.PublicKey
	if b := strings.TrimSpace(os.Getenv("CARLOS_RELEASE_PUBKEY")); b != "" {
		if p, err := release.ParsePublicKey(b, "CARLOS_RELEASE_PUBKEY"); err == nil {
			pub = p
		}
	}
	for _, key := range keys {
		channel := strings.TrimSuffix(strings.TrimPrefix(key, prefix), ".json")
		got, _, err := store.Get(ctx, key)
		if err != nil {
			log.Fatalf("accounts migrate: verify %s: %v", key, err)
		}
		// What a reader on the OLD account resolves right now, by the same
		// precedence the runtime uses.
		want, _, _, err := release.GetWithFallback(ctx, store,
			release.ChannelKey(srcAcct, app, channel), release.LegacyChannelKey(app, channel))
		if err != nil {
			log.Fatalf("accounts migrate: verify: re-read %s/%s at the source: %v", app, channel, err)
		}
		if string(got) != string(want) {
			log.Fatalf("accounts migrate: VERIFICATION FAILED for channel %s: what %s now serves is not\n"+
				"what %s serves. Something wrote to this app during the migration. Do NOT delete\n"+
				"anything; re-run the migration once the writer has stopped.", channel, dstAcct, srcAcct)
		}
		if pub != nil {
			p, err := release.Channel(ctx, store, pub, dstAcct, app, channel)
			if err != nil {
				log.Fatalf("accounts migrate: verify: %s/%s does not resolve under %s: %v", app, channel, dstAcct, err)
			}
			fmt.Printf("verified %s: %s serves %s under %s\n", channel, app, p.Version, dstAcct)
			continue
		}
		fmt.Printf("verified %s: byte-identical to what %s serves (set CARLOS_RELEASE_PUBKEY to see versions)\n", channel, srcAcct)
	}
}

// resolveAccount turns a -account value into an account sqid: an exact sqid
// match wins, then a unique name match; an ambiguous name is an error that
// lists the candidates rather than picking one. Friendly without being
// guessy — picking the wrong account here would ship to the wrong tenant.
func resolveAccount(regPath, want string) string {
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
	for _, a := range accts {
		if a.Sqid == want {
			return a.Sqid
		}
	}
	var matches []registry.Account
	for _, a := range accts {
		if strings.EqualFold(a.Name, want) {
			matches = append(matches, a)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0].Sqid
	case 0:
		// A sqid this registry hasn't materialized yet is still usable: the
		// bucket is the control plane, and a fresh box may simply not have
		// reconciled. A NAME, though, can only ever be resolved here.
		if release.ValidAccount(want) {
			return want
		}
		log.Fatalf("no account %q here — `carlos accounts list` shows what this box knows", want)
	default:
		var names []string
		for _, a := range matches {
			names = append(names, fmt.Sprintf("%s (%s)", a.Sqid, a.Name))
		}
		log.Fatalf("account %q is ambiguous — use a sqid: %s", want, strings.Join(names, ", "))
	}
	return release.OpsAccount
}
