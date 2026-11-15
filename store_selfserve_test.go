package main

import (
	"bytes"
	"strings"
	"testing"
)

// A self-serve store (#1076) is provisioned by the member's own create: the
// CLI does not send them to apply, and names create as the repair.
func TestStoreCreateSelfServeIsNotSentToApply(t *testing.T) {
	res := apiStoreReply{App: "blog", Backend: "aws", Declared: &apiStoreDeclared{EnvPrefix: "CARLOS_STORE"}, SelfServe: true}
	if !res.mayProvision() {
		t.Fatal("a self-serve reply may not provision")
	}
	var out bytes.Buffer
	printStoreCreate(&out, res)
	if strings.Contains(out.String(), "store apply") {
		t.Fatalf("self-serve create sent the member to apply:\n%s", out.String())
	}
	res.SelfServe = false
	out.Reset()
	printStoreCreate(&out, res)
	if !strings.Contains(out.String(), "store apply") {
		t.Fatalf("an unapproved, non-self-serve create no longer names apply:\n%s", out.String())
	}
}
