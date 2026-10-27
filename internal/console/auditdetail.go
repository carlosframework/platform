package console

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/runs"
)

// What an audit row says: the one formatter every feed of audit rows reads
// its Detail through (the operator dashboard, Activity and the person page;
// the customer console's app Activity tab and Recent activity). Most rows
// store a sentence, written when the action happened, and show it as it is.
// run-start and run-end store JSON (apiruns.go's runStartDetail,
// apirunsfollow.go's auditRunEnd); they read as sentences built from it. Any
// other row whose Detail is a JSON object reads as a short summary, and the
// operator pages hold the data itself, indented, under it (copy record
// 2026-10-27-operator-people-detail-copy.md, OPS-163 to OPS-181).

// The words (OPS-163 to OPS-181). The run-end heads but auditRunNotPickedUp
// are sentences the tails (after, on, truncated) are appended to.
const (
	auditRunStart       = "Started %s (%s)"
	auditRunStartBare   = "Started %s"
	auditRunExit        = "Run ended with exit code %d"
	auditRunSignal      = "Run stopped by signal %s"
	auditRunTimedOut    = "Run timed out"
	auditRunCancelled   = "Run was cancelled"
	auditRunInterrupted = "Run was interrupted (%s)"
	auditRunRefused     = "Run was refused (%s)"
	auditRunNotPickedUp = "No box picked up the run"
	auditRunEnded       = "Run ended"
	auditRunAfter       = "%s after %s"
	auditRunOn          = "%s on %s"
	auditRunTruncated   = "%s. Its output was cut off"
	auditRecordedAction = "Recorded %s"
	// auditRunRequester follows a service's run sentence with the run
	// package's own line for it (runs.Request.ServiceLine).
	auditRunRequester = "%s. %s"
	// Review fixes (OPS-178 to OPS-181): the files a run uploaded, each
	// with its size; the box's explanation of a result; a result with no
	// exit code.
	auditRunUploaded = "%s. Uploaded %s"
	auditRunFileSize = "%s (%s bytes)"
	auditRunDetail   = "%s. %s"
	auditRunNoExit   = "Run ended with no exit code recorded"
)

// The rows the formatter reads, and how it lays them out.
const (
	auditActionRunStart = "run-start"
	auditActionRunEnd   = "run-end"
	// auditClipRunes is the length past which a cell that shows one line
	// may cut Text, so Title carries the whole of it.
	auditClipRunes  = 60
	auditJSONIndent = "  "
	// auditRunEnd's outcomes (runEndOutcome) beside provision's.
	auditRunOutcomeLost  = "lost"
	auditRunOutcomeEnded = "result"
)

// auditWhat is how one audit row's Detail shows. Text is the sentence, the
// summary or the stored text. Title, when set, is the whole of a Text long
// enough that a one-line cell may cut it. JSON, when set, is the stored
// object indented, for a <details> under Text: every row that stored an
// object keeps it there, a run row's sentence included, so nothing it
// recorded is out of an operator's reach.
type auditWhat struct {
	Text, Title, JSON string
}

// auditWhatOf is how the row with action and detail shows.
func auditWhatOf(action, detail string) auditWhat {
	var w auditWhat
	if auditJSONObject(detail) {
		var buf bytes.Buffer
		if json.Indent(&buf, []byte(strings.TrimSpace(detail)), "", auditJSONIndent) == nil {
			w.JSON = buf.String()
		}
	}
	switch text, ok := auditRunSentence(action, detail); {
	case ok:
		w.Text = text
	case w.JSON != "":
		w.Text = fmt.Sprintf(auditRecordedAction, action)
	default:
		w.Text = detail
	}
	if utf8.RuneCountInString(w.Text) > auditClipRunes {
		w.Title = w.Text
	}
	return w
}

// auditText is auditWhatOf's Text: the words alone, for the customer
// console's lists, which show a row's text and nothing else. A run row's
// sentence keeps the facts those lists showed in its stored JSON: the
// files the run uploaded and the box's own explanation of its result.
func auditText(action, detail string) string { return auditWhatOf(action, detail).Text }

// auditJSONObject reports whether detail is one JSON object.
func auditJSONObject(detail string) bool {
	d := strings.TrimSpace(detail)
	if !strings.HasPrefix(d, "{") {
		return false
	}
	var v map[string]json.RawMessage
	return json.Unmarshal([]byte(d), &v) == nil
}

// auditRunFile is one file a run-start row records (runStartDetail).
type auditRunFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// auditRunSentence is the sentence of a run-start or run-end row whose
// Detail reads as the JSON that row stores; ok is false for any other row,
// and for one whose Detail does not read.
func auditRunSentence(action, detail string) (string, bool) {
	switch action {
	case auditActionRunStart:
		var d struct {
			Argv      []string       `json:"argv"`
			Files     []auditRunFile `json:"files"`
			Version   string         `json:"version"`
			Requester string         `json:"requester"`
		}
		if json.Unmarshal([]byte(detail), &d) != nil || len(d.Argv) == 0 {
			return "", false
		}
		command := strings.Join(d.Argv, " ")
		s := fmt.Sprintf(auditRunStart, command, d.Version)
		if d.Version == "" {
			s = fmt.Sprintf(auditRunStartBare, command)
		}
		if len(d.Files) > 0 {
			files := make([]string, 0, len(d.Files))
			for _, f := range d.Files {
				files = append(files, fmt.Sprintf(auditRunFileSize, f.Name, opNumber(int(f.Size))))
			}
			s = fmt.Sprintf(auditRunUploaded, s, strings.Join(files, ", "))
		}
		return auditRunBy(s, d.Requester), true
	case auditActionRunEnd:
		var d struct {
			Outcome   string          `json:"outcome"`
			Result    json.RawMessage `json:"result"`
			Requester string          `json:"requester"`
		}
		if json.Unmarshal([]byte(detail), &d) != nil || d.Outcome == "" {
			return "", false
		}
		// The result as recorded, and whether it holds an exit code at
		// all: runs.Result reads a missing or null exit as 0.
		var res *runs.Result
		var exit struct {
			Exit *int `json:"exit"`
		}
		if len(d.Result) > 0 && string(d.Result) != "null" {
			res = new(runs.Result)
			if json.Unmarshal(d.Result, res) != nil || json.Unmarshal(d.Result, &exit) != nil {
				return "", false
			}
		}
		return auditRunBy(auditRunEndSentence(d.Outcome, res, exit.Exit != nil), d.Requester), true
	}
	return "", false
}

// auditRunBy is a run sentence followed by the service's line when a
// service ran it ("" for a person's run, whose row's actor names them).
func auditRunBy(sentence, requester string) string {
	if requester == "" {
		return sentence
	}
	return fmt.Sprintf(auditRunRequester, sentence, requester)
}

// auditRunEndSentence is a run-end row's sentence: how the run ended (the
// CLI's runExit order: refused, cancelled, timed out, interrupted, a
// signal, an exit code), how long it ran when it started and ended, the
// box that ran it, the box's own explanation, and whether its output was
// cut off (which says nothing of why: a full output and a failed upload
// both cut it). outcome is auditRunEnd's (runEndOutcome); res is nil when
// no result was recorded; exitKnown says whether res records an exit code,
// and a result that ended without one never reads as exit code 0.
func auditRunEndSentence(outcome string, res *runs.Result, exitKnown bool) string {
	if res == nil {
		switch outcome {
		case provision.RunExpired:
			return auditRunNotPickedUp
		case provision.RunCancelled:
			return auditRunCancelled
		case auditRunOutcomeLost:
			return fmt.Sprintf(auditRunInterrupted, runs.InterruptedLost)
		}
		return auditRunEnded
	}
	var s string
	switch {
	case res.Refused == runs.RefusedExpired || outcome == provision.RunExpired:
		return auditRunNotPickedUp
	case res.Refused != "":
		s = fmt.Sprintf(auditRunRefused, res.Refused)
	case res.Cancelled:
		s = auditRunCancelled
	case res.TimedOut:
		s = auditRunTimedOut
	case res.Interrupted != "":
		s = fmt.Sprintf(auditRunInterrupted, res.Interrupted)
	case res.Signal != "":
		s = fmt.Sprintf(auditRunSignal, res.Signal)
	case (outcome == auditRunOutcomeEnded || outcome == "") && exitKnown:
		s = fmt.Sprintf(auditRunExit, res.Exit)
	case outcome == auditRunOutcomeEnded || outcome == "":
		s = auditRunNoExit
	default:
		s = auditRunEnded
	}
	if !res.Started.IsZero() && res.Ended.After(res.Started) {
		s = fmt.Sprintf(auditRunAfter, s, res.Ended.Sub(res.Started).Round(time.Second))
	}
	if res.Box != "" {
		s = fmt.Sprintf(auditRunOn, s, res.Box)
	}
	if res.Detail != "" {
		s = fmt.Sprintf(auditRunDetail, s, res.Detail)
	}
	if res.Truncated {
		s = fmt.Sprintf(auditRunTruncated, s)
	}
	return s
}
