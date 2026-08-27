package mail

import "testing"

// SES's event JSON nests the From address under mail.source and the type
// under eventType. Attribution is by SENDING DOMAIN, because that is the
// only field that ties an event back to a tenant — SES does not know about
// CARLOS accounts.
func TestParseEventAttributesByDomain(t *testing.T) {
	body := []byte(`{
	  "eventType": "Bounce",
	  "mail": {
	    "timestamp": "2026-08-19T12:00:00.000Z",
	    "messageId": "0100abc",
	    "source": "noreply@harbourmail.bag.oncarlos.com"
	  }
	}`)
	ev, err := ParseEvent(body)
	if err != nil {
		t.Fatalf("ParseEvent: %v", err)
	}
	if ev.Type != EventBounce {
		t.Fatalf("Type = %q, want %q", ev.Type, EventBounce)
	}
	if ev.Domain != "harbourmail.bag.oncarlos.com" {
		t.Fatalf("Domain = %q", ev.Domain)
	}
	if ev.MessageID != "0100abc" {
		t.Fatalf("MessageID = %q", ev.MessageID)
	}
	if ev.At.IsZero() {
		t.Fatal("timestamp did not parse")
	}
}

// An event type this build does not know must not fail the whole delivery —
// SES adds event types, and a 500 makes SNS retry forever.
func TestParseEventAcceptsAnUnknownType(t *testing.T) {
	ev, err := ParseEvent([]byte(`{"eventType":"Subscription","mail":{"source":"a@b.com"}}`))
	if err != nil {
		t.Fatalf("an unknown event type must parse, got %v", err)
	}
	if ev.Type != "Subscription" {
		t.Fatalf("Type = %q", ev.Type)
	}
}

func TestParseEventRefusesGarbage(t *testing.T) {
	if _, err := ParseEvent([]byte(`not json`)); err == nil {
		t.Fatal("garbage parsed")
	}
	if _, err := ParseEvent([]byte(`{"eventType":"Send"}`)); err == nil {
		t.Fatal("an event with no source parsed — it can be attributed to nobody")
	}
}

func TestDomainOfIsCaseFoldedAndAngleTolerant(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"noreply@Example.COM", "example.com"},
		{"Bob <bob@example.com>", "example.com"},
		{"nodomain", ""},
	} {
		if got := DomainOf(c.in); got != c.want {
			t.Fatalf("DomainOf(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// Stray trailing > from unbalanced brackets should be stripped.
func TestDomainOfStripsStrayTrailingBracket(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"a@b.com>", "b.com"},
		{"<<a@b.com>>", "b.com"},
	} {
		if got := DomainOf(c.in); got != c.want {
			t.Fatalf("DomainOf(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// Trailing FQDN dots should be normalised away.
func TestDomainOfStripsTrailingDot(t *testing.T) {
	if got := DomainOf("a@b.com."); got != "b.com" {
		t.Fatalf("DomainOf(\"a@b.com.\") = %q, want \"b.com\"", got)
	}
}

// Multi-address sources are ambiguous and must be refused. Attribution is by
// domain, and multiple addresses would make it impossible to know which tenant
// the event belongs to.
func TestParseEventRefusesAmbiguousMultiAddressSources(t *testing.T) {
	testCases := []string{
		// Comma inside raw source (not in display name) indicates multiple addresses
		`{"eventType":"Send","mail":{"source":"a@b.com,evil@attacker.com"}}`,
		// Multiple bracket pairs separated by comma outside brackets
		`{"eventType":"Send","mail":{"source":"Legit <legit@good.com>, Evil <evil@bad.com>"}}`,
		// Multiple bracket pairs with no space between them
		`{"eventType":"Send","mail":{"source":"<a@good.com><b@evil.com>"}}`,
	}
	for _, tc := range testCases {
		if _, err := ParseEvent([]byte(tc)); err == nil {
			t.Fatalf("ParseEvent accepted ambiguous multi-address source: %s", tc)
		}
	}
}

// Display-name-with-comma is standard and must be accepted. A comma inside
// a display name (like "Smith, Bob") does not indicate multiple addresses.
func TestParseEventAcceptsDisplayNameWithComma(t *testing.T) {
	testCases := []struct {
		source string
		want   string
	}{
		{`Smith, Bob <bob@example.com>`, `example.com`},
		{`Bob <bob@example.com>`, `example.com`},
		{`noreply+tag@example.com`, `example.com`},
		{`noreply@mail-eu-west-1.harbourmail.bag.oncarlos.com`, `mail-eu-west-1.harbourmail.bag.oncarlos.com`},
	}
	for _, tc := range testCases {
		ev, err := ParseEvent([]byte(`{"eventType":"Send","mail":{"source":"` + tc.source + `"}}`))
		if err != nil {
			t.Fatalf("ParseEvent rejected valid address %q: %v", tc.source, err)
		}
		if ev.Domain != tc.want {
			t.Fatalf("Domain for %q = %q, want %q", tc.source, ev.Domain, tc.want)
		}
	}
}

// Control characters in the source indicate malformation or injection.
func TestParseEventRefusesControlCharacters(t *testing.T) {
	testCases := []struct {
		name string
		body string
	}{
		{"newline", `{"eventType":"Send","mail":{"source":"a@b.com\nX-Injected: true"}}`},
		{"null", `{"eventType":"Send","mail":{"source":"a@b.com\x00injected"}}`},
	}
	for _, tc := range testCases {
		if _, err := ParseEvent([]byte(tc.body)); err == nil {
			t.Fatalf("ParseEvent accepted control character in source (%s)", tc.name)
		}
	}
}

// A malformed timestamp must be silently ignored, not fail the parse. Timestamp
// is unrelated to attribution, so failing loudly would block valid events.
func TestParseEventIgnoresMalformedTimestamp(t *testing.T) {
	ev, err := ParseEvent([]byte(`{
		"eventType":"Send",
		"mail":{
			"timestamp":"not-a-time",
			"messageId":"msg123",
			"source":"a@b.com"
		}
	}`))
	if err != nil {
		t.Fatalf("ParseEvent failed on malformed timestamp: %v", err)
	}
	if !ev.At.IsZero() {
		t.Fatalf("At = %v, want zero (timestamp ignored)", ev.At)
	}
}
