package console

import (
	"context"
	"testing"

	"github.com/carlosframework/platform/internal/economics"
)

// TestCarlosPlatformCostBasis: the one figure Billing shows as CARLOS
// platform cost exists only when the effective basis of the stored bill is
// "account". Every other case hides the figure and says why.
func TestCarlosPlatformCostBasis(t *testing.T) {
	const month = "2026-08"
	account := CostScope{AccountCarlosOnly: true}
	bill := func(basis, source string) economics.Bill {
		return economics.Bill{
			Schema: 1, Month: month, TotalUSD: 100,
			Services: map[string]float64{"AmazonEC2": 90, "Tax": 10},
			Source:   source, Basis: basis,
		}
	}
	ce := economics.SourceCostExplorer
	for _, tc := range []struct {
		name      string
		raw       []byte          // stored bytes, when set
		stored    *economics.Bill // stored bill, when set
		scope     CostScope
		wantUSD   float64
		wantBasis string
		wantOK    bool
	}{
		{name: "no object", scope: account, wantBasis: costBasisMissing},
		{name: "unparseable", raw: []byte(`{"schema":1,"month":`), scope: account, wantBasis: costBasisMissing},
		{name: "unstated bill zero scope", stored: ptrBill(bill("", ce)), wantBasis: economics.BasisUnstated},
		{name: "whole bill account scope", stored: ptrBill(bill("whole", ce)), scope: account, wantBasis: economics.BasisWhole},
		{name: "unstated bill account scope", stored: ptrBill(bill("", ce)), scope: account, wantUSD: 90, wantBasis: economics.BasisAccount, wantOK: true},
		{name: "account bill zero scope", stored: ptrBill(bill("account", ce)), wantUSD: 90, wantBasis: economics.BasisAccount, wantOK: true},
		{name: "tagged bill account scope", stored: ptrBill(bill("tagged", ce)), scope: account, wantBasis: economics.BasisWhole},
		{name: "bogus bill account scope", stored: ptrBill(bill("bogus", ce)), scope: account, wantBasis: economics.BasisWhole},
		{name: "manual unstated bill account scope", stored: ptrBill(bill("", economics.SourceManual)), scope: account, wantUSD: 90, wantBasis: economics.BasisAccount, wantOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newConsoleFixture(t)
			fx.srv.cfg.CostScope = tc.scope
			switch {
			case tc.raw != nil:
				if _, err := fx.rel.Put(context.Background(), economics.BillKey(month), tc.raw, ""); err != nil {
					t.Fatal(err)
				}
			case tc.stored != nil:
				putStoreJSON(t, fx.rel, economics.BillKey(month), *tc.stored)
			}
			usd, basis, ok := fx.srv.carlosPlatformCostUSD(context.Background(), month)
			if usd != tc.wantUSD || basis != tc.wantBasis || ok != tc.wantOK {
				t.Fatalf("carlosPlatformCostUSD = (%v, %q, %v), want (%v, %q, %v)",
					usd, basis, ok, tc.wantUSD, tc.wantBasis, tc.wantOK)
			}
		})
	}
}

func ptrBill(b economics.Bill) *economics.Bill { return &b }

// TestCostBasisLabelAndHint pins the approved copy (C1-C4, C7) byte for byte.
func TestCostBasisLabelAndHint(t *testing.T) {
	const (
		c1 = "AWS, whole account: CARLOS only"
		c2 = "AWS, whole account: not only CARLOS"
		c3 = "This bill covers the whole AWS account, which may hold more than CARLOS. If the account runs only CARLOS, set CONSOLE_COST_ACCOUNT_CARLOS_ONLY=true on the console."
		c4 = "No AWS bill on file for 2026-11 yet."
		c7 = "This bill was entered as covering the whole AWS account, CARLOS and other things, so it does not count as CARLOS cost."
	)
	for _, tc := range []struct{ basis, want string }{
		{economics.BasisAccount, c1},
		{economics.BasisUnstated, c2},
		{economics.BasisWhole, c2},
		{costBasisMissing, c2},
	} {
		if got := costBasisLabel(tc.basis, "flagship"); got != tc.want {
			t.Errorf("costBasisLabel(%q) = %q, want %q", tc.basis, got, tc.want)
		}
	}
	for _, scope := range []CostScope{{}, {AccountCarlosOnly: true}} {
		for _, tc := range []struct{ basis, want string }{
			{economics.BasisUnstated, c3},
			{economics.BasisWhole, c7},
			{costBasisMissing, c4},
			{economics.BasisAccount, ""},
		} {
			if got := costBasisHint(scope, tc.basis, "2026-11"); got != tc.want {
				t.Errorf("costBasisHint(%+v, %q) = %q, want %q", scope, tc.basis, got, tc.want)
			}
		}
	}
	if billTaxService != "Tax" {
		t.Errorf("billTaxService = %q, want Tax", billTaxService)
	}
}
