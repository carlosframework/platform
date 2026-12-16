package main

// The interactive half of a console that has moved (#160): consoleMoved and
// consoleMovedError, in apimode.go, find and word the move; this offers to
// log in to the new host. Split from apimode.go by concern.

import (
	"context"
	"fmt"
)

// consoleMovedOffered makes the offer once-per-process: polling verbs
// (`logs -f`, authLogin's approval loop) hit the same 3xx every interval,
// and prompting on each would eat the terminal's stdin; and the offer
// itself runs authLogin, whose polls reach these same response sites — the
// guard is also the re-entrancy stop for a redirect chain. After the one
// offer (taken or declined), every further hit is the typed error.
var consoleMovedOffered bool

// quietConsoleOffers suppresses the offer entirely — set around calls
// whose contract is to degrade silently (whoami's memberships bonus line),
// where even one prompt would make a working command look broken.
var quietConsoleOffers bool

// offerConsoleMovedFor is offerConsoleMoved for one request: a quiet one
// (the sign-in watch door's, census finding 3) gets the typed error and no
// offer.
func offerConsoleMovedFor(ctx context.Context, e *consoleMovedError) error {
	if isQuietRequest(ctx) {
		return e
	}
	return offerConsoleMoved(e)
}

// offerConsoleMoved is the terminal's version of consoleMovedError: explain
// the move, offer the standard device flow against the new host, and — when
// a .carlos/config names the old console — offer to repoint it (keeping
// every other key, account included: the pair moves together). The verb
// still ends nonzero: its request died against the old host mid-flight, and
// "logged in — re-run your command" is the honest state.
func offerConsoleMoved(e *consoleMovedError) error {
	if !interactiveTerminal() || quietConsoleOffers || consoleMovedOffered {
		return e
	}
	consoleMovedOffered = true
	// Reached inside an HTTP helper, perhaps under a busy line: clear it
	// before speaking.
	pauseBusyLine()
	fmt.Fprintf(stdout, "this console has moved: %s -> %s\n", e.From, e.To)
	if !promptYes(stdout, fmt.Sprintf("log in to %s now? [y/N] ", e.To)) {
		return e
	}
	if err := authLogin(stdout, []string{"--console", e.To}); err != nil {
		return err
	}
	if cfgConsole, src, err := configDefault(); err == nil && cfgConsole == e.From && src != "" {
		// The destination is named in the prompt, not only the file: a y
		// here changes where future ships go, and that must never rest on
		// remembering what the previous prompt said.
		if promptYes(stdout, fmt.Sprintf("update %s to point at %s too? [y/N] ", src, e.To)) {
			if err := saveConfigFile(src, e.To, 0o755); err != nil {
				warnf(stdout, "not updated (%s): %v", src, err)
			} else {
				mutedf(stdout, "updated: %s now names %s", src, e.To)
			}
		}
	}
	return fmt.Errorf("logged in to %s — re-run your command against it", e.To)
}
