package main

// `carlos email cap`: a deployment operator sets how many emails one app
// (or one instance of it) may send in a day, through the operator pause
// door (internal/console/apimail.go, handleAPIEmailPause).

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type emailCapRequest struct {
	DailyCap int    `json:"daily_cap"`
	Host     string `json:"host,omitempty"`
}

func runEmailCap(args []string) error {
	fs := flag.NewFlagSet("email cap", flag.ContinueOnError)
	fs.SetOutput(stdout)
	app := appFlag(fs, "app whose daily cap to set")
	to := fs.Int("to", 0, cliCapCopyTo)
	host := fs.String("host", "", cliCapCopyHost)
	noNotify := fs.Bool("no-notify", false, cliNoticeCopyFlag)
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	name := strings.TrimSpace(*app)
	// The account is always named: an operator raising a customer's cap must
	// never land on whichever account their own login defaults to.
	if name == "" || *to <= 0 || strings.TrimSpace(*acctRaw+*acctIDRaw) == "" {
		return errors.New("usage: carlos email cap --app <a> --to <n> --account-id <sqid> [--host <h>] [--no-notify] [--console <origin>]")
	}
	if err := validAppName(name); err != nil {
		return err
	}
	sess := requireMailAPISession(*consoleFlag)
	printUsing(stdout, sess)
	return setEmailCap(context.Background(), sess, resolvedAccount(sess, acctRaw, acctIDRaw), name,
		emailCapRequest{DailyCap: *to, Host: strings.TrimSpace(*host)}, *noNotify, stdout)
}

func setEmailCap(ctx context.Context, sess *apiSession, acct apiAcct, app string, req emailCapRequest, noNotify bool, out io.Writer) error {
	sess.c.httpc.Timeout = limitChangeTimeout
	status, body, err := sess.postJSON(ctx, apiPath(acct, app, "/email/pause"+notifyQuery(noNotify)), req)
	if err != nil {
		return err
	}
	if req.Host != "" {
		s, err := decodeInstanceSender(status, body, http.StatusOK)
		if err != nil {
			return err
		}
		printInstanceSender(out, s)
		printLimitNotice(out, s.Notice)
		return nil
	}
	if status != http.StatusOK {
		return mailAPIError(status, body)
	}
	var res apiEmailReply
	if err := json.Unmarshal(body, &res); err != nil {
		return fmt.Errorf("unreadable response: %w", err)
	}
	fmt.Fprintln(out, colorFor(out).ok(fmt.Sprintf(cliCapCopyDone, res.App, res.DailyCap)))
	printLimitNotice(out, res.Notice)
	printEmailStatus(out, res)
	return nil
}
