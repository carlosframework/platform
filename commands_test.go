package main

import (
	"bytes"
	"strings"
	"testing"
)

// Every verb the help text lists must actually dispatch. A display-only
// alias (run == nil) is allowed only where a real command answers the same
// name — otherwise a typo in an alias prints a command that does not exist.
func TestEveryListedCommandDispatches(t *testing.T) {
	for _, c := range commands {
		if c.hidden {
			continue
		}
		if lookup(c.name) == nil {
			t.Errorf("%q is listed under %q but nothing dispatches it", c.name, c.group.title)
		}
	}
}

// The inverse: every dispatchable verb is either listed or explicitly
// hidden. This is the half that would have caught `rollback`, which was
// wired up in main.go and missing from the help text.
func TestEveryDispatchableCommandIsListedOrHidden(t *testing.T) {
	out := render(t)
	for _, c := range commands {
		if c.run == nil || c.hidden {
			continue
		}
		if !strings.Contains(out, "\n  "+c.name+" ") {
			t.Errorf("%q dispatches but the help text does not list it (mark it hidden if that is deliberate)", c.name)
		}
	}
}

// Names must not collide in a way that makes dispatch ambiguous: at most one
// entry per name may carry a run func.
func TestOneDispatcherPerName(t *testing.T) {
	seen := map[string]int{}
	for _, c := range commands {
		if c.run != nil {
			seen[c.name]++
		}
	}
	for name, n := range seen {
		if n > 1 {
			t.Errorf("%q has %d dispatching entries, want 1", name, n)
		}
	}
}

// Hidden verbs stay reachable — that is the whole point of hidden rather
// than absent — and stay out of the printed list.
func TestHiddenCommandsDispatchButDoNotPrint(t *testing.T) {
	out := render(t)
	for _, name := range []string{"help", "-h", "--help", "canary"} {
		if lookup(name) == nil {
			t.Errorf("hidden verb %q does not dispatch", name)
		}
		if strings.Contains(out, "\n  "+name+" ") {
			t.Errorf("hidden verb %q appears in the help text", name)
		}
	}
}

// The rendered shape: the three role sections, in order, each with its
// commands under it. Guards the grouping itself, which is the thing a reader
// of `carlos` sees first.
func TestUsageGroupsCommandsByRole(t *testing.T) {
	out := render(t)
	if !strings.HasPrefix(out, "usage: carlos <command> [flags]\n") {
		t.Fatalf("help text does not open with the usage line:\n%s", out)
	}
	titles := []string{groupApps.title, groupDeployment.title, groupHost.title}
	at := make([]int, len(titles))
	for i, title := range titles {
		if at[i] = strings.Index(out, title); at[i] < 0 {
			t.Fatalf("missing section %q", title)
		}
		if i > 0 && at[i] < at[i-1] {
			t.Errorf("section %q prints before %q, want the reverse", titles[i], titles[i-1])
		}
	}
	// A spot check that commands land under their own heading, not merely
	// somewhere in the output: ship is an app verb, edge is a host verb.
	if idx := strings.Index(out, "\n  ship "); idx < at[0] || idx > at[1] {
		t.Errorf("ship does not print under %q", groupApps.title)
	}
	if idx := strings.Index(out, "\n  edge "); idx < at[2] {
		t.Errorf("edge does not print under %q", groupHost.title)
	}
}

// A multi-line summary hangs under the first line rather than starting a new
// name column — otherwise a wrapped line reads as another command.
func TestMultiLineSummaryHangsUnderItsCommand(t *testing.T) {
	var wrapped *command
	for i := range commands {
		if len(commands[i].summary) > 1 {
			wrapped = &commands[i]
			break
		}
	}
	if wrapped == nil {
		t.Skip("no command currently needs a second summary line")
	}
	lines := strings.Split(render(t), "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "  "+wrapped.name+" ") {
			continue
		}
		next := lines[i+1]
		if strings.TrimSpace(next) != wrapped.summary[1] {
			t.Fatalf("continuation line is %q, want %q", next, wrapped.summary[1])
		}
		// One space past where the summaries start, so the eye reads it as a
		// continuation of the line above.
		indent := len(next) - len(strings.TrimLeft(next, " "))
		want := strings.Index(line, wrapped.summary[0]) + 1
		if indent != want {
			t.Errorf("continuation indented %d, want %d (summary column + 1)", indent, want)
		}
		return
	}
	t.Fatalf("%q never printed", wrapped.name)
}

func render(t *testing.T) string {
	t.Helper()
	var b bytes.Buffer
	usage(&b)
	return b.String()
}
