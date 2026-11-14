package mail

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mailwire"
)

// The mailer reads domain records through mailwire.DomainView (platform
// mail submission plan, Task 5; round 1 P3): a fully populated
// DomainRecord, marshalled and decoded as the view, keeps every field the
// view names. This is the consumer pin for the domain record's shape.
func TestDomainViewDecodesMailDomain(t *testing.T) {
	at := time.Date(2026, 11, 13, 8, 30, 0, 0, time.UTC)
	full := &DomainRecord{
		Schema: 1, Domain: "docs.example.com", Kind: "custom", Apps: []string{"docs", "sheets"},
		Regions: map[string]*RegionState{
			"eu-west-1": {IdentityARN: "arn:aws:ses:eu-west-1:1:identity/docs.example.com", DKIMTokens: []string{"a", "b"},
				MailFrom: "mail.docs.example.com", ConfigSet: "carlos-bab", Status: StatusVerified, CheckedAt: at, Adopted: true},
			"us-east-1": {IdentityARN: "", ConfigSet: "", Status: StatusPending, CheckedAt: at},
		},
		CreatedAt: at,
	}
	body, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var v mailwire.DomainView
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatal(err)
	}
	if v.Domain != full.Domain || len(v.Apps) != 2 || v.Apps[0] != "docs" || v.Apps[1] != "sheets" {
		t.Fatalf("view %+v", v)
	}
	if len(v.Regions) != len(full.Regions) {
		t.Fatalf("regions %v", v.Regions)
	}
	for r, st := range full.Regions {
		got := v.Regions[r]
		if got == nil || got.IdentityARN != st.IdentityARN || got.ConfigSet != st.ConfigSet || got.Status != st.Status {
			t.Errorf("region %s = %+v, want %+v", r, got, st)
		}
	}
	if mailwire.DomainStatusVerified != StatusVerified {
		t.Fatalf("mailwire's verified status %q != %q", mailwire.DomainStatusVerified, StatusVerified)
	}
}

// One app sender id: the agent and the mailer read the switch and send as
// the record internal/mail calls the app sender.
func TestMailwireSenderAppIDMatchesMail(t *testing.T) {
	if mailwire.SenderAppID != SenderAppID {
		t.Fatalf("mailwire.SenderAppID = %q, internal/mail's is %q", mailwire.SenderAppID, SenderAppID)
	}
}

// One tenant name: the mailer's TenantName is internal/mail's.
func TestMailwireTenantNameMatchesMail(t *testing.T) {
	for _, acct := range []string{"bab", "abcxyz", "zzz"} {
		if got, want := mailwire.TenantName(acct), TenantName(acct); got != want {
			t.Errorf("mailwire.TenantName(%q) = %q, want %q", acct, got, want)
		}
	}
}
