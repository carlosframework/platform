package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Per-box platform update holds (#1442, B1): `carlos system update --hold`,
// `carlos system hold` and `carlos system release`. A held box does not
// start a platform update until its hold is released or expires, so the
// boxes holding copies of a multi-copy app can be rolled one at a time.

// systemHoldRow is one hold as the console reports it: the hold door's
// answer and each row of a status pointer's holds. It is the console's own
// type, so the two cannot drift.
type systemHoldRow = release.SystemHoldReport

const systemHoldUsage = `usage: carlos system hold --channel <canary|stable> --box <fleet>/<label> [--box ...] [--for 2h] [--reason "..."] [--allow-below-hold-edit-floor]

Holds boxes on the release they run now. A held box does not start a
platform update until the hold is released (carlos system release) or
ends. --for defaults to 2h and is at most 24h. Run it again to refresh a
hold. A platform box is named by its label alone. The console refuses
while a box on the channel runs a release before v0.44.0.`

const systemReleaseUsage = `usage: carlos system release --channel <canary|stable> --box <fleet>/<label> [--allow-below-hold-edit-floor]

Removes a box's hold, so the box can take the channel's release. The
console refuses while a box on the channel runs a release before v0.44.0.`

// holdBoxes is a repeatable flag that also splits on commas.
type holdBoxes []string

func (h *holdBoxes) String() string { return strings.Join(*h, ",") }
func (h *holdBoxes) Set(v string) error {
	for _, b := range strings.Split(v, ",") {
		if b = strings.TrimSpace(b); b != "" {
			if _, _, err := release.ParseSystemHoldBox(b); err != nil {
				return err
			}
			*h = append(*h, b)
		}
	}
	return nil
}

// systemHoldDoorError is apiErrorFromBody with the answer a console from
// before holds gives: a bare 404 for the door, or its strict decoder's
// refusal of the holds fields on the update door.
func systemHoldDoorError(st int, body []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	decoded := json.Unmarshal(body, &e) == nil
	if st == http.StatusNotFound && (!decoded || e.Error == "") {
		return errors.New("not found. this needs an owner of the ops account or an address on CARLOS_SYSTEM_OPERATORS, " +
			"or this console is older than update holds (deploy a console built from current main)")
	}
	if st == http.StatusBadRequest && decoded && strings.HasPrefix(e.Error, `json: unknown field "hold`) {
		return errors.New("this console is older than update holds, so nothing was promoted. deploy a console built from current main, or update without --hold")
	}
	return apiErrorFromBody(st, body)
}

func runSystemHold(args []string) error {
	fs := flag.NewFlagSet("system hold", flag.ContinueOnError)
	consoleFlag := consoleOption(fs, "console origin (default: the only logged-in one)")
	channel := fs.String("channel", "stable", "canary or stable")
	var boxes holdBoxes
	fs.Var(&boxes, "box", "a box to hold: <fleet>/<label>, or a platform box's label; repeat it, or separate boxes with commas")
	length := fs.String("for", "2h", "how long the hold lasts, at most 24h")
	reason := fs.String("reason", "", "why, shown in carlos system status")
	allowOld := fs.Bool(release.SystemHoldEditFloorOverrideFlag, false, release.SystemHoldEditFloorOverrideUsage)
	fs.Usage = flagUsage(fs, systemHoldUsage)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil // the usage is printed; asking for it is not a failure
		}
		return err
	}
	if fs.NArg() != 0 || len(boxes) == 0 {
		return errors.New(systemHoldUsage)
	}
	in := map[string]any{"channel": *channel, "boxes": []string(boxes), "for": *length, "reason": *reason}
	if *allowOld {
		in["allow_below_hold_edit_floor"] = true
	}
	sess := requireDeployAPISession(*consoleFlag)
	st, body, err := sess.postJSON(context.Background(), "/api/cli/system/hold", in)
	if err != nil {
		return err
	}
	if st != http.StatusOK {
		return systemHoldDoorError(st, body)
	}
	var out struct {
		Holds []systemHoldRow `json:"holds"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return fmt.Errorf("the console set the hold but its answer could not be read (%v). check with: carlos system status --channel %s", err, *channel)
	}
	printSystemHoldsSet(stdout, *channel, out.Holds)
	return nil
}

// printSystemHoldsSet is the hold door's answer: each hold with its end,
// and a warning on a hold the box's version cannot honour, which is never
// reported as plainly held.
func printSystemHoldsSet(w io.Writer, channel string, holds []systemHoldRow) {
	c := colorFor(w)
	for _, h := range holds {
		box := h.Box
		if box == "" {
			box = release.SystemHoldBox(h.Fleet, h.Label)
		}
		if h.Honoured {
			fmt.Fprintf(w, "%s %s on %s until %s\n", c.ok("held"), box, channel, h.Until.Local().Format(time.RFC3339))
		} else {
			fmt.Fprintf(w, "%s %s on %s until %s, but this box's version does not honour holds: it will take the next update anyway\n", c.bad("not honoured"), box, channel, h.Until.Local().Format(time.RFC3339))
		}
	}
	fmt.Fprintf(w, "see every hold with: carlos system status --channel %s\n", channel)
}

func runSystemRelease(args []string) error {
	fs := flag.NewFlagSet("system release", flag.ContinueOnError)
	consoleFlag := consoleOption(fs, "console origin (default: the only logged-in one)")
	channel := fs.String("channel", "stable", "canary or stable")
	box := fs.String("box", "", "the held box: <fleet>/<label>, or a platform box's label")
	allowOld := fs.Bool(release.SystemHoldEditFloorOverrideFlag, false, release.SystemHoldEditFloorOverrideUsage)
	fs.Usage = flagUsage(fs, systemReleaseUsage)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil // the usage is printed; asking for it is not a failure
		}
		return err
	}
	if fs.NArg() != 0 || *box == "" {
		return errors.New(systemReleaseUsage)
	}
	if _, _, err := release.ParseSystemHoldBox(*box); err != nil {
		return err
	}
	in := map[string]any{"channel": *channel, "box": *box}
	if *allowOld {
		in["allow_below_hold_edit_floor"] = true
	}
	sess := requireDeployAPISession(*consoleFlag)
	st, body, err := sess.postJSON(context.Background(), "/api/cli/system/hold/release", in)
	if err != nil {
		return err
	}
	if st != http.StatusOK {
		return systemHoldDoorError(st, body)
	}
	fmt.Fprintf(stdout, "%s %s: it can now take the %s release. watch with: carlos system status --channel %s\n",
		colorFor(stdout).ok("released"), *box, *channel, *channel)
	return nil
}

// printSystemHolds is a channel's holds under its pointer line in
// `carlos system status`: in force first with their end, then expired, and
// a warning on each hold the box's release cannot honour.
func printSystemHolds(w io.Writer, holds []systemHoldRow) {
	c := colorFor(w)
	for _, h := range holds {
		line := ""
		if h.Expired {
			line = fmt.Sprintf("  %-24s %s", h.Box, c.muted("hold expired at "+h.Until.Local().Format(time.RFC3339)))
		} else {
			line = fmt.Sprintf("  %-24s held until %s", h.Box, h.Until.Local().Format(time.RFC3339))
		}
		line += fmt.Sprintf("  set by %s at %s", h.SetBy, h.SetAt.Local().Format(time.RFC3339))
		if h.Reason != "" {
			line += "  (" + h.Reason + ")"
		}
		if !h.Expired && !h.Honoured {
			line += "  " + c.bad("hold not honoured by this box's version")
		}
		fmt.Fprintln(w, line)
	}
}

// systemBoxHold is the hold on a status box row, if any: matched by fleet
// and label, as the console names it.
func systemBoxHold(pointers map[string]*systemPointerRow, b systemBoxRow) *systemHoldRow {
	p := pointers[b.Channel]
	if p == nil {
		return nil
	}
	for i, h := range p.Holds {
		if h.Fleet == b.Fleet && h.Label == b.Label {
			return &p.Holds[i]
		}
	}
	return nil
}
