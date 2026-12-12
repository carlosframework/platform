package main

// `carlos apps set`: the app's swap policy (zero-downtime spec §4.1, §9.1),
// its update policy (apps_updates.go) and, for system operators, its egress
// allow and default size (apps_policy.go). Console-only, like build-probe:
// the doors are person-only (apiswap.go, apipolicy.go), and there is no
// direct-bucket form.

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
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/updatewords"
)

const appsSetUsage = `usage: carlos apps set <app> [--copies <n>] [--swap overlap|hold] [--swap-concurrency <n>] [--interactive on|off] [--account <sqid|name>] [--account-id <sqid>] [--console <origin>] [--egress-allow <ip|range|name,...>] [--size <size>]

  --swap overlap|hold     how a running instance takes a new build. overlap
                          starts the new build beside the old one and switches
                          once it answers its health check, so no request
                          waits. hold stops the old one first, and requests
                          wait until the new one is up. Use hold when two
                          builds cannot share the database.
  --swap-concurrency <n>  how many instances of the app may swap at once on
                          one box, after the first has stayed up for ten
                          seconds. 1 or more; it starts at 1.

Any member of the app may change these. They reach the app's boxes with its
config, within seconds.`

const (
	appsSetFlagApp         = "app whose swap or instance policy to set"
	appsSetFlagSwap        = "overlap or hold: how a running instance takes a new build"
	appsSetFlagConcurrency = "how many instances of the app may swap at once on one box (1 or more)"
	appsSetNothing         = "apps set: nothing to set. pass --copies, --swap, --swap-concurrency, --egress-allow, --size or --interactive"
	appsSetBadSwap         = "apps set: --swap is overlap or hold, not %q"
	appsSetBadConcurrency  = "apps set: --swap-concurrency must be 1 or more"
	appsSetTwoApps         = "apps set: name the app once, either first or with --app"
	appsSetDirectMode      = "apps set works through a console, and this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). Log in instead: carlos auth login --console <url>"
	appsSetDone            = "%s swaps in %s mode, %d at a time on each box"
	appsSetOverlapNote     = "  the old and new builds run side by side for a few seconds and share the database, so keep migrations backward-compatible"
	appsSetHoldNote        = "  each instance stops before its new build starts, and requests wait until it is up"
	appsSetMismatch        = "apps set: the change did not stick (the console stored %s, %d at a time). Run it again"
	appsSetError           = "apps set: %v"
	appsSetUnreadable      = "apps set: unreadable response: %w"
	appsSetOldConsole      = "not found: either %s is not an app in this account, or this console predates carlos apps set (deploy a console built from current main)"
)

// The interactive sessions setting (rootfs apps spec §5.10; deck
// 2026-10-24-rootfs-apps-copy.md, RFS-6-C41 to C46). The usage line is
// indented where it is printed, like the --swap lines above it: the deck's
// table cell cannot hold its two leading spaces.
const (
	appsSetInteractiveUsage    = "--interactive on|off    whether members may open a terminal session on the app's instances, with carlos run -it or carlos console. it is off until an owner turns it on. a session can read and change everything the instance can"
	appsSetFlagInteractive     = "on or off: whether members may open terminal sessions on the app's instances"
	appsSetBadInteractive      = "apps set: --interactive is on or off, not %q"
	appsSetInteractiveOn       = "%s: interactive sessions are on. any member can open a terminal on its instances with carlos run -it"
	appsSetInteractiveOff      = "%s: interactive sessions are off"
	appsSetInteractiveMismatch = "apps set: the change did not stick (the console stored interactive %s). run it again"
	// RFS-6-C67: a 404 with no JSON error, as appsSetOldConsole, but the
	// console may predate only the interactive door, not apps set.
	appsSetInteractiveNotFound = "not found: either %s is not an app in this account, or this console predates --interactive (update the console, then run this again)"
)

// The interactive session policy (interactive passkey gate spec
// docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md
// §6): its flags, the settings approval a loosening waits on (§6.3), and
// the lines that state the resulting policy (§6.4). Reviewed copy
// (LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md); tests compare against the
// constants.
const (
	// The usage lines, printed indented under appsSetInteractiveUsage.
	appsSetPasskeyUsage = "--interactive-passkey on|off            whether each session needs a passkey approval in the console. on unless an owner turned it off; turning it off needs that owner's passkey approval"
	appsSetOwnerUsage   = "--interactive-owner-approval on|off     whether each session also needs another owner's passkey approval, after the person who asks. requires passkey approval on and at least two owners"
	appsSetLimitUsage   = "--interactive-limit <duration>|none     how long a session may last: whole minutes from 5m to 6h, like 30m or 2h. none means no app limit; the 6 hour maximum still applies"
	// Each flag's help.
	appsSetFlagPasskey       = "on or off: whether each terminal session needs a passkey approval in the console"
	appsSetFlagOwnerApproval = "on or off: whether each terminal session also needs another owner's passkey approval"
	appsSetFlagLimit         = "how long a terminal session may last: whole minutes from 5m to 6h, like 30m or 2h, or none"
	// Refused before any request. The flag's name, then what was given.
	appsSetBadOnOff = "apps set: --%s accepts on or off, not %q"
	// What was given.
	appsSetBadLimit = "apps set: --interactive-limit is whole minutes from 5m to 6h, like 30m or 2h, or none, not %q"
	// Turning interactive off turns passkey approval back on (§6.2), so
	// the pair would undo itself.
	appsSetOffAndPasskeyOff = "apps set: --interactive off and --interactive-passkey off cannot be used together. turning interactive sessions off or on always turns passkey approval back on. turn sessions on first, then turn approvals off"
	// A 404 with no JSON error to a policy request: the app.
	appsSetPolicyNotFound = "not found: either %s is not an app in this account, or this console predates --interactive-passkey (update the console, then run this again)"

	// The resulting policy, one approval line and one limit line. The app.
	appsSetPolicyPasskeyOn  = "%s: each session needs a passkey approval in the console"
	appsSetPolicyOwnerOn    = "%s: each session needs a passkey approval in the console, then another owner's approval"
	appsSetPolicyPasskeyOff = "%s: sessions open without a passkey approval"
	// The app, then the limit in words (appsSetLimit*).
	appsSetPolicyLimit   = "%s: sessions end after %s"
	appsSetPolicyNoLimit = "%s: no session limit of its own. sessions end after 6 hours at most"
	// Under the policy lines when interactive sessions are off.
	appsSetPolicyWhileOff = "  these settings apply while interactive sessions are on"
	// passkey_reset: setting interactive turned passkey approval back on.
	// The app, the app.
	appsSetPasskeyReset = "%s: passkey approval is back on because turning interactive sessions on or off always turns it back on. an owner can turn it off again with carlos apps set %s --interactive-passkey off"
	// After --interactive on with passkey approval on (the upgrade note of
	// §6.4). The app.
	appsSetPasskeyDefault = "  each session needs a passkey approval by default. an owner can turn that off with carlos apps set %s --interactive-passkey off"
	// A limit in words: hours, then minutes, joined.
	appsSetLimitHour    = "1 hour"
	appsSetLimitHours   = "%d hours"
	appsSetLimitMinute  = "1 minute"
	appsSetLimitMinutes = "%d minutes"
	appsSetLimitJoin    = " and "

	// The settings approval (202), on stderr: the app, the link, the code.
	appsSetApprovalPrompt = "changing %s's interactive settings needs your passkey approval.\nopen %s\nand check it shows %s; waiting up to 10 minutes; Ctrl-C cancels"
	// Approved; the policy lines follow on stdout. The app.
	appsSetApprovalApproved = "approved. %s's interactive settings have changed"
	// The ways it ends without a change. The app.
	appsSetApprovalDenied  = "apps set: the change to %s's interactive settings was denied in the console. nothing changed"
	appsSetApprovalExpired = "apps set: nobody approved the change to %s's interactive settings in time. nothing changed"
	// The app, then the console's reason code.
	appsSetApprovalCancelled = "apps set: the change to %s's interactive settings was cancelled in the console (%s). nothing changed"
	// Ctrl-C, and the console confirmed nothing changed.
	appsSetApprovalYouCancelled = "cancelled. nothing changed"
	// Ctrl-C, but the owner had approved first: the console applied the
	// change. The policy lines follow on stdout. The app.
	appsSetApprovalApprovedFirst = "the change to %s's interactive settings was approved before the cancel reached the console. it has been applied"
	// Ctrl-C, and the console's answer did not say what happened: the
	// app, then the app.
	appsSetApprovalCancelUnknown = "could not confirm whether the change to %s's interactive settings was cancelled. carlos apps interactive %s shows the settings now in force"
	// The cancel request failed: the error.
	appsSetApprovalCancelFailed = "could not cancel the request in the console (%v). nobody can approve it after 10 minutes"
	// appsSetUnreadable's reasons: a 202 missing what the prompt needs, an
	// approved state with no policy.
	appsSetApprovalIncomplete = "an approval with no id, link or code"
	appsSetApprovalNoPolicy   = "an approved change with no policy"
	// A state this CLI does not know: the state.
	appsSetApprovalUnknown = "apps set: the console answered with an approval state this version of carlos does not know (%s)"
)

// apiInteractivePolicyReq is the interactive door's PUT body: an absent
// field is left as it is. Interactive never travels with the others (the
// door refuses the mix); --interactive alone sends exactly what this CLI
// always sent, {"interactive":true|false}.
type apiInteractivePolicyReq struct {
	Interactive   *bool `json:"interactive,omitempty"`
	Passkey       *bool `json:"passkey,omitempty"`
	OwnerApproval *bool `json:"owner_approval,omitempty"`
	// LimitSeconds 0 removes the limit.
	LimitSeconds *int `json:"limit_seconds,omitempty"`
}

// hasPolicy reports whether r sets any policy field.
func (r apiInteractivePolicyReq) hasPolicy() bool {
	return r.Passkey != nil || r.OwnerApproval != nil || r.LimitSeconds != nil
}

// apiInteractivePolicyResp is the door's 200 answer. Passkey is nil from a
// console that predates the policy (its echo is {"interactive":...} alone);
// Interactive is there when the request set it.
type apiInteractivePolicyResp struct {
	Interactive   *bool `json:"interactive,omitempty"`
	Passkey       *bool `json:"passkey,omitempty"`
	OwnerApproval bool  `json:"owner_approval"`
	LimitSeconds  int   `json:"limit_seconds"`
	PasskeyReset  bool  `json:"passkey_reset,omitempty"`
	// Sessions is every session open on the app (#1678); nil from a
	// console that does not list them.
	Sessions *[]apiInteractiveSession `json:"sessions,omitempty"`
}

// apiInteractiveSession is one open session in the read door's answer.
type apiInteractiveSession struct {
	Instance string    `json:"instance"`
	By       string    `json:"by"`
	Since    time.Time `json:"since"`
}

// apiInteractiveApproval is the door's 202 answer to a loosening: the
// settings approval the owner completes at URL, and ID, the secret the
// poll door answers to.
type apiInteractiveApproval struct {
	ID      string    `json:"id"`
	URL     string    `json:"url"`
	Code    string    `json:"code"`
	Poll    string    `json:"poll"`
	Expires time.Time `json:"expires"`
}

// apiInteractiveApprovalState is the poll door's answer.
type apiInteractiveApprovalState struct {
	State   string                    `json:"state"`
	Expires time.Time                 `json:"expires"`
	Reason  string                    `json:"reason,omitempty"`
	Policy  *apiInteractivePolicyResp `json:"policy,omitempty"`
}

// The poll door's states.
const (
	approvalStatePending   = "pending"
	approvalStateApproved  = "approved"
	approvalStateDenied    = "denied"
	approvalStateExpired   = "expired"
	approvalStateCancelled = "cancelled"
)

// swapPolicyReq is the door's body: an absent half is left as it is.
type swapPolicyReq struct {
	Swap            *string `json:"swap,omitempty"`
	SwapConcurrency *int    `json:"swap_concurrency,omitempty"`
}

// apiSwapPolicy is the door's echo: what the console stored.
type apiSwapPolicy struct {
	Swap        string `json:"swap"`
	Concurrency int    `json:"swap_concurrency"`
}

// leadingArg lifts a positional word written BEFORE the flags, which Go's
// flag package would otherwise read as the end of the flags: the spec writes
// `carlos apps set <app> --swap hold` and `carlos instances retry <host>`.
func leadingArg(args []string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return strings.TrimSpace(args[0]), args[1:]
	}
	return "", args
}

// appsSetApp picks the one app named before the flags, with --app, or after
// them. Naming it twice is refused rather than guessed at.
func appsSetApp(lead, flagApp string, rest []string) (string, error) {
	var names []string
	for _, n := range append([]string{lead, flagApp}, rest...) {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	switch len(names) {
	case 0:
		return "", errors.New(appsSetUsage)
	case 1:
		return names[0], nil
	}
	return "", errors.New(appsSetTwoApps)
}

// appsSetRequest checks the flags client-side, so a value the door is
// certain to refuse costs no round trip.
func appsSetRequest(swap string, concurrency int, swapGiven, concurrencyGiven bool) (swapPolicyReq, error) {
	var req swapPolicyReq
	if !swapGiven && !concurrencyGiven {
		return req, errors.New(appsSetNothing)
	}
	if swapGiven {
		s := strings.TrimSpace(swap)
		if s != "overlap" && s != "hold" {
			return req, fmt.Errorf(appsSetBadSwap, swap)
		}
		req.Swap = &s
	}
	if concurrencyGiven {
		if concurrency < 1 {
			return req, errors.New(appsSetBadConcurrency)
		}
		c := concurrency
		req.SwapConcurrency = &c
	}
	return req, nil
}

// appsSetInteractiveRequest reads --interactive: on or off, and nothing
// else, checked here so a word the door cannot take costs no round trip.
func appsSetInteractiveRequest(v string) (*bool, error) {
	switch strings.TrimSpace(v) {
	case "on":
		on := true
		return &on, nil
	case "off":
		off := false
		return &off, nil
	}
	return nil, fmt.Errorf(appsSetBadInteractive, v)
}

// appsSetStuck compares the echo with what was asked: a write that half
// landed must be loud (build-probe's discipline).
func appsSetStuck(req swapPolicyReq, got apiSwapPolicy) error {
	if (req.Swap != nil && *req.Swap != got.Swap) || (req.SwapConcurrency != nil && *req.SwapConcurrency != got.Concurrency) {
		return fmt.Errorf(appsSetMismatch, got.Swap, got.Concurrency)
	}
	return nil
}

// runAppsSet is `carlos apps set`. It returns its error (AGENTS.md "Writing
// Go here"): a failure prints as log.Fatal printed it, exit 1, and Ctrl-C
// while a settings approval waits is exit 130.
func runAppsSet(args []string) error {
	lead, args := leadingArg(args)
	fs := flag.NewFlagSet("apps set", flag.ExitOnError)
	appF := appFlag(fs, appsSetFlagApp)
	copies := fs.Int("copies", 0, appsSetFlagCopies)
	messageFlags := addMutationMessageFlags(fs)
	swap := fs.String("swap", "", appsSetFlagSwap)
	concurrency := fs.Int("swap-concurrency", 0, appsSetFlagConcurrency)
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid ONLY — supersedes --account")
	control := fs.String("instance-control", "", updatewords.Text("settings.cli.apps-set-flag-control"))
	defUpdates := fs.String("default-updates", "", updatewords.Text("settings.cli.apps-set-flag-updates"))
	defChannel := fs.String("default-channel", "", updatewords.Text("settings.cli.apps-set-flag-channel"))
	defMajor := fs.String("default-major", "", updatewords.Text("settings.cli.apps-set-flag-major"))
	egress := fs.String("egress-allow", "", appsSetFlagEgress)
	size := fs.String("size", "", appsSetFlagSize)
	process := fs.String("process", "", appsSetFlagProcess)
	ix := addInteractiveFlags(fs)
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, appsSetUsage+"\n\n  "+appsSetInteractiveUsage+"\n  "+appsSetPasskeyUsage+"\n  "+appsSetOwnerUsage+"\n  "+appsSetLimitUsage+
		"\n\n"+updatewords.Text("settings.cli.apps-set-usage")+"\n\n"+appsSetPolicyUsage+
		"\n\n"+fillLinkCopy(appsSetProcessUsage, "floor", release.ProcessSizesFloor))
	fs.Parse(args)
	app, err := appsSetApp(lead, *appF, fs.Args())
	if err != nil {
		return appsSetFailed(err)
	}
	if err := validAppName(app); err != nil {
		return appsSetFailed(fmt.Errorf(appsSetError, err))
	}
	// --process with --size is one worker's process size and nothing else
	// (#1743): its own door, never combined with another setting.
	if processSize, err := appsProcessSizeFrom(fs, *process, *size); err != nil || processSize != nil {
		if err != nil {
			return appsSetFailed(err)
		}
		sess, err := resolveMode(*consoleFlag)
		if err != nil {
			return appsSetFailed(err)
		}
		if sess == nil {
			return appsSetFailed(errors.New(appsSetDirectMode))
		}
		if err := appsSetProcessSizeRun(context.Background(), sess, resolvedAccount(sess, acctRaw, acctIDRaw), app, *processSize); err != nil {
			return appsSetFailed(err)
		}
		return nil
	}
	var swapReq *swapPolicyReq
	if flagWasSet(fs, "swap") || flagWasSet(fs, "swap-concurrency") {
		r, err := appsSetRequest(*swap, *concurrency, flagWasSet(fs, "swap"), flagWasSet(fs, "swap-concurrency"))
		if err != nil {
			return appsSetFailed(err)
		}
		swapReq = &r
	}
	policy, err := updatePolicyRequest(fs, *control, *defUpdates, *defChannel, *defMajor)
	if err != nil {
		return appsSetFailed(err)
	}
	change, err := appsPolicyChangeFrom(fs, *egress, *size)
	if err != nil {
		return appsSetFailed(err)
	}
	interactive, ixPolicy, err := ix.request(fs)
	if err != nil {
		return appsSetFailed(err)
	}
	if swapReq == nil && policy == nil && change == nil && interactive == nil && ixPolicy == nil && !flagWasSet(fs, "copies") {
		return appsSetFailed(errors.New(appsSetNothing))
	}
	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		return appsSetFailed(err)
	}
	if sess == nil {
		return appsSetFailed(errors.New(appsSetDirectMode))
	}
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	if flagWasSet(fs, "copies") {
		message, err := resolveMutationMessage(fs, messageFlags)
		if err != nil {
			return appsSetFailed(err)
		}
		if err := appsCopiesRun(context.Background(), sess, acct, app, *copies, message); err != nil {
			return appsSetFailed(err)
		}
	}
	if swapReq != nil || policy != nil || change != nil || interactive != nil || ixPolicy != nil {
		if err := appsSetRun(context.Background(), sess, acct, app, swapReq, policy, change, interactive, ixPolicy); err != nil {
			return appsSetFailed(err)
		}
	}
	return nil
}

// appsSetFailed is err as runAppsSet returns it: printed as it is, exit 1,
// as log.Fatal did; an exitError (Ctrl-C's 130) keeps its own code.
func appsSetFailed(err error) error {
	var ee *exitError
	if errors.As(err, &ee) {
		return err
	}
	return &exitError{code: 1, err: err}
}

// interactiveFlags are --interactive and the policy flags beside it.
type interactiveFlags struct {
	interactive, passkey, owner, limit *string
}

func addInteractiveFlags(fs *flag.FlagSet) interactiveFlags {
	return interactiveFlags{
		interactive: fs.String("interactive", "", appsSetFlagInteractive),
		passkey:     fs.String("interactive-passkey", "", appsSetFlagPasskey),
		owner:       fs.String("interactive-owner-approval", "", appsSetFlagOwnerApproval),
		limit:       fs.String("interactive-limit", "", appsSetFlagLimit),
	}
}

// request reads the flags given: interactive on or off, and the policy
// request (nil when no policy flag was given). Every value the door is
// certain to refuse, and the one pair that would undo itself, cost no
// round trip.
func (f interactiveFlags) request(fs *flag.FlagSet) (*bool, *apiInteractivePolicyReq, error) {
	var on *bool
	var err error
	if flagWasSet(fs, "interactive") {
		if on, err = appsSetInteractiveRequest(*f.interactive); err != nil {
			return nil, nil, err
		}
	}
	var req apiInteractivePolicyReq
	if flagWasSet(fs, "interactive-passkey") {
		if req.Passkey, err = appsSetOnOff("interactive-passkey", *f.passkey); err != nil {
			return nil, nil, err
		}
	}
	if flagWasSet(fs, "interactive-owner-approval") {
		if req.OwnerApproval, err = appsSetOnOff("interactive-owner-approval", *f.owner); err != nil {
			return nil, nil, err
		}
	}
	if flagWasSet(fs, "interactive-limit") {
		sec, err := appsSetLimitRequest(*f.limit)
		if err != nil {
			return nil, nil, err
		}
		req.LimitSeconds = &sec
	}
	if !req.hasPolicy() {
		return on, nil, nil
	}
	if err := appsSetInteractivePair(on, &req); err != nil {
		return nil, nil, err
	}
	return on, &req, nil
}

// appsSetOnOff reads an on|off policy flag.
func appsSetOnOff(name, v string) (*bool, error) {
	switch strings.TrimSpace(v) {
	case "on":
		on := true
		return &on, nil
	case "off":
		off := false
		return &off, nil
	}
	return nil, fmt.Errorf(appsSetBadOnOff, name, v)
}

// appsSetLimitRequest reads --interactive-limit as seconds: none is 0 (no
// limit of the app's own); a duration is whole minutes from 5m to 6h, the
// door's range (spec §6.2).
func appsSetLimitRequest(v string) (int, error) {
	s := strings.TrimSpace(v)
	if s == "none" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d%time.Minute != 0 || d < 5*time.Minute || d > 6*time.Hour {
		return 0, fmt.Errorf(appsSetBadLimit, v)
	}
	return int(d / time.Second), nil
}

// appsSetInteractivePair refuses --interactive off with
// --interactive-passkey off: off resets passkey approval (§6.2), so the
// pair would undo itself.
func appsSetInteractivePair(on *bool, req *apiInteractivePolicyReq) error {
	if on != nil && !*on && req != nil && req.Passkey != nil && !*req.Passkey {
		return errors.New(appsSetOffAndPasskeyOff)
	}
	return nil
}

// setSwapPolicy is `carlos apps set`'s request. A 404 with no JSON error is
// both "not your app" and "a console from before this door"; the message
// names both, build-probe's way.
func (s *apiSession) setSwapPolicy(ctx context.Context, a apiAcct, app string, req swapPolicyReq) (apiSwapPolicy, error) {
	status, body, err := s.putJSON(ctx, apiPath(a, app, "/swap"), req)
	if err != nil {
		return apiSwapPolicy{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound && !hasJSONError(body) {
			return apiSwapPolicy{}, fmt.Errorf(appsSetOldConsole, app)
		}
		return apiSwapPolicy{}, apiErrorFromBody(status, body)
	}
	var out apiSwapPolicy
	if err := json.Unmarshal(body, &out); err != nil {
		return apiSwapPolicy{}, fmt.Errorf(appsSetUnreadable, err)
	}
	return out, nil
}

// setInteractivePolicy is the interactive door's PUT: interactive on or
// off, or the policy. A tightening or interactive answers 200 and the
// policy in force; a loosening answers 202 and the settings approval it
// waits on. The console refuses with its own words (a member turning it on,
// RFS-6-C38), and they are returned as they came. A 404 with no JSON error
// is both "not your app" and "a console from before this door" (RFS-6-C67),
// as for the swap door.
func (s *apiSession) setInteractivePolicy(ctx context.Context, a apiAcct, app string, req apiInteractivePolicyReq) (apiInteractivePolicyResp, *apiInteractiveApproval, error) {
	status, body, err := s.putJSON(ctx, apiPath(a, app, "/interactive"), req)
	if err != nil {
		return apiInteractivePolicyResp{}, nil, err
	}
	switch {
	case status == http.StatusOK:
		var out apiInteractivePolicyResp
		if err := json.Unmarshal(body, &out); err != nil {
			return apiInteractivePolicyResp{}, nil, fmt.Errorf(appsSetUnreadable, err)
		}
		return out, nil, nil
	case status == http.StatusAccepted:
		var ap apiInteractiveApproval
		if err := json.Unmarshal(body, &ap); err != nil {
			return apiInteractivePolicyResp{}, nil, fmt.Errorf(appsSetUnreadable, err)
		}
		if ap.ID == "" || ap.URL == "" || ap.Code == "" {
			return apiInteractivePolicyResp{}, nil, fmt.Errorf(appsSetUnreadable, errors.New(appsSetApprovalIncomplete))
		}
		return apiInteractivePolicyResp{}, &ap, nil
	case status == http.StatusNotFound && !hasJSONError(body):
		if req.hasPolicy() {
			return apiInteractivePolicyResp{}, nil, fmt.Errorf(appsSetPolicyNotFound, app)
		}
		return apiInteractivePolicyResp{}, nil, fmt.Errorf(appsSetInteractiveNotFound, app)
	}
	return apiInteractivePolicyResp{}, nil, apiErrorFromBody(status, body)
}

// approvalPath is the poll door of settings approval id.
func approvalPath(a apiAcct, app, id string) string {
	return apiPath(a, app, "/interactive/approvals/"+url.PathEscape(id))
}

// pollInteractiveApproval reads settings approval id's state. A refusal
// with a status is an *approvalRefusedError; a request that got no answer
// is any other error.
func (s *apiSession) pollInteractiveApproval(ctx context.Context, a apiAcct, app, id string) (apiInteractiveApprovalState, error) {
	status, body, err := s.getJSON(ctx, approvalPath(a, app, id))
	if err != nil {
		return apiInteractiveApprovalState{}, err
	}
	if status != http.StatusOK {
		return apiInteractiveApprovalState{}, &approvalRefusedError{apiErrorFromBody(status, body)}
	}
	var out apiInteractiveApprovalState
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInteractiveApprovalState{}, &approvalRefusedError{fmt.Errorf(appsSetUnreadable, err)}
	}
	return out, nil
}

// cancelInteractiveApproval cancels settings approval id (the CLI's
// Ctrl-C) and returns its state after. The door answers 200 whether it
// cancelled it or it was already decided, so the state says which: an
// owner who approved first leaves it approved, with the policy applied.
func (s *apiSession) cancelInteractiveApproval(ctx context.Context, a apiAcct, app, id string) (apiInteractiveApprovalState, error) {
	status, body, err := s.deleteJSON(ctx, approvalPath(a, app, id))
	if err != nil {
		return apiInteractiveApprovalState{}, err
	}
	if status != http.StatusOK {
		return apiInteractiveApprovalState{}, apiErrorFromBody(status, body)
	}
	var out apiInteractiveApprovalState
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInteractiveApprovalState{}, fmt.Errorf(appsSetUnreadable, err)
	}
	return out, nil
}

// approvalRefusedError is the poll door's answer that is not a state: the
// wait ends on it, where a request with no answer is tried again.
type approvalRefusedError struct{ err error }

func (e *approvalRefusedError) Error() string { return e.err.Error() }
func (e *approvalRefusedError) Unwrap() error { return e.err }

// How a settings approval is waited on (spec §6.3): a poll every
// approvalPollEvery, each bounded by approvalPollTimeout, for at most
// approvalWaitMax (the approval's 10 minutes, and a margin for a slow
// clock). Its prompt and progress go to approvalOut, stderr, so stdout
// keeps only the results. Tests shorten and capture them.
var (
	approvalPollEvery           = 2 * time.Second
	approvalWaitMax             = 11 * time.Minute
	approvalOut       io.Writer = os.Stderr
)

const approvalPollTimeout = 15 * time.Second

// appsSetInteractiveRun is the interactive half of appsSetRun: interactive
// and the policy, in two requests when both are given, since the door takes
// them apart (§6.3). --interactive on goes FIRST, so the on edge's passkey
// reset (§6.2) cannot undo the policy just set; --interactive off goes
// LAST, after the policy. Each request's result is printed as it lands.
func appsSetInteractiveRun(ctx context.Context, sess *apiSession, acct apiAcct, app string, interactive *bool, policy *apiInteractivePolicyReq) error {
	if interactive != nil && *interactive {
		if err := appsSetInteractiveOnOff(ctx, sess, acct, app, true); err != nil {
			return err
		}
	}
	if policy != nil {
		got, err := appsSetPolicyChange(ctx, sess, acct, app, *policy)
		if err != nil {
			return err
		}
		printInteractivePolicy(stdout, app, got)
	}
	if interactive != nil && !*interactive {
		return appsSetInteractiveOnOff(ctx, sess, acct, app, false)
	}
	return nil
}

// appsSetInteractiveOnOff turns interactive sessions on or off and prints
// what the console stored, then, from a console with the passkey gate, the
// policy in force and whether passkey approval was turned back on.
func appsSetInteractiveOnOff(ctx context.Context, sess *apiSession, acct apiAcct, app string, on bool) error {
	got, ap, err := sess.setInteractivePolicy(ctx, acct, app, apiInteractivePolicyReq{Interactive: &on})
	if err != nil {
		return fmt.Errorf(appsSetError, err)
	}
	stored := got.Interactive != nil && *got.Interactive
	if ap != nil || stored != on {
		return fmt.Errorf(appsSetInteractiveMismatch, onOff(stored))
	}
	if on {
		fmt.Fprintf(stdout, appsSetInteractiveOn+"\n", app)
	} else {
		fmt.Fprintf(stdout, appsSetInteractiveOff+"\n", app)
	}
	if got.Passkey == nil {
		// A console from before the passkey gate: nothing more to say.
		return nil
	}
	switch {
	case got.PasskeyReset:
		fmt.Fprintf(stdout, appsSetPasskeyReset+"\n", app, app)
	case on && *got.Passkey:
		mutedf(stdout, appsSetPasskeyDefault, app)
	}
	printInteractivePolicy(stdout, app, got)
	if !on {
		mutedf(stdout, appsSetPolicyWhileOff)
	}
	return nil
}

// appsSetPolicyChange sends the policy request and returns the policy in
// force: at once for a tightening, or once the owner has approved a
// loosening with their passkey.
func appsSetPolicyChange(ctx context.Context, sess *apiSession, acct apiAcct, app string, req apiInteractivePolicyReq) (apiInteractivePolicyResp, error) {
	got, ap, err := sess.setInteractivePolicy(ctx, acct, app, req)
	if err != nil {
		return apiInteractivePolicyResp{}, fmt.Errorf(appsSetError, err)
	}
	if ap == nil {
		return got, nil
	}
	return awaitInteractiveApproval(ctx, sess, acct, app, *ap)
}

// awaitInteractiveApproval prints the settings approval's link and code and
// polls until it is approved (the policy now in force), denied, expired or
// cancelled. Ctrl-C (or ctx ending) cancels it in the console and ends the
// command with exit 130. A poll that gets no answer is tried again; one the
// console refuses ends the wait.
func awaitInteractiveApproval(ctx context.Context, sess *apiSession, acct apiAcct, app string, ap apiInteractiveApproval) (apiInteractivePolicyResp, error) {
	fmt.Fprintf(approvalOut, appsSetApprovalPrompt+"\n", app, ap.URL, ap.Code)
	wctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	limit := time.NewTimer(approvalWaitMax)
	defer limit.Stop()
	tick := time.NewTicker(approvalPollEvery)
	defer tick.Stop()
	for {
		select {
		case <-wctx.Done():
			reportCtrlC(app, cancelApproval(ctx, sess, acct, app, ap.ID))
			return apiInteractivePolicyResp{}, exitCode(130)
		case <-limit.C:
			// Only an answer that rules the change out says nothing changed
			// (whole-branch review R2 P2-1): a cancel that got no answer
			// leaves the outcome unknown, and says so.
			switch st := cancelApproval(ctx, sess, acct, app, ap.ID); {
			case st.State == approvalStateApproved && st.Policy != nil:
				fmt.Fprintf(approvalOut, appsSetApprovalApproved+"\n", app)
				return *st.Policy, nil
			case st.State == approvalStateCancelled, st.State == approvalStateDenied, st.State == approvalStateExpired:
				return apiInteractivePolicyResp{}, fmt.Errorf(appsSetApprovalExpired, app)
			default:
				return apiInteractivePolicyResp{}, fmt.Errorf(appsSetApprovalCancelUnknown, app, app)
			}
		case <-tick.C:
		}
		pctx, cancel := context.WithTimeout(wctx, approvalPollTimeout)
		st, err := sess.pollInteractiveApproval(pctx, acct, app, ap.ID)
		cancel()
		var refused *approvalRefusedError
		switch {
		case errors.As(err, &refused):
			return apiInteractivePolicyResp{}, fmt.Errorf(appsSetError, refused.err)
		case err != nil:
			continue // no answer: the next tick tries again
		}
		switch st.State {
		case approvalStatePending:
			continue
		case approvalStateApproved:
			if st.Policy == nil {
				return apiInteractivePolicyResp{}, fmt.Errorf(appsSetUnreadable, errors.New(appsSetApprovalNoPolicy))
			}
			fmt.Fprintf(approvalOut, appsSetApprovalApproved+"\n", app)
			return *st.Policy, nil
		case approvalStateDenied:
			return apiInteractivePolicyResp{}, fmt.Errorf(appsSetApprovalDenied, app)
		case approvalStateExpired:
			return apiInteractivePolicyResp{}, fmt.Errorf(appsSetApprovalExpired, app)
		case approvalStateCancelled:
			return apiInteractivePolicyResp{}, fmt.Errorf(appsSetApprovalCancelled, app, st.Reason)
		}
		return apiInteractivePolicyResp{}, fmt.Errorf(appsSetApprovalUnknown, st.State)
	}
}

// cancelApproval cancels settings approval id in the console, on its own
// deadline: ctx may be the one Ctrl-C ended, and returns the console's
// answer. A failure is said, not fatal, and answers the zero state; the
// approval lapses on its own.
func cancelApproval(ctx context.Context, sess *apiSession, acct apiAcct, app, id string) apiInteractiveApprovalState {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), approvalPollTimeout)
	defer cancel()
	st, err := sess.cancelInteractiveApproval(cctx, acct, app, id)
	if err != nil {
		fmt.Fprintf(approvalOut, appsSetApprovalCancelFailed+"\n", err)
		return apiInteractiveApprovalState{}
	}
	return st
}

// reportCtrlC says how a Ctrl-C ended, by the console's answer to the
// cancel (st): nothing changed, the change was approved first and applied
// (its policy follows on stdout), or nobody can say. Only a state that
// rules the change out says nothing changed.
func reportCtrlC(app string, st apiInteractiveApprovalState) {
	switch {
	case st.State == approvalStateCancelled, st.State == approvalStateDenied, st.State == approvalStateExpired:
		fmt.Fprintln(approvalOut, appsSetApprovalYouCancelled)
	case st.State == approvalStateApproved && st.Policy != nil:
		fmt.Fprintf(approvalOut, appsSetApprovalApprovedFirst+"\n", app)
		printInteractivePolicy(stdout, app, *st.Policy)
	default:
		fmt.Fprintf(approvalOut, appsSetApprovalCancelUnknown+"\n", app, app)
	}
}

// printInteractivePolicy states the policy in force (§6.4): who approves a
// session, and how long it may last.
func printInteractivePolicy(w io.Writer, app string, p apiInteractivePolicyResp) {
	switch {
	case p.Passkey != nil && !*p.Passkey:
		fmt.Fprintf(w, appsSetPolicyPasskeyOff+"\n", app)
	case p.OwnerApproval:
		fmt.Fprintf(w, appsSetPolicyOwnerOn+"\n", app)
	default:
		fmt.Fprintf(w, appsSetPolicyPasskeyOn+"\n", app)
	}
	if p.LimitSeconds > 0 {
		fmt.Fprintf(w, appsSetPolicyLimit+"\n", app, limitWords(p.LimitSeconds))
	} else {
		fmt.Fprintf(w, appsSetPolicyNoLimit+"\n", app)
	}
}

// limitWords is a session limit in words: "30 minutes", "2 hours", "1
// hour and 30 minutes".
func limitWords(sec int) string {
	h, m := sec/3600, sec%3600/60
	var parts []string
	switch {
	case h == 1:
		parts = append(parts, appsSetLimitHour)
	case h > 1:
		parts = append(parts, fmt.Sprintf(appsSetLimitHours, h))
	}
	switch {
	case m == 1:
		parts = append(parts, appsSetLimitMinute)
	case m > 1 || h == 0:
		parts = append(parts, fmt.Sprintf(appsSetLimitMinutes, m))
	}
	return strings.Join(parts, appsSetLimitJoin)
}
