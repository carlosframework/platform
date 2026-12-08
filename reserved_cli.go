// The `carlos reserved` verb family: an app's edge rules (#1689, spec
// docs/superpowers/specs/2026-12-04-edge-reserved-rules-design.md §2), the
// request headers the edge strips from every request to the app and the
// paths it answers 404 for. API mode only, owners only: the console's
// edge-rules door keeps the telemetry door's owner rule, and audits each
// write.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/edgerules"
)

// Every string this verb prints, each named by its approved copy id (copy
// record docs/superpowers/plans/2026-12-04-edge-reserved-rules-copy.md).
// The {name} words are filled in by reservedCopy. The console's refusals
// (api.reserved.*) come through as the console words them.
const (
	// cli.reserved.usage
	reservedUsage = `usage: carlos reserved <show|set|clear> [flags]

  show  -app <a>  the app's reserved headers, private paths and CDN setting
  set   -app <a> [-header <name>]... [-path </prefix>]... [-cdn-ip on|off]
                  replace what you name; the rest stays as it is
  clear -app <a>  remove both lists and turn -cdn-ip off

  -header <name>  a request header only the app's own callers may send,
                  such as X-Internal-Token. End it with * to reserve every
                  header that starts with it, such as X-Internal-*
  -path </prefix> a path the app only answers for its own callers, such as
                  /internal. Visitors get 404 for it and everything under it
  -cdn-ip on|off  on passes CF-Connecting-IP and True-Client-IP from your
                  CDN to the app. Turn it on only when every request comes
                  through that CDN: anyone else can send these headers too.
                  They only arrive on requests the CDN sends to the box that
                  runs the app; a request another box passes on has none.
                  Off by default, so the edge removes them

  -account    <a>       account (sqid or name; default "ops")
  -account-id <id>      account sqid, matched as a sqid ONLY
  -console    <origin>  console to act through (default: the only logged-in one)

Signed-in only (carlos auth login). The edge removes reserved headers from
every request to the app, including requests from the app's own processes,
and answers 404 for private paths before the app sees them. It always
removes the headers a visitor could send to claim an address, such as
X-Real-IP and Client-IP. Boxes pick a change up within about 6 minutes.
`
	reservedShowHeaders = "reserved headers"                                                                         // cli.reserved.show.headers
	reservedShowPaths   = "private paths"                                                                            // cli.reserved.show.paths
	reservedShowNone    = "  none"                                                                                   // cli.reserved.show.none
	reservedPickup      = "boxes pick a change up within about 6 minutes"                                            // cli.reserved.pickup
	reservedSetOK       = "reserved headers and private paths saved for {app}"                                       // cli.reserved.set.ok
	reservedClearOK     = "reserved headers and private paths removed for {app}"                                     // cli.reserved.clear.ok
	reservedSetNothing  = "nothing to set: name at least one -header, -path or -cdn-ip"                              // cli.reserved.set.nothing
	reservedSetBusy     = "someone else changed these lists while this ran. Run it again to apply yours on top."     // cli.reserved.set.busy
	reservedConsoleOld  = "this console does not know about reserved headers yet. It needs a newer carlos."          // cli.reserved.consoleTooOld
	reservedUnreadable  = "the saved lists for {app} can't be read. Run carlos reserved clear, then set them again." // api.reserved.unreadable
	reservedShowCDN     = "CDN address headers"                                                                      // cli.reserved.show.cdn
	reservedShowCDNOn   = "  passed to the app"                                                                      // cli.reserved.show.cdnOn
	reservedShowCDNOff  = "  removed"                                                                                // cli.reserved.show.cdnOff
	reservedCDNOn       = "{app} now gets CF-Connecting-IP and True-Client-IP from your CDN"                         // cli.reserved.cdn.on
	reservedCDNOff      = "the edge now removes CF-Connecting-IP and True-Client-IP for {app}"                       // cli.reserved.cdn.off
	reservedCDNOld      = "this console does not know about -cdn-ip yet. It needs a newer carlos."                   // cli.reserved.cdn.consoleTooOld
	// api.reserved.ownerOnly: the console's owner refusal (ER-22), which the
	// CLI prints for every 403 from the door, the route's role refusal of
	// an app token included. Pinned to the record by
	// TestReservedOwnerOnlyIsTheApprovedText.
	reservedOwnerOnly = "only an account owner can read or change an app's reserved headers and private paths"
)

// reservedAttempts is how many read-merge-write rounds set and clear make
// before a run of lost races (412) stops them with reservedSetBusy.
const reservedAttempts = 3

// reservedCopy fills the {name} words of an approved string, in one pass.
func reservedCopy(text string, pairs ...string) string {
	old := make([]string, 0, len(pairs))
	for i := 0; i+1 < len(pairs); i += 2 {
		old = append(old, "{"+pairs[i]+"}", pairs[i+1])
	}
	return strings.NewReplacer(old...).Replace(text)
}

// reservedCommand is `carlos reserved`: show, set and clear. Bare or any
// other word prints the approved usage alone, exit 1. The verbs return
// their errors, which carry their own words (failedAsIs).
func reservedCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "reserved",
		Audience: cust,
		Children: []*clireg.Node{
			rawErr("show", cust, runReservedShow),
			rawErr("set", cust, runReservedSet),
			rawErr("clear", cust, runReservedClear),
		},
		OnError: failedAsIs,
		FallbackErr: func(args, consumed []string) error {
			fmt.Fprint(os.Stderr, reservedUsage)
			return exitCode(1)
		},
	}
}

// reservedFlags is the flags every verb takes. -h and a bad flag print the
// approved usage text and nothing the flag package would generate
// (reservedParse).
func reservedFlags(name string) (*flag.FlagSet, *string, *string, *string, *string) {
	fs := flag.NewFlagSet("reserved "+name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	app := appFlag(fs, "")
	consoleFlag := consoleOption(fs, "")
	acctRaw := fs.String("account", "", "")
	acctIDRaw := fs.String("account-id", "", "")
	return fs, app, consoleFlag, acctRaw, acctIDRaw
}

// reservedParse parses a verb's flags. -h prints the approved usage and ends
// the verb with 0; a bad flag prints the same usage, alone (the flag
// package's own diagnostic is discarded with its output), and ends it with
// 2. Those are the exits flag.ExitOnError gives. A word left after the
// flags (a mistyped app name, say) is refused the same way, usage alone and
// 2, before the verb resolves a target or asks the console anything: it is
// never ignored in favour of the default app.
func reservedParse(fs *flag.FlagSet, args []string) error {
	err := fs.Parse(args)
	if err == nil && fs.NArg() == 0 {
		return nil
	}
	fmt.Fprint(os.Stderr, reservedUsage)
	if errors.Is(err, flag.ErrHelp) {
		return exitCode(0)
	}
	return exitCode(2)
}

// reservedTarget is the session, account and app a verb acts on. Direct
// bucket mode prints the approved usage, which says the verb is signed-in
// only, and ends the verb with 1, as bare does.
func reservedTarget(consoleFlag string, app, acctRaw, acctIDRaw *string) (*apiSession, apiAcct, string, error) {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		return nil, apiAcct{}, "", err
	}
	if sess == nil {
		fmt.Fprint(os.Stderr, reservedUsage)
		return nil, apiAcct{}, "", exitCode(1)
	}
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	return sess, acct, resolvedApp(sess, acct, *app, reservedUsage), nil
}

func runReservedShow(args []string) error {
	fs, app, consoleFlag, acctRaw, acctIDRaw := reservedFlags("show")
	if err := reservedParse(fs, args); err != nil {
		return err
	}
	sess, acct, app2, err := reservedTarget(*consoleFlag, app, acctRaw, acctIDRaw)
	if err != nil {
		return err
	}
	return reservedShow(context.Background(), sess, acct, app2, stdout)
}

// onOffFlag is -cdn-ip's value: exactly on or off. Anything else is a bad
// flag, which reservedParse answers with the usage.
type onOffFlag struct{ v bool }

func (f *onOffFlag) String() string {
	if f != nil && f.v {
		return "on"
	}
	return "off"
}

func (f *onOffFlag) Set(s string) error {
	switch s {
	case "on":
		f.v = true
	case "off":
		f.v = false
	default:
		return errors.New("want on or off")
	}
	return nil
}

func runReservedSet(args []string) error {
	fs, app, consoleFlag, acctRaw, acctIDRaw := reservedFlags("set")
	var headers, paths multiFlag
	var cdn onOffFlag
	fs.Var(&headers, "header", "")
	fs.Var(&paths, "path", "")
	fs.Var(&cdn, "cdn-ip", "")
	if err := reservedParse(fs, args); err != nil {
		return err
	}
	// A list is replaced only when its flag was given; nil leaves it. So
	// is the CDN setting: nil leaves it as stored.
	var setHeaders, setPaths []string
	var setCDN *bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "header":
			setHeaders = []string(headers)
		case "path":
			setPaths = []string(paths)
		case "cdn-ip":
			setCDN = &cdn.v
		}
	})
	// Refused before anything is read or sent.
	if setHeaders == nil && setPaths == nil && setCDN == nil {
		return errors.New(reservedSetNothing)
	}
	sess, acct, app2, err := reservedTarget(*consoleFlag, app, acctRaw, acctIDRaw)
	if err != nil {
		return err
	}
	return reservedSet(context.Background(), sess, acct, app2, setHeaders, setPaths, setCDN, stdout)
}

func runReservedClear(args []string) error {
	fs, app, consoleFlag, acctRaw, acctIDRaw := reservedFlags("clear")
	if err := reservedParse(fs, args); err != nil {
		return err
	}
	sess, acct, app2, err := reservedTarget(*consoleFlag, app, acctRaw, acctIDRaw)
	if err != nil {
		return err
	}
	return reservedClear(context.Background(), sess, acct, app2, stdout)
}

// reservedShow prints the app's rules as stored: each list under its label,
// one entry a line, "none" for an empty list, then when boxes pick a change
// up.
func reservedShow(ctx context.Context, sess *apiSession, acct apiAcct, app string, w io.Writer) error {
	r, _, err := sess.edgeRulesGet(ctx, acct, app)
	if err != nil {
		return err
	}
	for _, l := range []struct {
		label   string
		entries []string
	}{{reservedShowHeaders, r.Headers}, {reservedShowPaths, r.Paths}} {
		fmt.Fprintln(w, l.label)
		if len(l.entries) == 0 {
			fmt.Fprintln(w, reservedShowNone)
		}
		for _, e := range l.entries {
			fmt.Fprintln(w, "  "+e)
		}
	}
	fmt.Fprintln(w, reservedShowCDN)
	if r.CDNClientIP {
		fmt.Fprintln(w, reservedShowCDNOn)
	} else {
		fmt.Fprintln(w, reservedShowCDNOff)
	}
	mutedf(w, "%s", reservedPickup)
	return nil
}

// reservedSet replaces the lists given (a nil list is left as stored) and
// the CDN setting when given (nil leaves it), on top of what the console
// has now. It says what it saved: the lists' line when a list was given,
// the CDN line when the setting was.
func reservedSet(ctx context.Context, sess *apiSession, acct apiAcct, app string, headers, paths []string, cdn *bool, w io.Writer) error {
	err := reservedApply(ctx, sess, acct, app, false, func(cur edgerules.Rules) edgerules.Rules {
		if headers != nil {
			cur.Headers = headers
		}
		if paths != nil {
			cur.Paths = paths
		}
		if cdn != nil {
			cur.CDNClientIP = *cdn
		}
		return cur
	})
	if err != nil {
		return err
	}
	if headers != nil || paths != nil {
		fmt.Fprintln(w, reservedCopy(reservedSetOK, "app", app))
	}
	if cdn != nil {
		fmt.Fprintln(w, reservedCDNLine(*cdn, app))
	}
	mutedf(w, "%s", reservedPickup)
	return nil
}

// reservedCDNLine is what set and clear say about the CDN setting.
func reservedCDNLine(on bool, app string) string {
	if on {
		return reservedCopy(reservedCDNOn, "app", app)
	}
	return reservedCopy(reservedCDNOff, "app", app)
}

// reservedClear writes both lists empty. It writes the empty object rather
// than deleting it (some store roles may not delete, and the host reads an
// empty object as an absent one), and replaces an object that does not
// parse, which is how the unreadable sentence tells the owner out.
func reservedClear(ctx context.Context, sess *apiSession, acct apiAcct, app string, w io.Writer) error {
	err := reservedApply(ctx, sess, acct, app, true, func(edgerules.Rules) edgerules.Rules {
		return edgerules.Rules{}
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(w, reservedCopy(reservedClearOK, "app", app))
	fmt.Fprintln(w, reservedCDNLine(false, app))
	mutedf(w, "%s", reservedPickup)
	return nil
}

// reservedApply reads the app's rules and their ETag, changes them, and
// writes them back on that ETag (or creates them when nothing is stored).
// A lost race (412) starts the round again from a fresh read, up to
// reservedAttempts rounds. replaceUnreadable lets an object that does not
// parse be replaced on the ETag its 502 carries: clear's case, since what
// it writes does not depend on what was there.
//
// The merged lists are checked here first, as the console checks them
// (edgerules.NormalizeValid), and a refusal is returned in its approved
// words before anything is sent: lists too long for the console's body cap
// would otherwise come back as its 413, which is not owner copy. What is
// sent is the form that check passed, so every valid setting fits the cap
// (edgeRulesPut).
func reservedApply(ctx context.Context, sess *apiSession, acct apiAcct, app string, replaceUnreadable bool, change func(edgerules.Rules) edgerules.Rules) error {
	for range reservedAttempts {
		cur, etag, err := sess.edgeRulesGet(ctx, acct, app)
		var unreadable *edgeRulesUnreadableError
		if err != nil && !(replaceUnreadable && errors.As(err, &unreadable)) {
			return err
		}
		next, err := edgerules.NormalizeValid(change(cur))
		if err != nil {
			return err
		}
		_, err = sess.edgeRulesPut(ctx, acct, app, next, etag)
		if errors.Is(err, errEdgeRulesConflict) {
			continue
		}
		return err
	}
	return errors.New(reservedSetBusy)
}

// ---- the console's edge-rules door ------------------------------------

// errEdgeRulesConflict is edgeRulesPut's answer to a 412: someone else wrote
// the app's edge rules since the ETag was read.
var errEdgeRulesConflict = errors.New("edge rules: the ETag no longer matches")

// edgeRulesUnreadableError is edgeRulesGet's answer when the console has an
// edge-rules object for the app that does not parse (its 502 with the
// object's ETag). Its text is the approved sentence (api.reserved.unreadable)
// and never the console's parse error, which is not owner copy.
type edgeRulesUnreadableError struct{ app string }

func (e *edgeRulesUnreadableError) Error() string {
	return reservedCopy(reservedUnreadable, "app", e.app)
}

// edgeRulesGet reads an app's edge rules (#1689) through GET
// /api/cli/apps/{account}/{app}/edge-rules, with the object's ETag, ""
// when none is stored (the console then answers the empty setting).
//
// A 502 that carries an ETag is a stored object that does not parse: the
// error is *edgeRulesUnreadableError and the ETag is returned with it, so
// `carlos reserved clear` can replace the object. A 502 with no ETag is the
// store not answering, and goes the generic way (edgeRulesError).
func (s *apiSession) edgeRulesGet(ctx context.Context, a apiAcct, app string) (edgerules.Rules, string, error) {
	status, hdr, body, err := s.getJSONHeader(ctx, apiPath(a, app, "/edge-rules"))
	if err != nil {
		return edgerules.Rules{}, "", err
	}
	etag := hdr.Get("ETag")
	switch {
	case status == http.StatusOK:
		var r edgerules.Rules
		if json.Unmarshal(body, &r) != nil {
			return edgerules.Rules{}, "", apiErrorFromBody(status, nil)
		}
		return r, etag, nil
	case status == http.StatusBadGateway && etag != "":
		return edgerules.Rules{}, etag, &edgeRulesUnreadableError{app: app}
	}
	return edgerules.Rules{}, "", s.edgeRulesError(ctx, a, app, status, body)
}

// edgeRulesPut replaces an app's edge rules on etag (If-Match), or creates
// them when etag is "" (If-None-Match: *), and returns the new ETag. The
// body always carries the schema and both lists, an empty list as [], so
// the console never reads a missing list as a cleared one. A 412 is
// errEdgeRulesConflict.
//
// The body is compact JSON with HTML escaping off (edgeRulesBody): & is a
// header token character and <, > and & can be in a path, and each escaped
// takes six bytes, which would push the largest valid lists past the
// console's 16 KiB body cap.
func (s *apiSession) edgeRulesPut(ctx context.Context, a apiAcct, app string, r edgerules.Rules, etag string) (string, error) {
	// The CDN setting rides only when on (omitempty): a console from
	// before it decodes strictly and refuses the field, and an off setting
	// is what it stores anyway.
	body := edgerules.Rules{Schema: edgerules.Schema, Headers: r.Headers, Paths: r.Paths, CDNClientIP: r.CDNClientIP}
	if body.Headers == nil {
		body.Headers = []string{}
	}
	if body.Paths == nil {
		body.Paths = []string{}
	}
	raw, err := edgeRulesBody(body)
	if err != nil {
		return "", err
	}
	hdr := http.Header{}
	if etag == "" {
		hdr.Set("If-None-Match", "*")
	} else {
		hdr.Set("If-Match", etag)
	}
	status, rh, resp, err := s.sendJSONHeader(ctx, http.MethodPut, apiPath(a, app, "/edge-rules"), raw, hdr)
	if err != nil {
		return "", err
	}
	switch status {
	case http.StatusOK:
		return rh.Get("ETag"), nil
	case http.StatusPreconditionFailed:
		return "", errEdgeRulesConflict
	case http.StatusBadRequest:
		// A console from before the CDN setting refuses the unknown field
		// by name (its strict decode); say so in the CLI's words.
		if r.CDNClientIP && bytes.Contains(resp, []byte("cdn_client_ip")) {
			return "", errors.New(reservedCDNOld)
		}
	}
	return "", s.edgeRulesError(ctx, a, app, status, resp)
}

// edgeRulesBody is r as compact JSON with HTML escaping off, without the
// encoder's trailing newline.
func edgeRulesBody(r edgerules.Rules) (rawJSON, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// rawJSON is a request body its caller has already encoded, which
// sendJSONHeader sends as it is (edgeRulesBody's). A json.RawMessage is
// not one: Marshal still checks and compacts it.
type rawJSON []byte

// requestJSON is sendJSONHeader's body for in: a rawJSON as it is, anything
// else through json.Marshal.
func requestJSON(in any) ([]byte, error) {
	if b, ok := in.(rawJSON); ok {
		return b, nil
	}
	return json.Marshal(in)
}

// edgeRulesError is apiErrorFromBody for the edge-rules door, with the two
// answers it adds.
//
// Any 403 is the approved owner sentence (api.reserved.ownerOnly): the
// door's own owner gate says it, and the route's role check, which refuses
// an app token before that gate runs, says something that is not owner
// copy.
//
// A bare 404: the console answers a route it does not have and an account
// or app the caller cannot see with the same text/plain 404, so the
// telemetry door (same gate, same role, and on every console this CLI
// talks to) is asked about the same app. Only its 200 proves the app is
// there, and so that the console predates the door
// (cli.reserved.consoleTooOld). Its bare 404 keeps the door's own answer;
// any other failure of the probe is reported as that failure, the generic
// way, never as an old console.
func (s *apiSession) edgeRulesError(ctx context.Context, a apiAcct, app string, status int, body []byte) error {
	if status == http.StatusNotFound && !hasJSONError(body) {
		ts, tb, err := s.getJSON(ctx, apiPath(a, app, "/telemetry"))
		switch {
		case err != nil:
			return err
		case ts == http.StatusOK:
			return errors.New(reservedConsoleOld)
		case !(ts == http.StatusNotFound && !hasJSONError(tb)):
			return edgeRulesRefusal(ts, tb)
		}
	}
	return edgeRulesRefusal(status, body)
}

// edgeRulesRefusal is apiErrorFromBody with every 403 in the approved owner
// sentence (edgeRulesError).
func edgeRulesRefusal(status int, body []byte) error {
	if status == http.StatusForbidden {
		return errors.New(reservedOwnerOnly)
	}
	return apiErrorFromBody(status, body)
}
