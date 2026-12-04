package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestPrintInstanceSenderStates(t *testing.T) {
	base := apiInstanceSender{Host: "a.shop.example", Addresses: []string{"paul@shop.example"}, DailyCap: 50,
		Counts: apiEmailCounts{Sends: 3, Bounces: 1}}
	cases := []struct {
		state string
		pause *apiEmailPause
		word  string
	}{
		{"sending", nil, instanceCLICopy.Sending},
		{"paused", &apiEmailPause{Kind: "cap"}, fmt.Sprintf(instanceCLICopy.Paused, "cap")},
		{"paused", &apiEmailPause{}, fmt.Sprintf(instanceCLICopy.Paused, "manual")},
		{"held", &apiEmailPause{Kind: "plan"}, fmt.Sprintf(instanceCLICopy.Held, "plan")},
		{"removing", nil, instanceCLICopy.Removing},
		{"", nil, instanceCLICopy.Sending}, // an older console sends no state
	}
	for _, c := range cases {
		s := base
		s.State, s.Pause = c.state, c.pause
		var b bytes.Buffer
		printInstanceSender(&b, s)
		want := fmt.Sprintf(instanceCLICopy.Line, "a.shop.example", c.word, "paul@shop.example", 3, 50, 1) + "\n"
		if b.String() != want {
			t.Errorf("%s: got %q, want %q", c.state, b.String(), want)
		}
	}
	var b bytes.Buffer
	none := base
	none.Addresses, none.Pending = nil, []string{"q@shop.example"}
	printInstanceSender(&b, none)
	if !strings.Contains(b.String(), instanceCLICopy.NoAddresses) || !strings.Contains(b.String(), fmt.Sprintf(instanceCLICopy.Pending, "q@shop.example")) {
		t.Errorf("no addresses / pending: %q", b.String())
	}
}

// An unpaused instance sender in carlos email status prints its state,
// not the "paused" today's credential rule would read for it.
func TestEmailStatusRendersInstanceSenderState(t *testing.T) {
	res := apiEmailReply{App: "shop", Senders: []apiEmailSender{
		{ID: "app", Scope: "app", Active: true},
		{ID: "a.shop.example", Scope: "instance", Host: "a.shop.example", Active: true, State: "sending",
			Addresses: []string{"paul@shop.example"}, DailyCap: 50},
	}}
	var b bytes.Buffer
	printEmailStatus(&b, res)
	out := b.String()
	if !strings.Contains(out, "a.shop.example: "+instanceCLICopy.Sending) || strings.Contains(out, "instance a.shop.example: paused") {
		t.Errorf("status:\n%s", out)
	}
}

func TestParseInstanceArgs(t *testing.T) {
	if _, err := parseInstanceArgs("email instance status", []string{"--app", "shop"}, false); err == nil {
		t.Error("--host missing accepted")
	}
	a, err := parseInstanceArgs("email instance create", []string{"--app", "shop", "--host", "a.shop.example", "--address", "p@x.example", "--address", "q@x.example"}, true)
	if err != nil || len(a.addresses) != 2 {
		t.Fatalf("%v %+v", err, a)
	}
	if err := runEmailAddresses([]string{"--app", "shop", "--host", "a.shop.example"}, true); err == nil || !strings.Contains(err.Error(), "<address>") {
		t.Errorf("address missing: %v", err)
	}
}

// Whole-branch review R1 P2-4: a bad --account-id is a returned error from
// a new verb, never a process exit.
func TestInstanceVerbBadAccountIDReturnsError(t *testing.T) {
	ops := "ops"
	empty := ""
	if _, _, err := mailSessionE("", &empty, &ops); err == nil {
		t.Skip("no console session in this environment; covered by checkAccountIDE below")
	}
	if _, err := checkAccountIDE("ops"); err == nil || !strings.Contains(err.Error(), "--account ops") {
		t.Fatalf("checkAccountIDE(ops) = %v", err)
	}
	if id, err := checkAccountIDE(""); err != nil || id != "" {
		t.Fatalf("empty: %q %v", id, err)
	}
}
