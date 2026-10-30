package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// The REASON cell of a box's config refusal (fleet secrets key spec §5.7,
// Task 9; copy FSK-C51 to FSK-C55). The records are decoded from the wire
// the console writes, not built by hand.
func TestReasonCellConfigRefusals(t *testing.T) {
	const journal = "run journalctl -u carlos-edge and check for config guard lines"
	for _, c := range []struct {
		name, body, want string
	}{
		{"no_key", `{"host":"h","config_refusal":{"reason":"no_key","count":3}}`,
			"config refused: the box has no secrets key. add the fleet's private key to the box's host.env as CARLOS_SECRETS_KEY, then run systemctl restart carlos-edge"},
		{"cannot_open", `{"host":"h","config_refusal":{"reason":"cannot_open","count":1}}`,
			"config refused: the box cannot open this app's secrets. run carlos secrets fingerprint on the box and compare it with carlos fleets ls. if they differ, fix CARLOS_SECRETS_KEY in host.env and run systemctl restart carlos-edge. if they match, run carlos secrets set for the listed values and rotate any credential the console minted"},
		{"key_unparseable", `{"host":"h","config_refusal":{"reason":"key_unparseable"}}`,
			"config refused: the box's CARLOS_SECRETS_KEY is not a valid secrets key. put the fleet's private key in host.env and run systemctl restart carlos-edge"},
		{"another reason, by word", `{"host":"h","config_refusal":{"reason":"store_error"}}`,
			"config refused: store_error. " + journal},
		{"a reason that is not a word never reaches the terminal", "{\"host\":\"h\",\"config_refusal\":{\"reason\":\"x\\u001b[31m\"}}",
			"config refused: unknown. " + journal},
		{"capped", `{"host":"h","refusals_capped":true}`,
			"this box refused more instances than it reports. " + journal},
		{"a listed refusal outranks the capped report", `{"host":"h","refusals_capped":true,"config_refusal":{"reason":"store_error"}}`,
			"config refused: store_error. " + journal},
		{"a refusal outranks a rollout reason", `{"host":"h","config_refusal":{"reason":"store_error"},"rollout":{"installed":"v2","serving":"v1","awake":true,"held_by":"v2"}}`,
			"config refused: store_error. " + journal},
		{"no refusal", `{"host":"h"}`, ""},
	} {
		var r apiInstanceRecord
		if err := json.Unmarshal([]byte(c.body), &r); err != nil {
			t.Fatalf("%s: decode %s: %v", c.name, c.body, err)
		}
		if got := reasonCell(r); got != c.want {
			t.Errorf("%s: reasonCell = %q, want %q", c.name, got, c.want)
		}
	}
}

// The refusal reaches the table: the list prints the cell on the row.
func TestInstancesListPrintsTheRefusalReason(t *testing.T) {
	var r apiInstanceRecord
	if err := json.Unmarshal([]byte(`{"host":"a.example.com","config_refusal":{"reason":"no_key"}}`), &r); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printInstancesList(&out, []apiInstanceRecord{r})
	if !strings.Contains(out.String(), "config refused: the box has no secrets key.") {
		t.Fatalf("the list lacks the refusal:\n%s", out.String())
	}
}

// The REASON cell of a held host (fleet public routes spec §4.3 step 4;
// FPR-C08): the console's route_held sentence shows after a config refusal
// and before a rollout reason, and reaches the table.
func TestReasonCellNamesTheHeldHost(t *testing.T) {
	const held = "another route on the router holds this name, so requests do not reach fleet home. the deployment's operator can remove that route"
	for _, c := range []struct {
		name, body, want string
	}{
		{"held", `{"host":"shop.example.com","route_held":"` + held + `"}`, held},
		{"a config refusal outranks it", `{"host":"shop.example.com","route_held":"` + held + `","config_refusal":{"reason":"store_error"}}`,
			"config refused: store_error. run journalctl -u carlos-edge and check for config guard lines"},
		{"it outranks a rollout reason", `{"host":"shop.example.com","route_held":"` + held + `","rollout":{"installed":"v2","serving":"v1","awake":true,"held_by":"v2"}}`, held},
		{"an older console", `{"host":"shop.example.com"}`, ""},
	} {
		var r apiInstanceRecord
		if err := json.Unmarshal([]byte(c.body), &r); err != nil {
			t.Fatalf("%s: decode %s: %v", c.name, c.body, err)
		}
		if got := reasonCell(r); got != c.want {
			t.Errorf("%s: reasonCell = %q, want %q", c.name, got, c.want)
		}
	}
	var r apiInstanceRecord
	if err := json.Unmarshal([]byte(`{"host":"shop.example.com","route_held":"`+held+`"}`), &r); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printInstancesList(&out, []apiInstanceRecord{r})
	if !strings.Contains(out.String(), held) {
		t.Fatalf("the table has no held-host reason:\n%s", out.String())
	}
}

// Controller ruling 3: route_held is console text, printed only when it is
// fit for a terminal (cleanConsoleText, cleanPlace's rule): one with a
// control character or an escape is not printed, and the cell falls
// through to what it would say without it.
func TestReasonCellCleansTheHeldHost(t *testing.T) {
	for _, c := range []struct {
		name, body, want string
	}{
		{"an escape", "{\"host\":\"shop.example.com\",\"route_held\":\"held \\u001b[31mred\"}", ""},
		{"a newline", "{\"host\":\"shop.example.com\",\"route_held\":\"held\\nforged line\"}", ""},
		{"a bidi override", "{\"host\":\"shop.example.com\",\"route_held\":\"held \\u202e\"}", ""},
		{"falls through to the rollout reason", "{\"host\":\"shop.example.com\",\"route_held\":\"\\u0007\",\"rollout\":{\"installed\":\"v2\",\"serving\":\"v1\",\"awake\":true,\"held_by\":\"v2\"}}",
			"held: build v2 failed on this box"},
	} {
		var r apiInstanceRecord
		if err := json.Unmarshal([]byte(c.body), &r); err != nil {
			t.Fatalf("%s: decode %s: %v", c.name, c.body, err)
		}
		if got := reasonCell(r); got != c.want {
			t.Errorf("%s: reasonCell = %q, want %q", c.name, got, c.want)
		}
	}
}
