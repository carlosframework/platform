package appconfig

import "testing"

// #1981: config delivery plans no restart of a unit in the instance
// templates' namespace; such units start only when instance control
// marked them.
func TestDeliverableUnitNameRefusesReservedNames(t *testing.T) {
	if err := DeliverableUnitName("carlos-instance-control.service"); err == nil {
		t.Fatal("carlos-instance-control.service accepted for config delivery")
	}
	if err := DeliverableUnitName("console.service"); err != nil {
		t.Fatalf("console.service refused: %v", err)
	}
}
