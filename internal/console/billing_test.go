package console

import (
	"testing"
)

// TestAccountStripeIDs: the two Stripe columns round-trip; an unknown id
// reads back empty without error (the same soft not-found AccountBySqid
// uses — billing code treats "no mapping" as ordinary state, not failure).
func TestAccountStripeIDs(t *testing.T) {
	fx := newConsoleFixture(t)
	c, sub, err := fx.st.AccountStripeIDs(OpsAccountID)
	if err != nil || c != "" || sub != "" {
		t.Fatalf("fresh account = %q/%q/%v, want empty/nil", c, sub, err)
	}
	if err := fx.st.SetAccountStripeIDs(OpsAccountID, "cus_1", "sub_1"); err != nil {
		t.Fatal(err)
	}
	c, sub, err = fx.st.AccountStripeIDs(OpsAccountID)
	if err != nil || c != "cus_1" || sub != "sub_1" {
		t.Fatalf("after set = %q/%q/%v", c, sub, err)
	}
	if c, sub, err := fx.st.AccountStripeIDs(999999); err != nil || c != "" || sub != "" {
		t.Fatalf("unknown id = %q/%q/%v, want empty/nil", c, sub, err)
	}
}
