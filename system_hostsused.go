package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
)

// carlos system hosts-used status (nearest-region never-reuse): the
// console's hostname history, its mode, how many hostnames it has recorded,
// the closed fleets and the floor. Ops account owners and
// CARLOS_SYSTEM_OPERATORS. It reads and never writes. Activation and
// operator invalidation are offline, on the console's box with the console
// stopped (console hosts-used).

const hostsUsedStatusDoor = "/api/cli/system/hosts-used/status"

// hostsUsedStatusView is what the door answers.
type hostsUsedStatusView struct {
	Mode   string   `json:"mode"`
	Marks  int      `json:"marks"`
	Closed []string `json:"closed"`
	Floor  *struct {
		Version string `json:"version"`
		Commit  string `json:"commit"`
	} `json:"floor"`
}

type roleGet func(ctx context.Context, path string) (int, []byte, error)

func systemHostsUsedStatus(ctx context.Context, get roleGet) (hostsUsedStatusView, error) {
	status, body, err := get(ctx, hostsUsedStatusDoor)
	if err != nil {
		return hostsUsedStatusView{}, err
	}
	if status != http.StatusOK {
		return hostsUsedStatusView{}, apiErrorFromBody(status, body)
	}
	var st hostsUsedStatusView
	if err := json.Unmarshal(body, &st); err != nil {
		return hostsUsedStatusView{}, fmt.Errorf("unreadable response: %w", err)
	}
	return st, nil
}

// hostsUsedModeLine says what each mode means for a create. The approved
// strings: docs/superpowers/notes/copy/nearest-region-never-reuse-b.md.
func hostsUsedModeLine(mode string) string {
	switch mode {
	case "incomplete":
		return "mode: incomplete. new hostnames are recorded, and a hostname that held data is not refused yet"
	case "active":
		return "mode: active. a hostname that has held data is never created again"
	case "invalidated":
		return "mode: invalidated. new instances are refused until a fresh inventory completes"
	}
	return "mode: " + mode
}

func printHostsUsedStatus(w io.Writer, st hostsUsedStatusView) {
	fmt.Fprintln(w, hostsUsedModeLine(st.Mode))
	fmt.Fprintf(w, "hostnames recorded: %d\n", st.Marks)
	if len(st.Closed) > 0 {
		names := make([]string, len(st.Closed))
		for i, c := range st.Closed {
			names[i] = strings.TrimPrefix(c, "fleet:")
		}
		fmt.Fprintf(w, "closed fleets: %s\n", strings.Join(names, ", "))
	}
	if st.Floor != nil {
		fmt.Fprintf(w, "floor: %s (%s)\n", st.Floor.Version, st.Floor.Commit)
	}
}

// runSystemHostsUsedVerb is `carlos system hosts-used status`.
func runSystemHostsUsedVerb(rest []string) {
	if len(rest) == 0 || rest[0] != "status" {
		systemUsage()
		os.Exit(2)
	}
	fs := flag.NewFlagSet("system hosts-used status", flag.ExitOnError)
	consoleFlag := consoleOption(fs, "console origin (default: the only logged-in one)")
	fs.Parse(rest[1:])
	if fs.NArg() != 0 {
		fs.Usage()
		os.Exit(2)
	}
	sess := requireDeployAPISession(*consoleFlag)
	printUsing(stdout, sess)
	st, err := systemHostsUsedStatus(context.Background(), sess.getJSON)
	if err != nil {
		log.Fatalf("carlos system hosts-used status: %v", err)
	}
	printHostsUsedStatus(stdout, st)
}
