// `carlos link` and `carlos links` (linked deployments spec §5).
//
// `carlos link ...` runs on a deployment someone runs themselves (the home)
// and talks to that deployment's own console: the console named by
// --console or CARLOS_CONSOLE, else the only logged-in one (resolveMode).
// The home console holds the link and its credential and does every
// serving-console call itself (internal/console/homelink.go); this CLI
// never sees the credential.
//
// `carlos links ls` talks to the serving console (Carloku), the default
// console, and lists an account's linked deployments
// (internal/console/accountlinks.go).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
)

// The approved deck (docs/drafts/linked-deployments-copy/deck.md), verbatim.
// Refusals the consoles send arrive as their own deck text; these are the
// lines this CLI prints itself.
const (
	copyLD32 = "DEPLOYMENT  REACHABLE  LAST SEEN  APP  URL"
	copyLD33 = "no linked deployments"
	copyLD52 = "open this link to approve: {verification_uri}"
	copyLD53 = "code: {user_code}"
	copyLD54 = "waiting for approval. press Ctrl-C to stop"
	copyLD55 = "linked to {account} on {console}. publish an app with carlos link publish <app>"
	copyLD56 = "linked to {account} on {console} as {home}"
	// LD-C57, with its three alternatives as {state}.
	copyLD57             = "connection: {state} (box {label})"
	copyLD57Connected    = "connected"
	copyLD57Reconnecting = "reconnecting"
	copyLD57NotConnected = "not connected"
	copyLD58             = "connection: no box has picked up the link yet"
	copyLD59             = "APP  FROM  URL"
	copyLD60             = "no apps published"
	copyLD61             = "not linked"
	copyLD62             = "published {app} at {url}"
	copyLD63             = "unpublished {app}. {url} no longer serves it"
	copyLD64             = "replaced the link's key. the old key no longer works"
	copyLD65             = "unlinked from {account} on {console}. the published apps are offline there now and still run here"
	copyLD66             = "forgot the link here. Carloku still lists it: unlink it on the account's Fleet tab"
	copyLD67             = "usage: carlos link create --to <console URL> [--name <name>] | status | publish <app> [--account <account>] [--name <name>] | unpublish <name> | rotate | remove [--local]"
	copyLD68             = "usage: carlos links ls --account <account>"
)

// NOT in the approved deck: drafts awaiting copy review (Task 9's report,
// "Copy addendum"). Lower-case like the deck's CLI lines.
const (
	// Top-level usage lines (main.go's usage).
	copyLinkUsageLine  = "publish this deployment's apps through a Carloku account: create | status | publish | unpublish | rotate | remove"
	copyLinksUsageLine = "the deployments linked to an account: ls"
	// Flag help.
	copyLinkFlagTo          = "the console to link to, such as https://console.carloku.com"
	copyLinkFlagName        = "the name this deployment goes by there (default: this console's name)"
	copyLinkFlagConsole     = "this deployment's console (default: the only logged-in one)"
	copyLinkFlagAccount     = "the account here that holds the app (default: the one account that has it)"
	copyLinkFlagPublishName = "the name to publish it under (default: the app's own name)"
	copyLinkFlagLocal       = "forget the link here without asking the other console"
	copyLinksFlagAccount    = "account (sqid or name) to list linked deployments for (default: your only account, or the configured/chosen one)"
	copyLinksFlagAccountID  = "account sqid, matched as a sqid only; overrides --account"
	copyLinksFlagConsole    = "console to list through (default: the only logged-in one)"
	// Refused in direct bucket mode: links live in consoles only.
	copyLinkDirectMode = "carlos {verb} works through a console, and this shell is in direct bucket mode\n" +
		"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). unset the store env and run\n" +
		"carlos auth login --console <url> instead"
	// create: the home console no longer reports the request it started
	// (it restarted while waiting).
	copyLinkCreateLost = "the console no longer has this link request. run carlos link create again"
	// status: LD-C56 without its home name, when the serving console could
	// not be asked for it.
	copyLinkStatusNoHome = "linked to {account} on {console}"
	// create: stopped waiting after the approval code's lifetime.
	copyLinkCreateTimedOut = "stopped waiting for approval. run carlos link status to see whether the link was made"
	// status, not linked: a request is waiting for approval.
	copyLinkStatusRequestPending = "a link request is waiting for approval"
	// status: a remove got 202 and the serving console has not cut the
	// connection yet.
	copyLinkStatusUnlinkPending = "unlinking: {console} has not cut the connection yet. run carlos link remove again to finish"
	// rotate: the serving console answered the new key, but its hub may
	// still accept the old one until its own retry gets the change through
	// (Astra final review, Important 3). In place of LD-C64.
	copyLinkRotatePending = "replaced the link's key here. {console} still accepts the old key until it finishes the change, which it keeps trying by itself. run carlos link status to check"
	// status: a rotation is pending and the serving console could not be
	// asked whether it has finished, so the change may well have applied:
	// only unconfirmed (Astra final re-review, C). A status that reaches
	// the serving console confirms the change and prints nothing extra.
	copyLinkStatusRotateUnconfirmed = "key rotation: not confirmed yet. {console} could not be asked whether it has stopped accepting the old key"
	// remove: 202 with no message of the console's own.
	copyLinkRemovePending = "Carloku has not cut this deployment's connection yet. run carlos link remove again to finish here"
	// publish and unpublish when the console sent no URL.
	copyLinkPublishedNoURL   = "published {app}"
	copyLinkUnpublishedNoURL = "unpublished {app}"
	// links ls cells.
	copyLinksYes     = "yes"
	copyLinksNo      = "no"
	copyLinksUnknown = "unknown"
	// links ls's REACHABLE cell for a removing link, by the revocation the
	// console reports (as the Fleet tab's card lines tell them apart): the
	// hub has cut it (offline), has not yet (its apps may still answer), or
	// could not be read.
	copyLinksRemoving        = "removing, offline"
	copyLinksRemovingPending = "removing, may still answer"
	copyLinksRemovingUnknown = "removing, not checked"
	copyLinksAgo             = "{ago} ago"
	// An answer this CLI could not decode.
	copyLinkUnreadable = "the console's answer could not be read"
)

// linkUsageWrapped is copyLinkUsageLine wrapped like its neighbours in
// main.go's usage.
func linkUsageWrapped() string {
	return strings.Replace(copyLinkUsageLine, "account: ", "account:\n                   ", 1)
}

// fillLinkCopy fills a copy string's {placeholders}: pairs of name, value.
func fillLinkCopy(s string, kv ...string) string {
	pairs := make([]string, 0, len(kv))
	for i := 0; i+1 < len(kv); i += 2 {
		pairs = append(pairs, "{"+kv[i]+"}", kv[i+1])
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// linkRefused ends a verb on a refusal: the text after the deck's
// "error: " prefix.
func linkRefused(err error) {
	log.Fatal("error: " + err.Error())
}

// linkCreatePollEvery is how often `carlos link create` asks the home
// console whether the link was saved. Tests shorten it.
var linkCreatePollEvery = 2 * time.Second

// linkCreateWaitFor bounds that wait: the approval code's lifetime on the
// serving console (CLIAuthTTL, 10 minutes) plus a margin for the home
// console's own last poll. Tests shorten it.
var linkCreateWaitFor = 12 * time.Minute

// linkWaitTemporary reports whether a failed GET /api/cli/link is worth
// asking again: no answer, an answer cut short, a 5xx or a 429. Anything
// else (a console-moved redirect, any other refusal, an answer in a shape
// this CLI cannot read) will not change by waiting.
func linkWaitTemporary(status int, err error) bool {
	var decode *linkDecodeError
	switch {
	case status == 0, status >= http.StatusInternalServerError, status == http.StatusTooManyRequests:
		return true
	case status >= 200 && status < 300:
		return !errors.As(err, &decode) // a body that could not be read
	}
	return false
}

// RunLink runs `carlos link` from its subtree; tests call it directly.
func RunLink(args []string) {
	clireg.Dispatch(linkCommand(), args)
}

// RunLinks runs `carlos links` from its subtree; tests call it directly.
func RunLinks(args []string) {
	clireg.Dispatch(linksCommand(), args)
}

// linkCommand is `carlos link`. Its doors answer only the deployment's
// operator (the gate `carlos system` uses), so it is an operator verb.
func linkCommand() *clireg.Node {
	const op = clireg.Operator
	return &clireg.Node{
		Name:     "link",
		Audience: op,
		Children: []*clireg.Node{
			raw("create", op, runLinkCreate),
			raw("status", op, runLinkStatus),
			raw("publish", op, runLinkPublish),
			raw("unpublish", op, runLinkUnpublish),
			raw("rotate", op, runLinkRotate),
			raw("remove", op, runLinkRemove),
		},
		Fallback: func(args, consumed []string) { log.Fatal(copyLD67) },
	}
}

// linksCommand is `carlos links`: an account member's read of its linked
// deployments.
func linksCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "links",
		Audience: cust,
		Children: []*clireg.Node{raw("ls", cust, runLinksList)},
		Fallback: func(args, consumed []string) { log.Fatal(copyLD68) },
	}
}

// linkSession resolves the console a link verb talks to, refusing direct
// bucket mode: a link lives in a console and nowhere else.
func linkSession(verb, consoleFlag string) *apiSession {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal(fillLinkCopy(copyLinkDirectMode, "verb", verb))
	}
	return sess
}

// linkFlagSet is a link verb's flags, with --console.
func linkFlagSet(verb string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet("link "+verb, flag.ExitOnError)
	c := consoleOption(fs, copyLinkFlagConsole)
	fs.Usage = flagUsage(fs, "")
	return fs, c
}

// linkNoArgs parses a verb that takes flags only.
func linkNoArgs(fs *flag.FlagSet, args []string) error {
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New(copyLD67)
	}
	return nil
}

// ---- create ------------------------------------------------------------------

type linkCreateOpts struct{ to, name, console string }

func linkCreateArgs(args []string) (linkCreateOpts, error) {
	fs, consoleFlag := linkFlagSet("create")
	to := fs.String("to", "", copyLinkFlagTo)
	name := fs.String("name", "", copyLinkFlagName)
	if err := linkNoArgs(fs, args); err != nil {
		return linkCreateOpts{}, err
	}
	o := linkCreateOpts{to: strings.TrimSpace(*to), name: strings.TrimSpace(*name), console: *consoleFlag}
	if o.to == "" {
		return o, errors.New(copyLD67)
	}
	return o, nil
}

func runLinkCreate(args []string) {
	o, err := linkCreateArgs(args)
	if err != nil {
		log.Fatal(err)
	}
	sess := linkSession("link", o.console)
	if err := linkCreate(context.Background(), sess, o.to, o.name, stdout); err != nil {
		linkRefused(err)
	}
}

// linkCreate asks the home console to start a link to the console at to,
// prints the approval link and code, and waits until the home console has
// saved the link (or reports how the request ended). The home console
// polls the serving console itself; this only reads GET /api/cli/link.
func linkCreate(ctx context.Context, sess *apiSession, to, name string, out io.Writer) error {
	started, err := sess.homeLinkStart(ctx, to, name)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, fillLinkCopy(copyLD52, "verification_uri", started.VerificationURI))
	fmt.Fprintln(out, fillLinkCopy(copyLD53, "user_code", started.UserCode))
	fmt.Fprintln(out, copyLD54)
	deadline := time.Now().Add(linkCreateWaitFor)
	for {
		if !time.Now().Before(deadline) {
			return errors.New(copyLinkCreateTimedOut)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(linkCreatePollEvery):
		}
		l, status, err := sess.homeLinkStatus(ctx)
		switch {
		case err != nil && linkWaitTemporary(status, err):
			// A hiccup is not a failed link: the person may be
			// approving right now.
			continue
		case err != nil:
			return err
		case l.Linked:
			fmt.Fprintln(out, fillLinkCopy(copyLD55, "account", l.Account, "console", l.Console))
			return nil
		case l.Start == nil:
			return errors.New(copyLinkCreateLost)
		case l.Start.Status == "failed":
			if l.Start.Error == "" {
				return errors.New(copyLinkCreateLost)
			}
			return errors.New(l.Start.Error)
		}
	}
}

// ---- status ------------------------------------------------------------------

func runLinkStatus(args []string) {
	fs, consoleFlag := linkFlagSet("status")
	if err := linkNoArgs(fs, args); err != nil {
		log.Fatal(err)
	}
	sess := linkSession("link", *consoleFlag)
	if err := linkStatus(context.Background(), sess, stdout); err != nil {
		linkRefused(err)
	}
}

// linkStatus prints the link, the box that dials it and its state, and
// each published app with its URL.
func linkStatus(ctx context.Context, sess *apiSession, out io.Writer) error {
	l, _, err := sess.homeLinkStatus(ctx)
	if err != nil {
		return err
	}
	if !l.Linked {
		fmt.Fprintln(out, copyLD61)
		if l.Start != nil {
			switch {
			case l.Start.Status == "pending":
				fmt.Fprintln(out, copyLinkStatusRequestPending)
			case l.Start.Error != "":
				fmt.Fprintln(out, l.Start.Error)
			}
		}
		return nil
	}
	line := copyLD56
	if l.Name == "" {
		// The serving console could not be asked for the home's name:
		// the line without it, never an empty name.
		line = copyLinkStatusNoHome
	}
	fmt.Fprintln(out, fillLinkCopy(line, "account", l.Account, "console", l.Console, "home", l.Name))
	if l.ServingError != "" {
		fmt.Fprintln(out, l.ServingError)
	}
	if l.Revocation == "pending" {
		fmt.Fprintln(out, fillLinkCopy(copyLinkStatusUnlinkPending, "console", l.Console))
	}
	if l.KeyRevocation == "pending" {
		fmt.Fprintln(out, fillLinkCopy(copyLinkStatusRotateUnconfirmed, "console", l.Console))
	}
	if l.Box == "" {
		fmt.Fprintln(out, copyLD58)
	} else {
		state := l.State
		switch l.State {
		case "connected":
			state = copyLD57Connected
		case "reconnecting":
			state = copyLD57Reconnecting
		case "":
			state = copyLD57NotConnected
		}
		fmt.Fprintln(out, fillLinkCopy(copyLD57, "state", state, "label", l.Box))
	}
	if len(l.Apps) == 0 {
		fmt.Fprintln(out, copyLD60)
		return nil
	}
	w := newTable(out)
	fmt.Fprintln(w, linkTableHeader(copyLD59))
	for _, a := range l.Apps {
		fmt.Fprintf(w, "%s\t%s\t%s\n", a.App, linkFrom(a), linkCell(a.URL))
	}
	return w.Flush()
}

// linkTableHeader turns a deck header, columns two spaces apart (a column
// name may hold one space), into tabwriter cells.
func linkTableHeader(h string) string {
	return strings.Join(strings.Split(h, "  "), "\t")
}

// linkCell is s, or "-" (fleets ls's blank) when s is empty.
func linkCell(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// linkFrom is a published app's FROM cell: its home account and app.
func linkFrom(a apiHomeLinkApp) string {
	if a.HomeAccount == "" && a.HomeApp == "" {
		return "-"
	}
	return a.HomeAccount + "/" + a.HomeApp
}

// ---- publish -----------------------------------------------------------------

type linkPublishOpts struct{ app, account, name, console string }

func linkPublishArgs(args []string) (linkPublishOpts, error) {
	fs, consoleFlag := linkFlagSet("publish")
	account := fs.String("account", "", copyLinkFlagAccount)
	name := fs.String("name", "", copyLinkFlagPublishName)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return linkPublishOpts{}, err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return linkPublishOpts{}, errors.New(copyLD67)
	}
	return linkPublishOpts{app: strings.TrimSpace(pos[0]), account: strings.TrimSpace(*account),
		name: strings.TrimSpace(*name), console: *consoleFlag}, nil
}

func runLinkPublish(args []string) {
	o, err := linkPublishArgs(args)
	if err != nil {
		log.Fatal(err)
	}
	sess := linkSession("link", o.console)
	if err := linkPublish(context.Background(), sess, o.app, o.account, o.name, stdout); err != nil {
		linkRefused(err)
	}
}

// linkPublish publishes a home app through the link and prints its public
// URL. An empty account or name leaves the choice to the home console.
func linkPublish(ctx context.Context, sess *apiSession, app, account, name string, out io.Writer) error {
	p, err := sess.homeLinkPublish(ctx, account, app, name)
	if err != nil {
		return err
	}
	if p.App == "" {
		p.App = app
	}
	if p.URL == "" {
		fmt.Fprintln(out, fillLinkCopy(copyLinkPublishedNoURL, "app", p.App))
		return nil
	}
	fmt.Fprintln(out, fillLinkCopy(copyLD62, "app", p.App, "url", p.URL))
	return nil
}

// ---- unpublish ---------------------------------------------------------------

func runLinkUnpublish(args []string) {
	fs, consoleFlag := linkFlagSet("unpublish")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		log.Fatal(err)
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		log.Fatal(copyLD67)
	}
	sess := linkSession("link", *consoleFlag)
	if err := linkUnpublish(context.Background(), sess, strings.TrimSpace(pos[0]), stdout); err != nil {
		linkRefused(err)
	}
}

// linkUnpublish takes a published app off the serving console.
func linkUnpublish(ctx context.Context, sess *apiSession, name string, out io.Writer) error {
	p, err := sess.homeLinkUnpublish(ctx, name)
	if err != nil {
		return err
	}
	if p.App == "" {
		p.App = name
	}
	if p.URL == "" {
		fmt.Fprintln(out, fillLinkCopy(copyLinkUnpublishedNoURL, "app", p.App))
		return nil
	}
	fmt.Fprintln(out, fillLinkCopy(copyLD63, "app", p.App, "url", p.URL))
	return nil
}

// ---- rotate ------------------------------------------------------------------

func runLinkRotate(args []string) {
	fs, consoleFlag := linkFlagSet("rotate")
	if err := linkNoArgs(fs, args); err != nil {
		log.Fatal(err)
	}
	sess := linkSession("link", *consoleFlag)
	if err := linkRotate(context.Background(), sess, stdout); err != nil {
		linkRefused(err)
	}
}

// linkRotate replaces the link's credential, on the serving console and
// then at home. LD-C64 says the old key no longer works; while the serving
// console's hub may still accept it, the pending line says that instead.
func linkRotate(ctx context.Context, sess *apiSession, out io.Writer) error {
	r, err := sess.homeLinkRotate(ctx)
	if err != nil {
		return err
	}
	if r.Revocation == "pending" {
		fmt.Fprintln(out, fillLinkCopy(copyLinkRotatePending, "console", r.Console))
		return nil
	}
	fmt.Fprintln(out, copyLD64)
	return nil
}

// ---- remove ------------------------------------------------------------------

func runLinkRemove(args []string) {
	fs, consoleFlag := linkFlagSet("remove")
	local := fs.Bool("local", false, copyLinkFlagLocal)
	if err := linkNoArgs(fs, args); err != nil {
		log.Fatal(err)
	}
	sess := linkSession("link", *consoleFlag)
	if err := linkRemove(context.Background(), sess, *local, stdout); err != nil {
		linkRefused(err)
	}
}

// linkRemove unlinks: on the serving console and then here, or (local)
// here only. A 202 is not a failure: the serving console has unlinked and
// not yet cut the connection, the home keeps the link, and running remove
// again finishes it. Its message is printed and the verb succeeds.
func linkRemove(ctx context.Context, sess *apiSession, local bool, out io.Writer) error {
	r, err := sess.homeLinkRemove(ctx, local)
	if err != nil {
		return err
	}
	switch {
	case r.Pending && r.Message != "":
		fmt.Fprintln(out, r.Message)
	case r.Pending:
		fmt.Fprintln(out, copyLinkRemovePending)
	case local || r.Local:
		fmt.Fprintln(out, copyLD66)
	default:
		fmt.Fprintln(out, fillLinkCopy(copyLD65, "account", r.Account, "console", r.Console))
	}
	return nil
}

// ---- links ls ----------------------------------------------------------------

func runLinksList(args []string) {
	fs := flag.NewFlagSet("links ls", flag.ExitOnError)
	acctRaw := fs.String("account", "", copyLinksFlagAccount)
	acctIDRaw := fs.String("account-id", "", copyLinksFlagAccountID)
	consoleFlag := consoleOption(fs, copyLinksFlagConsole)
	fs.Usage = flagUsage(fs, "")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		log.Fatal(err)
	}
	if len(pos) != 0 {
		log.Fatal(copyLD68)
	}
	sess := linkSession("links", *consoleFlag)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	if err := linksList(context.Background(), sess, acct, stdout, time.Now()); err != nil {
		linkRefused(err)
	}
}

// linksList prints an account's linked deployments, one row per published
// app (one row with dashes for a deployment that publishes none).
func linksList(ctx context.Context, sess *apiSession, acct apiAcct, out io.Writer, now time.Time) error {
	links, err := sess.listLinks(ctx, acct)
	if err != nil {
		return err
	}
	if len(links) == 0 {
		fmt.Fprintln(out, copyLD33)
		return nil
	}
	w := newTable(out)
	fmt.Fprintln(w, linkTableHeader(copyLD32))
	for _, l := range links {
		reachable := copyLinksUnknown
		switch {
		case l.Removing && l.Revocation == "pending":
			reachable = copyLinksRemovingPending
		case l.Removing && l.Revocation == "unknown":
			reachable = copyLinksRemovingUnknown
		case l.Removing:
			reachable = copyLinksRemoving
		case l.Reachable == nil:
		case *l.Reachable:
			reachable = copyLinksYes
		default:
			reachable = copyLinksNo
		}
		seen := "-"
		if l.LastSeen != nil {
			seen = fillLinkCopy(copyLinksAgo, "ago", fmtDur(max(now.Sub(*l.LastSeen), 0)))
		}
		if len(l.Apps) == 0 {
			fmt.Fprintf(w, "%s\t%s\t%s\t-\t-\n", l.Name, reachable, seen)
			continue
		}
		for _, a := range l.Apps {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", l.Name, reachable, seen, a.App, linkCell(a.URL))
		}
	}
	return w.Flush()
}
