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
	    "source": "noreply@seapointish.bag.oncarlos.com"
	  }
	}`)
	ev, err := ParseEvent(body)
	if err != nil {
		t.Fatalf("ParseEvent: %v", err)
	}
	if ev.Type != EventBounce {
		t.Fatalf("Type = %q, want %q", ev.Type, EventBounce)
	}
	if ev.Domain != "seapointish.bag.oncarlos.com" {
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
