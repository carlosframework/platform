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
)

// carlos system hosts-used status (nearest-region never-reuse, plan Task 4):
// the console's hostname history, its mode and how many hostnames it has
// recorded, with the work still settling. Ops account owners and
// CARLOS_SYSTEM_OPERATORS. It reads and never writes.

const hostsUsedStatusDoor = "/api/cli/system/hosts-used/status"

// hostsUsedStatusView is what the door answers. A nil count is one the
// console does not report yet.
type hostsUsedStatusView struct {
	Mode               string `json:"mode"`
	Marks              int    `json:"marks"`
	InflightCreates    *int   `json:"inflight_creates"`
	PendingAllocations int    `json:"pending_allocations"`
	PendingRetirements int    `json:"pending_retirements"`
	UnfinishedMoves    *int   `json:"unfinished_moves"`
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

// hostsUsedModeLine says what each mode means for a create. Drafts: the
// copy review of these lines comes with merge B.
func hostsUsedModeLine(mode string) string {
	switch mode {
	case "incomplete":
		return "mode: incomplete. new hostnames are recorded, and a hostname that held data is not refused yet"
	case "activating":
		return "mode: activating. new instances, moves and placement changes are paused"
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
	if st.InflightCreates != nil {
		fmt.Fprintf(w, "create requests in progress: %d\n", *st.InflightCreates)
	}
	fmt.Fprintf(w, "instance creates still settling: %d\n", st.PendingAllocations)
	fmt.Fprintf(w, "instance deletes still settling: %d\n", st.PendingRetirements)
	if st.UnfinishedMoves != nil {
		fmt.Fprintf(w, "moves not finished: %d\n", *st.UnfinishedMoves)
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
