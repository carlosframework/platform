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
	"errors"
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

  create -name <name>            mint an account: the next free id, its
         -owner <address>        frozen sqid, and the bucket manifest every
                                 box materializes identity from. -owner is
                                 required and is recorded in the manifest —
                                 the console materializes it into the first
                                 owner membership, because an account with no
                                 members cannot be reached at all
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

// runAccountsCreate mints an account — and, since a live failure, never an
// OWNERLESS one.
//
// What happened, in production, migrating the flagship: this verb wrote the
// bucket manifest and the registry row and recorded an owner nowhere at all.
// Membership IS authorization in the accounts model, so after kass and keymail
// were migrated into their new accounts the operator could not reach either of
// them in the console. The accounts existed, held the apps, had no members, and
// nothing in the output said what to do about it — the only door was a `console
// member -add <address> <sqid> -role owner` somebody had to already know.
//
// So -owner is REQUIRED. Not defaulted, not inferred from the invoking shell
// user: an account's first owner can promote and roll back everything in it,
// and guessing who that is would be minting authority. Missing means refusing,
// by name, before anything is written.
//
// Where the owner is RECORDED is the interesting half. The carlos binary must
// not open the console's database — that boundary is deliberate and was
// enforced in an earlier review; console state is the console's authority,
// exactly like grants. So the owner goes into the account MANIFEST, which is
// already the one object account identity crosses on, and the console's own
// materialization pass turns it into an owner membership
// (console.MaterializeAccounts → Store.AdoptManifestOwner). The bucket is the
// control plane, so a CLI-created account and a console-created one converge on
// the same end state instead of on two different ones. Printing a follow-up
// command instead would have left the same gap the operator just fell into: a
// step that only works if somebody runs it.
func runAccountsCreate(args []string) {
	fs := flag.NewFlagSet("accounts create", flag.ExitOnError)
	regPath := fs.String("registry", defaultRegistry(), "registry database")
	name := fs.String("name", "", "account name (free text, need not be unique)")
	owner := fs.String("owner", "", "keymail address of the account's first owner (required)")
	fs.Parse(args)
	if strings.TrimSpace(*name) == "" {
		log.Fatal("usage: carlos accounts create -name <name> -owner <address>")
	}
	// Normalized and shape-checked with the console's own rule
	// (domains.ValidAddress, which console.ValidAddress delegates to), so an
	// address this verb accepts is one the sign-in form accepts too. The
	// memberships key is literal text with no COLLATE NOCASE: an owner recorded
	// as "Paul@Keymail.dev" would be a membership the real session never
	// matches — recorded, and still unable to get in.
	ownerAddr := domains.NormalizeAddress(*owner)
	if ownerAddr == "" {
		log.Fatal("accounts create: -owner <address> is required.\n" +
			"An account with no owner is unreachable through the console — membership IS\n" +
			"authorization, so an account with no members has no door, whatever apps are in it.\n" +
			"  carlos accounts create -name <name> -owner <address>")
	}
	if !domains.ValidAddress(ownerAddr) {
		log.Fatalf("accounts create: %q is not a keymail address — expected <user>@<host>, e.g. paul@keymail.dev", *owner)
	}
	store := openStore()
	// The bucket first, and not just for ordering: the manifest write IS the
	// allocator. domains.MintAccount picks the next free integer and claims it
	// with a create-only Put, so this CLI and a console minting at the same
	// moment cannot land on the same id — and the registry, which only ever
	// materializes what the bucket says, never has to assign anything.
	id, sqid, err := domains.MintAccount(context.Background(), store, *name, ownerAddr, time.Now())
	if err != nil {
		log.Fatalf("accounts create: %v", err)
	}
	r, err := registry.Open(*regPath)
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close()
	if err := r.PutAccount(id, sqid, *name); err != nil {
		log.Fatalf("accounts create: materialize: %v", err)
	}
	fmt.Printf("created account %q\n  id:    %d\n  sqid:  %s\n  owner: %s\n", *name, id, sqid, ownerAddr)
	fmt.Printf("use it with: carlos ship -account %s -app <app> ...\n", sqid)
	// Said out loud because the ordering is not obvious and the operator has
	// just been bitten by its absence: the membership appears when the console
	// next reads the bucket, not when this command returns.
	//
	// "the FIRST time" is exact, not loose wording. The console adopts a
	// manifest's owner only on the pass that first creates its own row for the
	// account, because the manifest is not write-once — anyone with bucket write
	// access can rewrite it, and adopting on later passes would turn that into a
	// standing authority grant needing no signing key. Editing this field
	// afterwards will NOT move ownership; `console member -add` is the verb for
	// that, and it is box-side for exactly that reason.
	fmt.Printf("\n%s becomes an owner the first time the console materializes this account\n"+
		"from the bucket (on start, and before every `console member` command). Nothing\n"+
		"else to run. Editing the manifest's owner LATER grants nothing — use\n"+
		"`console member -add <address> %s -role owner` to change ownership after this.\n",
		ownerAddr, sqid)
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
		// Channel pointers CONVERGE; everything else is immutable and is
		// claimed create-only. The split matters: a release manifest or
		// artifact at an existing path must never change meaning, so
		// different bytes there is a hard refusal. A channel pointer is the
		// one mutable object in the bucket — it moves on every promote — so a
		// destination pointer that disagrees is this migration's own
		// leftover, and the verb's whole job is to make the destination serve
		// what the source serves. Refusing there would strand the operator:
		// the pointer exists, so a re-run would hit exactly this branch
		// again, with no way forward that did not involve hand-deleting
		// objects mid-migration.
		if c.pointer {
			switch changed, err := putOverwrite(ctx, store, c.to, body); {
			case err != nil:
				log.Fatalf("accounts migrate: write %s: %v", c.to, err)
			case changed:
				fmt.Printf("converged %s -> %s (the destination pointer disagreed)\n", c.from, c.to)
			default:
				fmt.Printf("already copied %s -> %s\n", c.from, c.to)
			}
			continue
		}
		if _, err := store.Put(ctx, c.to, body, ""); err != nil {
			cur, _, gerr := store.Get(ctx, c.to)
			if gerr != nil {
				log.Fatalf("accounts migrate: write %s: %v", c.to, err)
			}
			if string(cur) != string(body) {
				log.Fatalf("accounts migrate: %s already exists with different content — refusing to\n"+
					"overwrite an immutable release object. Nothing has been deleted; work out which\n"+
					"of the two is the real %s before going further.", c.to, *app)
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

// copyOp is one object the migration moves. pointer marks a channel pointer —
// the only mutable object shape in the bucket, and so the only one the
// migration is allowed to overwrite.
type copyOp struct {
	from, to string
	pointer  bool
}

// isChannelPointer reports whether a key under an app prefix is a channel
// pointer rather than an immutable release object.
func isChannelPointer(rel string) bool { return strings.HasPrefix(rel, "channels/") }

// putOverwrite writes body at key whatever is there now: read the etag, put
// with it, one retry on a lost race (the CAS-guarded read-then-write the
// fleet publisher and the console's manifest writer both use). Reports
// whether the bytes actually changed, so the caller can say so.
func putOverwrite(ctx context.Context, s release.Store, key string, body []byte) (changed bool, err error) {
	attempt := func() (bool, error) {
		etag := ""
		cur, cetag, gerr := s.Get(ctx, key)
		switch {
		case gerr == nil:
			if string(cur) == string(body) {
				return false, nil // already right; do not churn the etag
			}
			etag = cetag
		case !errors.Is(gerr, os.ErrNotExist):
			return false, gerr
		}
		if _, err := s.Put(ctx, key, body, etag); err != nil {
			return false, err
		}
		return true, nil
	}
	changed, err = attempt()
	if errors.Is(err, release.ErrCASConflict) {
		return attempt()
	}
	return changed, err
}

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
			rel := strings.TrimPrefix(k, src)
			out = append(out, copyOp{k, dst + rel, isChannelPointer(rel)})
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
		out = append(out, copyOp{k, dst + rel, isChannelPointer(rel)})
	}
	for _, k := range legacyKeys {
		rel := strings.TrimPrefix(k, legacyPrefix)
		if seen[rel] {
			continue // the qualified copy is the live one
		}
		out = append(out, copyOp{k, dst + rel, isChannelPointer(rel)})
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
			// A write landed between the copy and this read — a promote
			// racing the migration. CONVERGE rather than refuse: the pointer
			// is this migration's own object, and telling an operator to
			// "re-run" while leaving a destination pointer that the create-only
			// copy would then reject is an instruction with no exit.
			log.Printf("accounts migrate: %s/%s moved during the migration — re-copying", app, channel)
			if _, err := putOverwrite(ctx, store, key, want); err != nil {
				log.Fatalf("accounts migrate: converge %s: %v", key, err)
			}
			got, _, err = store.Get(ctx, key)
			if err != nil {
				log.Fatalf("accounts migrate: verify %s: %v", key, err)
			}
			if string(got) != string(want) {
				// Twice in a row means something is actively writing. Name the
				// exact recovery rather than a vague "try again".
				log.Fatalf("accounts migrate: VERIFICATION FAILED for channel %s: %s still does not serve\n"+
					"what %s serves after a re-copy, so something is writing to this app right now.\n"+
					"Nothing has been deleted. Stop the writer, then either re-run this command or\n"+
					"delete this one key and re-run:\n\n    %s\n",
					channel, dstAcct, srcAcct, key)
			}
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
