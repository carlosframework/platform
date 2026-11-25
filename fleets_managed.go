package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"sort"
	"text/tabwriter"
)

func runFleetsShow(args []string) {
	fs := flag.NewFlagSet("fleets show", flag.ExitOnError)
	// COPY: flag descriptions and usage.
	acctRaw := fs.String("account", "", "account name or ID")
	acctIDRaw := fs.String("account-id", "", "exact account ID; overrides --account")
	consoleFlag := consoleOption(fs, "console to read the fleet from")
	fs.Usage = flagUsage(fs, "<fleet>")
	fs.Parse(args)
	if fs.NArg() != 1 {
		fs.Usage()
		log.Fatal("fleets show: provide one fleet name")
	} // COPY
	name := fs.Arg(0)
	if err := validFleetName(name); err != nil {
		log.Fatal(err)
	}
	sess := fleetsSignedInSession(*consoleFlag)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := sess.followManagedFleet(ctx, acct, name, stdout); err != nil {
		log.Fatal(err)
	}
}

// COPY: the credential state lines await controller copy review.
const msgFleetNeedsOperator = "Credentials: needs-operator. an access key delivered to an earlier box, other than the key boxes use now, is still live. an operator must delete that key in IAM before boxes can be added"
const msgFleetKeyInactive = "Credentials: needs-operator. the access key this fleet's boxes use is deactivated in IAM. an operator must make it active again before boxes can be added"                            // COPY
const msgFleetKeyMissing = "Credentials: needs-operator. the access key this fleet's boxes use no longer exists in IAM. boxes cannot be added until the fleet is given a new key, which the console cannot do yet" // COPY

func printFleetShow(w io.Writer, out apiFleetShowReply) {
	fmt.Fprintln(w, out.Name)
	// Shown whether or not an operation is open: it blocks every later add.
	switch {
	case out.CredentialState == "needs-operator" && out.CredentialReason == "delivered_key_other_than_keep_still_live":
		fmt.Fprintln(w, msgFleetNeedsOperator)
	case out.CredentialState == "needs-operator" && out.CredentialReason == "fleet_access_key_missing":
		fmt.Fprintln(w, msgFleetKeyMissing)
	case out.CredentialState == "needs-operator" && out.CredentialReason == "fleet_access_key_inactive":
		fmt.Fprintln(w, msgFleetKeyInactive)
	case out.CredentialState != "":
		fmt.Fprintf(w, "Credentials: %s %s\n", out.CredentialState, out.CredentialReason) // COPY
	}
	if op := out.Operation; op != nil {
		fmt.Fprintf(w, "Operation %s: %s %s %s\n", op.ID, op.State, op.Outcome, op.Error) // COPY
		printManagedPlan(w, op.Plan)
	}
	if len(out.Boxes) == 0 {
		fmt.Fprintln(w, "no boxes")
		return
	} // COPY
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "BOX\tSTATE\tVERSION\tLAST ERROR") // COPY
	for _, b := range out.Boxes {
		version := b.Version
		if version == "" {
			version = "unknown"
		} // COPY
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", b.Label, b.State, version, b.LastError)
	}
	tw.Flush()
	for _, b := range out.Boxes {
		keys := make([]string, 0, len(b.Checks))
		for key := range b.Checks {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			check := b.Checks[key]
			fmt.Fprintf(w, "  %s %s: %s %s\n", b.Label, key, check.State, check.Reason)
		}
		if b.Boot != "" {
			fmt.Fprintf(w, "  %s boot: %s\n", b.Label, b.Boot) // COPY
		}
	}
}

// COPY: flags, usage and errors await controller review.
func runFleetsManagedAdd(args []string) {
	fs := flag.NewFlagSet("fleets boxes add", flag.ExitOnError)
	boxes := fs.Int("boxes", 0, "number of boxes to add")
	acctRaw := fs.String("account", "", "account name or ID")
	acctIDRaw := fs.String("account-id", "", "exact account ID; overrides --account")
	consoleFlag := consoleOption(fs, "console to add boxes through")
	fs.Usage = flagUsage(fs, "<fleet>")
	fs.Parse(args)
	if fs.NArg() != 1 || *boxes <= 0 {
		log.Fatal("usage: carlos fleets boxes add --boxes <count> <fleet>")
	}
	name := fs.Arg(0)
	if err := validFleetName(name); err != nil {
		log.Fatal(err)
	}
	sess := fleetsSignedInSession(*consoleFlag)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	runManagedFleetCommand(sess, acct, name, "add", "", "", *boxes)
}
func runManagedFleetCommand(s *apiSession, a apiAcct, name, kind, region, size string, boxes int) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := s.runManagedFleet(ctx, a, name, kind, region, size, hex.EncodeToString(raw[:]), boxes, stdout); err != nil {
		log.Fatal(err)
	}
}
