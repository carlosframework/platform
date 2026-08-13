// economics.go is `carlos economics bill` (Task 15 of the unit-economics
// plan): the CLI door onto the console's manual-bill record
// (POST /api/economics/bill, internal/console/economicspass.go's
// handleAPIEconomicsBill) — the one way an operator gets a real AWS invoice
// total into the economics dashboard without touching the bucket or a box.
//
// Signed-in mode ONLY, like restart and the instance-record verbs: the bill
// is a console-authorized write with no bucket equivalent, and there is
// nothing a direct-mode operator could do with it that the dashboard, which
// reads the same console object, would ever see.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

const economicsUsage = `usage: carlos economics bill -month <YYYY-MM> -total <usd> [-line Service=usd ...] [-console <origin>]

Records one month's AWS bill for the economics dashboard. Operator only: the
console answers a non-operator's token with the same bare 404 it gives an
unknown route (it must not be probeable), so "not found" here almost always
means your account lacks the fleet-operator bit.

flags:
  -month   <YYYY-MM>     the billing month, e.g. 2026-08 (required)
  -total   <usd>         the invoice total in US dollars (required; must be
                          a finite, non-negative number)
  -line    Service=usd   one line item, repeatable — e.g.
                          -line AmazonEC2=55.00 -line AmazonS3=12.30
                          (amount must be finite and non-negative)
  -console <origin>      console to record through (signed-in mode only;
                          default: the only logged-in one)

A manual entry always overwrites whatever the console already holds for that
month — a previous Cost Explorer pull or an earlier manual entry alike.
`

// serviceLines is a repeatable -line Service=usd flag collector
// (flag.Value): every -line adds one entry to the map, the way a single
// map-typed flag cannot — flag.NewFlagSet has no MapVar, only Var, which
// calls Set once per occurrence.
type serviceLines map[string]float64

// String satisfies flag.Value. It is called once, before any -line is
// parsed, to print the flag's zero-value default in -h output — an empty
// summary is all that needs to survive that call.
func (l serviceLines) String() string { return "" }

// Set parses one -line Service=usd occurrence. strings.Cut rather than
// strings.Split: a service name is free-form text and could itself contain
// "=" beyond the first one, and Cut's ok bool is exactly "was there a '='
// at all" — SplitN(2) would return a 1-element slice for "NoEquals" instead
// of a clean signal to test against.
func (l serviceLines) Set(raw string) error {
	service, amountRaw, ok := strings.Cut(raw, "=")
	if !ok {
		return fmt.Errorf("%q is not Service=usd — missing '='", raw)
	}
	service = strings.TrimSpace(service)
	if service == "" {
		return fmt.Errorf("%q is not Service=usd — empty service name", raw)
	}
	amount, err := strconv.ParseFloat(strings.TrimSpace(amountRaw), 64)
	if err != nil {
		return fmt.Errorf("%q is not Service=usd — %q is not a number", raw, amountRaw)
	}
	if err := validAmount(amount); err != nil {
		return fmt.Errorf("%s=%s: %w", service, amountRaw, err)
	}
	l[service] = amount
	return nil
}

// validAmount is the one finite-and-non-negative check both -total and every
// -line amount share. strconv.ParseFloat happily accepts "NaN" and "Inf"
// (it is not a JSON decoder), and the console's own validation
// (handleAPIEconomicsBill) checks neither today — a bad value sent as-is
// would either 500 the door or wedge whatever renders the dashboard's
// totals, so this is caught here, before any request is built, rather than
// relied on server-side.
func validAmount(v float64) error {
	if math.IsNaN(v) {
		return errors.New("must be a number, not NaN")
	}
	if math.IsInf(v, 0) {
		return errors.New("must be finite")
	}
	if v < 0 {
		return errors.New("must not be negative")
	}
	return nil
}

// validMonth checks -month against the same YYYY-MM shape the console
// parses with (time.Parse("2006-01"), handleAPIEconomicsBill) — checked
// client-side too so a typo'd month fails at the terminal instead of
// spending a round trip on a request the console is certain to refuse.
func validMonth(month string) error {
	if _, err := time.Parse("2006-01", month); err != nil {
		return fmt.Errorf("%q is not a YYYY-MM month", month)
	}
	return nil
}

// runEconomics dispatches the `economics` verb's sub-verbs — today just
// `bill` — the same judgment call `carlos version target` makes (main.go):
// a word that names a different action earns a sub-verb rather than staying
// a bare flag, but an unknown or absent one is a usage error, not a silent
// no-op — mirroring main()'s own unknown-command handling (usage to stderr,
// exit 2), not the flag-validation log.Fatal (exit 1) every verb below this
// dispatch uses for its OWN bad arguments.
func runEconomics(args []string) {
	if len(args) == 0 || args[0] != "bill" {
		fmt.Fprint(os.Stderr, economicsUsage)
		os.Exit(2)
	}
	runEconomicsBill(args[1:])
}

// economicsBillResult mirrors handleAPIEconomicsBill's success shape: the
// bill exactly as the console stored it (economics.Bill's wire shape),
// redeclared here rather than importing internal/economics for one struct —
// this client only ever decodes it, the same reasoning apiStoreReply and
// friends (apimode.go) give for their own redeclared response shapes.
type economicsBillResult struct {
	Month    string             `json:"month"`
	TotalUSD float64            `json:"total_usd"`
	Services map[string]float64 `json:"services"`
	Source   string             `json:"source"`
}

// economicsBill posts one month's manual bill entry to the console
// (POST /api/economics/bill) and returns exactly what the console stored.
//
// A 404 here is genuinely ambiguous, the same shape restart's 404 handling
// (apimode.go) already reasons through: handleAPIEconomicsBill's gate
// answers a non-operator's token and an unknown route with the SAME bare,
// bodyless http.NotFound, on purpose — an operator-status probe must not be
// distinguishable from a stale console. notFoundErr's own generic text
// ("check -account and -app") does not fit here at all (this door has
// neither flag), so this is the one call in the package that writes its own
// 404 message rather than reusing it.
func (s *apiSession) economicsBill(ctx context.Context, month string, total float64, services map[string]float64) (economicsBillResult, error) {
	in := struct {
		Month    string             `json:"month"`
		TotalUSD float64            `json:"total_usd"`
		Services map[string]float64 `json:"services,omitempty"`
	}{month, total, services}
	status, body, err := s.postJSON(ctx, "/api/economics/bill", in)
	if err != nil {
		return economicsBillResult{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			return economicsBillResult{}, errors.New("not found — this needs the fleet-operator bit on your account, " +
				"or this console predates `carlos economics bill` (deploy a console built from current main)")
		}
		return economicsBillResult{}, apiErrorFromBody(status, body)
	}
	var out economicsBillResult
	if err := json.Unmarshal(body, &out); err != nil {
		return economicsBillResult{}, fmt.Errorf("economics bill: unreadable response: %w", err)
	}
	return out, nil
}

// runEconomicsBill is `carlos economics bill`'s flag parsing and printing.
func runEconomicsBill(args []string) {
	fs := flag.NewFlagSet("economics bill", flag.ExitOnError)
	month := fs.String("month", "", "billing month, YYYY-MM (required)")
	total := fs.Float64("total", 0, "invoice total in US dollars (required)")
	lines := serviceLines{}
	fs.Var(lines, "line", "one line item, repeatable: Service=usd")
	consoleFlag := fs.String("console", "", "console to record through (default: the only logged-in one)")
	fs.Parse(args)

	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if *month == "" || !set["total"] {
		log.Fatal(economicsUsage)
	}
	if err := validMonth(*month); err != nil {
		log.Fatalf("economics bill: %v", err)
	}
	if err := validAmount(*total); err != nil {
		log.Fatalf("economics bill: -total %v", err)
	}

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal("carlos economics bill works through a console, and this shell is in direct bucket mode\n" +
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). The bill is a console-authorized\n" +
			"write with no bucket equivalent. Unset the store env and run: carlos auth login -console <url>.")
	}

	printUsing(stdout, sess)
	res, err := sess.economicsBill(context.Background(), *month, *total, map[string]float64(lines))
	if err != nil {
		log.Fatalf("economics bill: %v", err)
	}

	names := make([]string, 0, len(res.Services))
	for name := range res.Services {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > 0 {
		w := newTable(stdout)
		fmt.Fprintln(w, "SERVICE\tUSD")
		for _, name := range names {
			fmt.Fprintf(w, "%s\t%.2f\n", name, res.Services[name])
		}
		w.Flush()
	}
	fmt.Fprintf(stdout, "%s %s: $%.2f\n", colorFor(stdout).ok("recorded bill for"), res.Month, res.TotalUSD)
}
