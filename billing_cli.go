package main

// `carlos billing`: a deployment operator lists the billing problems the
// console could not settle, and closes one once it is settled at the
// provider (internal/console/apibilling.go; plans 6a), marks or clears
// an account as a house account, whose checkout is free (plans 6b), and
// reads the revenue and the recorded payments (billing dashboard plan 1).

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
)

// billingProblemReply mirrors the console door's wire shape.
type billingProblemReply struct {
	ID           int64      `json:"id"`
	Account      string     `json:"account"`
	Subscription string     `json:"subscription"`
	Reason       string     `json:"reason"`
	Detail       string     `json:"detail"`
	OpenedAt     time.Time  `json:"opened_at"`
	ClosedAt     *time.Time `json:"closed_at,omitempty"`
	ClosedBy     string     `json:"closed_by,omitempty"`
	Note         string     `json:"note,omitempty"`
}

// billingCommand is `carlos billing`. runBillingWithSession registers
// --console before it reads its verb, so each leaf re-prepends its word and
// calls it whole (spec A5's whole-function dispatchers); its switch splits
// in billing's args step. Bare or any other word is its usage error. The
// error mapping (billingError, moved from runBilling): -h's ErrHelp returns
// (usage on stdout, exit 0), anything else is log.Fatalf.
func billingCommand() *clireg.Node {
	const op = clireg.Operator
	verb := func(name string) *clireg.Node {
		return &clireg.Node{
			Name:     name,
			Audience: op,
			Run: func(inv *clireg.Invocation) error {
				return runBillingWithSession(context.Background(), nil, append([]string{name}, inv.Raw...), stdout)
			},
		}
	}
	return &clireg.Node{
		Name:     "billing",
		Audience: op,
		Children: []*clireg.Node{verb("problems"), verb("close"), verb("house")},
		Fallback: func(args, consumed []string) {
			billingError(runBillingWithSession(context.Background(), nil, args, stdout))
		},
		OnError: func(path []string, err error) { billingError(err) },
	}
}

// billingError is how `carlos billing` ends on an error.
func billingError(err error) {
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		log.Fatalf("billing: %v", err)
	}
}

func runBillingWithSession(ctx context.Context, sess *apiSession, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(cliBillingCopyUsage)
	}
	verb, rest := args[0], args[1:]
	fs := flag.NewFlagSet("billing "+verb, flag.ContinueOnError)
	fs.SetOutput(out)
	consoleFlag := consoleOption(fs, "console origin to use")
	fs.Usage = flagUsage(fs, "")
	switch verb {
	case "problems":
		all := fs.Bool("all", false, cliBillingCopyFlagAll)
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected argument %q", fs.Arg(0))
		}
		if sess == nil {
			sess = requireBillingAPISession(*consoleFlag)
			printUsing(out, sess)
		}
		path := "/api/cli/billing/problems"
		if *all {
			path += "?all=1"
		}
		status, body, err := sess.getJSON(ctx, path)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return apiErrorFromBody(status, body)
		}
		var list []billingProblemReply
		if err := json.Unmarshal(body, &list); err != nil {
			return fmt.Errorf("billing problems: unreadable response: %w", err)
		}
		printBillingProblems(out, list)
		return nil
	case "revenue":
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected argument %q", fs.Arg(0))
		}
		if sess == nil {
			sess = requireBillingAPISession(*consoleFlag)
			printUsing(out, sess)
		}
		status, body, err := sess.getJSON(ctx, "/api/cli/billing/revenue")
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return apiErrorFromBody(status, body)
		}
		var rev billingRevenueReply
		if err := json.Unmarshal(body, &rev); err != nil {
			return fmt.Errorf("billing revenue: unreadable response: %w", err)
		}
		printBillingRevenue(out, rev)
		return nil
	case "payments":
		month := fs.String("month", "", cliBillingCopyFlagMonth)
		kind := fs.String("kind", "", cliBillingCopyFlagKind)
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected argument %q", fs.Arg(0))
		}
		q := url.Values{}
		if *month != "" {
			if _, err := time.Parse("2006-01", *month); err != nil || len(*month) != len("2006-01") {
				return errors.New(cliBillingCopyMonthFormat)
			}
			q.Set("month", *month)
		}
		if *kind != "" {
			k, ok := billingPaymentKindFlags[*kind]
			if !ok {
				return errors.New(cliBillingCopyKindFormat)
			}
			q.Set("kind", k)
		}
		if sess == nil {
			sess = requireBillingAPISession(*consoleFlag)
			printUsing(out, sess)
		}
		path := "/api/cli/billing/payments"
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		status, body, err := sess.getJSON(ctx, path)
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return apiErrorFromBody(status, body)
		}
		var reply billingPaymentsReply
		if err := json.Unmarshal(body, &reply); err != nil {
			return fmt.Errorf("billing payments: unreadable response: %w", err)
		}
		printBillingPaymentsReply(out, reply)
		return nil
	case "close":
		id := fs.Int64("id", 0, cliBillingCopyFlagID)
		note := fs.String("note", "", cliBillingCopyFlagNote)
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected argument %q", fs.Arg(0))
		}
		if *id <= 0 {
			return errors.New(cliBillingCopyIDRequired)
		}
		if strings.TrimSpace(*note) == "" {
			return errors.New(cliBillingCopyNoteRequired)
		}
		if sess == nil {
			sess = requireBillingAPISession(*consoleFlag)
			printUsing(out, sess)
		}
		status, body, err := sess.postJSON(ctx, "/api/cli/billing/problems/"+strconv.FormatInt(*id, 10)+"/close", map[string]string{"note": *note})
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return apiErrorFromBody(status, body)
		}
		fmt.Fprintln(out, colorFor(out).ok(fmt.Sprintf(cliBillingCopyClosed, *id)))
		return nil
	case "house":
		account := fs.String("account", "", cliBillingCopyFlagAccount)
		on := fs.Bool("on", false, cliBillingCopyFlagOn)
		off := fs.Bool("off", false, cliBillingCopyFlagOff)
		note := fs.String("note", "", cliBillingCopyFlagHouseNote)
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected argument %q", fs.Arg(0))
		}
		if *on == *off {
			return errors.New(cliBillingCopyHouseOnOff)
		}
		if strings.TrimSpace(*account) == "" {
			return errors.New(cliBillingCopyHouseAccount)
		}
		if strings.TrimSpace(*note) == "" {
			return errors.New(cliBillingCopyHouseNoteRequired)
		}
		if sess == nil {
			sess = requireBillingAPISession(*consoleFlag)
			printUsing(out, sess)
		}
		status, body, err := sess.postJSON(ctx, "/api/cli/billing/house", map[string]any{"account": *account, "on": *on, "note": *note})
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return apiErrorFromBody(status, body)
		}
		line := cliBillingCopyHouseOff
		if *on {
			line = cliBillingCopyHouseOn
		}
		fmt.Fprintln(out, colorFor(out).ok(fmt.Sprintf(line, *account)))
		return nil
	default:
		return errors.New(cliBillingCopyUsage)
	}
}

// printBillingProblems prints one line per problem: id, account, reason,
// subscription, when it opened (UTC) and the detail.
func printBillingProblems(w io.Writer, list []billingProblemReply) {
	if len(list) == 0 {
		fmt.Fprintln(w, cliBillingCopyNoProblems)
		return
	}
	for _, p := range list {
		account := p.Account
		if account == "" {
			account = "-"
		}
		line := fmt.Sprintf("%d  %s  %s  %s  %s  %s", p.ID, account, p.Reason, p.Subscription,
			p.OpenedAt.UTC().Format("2006-01-02 15:04"), p.Detail)
		if p.ClosedAt != nil {
			line += fmt.Sprintf("  (closed %s by %s: %s)", p.ClosedAt.UTC().Format("2006-01-02 15:04"), p.ClosedBy, p.Note)
		}
		fmt.Fprintln(w, line)
	}
}

// requireBillingAPISession is the console session the billing doors need.
// Billing lives in the console's database, so direct bucket mode has no
// equivalent.
func requireBillingAPISession(consoleFlag string) *apiSession {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal(cliBillingCopyNeedsConsole)
	}
	return sess
}

// billingFigure is one revenue figure on the wire: refused figures carry
// only Why, the door's reason code.
type billingFigure struct {
	Available  bool             `json:"available"`
	Why        string           `json:"why"`
	ByCurrency map[string]int64 `json:"by_currency"`
	EUR        int64            `json:"eur"`
	RateDay    string           `json:"rate_day"`
	Count      int              `json:"count"`
	Counts     map[string]int   `json:"counts"`
}

// billingRevenueReply mirrors the console's revenue door.
type billingRevenueReply struct {
	ARR       billingFigure `json:"arr"`
	MRR       billingFigure `json:"mrr"`
	Paying    billingFigure `json:"paying"`
	Attention billingFigure `json:"attention"`
	Groups    billingFigure `json:"groups"`
	Accounts  int           `json:"accounts"`
	TestMode  bool          `json:"test_mode"`
}

// billingWhyText is the text of each of the door's reason codes; a code
// with none prints as itself.
var billingWhyText = map[string]string{
	"facts":    cliBillingCopyWhyFacts,
	"payments": cliBillingCopyWhyPayments,
	"rates":    cliBillingCopyWhyRates,
	"amounts":  cliBillingCopyWhyAmounts,
}

// billingWhy is the text of one of the door's reason codes, or the code.
func billingWhy(code string) string {
	if why, ok := billingWhyText[code]; ok {
		return why
	}
	return code
}

// printBillingRevenue prints the test mode line when it applies, then one
// line per figure: its label, two spaces and its value, or the reason it is
// not available yet.
func printBillingRevenue(w io.Writer, rev billingRevenueReply) {
	if rev.TestMode {
		fmt.Fprintln(w, cliBillingCopyTestMode)
	}
	line := func(label string, f billingFigure, value func() string) {
		v := ""
		if f.Available {
			v = value()
		} else {
			v = fmt.Sprintf(cliBillingCopyNotAvailable, billingWhy(f.Why))
		}
		fmt.Fprintln(w, label+"  "+v)
	}
	// The rate day's clause follows ARR and MRR only when the total
	// converts a currency other than euros: an all-euro total is exact.
	rateClause := ""
	for c := range rev.ARR.ByCurrency {
		if c != "eur" && rev.ARR.RateDay != "" {
			rateClause = fmt.Sprintf(cliBillingCopyRateDay, rev.ARR.RateDay)
		}
	}
	line(cliBillingCopyLabelARR, rev.ARR, func() string {
		var parts []string
		for _, c := range slices.Sorted(maps.Keys(rev.ARR.ByCurrency)) {
			parts = append(parts, formatMinor(rev.ARR.ByCurrency[c], c))
		}
		// With no paying amounts the breakdown is the euro zero, not "()".
		if len(parts) == 0 {
			parts = []string{formatMinor(0, "eur")}
		}
		return fmt.Sprintf(cliBillingCopyARR, formatMinor(rev.ARR.EUR, "eur"), strings.Join(parts, " + ")) + rateClause
	})
	line(cliBillingCopyLabelMRR, rev.MRR, func() string {
		return fmt.Sprintf(cliBillingCopyMRR, formatMinor(rev.MRR.EUR, "eur")) + rateClause
	})
	line(cliBillingCopyLabelPaying, rev.Paying, func() string { return fmt.Sprintf(cliBillingCopyPaying, rev.Paying.Count, rev.Accounts) })
	line(cliBillingCopyLabelAttention, rev.Attention, func() string { return fmt.Sprintf(cliBillingCopyAttention, rev.Attention.Count) })
	line(cliBillingCopyLabelGroups, rev.Groups, func() string {
		c := rev.Groups.Counts
		return fmt.Sprintf(cliBillingCopyGroups, c["paying"], c["free"], c["sponsored"], c["house"], c["ours"])
	})
}

// billingPaymentReply mirrors the console's payments door.
type billingPaymentReply struct {
	Movement        string    `json:"movement"`
	Source          string    `json:"source"`
	At              time.Time `json:"at"`
	Account         string    `json:"account"`
	Kind            string    `json:"kind"`
	Reason          string    `json:"reason"`
	Detail          string    `json:"detail"`
	Amount          int64     `json:"amount"`
	Tax             int64     `json:"tax"`
	Currency        string    `json:"currency"`
	Settled         int64     `json:"settled"`
	Fee             int64     `json:"fee"`
	SettledCurrency string    `json:"settled_currency"`
}

// billingPaymentsReply mirrors the payments door's answer: the list only
// when Available, else Why.
type billingPaymentsReply struct {
	Available bool                  `json:"available"`
	Why       string                `json:"why"`
	TestMode  bool                  `json:"test_mode"`
	Payments  []billingPaymentReply `json:"payments"`
}

// billingPaymentKindFlags maps -kind's words to the door's kinds.
var billingPaymentKindFlags = map[string]string{
	"subscription": "subscription", "once-off": "once_off", "refund": "refund", "fee": "fee", "unmatched": "unmatched",
}

// billingPaymentKindWords is the kind column's word for each of the door's
// kinds; a kind with none prints as itself.
var billingPaymentKindWords = map[string]string{
	"subscription": cliBillingCopyKindSubscription, "once_off": cliBillingCopyKindOnceOff,
	"refund": cliBillingCopyKindRefund, "fee": cliBillingCopyKindFee,
}

// printBillingPaymentsReply prints the test mode line when it applies,
// then the payments, or the reason they are not available yet.
func printBillingPaymentsReply(w io.Writer, reply billingPaymentsReply) {
	if reply.TestMode {
		fmt.Fprintln(w, cliBillingCopyTestMode)
	}
	if !reply.Available {
		fmt.Fprintln(w, fmt.Sprintf(cliBillingCopyNotAvailable, billingWhy(reply.Why)))
		return
	}
	printBillingPayments(w, reply.Payments)
}

// printBillingPayments prints the header and one line per payment: when
// (UTC), the account (or unmatched), the kind, the reason, what was charged
// and its tax in the charge's currency, what settled and the fee in the
// settlement currency, and the detail.
func printBillingPayments(w io.Writer, list []billingPaymentReply) {
	if len(list) == 0 {
		fmt.Fprintln(w, cliBillingCopyNoPayments)
		return
	}
	fmt.Fprintln(w, cliBillingCopyPaymentsHeader)
	for _, p := range list {
		account := p.Account
		if account == "" {
			account = cliBillingCopyUnmatched
		}
		kind, ok := billingPaymentKindWords[p.Kind]
		if !ok {
			kind = p.Kind
		}
		fields := []string{p.At.UTC().Format("2006-01-02 15:04"), account, kind, p.Reason,
			formatMinor(p.Amount, p.Currency), formatMinor(p.Tax, p.Currency),
			formatMinor(p.Settled, p.SettledCurrency), formatMinor(p.Fee, p.SettledCurrency)}
		if p.Detail != "" {
			fields = append(fields, p.Detail)
		}
		fmt.Fprintln(w, strings.Join(fields, "  "))
	}
}

// currencySymbols is the sign printed before an amount in each selling
// currency; any other prints its code in capitals and a space.
var currencySymbols = map[string]string{"eur": "€", "usd": "$", "gbp": "£"}

// zeroDecimalCurrencies are the currencies whose minor unit is the whole
// unit (Stripe's zero-decimal list): 1200 jpy is ¥1,200, not 12.00.
var zeroDecimalCurrencies = map[string]bool{
	"bif": true, "clp": true, "djf": true, "gnf": true, "jpy": true, "kmf": true, "krw": true, "mga": true,
	"pyg": true, "rwf": true, "ugx": true, "vnd": true, "vuv": true, "xaf": true, "xof": true, "xpf": true,
}

// formatMinor formats minor units of currency, with a comma between
// thousands: two decimals (€2,400.00, -$12.00), or none for a
// zero-decimal currency (JPY 1,200).
func formatMinor(minor int64, currency string) string {
	sign := ""
	u := uint64(minor)
	if minor < 0 {
		sign, u = "-", uint64(-(minor+1))+1
	}
	cur := strings.ToLower(currency)
	whole, cents := u, uint64(0)
	if !zeroDecimalCurrencies[cur] {
		whole, cents = u/100, u%100
	}
	digits := strconv.FormatUint(whole, 10)
	var b strings.Builder
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(d)
	}
	symbol, ok := currencySymbols[cur]
	if !ok {
		symbol = strings.ToUpper(currency) + " "
	}
	if zeroDecimalCurrencies[cur] {
		return sign + symbol + b.String()
	}
	return fmt.Sprintf("%s%s%s.%02d", sign, symbol, b.String(), cents)
}
