package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// askWorld is a console that names the instances of rounds, one list per
// refusal, then answers ok. A list after "lost:" is of unsaved changes. It
// keeps every body it was sent.
func askWorld(t *testing.T, ok string, rounds ...string) (*apiSession, *[]map[string]json.RawMessage) {
	t.Helper()
	var bodies []map[string]json.RawMessage
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var in map[string]json.RawMessage
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Errorf("body %s: %v", raw, err)
		}
		bodies = append(bodies, in)
		if n := len(bodies) - 1; n < len(rounds) {
			w.WriteHeader(http.StatusConflict)
			code := "no_saved_copy"
			list, lost := strings.CutPrefix(rounds[n], "lost:")
			if lost {
				code = "unsaved_changes"
			}
			io.WriteString(w, `{"error":"old words","code":"`+code+`","boxes":["pi-3"],"instances":`+list+`}`)
			return
		}
		io.WriteString(w, ok)
	}))
	t.Cleanup(ts.Close)
	return &apiSession{c: &consoleClient{base: ts.URL, httpc: ts.Client()}}, &bodies
}

// typeAnswers is a person at a terminal who types lines.
func typeAnswers(t *testing.T, tty bool, lines string) *bytes.Buffer {
	t.Helper()
	forceTerminal(t, tty)
	in, out := chooserIn, stdout
	var buf bytes.Buffer
	chooserIn, stdout = strings.NewReader(lines), &buf
	t.Cleanup(func() { chooserIn, stdout = in, out })
	return &buf
}

const (
	askA = `{"host":"a.example.com","app":"shop","created_at":"2026-12-01T10:00:00.123456789Z"}`
	askB = `{"host":"b.example.com","app":"blog","created_at":"2026-12-02T10:00:00Z"}`
)

func TestNoSavedCopyAsksThenSendsTheListBack(t *testing.T) {
	s, bodies := askWorld(t, `{"warnings":[]}`, "["+askA+","+askB+"]")
	out := typeAnswers(t, true, "y\n")
	if _, err := s.detachFleetBox(context.Background(), apiAcct{Seg: "abcd"}, "acme", "pi-1", true); err != nil {
		t.Fatal(err)
	}
	if len(*bodies) != 2 {
		t.Fatalf("%d requests, want 2", len(*bodies))
	}
	first, second := (*bodies)[0], (*bodies)[1]
	if _, has := first["accept_no_saved_copy"]; has {
		t.Fatalf("the first request accepts already: %s", first)
	}
	// What the console named goes back as it came, to the nanosecond, and
	// the rest of the request is the same.
	if got := string(second["accept_no_saved_copy"]); got != "["+askA+","+askB+"]" || string(second["terminated"]) != "true" {
		t.Fatalf("second request = %s", second)
	}
	for _, want := range []string{"a.example.com", "shop", "b.example.com", "blog", "pi-3", "[y/N]"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the question lacks %q:\n%s", want, out)
		}
	}
}

func TestNoSavedCopyDeclinedChangesNothing(t *testing.T) {
	for _, typed := range []string{"n\n", "\n", ""} {
		s, bodies := askWorld(t, `{}`, "["+askA+"]")
		typeAnswers(t, true, typed)
		err := s.drainFleetBox(context.Background(), apiAcct{Seg: "abcd"}, "acme", "pi-1")
		if !errors.Is(err, errUnsavedDeclined) || len(*bodies) != 1 {
			t.Fatalf("typed %q: err %v after %d requests", typed, err, len(*bodies))
		}
	}
}

// A list that grew while the person read it is asked about again: they
// never accept an instance they were not shown.
func TestNoSavedCopyAsksAgainWhenTheListGrew(t *testing.T) {
	s, bodies := askWorld(t, `{}`, "["+askA+"]", "["+askA+","+askB+"]")
	out := typeAnswers(t, true, "y\ny\n")
	if err := s.drainFleetBox(context.Background(), apiAcct{Seg: "abcd"}, "acme", "pi-1"); err != nil {
		t.Fatal(err)
	}
	if len(*bodies) != 3 || strings.Count(out.String(), "[y/N]") != 2 {
		t.Fatalf("%d requests:\n%s", len(*bodies), out)
	}
}

// Without a terminal the list must be named, and all of it.
func TestNoSavedCopyWithoutATerminal(t *testing.T) {
	for _, tc := range []struct {
		name, flag string
		tty        bool
		want       string // in the error, "" for accepted
	}{
		{"no flag", "", false, "--accept-no-saved-copy a.example.com,b.example.com"},
		{"one of two", "a.example.com", false, "b.example.com"},
		{"one of two, at a terminal", "a.example.com", true, "b.example.com"},
		{"all", "b.example.com, A.example.com", false, ""},
		{"more than needed", "a.example.com,b.example.com,c.example.com", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, bodies := askWorld(t, `{}`, "["+askA+","+askB+"]")
			typeAnswers(t, tc.tty, "y\n")
			s.acceptUnsaved = tc.flag
			err := s.drainFleetBox(context.Background(), apiAcct{Seg: "abcd"}, "acme", "pi-1")
			if tc.want == "" {
				if err != nil || len(*bodies) != 2 {
					t.Fatalf("err %v after %d requests", err, len(*bodies))
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(*bodies) != 1 {
				t.Fatalf("err %v after %d requests, want one naming %s", err, len(*bodies), tc.want)
			}
		})
	}
}

// The flag accepts what the first answer names. An instance made again
// under the same name since is another one, so the command stops.
func TestNoSavedCopyFlagAcceptsOnlyTheFirstList(t *testing.T) {
	again := strings.Replace(askA, "2026-12-01", "2026-12-14", 1)
	s, bodies := askWorld(t, `{}`, "["+askA+"]", "["+again+"]")
	typeAnswers(t, false, "")
	s.acceptUnsaved = "a.example.com"
	if err := s.drainFleetBox(context.Background(), apiAcct{Seg: "abcd"}, "acme", "pi-1"); err == nil || err.Error() != msgUnsavedMoved || len(*bodies) != 2 {
		t.Fatalf("err %v after %d requests", err, len(*bodies))
	}
}

// A list that shrank in between takes nothing back.
func TestNoSavedCopyFlagKeepsTheWholeFirstList(t *testing.T) {
	both := "[" + askA + "," + askB + "]"
	s, bodies := askWorld(t, `{}`, both, "["+askA+"]", both)
	typeAnswers(t, false, "")
	s.acceptUnsaved = "a.example.com,b.example.com"
	if err := s.drainFleetBox(context.Background(), apiAcct{Seg: "abcd"}, "acme", "pi-1"); err != nil || len(*bodies) != 4 {
		t.Fatalf("err %v after %d requests", err, len(*bodies))
	}
}

// The same holds when the request is sent again after a lost answer.
func TestNoSavedCopyFlagOverALostAnswer(t *testing.T) {
	again := strings.Replace(askA, "2026-12-01", "2026-12-14", 1)
	for _, later := range []string{askA, again} {
		n := 0
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n++
			named := askA
			switch n {
			case 2:
				panic(http.ErrAbortHandler) // the acceptance never gets an answer
			case 3:
				named = later
			case 4:
				w.WriteHeader(http.StatusAccepted)
				io.WriteString(w, `{"name":"acme","managed":true,"boxes":[],"operation":{"id":"op","state":"done","plan":{"boxes":1}}}`)
				return
			}
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"error":"old words","code":"no_saved_copy","instances":[`+named+`]}`)
		}))
		typeAnswers(t, false, "")
		s := &apiSession{c: &consoleClient{base: ts.URL, httpc: ts.Client()}, acceptUnsaved: "a.example.com"}
		_, err := s.addManagedFleetBoxes(context.Background(), apiAcct{Seg: "abcd"}, "acme", "req", 1)
		ts.Close()
		if later == askA && (err != nil || n != 4) || later == again && (err == nil || err.Error() != msgUnsavedMoved || n != 3) {
			t.Fatalf("then %s: err %v after %d requests", later, err, n)
		}
	}
}

// Any other refusal, and a 409 that names nobody, is an error as before.
func TestNoSavedCopyLeavesOtherRefusalsAlone(t *testing.T) {
	for _, body := range []string{`{"error":"it is draining"}`, `{"error":"it is draining","code":"no_saved_copy","instances":[]}`} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, body)
		}))
		s := &apiSession{c: &consoleClient{base: ts.URL, httpc: ts.Client()}}
		typeAnswers(t, true, "y\n")
		if err := s.drainFleetBox(context.Background(), apiAcct{Seg: "abcd"}, "acme", "pi-1"); err == nil || err.Error() != "it is draining" {
			t.Errorf("err = %v", err)
		}
		ts.Close()
	}
}

// Ctrl-C at the question is a no, also in a command that follows its work
// and so catches the signal itself.
func TestNoSavedCopyInterruptedAtTheQuestion(t *testing.T) {
	s, bodies := askWorld(t, `{}`, "["+askA+"]")
	typeAnswers(t, true, "")
	ctx, cancel := context.WithCancel(context.Background())
	// Ctrl-C once the question is waiting for its answer. Any earlier, and
	// the question still has the test's globals to read after the test ends.
	r, w := io.Pipe()
	defer w.Close()
	chooserIn = &signalReader{Reader: r, then: cancel}
	if _, err := s.startFleetMaintenance(ctx, apiAcct{Seg: "abcd"}, "acme", "pi-1"); err == nil || len(*bodies) != 1 {
		t.Fatalf("err %v after %d requests", err, len(*bodies))
	}
}

// signalReader calls then at each read, before it waits for input.
type signalReader struct {
	io.Reader
	then func()
}

func (s *signalReader) Read(p []byte) (int, error) {
	s.then()
	return s.Reader.Read(p)
}

// Every command whose door names instances asks and sends the list back.
func TestEveryDoorCommandAsks(t *testing.T) {
	ctx, acct := context.Background(), apiAcct{Seg: "abcd"}
	const operation = `{"name":"acme","managed":true,"boxes":[],"operation":{"id":"op","state":"done","plan":{"boxes":1}}}`
	for name, tc := range map[string]struct {
		code int
		ok   string
		call func(*apiSession) error
	}{
		"add-box":           {200, `{"token":"t"}`, func(s *apiSession) error { _, err := s.addFleetBox(ctx, acct, "acme", "pi-1"); return err }},
		"detach":            {200, `{}`, func(s *apiSession) error { _, err := s.detachFleetBox(ctx, acct, "acme", "pi-1", true); return err }},
		"drain":             {200, `{}`, func(s *apiSession) error { return s.drainFleetBox(ctx, acct, "acme", "pi-1") }},
		"maintenance start": {200, `{}`, func(s *apiSession) error { _, err := s.startFleetMaintenance(ctx, acct, "acme", "pi-1"); return err }},
		"maintenance end":   {200, `{}`, func(s *apiSession) error { _, err := s.endFleetMaintenance(ctx, acct, "acme", "pi-1"); return err }},
		"boxes remove":      {200, `{"outcome":"started"}`, func(s *apiSession) error { _, err := s.removeManagedBox(ctx, acct, "acme", "box-1"); return err }},
		"boxes add":         {202, operation, func(s *apiSession) error { _, err := s.addManagedFleetBoxes(ctx, acct, "acme", "req", 1); return err }},
		"confirm-gone":      {200, `{"message":"ok"}`, func(s *apiSession) error { _, err := s.confirmManagedGone(ctx, "acme", "box-1"); return err }},
		"label": {200, `{"host":"a.example.com","applied":true,"label":"pi-1"}`, func(s *apiSession) error {
			_, err := s.instanceLabel(ctx, acct, "shop", "a.example.com", "pi-1", false)
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			accepted := ""
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var in map[string]json.RawMessage
				json.NewDecoder(r.Body).Decode(&in)
				if accepted = string(in["accept_no_saved_copy"]); accepted == "" {
					w.WriteHeader(http.StatusConflict)
					io.WriteString(w, `{"error":"old words","code":"no_saved_copy","instances":[`+askA+`]}`)
					return
				}
				w.WriteHeader(tc.code)
				io.WriteString(w, tc.ok)
			}))
			defer ts.Close()
			typeAnswers(t, true, "y\n")
			if err := tc.call(&apiSession{c: &consoleClient{base: ts.URL, httpc: ts.Client()}}); err != nil {
				t.Fatal(err)
			}
			if accepted != "["+askA+"]" {
				t.Fatalf("sent back %q", accepted)
			}
		})
	}
}

// Removing a managed box may ask both questions. Each answer goes back in its
// own field, and answering the second does not take the first one back.
func TestRemoveManagedBoxAsksAboutUnsavedChanges(t *testing.T) {
	ctx, acct := context.Background(), apiAcct{Seg: "abcd"}
	s, bodies := askWorld(t, `{"outcome":"started"}`, "["+askA+"]", "lost:["+askB+"]")
	out := typeAnswers(t, true, "y\ny\n")
	if got, err := s.removeManagedBox(ctx, acct, "acme", "ie-1"); err != nil || got != "started" {
		t.Fatal(got, err)
	}
	if len(*bodies) != 3 {
		t.Fatalf("%d requests, want 3", len(*bodies))
	}
	if last := (*bodies)[2]; string(last["accept_no_saved_copy"]) != "["+askA+"]" || string(last["accept_lost_changes"]) != "["+askB+"]" {
		t.Fatalf("the last request = %s", last)
	}
	_, second, _ := strings.Cut(out.String(), msgLostHeading)
	if !strings.Contains(second, "b.example.com  blog") || !strings.Contains(second, msgLostCost) || strings.Contains(second, msgUnsavedNever) {
		t.Fatalf("the second question:\n%s", second)
	}

	s, bodies = askWorld(t, `{"outcome":"started"}`, "lost:["+askB+"]")
	typeAnswers(t, true, "n\n")
	if _, err := s.removeManagedBox(ctx, acct, "acme", "ie-1"); !errors.Is(err, errUnsavedDeclined) || len(*bodies) != 1 {
		t.Fatalf("declined: %v, %d requests", err, len(*bodies))
	}

	// Without a terminal the flag must name them, and the other flag does not.
	s, _ = askWorld(t, `{"outcome":"started"}`, "lost:["+askB+"]")
	typeAnswers(t, false, "")
	s.acceptUnsaved = "b.example.com"
	if _, err := s.removeManagedBox(ctx, acct, "acme", "ie-1"); err == nil || !strings.Contains(err.Error(), "--accept-lost-changes b.example.com") {
		t.Fatalf("no terminal: %v", err)
	}
	s, bodies = askWorld(t, `{"outcome":"started"}`, "lost:["+askB+"]")
	s.acceptLost = "b.example.com"
	if _, err := s.removeManagedBox(ctx, acct, "acme", "ie-1"); err != nil || len(*bodies) != 2 {
		t.Fatalf("named: %v, %d requests", err, len(*bodies))
	}
}
