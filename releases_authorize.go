package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/updatewords"
)

var authorizeInput io.Reader = os.Stdin

// The copy of `carlos releases authorize --all` (#1684, hunt H3-M2 option
// B). Not yet through copy review: the approved records under
// internal/updatewords take a word only once Paul has approved it
// (TestApprovedCopyIsApplied), so these stay here, as channels_digests.go's
// H3-M2 copy does, until then.
const (
	textAuthorizeFlagAll          = "bind promotion records signed before v0.44.2 under the deploy credential grants you name, so v0.44.2+ boxes accept them again. It never authorizes anything new. A dry run unless --yes, which needs --grant. Through a console only"
	textAuthorizeFlagGrant        = "with --all, a key grant (deploy.<name>) whose records to bind; repeat for several. Required with --yes"
	textAuthorizeAllUsage         = "usage: carlos releases authorize --all [--app <a>] [--account <sqid-or-name>] [--grant deploy.<name>]... [--yes]"
	textAuthorizeAllConsoleOnly   = "--all runs through the console. Log in with carlos auth login and run it again. To authorize one version with the root key instead, run carlos releases authorize <app> <version>"
	textAuthorizeAllAmbiguous     = "more than one of your accounts matches %q: name it by its sqid with --account-id"
	textAuthorizeAllBadGrant      = "--grant %q is not a deploy credential's grant: name it as deploy.<name>"
	textAuthorizeAllAppFailed     = "%s: stopped: %v"
	textAuthorizeAllNoApps        = "this console does not list the account's apps: name one with --app"
	textAuthorizeAllNotFound      = "not found: the console may be older than v0.46.0, you may not be a platform operator, or check --account and --app"
	textAuthorizeAllHeader        = "VERSION\tGRANT\tMINTED\tCHANNEL\tAUDIT\tRESULT\tREASON"
	textAuthorizeAllRow           = "%s\t%s\t%s\t%s\t%s\t%s\t%s"
	textAuthorizeAllAuditYes      = "matched"
	textAuthorizeAllAuditNo       = "-"
	textAuthorizeAllYesNeedsGrant = "--yes binds only the grants you name: run the dry run, check its lines, then add --grant deploy.<name> for each grant to bind"
	textAuthorizeAllDetail        = "  %s"
	textAuthorizeAllApp           = "%s:"
	textAuthorizeAllTotals        = "%s: %d to bind, %d bound, %d already bound, %d skipped"
	textAuthorizeAllSkippedBy     = "  skipped, %s: %d"
	textAuthorizeAllDryRun        = "Nothing was signed. To bind, run again with --yes and --grant for each grant you have checked"
	textAuthorizeAllDone          = "Done: %d promotion records bound"
	textAuthorizeAllCheckSkipped  = "Some records were skipped, or an app stopped, for the reasons above, and were left alone. Check them before you authorize any of them one by one"
)

// runReleasesAuthorize is `carlos releases authorize [--app <a>] <version>`
// (also `<app> <version>`, as the spec writes it): show a build's manifest
// and artifact digests, and on "yes" sign a promotion record for them
// (settings spec §4.1). Never automatic: nothing else backfills a record.
//
// With --all it is the bulk bind instead (#1684, runAuthorizeAll), which
// returns its errors. The single-version path below still ends on
// log.Fatal, as it always has.
func runReleasesAuthorize(args []string) error {
	fs := flag.NewFlagSet("releases authorize", flag.ExitOnError)
	app := appFlag(fs, "")
	acctRaw, acctIDRaw, acctOf := accountFlags(fs)
	yes := fs.Bool("yes", false, updatewords.Text("settings.authorize.flag-yes"))
	all := fs.Bool("all", false, textAuthorizeFlagAll)
	var grants multiFlag
	fs.Var(&grants, "grant", textAuthorizeFlagGrant)
	consoleFlag := consoleOption(fs, updatewords.Text("settings.authorize.flag-console"))
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	if *all {
		return runAuthorizeAll(fs.Args(), *app, acctRaw, acctIDRaw, grants, *yes, *consoleFlag)
	}
	if len(grants) > 0 {
		return &exitError{code: 1, err: errors.New(textAuthorizeAllUsage)}
	}
	usage := updatewords.Text("settings.authorize.usage")
	pos := fs.Args()
	if len(pos) == 2 && *app == "" {
		*app, pos = pos[0], pos[1:]
	}
	if len(pos) != 1 {
		log.Fatal(usage)
	}
	version := pos[0]
	show := func(digest string, arts map[string]release.Artifact) bool {
		fmt.Fprintf(stdout, updatewords.Text("settings.authorize.intro")+"\n", *app, version)
		fmt.Fprintf(stdout, updatewords.Text("settings.authorize.manifest-row")+"\n", digest)
		keys := make([]string, 0, len(arts))
		for k := range arts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(stdout, updatewords.Text("settings.authorize.artifact-row")+"\n", k, arts[k].SHA256)
		}
		if *yes {
			return true
		}
		fmt.Fprint(stdout, updatewords.Text("settings.authorize.prompt"))
		line, _ := bufio.NewReader(authorizeInput).ReadString('\n')
		if strings.TrimSpace(line) != "yes" {
			fmt.Fprintln(stdout, updatewords.Text("settings.authorize.aborted"))
			return false
		}
		return true
	}
	done := func(already bool) {
		if already {
			fmt.Fprintf(stdout, updatewords.Text("settings.authorize.already")+"\n", *app, version)
			return
		}
		fmt.Fprintf(stdout, updatewords.Text("settings.authorize.done")+"\n", *app, version)
	}

	ctx := context.Background()
	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess != nil {
		printUsing(stdout, sess)
		acct := resolvedAccount(sess, acctRaw, acctIDRaw)
		*app = resolvedApp(sess, acct, *app, usage)
		plan, err := sess.authorizePlan(ctx, acct, *app, version)
		if err != nil {
			log.Fatal(err)
		}
		if !show(plan.ManifestDigest, plan.Artifacts) {
			return nil
		}
		already, err := sess.authorizeSign(ctx, acct, *app, version, plan.ManifestDigest)
		if err != nil {
			log.Fatal(err)
		}
		done(already)
		return nil
	}
	if *app == "" {
		log.Fatal(usage)
	}
	s, acct := openStore(), acctOf()
	plan, err := release.PlanAuthorize(ctx, s, acct, *app, version)
	if err != nil {
		log.Fatal(err)
	}
	if !show(plan.ManifestDigest, plan.Artifacts) {
		return nil
	}
	already, err := releaseSigner().Authorize(ctx, s, plan, promoteActor())
	if errors.Is(err, release.ErrAuthorizeRootOnly) {
		log.Fatal(updatewords.Text("settings.authorize.root-only"))
	}
	if errors.Is(err, release.ErrAuthorizeChanged) {
		log.Fatalf(updatewords.Text("settings.authorize.changed"), version)
	}
	if err != nil {
		log.Fatal(err)
	}
	done(already)
	return nil
}

// runAuthorizeAll is `carlos releases authorize --all [--app <a>] [--grant
// deploy.<name>]... [--yes]` (#1684, hunt H3-M2 option B): it binds the
// promotion records a console before v0.44.2 signed under a deploy
// credential's key grant that names no account, which v0.44.2+ boxes and
// consoles refuse. Binding re-signs a record's own payload with the root
// key, so the record says what it said before; nothing new is authorized.
// The operator decides what is bound, by naming grants with --grant after
// reading the dry run (Paul's ruling A); the console only narrows that
// (handleAPIUnboundRecords): a deploy credential of this account live at
// the grant's mint, a console deploy grant's lifetime, and its own audit
// row for the promote. That evidence filters; it does not prove the exact
// record. Every other line is listed with its reason and left alone.
//
// Without --yes it is a dry run, and nothing is posted. Without --app it
// covers every app the console lists for the account. It pages until the
// console's cursor runs out, one request a page.
//
// Console mode only: the check that a grant is the account's own deploy
// credential reads the console's credential rows, which the bucket does
// not have. Direct-store mode refuses and points at the console, or at the
// single-version authorize.
//
// It ends with exit status 1 when any line was skipped for a reason other
// than not-requested: an operator has to look at those lines.
func runAuthorizeAll(pos []string, app string, acctRaw, acctIDRaw *string, grants []string, yes bool, console string) error {
	if len(pos) != 0 {
		return &exitError{code: 1, err: errors.New(textAuthorizeAllUsage)}
	}
	// The operator names what is bound, after reading the dry run (Paul's
	// ruling A on #1684): the console's checks narrow it, never decide it.
	// Both refusals come before any request (review round 3, Fable P3-1,
	// P3-4): a grant without deploy. could never bind anything.
	if yes && len(grants) == 0 {
		return &exitError{code: 1, err: errors.New(textAuthorizeAllYesNeedsGrant)}
	}
	for _, g := range grants {
		if name, ok := strings.CutPrefix(g, "deploy."); !ok || name == "" {
			return &exitError{code: 1, err: fmt.Errorf(textAuthorizeAllBadGrant, g)}
		}
	}
	sess, err := resolveMode(console)
	if err != nil {
		return err
	}
	if sess == nil {
		return errors.New(textAuthorizeAllConsoleOnly)
	}
	ctx := context.Background()
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	apps := []string{app}
	if app == "" {
		if apps, acct, err = sess.accountApps(ctx, acct); err != nil {
			return err
		}
	}
	// An app the console refuses (a linked app's door is closed) or that
	// fails mid-way is reported and the rest are still done; the run then
	// exits 1 (review round 3, Astra P2-3). Lines bound before a failure
	// count in the total.
	bound, mustCheck := 0, false
	for _, a := range apps {
		t, err := authorizeAllApp(ctx, sess, acct, a, yes, grants)
		bound += t.counts[unboundResultBound]
		mustCheck = mustCheck || t.mustCheck
		if err != nil {
			fmt.Fprintf(stdout, textAuthorizeAllAppFailed+"\n", a, err)
			mustCheck = true
		}
	}
	if yes {
		fmt.Fprintf(stdout, textAuthorizeAllDone+"\n", bound)
	} else {
		fmt.Fprintln(stdout, textAuthorizeAllDryRun)
	}
	if mustCheck {
		fmt.Fprintln(stdout, textAuthorizeAllCheckSkipped)
		return exitCode(1)
	}
	return nil
}

// The results the console's unbound door gives a line
// (internal/console/apibindrecords.go).
const (
	unboundResultBind    = "bind"
	unboundResultBound   = "bound"
	unboundResultAlready = "already"
	unboundResultSkip    = "skip"
	// unboundNotRequested is the one skip that needs no operator: a grant
	// the --grant flags did not name.
	unboundNotRequested = "not-requested"
)

// errUnboundBudget is the console's write budget refusing a page (30 person
// writes a minute): the page did nothing, so it is asked again after a
// pause, from the same cursor (review round 2, Astra P2-3).
var errUnboundBudget = errors.New("the console's write budget is spent for this minute")

// unboundBudgetWait is the pause before a page the budget refused is asked
// again, and unboundBudgetTries how many times. A variable so tests need not
// wait.
var (
	unboundBudgetWait  = 10 * time.Second
	unboundBudgetTries = 12
)

// unboundPageLimit is the page the CLI asks for. A bind costs the console
// about seven sequential store calls (Fable's count, review round 1), so 25
// lines stay well inside the 30-second client timeout.
const unboundPageLimit = 25

// unboundTotals is one app's tally: lines by result, skips by reason.
type unboundTotals struct {
	counts    map[string]int
	skipped   map[string]int
	mustCheck bool
}

// authorizeAllApp pages one app's unbound records, printing a row a line
// and then the app's totals.
func authorizeAllApp(ctx context.Context, sess *apiSession, acct apiAcct, app string, post bool, grants []string) (unboundTotals, error) {
	t := unboundTotals{counts: map[string]int{}, skipped: map[string]int{}}
	fmt.Fprintf(stdout, textAuthorizeAllApp+"\n", app)
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, textAuthorizeAllHeader)
	after := ""
	for {
		lines, next, err := sess.unboundPage(ctx, acct, app, after, post, grants)
		for try := 1; errors.Is(err, errUnboundBudget) && try < unboundBudgetTries; try++ {
			time.Sleep(unboundBudgetWait)
			lines, next, err = sess.unboundPage(ctx, acct, app, after, post, grants)
		}
		if err != nil {
			tw.Flush()
			return t, err
		}
		for _, l := range lines {
			minted := ""
			if !l.GrantMintedAt.IsZero() {
				minted = l.GrantMintedAt.UTC().Format(time.RFC3339)
			}
			audit := textAuthorizeAllAuditNo
			if l.AuditMatch {
				audit = textAuthorizeAllAuditYes
			}
			fmt.Fprintf(tw, textAuthorizeAllRow+"\n",
				l.Version, l.Grant, minted, l.Channel, audit, l.Result, l.Reason)
			if l.Detail != "" {
				fmt.Fprintf(tw, textAuthorizeAllDetail+"\n", l.Detail)
			}
			t.counts[l.Result]++
			if l.Result == unboundResultSkip {
				t.skipped[l.Reason]++
				if l.Reason != unboundNotRequested {
					t.mustCheck = true
				}
			}
		}
		if next == "" {
			break
		}
		// A cursor that does not move would page forever.
		if next <= after {
			tw.Flush()
			return t, fmt.Errorf("the console's page cursor did not advance past %q", after)
		}
		after = next
	}
	tw.Flush()
	skipped := 0
	reasons := make([]string, 0, len(t.skipped))
	for r, n := range t.skipped {
		skipped += n
		reasons = append(reasons, r)
	}
	fmt.Fprintf(stdout, textAuthorizeAllTotals+"\n", app,
		t.counts[unboundResultBind], t.counts[unboundResultBound], t.counts[unboundResultAlready], skipped)
	sort.Strings(reasons)
	for _, r := range reasons {
		fmt.Fprintf(stdout, textAuthorizeAllSkippedBy+"\n", r, t.skipped[r])
	}
	return t, nil
}

// apiUnboundLine is one line of the console's unbound door.
type apiUnboundLine struct {
	Version       string    `json:"version"`
	Grant         string    `json:"grant"`
	GrantMintedAt time.Time `json:"grant_minted_at"`
	Channel       string    `json:"channel"`
	Result        string    `json:"result"`
	Reason        string    `json:"reason"`
	Detail        string    `json:"detail"`
	AuditMatch    bool      `json:"audit_match"`
}

// unboundPage asks the console's unbound door for one page of app's
// records after the version cursor after: a GET (the dry run) or a POST
// (bind). grants names what is bound, and the POST needs at least one; on
// the GET it filters the dry run. next is "" on the last page.
//
// It lives here rather than in apimode.go beside authorizeSign, whose file
// is at its line cap (.amadan/code-health.tsv).
func (s *apiSession) unboundPage(ctx context.Context, a apiAcct, app, after string, post bool, grants []string) (lines []apiUnboundLine, next string, err error) {
	// A small page: each bound line costs several store calls on the
	// console, and the CLI's console client gives up after 30 seconds
	// (review round 1: Astra P2-1, Fable P2-2).
	q := url.Values{"limit": {strconv.Itoa(unboundPageLimit)}}
	if after != "" {
		q.Set("after", after)
	}
	var status int
	var body []byte
	if post {
		if grants == nil {
			grants = []string{}
		}
		status, body, err = s.postJSON(ctx, apiPath(a, app, queryTail("/releases/unbound", q)), map[string][]string{"grants": grants})
	} else {
		for _, g := range grants {
			q.Add("grant", g)
		}
		status, body, err = s.getJSON(ctx, apiPath(a, app, queryTail("/releases/unbound", q)))
	}
	if err != nil {
		return nil, "", err
	}
	if status == http.StatusNotFound && !hasJSONError(body) {
		return nil, "", errors.New(textAuthorizeAllNotFound)
	}
	if status == http.StatusTooManyRequests {
		return nil, "", errUnboundBudget
	}
	if status != http.StatusOK {
		return nil, "", apiErrorFromBody(status, body)
	}
	var page struct {
		Lines []apiUnboundLine `json:"lines"`
		Next  *string          `json:"next"`
	}
	if err := json.Unmarshal(body, &page); err != nil || page.Next == nil {
		return nil, "", fmt.Errorf("unbound records: unreadable response from %s", s.console)
	}
	return page.Lines, *page.Next, nil
}

func queryTail(tail string, q url.Values) string {
	if enc := q.Encode(); enc != "" {
		return tail + "?" + enc
	}
	return tail
}

// accountApps is every app the console lists for a, from the caller's
// memberships (listAccounts, the GET /api/cli/apps that defaultApp reads),
// and the account it resolved, as an exact sqid for every later request.
// It matches as the console resolves --account (internal/console
// resolve.go): a sqid exactly or a name case-insensitively, and more than
// one account matching is refused, never guessed (review rounds 1 and 2,
// Astra P2-2 and P2-4).
func (s *apiSession) accountApps(ctx context.Context, a apiAcct) ([]string, apiAcct, error) {
	accts, supported, err := s.listAccounts(ctx)
	if err != nil {
		return nil, a, err
	}
	if !supported {
		return nil, a, errors.New(textAuthorizeAllNoApps)
	}
	// No precedence between a sqid and a name, as the console gives none:
	// a name that is also another account's sqid is ambiguous (review
	// round 2, Astra P2-4).
	var hits []int
	for i, e := range accts {
		if e.Sqid == a.Seg || (!a.Exact && strings.EqualFold(e.Name, a.Seg)) {
			hits = append(hits, i)
		}
	}
	switch {
	case len(hits) == 0:
		return nil, a, errors.New(textAuthorizeAllNoApps)
	case len(hits) > 1:
		return nil, a, fmt.Errorf(textAuthorizeAllAmbiguous, a.Seg)
	}
	e := accts[hits[0]]
	if len(e.Apps) == 0 {
		return nil, a, &noAppsError{Account: e.Name}
	}
	return e.Apps, apiAcct{Seg: e.Sqid, Exact: true}, nil
}
