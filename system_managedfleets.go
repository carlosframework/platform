package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/clireg"
)

const systemManagedPath = "/api/cli/system/managed-fleets"

// COPY: help, errors and display in this file await controller copy review.
const systemManagedUsage = `usage: carlos system managed-fleets show
       carlos system managed-fleets set --file f.json
       carlos system managed-fleets set --allow-accounts id,id
       carlos system managed-fleets set --clear-allow-accounts
       carlos system managed-fleets confirm-gone <fleet> <label>

show or replace managed fleet settings. requires a configured system operator.
--file replaces all settings. omitting allow_accounts removes the account restriction.
--allow-accounts limits new fleets and boxes to the listed account IDs. --clear-allow-accounts removes that restriction.
confirm-gone records that a lost managed box's machine is gone, after you checked the cloud account. the box is then removed and stops counting toward the limit.
`

// systemManagedFleetsCommand is `carlos system managed-fleets
// <show|set|confirm-gone>`.
// Bare is the usage on stderr, exit 2; a help word the usage on stdout,
// exit 0; any other word log.Fatal with the usage, exit 1.
func systemManagedFleetsCommand() *clireg.Node {
	verb := func(name string) *clireg.Node {
		return raw(name, clireg.Operator, func(args []string) { runSystemManagedFleets(name, args) })
	}
	return &clireg.Node{
		Name:     "managed-fleets",
		Audience: clireg.Operator,
		Children: []*clireg.Node{verb("show"), verb("set"), rawErr("confirm-gone", clireg.Operator, runSystemManagedConfirmGone)},
		Fallback: func(args, _ []string) {
			if len(args) == 0 {
				fmt.Fprint(os.Stderr, systemManagedUsage)
				os.Exit(2)
			}
			if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
				fmt.Fprint(stdout, systemManagedUsage)
				return
			}
			log.Fatal(systemManagedUsage)
		},
	}
}

// runSystemManagedFleets runs show or set (verb) with the arguments after it.
func runSystemManagedFleets(verb string, args []string) {
	fs := flag.NewFlagSet("system managed-fleets "+verb, flag.ExitOnError)
	console := consoleOption(fs, "console origin (default: the only logged-in one)")
	file := fs.String("file", "", "replace all settings with a JSON file")
	allow := fs.String("allow-accounts", "", "comma-separated account IDs")
	clearList := fs.Bool("clear-allow-accounts", false, "remove the account restriction")
	fs.Usage = flagUsage(fs, systemManagedUsage)
	fs.Parse(args)
	changes := 0
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "file", "allow-accounts", "clear-allow-accounts":
			changes++
		}
	})
	validSet := changes == 1 && (*file != "" || *allow != "" || *clearList)
	if fs.NArg() != 0 || verb == "show" && changes != 0 || verb == "set" && !validSet {
		log.Fatal(systemManagedUsage)
	}
	var config json.RawMessage
	if *file != "" {
		b, err := os.ReadFile(*file)
		if err != nil {
			log.Fatal(err)
		}
		if !json.Valid(b) {
			log.Fatal("managed fleet settings must be valid JSON")
		}
		config = b
	}
	var accounts []string
	if *allow != "" {
		accounts = strings.Split(*allow, ",")
		for i := range accounts {
			accounts[i] = strings.TrimSpace(accounts[i])
		}
	} else if *clearList {
		accounts = []string{}
	}
	s := requireDeployAPISession(*console)
	if err := s.systemManagedFleets(context.Background(), config, accounts, stdout); err != nil {
		log.Fatal(err)
	}
}
func (s *apiSession) systemManagedFleets(ctx context.Context, config json.RawMessage, accounts []string, w io.Writer) error {
	st, h, b, err := s.sendJSONHeader(ctx, http.MethodGet, systemManagedPath, nil, nil)
	if err != nil {
		return err
	}
	if st != 200 {
		return apiErrorFromBody(st, b)
	}
	// A list-only edit uses the settings and ETag from the same read.
	// Preserve unrelated fields, including integer limits.
	if accounts != nil {
		var settings map[string]json.RawMessage
		if err := json.Unmarshal(b, &settings); err != nil || settings == nil {
			return errors.New("could not read managed fleet settings")
		}
		delete(settings, "account_names")
		if len(accounts) == 0 {
			delete(settings, "allow_accounts")
		} else {
			settings["allow_accounts"], _ = json.Marshal(accounts)
		}
		config, err = json.Marshal(settings)
		if err != nil {
			return err
		}
	}
	if config != nil {
		hdr := make(http.Header)
		hdr.Set("If-Match", h.Get("ETag"))
		st, _, b, err = s.sendJSONHeader(ctx, http.MethodPut, systemManagedPath, config, hdr)
		if err != nil {
			return err
		}
		if st == 409 {
			return errors.New("managed fleet settings changed. run carlos system managed-fleets show and check them before trying again")
		}
		if st != 200 {
			return apiErrorFromBody(st, b)
		}
	}
	var pretty any
	if err = json.Unmarshal(b, &pretty); err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(pretty)
}

// systemManagedConfirmGonePath is the operator door confirm-gone posts to.
const systemManagedConfirmGonePath = systemManagedPath + "/confirm-gone"

// runSystemManagedConfirmGone is `carlos system managed-fleets confirm-gone
// <fleet> <label>` (managed fleets 2c-lite Task 7, Paul's rule 18): one POST
// to the console's confirm-gone door, which checks the machine afresh
// before it confirms anything, then the console's sentence. Flag and
// argument errors print systemManagedUsage, as show and set do.
func runSystemManagedConfirmGone(args []string) error {
	fs := flag.NewFlagSet("system managed-fleets confirm-gone", flag.ContinueOnError)
	console := consoleOption(fs, "console origin (default: the only logged-in one)")
	accept := acceptUnsavedFlag(fs)
	fs.Usage = flagUsage(fs, systemManagedUsage)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return exitCode(2)
	}
	if fs.NArg() != 2 || validFleetName(fs.Arg(0)) != nil || validBoxLabel(fs.Arg(1)) != nil {
		return &exitError{code: 1, err: errors.New(systemManagedUsage)}
	}
	sess, err := fleetsSession(*console)
	if err != nil {
		return &exitError{code: 1, err: err}
	}
	sess.acceptUnsaved = *accept
	msg, err := sess.confirmManagedGone(context.Background(), fs.Arg(0), fs.Arg(1))
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, msg)
	return nil
}

// confirmManagedGone asks the console to confirm that fleet/label's machine
// is gone: the console's sentence, or its refusal as an error.
func (s *apiSession) confirmManagedGone(ctx context.Context, fleet, label string) (string, error) {
	code, body, err := s.postAsking(ctx, systemManagedConfirmGonePath, struct {
		Fleet string `json:"fleet"`
		Label string `json:"label"`
	}{fleet, label}, askMove)
	if err != nil {
		return "", err
	}
	if code != http.StatusOK {
		return "", apiErrorFromBody(code, body)
	}
	var out struct {
		Message string `json:"message"`
	}
	if err = json.Unmarshal(body, &out); err != nil || out.Message == "" {
		return "", fmt.Errorf("unexpected response (status %d)", code)
	}
	return out.Message, nil
}
