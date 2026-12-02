package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The strings below are the copy Paul approved for pointer digests (#253),
// recorded in docs/superpowers/plans/2026-10-07-instance-settings-1-copy.json
// and pinned by approved_copy_digests_test.go.
const (
	textResignIntro    = "Re-sign %s %s with these manifest digests:"
	textResignRow      = "  %s  %s  %s"
	textResignComputed = "from the bucket now: check it"
	textResignKept     = "already signed"
	textResignMissing  = "no manifest: left without a digest"
	textResignPrompt   = "Sign this pointer? Type yes to continue: "
	textResignDone     = "re-signed %s %s with digests"
	textResignAborted  = "nothing signed"
	textChannelsHeader = "CHANNEL\tVERSION\tPROMOTED\tTAG\tDIGESTS"
	textStateYes       = "yes"
	textStateNo        = "no"
	textStateStraggler = "no (written after digests were turned on: an old writer may still be in use)"
	textStatusOn       = "pointer digests: on for %s since %s"
	textStatusOff      = "pointer digests: off for %s"
	textStatusHeader   = "ACCOUNT\tAPP\tCHANNEL\tVERSION\tDIGESTS"
	textStatusNoneLeft = "every channel's pointer carries digests: CARLOS_REQUIRE_POINTER_DIGEST can be turned on"
	textTurnedOn       = "pointer digests on for %s. Upgraded writers sign digests from now on"
	textTurnedOff      = "pointer digests off for %s. Boxes that have already seen digests keep refusing pointers without them"
	textAllAccounts    = "every account"
	textStatusError    = "pointer digests: unknown for %s, the report could not be read: %s"
	textUnknownAccount = "no account %s on this console, so nothing was changed for it"
)

// The resign plan's warning over a head signed under a key grant that names
// no account (hunt H3-M2, fix round 2). Not yet through copy review.
const textResignUnboundGrant = "This head was signed with key %s, minted %s, which is not bound to an account. Before you sign, check that the key is this account's own builder or deploy credential, and that this account promoted the head and every version in its history. If you cannot tell, stop."

// The repair listing (hunt H3-M8 and H3-M1, fix round 1; hunt H3-M2, fix
// round 2). Not yet through copy review.
const (
	textRepairHeader        = "ACCOUNT\tAPP\tCHANNEL\tVERSION\tREPAIR\tSIGNED UNDER"
	textRepairUnbound       = "not bound to its account: promote this version again"
	textRepairNoRecord      = "no promotion record: carlos releases authorize"
	textRepairRecordUnbound = "promotion record not bound to its account: carlos releases authorize"
	textRepairRecordRefused = "promotion record refused (%s): carlos releases authorize"
	textRepairRecordRetry   = "promotion record could not be read (%s): run carlos channels digests again"
	textRepairRecordNoBuild = "promotion record for a build that is gone: restore the build and authorize it, or finish deleting that version"
	textRepairSignedBy      = "key %s, minted %s"
	textRepairCheckGrant    = "Before repairing a line signed with a key that is not bound to an account, check that the key is the account's own builder or deploy credential, and that the account promoted the head and every version in its history. If you cannot tell, stop and verify them first: promoting another version over a planted head keeps its history."
	textRepairNone          = "nothing to repair: every head and promotion record in the bucket verifies and is signed for its own account"
	textRepairNoneFor       = "nothing to repair in %s: every head and promotion record there verifies and is signed for its own account"
	textRepairUnknown       = "this console does not list repairs: upgrade it, or ask the bucket directly"
)

// The mark after a line's repair when the console has no app for it
// (#1634), reviewed by Luna under delegation (2026-12-01).
const textRepairNoApp = "%s (no app on this console)"

// apiDigestRepair is a channel whose head a fresh or replaced box would
// refuse: Unbound (not bound to its account: the pointer names none, or the
// key grant it was signed under names none) or NoRecord (no digest and no
// promotion record to bind it). Record is instead a promotion record a box
// refuses, whichever head names its version (no Channel): signed under a
// key grant that names no account, refused for another reason (Error), or
// not read at all (Unread, with Error); NoBuild is a refused one whose
// build is gone, which authorize cannot replace. Grant and
// GrantMintedAt name a grant that names no account, so the operator can
// check it was the account's own before re-signing what it signed.
type apiDigestRepair struct {
	Account       string `json:"account"`
	App           string `json:"app"`
	Channel       string `json:"channel"`
	Version       string `json:"version"`
	Unbound       bool   `json:"unbound"`
	NoRecord      bool   `json:"no_record"`
	Record        bool   `json:"record,omitempty"`
	Error         string `json:"error,omitempty"`
	Unread        bool   `json:"unread,omitempty"`
	NoBuild       bool   `json:"no_build,omitempty"`
	Grant         string `json:"grant,omitempty"`
	GrantMintedAt string `json:"grant_minted_at,omitempty"`
	// NoApp is a line of an app the console has no row for, live or in the
	// trash, under an account it has (#1634); an older console, and the
	// direct-store report, never set it.
	NoApp bool `json:"no_app,omitempty"`
}

// apiPointerDigests is the pointer-digest report: the console's, or one
// built from the bucket when no console session is in use.
type apiPointerDigests struct {
	Accounts []apiDigestAccount `json:"accounts"`
	Channels []apiDigestChannel `json:"channels"`
	// Repairs is nil when the console predates the listing, never empty
	// for that reason: an empty list is a clean answer.
	Repairs *[]apiDigestRepair `json:"repairs"`
	// NoApp is, per app the repair listing marks "no app on this console",
	// what the box reports say about it (#1634). Absent from an older
	// console and from the direct-store report.
	NoApp []apiNoAppEvidence `json:"no_app"`
}

// apiNoAppEvidence is one app's box-report evidence: how many reports were
// read and whether all were, the reports naming a route of the app, and
// the reports that cannot say which apps their box runs.
type apiNoAppEvidence struct {
	Account  string           `json:"account"`
	App      string           `json:"app"`
	Complete bool             `json:"complete"`
	Boxes    int              `json:"boxes"`
	Running  []apiBoxReported `json:"running"`
	Silent   []apiBoxReported `json:"silent"`
}

type apiBoxReported struct {
	Box     string `json:"box"`
	Channel string `json:"channel"`
	At      string `json:"at"`
}

// The no-app evidence lines (#1634), reviewed by Luna under delegation
// (2026-12-02).
const (
	textNoAppHeader     = "Apps with no entry on this console, based on the boxes' last reports:"
	textNoAppNone       = "  %s/%s: no box reports running it (%d box reports read)"
	textNoAppRunning    = "  %s/%s: box %s last reported it running on %s (report %s old)"
	textNoAppSilent     = "  %s/%s: box %s's report cannot say which apps it runs (report %s old)"
	textNoAppNoReports  = "  %s/%s: there are no box reports to read"
	textNoAppIncomplete = "  %s/%s: not every box report could be read"
	textNoAppSnapshot   = "Box reports are snapshots, written every few minutes; a box with no report for a day is no longer listed."
)

// printNoAppEvidence prints what the box reports say about each app the
// repair listing marks "no app on this console" (#1634): which boxes last
// reported running it, on which channel, and how old each report is. It is
// evidence for the operator, never a verdict, and nothing acts on it.
func printNoAppEvidence(rep apiPointerDigests, now time.Time) {
	if len(rep.NoApp) == 0 {
		return
	}
	fmt.Fprintln(stdout, textNoAppHeader)
	for _, e := range rep.NoApp {
		if !e.Complete {
			fmt.Fprintf(stdout, textNoAppIncomplete+"\n", e.Account, e.App)
		}
		for _, r := range e.Running {
			fmt.Fprintf(stdout, textNoAppRunning+"\n", e.Account, e.App, r.Box, r.Channel, reportAge(r.At, now))
		}
		for _, r := range e.Silent {
			fmt.Fprintf(stdout, textNoAppSilent+"\n", e.Account, e.App, r.Box, reportAge(r.At, now))
		}
		switch {
		case !e.Complete || len(e.Running) > 0 || len(e.Silent) > 0:
		case e.Boxes == 0:
			fmt.Fprintf(stdout, textNoAppNoReports+"\n", e.Account, e.App)
		default:
			fmt.Fprintf(stdout, textNoAppNone+"\n", e.Account, e.App, e.Boxes)
		}
	}
	mutedf(stdout, textNoAppSnapshot)
}

// reportAge is how long ago a report's RFC 3339 time was, coarsely: <1m,
// minutes, hours under two days, then days. A time that does not parse is
// printed as sent.
func reportAge(at string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return at
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours())/24)
}

// repairCell is the repair a line needs. A head can need both: the
// account first, since an unbound pointer is refused before its bytes are.
// A record is repaired by authorizing its version: promoting a head's
// version again writes no record.
//
// A line of an app the console has no row for keeps its repair and says so
// after it (#1634): no member door reaches such an app.
func repairCell(r apiDigestRepair) string {
	if r.NoApp {
		return fmt.Sprintf(textRepairNoApp, repairText(r))
	}
	return repairText(r)
}

// repairText is repairCell's repair, before any mark.
func repairText(r apiDigestRepair) string {
	switch {
	case r.Record && r.Unread:
		return fmt.Sprintf(textRepairRecordRetry, r.Error)
	case r.Record && r.NoBuild:
		return textRepairRecordNoBuild
	case r.Record && r.Error != "":
		return fmt.Sprintf(textRepairRecordRefused, r.Error)
	case r.Record:
		return textRepairRecordUnbound
	case r.Unbound:
		return textRepairUnbound
	}
	return textRepairNoRecord
}

// signedUnderCell names the key grant that names no account a line was
// signed under, or nothing.
func signedUnderCell(r apiDigestRepair) string {
	if r.Grant == "" {
		return ""
	}
	return fmt.Sprintf(textRepairSignedBy, r.Grant, signedUnderDate(r.GrantMintedAt))
}

// signedUnderDate is a grant's mint time from the wire as a date, or the
// text as sent when it is not a time.
func signedUnderDate(minted string) string {
	if t, err := time.Parse(time.RFC3339, minted); err == nil {
		return t.UTC().Format(time.DateOnly)
	}
	return minted
}

// repairRows is one app's lines in the repair listing: each head a box
// refuses, then each promotion record. A record that was not read is a
// line and leaves the account unknown (unknown is its error), so the gate
// never reads clean over it.
func repairRows(acct, app string, states []release.ChannelDigestState, recs []release.RecordState) (rows []apiDigestRepair, unknown string) {
	for _, st := range states {
		if st.Err == "" && st.NeedsRepair() {
			r := apiDigestRepair{Account: acct, App: app, Channel: st.Channel, Version: st.Version, Unbound: st.Unbound, NoRecord: st.NoRecord, Grant: st.Grant}
			if st.Grant != "" {
				r.GrantMintedAt = st.GrantMintedAt.UTC().Format(time.RFC3339)
			}
			rows = append(rows, r)
		}
	}
	for _, rec := range recs {
		r := apiDigestRepair{Account: acct, App: app, Version: rec.Version, Record: true, Error: rec.Err,
			Unread: rec.Unread, NoBuild: rec.NoBuild, Grant: rec.Grant}
		if rec.Grant != "" {
			r.GrantMintedAt = rec.GrantMintedAt.UTC().Format(time.RFC3339)
		}
		if rec.Unread && unknown == "" {
			unknown = rec.Err
		}
		rows = append(rows, r)
	}
	return rows, unknown
}

// printRepairs lists the heads and promotion records a fresh or replaced
// box would refuse, whatever the marker says. The account binding's rollout
// gate is this list being empty on every deployment. scope names the
// accounts the report covers when it is not the whole bucket, and the clean
// line says only that much.
func printRepairs(rep apiPointerDigests, failed bool, scope string) {
	switch {
	case rep.Repairs == nil:
		fmt.Fprintln(stdout, textRepairUnknown)
	case len(*rep.Repairs) == 0:
		switch {
		case failed:
		case scope != "":
			fmt.Fprintf(stdout, textRepairNoneFor+"\n", scope)
		default:
			fmt.Fprintln(stdout, textRepairNone)
		}
	default:
		w := newTable(stdout)
		fmt.Fprintln(w, textRepairHeader)
		for _, r := range *rep.Repairs {
			ch := r.Channel
			if r.Record {
				ch = "-"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", r.Account, r.App, ch, r.Version, repairCell(r), signedUnderCell(r))
		}
		w.Flush()
		// The name and date identify a key; they do not prove whose it
		// was, and a repair re-signs the head's whole history (Astra
		// round 2, P2-2).
		if slices.ContainsFunc(*rep.Repairs, func(r apiDigestRepair) bool { return r.Grant != "" }) {
			fmt.Fprintln(stdout, textRepairCheckGrant)
		}
	}
}

// apiResignPlan is the console's answer to a resign plan request
// (apiSession.resignPlan). Grant and GrantMintedAt name the key grant the
// head was signed under when that grant names no account (hunt H3-M2, fix
// round 2); an older console sends neither.
type apiResignPlan struct {
	Channel        string   `json:"channel"`
	Version        string   `json:"version"`
	Digest         string   `json:"digest"`
	History        []string `json:"history"`
	HistoryDigests []string `json:"history_digests"`
	Computed       []bool   `json:"computed"`
	Grant          string   `json:"grant,omitempty"`
	GrantMintedAt  string   `json:"grant_minted_at,omitempty"`
}

// resignInput is where resign reads its confirmation; tests swap it.
var resignInput io.Reader = os.Stdin

func digestCell(head, straggler bool) string {
	switch {
	case head:
		return textStateYes
	case straggler:
		return textStateStraggler
	}
	return textStateNo
}

// runChannelsResign is `carlos channels resign [--app <a>] <channel>` (also
// `<app> <channel>`, as the spec writes it). It shows every digest it would
// sign and signs only on "yes" (or --yes).
func runChannelsResign(args []string) {
	fs := flag.NewFlagSet("channels resign", flag.ExitOnError)
	app := appFlag(fs, "")
	acctRaw, acctIDRaw, acctOf := accountFlags(fs)
	yes := fs.Bool("yes", false, "sign without asking")
	consoleFlag := consoleOption(fs, "console origin to resign through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	usage := "usage: carlos channels resign [--app <a>] [--account <sqid-or-name>] [--yes] <channel>"
	pos := fs.Args()
	if len(pos) == 2 && *app == "" {
		*app, pos = pos[0], pos[1:]
	}
	if len(pos) != 1 {
		log.Fatal(usage)
	}
	channel := pos[0]
	confirm := func(version, digest string, history, hd []string, computed []bool, grant, minted string) bool {
		if grant != "" {
			fmt.Fprintf(stdout, textResignUnboundGrant+"\n", grant, minted)
		}
		fmt.Fprintf(stdout, textResignIntro+"\n", *app, channel)
		row := func(v, d string, c bool) {
			src := textResignKept
			switch {
			case d == "":
				src = textResignMissing
			case c:
				src = textResignComputed
			}
			fmt.Fprintf(stdout, textResignRow+"\n", v, d, src)
		}
		row(version, digest, computed[0])
		for i, v := range history {
			row(v, hd[i], computed[i+1])
		}
		if *yes {
			return true
		}
		fmt.Fprint(stdout, textResignPrompt)
		line, _ := bufio.NewReader(resignInput).ReadString('\n')
		if strings.TrimSpace(line) != "yes" {
			fmt.Fprintln(stdout, textResignAborted)
			return false
		}
		return true
	}

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	if sess != nil {
		printUsing(stdout, sess)
		acct := resolvedAccount(sess, acctRaw, acctIDRaw)
		*app = resolvedApp(sess, acct, *app, usage)
		plan, err := sess.resignPlan(ctx, acct, *app, channel)
		if err != nil {
			log.Fatal(err)
		}
		if !confirm(plan.Version, plan.Digest, plan.History, plan.HistoryDigests, plan.Computed,
			plan.Grant, signedUnderDate(plan.GrantMintedAt)) {
			return
		}
		if err := sess.resignSign(ctx, acct, *app, channel, plan.Digest, plan.HistoryDigests); err != nil {
			log.Fatal(err)
		}
		fmt.Fprintf(stdout, textResignDone+"\n", *app, channel)
		return
	}
	if *app == "" {
		log.Fatal(usage)
	}
	sg := releaseSigner()
	s, acct := openStore(), acctOf()
	plan, err := sg.PlanResign(ctx, s, acct, *app, channel)
	if err != nil {
		log.Fatal(err)
	}
	minted := ""
	if plan.Grant != "" {
		minted = plan.GrantMintedAt.UTC().Format(time.DateOnly)
	}
	if !confirm(plan.Version, plan.Digest, plan.History, plan.HistoryDigests, plan.Computed, plan.Grant, minted) {
		return
	}
	if err := sg.Resign(ctx, s, plan, promoteActor()); err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(stdout, textResignDone+"\n", *app, channel)
}

// runChannelsDigests is `carlos channels digests [on|off] [--account-id <sqid>]...`.
// Bare, it reports; on and off write or remove the emission marker. Through a
// console these are platform-operator doors; direct-store they need the root
// key in CARLOS_RELEASE_KEY and name each account. A bare direct-store report
// with no account reads every account in the bucket. An account it could not
// read still prints, and ends the command with exit 1 so a scripted rollout
// gate fails closed.
func runChannelsDigests(args []string) error {
	fs := flag.NewFlagSet("channels digests", flag.ExitOnError)
	var ids multiFlag
	fs.Var(&ids, "account-id", "an account sqid; repeat for several (direct-store: required for on and off; without it, checks every account in the bucket)")
	consoleFlag := consoleOption(fs, "console origin (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	usage := "usage: carlos channels digests [on|off] [--account-id <sqid>]..."
	// The verb comes first (`digests on --account-id bab`, the form the
	// refusal texts print), and the flag package stops at the first
	// non-flag, so it is peeled off before the flags are parsed.
	verb := ""
	if len(args) > 0 && (args[0] == "on" || args[0] == "off") {
		verb, args = args[0], args[1:]
	}
	fs.Parse(args)
	if fs.NArg() != 0 {
		log.Fatal(usage)
	}
	ctx := context.Background()
	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	var rep apiPointerDigests
	scope := "" // the whole bucket: the console's report, or a bare direct-store one
	switch {
	case sess != nil:
		printUsing(stdout, sess)
		rep, err = sess.pointerDigests(ctx, verb, ids)
	case len(ids) > 0:
		scope = strings.Join(ids, ", ")
		rep, err = localPointerDigests(ctx, openStore(), verb, ids)
	case verb != "":
		log.Fatal(usage) // a marker is written or removed only for accounts named
	default:
		// Bare, every account directory in the bucket, as the console's
		// door walks them (Fable round 2, P2-a): the rollout gate's clean
		// line then covers the bucket, not only the accounts typed.
		s := openStore()
		var all []string
		if all, err = release.BucketAccounts(ctx, s); err == nil {
			rep, err = localPointerDigests(ctx, s, verb, all)
		}
	}
	if err != nil {
		log.Fatal(err)
	}
	if sess != nil && verb != "" {
		if err := checkNamedAccounts(rep, ids); err != nil {
			log.Fatal(err)
		}
	}
	names := strings.Join(ids, ", ")
	if names == "" {
		names = textAllAccounts
	}
	switch verb {
	case "on":
		fmt.Fprintf(stdout, textTurnedOn+"\n", names)
	case "off":
		fmt.Fprintf(stdout, textTurnedOff+"\n", names)
	}
	// An account whose report could not be read is "unknown", never "off",
	// and an incomplete report never says the switch can be turned on.
	failed := false
	for _, a := range rep.Accounts {
		switch {
		case a.Error != "":
			failed = true
			fmt.Fprintf(stdout, textStatusError+"\n", a.Account, a.Error)
		case a.On:
			fmt.Fprintf(stdout, textStatusOn+"\n", a.Account, a.Since)
		default:
			fmt.Fprintf(stdout, textStatusOff+"\n", a.Account)
		}
	}
	printRepairs(rep, failed, scope)
	printNoAppEvidence(rep, time.Now())
	switch {
	case len(rep.Channels) > 0:
		w := newTable(stdout)
		fmt.Fprintln(w, textStatusHeader)
		for _, c := range rep.Channels {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", c.Account, c.App, c.Channel, c.Version, digestCell(false, c.Straggler))
		}
		w.Flush()
	case !failed:
		fmt.Fprintln(stdout, textStatusNoneLeft)
	}
	if failed {
		return exitCode(1) // the report above names each account it could not read
	}
	return nil
}

// checkNamedAccounts is the guard for an operator who named accounts: the
// console's system door skips an account id it does not know and still
// answers 200, which must not read as success.
func checkNamedAccounts(rep apiPointerDigests, ids []string) error {
	for _, id := range ids {
		known := false
		for _, a := range rep.Accounts {
			known = known || (a.Account == id && !a.BucketOnly)
		}
		if !known {
			return fmt.Errorf(textUnknownAccount, id)
		}
	}
	return nil
}

// localPointerDigests is the direct-store form: the root key writes or
// removes each named account's marker, and the bucket is listed for the
// report.
func localPointerDigests(ctx context.Context, s release.Store, verb string, ids []string) (apiPointerDigests, error) {
	pub := publicKey()
	rep := apiPointerDigests{Repairs: &[]apiDigestRepair{}}
	for _, acct := range ids {
		var err error
		switch verb {
		case "on":
			err = release.WriteDigestMarker(ctx, s, releaseSigner(), acct, promoteActor())
		case "off":
			err = release.RemoveDigestMarker(ctx, s, acct)
		}
		if err != nil {
			return rep, err
		}
		row := apiDigestAccount{Account: acct}
		// A marker or listing that cannot be read marks this account's row,
		// as the console's report does; it does not hide the other accounts.
		marker, err := release.ReadDigestMarker(ctx, s, pub, acct)
		if err != nil {
			row.Error = err.Error()
			rep.Accounts = append(rep.Accounts, row)
			continue
		}
		if marker != nil {
			row.On, row.Since = true, marker.At.UTC().Format(time.RFC3339)
		}
		apps, err := release.BucketApps(ctx, s, acct)
		if err != nil {
			row.Error = err.Error()
			rep.Accounts = append(rep.Accounts, row)
			continue
		}
		for _, app := range apps {
			states, _, err := release.DigestReport(ctx, s, pub, acct, app)
			if err != nil {
				row.Error = err.Error()
				break
			}
			for _, st := range states {
				switch {
				case st.Err != "":
					// A channel whose pointer could not be read leaves the
					// account unknown, as the console's report does.
					if row.Error == "" {
						row.Error = st.Err
					}
				case !st.HeadDigest:
					rep.Channels = append(rep.Channels, apiDigestChannel{Account: acct, App: app, Channel: st.Channel, Version: st.Version, Straggler: st.Straggler})
				}
				if st.Err == "" && st.RecordErr != "" && row.Error == "" {
					row.Error = st.RecordErr // unknown whether it needs a repair
				}
			}
			recs, err := release.RecordReport(ctx, s, pub, acct, app)
			if err != nil {
				row.Error = err.Error()
				break
			}
			rows, unknown := repairRows(acct, app, states, recs)
			*rep.Repairs = append(*rep.Repairs, rows...)
			if unknown != "" && row.Error == "" {
				row.Error = unknown
			}
		}
		rep.Accounts = append(rep.Accounts, row)
	}
	return rep, nil
}
