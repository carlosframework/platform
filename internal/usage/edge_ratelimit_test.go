package usage

import (
	"encoding/json"
	"strings"
	"testing"
)

// The rate-limit counters ride the edge row like the hop counters: summed
// across flushes, and absent from the JSON of a row that has none, so a box
// that limits nothing writes the same day object it wrote before.
func TestAddFlushSumsRateCounters(t *testing.T) {
	var d EdgeDay
	d.AddFlush("09", EdgeFlush{Rows: map[string]EdgeRow{"shop.example.com": {Requests: 3, RateShed: 2, RateCeiling: 1}}})
	d.AddFlush("09", EdgeFlush{Rows: map[string]EdgeRow{"shop.example.com": {Requests: 1, RateShed: 1, RateCeiling: 4}}})
	row := d.Hours["09"]["shop.example.com"]
	if row.Requests != 4 || row.RateShed != 3 || row.RateCeiling != 5 {
		t.Fatalf("row = %+v, want requests 4, rate_shed 3, rate_ceiling 5", row)
	}

	b, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"rate_shed":3`) || !strings.Contains(string(b), `"rate_ceiling":5`) {
		t.Fatalf("json = %s, want rate_shed and rate_ceiling", b)
	}
	b, err = json.Marshal(EdgeRow{Requests: 1})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "rate_") {
		t.Fatalf("json = %s, want no rate fields on a row that has none", b)
	}
}

// A host that changes hands within an hour starts its refusal counts afresh
// under the new owner: they are readable by the row's owner, and the last
// owner's are not the new one's to see. Requests, bytes and the hop subset
// fold exactly as before, whoever owns the row.
func TestAddFlushOwnerChangeResetsRateCounters(t *testing.T) {
	var d EdgeDay
	d.AddFlush("09", EdgeFlush{Rows: map[string]EdgeRow{"shop.example.com": {
		Account: "bac", App: "shop", Requests: 10, BytesOut: 100, HopRequests: 4, HopBytesOut: 40, RateShed: 3, RateCeiling: 2,
	}}})
	d.AddFlush("09", EdgeFlush{Rows: map[string]EdgeRow{"shop.example.com": {
		Account: "bab", App: "shop", Requests: 1, BytesOut: 5, HopRequests: 1, HopBytesOut: 5, RateShed: 1,
	}}})
	want := EdgeRow{Account: "bab", App: "shop", Requests: 11, BytesOut: 105, HopRequests: 5, HopBytesOut: 45, RateShed: 1}
	if got := d.Hours["09"]["shop.example.com"]; got != want {
		t.Fatalf("after an account change = %+v, want %+v", got, want)
	}

	// Another app under the same account is another owner too.
	d.AddFlush("09", EdgeFlush{Rows: map[string]EdgeRow{"shop.example.com": {Account: "bab", App: "other", Requests: 1, RateCeiling: 7}}})
	want = EdgeRow{Account: "bab", App: "other", Requests: 12, BytesOut: 105, HopRequests: 5, HopBytesOut: 45, RateCeiling: 7}
	if got := d.Hours["09"]["shop.example.com"]; got != want {
		t.Fatalf("after an app change = %+v, want %+v", got, want)
	}

	// The same owner keeps summing.
	d.AddFlush("09", EdgeFlush{Rows: map[string]EdgeRow{"shop.example.com": {Account: "bab", App: "other", RateShed: 2, RateCeiling: 1}}})
	if got := d.Hours["09"]["shop.example.com"]; got.RateShed != 2 || got.RateCeiling != 8 {
		t.Fatalf("same owner = %+v, want rate_shed 2, rate_ceiling 8", got)
	}
}
