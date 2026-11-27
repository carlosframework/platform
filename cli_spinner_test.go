package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestSpinnerOffWhenNotATerminal: stderr that is not a terminal gets no
// spinner, and a nil spinner writes nothing at all.
func TestSpinnerOffWhenNotATerminal(t *testing.T) {
	var w bytes.Buffer
	spin := spinnerFor(&w, false)
	if spin != nil {
		t.Fatal("a spinner for a non-terminal")
	}
	startSpin(spin, "checking shop.com…")()
	if w.Len() != 0 {
		t.Fatalf("wrote %q", w.String())
	}
}

// TestSpinnerDrawsAndClears: the label is drawn at once, and stop blanks
// the whole line and returns the cursor before anything else is written.
// Stopping twice is harmless.
func TestSpinnerDrawsAndClears(t *testing.T) {
	var w bytes.Buffer
	stop := startLineSpinner(&w, "checking shop.com…", time.Hour, nil)
	stop()
	stop()
	want := "\r- checking shop.com…" + "\r" + strings.Repeat(" ", 2+len([]rune("checking shop.com…"))) + "\r"
	if w.String() != want {
		t.Fatalf("got %q want %q", w.String(), want)
	}
}

// TestDomainsBuySpinnerClearedBeforeOutput runs a buy with stdout and the
// spinner on one terminal: every busy line is cleared before the next
// output or prompt, the check, the start and each poll show one, and
// nothing else carries a carriage return.
func TestDomainsBuySpinnerClearedBeforeOutput(t *testing.T) {
	polls := 0
	ts := buyTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment","checkout_url":"https://checkout.example/p1"}`)
	}, func(w http.ResponseWriter, r *http.Request) {
		polls++
		if polls < 2 {
			fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment"}`)
			return
		}
		fmt.Fprint(w, `{"id":"p1","state":"done","domain_state":"live"}`)
	})
	var term bytes.Buffer
	o := buyTestOptions(&term)
	o.yes, o.terminal, o.in = false, true, strings.NewReader("y\n")
	o.spin = func(label string) func() { return startLineSpinner(&term, label, time.Hour, nil) }
	if err := domainsBuy(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o); err != nil {
		t.Fatalf("%v\n%q", err, term.String())
	}
	text := term.String()
	busy := regexp.MustCompile(`\r- ([^\r]*)\r( *)\r`)
	labels := []string{}
	for _, m := range busy.FindAllStringSubmatch(text, -1) {
		if len(m[2]) != 2+len([]rune(m[1])) {
			t.Errorf("busy line %q cleared with %d spaces", m[1], len(m[2]))
		}
		labels = append(labels, m[1])
	}
	want := []string{"checking shop.com…", "starting the purchase…", "waiting for shop.com…", "waiting for shop.com…"}
	if strings.Join(labels, "|") != strings.Join(want, "|") {
		t.Errorf("busy lines %q want %q", labels, want)
	}
	if rest := busy.ReplaceAllString(text, ""); strings.Contains(rest, "\r") {
		t.Errorf("a busy line was not cleared before the next output: %q", text)
	}
	if !strings.Contains(text, "\r"+strings.Repeat(" ", 2+len([]rune("checking shop.com…")))+"\r"+"shop.com: available") {
		t.Errorf("the quote must follow the cleared line: %q", text)
	}
}

// TestSpinnerClearedBeforeConsoleMovedOffer: the console-moved offer runs
// inside an HTTP helper, while the caller's busy line draws. It clears the
// line before it speaks, and the caller's own stop afterwards writes
// nothing more.
func TestSpinnerClearedBeforeConsoleMovedOffer(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	out := captureStdout(t)
	forceTerminal(t, true)
	resetMovedOffer(t)
	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://console.example.test"+r.URL.Path)
		w.WriteHeader(http.StatusPermanentRedirect)
	}))
	t.Cleanup(moved.Close)
	oldIn := chooserIn
	chooserIn = strings.NewReader("n\n") // log in? no.
	t.Cleanup(func() { chooserIn = oldIn })

	label := "checking shop.com…"
	stop := startLineSpinner(out, label, time.Hour, nil)
	_, _, err := newTestSession(moved.URL).getJSON(context.Background(), "/api/cli/accounts/bab/domains/contacts")
	stop()
	if err == nil || !strings.Contains(err.Error(), "this console has moved") {
		t.Fatalf("err=%v", err)
	}
	blank := "\r" + strings.Repeat(" ", 2+len([]rune(label))) + "\r"
	want := "\r- " + label + blank + "this console has moved: "
	if !strings.HasPrefix(out.String(), want) {
		t.Fatalf("the offer was not on a clean line: %q", out.String())
	}
	if strings.Count(out.String(), "\r") != 3 {
		t.Fatalf("the busy line drew again after the offer: %q", out.String())
	}
}

// TestSpinnerPausedByPrompt: any prompt reached while a busy line draws
// clears it first.
func TestSpinnerPausedByPrompt(t *testing.T) {
	var w bytes.Buffer
	stop := startLineSpinner(&w, "saving the contact…", time.Hour, nil)
	answer, err := domainBuyAnswer(bufio.NewScanner(strings.NewReader("y\n")), &w, "save? ")
	stop()
	blank := "\r" + strings.Repeat(" ", 2+len([]rune("saving the contact…"))) + "\r"
	if err != nil || answer != "y" || w.String() != "\r- saving the contact…"+blank+"save? " {
		t.Fatalf("answer=%q err=%v out=%q", answer, err, w.String())
	}
}
