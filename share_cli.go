package main

// carlos share (public share spec docs/superpowers/specs/2026-11-28-public-share-design.md,
// #1464): put a server on this computer at a public link through the
// console's hub. The lifecycle is internal/share's Run; this file is the
// flags, the console calls and the words.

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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
	pubshare "github.com/carlosframework/platform/internal/share"
)

// The approved copy (docs/superpowers/plans/2026-11-28-public-share-copy.md).
const (
	copySHC1  = "usage: carlos share <port | host:port | socket> [--account <account>] [--name <name>]"
	copySHC2  = "Sharing {target}. Anyone with the link can open it."
	copySHC3  = "Press Ctrl-C to stop. It stops by itself in {lifetime}."
	copySHC4  = "Lost the connection. Reconnecting."
	copySHC5  = "Connected again."
	copySHC6  = "Stopped. The link no longer works."
	copySHC7  = "This share was stopped elsewhere. The link no longer works."
	copySHC8  = "The share stopped here, but the console did not confirm it. The link shows an offline page until its lifetime ends."
	copySHC9  = "Share a port on this computer, such as 3000 or localhost:3000, or a Unix socket path."
	copySHC10 = "The share could not connect within 30 seconds, so it was stopped. Try again in a minute."
	copySHC12 = "The account the link belongs to."
	copySHC13 = "The name at the start of the link."
)

// fillShare fills {key} placeholders.
func fillShare(s string, kv ...string) string {
	for i := 0; i+1 < len(kv); i += 2 {
		s = strings.ReplaceAll(s, "{"+kv[i]+"}", kv[i+1])
	}
	return s
}

func shareCommand() *clireg.Node {
	return rawErr("share", clireg.Customer, runShare)
}

// shareRunOptions are pubshare.Run's options, and shareResolve the session
// resolver; tests replace both.
var (
	shareRunOptions pubshare.Options
	shareResolve    = resolveMode
)

func runShare(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return shareMain(ctx, args, stdout, os.Stderr)
}

type shareOpts struct {
	target           pubshare.Target
	acct, acctID     string
	name, consoleURL string
}

func shareArgs(args []string) (shareOpts, error) {
	fs := flag.NewFlagSet("share", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	acct := fs.String("account", "", copySHC12)
	acctID := fs.String("account-id", "", copySHC12)
	name := fs.String("name", "", copySHC13)
	console := consoleOption(fs, "console origin to use")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) != 1 {
		return shareOpts{}, errors.New(copySHC1)
	}
	t, err := pubshare.ParseTarget(pos[0])
	if err != nil {
		return shareOpts{}, errors.New(copySHC9)
	}
	return shareOpts{target: t, acct: *acct, acctID: *acctID, name: strings.TrimSpace(*name), consoleURL: *console}, nil
}

// shareMain is carlos share with its writers: out gets the link alone on
// its first line, so an agent can pass it on; errw gets everything else.
func shareMain(ctx context.Context, args []string, out, errw io.Writer) error {
	o, err := shareArgs(args)
	if err != nil {
		return err
	}
	sess, err := shareResolve(o.consoleURL)
	if err != nil {
		return err
	}
	if sess == nil {
		return errors.New(fillLinkCopy(copyLinkDirectMode, "verb", "share"))
	}
	acct, err := shareAccount(ctx, sess, o, errw)
	if err != nil {
		return err
	}
	c := &shareConsole{sess: sess, acct: acct}
	res, err := pubshare.Run(ctx, c, o.target, o.name, pubshare.Events{
		Ready: func(u string, g pubshare.Grant) {
			fmt.Fprintln(out, u)
			fmt.Fprintln(errw)
			fmt.Fprintln(errw, fillShare(copySHC2, "target", o.target.String()))
			fmt.Fprintln(errw, fillShare(copySHC3, "lifetime", shareLifetime(time.Until(g.ExpiresAt))))
		},
		Reconnecting: func() { fmt.Fprintln(errw, copySHC4) },
		Connected:    func() { fmt.Fprintln(errw, copySHC5) },
		Logf:         func(f string, a ...any) { fmt.Fprintf(errw, f+"\n", a...) },
	}, shareRunOptions)
	if err != nil {
		return err
	}
	switch {
	case res.Outcome == pubshare.NeverConnected:
		return errors.New(copySHC10)
	case res.Outcome == pubshare.EndedElsewhere || res.Stop == pubshare.StopElsewhere:
		fmt.Fprintln(errw, copySHC7)
	case res.Stop == pubshare.StopUnconfirmed:
		fmt.Fprintln(errw, copySHC8)
	default:
		fmt.Fprintln(errw, copySHC6)
	}
	return nil
}

// shareAccount resolves the account with errors returned (never an exit),
// and with defaultAccount's notices sent to stderr, so the link stays the
// first line on stdout (plan R2-2). apimode.go is unchanged: the root
// package's stdout writer points at stderr for this one call.
func shareAccount(ctx context.Context, sess *apiSession, o shareOpts, errw io.Writer) (apiAcct, error) {
	a := apiAccount(&o.acct, &o.acctID)
	if a.Seg != "" {
		return a, nil
	}
	saved := stdout
	stdout = errw
	defer func() { stdout = saved }()
	return sess.defaultAccount(ctx)
}

// shareLifetime says a duration in whole hours (or minutes under an hour),
// pluralised.
func shareLifetime(d time.Duration) string {
	if h := int((d + 30*time.Minute) / time.Hour); h >= 1 {
		if h == 1 {
			return "1 hour"
		}
		return strconv.Itoa(h) + " hours"
	}
	m := int((d + 30*time.Second) / time.Minute)
	if m <= 1 {
		return "1 minute"
	}
	return strconv.Itoa(m) + " minutes"
}

// shareConsole is pubshare.Console over the CLI's session: the share door with
// the person's login, then the link doors with the share's own credential.
type shareConsole struct {
	sess *apiSession
	acct apiAcct
	// tok is a session holding the share's own credential, made once by
	// Mint, so the link-door calls construct no client of their own.
	tok *apiSession
}

func (c *shareConsole) MintShare(ctx context.Context, name string) (pubshare.Grant, error) {
	p := "/api/cli/shares/" + url.PathEscape(c.acct.Seg)
	if c.acct.Exact {
		p += "?exact=sqid"
	}
	status, body, err := c.sess.postJSON(ctx, p, map[string]string{"name": name})
	if err != nil {
		return pubshare.Grant{}, err
	}
	if status != http.StatusCreated {
		return pubshare.Grant{}, apiErrorFromBody(status, body)
	}
	var g pubshare.Grant
	if err := json.Unmarshal(body, &g); err != nil || g.Token == "" || g.Channel == "" {
		return pubshare.Grant{}, fmt.Errorf("the console's answer to a new share could not be read")
	}
	c.tok = &apiSession{c: newConsoleClient(c.sess.c.base, g.Token), console: c.sess.console}
	return g, nil
}

func (c *shareConsole) PublishShare(ctx context.Context, g pubshare.Grant) (string, error) {
	status, body, err := c.tok.postJSON(ctx, "/api/link/publications", map[string]string{"app": g.Name})
	if err != nil {
		return "", err
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return "", apiErrorFromBody(status, body)
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.URL == "" {
		return "", fmt.Errorf("the console's answer to the share's publication could not be read")
	}
	return out.URL, nil
}

func (c *shareConsole) ShareLive(ctx context.Context, g pubshare.Grant) error {
	status, body, err := c.tok.getJSON(ctx, "/api/link")
	switch {
	case err != nil:
		return err
	case status == http.StatusUnauthorized:
		return pubshare.ErrStopped
	case status != http.StatusOK:
		return apiErrorFromBody(status, body)
	}
	return nil
}

func (c *shareConsole) StopShare(ctx context.Context, g pubshare.Grant) pubshare.StopResult {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	status, _, err := c.tok.sendJSON(ctx, http.MethodDelete, "/api/link", struct{}{})
	switch {
	case err != nil:
		return pubshare.StopUnconfirmed
	case status == http.StatusNoContent || status == http.StatusAccepted:
		return pubshare.StopConfirmed
	case status == http.StatusUnauthorized:
		return pubshare.StopElsewhere
	}
	return pubshare.StopUnconfirmed
}
