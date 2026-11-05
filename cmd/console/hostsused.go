package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
)

// console hosts-used roster | activate | invalidate | raise-floor (nearest-region
// never-reuse; Paul's cut on #404): the hostname history is made active, and
// invalidated by an operator, offline, on the console's box with the
// console stopped. roster, activate and invalidate take the console's serve
// lock (servelock_*.go) for their whole run, which `console serve` holds while
// it serves, so they refuse while it runs and it cannot start under them.

// The approved rework strings (nearest-region-never-reuse-b.md, the rework list).
const (
	msgConsoleRunning = "the console is running. stop it, then run this again"                                             // N1
	msgServeLockHeld  = "another console, or a hosts-used command, holds %s. stop it, then start the console"              // N8
	msgRosterWritten  = "roster written to %s: %d targets to scan"                                                         // N2
	msgActivated      = "the hostname history is complete. %d hostnames recorded"                                          // B8
	msgInvalidated    = "the hostname history is invalidated. new instances are refused until a fresh inventory completes" // B9
)

// multiFlag is a repeatable string flag.
type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func hostsActivationFromEnv() console.HostsActivation {
	return console.HostsActivation{
		DB:           openConsoleDB(),
		Releases:     openStore(nil),
		Registry:     envOr("CARLOS_REGISTRY", "/data/registry.db"),
		HostClaim:    hostClaimEnabled(os.Getenv),
		MovesEnabled: moves.Enabled(os.Getenv),
		Floor:        console.HostsFloorNow(),
	}
}

// holdServeLock proves the console is stopped, or exits.
func holdServeLock() *os.File {
	f, err := takeServeLock(envOr("CONSOLE_DB", "/data/console/console.db"))
	if errors.Is(err, errServeLockHeld) {
		log.Fatal(msgConsoleRunning)
	}
	if err != nil {
		log.Fatalf("console hosts-used: take the serve lock: %v", err)
	}
	return f
}

// readListings reads the adapter's output: one TargetListing per line.
func readListings(r io.Reader) ([]provision.TargetListing, error) {
	dec := json.NewDecoder(bufio.NewReader(r))
	var out []provision.TargetListing
	for {
		var l provision.TargetListing
		if err := dec.Decode(&l); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
}

func runHostsUsed(args []string) {
	if len(args) == 0 {
		usage()
	}
	ctx := context.Background()
	switch args[0] {
	case "roster":
		fs := flag.NewFlagSet("hosts-used roster", flag.ExitOnError)
		out := fs.String("o", "", "the roster file to write")
		fs.Parse(args[1:])
		if *out == "" || fs.NArg() != 0 {
			usage()
		}
		lock := holdServeLock()
		defer lock.Close()
		a := console.HostsActivation{Releases: openStore(nil), Registry: envOr("CARLOS_REGISTRY", "/data/registry.db")}
		r, err := a.Roster(ctx)
		if err != nil {
			log.Fatalf("console hosts-used roster: %v", err)
		}
		b, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile(*out, append(b, '\n'), 0o600); err != nil {
			log.Fatalf("console hosts-used roster: %v", err)
		}
		fmt.Printf(msgRosterWritten+"\n", *out, len(r.Targets))
	case "activate":
		fs := flag.NewFlagSet("hosts-used activate", flag.ExitOnError)
		rosterPath := fs.String("roster", "", "the roster file the scan covered")
		listingsPath := fs.String("listings", "", "the scan output")
		var closeFleets multiFlag
		fs.Var(&closeFleets, "close-fleet", "a fleet to close instead of scanning (repeatable)")
		fs.Parse(args[1:])
		if *rosterPath == "" || *listingsPath == "" || fs.NArg() != 0 {
			usage()
		}
		lock := holdServeLock()
		defer lock.Close()
		rb, err := os.ReadFile(*rosterPath)
		if err != nil {
			log.Fatalf("console hosts-used activate: %v", err)
		}
		var roster console.HostsRoster
		if err := json.Unmarshal(rb, &roster); err != nil {
			log.Fatalf("console hosts-used activate: %s: %v", *rosterPath, err)
		}
		lf, err := os.Open(*listingsPath)
		if err != nil {
			log.Fatalf("console hosts-used activate: %v", err)
		}
		listings, err := readListings(lf)
		lf.Close()
		if err != nil {
			log.Fatalf("console hosts-used activate: %s: %v", *listingsPath, err)
		}
		n, err := hostsActivationFromEnv().Activate(ctx, roster, listings, closeFleets)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf(msgActivated+"\n", n)
	case "raise-floor":
		// The floor names a release (hostsused_floor.go). No serve lock and
		// no database: only activate writes the floor besides this, under
		// the lock, and this write is conditional on the floor it read. So
		// it runs anywhere with the bucket and a platform checkout.
		fs := flag.NewFlagSet("hosts-used raise-floor", flag.ExitOnError)
		rel := fs.String("release", "", "the release the floor names from now on")
		checkout := fs.String("checkout", "", "a platform checkout that has the release's tag")
		fs.Parse(args[1:])
		if *rel == "" || *checkout == "" || fs.NArg() != 0 {
			usage()
		}
		from, to, err := console.RaiseHostsFloor(ctx, openStore(nil), console.HostsFloorNow(), *rel, console.GitCheckout{Dir: *checkout})
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(console.MsgFloorRaised(from, to))
	case "invalidate":
		if len(args) != 1 {
			usage()
		}
		lock := holdServeLock()
		defer lock.Close()
		if err := hostsActivationFromEnv().Invalidate(ctx); err != nil {
			log.Fatal(err)
		}
		fmt.Println(msgInvalidated)
	default:
		usage()
	}
}
