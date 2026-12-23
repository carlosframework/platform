package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/clireg"
)

// `carlos apps icon`: the picture shown beside an app in the console
// (docs/superpowers/specs/2026-12-23-app-icons-design.md).
const (
	appsIconSetUsage    = "usage: carlos apps icon set <app> <file>"
	appsIconRemoveUsage = "usage: carlos apps icon remove <app>"
	appsIconUsage       = `usage: carlos apps icon set <app> <file>
       carlos apps icon remove <app>

  set     show a picture of yours beside the app in the console: a PNG,
          JPEG, GIF, WebP, ICO or SVG, up to 512 KB. square works best
  remove  stop showing it
`
	appsIconSaved      = "%s: icon saved"
	appsIconRemoved    = "%s: icon removed"
	appsIconNone       = "%s has no icon to remove"
	appsIconError      = "apps icon: %w"
	appsIconTooBig     = "apps icon: %s is over 512 KB. choose a smaller one"
	appsIconNotFound   = "not found: either %s is not an app in this account, or this console predates app icons (update the console, then run this again)"
	appsIconDirectMode = "apps icon needs a console. sign in with carlos auth login, then run it again"
)

// appsIconMax is appicon.MaxInput, the console's limit. It is written out
// here to keep the picture decoders out of this binary.
const appsIconMax = 512 << 10

func appsIconCommand() *clireg.Node {
	return &clireg.Node{
		Name:     "icon",
		Audience: clireg.Customer,
		Children: []*clireg.Node{
			rawErr("set", clireg.Customer, runAppsIconSet),
			rawErr("remove", clireg.Customer, runAppsIconRemove),
		},
		FallbackErr: func(args, consumed []string) error {
			fmt.Fprint(os.Stderr, appsIconUsage)
			return exitCode(1)
		},
	}
}

func runAppsIconSet(args []string) error {
	sess, acct, words, err := appsIconArgs("set", appsIconSetUsage, 2, args)
	if err != nil {
		return appsSetFailed(err)
	}
	app := words[0]
	image, err := readIconFile(words[1])
	if err != nil {
		return appsSetFailed(err)
	}
	if _, err := sess.appIcon(http.MethodPut, acct, app, map[string]any{"image": image}); err != nil {
		return appsSetFailed(err)
	}
	fmt.Fprintf(stdout, appsIconSaved+"\n", app)
	return nil
}

func readIconFile(name string) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, fmt.Errorf(appsIconError, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, appsIconMax+1))
	if err != nil {
		return nil, fmt.Errorf(appsIconError, err)
	}
	if len(b) > appsIconMax {
		return nil, fmt.Errorf(appsIconTooBig, name)
	}
	return b, nil
}

func runAppsIconRemove(args []string) error {
	sess, acct, words, err := appsIconArgs("remove", appsIconRemoveUsage, 1, args)
	if err != nil {
		return appsSetFailed(err)
	}
	body, err := sess.appIcon(http.MethodDelete, acct, words[0], struct{}{})
	if err != nil {
		return appsSetFailed(err)
	}
	var out struct {
		Removed bool `json:"removed"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return appsSetFailed(fmt.Errorf(appsIconError, err))
	}
	msg := appsIconRemoved
	if !out.Removed {
		msg = appsIconNone
	}
	fmt.Fprintf(stdout, msg+"\n", words[0])
	return nil
}

// appsIconArgs reads one icon verb's line: exactly n words, the app first,
// before or after the flags.
func appsIconArgs(verb, usage string, n int, args []string) (*apiSession, apiAcct, []string, error) {
	var none apiAcct
	var words []string
	for len(args) > 0 && len(words) < n && !strings.HasPrefix(args[0], "-") {
		words, args = append(words, args[0]), args[1:]
	}
	fs := flag.NewFlagSet("apps icon "+verb, flag.ExitOnError)
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", "account sqid, matched as a sqid only")
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, usage)
	fs.Parse(args)
	if words = append(words, fs.Args()...); len(words) != n {
		return nil, none, nil, errors.New(usage)
	}
	words[0] = strings.TrimSpace(words[0])
	if err := validAppName(words[0]); err != nil {
		return nil, none, nil, fmt.Errorf(appsIconError, err)
	}
	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		return nil, none, nil, err
	}
	if sess == nil {
		return nil, none, nil, errors.New(appsIconDirectMode)
	}
	return sess, resolvedAccount(sess, acctRaw, acctIDRaw), words, nil
}

func (s *apiSession) appIcon(method string, a apiAcct, app string, in any) ([]byte, error) {
	status, body, err := s.sendJSON(context.Background(), method, apiPath(a, app, "/icon"), in)
	switch {
	case err != nil:
		return nil, fmt.Errorf(appsIconError, err)
	case status == http.StatusOK:
		return body, nil
	case status == http.StatusNotFound && !hasJSONError(body):
		return nil, fmt.Errorf(appsIconNotFound, app)
	}
	return nil, fmt.Errorf(appsIconError, apiErrorFromBody(status, body))
}
