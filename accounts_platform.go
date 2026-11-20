package main

// `carlos accounts platform`: a deployment operator shows, grants, re-grants
// and revokes an account's platform status through the console's grant door
// (internal/console/apiplatformgrant.go; platform accounts spec §5.1, §9.3).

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
	"time"
)

// platformGrantReply, putPlatformGrantRequest and platformRevokeReply mirror
// the console door's wire shapes. A GET on an account with no grant answers
// {"platform": false}, which decodes as a reply with Platform false.
type platformGrantReply struct {
	Account      string     `json:"account"`
	Platform     bool       `json:"platform"`
	State        string     `json:"state"`
	Generation   int64      `json:"generation"`
	MaxCustomers int        `json:"max_customers"`
	Customers    int        `json:"customers"`
	Plans        []string   `json:"plans,omitempty"`
	DefaultPlan  string     `json:"default_plan,omitempty"`
	Reason       string     `json:"reason"`
	GrantedBy    string     `json:"granted_by"`
	GrantedAt    *time.Time `json:"granted_at,omitempty"`
	RevokedBy    string     `json:"revoked_by,omitempty"`
	RevokeReason string     `json:"revoke_reason,omitempty"`
	RevokedAt    *time.Time `json:"revoked_at,omitempty"`
}

type platformRevokeReply struct {
	platformGrantReply
	CredentialsEnded int `json:"credentials_ended"`
}

// putPlatformGrantRequest leaves plans and the default out when they are
// empty: a console with no plan catalog refuses a grant that names any.
type putPlatformGrantRequest struct {
	MaxCustomers int      `json:"max_customers"`
	Plans        []string `json:"plans,omitempty"`
	DefaultPlan  string   `json:"default_plan,omitempty"`
	Reason       string   `json:"reason"`
}

// runAccountsPlatform is the leaf: -h's ErrHelp is not an error (usage on
// stdout, exit 0); any other error goes to accountsCommand's OnError.
func runAccountsPlatform(args []string) error {
	err := runAccountsPlatformWithSession(context.Background(), nil, args, stdout)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}

func runAccountsPlatformWithSession(ctx context.Context, sess *apiSession, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("accounts platform", flag.ContinueOnError)
	fs.SetOutput(out)
	account := fs.String("account", "", cliPlatformCopyFlagAccount)
	grant := fs.Bool("grant", false, cliPlatformCopyFlagGrant)
	revoke := fs.Bool("revoke", false, cliPlatformCopyFlagRevoke)
	maxCustomers := fs.Int("max-customers", 0, cliPlatformCopyFlagMaxCustomers)
	plansFlag := fs.String("plans", "", cliPlatformCopyFlagPlans)
	defaultPlan := fs.String("default-plan", "", cliPlatformCopyFlagDefaultPlan)
	reason := fs.String("reason", "", cliPlatformCopyFlagReason)
	consoleFlag := consoleOption(fs, "console origin to use")
	fs.Usage = flagUsage(fs, "")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	acct, err := explicitStoreAccount(*account)
	if err != nil {
		return err
	}
	grantFlags := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "max-customers", "plans", "default-plan":
			grantFlags = true
		}
	})
	switch {
	case *grant && *revoke:
		return errors.New(cliPlatformCopyGrantAndRevoke)
	case grantFlags && !*grant:
		return errors.New(cliPlatformCopyGrantFlagsAlone)
	case (*grant || *revoke) && strings.TrimSpace(*reason) == "":
		return errors.New(cliPlatformCopyReasonRequired)
	case *reason != "" && !*grant && !*revoke:
		return errors.New(cliPlatformCopyReasonAlone)
	}
	if sess == nil {
		if sess, err = requirePlatformAPISession(*consoleFlag, "accounts platform"); err != nil {
			return err
		}
		printUsing(out, sess)
	}
	switch {
	case *revoke:
		res, err := sess.revokePlatformGrant(ctx, acct, *reason)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, cliPlatformCopyRevoked+"\n", acct, res.CredentialsEnded)
	case *grant:
		req := putPlatformGrantRequest{MaxCustomers: *maxCustomers, Plans: commaList(*plansFlag),
			DefaultPlan: strings.TrimSpace(*defaultPlan), Reason: *reason}
		res, err := sess.putPlatformGrant(ctx, acct, req)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, cliPlatformCopyGranted+"\n", acct)
		printPlatformGrantBlock(out, res)
	default:
		res, err := sess.platformGrant(ctx, acct)
		if err != nil {
			return err
		}
		if !res.Platform {
			fmt.Fprintf(out, cliPlatformCopyNotPlatform+"\n", acct)
			return nil
		}
		fmt.Fprintf(out, cliPlatformCopyIsPlatform+"\n", acct)
		printPlatformGrantBlock(out, res)
	}
	return nil
}

// commaList splits a comma-separated flag value, dropping empty items.
func commaList(v string) []string {
	var out []string
	for _, item := range strings.Split(v, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// printPlatformGrantBlock prints the grant's label block. The label column
// is as wide as the longest label the block can show, so the block lines
// up the same way on, off, and with or without plans (the Task 1 mocks). A
// grant with no plans (a console with no plan catalog) has no plan lines.
func printPlatformGrantBlock(w io.Writer, g platformGrantReply) {
	status, by, at, why := cliPlatformCopyValueOn, g.GrantedBy, g.GrantedAt, g.Reason
	byLabel := cliPlatformCopyLabelGrantedBy
	if g.State != "active" {
		status, by, at, why = cliPlatformCopyValueOff, g.RevokedBy, g.RevokedAt, g.RevokeReason
		byLabel = cliPlatformCopyLabelTurnedOffBy
	}
	rows := [][2]string{
		{cliPlatformCopyLabelStatus, status},
		{cliPlatformCopyLabelCustomers, fmt.Sprintf(cliPlatformCopyValueCustomers, g.Customers, g.MaxCustomers)},
	}
	if len(g.Plans) > 0 {
		rows = append(rows, [2]string{cliPlatformCopyLabelPlans, strings.Join(g.Plans, ", ")})
	}
	if g.DefaultPlan != "" {
		rows = append(rows, [2]string{cliPlatformCopyLabelDefault, g.DefaultPlan})
	}
	when := by
	if at != nil {
		when = fmt.Sprintf(cliPlatformCopyValueByOn, by, at.UTC().Format("2 January 2006"))
	}
	rows = append(rows, [2]string{byLabel, when}, [2]string{cliPlatformCopyLabelReason, why})
	width := 0
	for _, label := range []string{cliPlatformCopyLabelStatus, cliPlatformCopyLabelCustomers, cliPlatformCopyLabelPlans,
		cliPlatformCopyLabelDefault, cliPlatformCopyLabelGrantedBy, cliPlatformCopyLabelTurnedOffBy, cliPlatformCopyLabelReason} {
		width = max(width, len(label))
	}
	for _, row := range rows {
		fmt.Fprintf(w, "  %-*s  %s\n", width, row[0], row[1])
	}
}

func platformGrantPath(account string) string {
	return "/api/cli/accounts/" + url.PathEscape(account) + "/platform"
}

func (s *apiSession) platformGrant(ctx context.Context, account string) (platformGrantReply, error) {
	status, body, err := s.getJSON(ctx, platformGrantPath(account))
	var out platformGrantReply
	return out, decodePlatformReply(status, body, err, &out)
}

func (s *apiSession) putPlatformGrant(ctx context.Context, account string, req putPlatformGrantRequest) (platformGrantReply, error) {
	status, body, err := s.putJSON(ctx, platformGrantPath(account), req)
	var out platformGrantReply
	return out, decodePlatformReply(status, body, err, &out)
}

func (s *apiSession) revokePlatformGrant(ctx context.Context, account, reason string) (platformRevokeReply, error) {
	status, body, err := s.postJSON(ctx, platformGrantPath(account)+"/revoke", map[string]string{"reason": reason})
	var out platformRevokeReply
	return out, decodePlatformReply(status, body, err, &out)
}

func decodePlatformReply(status int, body []byte, err error, out any) error {
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("unreadable response: %w", err)
	}
	return nil
}

// requirePlatformAPISession is the console session the platform doors
// need. Grants and links live in the console's database, so direct bucket
// mode has no equivalent. command names the verb in the refusal.
func requirePlatformAPISession(consoleFlag, command string) (*apiSession, error) {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, fmt.Errorf(cliPlatformCopyNeedsConsole, command)
	}
	return sess, nil
}
