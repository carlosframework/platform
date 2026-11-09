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

	"github.com/carlosframework/platform/internal/clireg"
)

const systemManagedPath = "/api/cli/system/managed-fleets"

// COPY: help, errors and display in this file await controller copy review.
const systemManagedUsage = `usage: carlos system managed-fleets show
       carlos system managed-fleets set --file f.json

show or replace managed fleet settings. requires a configured system operator.
`

// systemManagedFleetsCommand is `carlos system managed-fleets <show|set>`.
// Bare is the usage on stderr, exit 2; a help word the usage on stdout,
// exit 0; any other word log.Fatal with the usage, exit 1.
func systemManagedFleetsCommand() *clireg.Node {
	verb := func(name string) *clireg.Node {
		return raw(name, clireg.Operator, func(args []string) { runSystemManagedFleets(name, args) })
	}
	return &clireg.Node{
		Name:     "managed-fleets",
		Audience: clireg.Operator,
		Children: []*clireg.Node{verb("show"), verb("set")},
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
	file := fs.String("file", "", "JSON settings file (required for set)")
	fs.Usage = flagUsage(fs, systemManagedUsage)
	fs.Parse(args)
	if fs.NArg() != 0 || (verb == "set" && *file == "") || (verb == "show" && *file != "") {
		log.Fatal(systemManagedUsage)
	}
	var config json.RawMessage
	if verb == "set" {
		b, err := os.ReadFile(*file)
		if err != nil {
			log.Fatal(err)
		}
		if !json.Valid(b) {
			log.Fatal("managed fleet settings must be valid JSON")
		}
		config = b
	}
	s := requireDeployAPISession(*console)
	if err := s.systemManagedFleets(context.Background(), config, stdout); err != nil {
		log.Fatal(err)
	}
}
func (s *apiSession) systemManagedFleets(ctx context.Context, config json.RawMessage, w io.Writer) error {
	st, h, b, err := s.sendJSONHeader(ctx, http.MethodGet, systemManagedPath, nil, nil)
	if err != nil {
		return err
	}
	if st != 200 {
		return apiErrorFromBody(st, b)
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
