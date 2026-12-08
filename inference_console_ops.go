package main

// carlos inference's operator verbs (inference plan 4 Task 9): credit and
// credit wait, alias set, price set and authority recover, against the
// system operator doors (internal/console/apiinference_ops.go). Then the
// layout helpers every inference verb prints with.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// ---- credit -----------------------------------------------------------------

// runInferenceCredit is `carlos inference credit -account <sqid> -amount
// <n>`: save a credit, then wait for the gateway to apply it.
func runInferenceCredit(args []string) error {
	fs := inferenceFlags("credit", infUsageCredit)
	account := fs.String("account", "", infFlagCreditAccount)
	amount := fs.String("amount", "", infFlagAmount)
	currency := fs.String("currency", "", infFlagCurrency)
	note := fs.String("note", "", infFlagNote)
	noWait := fs.Bool("no-wait", false, infFlagNoWait)
	con := consoleOption(fs, inferenceConsoleHelp)
	pos, done, err := inferenceParse(fs, args)
	if done {
		return err
	}
	if len(pos) != 0 {
		return inferenceUsageExit(fs)
	}
	req := infCreditReq{Account: strings.TrimSpace(*account), Amount: strings.TrimSpace(*amount),
		Currency: strings.TrimSpace(*currency), Note: *note}
	switch {
	case req.Account == "":
		return fmt.Errorf(infCliNeedsFlag, "credit", "-account")
	case req.Amount == "":
		return fmt.Errorf(infCliNeedsFlag, "credit", "-amount")
	}
	sess, err := inferenceSession("credit", *con)
	if err != nil {
		return err
	}
	ctx := context.Background()
	status, body, err := sess.postJSON(ctx, inferenceSystemPath+"/credits", req)
	if err := inferenceAnswer(status, body, err); err != nil {
		return err
	}
	var a infCredit
	if err := inferenceDecode(body, &a); err != nil {
		return err
	}
	fmt.Fprintf(stdout, infCreditSaved+"\n", a.ID, a.Amount+" "+a.Currency, a.Account)
	if status == http.StatusAccepted && a.Message != "" {
		infWarn(stdout, "", a.Message)
	} else if *noWait {
		fmt.Fprintf(stdout, infPubDone+"\n", a.Revision)
	}
	if *noWait {
		return nil
	}
	return inferenceWaitCredit(ctx, sess, a.ID)
}

// runInferenceCreditWait is `carlos inference credit wait <id>`: the
// credit wait again, for a credit saved earlier.
func runInferenceCreditWait(args []string) error {
	fs := inferenceFlags("credit wait", infUsageCreditWait)
	con := consoleOption(fs, inferenceConsoleHelp)
	pos, done, err := inferenceParse(fs, args)
	if done {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return inferenceUsageExit(fs)
	}
	sess, err := inferenceSession("credit wait", *con)
	if err != nil {
		return err
	}
	return inferenceWaitCredit(context.Background(), sess, strings.TrimSpace(pos[0]))
}

// inferenceCreditBudget bounds the credit wait as a whole, polls
// included (Astra Task 9 r1 #1); a seam for tests.
var inferenceCreditBudget = 2 * time.Minute

// inferenceRecoverLimit is the most bytes of a recover answer read. The
// answer lists every credit recover imports from a signed list of up to
// authority.MaxWireBytes (16 MiB), so it can pass postJSON's 1 MiB; an
// answer past this is refused as too large, never read in part (Astra
// Task 9 r1 #2). A seam for tests.
var inferenceRecoverLimit int64 = 64 << 20

// inferenceWaitCredit polls the credit wait door every 5 seconds, within 2
// minutes in all (spec §8.8): applied prints the balance, refused says so
// and fails, and a credit still pending when the 2 minutes end, a poll
// outstanding included, prints the pending line, which names credit wait
// for the next check (decision 13).
func inferenceWaitCredit(ctx context.Context, sess *apiSession, id string) error {
	fmt.Fprintln(stdout, infCreditWaiting)
	ctx, cancel := context.WithTimeout(ctx, inferenceCreditBudget)
	defer cancel()
	tick, stop := inferenceCreditTicker()
	defer stop()
	path := inferenceSystemPath + "/credits/" + url.PathEscape(id)
	for range inferenceCreditPolls {
		select {
		case <-ctx.Done():
		case <-tick:
		}
		if ctx.Err() != nil {
			break
		}
		status, body, err := sess.getJSON(ctx, path)
		if err != nil && ctx.Err() != nil {
			break // the budget ended during the poll
		}
		if err := inferenceAnswer(status, body, err); err != nil {
			return err
		}
		var a infCreditWait
		if err := inferenceDecode(body, &a); err != nil {
			return err
		}
		switch a.State {
		case "applied":
			fmt.Fprintf(stdout, infCreditApplied+"\n", a.Balance+" "+a.Currency)
			return nil
		case "refused":
			infWarn(stdout, "", infCreditRefused)
			return exitCode(1)
		}
	}
	infWrap(stdout, "", "", fmt.Sprintf(infCreditPending, id))
	return nil
}

// ---- alias set --------------------------------------------------------------

// runInferenceAliasSet is `carlos inference alias set <name> ...`.
func runInferenceAliasSet(args []string) error {
	fs := inferenceFlags("alias set", infUsageAlias)
	var a infAlias
	fs.StringVar(&a.Vendor, "vendor", "", infFlagVendor)
	fs.StringVar(&a.Model, "model", "", infFlagModel)
	fs.Int64Var(&a.InputCap, "input-cap", 0, infFlagInputCap)
	fs.Int64Var(&a.MaxTokensDefault, "max-tokens", 0, infFlagMaxTokens)
	fs.Int64Var(&a.MaxTokensCap, "max-tokens-cap", 0, infFlagMaxTokensCap)
	fs.BoolVar(&a.Reasoning, "reasoning", false, infFlagReasoning)
	efforts := fs.String("efforts", "", infFlagEfforts)
	fs.BoolVar(&a.ReasoningInCap, "reasoning-in-cap", false, infFlagReasoningInCap)
	con := consoleOption(fs, inferenceConsoleHelp)
	pos, done, err := inferenceParse(fs, args)
	if done {
		return err
	}
	switch {
	case len(pos) == 0:
		return errors.New(infCliAliasNeedsName)
	case len(pos) > 1:
		return inferenceUsageExit(fs)
	}
	name := strings.TrimSpace(pos[0])
	set := inferenceFlagsSet(fs)
	for _, f := range []string{"vendor", "model", "input-cap", "max-tokens", "max-tokens-cap"} {
		if !set[f] {
			return fmt.Errorf(infCliNeedsFlag, "alias set", "-"+f)
		}
	}
	// The door refuses this too; the CLI says so before any request.
	if a.Reasoning && !a.ReasoningInCap {
		return errors.New(infBReasoningNeedsCap)
	}
	a.Efforts = []string{}
	for e := range strings.SplitSeq(*efforts, ",") {
		if e = strings.TrimSpace(e); e != "" {
			a.Efforts = append(a.Efforts, e)
		}
	}
	sess, err := inferenceSession("alias set", *con)
	if err != nil {
		return err
	}
	status, body, err := sess.putJSON(context.Background(), inferenceSystemPath+"/aliases/"+url.PathEscape(name), a)
	if err := inferenceAnswer(status, body, err); err != nil {
		return err
	}
	var ans infAliasAnswer
	if err := inferenceDecode(body, &ans); err != nil {
		return err
	}
	printInferenceAlias(stdout, status, ans)
	return nil
}

// inferenceFlagsSet is the flags the command line set, by name.
func inferenceFlagsSet(fs *flag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}

// printInferenceAlias is alias set's echo, then the publication.
func printInferenceAlias(w io.Writer, status int, a infAliasAnswer) {
	fmt.Fprintf(w, infAliasSaved+"\n", a.Name)
	reasoning := infAliasReasoningNone
	if a.Reasoning {
		reasoning = fmt.Sprintf(infAliasReasoningValue, strings.Join(a.Efforts, ", "))
	}
	infRows(w, "  ", 14, [][2]string{
		{infLabelVendor, a.Vendor},
		{infLabelModel, a.Model},
		{infLabelInputCap, fmt.Sprintf(infAliasInputCapValue, a.InputCap)},
		{infLabelMaxTokens, fmt.Sprintf(infAliasMaxTokensValue, a.MaxTokensDefault, a.MaxTokensCap)},
		{infLabelReasoning, reasoning},
	})
	infPublished(w, status, a.infSaved)
}

// infPublished is a write's last line: the revision published, or on a
// 202 the door's saved-and-retrying line.
func infPublished(w io.Writer, status int, s infSaved) {
	if status == http.StatusAccepted && s.Message != "" {
		infWarn(w, "", s.Message)
		return
	}
	fmt.Fprintf(w, infPubDone+"\n", s.Revision)
}

// ---- price set --------------------------------------------------------------

// runInferencePriceSet is `carlos inference price set -alias <a>
// (-currency <c> | -vendor) -input <n> -output <n>`.
func runInferencePriceSet(args []string) error {
	fs := inferenceFlags("price set", infUsagePrice)
	alias := fs.String("alias", "", infFlagPriceAlias)
	var req infPriceReq
	fs.StringVar(&req.Currency, "currency", "", infFlagPriceCurrency)
	fs.BoolVar(&req.Vendor, "vendor", false, infFlagPriceVendor)
	fs.StringVar(&req.Input, "input", "", infFlagInput)
	fs.StringVar(&req.CachedInput, "cached-input", "", infFlagCachedInput)
	fs.StringVar(&req.Output, "output", "", infFlagOutput)
	con := consoleOption(fs, inferenceConsoleHelp)
	pos, done, err := inferenceParse(fs, args)
	if done {
		return err
	}
	if len(pos) != 0 {
		return inferenceUsageExit(fs)
	}
	name := strings.TrimSpace(*alias)
	req.Currency = strings.TrimSpace(req.Currency)
	switch {
	case name == "":
		return fmt.Errorf(infCliNeedsFlag, "price set", "-alias")
	case (req.Currency != "") == req.Vendor:
		return errors.New(infCliPriceOneOf)
	case strings.TrimSpace(req.Input) == "":
		return fmt.Errorf(infCliNeedsFlag, "price set", "-input")
	case strings.TrimSpace(req.Output) == "":
		return fmt.Errorf(infCliNeedsFlag, "price set", "-output")
	}
	sess, err := inferenceSession("price set", *con)
	if err != nil {
		return err
	}
	status, body, err := sess.putJSON(context.Background(), inferenceSystemPath+"/prices/"+url.PathEscape(name), req)
	if err := inferenceAnswer(status, body, err); err != nil {
		return err
	}
	var ans infPriceAnswer
	if err := inferenceDecode(body, &ans); err != nil {
		return err
	}
	printInferencePrice(stdout, status, ans)
	return nil
}

// printInferencePrice is price set's echo, then the publication.
func printInferencePrice(w io.Writer, status int, a infPriceAnswer) {
	if a.Currency == infVendorCurrency {
		fmt.Fprintf(w, infPriceVendorSaved+"\n", a.Alias)
	} else {
		fmt.Fprintf(w, infPriceSaved+"\n", a.Alias, a.Currency)
	}
	infRows(w, "  ", 16, [][2]string{
		{infLabelInput, fmt.Sprintf(infPricePerMillion, a.Input)},
		{infLabelCachedInput, fmt.Sprintf(infPricePerMillion, a.CachedInput)},
		{infLabelOutput, fmt.Sprintf(infPricePerMillion, a.Output)},
		{infLabelPriceVersion, fmt.Sprint(a.Version)},
	})
	infPublished(w, status, a.infSaved)
}

// ---- authority recover ------------------------------------------------------

type infRetiree struct {
	Account string `json:"account"`
	App     string `json:"app"`
}

type infRecoverTotal struct {
	Account  string `json:"account"`
	Credits  int    `json:"credits"`
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}

type infRecoverAlias struct {
	Name string `json:"name"`
	infAlias
}

type infRecoverPrice struct {
	Alias       string `json:"alias"`
	Currency    string `json:"currency"`
	Input       string `json:"input"`
	CachedInput string `json:"cached_input"`
	Output      string `json:"output"`
}

type infRecover struct {
	BucketRevision    uint64            `json:"bucket_revision"`
	DatabaseRevision  uint64            `json:"database_revision"`
	PublishRevision   uint64            `json:"publish_revision"`
	ObjectFound       bool              `json:"object_found"`
	ObjectError       string            `json:"object_error"`
	Retire            []infRetiree      `json:"retire"`
	Import            []struct{}        `json:"import"`
	ImportTotals      []infRecoverTotal `json:"import_totals"`
	Accounts          map[string]string `json:"accounts"`
	Aliases           []infRecoverAlias `json:"aliases"`
	PriceVersion      string            `json:"price_version"`
	Prices            []infRecoverPrice `json:"prices"`
	Confirmed         bool              `json:"confirmed"`
	PublishedRevision uint64            `json:"published_revision"`
	PublishError      string            `json:"publish_error"`
	Error             string            `json:"error"`
}

// runInferenceRecover is `carlos inference authority recover [-confirm]`:
// without -confirm the plan and the command to carry it out; with it, the
// recovery. A plan the console refuses prints, then one line per
// difference.
func runInferenceRecover(args []string) error {
	fs := inferenceFlags("authority recover", infUsageAuthority)
	confirm := fs.Bool("confirm", false, infFlagConfirm)
	con := consoleOption(fs, inferenceConsoleHelp)
	pos, done, err := inferenceParse(fs, args)
	if done {
		return err
	}
	if len(pos) != 0 {
		return inferenceUsageExit(fs)
	}
	sess, err := inferenceSession("authority recover", *con)
	if err != nil {
		return err
	}
	status, body, err := sess.postJSONLimit(context.Background(), inferenceSystemPath+"/authority/recover",
		struct {
			Confirm bool `json:"confirm"`
		}{*confirm}, inferenceRecoverLimit)
	if err == nil && status == http.StatusConflict {
		var a infRecover
		if derr := inferenceDecode(body, &a); derr == nil && a.Error != "" {
			printInferenceRecoverPlan(stdout, a)
			for l := range strings.SplitSeq(a.Error, "\n") {
				fmt.Fprintln(inferenceStderr, "carlos inference authority recover: "+l)
			}
			return exitCode(1)
		}
	}
	if err := inferenceAnswer(status, body, err); err != nil {
		return err
	}
	var a infRecover
	if err := inferenceDecode(body, &a); err != nil {
		return err
	}
	if !a.Confirmed {
		printInferenceRecoverPlan(stdout, a)
		fmt.Fprintln(stdout, infRecoverRun)
		fmt.Fprintln(stdout, "  "+infRecoverConfirmFor(sess.console))
		return nil
	}
	if a.PublishError != "" {
		infWarn(stdout, "", fmt.Sprintf(infRecoverPublishFailed, a.PublishError))
	} else {
		fmt.Fprintf(stdout, infRecoverDone+"\n", a.PublishedRevision)
	}
	if n := len(a.Retire); n > 0 {
		fmt.Fprintf(stdout, infRecoverDoneRetired+"\n", n)
	}
	if n := len(a.Import); n > 0 {
		fmt.Fprintf(stdout, infRecoverDoneImported+"\n", n)
	}
	return nil
}

// infRecoverConfirmFor is the confirm command a dry run prints: it names
// the console whose plan was shown, shell-quoted, with the --console
// spelling every other printed follow-up uses (carlos auth login --console),
// so a pasted confirm can never retire another deployment's keys unseen
// (Astra final P1-2).
func infRecoverConfirmFor(console string) string {
	return infRecoverConfirmCmd + " --console " + shellQuote(console)
}

// printInferenceRecoverPlan is the recover plan: the revisions, then each
// section with its rows under one shared first column.
func printInferenceRecoverPlan(w io.Writer, a infRecover) {
	fmt.Fprintln(w, infRecoverPlanHead)
	signed := infRecoverObjNone
	switch {
	case a.ObjectFound:
		signed = infRecoverObjVerified
	case a.ObjectError != "":
		signed = fmt.Sprintf(infRecoverObjBad, a.ObjectError)
	}
	infRows(w, "  ", 20, [][2]string{
		{infLabelBucketRev, fmt.Sprint(a.BucketRevision)},
		{infLabelConsoleRev, fmt.Sprint(a.DatabaseRevision)},
		{infLabelPublishesAs, fmt.Sprint(a.PublishRevision)},
		{infLabelSignedObject, signed},
	})
	accounts := make([]string, 0, len(a.Accounts))
	for k := range a.Accounts {
		accounts = append(accounts, k)
	}
	sort.Strings(accounts)
	first := 0
	for _, r := range a.Retire {
		first = max(first, len(r.Account))
	}
	for _, t := range a.ImportTotals {
		first = max(first, len(t.Account))
	}
	for _, k := range accounts {
		first = max(first, len(k))
	}
	for _, al := range a.Aliases {
		first = max(first, len(al.Name))
	}
	for _, p := range a.Prices {
		first = max(first, len(p.Alias))
	}
	width := first + 3

	var rows [][2]string
	for _, r := range a.Retire {
		rows = append(rows, [2]string{r.Account, r.App})
	}
	infRecoverSection(w, fmt.Sprintf(infRecoverRetireHead, len(a.Retire)), width, rows)
	rows = nil
	for _, t := range a.ImportTotals {
		rows = append(rows, [2]string{t.Account, fmt.Sprintf(infRecoverImportRow, t.Credits, t.Amount+" "+t.Currency)})
	}
	infRecoverSection(w, fmt.Sprintf(infRecoverImportHead, len(a.Import)), width, rows)
	rows = nil
	for _, k := range accounts {
		rows = append(rows, [2]string{k, a.Accounts[k]})
	}
	infRecoverSection(w, fmt.Sprintf(infRecoverAccountsHead, len(accounts)), width, rows)
	rows = nil
	for _, al := range a.Aliases {
		v := al.Vendor + " " + al.Model + ", " + infLabelMaxTokens + " " +
			fmt.Sprintf(infModelsMaxValue, al.MaxTokensDefault, al.MaxTokensCap)
		if al.Reasoning {
			v += ", " + infLabelReasoning + " " + strings.Join(al.Efforts, ", ")
		}
		rows = append(rows, [2]string{al.Name, v})
	}
	infRecoverSection(w, fmt.Sprintf(infRecoverAliasesHead, len(a.Aliases)), width, rows)
	fmt.Fprintf(w, infRecoverPricesHead+"\n", a.PriceVersion)
	if len(a.Prices) == 0 {
		fmt.Fprintln(w, "  "+infRecoverNone)
		return
	}
	table := make([][]string, 0, len(a.Prices))
	for _, p := range a.Prices {
		table = append(table, []string{p.Alias + strings.Repeat(" ", width-3-len(p.Alias)), p.Currency,
			infModelsColInput + " " + p.Input, infModelsColCached + " " + p.CachedInput, infModelsColOutput + " " + p.Output})
	}
	infTable(w, "  ", table)
}

// infRecoverSection is one section of the plan: its title, then its rows,
// or none.
func infRecoverSection(w io.Writer, title string, width int, rows [][2]string) {
	fmt.Fprintln(w, title)
	if len(rows) == 0 {
		fmt.Fprintln(w, "  "+infRecoverNone)
		return
	}
	infRows(w, "  ", width, rows)
}

// ---- layout -----------------------------------------------------------------

// inferenceLineWidth is the column past which a line wraps.
const inferenceLineWidth = 80

// inferenceStderr is where recover's refusal lines go, a seam for tests.
var inferenceStderr io.Writer = os.Stderr

// infRows prints label and value pairs at indent, the values in one
// column at width past the indent (wider when a label needs it); a value
// that runs past column 80 wraps with a hanging indent to that column.
func infRows(w io.Writer, indent string, width int, rows [][2]string) {
	for _, r := range rows {
		infRowWarn(w, indent, width, r[0], r[1], false)
	}
}

// infRowWarn is one row, its value in the warning colour when warn.
func infRowWarn(w io.Writer, indent string, width int, label, value string, warn bool) {
	width = max(width, len(label)+2)
	prefix := indent + label + strings.Repeat(" ", width-len(label))
	if warn {
		c := colorFor(w)
		lines := infWrapLines(len(prefix), value)
		for i, l := range lines {
			if i == 0 {
				fmt.Fprintln(w, prefix+c.warn(l))
			} else {
				fmt.Fprintln(w, strings.Repeat(" ", len(prefix))+c.warn(l))
			}
		}
		return
	}
	infWrap(w, prefix, strings.Repeat(" ", len(prefix)), value)
}

// infWrap prints text after prefix, word-wrapped at column 80, each later
// line after cont.
func infWrap(w io.Writer, prefix, cont, text string) {
	for i, l := range infWrapLines(len(prefix), text) {
		if i == 0 {
			fmt.Fprintln(w, prefix+l)
		} else {
			fmt.Fprintln(w, cont+l)
		}
	}
}

// infWarn is infWrap of one whole line in the warning colour.
func infWarn(w io.Writer, indent, text string) {
	c := colorFor(w)
	for _, l := range infWrapLines(len(indent), text) {
		fmt.Fprintln(w, indent+c.warn(l))
	}
}

// infWrapLines splits text into lines that fit after a column of from,
// breaking at spaces; a word longer than a line stands alone.
func infWrapLines(from int, text string) []string {
	room := max(inferenceLineWidth-from, 20)
	var lines []string
	line := ""
	for _, word := range strings.Fields(text) {
		switch {
		case line == "":
			line = word
		case len(line)+1+len(word) <= room:
			line += " " + word
		default:
			lines = append(lines, line)
			line = word
		}
	}
	return append(lines, line)
}

// infTable prints rows as columns three spaces apart, the last column
// unpadded.
func infTable(w io.Writer, indent string, rows [][]string) {
	var widths []int
	for _, r := range rows {
		for i, c := range r {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], len(c))
		}
	}
	for _, r := range rows {
		var b strings.Builder
		b.WriteString(indent)
		for i, c := range r {
			b.WriteString(c)
			if i < len(r)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-len(c)+3))
			}
		}
		fmt.Fprintln(w, b.String())
	}
}
