package main

// deploy_announce.go is what `carlos deploy` says once the console has
// answered its promote: the lines a person reads, and with --json the one
// line a tool reads. That line names the build and where it went, and not a
// command to follow it with: only whoever runs that command knows which
// account and console their own login makes of it (Paul, 2026-12-14, #1974).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	deployJSONFlagHelp   = "print one JSON line on stdout once the promote is answered, and every other line on stderr"
	deployNoWaitFlagHelp = "return once the build is promoted, without watching it roll out"
	deployProposedLine   = "the ship succeeded; promoting %s to %s is proposed and needs %d confirmation(s) at %s\n"
	deployNoWaitLine     = "not watching the rollout. Check on it with carlos rollout status\n"
	deployNoWaitStatic   = "not watching the rollout. Open the site to check it\n"
	deployNoInstanceLine = "no instance follows %s — promoted, nothing to watch (carlos instances create to add one)\n"
	deployJSONUnwritten  = "%s is %s on %s, but the --json line could not be written: %w"
)

// The --json line's result.
const (
	deployPromoted = "promoted"
	deployHeld     = "held"     // promoted, and the channel's bake window applies
	deployProposed = "proposed" // shipped; the promote waits for a confirmation
)

// deployAnswer is the --json line.
type deployAnswer struct {
	App        string `json:"app"`
	Build      string `json:"build"`
	Channel    string `json:"channel"`
	Result     string `json:"result"`
	HeldUntil  string `json:"held_until,omitempty"`
	PendingID  string `json:"pending_id,omitempty"`
	ConsoleURL string `json:"console_url,omitempty"`
}

// deployedBuild is what one deploy promotes, and where. build and channel are
// as the operator gave them; stored is the build's name as the ship answered
// it, which is what the channel will say it serves.
type deployedBuild struct {
	sess                        *apiSession
	acct                        apiAcct
	app, build, stored, channel string
	instances                   int
	static                      bool
}

type deployAnnounce struct {
	asJSON, noWait *bool
	out            io.Writer
}

func addDeployAnnounceFlags(fs *flag.FlagSet) *deployAnnounce {
	return &deployAnnounce{
		asJSON: fs.Bool("json", false, deployJSONFlagHelp),
		noWait: fs.Bool("no-wait", false, deployNoWaitFlagHelp),
	}
}

// begin takes stdout for the JSON line, under --json. It is never given
// back: what prints after the deploy (the update hint) belongs on stderr too.
func (d *deployAnnounce) begin() {
	d.out = stdout
	if *d.asJSON {
		d.out, _ = servicesJSONStdout()
	}
}

// promote promotes b and reports the answer, and whether the deploy ends
// there. `carlos deploy` carries no --hotfix flag of its own: it always ships
// in order, so that is a plain false, never a refusal.
func (d *deployAnnounce) promote(ctx context.Context, b deployedBuild, message string) (stop bool, _ error) {
	res, err := b.sess.promote(ctx, b.acct, b.app, b.build, b.channel, false, false, message)
	return d.answered(b, res, err, time.Now())
}

// answered is promote's report. A guarded channel answers with a proposal
// (release pipelines v2 §4): the ship landed and only the promote waits, so
// that is not a failure, and nothing converges until it is confirmed, so
// there is nothing to watch either.
func (d *deployAnnounce) answered(b deployedBuild, res apiPromoteResult, err error, now time.Time) (stop bool, _ error) {
	ans := deployAnswer{App: b.app, Build: cmp.Or(b.stored, b.build), Channel: strings.TrimSpace(b.channel), Result: deployPromoted}
	var prop *apiProposedError
	if errors.As(err, &prop) {
		fmt.Fprintf(stdout, deployProposedLine, b.build, b.channel, prop.Needed, prop.ConsoleURL)
		ans.Result, ans.PendingID, ans.ConsoleURL = deployProposed, prop.PendingID, prop.ConsoleURL
		return true, d.writeJSON(ans)
	}
	if err != nil {
		return true, fmt.Errorf("promote: %w", err) // a stable 403's console_url surfaces in err
	}
	fmt.Fprintf(stdout, "%s %s %s -> %s\n", colorFor(stdout).ok("promoted"), b.app, b.build, b.channel)
	if res.Held {
		ans.Result, ans.HeldUntil = deployHeld, res.HeldUntil
	}
	if err := d.writeJSON(ans); err != nil {
		return true, err
	}
	switch {
	case res.Held:
		mutedf(stdout, "%s\n", deployHeldLine(b.app, b.channel, res.HeldUntil, now))
	case b.instances == 0:
		mutedf(stdout, deployNoInstanceLine, b.channel)
	case *d.noWait && b.static:
		mutedf(stdout, deployNoWaitStatic)
	case *d.noWait:
		mutedf(stdout, deployNoWaitLine)
	default:
		return false, nil
	}
	return true, nil
}

// writeJSON writes the --json line. Its failure is the deploy's: a tool that
// never got the line must not read exit 0 as having it, so the error says
// what had already happened.
func (d *deployAnnounce) writeJSON(ans deployAnswer) error {
	if !*d.asJSON {
		return nil
	}
	if err := json.NewEncoder(d.out).Encode(ans); err != nil {
		return fmt.Errorf(deployJSONUnwritten, ans.Build, ans.Result, ans.Channel, err)
	}
	return nil
}
