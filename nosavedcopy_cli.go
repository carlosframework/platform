package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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
	for range 5 {
		named, silent := unsavedFrom(code, body)
		if err != nil || len(named) == 0 {
			return code, body, err
		}
		if err := s.askUnsaved(ctx, named, silent, cost); err != nil {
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
		if again["accept_no_saved_copy"], err = json.Marshal(named); err != nil {
			return 0, nil, err
		}
		if code, body, err = s.postJSON(ctx, path, again); err != nil {
			return code, body, err
		}
	}
	if named, _ := unsavedFrom(code, body); len(named) > 0 {
		return code, nil, errors.New(msgUnsavedMoved)
	}
	return code, body, nil
}

// unsavedFrom reads a door's answer: the instances it names, and the boxes
// whose older release cannot say. None for any other answer.
func unsavedFrom(code int, body []byte) (named []unsavedInstance, silent []string) {
	var e struct {
		Code      string            `json:"code"`
		Instances []unsavedInstance `json:"instances"`
		Boxes     []string          `json:"boxes"`
	}
	if code != http.StatusConflict || json.Unmarshal(body, &e) != nil || e.Code != "no_saved_copy" {
		return nil, nil
	}
	return e.Instances, e.Boxes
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

// askUnsaved is nil when named is accepted, by the flag or at the question.
func (s *apiSession) askUnsaved(ctx context.Context, named []unsavedInstance, silent []string, cost string) error {
	printUnsaved(stdout, named, silent, cost)
	hosts := make([]string, len(named))
	for i, u := range named {
		hosts[i] = u.Host
	}
	if s.acceptUnsaved != "" {
		if s.flagAccepted != nil && slices.ContainsFunc(named, func(u unsavedInstance) bool { return !slices.ContainsFunc(s.flagAccepted, u.same) }) {
			return errors.New(msgUnsavedMoved)
		}
		accepted := strings.Split(strings.ToLower(s.acceptUnsaved), ",")
		for i := range accepted {
			accepted[i] = strings.TrimSpace(accepted[i])
		}
		left := slices.DeleteFunc(hosts, func(h string) bool { return slices.Contains(accepted, strings.ToLower(h)) })
		if len(left) > 0 {
			return fmt.Errorf(msgUnsavedNotNamed, strings.Join(left, ", "))
		}
		if s.flagAccepted == nil {
			s.flagAccepted = named
		}
		return nil
	}
	if !interactiveTerminal() {
		return fmt.Errorf(msgUnsavedFlag, strings.Join(hosts, ","))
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
