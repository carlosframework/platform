package main

// A busy line for the CLI's slow calls (`carlos domains buy` and
// `carlos domains transfer`, Paul 2026-11-27): a turning mark and a label on
// stderr, only when stderr is a terminal, so pipes, CI and recorded output
// never see it. The line is cleared when the call ends, before anything
// else is printed or asked, and on an interrupt.

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/mattn/go-isatty"
)

const spinnerEvery = 120 * time.Millisecond

// spinnerFrames are ASCII, which every terminal (Windows' among them) draws.
const spinnerFrames = `-\|/`

// stderrSpinner is the busy line for stderr, or nil when stderr is not a
// terminal: a nil spinner draws nothing (startSpin).
func stderrSpinner() func(string) func() {
	return spinnerFor(os.Stderr, isatty.IsTerminal(os.Stderr.Fd()))
}

// spinnerFor draws on w when terminal says w is one; nil otherwise.
func spinnerFor(w io.Writer, terminal bool) func(string) func() {
	if !terminal {
		return nil
	}
	return func(label string) func() { return startLineSpinner(w, label, spinnerEvery, transferCodeSignals) }
}

// startSpin starts spin's busy line with label and returns what stops it;
// with no spinner, a stop that does nothing.
func startSpin(spin func(string) func(), label string) func() {
	if spin == nil {
		return func() {}
	}
	return spin(label)
}

// busyLine is the busy line drawing now, if any: at most one at a time.
// A prompt or offer reached while it draws (pauseBusyLine) stops and clears
// it first, so nothing is ever drawn over a question: the console-moved
// offer inside an HTTP helper, say, or any promptLine or domainBuyAnswer.
var busyLine struct {
	mu   sync.Mutex
	stop func()
	id   *int // which line stop is, so a line stopped since is not cleared twice
}

// pauseBusyLine stops and clears the busy line drawing now, if any. Its
// owner's own stop is then a no-op; the line does not come back.
func pauseBusyLine() {
	busyLine.mu.Lock()
	stop := busyLine.stop
	busyLine.stop, busyLine.id = nil, nil
	busyLine.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// startLineSpinner draws label at once and turns its mark every interval
// until the returned stop is called, which clears the line and returns only
// once nothing more will be written. One of signals clears the line too,
// then is delivered again with its default action, as readTransferCodeTerminal
// does, so Ctrl-C ends the process as it would have, on a clean line.
func startLineSpinner(w io.Writer, label string, every time.Duration, signals []os.Signal) func() {
	pauseBusyLine()
	width := 2 + utf8.RuneCountInString(label)
	blank := "\r" + strings.Repeat(" ", width) + "\r"
	fmt.Fprintf(w, "\r%c %s", spinnerFrames[0], label)
	sigs := make(chan os.Signal, 1)
	if len(signals) > 0 {
		signal.Notify(sigs, signals...)
	}
	stopc, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for i := 1; ; i++ {
			select {
			case <-tick.C:
				fmt.Fprintf(w, "\r%c %s", spinnerFrames[i%len(spinnerFrames)], label)
			case sig := <-sigs:
				io.WriteString(w, blank)
				signal.Stop(sigs)
				if self, err := os.FindProcess(os.Getpid()); err == nil && self.Signal(sig) != nil {
					_ = self.Kill()
				}
				return
			case <-stopc:
				io.WriteString(w, blank)
				return
			}
		}
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(stopc)
			<-done
			signal.Stop(sigs)
		})
	}
	id := new(int)
	busyLine.mu.Lock()
	busyLine.stop, busyLine.id = stop, id
	busyLine.mu.Unlock()
	return func() {
		busyLine.mu.Lock()
		if busyLine.id == id {
			busyLine.stop, busyLine.id = nil, nil
		}
		busyLine.mu.Unlock()
		stop()
	}
}
