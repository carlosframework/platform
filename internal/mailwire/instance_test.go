package mailwire

import (
	"encoding/base32"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
)

func TestCanonicalAddress(t *testing.T) {
	ok := map[string]string{
		"Paul@KeyMail.example": "paul@keymail.example",
		" paul@x.example ":     "paul@x.example",
		"paul+tag@x.example":   "paul+tag@x.example",
		"PAUL@X.EXAMPLE":       "paul@x.example",
		"a.b@sub.x.example":    "a.b@sub.x.example",
	}
	for in, want := range ok {
		got, err := CanonicalAddress(in)
		if err != nil || got != want {
			t.Errorf("CanonicalAddress(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := map[string]error{
		`"P" <paul@x.example>`: ErrAddressSyntax,
		"<paul@x.example>":     ErrAddressSyntax,
		"a@b@c.example":        ErrAddressSyntax,
		"paul@":                ErrAddressSyntax,
		"a, b@c.example":       ErrAddressSyntax,
		"":                     ErrAddressSyntax,
		"a/b@x.example":        ErrAddressSyntax,
		`"a b"@x.example`:      ErrAddressSyntax,
		"a..b@x.example":       ErrAddressSyntax,
		"`a`@x.example":        ErrAddressSyntax,
		"pål@x.example":        ErrAddressNotASCII,
		"paul@x":               ErrAddressDomain,
		"paul@-x.example":      ErrAddressDomain,
		"paul@x_y.example":     ErrAddressDomain,
	}
	for in, want := range bad {
		if got, err := CanonicalAddress(in); !errors.Is(err, want) {
			t.Errorf("CanonicalAddress(%q) = %q, %v; want %v", in, got, err, want)
		}
	}
	long := strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 62) + ".example"
	if len(long) <= 254 {
		t.Fatalf("fixture is %d bytes, want over 254", len(long))
	}
	if _, err := CanonicalAddress(long); !errors.Is(err, ErrAddressTooLong) {
		t.Errorf("a %d-byte address: %v, want ErrAddressTooLong", len(long), err)
	}
}

var tagRe = regexp.MustCompile(`^i-[a-z2-7]+$`)

func TestSenderTagRoundTrip(t *testing.T) {
	if SenderTag(SenderAppID) != SenderAppID {
		t.Fatalf("SenderTag(app) = %q", SenderTag(SenderAppID))
	}
	if id, ok := SenderFromTag(SenderAppID); !ok || id != SenderAppID {
		t.Fatalf("SenderFromTag(app) = %q, %v", id, ok)
	}
	ids := []string{
		"alice.keymail.example",
		strings.Repeat("h", 26) + ".x.example.com", // 40 characters
		"_" + strings.Repeat("l", 22) + "-0123456789abcdef",
		strings.Repeat("z", 64),
	}
	for _, id := range ids {
		tag := SenderTag(id)
		if !tagRe.MatchString(tag) || len(tag) > 105 {
			t.Errorf("SenderTag(%q) = %q (len %d)", id, tag, len(tag))
		}
		if got, ok := SenderFromTag(tag); !ok || got != id {
			t.Errorf("SenderFromTag(SenderTag(%q)) = %q, %v", id, got, ok)
		}
	}
}

func TestSenderFromTagRejects(t *testing.T) {
	b32 := func(s string) string {
		return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte(s)))
	}
	for _, tag := range []string{"i-", "i-!!", "i-" + b32("app"), "i-" + b32("a/b"), "i-" + b32("A.B"), "x-abc", "", "I-" + b32("a.b")} {
		if id, ok := SenderFromTag(tag); ok {
			t.Errorf("SenderFromTag(%q) = %q, true", tag, id)
		}
	}
}

func TestCheckInstanceFrom(t *testing.T) {
	appSender := &SenderView{ID: SenderAppID, Grant: &GrantView{Domains: []string{"x.example"}}}
	inst := &SenderView{ID: "a.x.example", Scope: ScopeInstance, Grant: &GrantView{Addresses: []string{"paul@x.example"}}}
	verified := &DomainView{Domain: "x.example", Apps: []string{"shop"}, Regions: map[string]*DomainRegionView{
		"eu-west-1": {IdentityARN: "arn:x", ConfigSet: "carlos-acct", Status: DomainStatusVerified}}}
	pending := &DomainView{Domain: "x.example", Apps: []string{"shop"}, Regions: map[string]*DomainRegionView{
		"eu-west-1": {IdentityARN: "arn:x", ConfigSet: "carlos-acct", Status: "pending"}}}
	noSet := &DomainView{Domain: "x.example", Apps: []string{"shop"}, Regions: map[string]*DomainRegionView{
		"eu-west-1": {IdentityARN: "arn:x", Status: DomainStatusVerified}}}
	shared := &DomainView{Domain: "x.example", Apps: []string{"shop", "other"}, Regions: verified.Regions}
	noDomainApp := &SenderView{ID: SenderAppID, Grant: &GrantView{Domains: []string{"other.example"}}}
	pendingOnly := &SenderView{ID: "a.x.example", Scope: ScopeInstance, Grant: &GrantView{}}

	for _, c := range []struct {
		name string
		sn   *SenderView
		app  *SenderView
		from string
		dv   *DomainView
		want FromVerdict
	}{
		{"granted", inst, appSender, "paul@x.example", verified, FromSendable},
		{"granted, other case", inst, appSender, "PAUL@X.EXAMPLE", verified, FromSendable},
		{"another local part", inst, appSender, "dana@x.example", verified, FromNotGranted},
		{"only pending, never granted", pendingOnly, appSender, "paul@x.example", verified, FromNotGranted},
		{"app sender lacks the domain", inst, noDomainApp, "paul@x.example", verified, FromNotGranted},
		{"domain pending", inst, appSender, "paul@x.example", pending, FromNotVerified},
		{"no configuration set", inst, appSender, "paul@x.example", noSet, FromNoConfigSet},
		{"no record", inst, appSender, "paul@x.example", nil, FromNoDomainRecord},
		{"malformed from", inst, appSender, "paul", verified, FromNotGranted},
		{"domain became shared", inst, appSender, "paul@x.example", shared, FromAppNotListed},
	} {
		if got := CheckInstanceFrom(c.sn, c.app, c.from, "shop", "eu-west-1", c.dv); got != c.want {
			t.Errorf("%s: CheckInstanceFrom = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSenderViewDecodesLegacy(t *testing.T) {
	const legacy = `{"schema":1,"id":"app","slug":"","scope":"app","source":"domain",
"grant":{"domains":["x.example"],"daily_cap":50,"source":"tier:free","at":"2026-11-01T00:00:00Z","by":"a@b"},
"submission":{"on":true,"at":"2026-11-01T00:00:00Z"}}`
	var v SenderView
	if err := json.Unmarshal([]byte(legacy), &v); err != nil {
		t.Fatal(err)
	}
	if v.Removing != nil || v.InstancesPause != nil || v.Host != "" || v.Grant.Addresses != nil {
		t.Errorf("new fields not zero on a legacy record: %+v %+v", v, v.Grant)
	}
	if v.Scope != "app" {
		t.Errorf("scope = %q", v.Scope)
	}
}
