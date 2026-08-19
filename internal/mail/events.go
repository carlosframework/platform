// SES event parsing (spec §9). Events are the abuse signal AND the only
// source of a per-tenant send count — SES has no per-identity rate limit to
// read, so a cap can only be enforced by counting what already went out.
package mail

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	EventSend      = "Send"
	EventBounce    = "Bounce"
	EventComplaint = "Complaint"
	EventReject    = "Reject"
	EventDelivery  = "Delivery"
)

// Event is the part of an SES notification this package acts on.
type Event struct {
	Type      string
	Domain    string
	From      string
	MessageID string
	At        time.Time
}

// DomainOf extracts the lowercase domain from an address, tolerating a
// display-name wrapper. Empty when there is no domain to find. Strips one
// trailing dot and any stray angle bracket.
func DomainOf(address string) string {
	s := strings.TrimSpace(address)
	if i := strings.LastIndex(s, "<"); i >= 0 {
		if j := strings.LastIndex(s, ">"); j > i {
			s = s[i+1 : j]
		}
	}
	at := strings.LastIndex(s, "@")
	if at < 0 || at == len(s)-1 {
		return ""
	}
	dom := strings.TrimSpace(s[at+1:])
	// Strip stray trailing > from unbalanced brackets
	if len(dom) > 0 && dom[len(dom)-1] == '>' {
		dom = strings.TrimRight(dom, ">")
		if dom == "" {
			return ""
		}
	}
	// Strip exactly one trailing dot (FQDN normalisation)
	if len(dom) > 1 && dom[len(dom)-1] == '.' {
		dom = dom[:len(dom)-1]
	}
	return strings.ToLower(dom)
}

// ParseEvent reads one SES notification.
//
// An UNKNOWN event type parses successfully and is carried through as-is.
// SES adds event types, and refusing one would make the ingest endpoint
// answer 500, which makes SNS retry it forever — a self-inflicted flood
// over a field nothing acts on.
//
// A missing source IS refused: an event that can be attributed to no tenant
// is worse than no event, because it would be silently dropped from the
// counts that enforce a cap.
func ParseEvent(body []byte) (Event, error) {
	var raw struct {
		EventType string `json:"eventType"`
		Mail      struct {
			Timestamp string `json:"timestamp"`
			MessageID string `json:"messageId"`
			Source    string `json:"source"`
		} `json:"mail"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Event{}, fmt.Errorf("mail: parse ses event: %w", err)
	}
	if raw.Mail.Source == "" {
		return Event{}, fmt.Errorf("mail: ses event has no mail.source — it can be attributed to no tenant")
	}
	// Refuse sources with commas or multiple @ symbols: they indicate multiple
	// address-shaped substrings, making attribution ambiguous. A single envelope
	// MAIL FROM must have exactly one @ and no commas.
	if strings.Contains(raw.Mail.Source, ",") || strings.Count(raw.Mail.Source, "@") > 1 {
		return Event{}, fmt.Errorf("mail: ses event source %q is ambiguous — cannot reliably attribute to one tenant", raw.Mail.Source)
	}
	// Refuse control characters, which would pass through to the domain and indicate
	// malformation or injection.
	for _, c := range raw.Mail.Source {
		if c < 32 || c == 127 {
			return Event{}, fmt.Errorf("mail: ses event source contains control character (0x%02x)", c)
		}
	}
	dom := DomainOf(raw.Mail.Source)
	if dom == "" {
		return Event{}, fmt.Errorf("mail: ses event source %q has no domain", raw.Mail.Source)
	}
	ev := Event{
		Type: raw.EventType, Domain: dom,
		From: raw.Mail.Source, MessageID: raw.Mail.MessageID,
	}
	if raw.Mail.Timestamp != "" {
		if at, err := time.Parse(time.RFC3339, raw.Mail.Timestamp); err == nil {
			ev.At = at
		}
	}
	return ev, nil
}
