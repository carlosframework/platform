package hostbox

import "testing"

func TestPlan11RecoveryCannotSettleAnUnobservedUnit(t *testing.T) {
	j, r := roleLaunchFixture(t)
	if err := j.IntendUnit(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if err := j.SettleRecovered(t.Context(), r.Target); err == nil {
		t.Fatal("recovery bypassed root's unit observation")
	}
}
