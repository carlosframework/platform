// `carlos usage` — an app's bytes sent and requests served per instance for
// one UTC month, read from the console's usage route. API mode only.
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
	"strconv"
	"strings"
	"time"
)

// The approved copy (docs/superpowers/notes/instance-usage-copy.md §E).
const usageUsage = `usage: carlos usage --app <a> [flags]

Bytes sent and requests served by each instance of an app in one UTC
month, counted at the edge. Figures are what has been counted so far, so
they can be lower than what was served but never higher.

--month is YYYY-MM and defaults to this month. --json prints the answer
as the API returns it.
`

const (
	usageMonthHelp = "month to show, YYYY-MM (default: this month)"
	usageJSONHelp  = "print the API's answer as JSON"

	usageNeedsConsole = "carlos usage needs a console. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR, then set CARLOS_CONSOLE or run carlos login"
	usageNeedsApp     = "carlos usage needs --app"
	usageBadMonth     = "--month: want YYYY-MM, such as 2027-01"
)

// usageResponseLimit is the most bytes of an answer carlos usage reads: the
// route's cap of 10,000 instances with 253-character hosts is about 3 MB.
const usageResponseLimit = 8 << 20

// usageClock is the clock that decides which month is "this month".
var usageClock = time.Now

// usageAnswer is the route's 200 body (internal/console/apiusage.go).
type usageAnswer struct {
	App          string          `json:"app"`
	Month        string          `json:"month"`
	From         string          `json:"from"`
	To           string          `json:"to"`
	Instances    []usageInstance `json:"instances"`
	Unattributed usageTotals     `json:"unattributed"`
	Total        usageTotals     `json:"total"`
	ReadAt       string          `json:"read_at"`
}

type usageInstance struct {
	Host     string `json:"host"`
	BytesOut int64  `json:"bytes_out"`
	Requests int64  `json:"requests"`
}

type usageTotals struct {
	BytesOut int64 `json:"bytes_out"`
	Requests int64 `json:"requests"`
}

// runUsage is `carlos usage --app <a> [--month YYYY-MM] [--json]`.
func runUsage(args []string) error {
	fs := flag.NewFlagSet("usage", flag.ContinueOnError)
	app := appFlag(fs, "app whose usage to read")
	month := fs.String("month", "", usageMonthHelp)
	asJSON := fs.Bool("json", false, usageJSONHelp)
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console to read through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, usageUsage)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		// The flag set has printed the problem and the usage already.
		return exitCode(2)
	}
	name := strings.TrimSpace(*app)
	if name == "" || fs.NArg() != 0 {
		fs.Usage()
		return exitCode(2)
	}
	if *month != "" && !validUsageMonth(*month) {
		return errors.New(usageBadMonth)
	}

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		return err
	}
	if sess == nil {
		return errors.New(usageNeedsConsole)
	}
	ctx := context.Background()
	acct := apiAccount(acctRaw, acctIDRaw)
	if acct.Seg == "" {
		// Its "account: ..." note is not part of the answer.
		orig := stdout
		stdout = os.Stderr
		acct, err = sess.defaultAccount(ctx)
		stdout = orig
		if err != nil {
			return err
		}
	}

	tail := "/usage"
	if *month != "" {
		tail += "?month=" + url.QueryEscape(*month)
	}
	status, body, err := sess.getJSONLimit(ctx, apiPath(acct, name, tail), usageResponseLimit)
	if err != nil {
		return err
	}
	if status == http.StatusConflict {
		var e struct {
			FirstMonth string `json:"first_month"`
		}
		if json.Unmarshal(body, &e) == nil && e.FirstMonth != "" {
			if *asJSON {
				return writeUsageBody(stdout, body)
			}
			return printUsageStart(stdout, e.FirstMonth)
		}
	}
	if status < 200 || status > 299 {
		return apiErrorFromBody(status, body)
	}
	if *asJSON {
		return writeUsageBody(stdout, body)
	}
	var ans usageAnswer
	if err := json.Unmarshal(body, &ans); err != nil {
		return fmt.Errorf("the console's usage answer does not parse: %w", err)
	}
	return printUsage(stdout, ans, usageClock().UTC())
}

// validUsageMonth is the month flag's one form, YYYY-MM.
func validUsageMonth(m string) bool {
	if len(m) != 7 {
		return false
	}
	_, err := time.Parse("2006-01", m)
	return err == nil
}

// writeUsageBody prints the route's body as received.
func writeUsageBody(w io.Writer, body []byte) error {
	if _, err := w.Write(body); err != nil {
		return err
	}
	if len(body) == 0 || body[len(body)-1] != '\n' {
		_, err := io.WriteString(w, "\n")
		return err
	}
	return nil
}

// printUsageStart is copy D, from the 409's first_month (YYYY-MM).
func printUsageStart(w io.Writer, firstMonth string) error {
	t, err := time.Parse("2006-01", firstMonth)
	if err != nil {
		return fmt.Errorf("the console's first_month %q is not YYYY-MM", firstMonth)
	}
	_, err = fmt.Fprintf(w, "Counting by instance starts on %s.\n", t.Format("2 January 2006"))
	return err
}

// printUsage renders copy A, B or C (§A-C): the state first, one line of
// caveat, the table, the instance count.
func printUsage(w io.Writer, a usageAnswer, now time.Time) error {
	from, err := time.Parse(time.RFC3339, a.From)
	if err != nil {
		return fmt.Errorf("the console's usage answer has no month start: %w", err)
	}
	to, err := time.Parse(time.RFC3339, a.To)
	if err != nil {
		return fmt.Errorf("the console's usage answer has no month end: %w", err)
	}
	readAt, err := time.Parse(time.RFC3339, a.ReadAt)
	if err != nil {
		return fmt.Errorf("the console's usage answer has no read time: %w", err)
	}
	from, to, readAt = from.UTC(), to.UTC(), readAt.UTC()
	current := a.Month == now.Format("2006-01")
	label := a.App + ", " + from.Format("January 2006")
	if current {
		label += " so far"
	}

	var b strings.Builder
	if len(a.Instances) == 0 && a.Unattributed.BytesOut == 0 && a.Unattributed.Requests == 0 {
		b.WriteString(label + ": nothing counted yet\n")
		_, err := io.WriteString(w, b.String())
		return err
	}
	b.WriteString(fmt.Sprintf("%s: %s sent, %s requests\n", label, usageBytes(a.Total.BytesOut), commas(a.Total.Requests)))
	upTo := readAt
	if !current {
		if last := to.Add(-time.Minute); last.Before(readAt) {
			upTo = last
		}
	}
	b.WriteString("Counted up to " + upTo.Format("2 Jan 15:04") + " UTC. Traffic not yet counted is not shown.\n\n")

	type row struct{ name, sent, reqs string }
	var rows []row
	for _, in := range a.Instances {
		rows = append(rows, row{in.Host, usageBytes(in.BytesOut), commas(in.Requests)})
	}
	if a.Unattributed.BytesOut != 0 || a.Unattributed.Requests != 0 {
		rows = append(rows, row{"Not tied to an instance", usageBytes(a.Unattributed.BytesOut), commas(a.Unattributed.Requests)})
	}
	nameW, sentW, reqW := 25, len("Sent")+2, len("Requests")
	for _, r := range rows {
		nameW = max(nameW, len(r.name)+2)
		sentW = max(sentW, len(r.sent)+2)
		reqW = max(reqW, len(r.reqs))
	}
	b.WriteString(strings.TrimRight(fmt.Sprintf("  %-*s%-*s%-*s", nameW, "Instance", sentW, "Sent", reqW, "Requests"), " ") + "\n")
	for _, r := range rows {
		b.WriteString(fmt.Sprintf("  %-*s%-*s%*s\n", nameW, r.name, sentW, r.sent, reqW, r.reqs))
	}
	n := len(a.Instances)
	noun := "instances"
	if n == 1 {
		noun = "instance"
	}
	b.WriteString(fmt.Sprintf("\n  %d %s\n", n, noun))
	_, err = io.WriteString(w, b.String())
	return err
}

func usageBytes(n int64) string { return humanBytes(&n) }

// commas writes n with a comma between each group of three digits.
func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var out []byte
	for i := range len(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, s[i])
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}
