// The `carlos gate` verb family: one shared password in front of an
// instance's hostname, for a static site or a prototype that should not be
// world-readable (spec docs/superpowers/specs/2026-09-07-password-gate-design.md).
// API mode only, like `carlos features` and for the same reason: setting a
// gate is a console-authorized write with an audit row.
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
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/clireg"
)

// errGateOpen is instanceGatePass's answer for a host with no gate left on it.
var errGateOpen = errors.New("no password gate is set on this host")

// gatePassRefused is instanceGatePass's answer when the console will not
// issue a pass at all, as distinct from failing to.
type gatePassRefused struct{ err error }

func (e *gatePassRefused) Error() string { return e.err.Error() }
func (e *gatePassRefused) Unwrap() error { return e.err }

const gateUsage = `usage: carlos gate <set|clear|list> [flags]

  set   -app <a> [-host <h>] [-password <p>]
                  put a password in front of the app's instances (or one host);
                  without -password, one line is read from stdin
  set   -app <a> -signin
                  let only the account's members in, once they sign in
  clear -app <a> [-host <h>]
                  turn the password off
  clear -app <a> -signin
                  turn the sign-in gate off; the app is then open to everyone
                  (owners only)
  list  -app <a>  which hosts have a password or sign-in gate

  -account    <a>       account (sqid or name; default "ops")
  -account-id <id>      account sqid, matched as a sqid ONLY
  -console    <origin>  console to act through (default: the only logged-in one)

Signed-in only (carlos auth login). Visitors to a gated host see a plain
page asking for the password and stay signed in for a week; changing or
clearing the password signs everyone out at once. The box picks the change
up within seconds of the next converge tick.

A sign-in gate needs the app's password gate on for 65 minutes first. A
sign-in lasts 12 hours, and removing a member shuts them out within seconds.
` // copy: cli.usage

// gateCommand is `carlos gate`: set, clear and list, and
// log.Fatal(gateUsage) bare or for any other word.
func gateCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "gate",
		Audience: cust,
		Children: []*clireg.Node{
			rawErr("set", cust, runGateSet),
			rawErr("clear", cust, runGateClear),
			rawErr("list", cust, runGateList),
		},
		Fallback: func(args, consumed []string) {
			log.Fatal(gateUsage)
		},
	}
}

func requireGateAPISession(consoleFlag string) *apiSession {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal("carlos gate works through a console, and this shell is in direct bucket mode\n" +
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). A password gate is a console write with an\n" +
			"audit row. Unset the store env and run: carlos auth login -console <url>.")
	}
	return sess
}

// readGatePassword is the flag, else one line from stdin — so a password
// can be piped or typed without landing in shell history or ps output. An
// empty line is refused; the console's own length rule is applied there.
func readGatePassword(flagged string, stdin io.Reader) (string, error) {
	if flagged != "" {
		return flagged, nil
	}
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return "", errors.New("no password given — pass -password or pipe one line on stdin")
	}
	return line, nil
}

// gateHosts resolves the hosts a set/clear applies to: -host alone, else
// every instance record of the app.
func gateHosts(sess *apiSession, acct apiAcct, app, host string) []string {
	if host != "" {
		return []string{host}
	}
	recs, _, _, err := sess.instanceList(context.Background(), acct, app, "", "")
	if err != nil {
		log.Fatalf("gate: list instances: %v", err)
	}
	if len(recs) == 0 {
		log.Fatalf("gate: %s has no instances — a gate is set per instance; create one first (carlos instances create)", app)
	}
	hosts := make([]string, 0, len(recs))
	for _, r := range recs {
		hosts = append(hosts, r.Host)
	}
	return hosts
}

func gateFlags(name string) (*flag.FlagSet, *string, *string, *string, *string, *string) {
	fs := flag.NewFlagSet("gate "+name, flag.ExitOnError)
	app := appFlag(fs, "app whose instances to gate")
	host := fs.String("host", "", "one instance host (default: every instance of the app)")
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes -account")
	return fs, app, host, consoleFlag, acctRaw, acctIDRaw
}

func runGateSet(args []string) error {
	fs, app, host, consoleFlag, acctRaw, acctIDRaw := gateFlags("set")
	pw := fs.String("password", "", "the password (default: one line from stdin)")
	signin := signinFlag(fs)
	fs.Parse(args)
	given := flagsGiven(fs)
	passwordGiven := given["password"]
	if err := gateNoArgs(fs); err != nil {
		return err
	}
	if *signin {
		if passwordGiven || given["host"] {
			return errGateSigninExclusive
		}
		return runGateSignin(*consoleFlag, acctRaw, acctIDRaw, *app, true)
	}
	if passwordGiven && *pw == "" {
		log.Fatal("gate set: -password is empty — give a password of 8 to 72 characters")
	}
	// The session is resolved BEFORE the password is read. Reading first
	// meant a shell with no console sat there swallowing a typed password
	// and only then said it could not use it — and the person has now typed
	// a secret at a prompt that was never going to work, with no way to
	// know where it went.
	sess := requireGateAPISession(*consoleFlag)
	// A pipe gets no prompt (nothing is there to read it, and it would land
	// in whatever the caller is capturing); a person typing gets told what
	// the waiting cursor is for, on stderr so a redirected stdout stays
	// clean. isTerminal is color.go's dependency-free isatty — no x/term,
	// and no echo suppression: the gate's plaintext is a shared site
	// password that -password already puts in full view.
	if !passwordGiven && isTerminal(os.Stdin) {
		fmt.Fprint(os.Stderr, "Password: ")
	}
	password, err := readGatePassword(*pw, os.Stdin)
	if err != nil {
		log.Fatalf("gate set: %v", err)
	}
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, gateUsage)
	failed := gateApply(sess, acct, app2, gateHosts(sess, acct, app2, strings.TrimSpace(*host)), password, stdout)
	mutedf(stdout, "  the box picks it up within seconds of the next converge tick; visitors already signed in are signed out")
	if failed > 0 {
		os.Exit(1)
	}
	return nil
}

// gateApply is the set/clear loop both verbs share: one PATCH per host, one
// line each, and the number that failed — which the callers turn into the
// exit code. A failure on one host does NOT stop the others: with no -host
// the fan-out is every instance of the app, and stopping at the first
// refusal would leave the operator guessing which of the rest took the
// password. password == "" is the clear.
func gateApply(sess *apiSession, acct apiAcct, app string, hosts []string, password string, w io.Writer) (failed int) {
	bad, ok := "gate not set on", "password set on"
	if password == "" {
		bad, ok = "gate not cleared on", "password turned off on"
	}
	for _, h := range hosts {
		if _, err := sess.instanceSetGate(context.Background(), acct, app, h, password); err != nil {
			failed++
			fmt.Fprintf(w, "%s %s: %v\n", colorFor(w).bad(bad), h, err)
			continue
		}
		fmt.Fprintf(w, "%s %s\n", colorFor(w).ok(ok), h)
	}
	return failed
}

func runGateClear(args []string) error {
	fs, app, host, consoleFlag, acctRaw, acctIDRaw := gateFlags("clear")
	signin := signinFlag(fs)
	fs.Parse(args)
	if err := gateNoArgs(fs); err != nil {
		return err
	}
	if *signin {
		if flagsGiven(fs)["host"] {
			return errGateSigninExclusive
		}
		return runGateSignin(*consoleFlag, acctRaw, acctIDRaw, *app, false)
	}
	sess := requireGateAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, gateUsage)
	failed := gateApply(sess, acct, app2, gateHosts(sess, acct, app2, strings.TrimSpace(*host)), "", stdout)
	if failed > 0 {
		os.Exit(1)
	}
	return nil
}

func runGateList(args []string) error {
	fs, app, _, consoleFlag, acctRaw, acctIDRaw := gateFlags("list")
	fs.Parse(args)
	if err := gateNoArgs(fs); err != nil {
		return err
	}
	sess := requireGateAPISession(*consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, gateUsage)
	recs, _, _, err := sess.instanceList(context.Background(), acct, app2, "", "")
	if err != nil {
		log.Fatalf("gate list: %v", err)
	}
	printGateList(stdout, recs)
	return nil
}

// printGateList renders the GATE column. A sign-in gate switching on or off
// is pending whatever the record enforces meanwhile; otherwise gate_kind
// names the gate (preflight F25: whatever signin_state says). With no
// gate_kind, which is every record from a console that predates sign-in
// gates, it is today's three states. The third one is the honest half: a
// console that predates the field sends no "gated" key, which decodes to
// nil, and printing "open" for that would tell someone checking whether a
// host is exposed exactly what they hoped to hear on no evidence at all.
func printGateList(out io.Writer, recs []apiInstanceRecord) {
	if len(recs) == 0 {
		fmt.Fprintln(out, "no instances")
		return
	}
	w := newTable(out)
	fmt.Fprintln(w, "HOST\tGATE")
	for _, r := range recs {
		state := "unknown — console predates gates"
		switch {
		case r.SigninState == "pending":
			state = gateListPendingMsg
		case r.GateKind == "signin":
			state = gateListSigninMsg
		case r.GateKind == "password":
			state = gateListPasswordMsg
		case r.Gated == nil:
		case *r.Gated:
			state = "password set"
		default:
			state = "open"
		}
		fmt.Fprintf(w, "%s\t%s\n", r.Host, state)
	}
	w.Flush()
}

// The sign-in gate's lines (#852, spec §22): one PUT or DELETE for the whole
// app, so no host fan-out and no password.
const (
	gateSigninFlagMsg         = "the sign-in gate instead of a password: only the account's members get in, once they sign in"                         // copy: cli.flag.signin
	gateSigninExclusiveMsg    = "-signin covers the whole app, so it cannot be used with -password or -host"                                           // copy: cli.exclusive
	gateSetOnMsg              = "sign-in gate on for {app}"                                                                                            // copy: cli.set.on
	gateSetPendingMsg         = "sign-in gate switching on for {app}. boxes pick it up within a minute or so; carlos gate list shows when it is done"  // copy: cli.set.pending
	gateSetFailedMsg          = "sign-in gate not set on {app}: {reason}"                                                                              // copy: cli.set.failed
	gateClearOffSigninMsg     = "sign-in gate off for {app}"                                                                                           // copy: NEW
	gateClearPendingSigninMsg = "sign-in gate switching off for {app}. boxes pick it up within a minute or so; carlos gate list shows when it is done" // copy: NEW
	gateClearFailedMsg        = "sign-in gate not cleared on {app}: {reason}"                                                                          // copy: cli.clear.failed
	gateListSigninMsg         = "signin"                                                                                                               // copy: cli.list.signin
	gateListPendingMsg        = "signin (pending)"                                                                                                     // copy: cli.list.pending
	gateListPasswordMsg       = "password"                                                                                                             // copy: cli.list.password
)

// errGateSigninExclusive ends set or clear with the sentence alone, exit 1,
// as log.Fatal did, before any console is asked.
var errGateSigninExclusive = &exitError{code: 1, err: errors.New(gateSigninExclusiveMsg)}

// gateNoArgs refuses a word left over after the flags, before any session
// or app is resolved: `gate clear -signin staging` would otherwise act on
// the configured default app, not staging.
func gateNoArgs(fs *flag.FlagSet) error {
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return nil
}

// flagsGiven is the set of flags named on the command line, whatever their
// values: an empty -host is still a -host.
func flagsGiven(fs *flag.FlagSet) map[string]bool {
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	return given
}

func signinFlag(fs *flag.FlagSet) *bool {
	return fs.Bool("signin", false, gateSigninFlagMsg)
}

// runGateSignin is set -signin (on) and clear -signin: resolve, one request,
// one line, and exit 1 when the console refused (the line has said why).
func runGateSignin(consoleFlag string, acctRaw, acctIDRaw *string, app string, on bool) error {
	sess := requireGateAPISession(consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, app, gateUsage)
	if err := gateSigninApply(sess, acct, app2, on, stdout); err != nil {
		return exitCode(1)
	}
	return nil
}

// signinGateAnswer is the doors' 200 body (preflight F12): the state asked
// for, whether boxes are still catching up, and the cause of a stall.
type signinGateAnswer struct {
	State   string `json:"state"`
	Pending *bool  `json:"pending"`
	Cause   string `json:"cause"`
}

// instanceSigninGate is PUT (on) or DELETE (off)
// /api/cli/apps/{account}/{app}/signin-gate. Every refusal is the console's
// own sentence: a 409's names the wait, so Retry-After adds nothing to say.
// A 200 counts only when it names the state asked for and says whether it
// is pending; any other body ({}, null, the wrong state) is a failure, not
// a change the answer never established.
func (s *apiSession) instanceSigninGate(ctx context.Context, a apiAcct, app string, on bool) (signinGateAnswer, error) {
	path := apiPath(a, app, "/signin-gate")
	var (
		status int
		body   []byte
		err    error
	)
	if on {
		status, body, err = s.putJSON(ctx, path, struct{}{})
	} else {
		status, body, err = s.deleteJSON(ctx, path)
	}
	if err != nil {
		return signinGateAnswer{}, err
	}
	if status != http.StatusOK {
		return signinGateAnswer{}, apiErrorFromBody(status, body)
	}
	want := signinOffState
	if on {
		want = signinOnState
	}
	var out signinGateAnswer
	if json.Unmarshal(body, &out) != nil || out.State != want || out.Pending == nil {
		return signinGateAnswer{}, fmt.Errorf("unexpected response (status %d)", status)
	}
	return out, nil
}

// The states set and clear answer with (spec §22).
const (
	signinOnState  = "on"
	signinOffState = "off"
)

// gateSigninApply sends the one request and prints its line: on, off, still
// switching, or the console's refusal, which it also returns.
func gateSigninApply(sess *apiSession, acct apiAcct, app string, on bool, w io.Writer) error {
	done, pending, failed := gateSetOnMsg, gateSetPendingMsg, gateSetFailedMsg
	if !on {
		// Off speaks for the sign-in gate only. Whether the app is then open
		// to everyone turns on a password the answer says nothing about, and
		// no instance list can prove it (a list can be cut short or skip a
		// record), so clear never claims it.
		done, pending, failed = gateClearOffSigninMsg, gateClearPendingSigninMsg, gateClearFailedMsg
	}
	ans, err := sess.instanceSigninGate(context.Background(), acct, app, on)
	paint := colorFor(w).ok
	line := done
	switch {
	case err != nil:
		paint, line = colorFor(w).bad, strings.ReplaceAll(failed, "{reason}", err.Error())
	case *ans.Pending:
		line = pending
	}
	// The colour covers the words before the app's name, as gateApply's do.
	lead, rest, _ := strings.Cut(line, "{app}")
	fmt.Fprintf(w, "%s%s%s\n", paint(lead), app, rest)
	return err
}
