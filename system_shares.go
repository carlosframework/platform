package main

// carlos system shares stop (public share spec §4.5): an operator ends the
// share serving a host or URL.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/carlosframework/platform/internal/clireg"
)

const copySHC25 = "usage: carlos system shares stop <host or URL>"

func systemSharesCommand() *clireg.Node {
	const op = clireg.Operator
	return &clireg.Node{
		Name:     "shares",
		Audience: op,
		Children: []*clireg.Node{rawErr("stop", op, runSystemSharesStop)},
		// Bare or asking for help: the usage, exit 0. Anything else is
		// not a verb here: the usage as the error.
		FallbackErr: func(args, consumed []string) error {
			if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
				fmt.Fprintln(stdout, copySHC25)
				return nil
			}
			return errors.New(copySHC25)
		},
	}
}

func runSystemSharesStop(args []string) error {
	return systemSharesStop(context.Background(), args)
}

func systemSharesStop(ctx context.Context, args []string) error {
	var host, console string
	rest := args
	for len(rest) > 0 {
		switch {
		case (rest[0] == "--console" || rest[0] == "-console") && len(rest) > 1 && console == "":
			console, rest = rest[1], rest[2:]
		case host == "" && len(rest[0]) > 0 && rest[0][0] != '-':
			host, rest = rest[0], rest[1:]
		default:
			return errors.New(copySHC25)
		}
	}
	if host == "" {
		return errors.New(copySHC25)
	}
	sess, err := resolveMode(console)
	if err != nil {
		return err
	}
	if sess == nil {
		return errors.New(fillLinkCopy(copyLinkDirectMode, "verb", "system shares"))
	}
	status, body, err := sess.postJSON(ctx, "/api/cli/system/shares/stop", map[string]string{"host": host})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	var out struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &out) == nil && out.Message != "" {
		fmt.Fprintln(stdout, out.Message)
	}
	return nil
}
