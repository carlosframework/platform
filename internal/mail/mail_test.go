package mail

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestKeyIsUnderTheAppPrefix(t *testing.T) {
	if got, want := Key("bag", "harbourmail"), "apps/bag/harbourmail/email.json"; got != want {
		t.Fatalf("Key = %q, want %q", got, want)
	}
}

func TestEnvNamesMatchHarbourmailsContract(t *testing.T) {
	// The v1 criterion is zero harbourmail code changes, and harbourmail
	// reads exactly these five names (internal/app/signinflow.go). If this
	// test changes, the criterion is no longer met.
	host, port, user, pass, from := EnvNames("HARBOURMAIL_SMTP")
	for _, c := range []struct{ got, want string }{
		{host, "HARBOURMAIL_SMTP_HOST"}, {port, "HARBOURMAIL_SMTP_PORT"},
		{user, "HARBOURMAIL_SMTP_USER"}, {pass, "HARBOURMAIL_SMTP_PASS"},
		{from, "HARBOURMAIL_SMTP_FROM"},
	} {
		if c.got != c.want {
			t.Fatalf("EnvNames gave %q, want %q", c.got, c.want)
		}
	}
}

func TestValidEnvPrefixAcceptsHarbourmailAndRefusesJunk(t *testing.T) {
	for _, ok := range []string{"CARLOS_SMTP", "HARBOURMAIL_SMTP", "A"} {
		if !ValidEnvPrefix(ok) {
			t.Fatalf("ValidEnvPrefix(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "lower", "1LEADING", "HAS-DASH", "THIS_PREFIX_IS_WAY_TOO_LONG_TO_BE_OK"} {
		if ValidEnvPrefix(bad) {
			t.Fatalf("ValidEnvPrefix(%q) = true, want false", bad)
		}
	}
}

func TestGetAbsentIsNotAnError(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	rec, etag, err := Get(context.Background(), s, "bag", "harbourmail")
	if err != nil || rec != nil || etag != "" {
		t.Fatalf("Get on absent = (%v, %q, %v), want (nil, \"\", nil)", rec, etag, err)
	}
}

func TestPutThenGetRoundTrips(t *testing.T) {
	ctx, s := context.Background(), release.NewDirStore(t.TempDir())
	now := time.Date(2026, 8, 19, 12, 0, 0, 0, time.UTC)
	in := &Record{Declared: &Declared{
		EnvPrefix: "HARBOURMAIL_SMTP",
		From:      "noreply@harbourmail.bag.oncarlos.com",
		At:        now, By: "owner@example.test",
	}}
	if _, err := Put(ctx, s, "bag", "harbourmail", in, ""); err != nil {
		t.Fatalf("Put: %v", err)
	}
	out, etag, err := Get(ctx, s, "bag", "harbourmail")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if etag == "" {
		t.Fatal("Get returned an empty etag for a present record")
	}
	if out.Schema != Schema || out.App != "harbourmail" {
		t.Fatalf("Put did not stamp schema/app: %+v", out)
	}
	if out.Declared.EnvPrefix != "HARBOURMAIL_SMTP" {
		t.Fatalf("declared did not round-trip: %+v", out.Declared)
	}
}

// The secret must never be in the record. This asserts on the marshalled
// BYTES rather than the struct, because a future field added with the wrong
// json tag would pass a struct-level check and still leak (spec §4).
func TestRecordBytesCarryNoSecret(t *testing.T) {
	rec := &Record{Provisioned: &Provisioned{
		IAMUser: "carlos-mail-bag-harbourmail",
		KeyID:   "AKIAEXAMPLE",
		Active:  true,
	}}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, forbidden := range []string{"secret", "password", "pass"} {
		if containsFold(string(body), forbidden) {
			t.Fatalf("record JSON mentions %q: %s", forbidden, body)
		}
	}
}

func containsFold(haystack, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) &&
		strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}
