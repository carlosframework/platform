package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
)

// Commands that tie, move or uncover instances (#1969). The console names
// the instances it knows no saved copy for and changes nothing until the
// request carries that list back. postAsking shows the list, asks, and
// sends it back. It asks the person, never itself: without a terminal they
// must have named every one of them with --accept-no-saved-copy.

// unsavedInstance mirrors the door's. CreatedAt goes back as it came, so it
// stays the console's own text.
type unsavedInstance struct {
	Host      string          `json:"host"`
	App       string          `json:"app"`
	CreatedAt json.RawMessage `json:"created_at"`
}

func (u unsavedInstance) same(o unsavedInstance) bool {
	return u.Host == o.Host && string(u.CreatedAt) == string(o.CreatedAt)
}

// What an accepted change may cost, by what the command does.
const (
	askMove    = "each moves to another box and needs a saved copy to start there."
	askTie     = "once tied, it needs a saved copy to start again."
	askGrowth  = "once the fleet has two or more boxes, an instance must be tied to one box before its app can change there. once tied, it needs a saved copy to start again."
	askDestroy = askMove + " the box's machine is destroyed afterwards, with every file still on it."
)

const (
	msgUnsavedHeading  = "the platform knows of no saved copy of the database for:"
	msgUnsavedNever    = "without one, it may not start again. the platform never starts it with an empty database instead."
	msgUnsavedWait     = "a copy made in the last hour may not be known yet. you can stop here and try again later."
	msgUnsavedSilent   = "some may have one. these boxes don't report saved copies: %s. check that they are running and up to date."
	msgUnsavedAsk      = "go ahead anyway? [y/N] "
	msgUnsavedFlag     = "nothing changed. to go ahead without being asked, name every instance: --accept-no-saved-copy %s"
	msgUnsavedNotNamed = "nothing changed. --accept-no-saved-copy does not name %s"
	msgUnsavedMoved    = "nothing changed. the list kept changing. try again"

	acceptUnsavedFlagUsage = "go ahead although these `instances` have no known saved copy of their database, as hosts separated by commas. they may not start again"
)

// The same for changes that may be on the box alone: its removal ends the
// machine and loses them.
const (
	msgLostHeading  = "the last changes of these instances may be on this box alone:"
	msgLostCost     = "if you go ahead, the machine is destroyed and those changes are lost. each instance starts again from its last saved copy, if it has one."
	msgLostWait     = "the box may still be saving them. you can stop here and try again later."
	msgLostFlag     = "nothing changed. to go ahead without being asked, name every instance: --accept-lost-changes %s"
	msgLostNotNamed = "nothing changed. --accept-lost-changes does not name %s"

	acceptLostFlagUsage = "go ahead although the last changes of these `instances` may not be saved, as hosts separated by commas. those changes are lost"
)

// unsavedQuestion is one kind of 409 that names instances: the request
// field that carries its list back, and how the flag that answers it reads.
type unsavedQuestion struct {
	code, field         string
	flagWords, notNamed string
	lost                bool
}

var unsavedQuestions = []unsavedQuestion{
	{code: "no_saved_copy", field: "accept_no_saved_copy", flagWords: msgUnsavedFlag, notNamed: msgUnsavedNotNamed},
	{code: "unsaved_changes", field: "accept_lost_changes", flagWords: msgLostFlag, notNamed: msgLostNotNamed, lost: true},
}

// errUnsavedDeclined is a no at the question, or Ctrl-C there.
var errUnsavedDeclined = errors.New("stopped. nothing changed")

// acceptUnsavedFlag adds --accept-no-saved-copy to fs.
func acceptUnsavedFlag(fs *flag.FlagSet) *string {
	return fs.String("accept-no-saved-copy", "", acceptUnsavedFlagUsage)
}

// postAsking is postJSON for a door that may name instances with no known
// saved copy. cost is what going ahead does to them. in must encode as a
// JSON object. A person who declines, or a list that is not wholly named,
// is an error with the door's 409. The flag accepts the first list only:
// it names hosts, and a host named again may be another instance by then.
func (s *apiSession) postAsking(ctx context.Context, path string, in any, cost string) (int, []byte, error) {
	code, body, err := s.postJSON(ctx, path, in)
	accepted := map[string]json.RawMessage{}
	for range 5 {
		q, named, silent := unsavedFrom(code, body)
		if err != nil || len(named) == 0 {
			return code, body, err
		}
		if err := s.askUnsaved(ctx, q, named, silent, cost); err != nil {
			return code, nil, err
		}
		raw, err := json.Marshal(in)
		if err != nil {
			return 0, nil, err
		}
		again := map[string]json.RawMessage{}
		if err := json.Unmarshal(raw, &again); err != nil {
			return 0, nil, err
		}
		if accepted[q.field], err = json.Marshal(named); err != nil {
			return 0, nil, err
		}
		maps.Copy(again, accepted)
		if code, body, err = s.postJSON(ctx, path, again); err != nil {
			return code, body, err
		}
	}
	if _, named, _ := unsavedFrom(code, body); len(named) > 0 {
		return code, nil, errors.New(msgUnsavedMoved)
	}
	return code, body, nil
}

// unsavedFrom reads a door's answer: what it asks, the instances it names,
// and the boxes whose older release cannot say. None for any other answer.
func unsavedFrom(code int, body []byte) (q unsavedQuestion, named []unsavedInstance, silent []string) {
	var e struct {
		Code      string            `json:"code"`
		Instances []unsavedInstance `json:"instances"`
		Boxes     []string          `json:"boxes"`
	}
	if code != http.StatusConflict || json.Unmarshal(body, &e) != nil {
		return q, nil, nil
	}
	i := slices.IndexFunc(unsavedQuestions, func(q unsavedQuestion) bool { return q.code == e.Code })
	if i < 0 {
		return q, nil, nil
	}
	return unsavedQuestions[i], e.Instances, e.Boxes
}

// printUnsaved names the instances and says what going ahead costs.
func printUnsaved(w io.Writer, named []unsavedInstance, silent []string, cost string) {
	fmt.Fprintln(w, msgUnsavedHeading)
	for _, u := range named {
		fmt.Fprintf(w, "  %s  %s\n", u.Host, u.App)
	}
	fmt.Fprintln(w, cost)
	fmt.Fprintln(w, msgUnsavedNever)
	if len(silent) > 0 {
		fmt.Fprintf(w, msgUnsavedSilent+"\n", strings.Join(silent, ", "))
	}
	fmt.Fprintln(w, msgUnsavedWait)
}

// printLost is printUnsaved for changes that may be on the box alone.
func printLost(w io.Writer, named []unsavedInstance) {
	fmt.Fprintln(w, msgLostHeading)
	for _, u := range named {
		fmt.Fprintln(w, strings.TrimRight("  "+u.Host+"  "+u.App, " "))
	}
	fmt.Fprintln(w, msgLostCost)
	fmt.Fprintln(w, msgLostWait)
}

// askUnsaved is nil when named is accepted, by the flag or at the question.
func (s *apiSession) askUnsaved(ctx context.Context, q unsavedQuestion, named []unsavedInstance, silent []string, cost string) error {
	typed, first := s.acceptUnsaved, &s.flagAccepted
	if q.lost {
		typed, first = s.acceptLost, &s.lostAccepted
		printLost(stdout, named)
	} else {
		printUnsaved(stdout, named, silent, cost)
	}
	hosts := make([]string, len(named))
	for i, u := range named {
		hosts[i] = u.Host
	}
	if typed != "" {
		if *first != nil && slices.ContainsFunc(named, func(u unsavedInstance) bool { return !slices.ContainsFunc(*first, u.same) }) {
			return errors.New(msgUnsavedMoved)
		}
		accepted := strings.Split(strings.ToLower(typed), ",")
		for i := range accepted {
			accepted[i] = strings.TrimSpace(accepted[i])
		}
		left := slices.DeleteFunc(hosts, func(h string) bool { return slices.Contains(accepted, strings.ToLower(h)) })
		if len(left) > 0 {
			return fmt.Errorf(q.notNamed, strings.Join(left, ", "))
		}
		if *first == nil {
			*first = named
		}
		return nil
	}
	if !interactiveTerminal() {
		return fmt.Errorf(q.flagWords, strings.Join(hosts, ","))
	}
	// A command that follows its work has taken Ctrl-C for its own, so the
	// question must end with ctx too.
	yes := make(chan bool, 1)
	go func() { yes <- promptYes(stdout, msgUnsavedAsk) }()
	select {
	case ok := <-yes:
		if ok {
			return nil
		}
	case <-ctx.Done():
	}
	return errUnsavedDeclined
}
