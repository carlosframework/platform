package economics

import "testing"

func TestKeys(t *testing.T) {
	if got := ScenarioKey("launch-pricing"); got != "economics/scenarios/launch-pricing.json" {
		t.Fatalf("ScenarioKey = %q", got)
	}
	if got := BillKey("2026-08"); got != "economics/bills/2026-08.json" {
		t.Fatalf("BillKey = %q", got)
	}
	if ActiveKey != "economics/active.json" {
		t.Fatalf("ActiveKey = %q", ActiveKey)
	}
}

func TestDefaultScenarioValidates(t *testing.T) {
	sc := DefaultScenario()
	if err := sc.Validate(); err != nil {
		t.Fatalf("default scenario invalid: %v", err)
	}
	if sc.Mode != "cost-plus" || sc.Margin != 0.8 {
		t.Fatalf("default = mode %q margin %v", sc.Mode, sc.Margin)
	}
	if _, ok := sc.RateCard.Boxes[""]; !ok {
		t.Fatal("default rate card must carry a \"\" default box spec")
	}
}

func TestValidateRejects(t *testing.T) {
	cases := []func(*Scenario){
		func(s *Scenario) { s.Margin = 1.0 }, // price would be infinite
		func(s *Scenario) { s.Margin = -0.1 },
		func(s *Scenario) { s.Mode = "surge" },
		func(s *Scenario) { s.Allocation.Policy = "vibes" },
		func(s *Scenario) { s.Allocation.Policy = "blend"; s.Allocation.CPUWeight = 1.5 },
		func(s *Scenario) { s.Name = "Bad Name!" },
		func(s *Scenario) { s.RateCard.Boxes = nil },
	}
	for i, mutate := range cases {
		sc := DefaultScenario()
		sc.Name = "test"
		mutate(&sc)
		if err := sc.Validate(); err == nil {
			t.Fatalf("case %d: mutation validated", i)
		}
	}
}

func TestValidScenarioName(t *testing.T) {
	for name, want := range map[string]bool{
		"launch-pricing": true, "v2": true, "": false, "UP": false,
		"has space": false, "-lead": false, "trail-": false,
		"waaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaay-too-long": false,
	} {
		if got := ValidScenarioName(name); got != want {
			t.Fatalf("ValidScenarioName(%q) = %v", name, got)
		}
	}
}
