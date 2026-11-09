package main

// `carlos billing`: a deployment operator lists the billing problems the
// console could not settle, and closes one once it is settled at the
// provider (internal/console/apibilling.go; plans 6a), and marks or clears
// an account as a house account, whose checkout is free (plans 6b).

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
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
