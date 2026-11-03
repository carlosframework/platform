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
)

const systemManagedPath = "/api/cli/system/managed-fleets"

// COPY: help, errors and display in this file await controller copy review.
const systemManagedUsage = `usage: carlos system managed-fleets show
       carlos system managed-fleets set --file f.json

show or replace managed fleet settings. requires a configured system operator.
`

func runSystemManagedFleets(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, systemManagedUsage)
		os.Exit(2)
	}
	if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(stdout, systemManagedUsage)
		return
	}
	if args[0] != "show" && args[0] != "set" {
		log.Fatal(systemManagedUsage)
	}
	fs := flag.NewFlagSet("system managed-fleets "+args[0], flag.ExitOnError)
	console := consoleOption(fs, "console origin (default: the only logged-in one)")
	file := fs.String("file", "", "JSON settings file (required for set)")
	fs.Usage = flagUsage(fs, systemManagedUsage)
	fs.Parse(args[1:])
	if fs.NArg() != 0 || (args[0] == "set" && *file == "") || (args[0] == "show" && *file != "") {
		log.Fatal(systemManagedUsage)
	}
	var config json.RawMessage
	if args[0] == "set" {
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
