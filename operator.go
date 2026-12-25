package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/carlosframework/platform/internal/clireg"
)

// carlos operator: people, accounts and activity across the platform, from
// the doors under /api/cli/operator/ (internal/console/apioperator.go). For
// fleet operators and the moderator credential. The commands that stop or
// restore something are in operator_act.go.

const operatorDoor = "/api/cli/operator/"

// operatorAnswerLimit is the most an answer may hold: a person in many
// accounts lists every app of each.
const operatorAnswerLimit = 16 << 20

var operatorCopy = map[string]string{
	"usage.desc":          "look up people, accounts and activity, and stop abuse",
	"cmd.people":          "list people, newest first",
	"cmd.person":          "one person: their accounts, and the apps in them",
	"cmd.account":         "one account: its members, plan and apps",
	"cmd.activity":        "what people did, newest first",
	"flag.search":         "only addresses containing this text",
	"flag.domain":         "only addresses at this domain, such as example.com",
	"flag.since_people":   "only people who joined in this time, such as 7d or 24h",
	"flag.since_activity": "only activity in this time, such as 7d or 24h",
	"flag.who":            "only what this address did",
	"flag.account":        "only this account, by its id",
	"flag.kind":           "only one kind: deploys, signins, accounts or other",
	"flag.after":          "carry on from the end of the last page",
	"flag.json":           "print the console’s answer as JSON",
	"people.none":         "No one matches",
	"people.one":          "1 person",
	"people.many":         "%d people",
	"people.page":         "%d of %d people",
	"next":                "Next page: %s",
	"columns.people":      "ADDRESS\tJOINED\tLAST SEEN\tACCOUNTS\tAPPS",
	"columns.accounts":    "ACCOUNT\tNAME\tROLE\tPLAN\tAPPS",
	"columns.members":     "ADDRESS\tROLE\tADDED\tLAST SEEN",
	"columns.apps":        "ACCOUNT\tAPP\tWEB ADDRESS\tCREATED\tLAST DEPLOY",
	"columns.activity":    "WHEN\tWHO\tACCOUNT\tAPP\tWHAT",
	"heading.accounts":    "Accounts",
	"heading.members":     "Members",
	"heading.apps":        "Apps",
	"label.joined":        "Joined",
	"label.seen":          "Last seen",
	"label.created":       "Created",
	"label.plan":          "Plan",
	"deleted":             "deleted",
	"none.accounts":       "No accounts",
	"none.members":        "No members",
	"none.apps":           "No apps",
	"none.activity":       "No activity matches",
	"never.seen":          "not yet",
	"never.deployed":      "never",
	"note.addresses":      "Web addresses are the platform’s own. Custom domains aren’t listed.",
	"err.refused":         "not found. this needs a platform operator, or a moderator credential, and a console that has these commands",
	"err.since":           "--since takes a time such as 7d, 24h or 90m",
	"cred.scope":          "the whole platform: reads, and stops abuse within its limits",
	"cred.column":         "EXPIRES",
	"mint.expires":        "Expires on %s. Rotate it before then for another 90 days.",

	"stop.account":        "Suspending account {target}. This is action {id}.",
	"stop.person":         "Suspending {target}. This is action {id}.",
	"stop.app":            "Taking {target} offline. This is action {id}.",
	"stop.undo":           "To restore it: {command}",
	"wait":                "Checking that it has taken effect. This can take up to 90 seconds.",
	"done.stop.hosts":     "Done. {hosts} are offline.",
	"done.stop.host":      "Done. 1 web address is offline.",
	"done.stop.none":      "Done. There were no web addresses to check.",
	"done.stop.person":    "Done. They’re signed out everywhere and can’t sign in again.",
	"late":                "not everything has changed after 90 seconds. the console will keep trying. to check again: carlos operator actions {id}",
	"interrupted":         "stopped waiting. the console will carry on. to check: carlos operator actions {id}",
	"restore.start":       "Restoring {target}. This undoes action {id}.",
	"done.restore.hosts":  "Done. {hosts} are online.",
	"done.restore.host":   "Done. 1 web address is online.",
	"done.restore.none":   "Done. There were no web addresses to check.",
	"done.restore.person": "Done. They can sign in again.",
	"kept":                "Still offline, because of another suspension or the account’s plan:",
	"more.hosts":          "Only the first {checked} web addresses were checked. There are {more} more.",
	"subscription":        "This account has a subscription and is still being charged. Cancel or refund it yourself if you need to.",
	"elsewhere.linked":    "Part of this runs on {name}, a linked deployment. Its web addresses are offline, but it’s still running there.",
	"elsewhere.fleet":     "Part of this runs on {name}, the customer’s own fleet. Its web addresses are offline, but it’s still running there.",
	"only":                "These accounts have no other members, and their apps are still running:",
	"only.next":           "To suspend one: carlos operator suspend account <id> --reason \"...\"",
	"creds":               "They created these credentials, which still work:",
	"notice.held":         "The owner hasn’t been emailed. To email them: {command}",
	"notice.none":         "There’s no owner to email.",
	"notice.sent":         "The owner will be emailed now.",
	"notice.dropped":      "The owner won’t be emailed.",
	"columns.actions":     "ACTION\tWHEN\tTARGET\tBY\tSTATE\tOWNER EMAIL\tREASON",
	"columns.pending":     "WHAT\tSTATE\tBOX",
	"columns.creds":       "ACCOUNT\tCREDENTIAL",
	"none.actions":        "Nothing has been suspended or taken offline",
	"none.open":           "Nothing is suspended or taken offline now",
	"target.account":      "account {account}",
	"target.person":       "{address}",
	"target.app":          "app {account}/{app}",
	"state.stopped":       "active",
	"state.restored":      "restored {ago}",
	"by.agent":            "{address} (agent)",
	"part.apps":           "web addresses",
	"part.email":          "email",
	"part.push":           "push notifications",
	"part.storage":        "file storage",
	"part.waiting":        "not done yet",
	"part.failed":         "failed, trying again",
	"host.answering":      "still online",
	"host.off":            "still offline",
	"host.unknown":        "no answer",
	"mail.held":           "held",
	"mail.queued":         "sending",
	"mail.sent":           "sent",
	"mail.dropped":        "not sent",
	"mail.failed":         "failed",
	"mail.none":           "no owner",
	"label.when":          "When",
	"label.by":            "By",
	"label.state":         "State",
	"label.reason":        "Reason",
	"label.evidence":      "Evidence",
	"label.undone_by":     "Restored by",
	"label.undone_reason": "Why restored",
	"label.notice":        "Owner email",
	"label.ops_email":     "Email to operators",
	"cmd.suspend_account": "take an account offline and stop changes to it. nothing is deleted",
	"cmd.suspend_person":  "sign a person out and stop them signing in. their accounts keep running",
	"cmd.takedown":        "take one app offline and stop changes to it. nothing is deleted",
	"cmd.restore":         "undo a suspension or a takedown, by its action number",
	"cmd.actions":         "list suspensions and takedowns, newest first, or show one",
	"cmd.notice":          "send or drop an email to the owner that was held",
	"flag.reason":         "why. only operators see it",
	"flag.evidence":       "what you saw, where and when. an agent must give this",
	"flag.hold":           "don’t email the owner yet",
	"flag.open":           "only what is still suspended or offline",
	"err.reason":          "say why with --reason",
	"err.target":          "name the account and the app, such as bcd/shop",
	"err.undone":          "that action was already restored",
	"err.notice_do":       "use send or drop",
	"err.lost":            "the console didn’t answer, so this may or may not have happened. to check: carlos operator actions",
}

func operatorCommand() *clireg.Node {
	const op = clireg.Operator
	return noHint(&clireg.Node{
		Name:     "operator",
		Audience: op,
		Children: []*clireg.Node{
			rawErr("people", op, runOperatorPeople),
			rawErr("person", op, runOperatorPerson),
			rawErr("account", op, runOperatorAccount),
			rawErr("activity", op, runOperatorActivity),
			{Name: "suspend", Audience: op, Children: []*clireg.Node{
				rawErr("account", op, runOperatorSuspendAccount),
				rawErr("person", op, runOperatorSuspendPerson),
			}, FallbackErr: operatorFallback},
			rawErr("takedown", op, runOperatorTakedown),
			rawErr("restore", op, runOperatorRestore),
			rawErr("actions", op, runOperatorActions),
			rawErr("notice", op, runOperatorNotice),
		},
		FallbackErr: operatorFallback,
	})
}

func operatorFallback(args, consumed []string) error {
	operatorUsage(os.Stderr)
	return exitCode(2)
}

func operatorUsage(w io.Writer) {
	cp := operatorCopy
	fmt.Fprintf(w, `usage: carlos operator <people|person|account|activity|suspend|takedown|restore|actions|notice> [flags]

  people [--search <text>] [--domain <domain>] [--since 7d] [--after <page>] [--json]
            %s
  person <address> [--json]
            %s
  account <id> [--json]
            %s
  activity [--who <address>] [--account <id>] [--kind <kind>] [--since 24h] [--after <page>] [--json]
            %s

  suspend account <id> --reason <text> [--evidence <text>] [--hold-notice] [--json]
            %s
  suspend person <address> --reason <text> [--evidence <text>] [--hold-notice] [--json]
            %s
  takedown <id>/<app> --reason <text> [--evidence <text>] [--hold-notice] [--json]
            %s
  restore <action> --reason <text> [--json]
            %s
  actions [<action>] [--open] [--after <page>] [--json]
            %s
  notice <action> send|drop [--json]
            %s
`, cp["cmd.people"], cp["cmd.person"], cp["cmd.account"], cp["cmd.activity"], cp["cmd.suspend_account"], cp["cmd.suspend_person"],
		cp["cmd.takedown"], cp["cmd.restore"], cp["cmd.actions"], cp["cmd.notice"])
}

// The doors' answers, the fields these commands print.

type operatorApp struct {
	Created    time.Time `json:"created"`
	LastDeploy time.Time `json:"last_deploy"`
	Untrusted  struct {
		App     string `json:"app"`
		Address string `json:"address"`
	} `json:"untrusted"`
}

type operatorName struct {
	Name string `json:"name"`
}

type operatorAddress struct {
	Address string `json:"address"`
}

type operatorPersonRow struct {
	Joined      time.Time       `json:"joined"`
	LastSeen    time.Time       `json:"last_seen"`
	Accounts    int             `json:"accounts"`
	AppsCreated int             `json:"apps_created"`
	Untrusted   operatorAddress `json:"untrusted"`
}

type operatorPeople struct {
	Total  int                 `json:"total"`
	Next   string              `json:"next"`
	People []operatorPersonRow `json:"people"`
}

type operatorPerson struct {
	Joined   time.Time `json:"joined"`
	LastSeen time.Time `json:"last_seen"`
	Accounts []struct {
		Account   string        `json:"account"`
		Role      string        `json:"role"`
		Plan      string        `json:"plan"`
		Apps      []operatorApp `json:"apps"`
		Untrusted operatorName  `json:"untrusted"`
	} `json:"accounts"`
	Untrusted operatorAddress `json:"untrusted"`
}

type operatorAccount struct {
	Account string    `json:"account"`
	Created time.Time `json:"created"`
	Deleted bool      `json:"deleted"`
	Plan    string    `json:"plan"`
	Members []struct {
		Role      string          `json:"role"`
		Added     time.Time       `json:"added"`
		LastSeen  time.Time       `json:"last_seen"`
		Untrusted operatorAddress `json:"untrusted"`
	} `json:"members"`
	Apps      []operatorApp `json:"apps"`
	Untrusted operatorName  `json:"untrusted"`
}

type operatorActivity struct {
	Next    string `json:"next"`
	Entries []struct {
		At        time.Time `json:"at"`
		Account   string    `json:"account"`
		Action    string    `json:"action"`
		Untrusted struct {
			Who    string `json:"who"`
			App    string `json:"app"`
			Detail string `json:"detail"`
		} `json:"untrusted"`
	} `json:"entries"`
}

// operatorCall is one command's parsed flags.
type operatorCall struct {
	name    string
	fs      *flag.FlagSet
	console *string
	json    *bool
}

func newOperatorCall(name, usage string) operatorCall {
	fs := flag.NewFlagSet("operator "+name, flag.ContinueOnError)
	c := operatorCall{name: name, fs: fs,
		console: consoleOption(fs, "console origin (default: the only logged-in one)"),
		json:    fs.Bool("json", false, operatorCopy["flag.json"])}
	fs.Usage = flagUsage(fs, "carlos operator "+usage)
	return c
}

// parse reads args and wants exactly the arguments want counts, none empty.
// help is true when -h printed the usage.
func (c operatorCall) parse(args []string, want int) (pos []string, help bool, err error) {
	return c.parseUpTo(args, want, want)
}

// parseUpTo is parse for between least and most arguments.
func (c operatorCall) parseUpTo(args []string, least, most int) (pos []string, help bool, err error) {
	pos, err = parseInterspersed(c.fs, args)
	if errors.Is(err, flag.ErrHelp) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	if len(pos) < least || len(pos) > most || slices.ContainsFunc(pos, func(p string) bool { return strings.TrimSpace(p) == "" }) {
		c.fs.Usage()
		return nil, false, exitCode(2)
	}
	return pos, false, nil
}

// session is the console the command talks to.
func (c operatorCall) session() (*apiSession, error) {
	sess, err := resolveMode(*c.console)
	if err == nil && sess == nil {
		err = errors.New(fillLinkCopy(copyLinkDirectMode, "verb", "operator "+c.name))
	}
	return sess, err
}

// operatorRefusal is the error for an answer that is not JSON with the
// status wanted: the gate's bare 404 says what is needed.
func operatorRefusal(status int, body []byte, want int) error {
	switch {
	case status == http.StatusNotFound && !json.Valid(body):
		return errors.New(operatorCopy["err.refused"])
	case status != want:
		return incidentsRefusal(status, body)
	case !json.Valid(body):
		return fmt.Errorf("unexpected response (status %d)", status)
	}
	return nil
}

// ask gets the door's answer into v, or prints it whole for --json, when
// done is true.
func (c operatorCall) ask(path string, q url.Values, v any) (done bool, err error) {
	sess, err := c.session()
	if err != nil {
		return false, err
	}
	path = operatorDoor + path
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	status, body, err := sess.getJSONLimit(context.Background(), path, operatorAnswerLimit)
	if err != nil {
		return false, err
	}
	if err := operatorRefusal(status, body, http.StatusOK); err != nil {
		return false, err
	}
	if *c.json {
		stdout.Write(incidentsJSON(body))
		fmt.Fprintln(stdout)
		return true, nil
	}
	if err := json.Unmarshal(body, v); err != nil {
		return false, fmt.Errorf("unreadable response: %w", err)
	}
	printUsing(stdout, sess)
	return false, nil
}

// next prints the command for the page after this one: what was typed, with
// the new --after.
func (c operatorCall) next(after string) {
	if after == "" {
		return
	}
	cmd := "carlos operator " + c.name
	c.fs.Visit(func(f *flag.Flag) {
		if f.Name == "after" || f.Name == "json" {
			return
		}
		cmd += " --" + f.Name
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !b.IsBoolFlag() {
			cmd += " " + shellQuote(f.Value.String())
		}
	})
	fmt.Fprintf(stdout, "\n"+operatorCopy["next"]+"\n", cmd+" --after "+shellQuote(customerText(after)))
}

var sinceForm = regexp.MustCompile(`^([0-9]{1,5})([dhm])$`)

// parseSince is the time raw (7d, 24h, 90m) before now.
func parseSince(raw string, now time.Time) (time.Time, error) {
	m := sinceForm.FindStringSubmatch(raw)
	if m == nil {
		return time.Time{}, errors.New(operatorCopy["err.since"])
	}
	n, _ := strconv.Atoi(m[1]) // five digits
	if n == 0 {
		return time.Time{}, errors.New(operatorCopy["err.since"])
	}
	unit := map[string]time.Duration{"d": 24 * time.Hour, "h": time.Hour, "m": time.Minute}[m[2]]
	return now.Add(-time.Duration(n) * unit), nil
}

// operatorQuery is the flags that were given, as the door names them.
func operatorQuery(since string, given map[string]string) (url.Values, error) {
	q := url.Values{}
	for k, v := range given {
		if v != "" {
			q.Set(k, v)
		}
	}
	if since != "" {
		at, err := parseSince(since, time.Now())
		if err != nil {
			return nil, err
		}
		// Before 1970 is everything; the doors take no such time.
		q.Set("since", strconv.FormatInt(max(at.Unix(), 1), 10))
	}
	return q, nil
}

// customerText is text a customer chose, safe to print and still legible:
// every rune that is not printable is written as a \\u escape, so it can
// neither steer the terminal nor hide.
func customerText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsPrint(r) {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, "\\u%04x", r)
		}
	}
	return b.String()
}

func operatorAgo(t time.Time, never string) string {
	if t.IsZero() {
		return never
	}
	return incidentAge(time.Since(t)) + " ago"
}

func operatorTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

// operatorTable prints rows under the columns named by key.
func operatorTable(w io.Writer, key string, rows [][]string) {
	t := newTable(w)
	fmt.Fprintln(t, operatorCopy["columns."+key])
	for _, r := range rows {
		fmt.Fprintln(t, strings.Join(r, "\t"))
	}
	t.Flush()
}

func operatorHeading(w io.Writer, key string) {
	fmt.Fprintf(w, "\n%s\n", colorFor(w).head(operatorCopy[key]))
}

func operatorPeopleHeading(v operatorPeople) string {
	switch {
	case v.Total == 0:
		return operatorCopy["people.none"]
	case len(v.People) < v.Total:
		return fmt.Sprintf(operatorCopy["people.page"], len(v.People), v.Total)
	case v.Total == 1:
		return operatorCopy["people.one"]
	}
	return fmt.Sprintf(operatorCopy["people.many"], v.Total)
}

// runOperatorPeople is `carlos operator people`.
func runOperatorPeople(args []string) error {
	c := newOperatorCall("people", "people [--search <text>] [--domain <domain>] [--since 7d]")
	search := c.fs.String("search", "", operatorCopy["flag.search"])
	domain := c.fs.String("domain", "", operatorCopy["flag.domain"])
	since := c.fs.String("since", "", operatorCopy["flag.since_people"])
	after := c.fs.String("after", "", operatorCopy["flag.after"])
	if _, help, err := c.parse(args, 0); help || err != nil {
		return err
	}
	q, err := operatorQuery(*since, map[string]string{"q": *search, "domain": *domain, "after": *after})
	if err != nil {
		return err
	}
	var v operatorPeople
	if done, err := c.ask("people", q, &v); done || err != nil {
		return err
	}
	fmt.Fprintln(stdout, colorFor(stdout).head(operatorPeopleHeading(v)))
	if len(v.People) == 0 {
		return nil
	}
	var rows [][]string
	for _, p := range v.People {
		rows = append(rows, []string{customerText(p.Untrusted.Address), operatorAgo(p.Joined, ""),
			operatorAgo(p.LastSeen, operatorCopy["never.seen"]), strconv.Itoa(p.Accounts), strconv.Itoa(p.AppsCreated)})
	}
	operatorTable(stdout, "people", rows)
	c.next(v.Next)
	return nil
}

// operatorAppRow is one app under the apps columns.
func operatorAppRow(account string, a operatorApp) []string {
	return []string{customerText(account), customerText(a.Untrusted.App), customerText(a.Untrusted.Address),
		operatorAgo(a.Created, ""), operatorAgo(a.LastDeploy, operatorCopy["never.deployed"])}
}

func printOperatorApps(w io.Writer, rows [][]string) {
	operatorHeading(w, "heading.apps")
	if len(rows) == 0 {
		fmt.Fprintln(w, operatorCopy["none.apps"])
		return
	}
	operatorTable(w, "apps", rows)
	fmt.Fprintf(w, "\n%s\n", colorFor(w).muted(operatorCopy["note.addresses"]))
}

// runOperatorPerson is `carlos operator person`.
func runOperatorPerson(args []string) error {
	c := newOperatorCall("person", "person <address> [--json]")
	pos, help, err := c.parse(args, 1)
	if help || err != nil {
		return err
	}
	var v operatorPerson
	if done, err := c.ask("people/"+url.PathEscape(pos[0]), nil, &v); done || err != nil {
		return err
	}
	w, cp := stdout, operatorCopy
	seen := cp["never.seen"]
	if !v.LastSeen.IsZero() {
		seen = operatorTime(v.LastSeen)
	}
	fmt.Fprintln(w, colorFor(w).head(customerText(v.Untrusted.Address)))
	t := newTable(w)
	t.pal.on = false
	fmt.Fprintf(t, "%s\t%s\n%s\t%s\n", cp["label.joined"], operatorTime(v.Joined), cp["label.seen"], seen)
	t.Flush()
	operatorHeading(w, "heading.accounts")
	if len(v.Accounts) == 0 {
		fmt.Fprintln(w, cp["none.accounts"])
		return nil
	}
	var accounts, apps [][]string
	for _, a := range v.Accounts {
		accounts = append(accounts, []string{customerText(a.Account), customerText(a.Untrusted.Name), customerText(a.Role), customerText(a.Plan), strconv.Itoa(len(a.Apps))})
		for _, app := range a.Apps {
			apps = append(apps, operatorAppRow(a.Account, app))
		}
	}
	operatorTable(w, "accounts", accounts)
	printOperatorApps(w, apps)
	return nil
}

// runOperatorAccount is `carlos operator account`.
func runOperatorAccount(args []string) error {
	c := newOperatorCall("account", "account <id> [--json]")
	pos, help, err := c.parse(args, 1)
	if help || err != nil {
		return err
	}
	var v operatorAccount
	if done, err := c.ask("accounts/"+url.PathEscape(pos[0]), nil, &v); done || err != nil {
		return err
	}
	w, cp := stdout, operatorCopy
	title := colorFor(w).head(customerText(v.Untrusted.Name)) + " " + customerText(v.Account)
	if v.Deleted {
		title += " " + colorFor(w).warn(cp["deleted"])
	}
	fmt.Fprintln(w, title)
	t := newTable(w)
	t.pal.on = false
	fmt.Fprintf(t, "%s\t%s\n", cp["label.created"], operatorTime(v.Created))
	if v.Plan != "" {
		fmt.Fprintf(t, "%s\t%s\n", cp["label.plan"], customerText(v.Plan))
	}
	t.Flush()
	operatorHeading(w, "heading.members")
	if len(v.Members) == 0 {
		fmt.Fprintln(w, cp["none.members"])
	} else {
		var rows [][]string
		for _, m := range v.Members {
			rows = append(rows, []string{customerText(m.Untrusted.Address), customerText(m.Role), operatorAgo(m.Added, ""), operatorAgo(m.LastSeen, cp["never.seen"])})
		}
		operatorTable(w, "members", rows)
	}
	var apps [][]string
	for _, app := range v.Apps {
		apps = append(apps, operatorAppRow(v.Account, app))
	}
	printOperatorApps(w, apps)
	return nil
}

// runOperatorActivity is `carlos operator activity`.
func runOperatorActivity(args []string) error {
	c := newOperatorCall("activity", "activity [--who <address>] [--account <id>] [--kind <kind>] [--since 24h]")
	who := c.fs.String("who", "", operatorCopy["flag.who"])
	account := c.fs.String("account", "", operatorCopy["flag.account"])
	kind := c.fs.String("kind", "", operatorCopy["flag.kind"])
	since := c.fs.String("since", "", operatorCopy["flag.since_activity"])
	after := c.fs.String("after", "", operatorCopy["flag.after"])
	if _, help, err := c.parse(args, 0); help || err != nil {
		return err
	}
	q, err := operatorQuery(*since, map[string]string{"who": *who, "account": *account, "kind": *kind, "after": *after})
	if err != nil {
		return err
	}
	var v operatorActivity
	if done, err := c.ask("activity", q, &v); done || err != nil {
		return err
	}
	if len(v.Entries) == 0 {
		fmt.Fprintln(stdout, operatorCopy["none.activity"])
	} else {
		var rows [][]string
		for _, e := range v.Entries {
			what := e.Untrusted.Detail
			if what == "" {
				what = e.Action
			}
			rows = append(rows, []string{operatorTime(e.At), customerText(e.Untrusted.Who), customerText(e.Account), customerText(e.Untrusted.App), customerText(what)})
		}
		operatorTable(stdout, "activity", rows)
	}
	c.next(v.Next)
	return nil
}

// printServiceExpiry says when a new service credential stops working:
// nothing for one that never does (expires "").
func printServiceExpiry(expires string) {
	at, err := time.Parse(time.RFC3339, expires)
	if err != nil {
		return
	}
	fmt.Fprintf(stdout, operatorCopy["mint.expires"]+"\n\n", at.UTC().Format("2006-01-02"))
}
