package main

// `carlos accounts find <email>`: a deployment operator finds the accounts
// and apps of someone they know only by address, which is what every
// operator command then asks for (internal/console/apiperson.go).

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
)

type apiPersonReply struct {
	Address  string `json:"address"`
	Accounts []struct {
		Account string   `json:"account"`
		Name    string   `json:"name"`
		Role    string   `json:"role"`
		Plan    string   `json:"plan"`
		Apps    []string `json:"apps"`
	} `json:"accounts"`
}

func runAccountsFind(args []string) error {
	return accountsFind(context.Background(), nil, args, stdout)
}

func accountsFind(ctx context.Context, sess *apiSession, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("accounts find", flag.ContinueOnError)
	fs.SetOutput(out)
	consoleFlag := consoleOption(fs, "console origin to use")
	fs.Usage = flagUsage(fs, "<email>")
	// The address may come before the flags or after them.
	var addr string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		addr, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if addr == "" && fs.NArg() == 1 {
		addr = fs.Arg(0)
	} else if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if addr = strings.TrimSpace(addr); !strings.Contains(addr, "@") {
		return errors.New("usage: carlos accounts find <email> [--console <url>]")
	}
	if sess == nil {
		sess = requirePlanAPISession(*consoleFlag)
		printUsing(out, sess)
	}
	status, body, err := sess.getJSON(ctx, "/api/cli/ops/people/"+url.PathEscape(addr))
	if err != nil {
		return err
	}
	if status == http.StatusNotFound {
		var e struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(body, &e) == nil && e.Code == "no_person" {
			return fmt.Errorf(cliFindCopyNobody, addr)
		}
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	var p apiPersonReply
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("unreadable response: %w", err)
	}
	if len(p.Accounts) == 0 {
		fmt.Fprintf(out, cliFindCopyNoAccounts+"\n", p.Address)
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSQID\tROLE\tPLAN\tAPPS")
	for _, a := range p.Accounts {
		plan, apps := a.Plan, strings.Join(a.Apps, ", ")
		if plan == "" {
			plan = "-"
		}
		if apps == "" {
			apps = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", a.Name, a.Account, a.Role, plan, apps)
	}
	return tw.Flush()
}
