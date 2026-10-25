package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
)

// epText returns one row of the edge protection copy record, its line
// breaks decoded and its placeholders filled, so the expected output of
// printExplain is built from the record rather than retyped here.
func epText(t *testing.T, id string, fill ...string) string {
	t.Helper()
	for _, r := range mustParseEdgeProtectRecord(t) {
		if r.ID == id {
			return strings.NewReplacer(fill...).Replace(strings.ReplaceAll(r.Text, `\n`, "\n"))
		}
	}
	t.Fatalf("copy record has no row %s", id)
	return ""
}

const explainTestCode = "abcdefghijklmnopqrstuvwxyz0123456789abcd"

func explainResponse() apiEdgeRefResponse {
	return apiEdgeRefResponse{
		Code:         explainTestCode,
		Verified:     true,
		Sealed:       true,
		At:           time.Date(2026, 10, 25, 14, 7, 31, 0, time.FixedZone("x", 3600)),
		Tier:         "hard",
		Rule:         "hard.secrets.env",
		Group:        "secrets",
		RuleHash:     "0a1b2c3d",
		RecordStatus: "found",
		Record: &applog.Record{
			Host:   "shop.example.com",
			Fields: map[string]string{"method": "GET", "path": "/.env", "status": "404"},
		},
	}
}

func explainOutput(res apiEdgeRefResponse) string {
	var out bytes.Buffer
	printExplain(&out, res)
	return out.String()
}

// The header names the code, the time in UTC and the tier. The response's
// time is 14:07 at +01:00, so the line must say 13:07.
func explainHeader(t *testing.T) string {
	return epText(t, "EP-8", "<code>", explainTestCode, "<time>", "2026-10-25 13:07 UTC", "<tier>", "hard") + "\n"
}

func explainRuleLine(t *testing.T) string {
	return epText(t, "EP-13", "<rule>", "hard.secrets.env") + "\n"
}

func explainRequestLine(t *testing.T) string {
	return epText(t, "EP-9", "<method>", "GET", "<path>", "/.env", "<host>", "shop.example.com", "<status>", "404") + "\n"
}

func TestPrintExplainVerifiedFound(t *testing.T) {
	want := explainHeader(t) + epText(t, "EP-4") + "\n" + explainRuleLine(t) + explainRequestLine(t)
	if got := explainOutput(explainResponse()); got != want {
		t.Fatalf("output:\n%s\nwant:\n%s", got, want)
	}
}

func TestPrintExplainSealedUnverified(t *testing.T) {
	res := explainResponse()
	res.Verified = false
	want := explainHeader(t) + epText(t, "EP-5") + "\n" + explainRuleLine(t) + explainRequestLine(t)
	if got := explainOutput(res); got != want {
		t.Fatalf("output:\n%s\nwant:\n%s", got, want)
	}
}

func TestPrintExplainUnsealed(t *testing.T) {
	res := explainResponse()
	res.Verified, res.Sealed = false, false
	want := explainHeader(t) + epText(t, "EP-6") + "\n" + explainRuleLine(t) + explainRequestLine(t)
	if got := explainOutput(res); got != want {
		t.Fatalf("output:\n%s\nwant:\n%s", got, want)
	}
}

func TestPrintExplainUnknownRule(t *testing.T) {
	res := explainResponse()
	res.Rule, res.Group = "", ""
	want := explainHeader(t) + epText(t, "EP-4") + "\n" +
		epText(t, "EP-7", "<hash>", "0a1b2c3d") + "\n" + explainRequestLine(t)
	if got := explainOutput(res); got != want {
		t.Fatalf("output:\n%s\nwant:\n%s", got, want)
	}
}

func TestPrintExplainAbsent(t *testing.T) {
	res := explainResponse()
	res.RecordStatus, res.Record = "absent", nil
	want := explainHeader(t) + epText(t, "EP-4") + "\n" + explainRuleLine(t) + epText(t, "EP-10") + "\n"
	if got := explainOutput(res); got != want {
		t.Fatalf("output:\n%s\nwant:\n%s", got, want)
	}
}

func TestPrintExplainUnavailable(t *testing.T) {
	res := explainResponse()
	res.RecordStatus, res.Record = "unavailable", nil
	want := explainHeader(t) + epText(t, "EP-4") + "\n" + explainRuleLine(t) + epText(t, "EP-11") + "\n"
	if got := explainOutput(res); got != want {
		t.Fatalf("output:\n%s\nwant:\n%s", got, want)
	}
}

// A console that says "found" without a record must not make a request
// line out of empty fields.
func TestPrintExplainFoundWithoutRecord(t *testing.T) {
	res := explainResponse()
	res.Record = nil
	if got := explainOutput(res); !strings.HasSuffix(got, epText(t, "EP-10")+"\n") {
		t.Fatalf("output:\n%s", got)
	}
}

// The usage text is EP-2.
func TestExplainUsageIsTheRecordsText(t *testing.T) {
	if got, want := strings.TrimRight(explainUsage, "\n"), epText(t, "EP-2"); got != want {
		t.Fatalf("usage:\n%s\nwant:\n%s", got, want)
	}
}

func TestExplainNotFoundText(t *testing.T) {
	if got, want := explainNotFound, epText(t, "EP-12"); got != want {
		t.Fatalf("not found = %q, want %q", got, want)
	}
}

func TestExplainPathEscapesTheCode(t *testing.T) {
	got := explainPath(apiAcct{Seg: "acct"}, "shop", "a/b c")
	if want := "/api/cli/apps/acct/shop/edge-refs/a%2Fb%20c"; got != want {
		t.Fatalf("path = %q, want %q", got, want)
	}
}
