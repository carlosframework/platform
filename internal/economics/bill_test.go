package economics

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestManualBillMarshalsWithoutPulledAt: a SourceManual bill never sets
// PulledAt, and encoding/json's omitempty does NOT treat a zero time.Time as
// empty — omitzero does. A manual bill that marshalled a pulled_at key would
// lie: "0001-01-01T00:00:00Z" reads as a real pull that never happened.
func TestManualBillMarshalsWithoutPulledAt(t *testing.T) {
	b := Bill{
		Schema:   1,
		Month:    "2026-08",
		TotalUSD: 42.5,
		Services: map[string]float64{"AmazonEC2": 42.5},
		Source:   SourceManual,
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "pulled_at") {
		t.Fatalf("manual bill marshalled a pulled_at key: %s", raw)
	}
}

// TestBillBasisWireShape: basis is additive. A bill stored before basis
// existed reads as BasisUnstated, an unstated bill marshals with no basis
// key (byte-identical to the old shape), and the two stated bases round-trip.
func TestBillBasisWireShape(t *testing.T) {
	old := `{"schema":1,"month":"2026-10","total_usd":5,"services":{},"source":"costexplorer"}`
	var b Bill
	if err := json.Unmarshal([]byte(old), &b); err != nil {
		t.Fatal(err)
	}
	if b.Basis != BasisUnstated {
		t.Fatalf("old bill basis = %q, want unstated", b.Basis)
	}
	raw, err := json.Marshal(Bill{Schema: 1, Month: "2026-10", TotalUSD: 5, Services: map[string]float64{}, Source: SourceCostExplorer, Basis: BasisUnstated})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"basis"`) {
		t.Fatalf("unstated bill marshalled a basis key: %s", raw)
	}
	if string(raw) != old {
		t.Fatalf("unstated bill wire shape changed:\n got  %s\n want %s", raw, old)
	}
	for _, basis := range []string{BasisAccount, BasisWhole} {
		raw, err := json.Marshal(Bill{Schema: 1, Month: "2026-10", Source: SourceManual, Basis: basis})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"basis":"`+basis+`"`) {
			t.Fatalf("basis %q not on the wire: %s", basis, raw)
		}
		var back Bill
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if back.Basis != basis {
			t.Fatalf("basis round-trip: got %q, want %q", back.Basis, basis)
		}
	}
}
