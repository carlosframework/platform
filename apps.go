// The `carlos apps` verb: delete (trash) and restore an app from the command
// line, in the same two modes every other write verb runs in — signed-in
// through the console API, or headless straight against the deployment
// bucket. See docs/superpowers/specs/2026-08-04-deletion-policy-design.md.
//
// There is deliberately no `create` here: draft PR #52 owns `apps create`.
// Whichever of the two branches merges second rebases its own case onto this
// file's shared `case "apps":` dispatch in main.go — see the comment there.
//
// Deleting is reversible for 30 days (release.TrashCooloff) and restoring is
// the undo button — that asymmetry is why this file has two verbs and no
// third: there is no purge here. "Delete now" is console-only, gated behind
// a passkey step-up this CLI cannot perform; a headless deployment either
// waits out the cooloff or an operator deletes bucket keys by hand, which is
// outside the platform's promises (spec §6).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

const appsUsage = `usage: carlos apps <delete|restore> <app> [flags]

  delete <app>    move an app to the Trash: every route drops (custom
                  domains included), its name stays reserved, and it is
                  restorable for 30 days. Refused while the app is flagged
                  production — turn production off first, then delete — or
                  when that flag cannot be read at all: an unreadable flag
                  is treated as production, same direction "bake" fails.

  restore <app>   undo a delete within the 30-day window. Releases,
                  channels and the production flag are exactly as they were
                  — but NO routes come back, not even the platform apex:
                  run "carlos add <host>" afterwards to serve it again.

  -account <sqid|name>  account the app belongs to (default: ops) — resolved
                        by the console against your own memberships; signed-in
                        mode only.
  -account-id <sqid>    account sqid, matched as a sqid ONLY — the only
                        reference headless mode accepts (a name has no
                        console here to resolve it against), and supersedes
                        -account in signed-in mode too.
  -console <origin>     which logged-in console to use (only needed with
                        several)

Signed-in (carlos auth login): both verbs go through the console API — any
member of the account, bearer token alone, POSTing to
/api/cli/apps/<account>/<app>/delete|restore.

Headless (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR set, no login):
both verbs write or remove the trash marker bucket-direct. -account-id is
required — there is no console here to resolve a name against. delete also
needs CARLOS_RELEASE_PUBKEY, to prove the app is not flagged production.

There is no purge verb here: "Delete now" is console-only, behind its own
passkey step-up. Headless deployments wait out the 30 days.
`

// RunApps dispatches the apps sub-verbs: delete and restore ONLY. See this
// file's header comment for why "create" is not one of them.
func RunApps(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, appsUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "delete":
		runAppsDelete(args[1:])
	case "restore":
		runAppsRestore(args[1:])
	default:
		fmt.Fprint(os.Stderr, appsUsage)
		os.Exit(1)
	}
}

// appsMode is the pure decision behind both apps verbs' mode selection,
// extracted so it can be table-tested without a credentials file or a
// bucket on disk. loggedIn and bucketConfigured come straight off
// resolveMode's own result — sess != nil, and sess == nil && err == nil,
// respectively — which resolveMode's own env check already keeps mutually
// exclusive whenever it returns no error at all. accountID is the trimmed
// -account-id value, already shape-checked by checkAccountID (accounts.go),
// so a malshaped one (a name, or "ops") never reaches here at all.
//
//   - signed-in wins outright: it needs no local account-id, since the
//     console resolves -account (sqid or name) against the caller's own
//     memberships server-side.
//   - headless requires an explicit -account-id: a name has no console here
//     to resolve it against, and the flag that never guesses is the only
//     safe reference on a box (accounts.go's checkAccountID doc comment).
//   - neither configured is fatal, with both fixes named — the same
//     two-way guidance accounts.go:112-118 uses for an ownerless account.
func appsMode(loggedIn, bucketConfigured bool, accountID string) (mode string, err error) {
	switch {
	case loggedIn:
		return "signed-in", nil
	case bucketConfigured:
		if strings.TrimSpace(accountID) == "" {
			return "", errors.New("headless mode (CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR, no login) needs " +
				"-account-id <sqid> — a name has no console here to resolve it against")
		}
		return "headless", nil
	default:
		return "", errors.New("neither a console login nor a deployment store is configured:\n\n" +
			"  carlos auth login -console <url>                            log this terminal in; use the console API\n" +
			"  CARLOS_DEPLOYMENT_BUCKET=... (or CARLOS_DEPLOYMENT_DIR=...)  work bucket-direct instead\n\n" +
			"apps delete/restore need one or the other")
	}
}

func runAppsDelete(args []string) {
	fs := flag.NewFlagSet("apps delete", flag.ExitOnError)
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := fs.String("console", "", "console origin to delete through (signed-in mode only; default: the only logged-in one)")
	fs.Parse(args)
	if fs.NArg() != 1 {
		log.Fatal("usage: carlos apps delete <app> [-account <sqid|name>] [-account-id <sqid>] [-console <origin>]")
	}
	app := fs.Arg(0)
	acctID := checkAccountID(*acctIDRaw)

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	mode, err := appsMode(sess != nil, sess == nil, acctID)
	if err != nil {
		log.Fatal(err)
	}

	if mode == "signed-in" {
		acct := apiAccount(acctRaw, acctIDRaw)
		fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
		res, err := sess.trashApp(context.Background(), acct, app)
		if err != nil {
			log.Fatal(err)
		}
		printTrashed(app, res.RestorableUntil)
		return
	}

	// Headless: this box has no console to enforce the production gate, so
	// this verb enforces it itself, the same direction and the same
	// wording as handleAPITrashApp — an unreadable flag is treated as
	// production and refused, never as "probably fine".
	store := openStore()
	pubRaw := strings.TrimSpace(os.Getenv("CARLOS_RELEASE_PUBKEY"))
	if pubRaw == "" {
		log.Fatal("apps delete (headless): CARLOS_RELEASE_PUBKEY is not set — deleting must be able to prove the " +
			"app is not flagged production, and a flag that cannot be proven is treated as production and refused")
	}
	pub, err := release.ParsePublicKey(pubRaw, "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		log.Fatalf("apps delete: %v", err)
	}
	ctx := context.Background()
	prod, err := release.GetProduction(ctx, store, pub, acctID, app)
	if err != nil {
		log.Fatalf("apps delete: could not read the production flag for %s/%s — an unreadable flag is treated as "+
			"production, refusing: %v", acctID, app, err)
	}
	if prod != nil && prod.Production {
		log.Fatalf("apps delete: %s/%s is flagged production, so deleting is refused — turn production off first, "+
			"then try again", acctID, app)
	}
	if err := release.TrashApp(ctx, store, acctID, app, defaultLabel(), time.Now()); err != nil {
		log.Fatalf("apps delete: %v", err)
	}
	// Re-read for the SAME reason handleAPITrashApp does: TrashApp is
	// create-only, so an app already in the trash (trashed by a racing
	// headless caller, or previously) keeps its ORIGINAL clock — the marker
	// is the only clock this feature has, and printing this call's own
	// time would over-promise a deadline nothing will honour.
	tomb, terr := release.ReadAppTombstone(ctx, store, acctID, app)
	if terr != nil {
		log.Fatalf("apps delete: %s/%s is trashed, but the restore window could not be confirmed — retry is safe "+
			"(the marker is create-only): %v", acctID, app, terr)
	}
	if tomb == nil {
		log.Fatalf("apps delete: %s/%s is trashed, but its marker vanished before the window could be confirmed "+
			"(a restore may have raced this) — retry is safe", acctID, app)
	}
	printTrashed(app, tomb.DeletedAt.Add(release.TrashCooloff).UTC().Format(time.RFC3339))
}

// printTrashed is the one shape both delete paths print in, so signed-in and
// headless never drift apart on wording: the server's confirmed
// restorable_until (or, headless, this box's own re-read of it), the restore
// command, and the anti-ghost reminder from spec §3 that restoring brings
// back releases and channels but no routes — repeated at delete time as well
// as restore time because nothing else in the terminal will say it twice.
func printTrashed(app, restorableUntil string) {
	fmt.Fprintf(stdout, "trashed %s — restorable until %s (carlos apps restore %s)\n", app, restorableUntil, app)
	fmt.Fprintf(stdout, "restoring brings back its releases and channels, but NO routes — "+
		"carlos add <host> to serve it again\n")
}

func runAppsRestore(args []string) {
	fs := flag.NewFlagSet("apps restore", flag.ExitOnError)
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := fs.String("console", "", "console origin to restore through (signed-in mode only; default: the only logged-in one)")
	fs.Parse(args)
	if fs.NArg() != 1 {
		log.Fatal("usage: carlos apps restore <app> [-account <sqid|name>] [-account-id <sqid>] [-console <origin>]")
	}
	app := fs.Arg(0)
	acctID := checkAccountID(*acctIDRaw)

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	mode, err := appsMode(sess != nil, sess == nil, acctID)
	if err != nil {
		log.Fatal(err)
	}

	if mode == "signed-in" {
		acct := apiAccount(acctRaw, acctIDRaw)
		fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
		res, err := sess.restoreApp(context.Background(), acct, app)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Fprintf(stdout, "restored %s\n", app)
		if res.Note != "" {
			// The server's own wording (handleAPIRestoreApp) — printed
			// verbatim rather than reworded here, so the two modes cannot
			// drift apart on what they tell someone about routing.
			fmt.Fprintln(stdout, res.Note)
		} else {
			fmt.Fprintf(stdout, "%s has NO routes — carlos add <host> to serve it again\n", app)
		}
		return
	}

	// Headless: no production gate to re-check — an app in the trash cannot
	// be flagged production (ship/promote/SetProduction all refuse a
	// trashed app), and refusing to undo a deletion protects nothing.
	// release.RestoreApp is Store.Delete under the hood, which tolerates an
	// already-gone marker, so restoring an app that was never trashed is a
	// harmless no-op rather than an error.
	store := openStore()
	if err := release.RestoreApp(context.Background(), store, acctID, app); err != nil {
		log.Fatalf("apps restore: %v", err)
	}
	fmt.Fprintf(stdout, "restored %s\n", app)
	fmt.Fprintf(stdout, "%s is restored with its releases and channels intact, and with NO routes — "+
		"carlos add <host> to serve it again\n", app)
}
