package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"
)

// The operator commands that act: suspend an account or a person, take an
// app offline, restore any of them, and list what was done
// (internal/console/apioperatoract.go). The console answers as soon as it
// has recorded an action, so a command prints the action's number and the
// command that undoes it before it waits for anything.

// How long a command waits for an action to take effect, and how often it
// looks.
var (
	operatorWait = 90 * time.Second
	operatorPoll = 2 * time.Second
)

// operatorAction is one action, and what a look at it alone adds.
type operatorAction struct {
	ID        int64             `json:"id"`
	Kind      string            `json:"kind"` // account, person or app
	Account   string            `json:"account"`
	At        time.Time         `json:"at"`
	ByAgent   bool              `json:"by_agent"`
	Undone    time.Time         `json:"undone"`
	Notice    string            `json:"notice"`
	OpsEmail  string            `json:"ops_email"` // empty unless an agent acted
	Parts     map[string]string `json:"parts"`
	Untrusted struct {
		Address      string `json:"address"`
		App          string `json:"app"`
		Reason       string `json:"reason"`
		Evidence     string `json:"evidence"`
		By           string `json:"by"`
		UndoneBy     string `json:"undone_by"`
		UndoneReason string `json:"undone_reason"`
	} `json:"untrusted"`

	Hosts []struct {
		State string `json:"state"` // off, answering, on or unknown
		// Want is off or on. After a restore it is off for an address
		// something else keeps off.
		Want      string `json:"want"`
		Box       string `json:"box"`
		Untrusted struct {
			Host string `json:"host"`
		} `json:"untrusted"`
	} `json:"hosts"`
	HostsMore int `json:"hosts_more"`
	Elsewhere []struct {
		Kind      string       `json:"kind"`
		Untrusted operatorName `json:"untrusted"`
	} `json:"elsewhere"`
	Subscription bool     `json:"subscription"`
	Only         []string `json:"only"`
	Credentials  []struct {
		Account   string       `json:"account"`
		Untrusted operatorName `json:"untrusted"`
	} `json:"credentials"`
}

type operatorActions struct {
	Next    string           `json:"next"`
	Actions []operatorAction `json:"actions"`
}

func operatorFill(key string, kv ...string) string { return fillLinkCopy(operatorCopy[key], kv...) }

func (a operatorAction) number() string { return strconv.FormatInt(a.ID, 10) }

// target is a's target as the list names it.
func (a operatorAction) target() string {
	return operatorFill("target."+a.Kind, "account", customerText(a.Account), "app", customerText(a.Untrusted.App), "address", customerText(a.Untrusted.Address))
}

func (a operatorAction) by() string {
	by := customerText(a.Untrusted.By)
	if a.ByAgent {
		return operatorFill("by.agent", "address", by)
	}
	return by
}

func (a operatorAction) state() string {
	if a.Undone.IsZero() {
		return operatorCopy["state.stopped"]
	}
	return operatorFill("state.restored", "ago", operatorAgo(a.Undone, ""))
}

func (a operatorAction) notice() string {
	if a.Notice == "" {
		return operatorCopy["mail.none"]
	}
	return operatorCopy["mail."+a.Notice]
}

// pending is a row for each part and address that is not yet as the action,
// or its restore, wants it: none once it has taken effect.
func (a operatorAction) pending() (rows [][]string) {
	if a.Kind == "person" {
		return nil // refused from the moment it was recorded
	}
	for _, part := range []string{"apps", "email", "push", "storage"} {
		switch a.Parts[part] {
		case "done":
		case "failed":
			rows = append(rows, []string{operatorCopy["part."+part], operatorCopy["part.failed"], ""})
		default:
			rows = append(rows, []string{operatorCopy["part."+part], operatorCopy["part.waiting"], ""})
		}
	}
	for _, h := range a.Hosts {
		if !a.leaves(h.Want) && h.State != h.Want {
			rows = append(rows, []string{customerText(h.Untrusted.Host), operatorCopy["host."+h.State], customerText(h.Box)})
		}
	}
	return rows
}

// operatorStopFlags are the flags of the commands that stop something.
type operatorStopFlags struct {
	reason, evidence *string
	hold             *bool
}

func (c operatorCall) stopFlags() operatorStopFlags {
	return operatorStopFlags{
		reason:   c.fs.String("reason", "", operatorCopy["flag.reason"]),
		evidence: c.fs.String("evidence", "", operatorCopy["flag.evidence"]),
		hold:     c.fs.Bool("hold-notice", false, operatorCopy["flag.hold"]),
	}
}

// operatorStopBody is what a door that acts is sent.
type operatorStopBody struct {
	Reason     string `json:"reason"`
	Evidence   string `json:"evidence,omitempty"`
	HoldNotice bool   `json:"hold_notice,omitempty"`
}

// runOperatorSuspendAccount is `carlos operator suspend account`.
func runOperatorSuspendAccount(args []string) error {
	return operatorStop("suspend account", "<id>", "stop.account", args, func(id string) (string, error) {
		return "accounts/" + url.PathEscape(id) + "/suspend", nil
	})
}

// runOperatorSuspendPerson is `carlos operator suspend person`.
func runOperatorSuspendPerson(args []string) error {
	return operatorStop("suspend person", "<address>", "stop.person", args, func(address string) (string, error) {
		return "people/" + url.PathEscape(address) + "/suspend", nil
	})
}

// runOperatorTakedown is `carlos operator takedown`.
func runOperatorTakedown(args []string) error {
	return operatorStop("takedown", "<id>/<app>", "stop.app", args, func(target string) (string, error) {
		account, app, _ := strings.Cut(target, "/")
		if account == "" || app == "" {
			return "", errors.New(operatorCopy["err.target"])
		}
		return "accounts/" + url.PathEscape(account) + "/apps/" + url.PathEscape(app) + "/takedown", nil
	})
}

func operatorStop(name, takes, start string, args []string, door func(target string) (string, error)) error {
	c := newOperatorCall(name, name+" "+takes+" --reason <text> [--evidence <text>] [--hold-notice] [--json]")
	f := c.stopFlags()
	pos, help, err := c.parse(args, 1)
	if help || err != nil {
		return err
	}
	path, err := door(pos[0])
	if err != nil {
		return err
	}
	if strings.TrimSpace(*f.reason) == "" {
		return errors.New(operatorCopy["err.reason"])
	}
	return c.act(path, operatorStopBody{Reason: *f.reason, Evidence: *f.evidence, HoldNotice: *f.hold}, false, func(w io.Writer, a operatorAction) {
		fmt.Fprintln(w, operatorFill(start, "target", customerText(pos[0]), "id", a.number()))
		fmt.Fprintln(w, operatorFill("stop.undo", "command", "carlos operator restore "+a.number()+` --reason "..."`))
	})
}

// runOperatorRestore is `carlos operator restore`.
func runOperatorRestore(args []string) error {
	c := newOperatorCall("restore", "restore <action> --reason <text> [--json]")
	reason := c.fs.String("reason", "", operatorCopy["flag.reason"])
	pos, help, err := c.parse(args, 1)
	if help || err != nil {
		return err
	}
	if strings.TrimSpace(*reason) == "" {
		return errors.New(operatorCopy["err.reason"])
	}
	return c.act("actions/"+url.PathEscape(pos[0])+"/restore", operatorStopBody{Reason: *reason}, true, func(w io.Writer, a operatorAction) {
		fmt.Fprintln(w, operatorFill("restore.start", "target", a.target(), "id", a.number()))
	})
}

// post sends body to a door that acts and reads the action it answers.
func (c operatorCall) post(ctx context.Context, sess *apiSession, path string, body any) (raw []byte, a operatorAction, err error) {
	status, raw, err := sess.postJSONLimit(ctx, operatorDoor+path, body, operatorAnswerLimit)
	if err != nil {
		if status == http.StatusMovedPermanently || status == http.StatusPermanentRedirect {
			return nil, a, err // the console has moved, and did nothing
		}
		return nil, a, errors.New(operatorCopy["err.lost"])
	}
	if err := operatorRefusal(status, raw, http.StatusAccepted); err != nil {
		return nil, a, err
	}
	if err := json.Unmarshal(raw, &a); err != nil || a.ID == 0 {
		return nil, a, errors.New(operatorCopy["err.lost"])
	}
	return raw, a, nil
}

// act takes or undoes an action and waits for it to take effect. started
// prints what is known at once: before the wait, and to stderr with --json,
// whose stdout is one object.
func (c operatorCall) act(path string, body any, restore bool, started func(io.Writer, operatorAction)) error {
	sess, err := c.session()
	if err != nil {
		return err
	}
	raw, a, err := c.post(context.Background(), sess, path, body)
	if err != nil {
		return err
	}
	var say io.Writer = stdout
	if *c.json {
		say = os.Stderr
	} else {
		printUsing(stdout, sess)
	}
	started(say, a)
	if a.Kind != "person" {
		fmt.Fprintln(say, operatorCopy["wait"])
	}
	look, seen, err := c.await(sess, a, restore)
	if look != nil {
		raw = look
	}
	if *c.json {
		stdout.Write(incidentsJSON(raw))
		fmt.Fprintln(stdout)
		return err
	}
	fmt.Fprintln(stdout)
	if err != nil {
		if rows := seen.pending(); len(rows) > 0 {
			operatorTable(stdout, "pending", rows)
			fmt.Fprintln(stdout)
		}
		printOperatorNotes(stdout, seen)
		return err
	}
	printOperatorDone(stdout, seen)
	printOperatorNotes(stdout, seen)
	return nil
}

// await looks at the action until it has taken effect, and returns the last
// look. It fails when time runs out, when the person stops it, and when a
// stop is undone by somebody else while it waits.
func (c operatorCall) await(sess *apiSession, a operatorAction, restore bool) (raw []byte, seen operatorAction, err error) {
	seen = a
	stopped, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(stopped, operatorWait)
	defer cancel()
	for {
		status, body, err := sess.getJSONLimit(ctx, operatorDoor+"actions/"+a.number(), operatorAnswerLimit)
		var look operatorAction
		if err == nil && status == http.StatusOK && json.Unmarshal(body, &look) == nil && look.ID == a.ID {
			raw, seen = body, look
			if !restore && !look.Undone.IsZero() {
				return raw, seen, errors.New(operatorCopy["err.undone"])
			}
			if len(look.pending()) == 0 {
				return raw, seen, nil
			}
		}
		select {
		case <-ctx.Done():
			key := "late"
			if stopped.Err() != nil {
				key = "interrupted"
			}
			return raw, seen, errors.New(operatorFill(key, "id", a.number()))
		case <-time.After(operatorPoll):
		}
	}
}

// leaves is whether a is restored and an address wanted so is not its own to
// bring back: something else keeps it off.
func (a operatorAction) leaves(want string) bool { return !a.Undone.IsZero() && want == "off" }

// kept is the addresses a restore leaves off, because something else turns
// them off too.
func (a operatorAction) kept() (hosts []string) {
	for _, h := range a.Hosts {
		if a.leaves(h.Want) {
			hosts = append(hosts, h.Untrusted.Host)
		}
	}
	return hosts
}

// printOperatorDone prints the sentence for an action that has taken effect,
// and after a restore the addresses that are off all the same.
func printOperatorDone(w io.Writer, a operatorAction) {
	kept := a.kept()
	if len(kept) == 0 || len(kept) < len(a.Hosts) {
		fmt.Fprintln(w, operatorDone(a, len(a.Hosts)-len(kept)))
	}
	if len(kept) > 0 {
		fmt.Fprintln(w, operatorCopy["kept"])
		for _, h := range kept {
			fmt.Fprintf(w, "  %s\n", customerText(h))
		}
	}
}

func operatorDone(a operatorAction, n int) string {
	key := "done.stop"
	if !a.Undone.IsZero() {
		key = "done.restore"
	}
	switch {
	case a.Kind == "person":
		return operatorCopy[key+".person"]
	case n == 0:
		return operatorCopy[key+".none"]
	case n == 1:
		return operatorCopy[key+".host"]
	default:
		return operatorFill(key+".hosts", "hosts", strconv.Itoa(n)+" "+operatorCopy["part.apps"])
	}
}

// printOperatorNotes prints what an open action leaves for the operator to
// know or decide.
func printOperatorNotes(w io.Writer, a operatorAction) {
	if a.HostsMore > 0 {
		fmt.Fprintln(w, operatorFill("more.hosts", "checked", strconv.Itoa(len(a.Hosts)), "more", strconv.Itoa(a.HostsMore)))
	}
	if !a.Undone.IsZero() {
		return
	}
	if a.Subscription {
		fmt.Fprintln(w, operatorCopy["subscription"])
	}
	for _, e := range a.Elsewhere {
		fmt.Fprintln(w, operatorFill("elsewhere."+e.Kind, "name", customerText(e.Untrusted.Name)))
	}
	if len(a.Only) > 0 {
		fmt.Fprintf(w, "\n%s\n", operatorCopy["only"])
		for _, account := range a.Only {
			fmt.Fprintf(w, "  %s\n", customerText(account))
		}
		fmt.Fprintln(w, operatorCopy["only.next"])
	}
	if len(a.Credentials) > 0 {
		var rows [][]string
		for _, x := range a.Credentials {
			rows = append(rows, []string{customerText(x.Account), customerText(x.Untrusted.Name)})
		}
		fmt.Fprintf(w, "\n%s\n", operatorCopy["creds"])
		operatorTable(w, "creds", rows)
	}
	switch a.Notice {
	case "held":
		fmt.Fprintln(w, operatorFill("notice.held", "command", "carlos operator notice "+a.number()+" send"))
	case "":
		fmt.Fprintln(w, operatorCopy["notice.none"])
	}
}

// runOperatorActions is `carlos operator actions`: the list, or one action.
func runOperatorActions(args []string) error {
	c := newOperatorCall("actions", "actions [<action>] [--open] [--after <page>] [--json]")
	open := c.fs.Bool("open", false, operatorCopy["flag.open"])
	after := c.fs.String("after", "", operatorCopy["flag.after"])
	pos, help, err := c.parseUpTo(args, 0, 1)
	if help || err != nil {
		return err
	}
	if len(pos) == 1 {
		return c.showAction(pos[0])
	}
	q := url.Values{}
	if *open {
		q.Set("open", "1")
	}
	if *after != "" {
		q.Set("after", *after)
	}
	var v operatorActions
	if done, err := c.ask("actions", q, &v); done || err != nil {
		return err
	}
	if len(v.Actions) == 0 {
		none := "none.actions"
		if *open {
			none = "none.open"
		}
		fmt.Fprintln(stdout, operatorCopy[none])
		return nil
	}
	var rows [][]string
	for _, a := range v.Actions {
		rows = append(rows, []string{a.number(), operatorAgo(a.At, ""), a.target(), a.by(), a.state(), a.notice(), customerText(a.Untrusted.Reason)})
	}
	operatorTable(stdout, "actions", rows)
	c.next(v.Next)
	return nil
}

func (c operatorCall) showAction(id string) error {
	var a operatorAction
	if done, err := c.ask("actions/"+url.PathEscape(id), nil, &a); done || err != nil {
		return err
	}
	w, cp := stdout, operatorCopy
	fmt.Fprintln(w, colorFor(w).head(a.number()+" "+a.target()))
	t := newTable(w)
	t.pal.on = false
	line := func(label, text string) {
		// Somebody's own line breaks, and nothing else of theirs, are kept.
		for i, l := range strings.Split(text, "\n") {
			if i > 0 {
				label = ""
			}
			fmt.Fprintf(t, "%s\t%s\n", label, customerText(l))
		}
	}
	line(cp["label.when"], operatorTime(a.At))
	line(cp["label.by"], a.by())
	line(cp["label.state"], a.state())
	line(cp["label.reason"], a.Untrusted.Reason)
	if a.Untrusted.Evidence != "" {
		line(cp["label.evidence"], a.Untrusted.Evidence)
	}
	line(cp["label.notice"], a.notice())
	if a.OpsEmail != "" {
		line(cp["label.ops_email"], cp["mail."+a.OpsEmail])
	}
	if !a.Undone.IsZero() {
		line(cp["label.undone_by"], a.Untrusted.UndoneBy)
		line(cp["label.undone_reason"], a.Untrusted.UndoneReason)
	}
	t.Flush()
	fmt.Fprintln(w)
	if rows := a.pending(); len(rows) > 0 {
		operatorTable(w, "pending", rows)
	} else {
		printOperatorDone(w, a)
	}
	printOperatorNotes(w, a)
	return nil
}

// runOperatorNotice is `carlos operator notice`.
func runOperatorNotice(args []string) error {
	c := newOperatorCall("notice", "notice <action> send|drop [--json]")
	pos, help, err := c.parse(args, 2)
	if help || err != nil {
		return err
	}
	said := map[string]string{"send": "notice.sent", "drop": "notice.dropped"}[pos[1]]
	if said == "" {
		return errors.New(operatorCopy["err.notice_do"])
	}
	sess, err := c.session()
	if err != nil {
		return err
	}
	raw, _, err := c.post(context.Background(), sess, "actions/"+url.PathEscape(pos[0])+"/notice", map[string]string{"do": pos[1]})
	if err != nil {
		return err
	}
	if *c.json {
		stdout.Write(incidentsJSON(raw))
		fmt.Fprintln(stdout)
		return nil
	}
	fmt.Fprintln(stdout, operatorCopy[said])
	return nil
}
