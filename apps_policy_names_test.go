package main

import (
	"context"
	"strings"
	"testing"
)

// --egress-allow takes names beside addresses (#1732): they go to the door
// in the same list, normalized, and the reply's names are printed after
// the addresses, by apps set and by apps show. A name with a port is
// refused before any request.
func TestAppsPolicyNames(t *testing.T) {
	ctx := context.Background()
	acct := apiAcct{Seg: "bab"}
	reply := `{"policy":{"v":1,"egress_allow":["10.0.40.96"],"egress_names":["red.example.com"]},"etag":"e2","not_checked":[]}`
	c := &policyConsole{getBody: `{"policy":{"v":1},"etag":"","not_checked":[]}`, putBody: reply}
	change, err := policyChangeFor(t, "--egress-allow", "Red.Example.com.,10.0.40.96")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.session(t).changeAppPolicy(ctx, acct, "shop", *change); err != nil {
		t.Fatal(err)
	}
	if c.puts[0] != `{"egress_allow":["10.0.40.96","red.example.com"]}` {
		t.Fatalf("PUT %s", c.puts[0])
	}

	out := captureStdout(t)
	c = &policyConsole{getBody: `{"policy":{"v":1},"etag":"","not_checked":[]}`, putBody: reply}
	if err := appsSetPolicyRun(ctx, c.session(t), acct, "shop", *change); err != nil {
		t.Fatal(err)
	}
	if want := "egress allow for shop set to 10.0.40.96, red.example.com\n"; out.String() != want {
		t.Fatalf("apps set stdout = %q, want %q", out.String(), want)
	}
	out.Reset()
	c = &policyConsole{getBody: reply}
	if err := appsShowRun(ctx, c.session(t), acct, "shop"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "egress allow   10.0.40.96, red.example.com\n") {
		t.Fatalf("apps show stdout = %q", out.String())
	}

	if _, err := policyChangeFor(t, "--egress-allow", "red.example.com:6379"); err == nil || !strings.Contains(err.Error(), "never a port") {
		t.Fatalf("a name with a port: err = %v", err)
	}
}

// The REASON cell names a name only when there is something to say: a
// failing lookup (with since when), a name not looked up yet, or an
// address left out.
func TestEgressReasonNames(t *testing.T) {
	e := &apiEgress{Allowed: []string{"10.0.3.17"}, Names: []apiEgressName{
		{Name: "ok.example.com", Addrs: []string{"10.0.3.17"}},
		{Name: "red.example.com", Addrs: []string{"10.0.4.9"}, Error: "no such name", FailingSince: "2026-12-12T11:22:55Z"},
		{Name: "new.example.com", Pending: true},
		{Name: "pub.example.com", Notes: []string{"8.8.8.8 is a public address and is already reachable"}},
	}}
	want := "egress: red.example.com -> 10.0.4.9 (no such name since 2026-12-12T11:22:55Z, keeping the last addresses); " +
		"new.example.com -> nothing yet (not looked up since the agent started); " +
		"pub.example.com -> nothing yet (8.8.8.8 is a public address and is already reachable)"
	if got := egressReason(e); got != want {
		t.Fatalf("egressReason =\n%s\nwant\n%s", got, want)
	}
}
