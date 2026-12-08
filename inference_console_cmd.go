package main

// carlos inference's console verbs (inference plan 4 Task 9; spec §12):
// enable, disable, status and models for members; credit (and credit
// wait), alias set, price set and authority recover for system operators.
// Each is a clireg child of plan 3's inference node (R4) that parses its
// own flags on a ContinueOnError flag set and returns its error (AGENTS.md
// "Writing Go here"); none exits. The doors are internal/console's
// apiinference.go and apiinference_ops.go: money travels as decimal
// strings both ways, and a 202 carries a message and no revision. Every
// word printed is approved copy (inference_console_copy.go); the layouts
// are the copy note's section A.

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
	"strings"
	"time"
)

const (
	// inferenceConsoleHelp is --console's help, the wording the other
	// console verbs use.
	inferenceConsoleHelp = "console to act through (default: the only logged-in one)"
	// inferenceSystemPath is the operator doors' root.
	inferenceSystemPath = "/api/cli/system/inference"
	// inferenceAnswerLimit is the most bytes of a status answer read: an
	// account's apps and their routes can pass getJSON's 1 MiB.
	inferenceAnswerLimit = 8 << 20
	// The credit wait (spec §8.8 "Waiting for the fold"): a poll every 5
	// seconds for up to 2 minutes.
	inferenceCreditEvery = 5 * time.Second
	inferenceCreditPolls = 24
)

// inferenceCreditTicker is the credit wait's ticker, a seam for tests.
var inferenceCreditTicker = func() (<-chan time.Time, func()) {
	t := time.NewTicker(inferenceCreditEvery)
	return t.C, t.Stop
}

// ---- the doors' answers, as this client reads them -------------------------

type infRow struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type infRoute struct {
	Host  string `json:"host"`
	State string `json:"state"`
	Error string `json:"error"`
}

type infDeployment struct {
	Gateway             string   `json:"gateway"`
	BoxExpected         string   `json:"box_expected"`
	BoxSeen             string   `json:"box_seen"`
	CutOffTitle         string   `json:"cut_off_title"`
	CutOff              []infRow `json:"cut_off"`
	Behind              bool     `json:"behind"`
	BehindSince         string   `json:"behind_since"`
	LastRecover         string   `json:"last_recover"`
	LastDetectedRestore string   `json:"last_detected_restore"`
	PublishedRevision   uint64   `json:"published_revision"`
	PublishedAt         string   `json:"published_at"`
	PublishOwed         bool     `json:"publish_owed"`
	PublisherOff        bool     `json:"publisher_off"`
	Lines               []string `json:"lines"`
}

type infSwitch struct {
	App         string   `json:"app"`
	Enabled     bool     `json:"enabled"`
	Identity    string   `json:"identity"`
	Changed     bool     `json:"changed"`
	Message     string   `json:"message"`
	CutOffTitle string   `json:"cut_off_title"`
	CutOff      []infRow `json:"cut_off"`
}

type infAppStatus struct {
	App             string        `json:"app"`
	Enabled         bool          `json:"enabled"`
	Identity        string        `json:"identity"`
	Phase           string        `json:"phase"`
	EnabledAt       string        `json:"enabled_at"`
	Adopted         []infRoute    `json:"adopted"`
	Drifted         bool          `json:"drifted"`
	CleanupError    string        `json:"cleanup_error"`
	CleanupFailedAt string        `json:"cleanup_failed_at"`
	Lines           []string      `json:"lines"`
	Deployment      infDeployment `json:"deployment"`
}

type infAccountStatus struct {
	Account        string         `json:"account"`
	Currency       string         `json:"currency"`
	Balance        string         `json:"balance"`
	BalanceState   string         `json:"balance_state"`
	OpenGrants     int            `json:"open_grants"`
	HeartbeatAge   string         `json:"heartbeat_age"`
	HeartbeatStale bool           `json:"heartbeat_stale"`
	LastReadAge    string         `json:"last_read_age"`
	LeaseLive      bool           `json:"lease_live"`
	Unapplied      []string       `json:"unapplied"`
	Refused        []string       `json:"refused"`
	Unknown        int            `json:"unknown"`
	Apps           []infAppStatus `json:"apps"`
	Deployment     infDeployment  `json:"deployment"`
}

type infModel struct {
	Alias            string   `json:"alias"`
	Input            string   `json:"input"`
	CachedInput      string   `json:"cached_input"`
	Output           string   `json:"output"`
	MaxTokensDefault int64    `json:"max_tokens_default"`
	MaxTokensCap     int64    `json:"max_tokens_cap"`
	ReasoningEfforts []string `json:"reasoning_efforts"`
}

type infModels struct {
	Currency       string     `json:"currency"`
	BillingStandIn bool       `json:"billing_stand_in"`
	Models         []infModel `json:"models"`
	Message        string     `json:"message"`
}

// infSaved is what an operator write door answers after its commit: the
// revision it published at, or on a 202 the message and no revision.
type infSaved struct {
	Revision uint64 `json:"revision"`
	Message  string `json:"message"`
}

type infCreditReq struct {
	Account  string `json:"account"`
	Amount   string `json:"amount"`
	Currency string `json:"currency,omitempty"`
	Note     string `json:"note,omitempty"`
}

type infCredit struct {
	ID       string `json:"id"`
	Account  string `json:"account"`
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
	infSaved
}

type infCreditWait struct {
	State    string `json:"state"`
	Balance  string `json:"balance"`
	Currency string `json:"currency"`
}

// infAlias is the alias door's body, and its answer's echo.
type infAlias struct {
	Vendor           string   `json:"vendor"`
	Model            string   `json:"model"`
	InputCap         int64    `json:"input_cap"`
	MaxTokensDefault int64    `json:"max_tokens_default"`
	MaxTokensCap     int64    `json:"max_tokens_cap"`
	Reasoning        bool     `json:"reasoning"`
	Efforts          []string `json:"efforts"`
	ReasoningInCap   bool     `json:"reasoning_in_cap"`
}

type infAliasAnswer struct {
	Name string `json:"name"`
	infAlias
	infSaved
}

type infPriceReq struct {
	Currency    string `json:"currency,omitempty"`
	Vendor      bool   `json:"vendor,omitempty"`
	Input       string `json:"input"`
	Output      string `json:"output"`
	CachedInput string `json:"cached_input,omitempty"`
}

type infPriceAnswer struct {
	Alias       string `json:"alias"`
	Currency    string `json:"currency"`
	Input       string `json:"input"`
	CachedInput string `json:"cached_input"`
	Output      string `json:"output"`
	Version     int64  `json:"version"`
	infSaved
}

// infVendorCurrency is the price door's currency for the vendor's cost.
const infVendorCurrency = "vendor"

// ---- shared steps -----------------------------------------------------------

// inferenceFlags is a verb's flag set: errors returned, usage the
// approved line.
func inferenceFlags(name, usage string) *flag.FlagSet {
	fs := flag.NewFlagSet("inference "+name, flag.ContinueOnError)
	fs.Usage = flagUsage(fs, usage)
	return fs
}

// inferenceParse parses args, flags and positionals interspersed. done is
// true when the verb ends here: after -h (nil) or a bad flag, which the
// flag set has printed with the usage (exit 2).
func inferenceParse(fs *flag.FlagSet, args []string) (pos []string, done bool, err error) {
	pos, err = parseInterspersed(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		return nil, true, nil
	}
	if err != nil {
		return nil, true, exitCode(2)
	}
	return pos, false, nil
}

// inferenceUsageExit prints the verb's usage for a stray or missing
// positional and ends with exit 2.
func inferenceUsageExit(fs *flag.FlagSet) error {
	fs.Usage()
	return exitCode(2)
}

// inferenceSession is the console the verb acts through. Bucket mode, or
// no sign-in at all, is cli.needs_console.
func inferenceSession(verb, consoleFlag string) (*apiSession, error) {
	sess, err := resolveMode(consoleFlag)
	if errors.Is(err, errNoDeploymentTarget) {
		return nil, fmt.Errorf(infCliNeedsConsole, verb)
	}
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, fmt.Errorf(infCliNeedsConsole, verb)
	}
	return sess, nil
}

// inferenceAccount is the account a member verb names: --account or
// --account-id as typed, else the session's default. The default's
// "account: ..." note goes to stderr, so -json's stdout is the body alone.
func inferenceAccount(ctx context.Context, sess *apiSession, raw, rawID *string) (apiAcct, error) {
	acct, err := apiAccountErr(raw, rawID)
	if err != nil || acct.Seg != "" {
		return acct, err
	}
	orig := stdout
	stdout = os.Stderr
	defer func() { stdout = orig }()
	return sess.defaultAccount(ctx)
}

// inferenceAccountPath is /api/cli/accounts/{account}/inference plus tail.
func inferenceAccountPath(a apiAcct, tail string) string {
	p := "/api/cli/accounts/" + url.PathEscape(a.Seg) + "/inference" + tail
	if a.Exact {
		p += "?exact=sqid"
	}
	return p
}

// inferenceAnswer checks a door's answer: a 2xx is nil, anything else the
// door's own refusal, or apiErrorFromBody's reading of it.
func inferenceAnswer(status int, body []byte, err error) error {
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return apiErrorFromBody(status, body)
	}
	return nil
}

// inferenceDecode reads a 2xx body into v.
func inferenceDecode(body []byte, v any) error {
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("the console's inference answer does not parse: %w", err)
	}
	return nil
}

// ---- enable and disable -----------------------------------------------------

// inferenceSwitchFlags are enable's and disable's flags.
type inferenceSwitchFlags struct {
	fs                 *flag.FlagSet
	app, raw, rawID    *string
	console            *string
	asJSON             *bool
	verb, usage, route string
}

func newInferenceSwitchFlags(verb, usage string) *inferenceSwitchFlags {
	f := &inferenceSwitchFlags{fs: inferenceFlags(verb, usage), verb: verb, usage: usage, route: "/inference/" + verb}
	f.app = appFlag(f.fs, infFlagApp)
	f.raw, f.rawID, _ = accountFlags(f.fs)
	f.asJSON = f.fs.Bool("json", false, infFlagJson)
	f.console = consoleOption(f.fs, inferenceConsoleHelp)
	return f
}

// runInferenceEnable is `carlos inference enable -app <app>`.
func runInferenceEnable(args []string) error {
	return runInferenceSwitch(newInferenceSwitchFlags("enable", infUsageEnable), args, printInferenceEnable)
}

// runInferenceDisable is `carlos inference disable -app <app>`.
func runInferenceDisable(args []string) error {
	return runInferenceSwitch(newInferenceSwitchFlags("disable", infUsageDisable), args, printInferenceDisable)
}

func runInferenceSwitch(f *inferenceSwitchFlags, args []string, print func(io.Writer, string, int, infSwitch)) error {
	pos, done, err := inferenceParse(f.fs, args)
	if done {
		return err
	}
	if len(pos) != 0 {
		return inferenceUsageExit(f.fs)
	}
	app := strings.TrimSpace(*f.app)
	if app == "" {
		return fmt.Errorf(infCliNeedsFlag, f.verb, "-app")
	}
	sess, err := inferenceSession(f.verb, *f.console)
	if err != nil {
		return err
	}
	ctx := context.Background()
	acct, err := inferenceAccount(ctx, sess, f.raw, f.rawID)
	if err != nil {
		return err
	}
	status, body, err := sess.postJSON(ctx, apiPath(acct, app, f.route), struct{}{})
	if err := inferenceAnswer(status, body, err); err != nil {
		return err
	}
	if *f.asJSON {
		return writeUsageBody(stdout, body)
	}
	var a infSwitch
	if err := inferenceDecode(body, &a); err != nil {
		return err
	}
	print(stdout, app, status, a)
	return nil
}

// printInferenceEnable is enable's layout: the state, the identity and
// where the key went, then how routes pick it up.
func printInferenceEnable(w io.Writer, app string, status int, a infSwitch) {
	if a.Changed {
		fmt.Fprintf(w, infEnableDone+"\n", app)
	} else {
		fmt.Fprintf(w, infEnableAlready+"\n", app)
	}
	infRows(w, "  ", 12, [][2]string{
		{infLabelIdentity, a.Identity},
		{infLabelDelivered, infEnableDeliveredValue},
	})
	if status == http.StatusAccepted && a.Message != "" {
		infWarn(w, "", a.Message)
		return
	}
	if a.Changed {
		infWrap(w, "", "", infEnableNext)
		fmt.Fprintf(w, "  "+infEnableNextCmd+"\n", app)
	}
}

// printInferenceDisable is disable's layout: the state, then the cut-offs
// and the config line; on a 202 the door's line in their place.
func printInferenceDisable(w io.Writer, app string, status int, a infSwitch) {
	if !a.Changed && status == http.StatusOK {
		fmt.Fprintf(w, infDisableAlready+"\n", app)
		return
	}
	fmt.Fprintf(w, infDisableDone+"\n", app)
	if status == http.StatusAccepted && a.Message != "" {
		infWarn(w, "", a.Message)
		return
	}
	infCutOffs(w, a.CutOffTitle, a.CutOff)
	fmt.Fprintln(w, infDisableUnset)
}

// infCutOffs prints the three disable cut-offs under their title.
func infCutOffs(w io.Writer, title string, rows []infRow) {
	if title == "" || len(rows) == 0 {
		return
	}
	fmt.Fprintln(w, title)
	pairs := make([][2]string, 0, len(rows))
	for _, r := range rows {
		pairs = append(pairs, [2]string{r.Label, r.Value})
	}
	infRows(w, "  ", 24, pairs)
}

// ---- status -----------------------------------------------------------------

// runInferenceStatus is `carlos inference status [-app <app>]`: one app's
// key and routes, or the account's balance and apps.
func runInferenceStatus(args []string) error {
	fs := inferenceFlags("status", infUsageStatus)
	app := appFlag(fs, infFlagApp)
	raw, rawID, _ := accountFlags(fs)
	asJSON := fs.Bool("json", false, infFlagJson)
	con := consoleOption(fs, inferenceConsoleHelp)
	pos, done, err := inferenceParse(fs, args)
	if done {
		return err
	}
	if len(pos) != 0 {
		return inferenceUsageExit(fs)
	}
	sess, err := inferenceSession("status", *con)
	if err != nil {
		return err
	}
	ctx := context.Background()
	acct, err := inferenceAccount(ctx, sess, raw, rawID)
	if err != nil {
		return err
	}
	name := strings.TrimSpace(*app)
	path := inferenceAccountPath(acct, "")
	if name != "" {
		path = apiPath(acct, name, "/inference")
	}
	status, body, err := sess.getJSONLimit(ctx, path, inferenceAnswerLimit)
	if err := inferenceAnswer(status, body, err); err != nil {
		return err
	}
	if *asJSON {
		return writeUsageBody(stdout, body)
	}
	if name != "" {
		var a infAppStatus
		if err := inferenceDecode(body, &a); err != nil {
			return err
		}
		printInferenceAppStatus(stdout, name, a)
		return nil
	}
	var a infAccountStatus
	if err := inferenceDecode(body, &a); err != nil {
		return err
	}
	printInferenceAccountStatus(stdout, a)
	return nil
}

// infDeploymentLines prints the deployment's status lines right under
// line 1: d.behind with behind_since after it, the other lines the console
// words (no gateway, no box, unsignable), and a publication owed.
func infDeploymentLines(w io.Writer, d infDeployment) {
	for i, l := range d.Lines {
		infWarn(w, "", l)
		if i == 0 && d.Behind && d.BehindSince != "" {
			fmt.Fprintf(w, infStatusBehindSince+"\n", d.BehindSince)
		}
	}
	if d.PublishOwed {
		infWarn(w, "", infStatusPublishOwed)
	}
}

// infBoxValue is the gateway box row's value: the label the heartbeats
// show beside the one the console expects.
func infBoxValue(d infDeployment) (string, bool) {
	switch {
	case d.BoxExpected == "" && d.BoxSeen == "":
		return infBoxUnsetNone, false
	case d.BoxExpected == "":
		return fmt.Sprintf(infBoxUnset, d.BoxSeen), false
	case d.BoxSeen == "":
		return fmt.Sprintf(infBoxUnseen, d.BoxExpected), false
	case d.BoxSeen == d.BoxExpected:
		return fmt.Sprintf(infBoxSame, d.BoxExpected), false
	}
	return fmt.Sprintf(infBoxOther, d.BoxSeen, d.BoxExpected), true
}

// infRouteValue is one route's state in approved words; warn marks a
// failed or undeliverable route.
func infRouteValue(r infRoute) (value string, warn bool) {
	switch r.State {
	case "adopted":
		return infRouteAdopted, false
	case "hibernating":
		return infRouteHibernating, false
	case "restart-failed":
		return fmt.Sprintf(infRouteRestartFailed, r.Error), true
	case "agent-too-old":
		return infRouteAgentTooOld, false
	case "no-delivery":
		return infRouteNoDelivery, true
	}
	return infRoutePending, false
}

// printInferenceAppStatus is app status: the state first, the lines that
// need attention, then the key and its routes (enabled), the deployment,
// and the disable cut-offs (enabled or disabled).
func printInferenceAppStatus(w io.Writer, app string, a infAppStatus) {
	d := a.Deployment
	switch {
	case a.Enabled:
		fmt.Fprintf(w, infStatusHeadEnabled+"\n", app)
	case a.Phase != "":
		fmt.Fprintf(w, infStatusHeadDisabled+"\n", app)
	default:
		fmt.Fprintf(w, infStatusHeadNotEnabled+"\n", app)
	}
	for _, l := range a.Lines {
		infWarn(w, "", l)
	}
	infDeploymentLines(w, d)
	if a.Phase != "" && a.Phase != "done" {
		switch {
		case a.Enabled:
			fmt.Fprintln(w, infStatusTurningOn)
		case d.PublisherOff:
			// No tick finishes it here: disable again does (Fable final P2-1).
			infWrap(w, "", "", fmt.Sprintf(infStatusTurningOffRerun, app))
		default:
			fmt.Fprintln(w, infStatusTurningOff)
		}
	}
	if a.CleanupError != "" {
		cleanup := infStatusCleanupFailing
		if d.PublisherOff {
			cleanup = infStatusCleanupFailed
		}
		infWarn(w, "", fmt.Sprintf(cleanup, a.CleanupFailedAt, a.CleanupError))
	}
	if a.Phase == "" {
		// Never enabled: no key, so nothing to cut off.
		if d.Gateway != "" {
			fmt.Fprintf(w, infStatusEnableHint+"\n", app)
		}
		return
	}
	// The key and its routes are an enabled app's; a disabled one keeps
	// the deployment's rows and the cut-offs, which say how long its old
	// key can still work (spec §5.3; Astra Task 9 r1 #3).
	if a.Enabled {
		infAppKeyRows(w, a)
	}
	if d.Gateway != "" {
		infRows(w, "  ", 16, [][2]string{{infLabelGateway, d.Gateway}})
		box, warn := infBoxValue(d)
		infRowWarn(w, "  ", 16, infLabelGatewayBox, box, warn)
		pub := infPublishedNever
		if d.PublishedRevision > 0 {
			pub = fmt.Sprintf(infPublishedValue, d.PublishedRevision, d.PublishedAt)
		}
		infRows(w, "  ", 16, [][2]string{{infLabelPublished, pub}})
	}
	if d.Behind {
		infRows(w, "  ", 24, infRecoveryRows(d))
	}
	infCutOffs(w, d.CutOffTitle, d.CutOff)
}

// infAppKeyRows are an enabled app's identity, enabled time and routes.
func infAppKeyRows(w io.Writer, a infAppStatus) {
	infRows(w, "  ", 16, [][2]string{{infLabelIdentity, a.Identity}, {infLabelEnabledAt, a.EnabledAt}})
	if len(a.Adopted) == 0 {
		infRows(w, "  ", 16, [][2]string{{infLabelRoutes, infStatusNoRoutes}})
		return
	}
	fmt.Fprintln(w, "  "+infLabelRoutes)
	for _, r := range a.Adopted {
		v, warn := infRouteValue(r)
		infRowWarn(w, "    ", 24, r.Host, v, warn)
	}
}

// infRecoveryRows are the last recover and last detected restore rows.
func infRecoveryRows(d infDeployment) [][2]string {
	last, restore := infValueNever, infValueNoneDetected
	if d.LastRecover != "" {
		last = d.LastRecover
	}
	if d.LastDetectedRestore != "" {
		restore = d.LastDetectedRestore
	}
	return [][2]string{{infLabelLastRecover, last}, {infLabelLastRestore, restore}}
}

// infAppSummary is one app's line in account status: drifted over
// changing over adopted or no routes; disabled for a finished disable.
func infAppSummary(a infAppStatus) string {
	switch {
	case a.Drifted:
		return infAppDrifted
	case a.Phase != "done":
		return infAppChanging
	case !a.Enabled:
		return infAppDisabled
	case len(a.Adopted) == 0:
		return infAppNoRoutes
	}
	n := 0
	for _, r := range a.Adopted {
		if r.State == "adopted" {
			n++
		}
	}
	return fmt.Sprintf(infAppAdopted, n, len(a.Adopted))
}

// infBalanceValue is the balance row's value by balance_state.
func infBalanceValue(a infAccountStatus) string {
	switch a.BalanceState {
	case "known":
		return a.Balance + " " + a.Currency
	case "not-listed":
		return infAcctBalanceNotListed
	}
	return infAcctBalanceUnknown
}

// printInferenceAccountStatus is account status: the caller's own
// account's figures from the gateway's heartbeat, its apps, and the
// deployment.
func printInferenceAccountStatus(w io.Writer, a infAccountStatus) {
	const indent, width = "  ", 24
	d := a.Deployment
	fmt.Fprintf(w, infAcctHead+"\n", a.Account)
	switch {
	case a.HeartbeatStale:
		infWarn(w, "", infAcctStale)
	case a.HeartbeatAge != "" && !a.LeaseLive:
		// A fresh heartbeat whose gateway's last bucket read is past the
		// lease (or never happened): it is serving nothing (spec §5.3, §12;
		// Astra final P2-4). A stale heartbeat cannot say, so it gets the
		// stale line alone.
		infWarn(w, "", infAcctLeaseLapsed)
	}
	infDeploymentLines(w, d)
	currency := a.Currency
	if currency == "" {
		currency = infAcctCurrencyUnset
	}
	rows := [][2]string{
		{infLabelCurrency, currency},
		{infLabelBalance, infBalanceValue(a)},
		{infLabelOpenGrants, fmt.Sprint(a.OpenGrants)},
	}
	if a.HeartbeatAge != "" {
		rows = append(rows, [2]string{infLabelHeartbeat, fmt.Sprintf(infAcctHeartbeatValue, a.HeartbeatAge, d.BoxExpected)})
		read := infValueNever
		if a.LastReadAge != "" {
			read = fmt.Sprintf(infAcctBucketReadValue, a.LastReadAge)
		}
		rows = append(rows, [2]string{infLabelBucketRead, read})
	}
	infRows(w, indent, width, rows)
	infIDRows(w, indent, width, infLabelUnapplied, a.Unapplied, infAcctUnappliedNone)
	if a.Unknown > 0 {
		infWrap(w, indent, indent, fmt.Sprintf(infAcctUnknown, a.Unknown))
	}
	if len(a.Refused) > 0 {
		infIDRows(w, indent, width, infLabelRefused, a.Refused, "")
	}
	if len(a.Apps) > 0 {
		fmt.Fprintln(w, indent+infLabelApps)
		for _, app := range a.Apps {
			infRows(w, "    ", width-2, [][2]string{{app.App, infAppSummary(app)}})
		}
	}
	if d.Gateway != "" {
		infRows(w, indent, width, [][2]string{{infLabelGateway, d.Gateway}})
		box, warn := infBoxValue(d)
		infRowWarn(w, indent, width, infLabelGatewayBox, box, warn)
	}
	infRows(w, indent, width, infRecoveryRows(d))
}

// infIDRows is a label with one credit id per line, or none.
func infIDRows(w io.Writer, indent string, width int, label string, ids []string, none string) {
	if len(ids) == 0 {
		infRows(w, indent, width, [][2]string{{label, none}})
		return
	}
	rows := [][2]string{{label, ids[0]}}
	for _, id := range ids[1:] {
		rows = append(rows, [2]string{"", id})
	}
	infRows(w, indent, width, rows)
}

// ---- models -----------------------------------------------------------------

// runInferenceModels is `carlos inference models`: the models the account
// can call, priced per million tokens in its currency.
func runInferenceModels(args []string) error {
	fs := inferenceFlags("models", infUsageModels)
	raw, rawID, _ := accountFlags(fs)
	asJSON := fs.Bool("json", false, infFlagJson)
	con := consoleOption(fs, inferenceConsoleHelp)
	pos, done, err := inferenceParse(fs, args)
	if done {
		return err
	}
	if len(pos) != 0 {
		return inferenceUsageExit(fs)
	}
	sess, err := inferenceSession("models", *con)
	if err != nil {
		return err
	}
	ctx := context.Background()
	acct, err := inferenceAccount(ctx, sess, raw, rawID)
	if err != nil {
		return err
	}
	status, body, err := sess.getJSONLimit(ctx, inferenceAccountPath(acct, "/models"), inferenceAnswerLimit)
	if err := inferenceAnswer(status, body, err); err != nil {
		return err
	}
	if *asJSON {
		return writeUsageBody(stdout, body)
	}
	var a infModels
	if err := inferenceDecode(body, &a); err != nil {
		return err
	}
	printInferenceModels(stdout, a)
	return nil
}

// printInferenceModels is models' layout: the currency, then one row per
// model, columns three spaces apart.
func printInferenceModels(w io.Writer, a infModels) {
	if a.Currency == "" {
		infWrap(w, "", "", a.Message)
		return
	}
	if len(a.Models) == 0 {
		fmt.Fprintf(w, infModelsNonePriced+"\n", a.Currency)
	} else {
		fmt.Fprintf(w, infModelsHead+"\n", a.Currency)
	}
	if a.BillingStandIn {
		infWrap(w, "", "", fmt.Sprintf(infModelsBillingStandin, a.Currency))
	}
	if len(a.Models) == 0 {
		return
	}
	table := [][]string{{infModelsColModel, infModelsColInput, infModelsColCached, infModelsColOutput, infModelsColMax, infModelsColEfforts}}
	for _, m := range a.Models {
		efforts := infModelsNoReasoning
		if len(m.ReasoningEfforts) > 0 {
			efforts = strings.Join(m.ReasoningEfforts, ",")
		}
		table = append(table, []string{m.Alias, m.Input, m.CachedInput, m.Output,
			fmt.Sprintf(infModelsMaxValue, m.MaxTokensDefault, m.MaxTokensCap), efforts})
	}
	infTable(w, "  ", table)
}
