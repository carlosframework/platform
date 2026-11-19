package namedunits

import (
	"strings"
	"testing"
)

const entryA = `{"host":"a.example.com","app":"shop","unit":"shop.service","addr":"127.0.0.1:1","health":{"path":"/"}}`
const entryB = `{"host":"b.example.com","app":"shop","unit":"shop-b.service","addr":"127.0.0.1:2","health":{"path":"/"}}`

func file(entries ...string) string {
	return `{"schema":1,"units":[` + strings.Join(entries, ",") + `]}`
}

func TestDecodeRefusesUnknownField(t *testing.T) {
	raw := file(strings.Replace(entryA, `"health":{"path":"/"}`, `"health":{"path":"/"},"extra":1`, 1))
	if _, err := Decode([]byte(raw)); err == nil {
		t.Fatal("unknown field accepted")
	}
	raw = file(strings.Replace(entryA, `{"path":"/"}`, `{"path":"/","bogus":1}`, 1))
	if _, err := Decode([]byte(raw)); err == nil {
		t.Fatal("unknown health field accepted")
	}
}

func TestDecodeRefusesTrailingDocument(t *testing.T) {
	if _, err := Decode([]byte(file(entryA) + `{}`)); err == nil {
		t.Fatal("trailing document accepted")
	}
}

func TestDecodeRefusesSchema2(t *testing.T) {
	raw := strings.Replace(file(entryA), `"schema":1`, `"schema":2`, 1)
	if _, err := Decode([]byte(raw)); err == nil {
		t.Fatal("schema 2 accepted")
	}
}

func TestDecodeRefusesBadHostAppAccount(t *testing.T) {
	for _, bad := range []string{
		strings.Replace(entryA, "a.example.com", "A_B", 1),
		strings.Replace(entryA, `"app":"shop"`, `"app":"../x"`, 1),
		strings.Replace(entryA, `"app":"shop"`, `"app":"shop","account":"../x"`, 1),
	} {
		if _, err := Decode([]byte(file(bad))); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestValidateStrictRequiresAddrAndHealthOnEveryEntry(t *testing.T) {
	noAddr := strings.Replace(entryB, `"addr":"127.0.0.1:2",`, "", 1)
	err := ValidateStrict([]byte(file(entryA, noAddr)))
	if err == nil || !strings.Contains(err.Error(), "b.example.com") {
		t.Fatalf("want error naming b.example.com, got %v", err)
	}
	noPath := strings.Replace(entryB, `"health":{"path":"/"}`, `"health":{}`, 1)
	err = ValidateStrict([]byte(file(entryA, noPath)))
	if err == nil || !strings.Contains(err.Error(), "b.example.com") {
		t.Fatalf("want error naming b.example.com, got %v", err)
	}
	noHealth := strings.Replace(entryB, `,"health":{"path":"/"}`, "", 1)
	if err := ValidateStrict([]byte(file(entryA, noHealth))); err == nil {
		t.Fatal("missing health accepted")
	}
}

func TestValidateStrictRefusesEmptyUnit(t *testing.T) {
	if err := ValidateStrict([]byte(file(strings.Replace(entryA, "shop.service", "", 1)))); err == nil {
		t.Fatal("empty unit accepted")
	}
}

func TestValidateStrictRefusesCarlosAppUnit(t *testing.T) {
	if err := ValidateStrict([]byte(file(strings.Replace(entryA, "shop.service", "carlos-app@x.service", 1)))); err == nil {
		t.Fatal("carlos-app unit accepted")
	}
}

func TestValidateStrictRefusesUnitTwice(t *testing.T) {
	dup := strings.Replace(entryB, "shop-b.service", "shop.service", 1)
	if err := ValidateStrict([]byte(file(entryA, dup))); err == nil {
		t.Fatal("duplicate unit accepted")
	}
}

func TestValidateStrictRefusesHostTwice(t *testing.T) {
	dup := strings.Replace(entryB, "b.example.com", "a.example.com", 1)
	if err := ValidateStrict([]byte(file(entryA, dup))); err == nil {
		t.Fatal("duplicate host accepted")
	}
}

func TestValidateStrictRefusesOverCap(t *testing.T) {
	raw := file(entryA)
	raw += strings.Repeat(" ", MaxBytes+1-len(raw))
	if len(raw) != 4097 {
		t.Fatalf("len %d", len(raw))
	}
	if err := ValidateStrict([]byte(raw)); err == nil {
		t.Fatal("over-cap file accepted")
	}
	if err := ValidateStrict([]byte(raw[:MaxBytes])); err != nil {
		t.Fatalf("at-cap file refused: %v", err)
	}
}

func TestValidateStrictAcceptsTrailingWhitespace(t *testing.T) {
	if err := ValidateStrict([]byte(file(entryA, entryB) + "\r\n")); err != nil {
		t.Fatal(err)
	}
}

func TestValidateStrictAcceptsEmptyUnits(t *testing.T) {
	if err := ValidateStrict([]byte(`{"schema":1,"units":[]}`)); err != nil {
		t.Fatal(err)
	}
}

func TestHosts(t *testing.T) {
	es, err := Decode([]byte(file(entryA, entryB)))
	if err != nil {
		t.Fatal(err)
	}
	h := Hosts(es)
	if len(h) != 2 || h[0] != "a.example.com" || h[1] != "b.example.com" {
		t.Fatalf("hosts %v", h)
	}
}
