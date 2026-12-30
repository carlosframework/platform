package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"sort"
	"strings"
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
	printManagedPlaces(w, out.Places)
	if op := out.Operation; op != nil {
		detail := op.Error
		if op.Summary != "" {
			detail = op.Summary
		}
		fmt.Fprintf(w, "Operation %s: %s %s %s\n", op.ID, op.State, op.Outcome, detail) // COPY
		printManagedPlan(w, op.Plan)
	}
	if len(out.Boxes) == 0 {
		if out.Note != "" {
			fmt.Fprintln(w, out.Note)
			return
		}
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
		state := b.State
		if b.Maintenance != nil {
			state = maintenanceState(*b.Maintenance)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", b.Label, state, version, b.LastError)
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
		if b.Note != "" {
			fmt.Fprintf(w, "  %s: %s\n", b.Label, b.Note)
		}
	}
	if out.Note != "" {
		fmt.Fprintln(w, out.Note)
	}
}

// COPY: flags, usage and errors await controller review.
func runFleetsManagedAdd(args []string) {
	fs := flag.NewFlagSet("fleets boxes add", flag.ExitOnError)
	boxes := fs.Int("boxes", 0, "number of boxes to add")
	acctRaw := fs.String("account", "", "account name or ID")
	acctIDRaw := fs.String("account-id", "", "exact account ID; overrides --account")
	consoleFlag := consoleOption(fs, "console to add boxes through")
	accept := acceptUnsavedFlag(fs)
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
	sess.acceptUnsaved = *accept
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

// Approved copy (2c-lite C04, C07, C08, C17, C56, C58, C59, C61).
const (
	fleetsBoxesUsage             = "usage: carlos fleets boxes add --boxes <count> <fleet>\n       carlos fleets boxes remove <fleet> <label>"
	fleetsBoxesRemoveUsage       = "usage: carlos fleets boxes remove [--account <sqid|name>] [--account-id <sqid>] [--console <origin>] <fleet> <label>"
	fleetsBoxesRemoveConsoleFlag = "console to remove the box through (default: the only logged-in one)"
	fleetsBoxesRemoveAccountFlag = "account (sqid or name) the fleet belongs to (default: your only account, or the configured/chosen one)"
	fleetsBoxesRemoveIDFlag      = "account sqid, matched as a sqid only. supersedes --account"
	msgBoxRemoveStarted          = "removing %s/%s. its instances move to the fleet's other boxes first. follow it with carlos fleets show %s"
	msgBoxRemoveAlreadyRemoving  = "%s/%s is already being removed. follow it with carlos fleets show %s"
	msgBoxRemoveAlreadyRemoved   = "%s/%s is already removed"
)

// runFleetsManagedRemove is `carlos fleets boxes remove <fleet> <label>`:
// one POST to the console's remove door, then one sentence for its
// outcome. It does not follow; the sentence names carlos fleets show.
func runFleetsManagedRemove(args []string) error {
	fs := flag.NewFlagSet("fleets boxes remove", flag.ContinueOnError)
	acctRaw := fs.String("account", "", fleetsBoxesRemoveAccountFlag)
	acctIDRaw := fs.String("account-id", "", fleetsBoxesRemoveIDFlag)
	consoleFlag := consoleOption(fs, fleetsBoxesRemoveConsoleFlag)
	accept := acceptUnsavedFlag(fs)
	lost := fs.String("accept-lost-changes", "", acceptLostFlagUsage)
	fs.Usage = flagUsage(fs, fleetsBoxesRemoveUsage)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return exitCode(2)
	}
	if fs.NArg() != 2 {
		return &exitError{code: 1, err: errors.New(fleetsBoxesRemoveUsage)}
	}
	fleet, label := strings.TrimSpace(fs.Arg(0)), strings.TrimSpace(fs.Arg(1))
	if err := validFleetName(fleet); err != nil {
		return &exitError{code: 1, err: fmt.Errorf("fleets boxes remove: %v", err)}
	}
	if err := validBoxLabel(label); err != nil {
		return &exitError{code: 1, err: fmt.Errorf("fleets boxes remove: %v", err)}
	}
	acct, err := apiAccountErr(acctRaw, acctIDRaw)
	if err != nil {
		return &exitError{code: 1, err: err}
	}
	sess, err := fleetsSession(*consoleFlag)
	if err != nil {
		return &exitError{code: 1, err: err}
	}
	sess.acceptUnsaved, sess.acceptLost = *accept, *lost
	printUsing(stdout, sess)
	ctx := context.Background()
	if acct.Seg == "" {
		if acct, err = sess.defaultAccount(ctx); err != nil {
			return &exitError{code: 1, err: err}
		}
	}
	outcome, err := sess.removeManagedBox(ctx, acct, fleet, label)
	if err != nil {
		return &exitError{code: 1, err: fmt.Errorf("fleets boxes remove: %v", err)}
	}
	return printBoxRemoveOutcome(stdout, fleet, label, outcome)
}

// printBoxRemoveOutcome prints the remove door's outcome as its sentence.
func printBoxRemoveOutcome(w io.Writer, fleet, label, outcome string) error {
	switch outcome {
	case "started":
		fmt.Fprintf(w, msgBoxRemoveStarted+"\n", fleet, label, fleet)
	case "already_removing":
		fmt.Fprintf(w, msgBoxRemoveAlreadyRemoving+"\n", fleet, label, fleet)
	case "already_removed":
		fmt.Fprintf(w, msgBoxRemoveAlreadyRemoved+"\n", fleet, label)
	default:
		return &exitError{code: 1, err: fmt.Errorf("fleets boxes remove: %v", errBoxRemoveUnreadable)}
	}
	return nil
}

// Approved copy (2c-lite C31, C32, C57, C60, C61).
const (
	fleetsRemoveUsage       = "usage: carlos fleets remove [--account <sqid|name>] [--account-id <sqid>] [--console <origin>] <fleet>"
	fleetsRemoveConsoleFlag = "console to remove the fleet through (default: the only logged-in one)"
	msgFleetRemoveStarted   = "removing every box of %s. the fleet and its bucket are kept. add a box later with carlos fleets boxes add --boxes 1 %s"
	msgFleetRemoveNoBoxes   = "fleet %s has no boxes to remove"
)

// runFleetsRemove is `carlos fleets remove <fleet>`: one POST to the
// console's fleet remove door, then one sentence. It does not follow; the
// sentence names carlos fleets boxes add, and carlos fleets show follows.
func runFleetsRemove(args []string) error {
	fs := flag.NewFlagSet("fleets remove", flag.ContinueOnError)
	acctRaw := fs.String("account", "", fleetsBoxesRemoveAccountFlag)
	acctIDRaw := fs.String("account-id", "", fleetsBoxesRemoveIDFlag)
	consoleFlag := consoleOption(fs, fleetsRemoveConsoleFlag)
	fs.Usage = flagUsage(fs, fleetsRemoveUsage)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return exitCode(2)
	}
	if fs.NArg() != 1 {
		return &exitError{code: 1, err: errors.New(fleetsRemoveUsage)}
	}
	fleet := strings.TrimSpace(fs.Arg(0))
	if err := validFleetName(fleet); err != nil {
		return &exitError{code: 1, err: fmt.Errorf("fleets remove: %v", err)}
	}
	acct, err := apiAccountErr(acctRaw, acctIDRaw)
	if err != nil {
		return &exitError{code: 1, err: err}
	}
	sess, err := fleetsSession(*consoleFlag)
	if err != nil {
		return &exitError{code: 1, err: err}
	}
	printUsing(stdout, sess)
	ctx := context.Background()
	if acct.Seg == "" {
		if acct, err = sess.defaultAccount(ctx); err != nil {
			return &exitError{code: 1, err: err}
		}
	}
	n, err := sess.removeManagedFleet(ctx, acct, fleet)
	if err != nil {
		return &exitError{code: 1, err: fmt.Errorf("fleets remove: %v", err)}
	}
	if n == 0 {
		fmt.Fprintf(stdout, msgFleetRemoveNoBoxes+"\n", fleet)
		return nil
	}
	fmt.Fprintf(stdout, msgFleetRemoveStarted+"\n", fleet, fleet)
	return nil
}
