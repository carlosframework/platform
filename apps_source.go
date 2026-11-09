package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
)

const sourceIntegrity = "Source failed integrity or size checks. Nothing was saved."
const sourceTemporary = "Source download is temporarily unavailable. Try again."
const sourceExists = "Output already exists. Choose another `--output` path."
const sourcePullUsage = "carlos apps source pull --app <app> [--account <name-or-sqid> | --account-id <sqid>] --console <origin> [--output <path>]"

// appsSourceCommand is `carlos apps source`: pull is its one word;
// anything else, bare and -h included, is sourcePullUsage, exit 1.
func appsSourceCommand() *clireg.Node {
	return &clireg.Node{
		Name:     "source",
		Audience: clireg.Customer,
		Children: []*clireg.Node{raw("pull", clireg.Customer, runAppsSourcePull)},
		Fallback: func(args, consumed []string) {
			log.Fatal(sourcePullUsage)
		},
	}
}

func runAppsSourcePull(args []string) {
	fs := flag.NewFlagSet("apps source pull", flag.ExitOnError)
	app := appFlag(fs, "app name")
	account := fs.String("account", "", "account (sqid or name)")
	accountID := fs.String("account-id", "", "account sqid")
	console := consoleOption(fs, "console origin")
	output := fs.String("output", "", "<path>")
	fs.Usage = flagUsage(fs, sourcePullUsage)
	fs.Parse(args)
	if fs.NArg() != 0 || strings.TrimSpace(*app) == "" {
		log.Fatal(sourcePullUsage)
	}
	if err := validAppName(*app); err != nil {
		log.Fatal(err)
	}
	sess, err := resolveMode(*console)
	var missing *notLoggedInError
	if sess == nil && (err == nil || errors.As(err, &missing) || errors.Is(err, errNoDeploymentTarget)) {
		origin, originErr := loginConsole(*console)
		if originErr != nil {
			log.Fatal(originErr)
		}
		log.Fatalf("Sign in with `carlos auth login --console %s`.", origin)
	}
	if err != nil {
		log.Fatal(err)
	}
	acct := resolvedAccount(sess, account, accountID)
	if *output == "" {
		*output = *app + "-source.tar.gz"
	}
	at, err := pullAppSource(context.Background(), sess.c, apiPath(acct, *app, "/source"), *output)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(stdout, "Saved claimed-at source to %s (%s)\n", *output, at)
}

func pullAppSource(ctx context.Context, c *consoleClient, path, output string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := os.Lstat(output); err == nil {
		return "", errors.New(sourceExists)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", errors.New(sourceTemporary)
	}
	f, err := os.CreateTemp(filepath.Dir(output), ".carlos-source-*")
	if err != nil {
		return "", errors.New(sourceTemporary)
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+path, nil)
	if err != nil {
		return "", errors.New(sourceTemporary)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept-Encoding", "identity")
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: neverFollow, Transport: c.transport()}
	res, err := client.Do(req)
	if err != nil {
		return "", errors.New(sourceTemporary)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 200:
	case 401:
		return "", fmt.Errorf("Sign in with `carlos auth login --console %s`.", c.base)
	case 404: // The authenticated missing-snapshot refusal is distinct from the opaque gate.
		b, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		if strings.TrimSpace(string(b)) == "No saved source for this app." {
			return "", errors.New("No saved source for this app.")
		}
		return "", errMembershipNotFound
	case 429:
		return "", errors.New("Too many source downloads. Try again in a minute.")
	default:
		return "", errors.New(sourceTemporary)
	}
	if res.ContentLength <= 0 || res.ContentLength > demo.SourceMaxBytes || res.Header.Get("Content-Encoding") != "" || res.Header.Get("Content-Type") != "application/gzip" {
		return "", errors.New(sourceIntegrity)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, demo.SourceMaxBytes+1))
	if err != nil || int64(len(b)) != res.ContentLength {
		return "", errors.New(sourceIntegrity)
	}
	src, err := demobuild.ValidateArchive(bytes.NewReader(b))
	if err != nil || src.SHA256 != res.Header.Get("X-Carlos-Source-SHA256") {
		return "", errors.New(sourceIntegrity)
	}
	at, err := time.Parse(time.RFC3339, res.Header.Get("X-Carlos-Source-Claimed-At"))
	if err != nil {
		return "", errors.New(sourceIntegrity)
	}
	if _, err = f.Write(b); err != nil {
		return "", errors.New(sourceTemporary)
	}
	if err = f.Close(); err != nil {
		return "", errors.New(sourceTemporary)
	}
	if err = ctx.Err(); err != nil {
		return "", errors.New(sourceTemporary)
	}
	if err = os.Link(f.Name(), output); err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", errors.New(sourceExists)
		}
		return "", errors.New(sourceTemporary)
	}
	return at.UTC().Format(time.RFC3339), nil
}
