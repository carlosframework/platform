package console

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"
)

// gateBreak is one way checkGateInvariant makes the inputs incomplete: the
// input it breaks, how, and the currency it removes (rates only).
type gateBreak struct {
	name     string
	input    moneyInput
	currency string // "": the whole input is broken
	apply    func(in *moneyInputs)
}

// gateBreaks are the inputs checkGateInvariant breaks, one at a time: each
// input in moneyInputOrder, then the usd rate alone.
func gateBreaks() []gateBreak {
	return []gateBreak{
		{name: "facts", input: inFacts, apply: func(in *moneyInputs) { in.StaleFacts = 1 }},
		{name: "payments", input: inPayments, apply: func(in *moneyInputs) { in.Reconciled = in.Now.Add(-3 * time.Hour) }},
		{name: "rates", input: inRates, apply: func(in *moneyInputs) { in.Rates.FetchedAt = in.Now.Add(-27 * time.Hour) }},
		{name: "amounts", input: inAmounts, apply: func(in *moneyInputs) { in.Unknown = 1 }},
		{name: "economics", input: inEconomics, apply: func(in *moneyInputs) { in.EconomicsComplete = false }},
		{name: "platform", input: inPlatform, apply: func(in *moneyInputs) {
			ok := map[string]bool{}
			for m := range in.PlatformOK {
				ok[m] = false
			}
			in.PlatformOK = ok
		}},
		{name: "usd rate", input: inRates, currency: "usd", apply: func(in *moneyInputs) {
			r := maps.Clone(in.Rates.PerEUR)
			delete(r, "usd")
			in.Rates.PerEUR = r
		}},
	}
}

// moneyWhyOf is the reason moneyReady gives for an input.
func moneyWhyOf(in moneyInput) string {
	switch in {
	case inFacts:
		return moneyWhyFacts
	case inPayments:
		return moneyWhyPayments
	case inRates:
		return moneyWhyRates
	case inAmounts:
		return moneyWhyAmounts
	case inEconomics:
		return moneyWhyEconomics
	case inPlatform:
		return moneyWhyPlatform
	}
	return fmt.Sprintf("input %d", in)
}

// checkGateInvariant is the gate's invariant over a page's figures: build
// with good shows every figure; with one input made incomplete, exactly
// the figures that declare it are refused, each with that input's reason.
// good must be complete in every input (PlatformOK true for every month a
// figure names; a usd rate).
func checkGateInvariant(t *testing.T, good moneyInputs, build func(in moneyInputs) []moneyFigure) {
	t.Helper()
	checkGateInvariantTB(t, good, build)
}

// checkGateInvariantTB is checkGateInvariant on any testing.TB, so the
// helper itself can be tested against a recorder. It reports with Errorf
// only.
func checkGateInvariantTB(t testing.TB, good moneyInputs, build func(in moneyInputs) []moneyFigure) {
	t.Helper()
	base := build(good)
	if len(base) == 0 {
		t.Errorf("gate invariant: the build shows no figures")
		return
	}
	for _, f := range base {
		if !f.Shown {
			t.Errorf("gate invariant: with every input complete, %s is refused (%q)", f.Name, f.Why)
		}
	}
	for _, b := range gateBreaks() {
		in := good
		in.Rates.PerEUR = maps.Clone(good.Rates.PerEUR)
		in.PlatformOK = maps.Clone(good.PlatformOK)
		b.apply(&in)
		got := map[string]moneyFigure{}
		for _, f := range build(in) {
			got[f.Name] = f
		}
		for _, want := range base {
			f, ok := got[want.Name]
			if !ok {
				t.Errorf("gate invariant: %s broken: %s is missing", b.name, want.Name)
				continue
			}
			declares := want.Use.Inputs&b.input != 0
			if b.currency != "" {
				declares = declares && slices.Contains(want.Use.Currencies, b.currency)
			}
			switch {
			case declares && f.Shown:
				t.Errorf("gate invariant: %s broken: %s declares it and is shown", b.name, want.Name)
			case !declares && !f.Shown:
				t.Errorf("gate invariant: %s broken: %s does not declare it and is refused (%q)", b.name, want.Name, f.Why)
			case declares && f.Why != moneyWhyOf(b.input):
				t.Errorf("gate invariant: %s broken: %s refused for %q, want %q", b.name, want.Name, f.Why, moneyWhyOf(b.input))
			}
		}
	}
}

// goodMoneyInputs is complete in every input, for October's platform cost.
func goodMoneyInputs(now time.Time) moneyInputs {
	return moneyInputs{
		Now:               now,
		Rates:             eurRates{Day: "2026-11-06", FetchedAt: now.Add(-time.Hour), PerEUR: map[string]float64{"usd": 1.12, "gbp": 0.87}},
		Reconciled:        now.Add(-30 * time.Minute),
		EconomicsComplete: true,
		PlatformOK:        map[string]bool{"2026-10": true},
	}
}

func TestMoneyReady(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	uses := map[string]moneyUse{
		"facts":     {Inputs: inFacts},
		"payments":  {Inputs: inPayments},
		"rates usd": {Inputs: inRates, Currencies: []string{"usd"}},
		"amounts":   {Inputs: inAmounts},
		"economics": {Inputs: inEconomics},
		"platform":  {Inputs: inPlatform, Month: "2026-10"},
		"arr":       {Inputs: inFacts | inPayments | inAmounts | inRates, Currencies: []string{"eur", "usd"}},
		"arr eur":   {Inputs: inFacts | inPayments | inAmounts, Currencies: []string{"eur"}},
		"margin":    {Inputs: inFacts | inPayments | inRates | inEconomics | inPlatform, Currencies: []string{"usd"}, Month: "2026-10"},
		"nothing":   {},
	}
	for name, u := range uses {
		if ok, why := moneyReady(goodMoneyInputs(now), u); !ok || why != "" {
			t.Errorf("%s with every input complete: %v, %q", name, ok, why)
		}
	}
	// Each input broken alone refuses exactly the uses declaring it.
	for _, b := range gateBreaks() {
		in := goodMoneyInputs(now)
		b.apply(&in)
		for name, u := range uses {
			declares := u.Inputs&b.input != 0
			if b.currency != "" {
				declares = declares && slices.Contains(u.Currencies, b.currency)
			}
			ok, why := moneyReady(in, u)
			if ok == declares {
				t.Errorf("%s broken, %s: ok %v, want %v", b.name, name, ok, !declares)
			}
			if !ok && why != moneyWhyOf(b.input) {
				t.Errorf("%s broken, %s: why %q, want %q", b.name, name, why, moneyWhyOf(b.input))
			}
		}
	}

	cases := []struct {
		name   string
		break_ func(in *moneyInputs)
		use    moneyUse
		ok     bool
		why    string
	}{
		{"never reconciled", func(in *moneyInputs) { in.Reconciled = time.Time{} }, moneyUse{Inputs: inPayments}, false, moneyWhyPayments},
		{"reconciled just inside", func(in *moneyInputs) { in.Reconciled = now.Add(-billingReconcileMaxAge + time.Second) }, moneyUse{Inputs: inPayments}, true, ""},
		{"reconciled exactly max age ago", func(in *moneyInputs) { in.Reconciled = now.Add(-billingReconcileMaxAge) }, moneyUse{Inputs: inPayments}, false, moneyWhyPayments},
		{"rates never fetched", func(in *moneyInputs) { in.Rates = eurRates{} }, moneyUse{Inputs: inRates, Currencies: []string{"usd"}}, false, moneyWhyRates},
		{"rates fetched 25 h ago", func(in *moneyInputs) { in.Rates.FetchedAt = now.Add(-25 * time.Hour) }, moneyUse{Inputs: inRates, Currencies: []string{"usd"}}, true, ""},
		{"gbp declared, no gbp rate", func(in *moneyInputs) { delete(in.Rates.PerEUR, "gbp") }, moneyUse{Inputs: inRates, Currencies: []string{"usd", "gbp"}}, false, moneyWhyRates},
		{"chf declared, never published", nil, moneyUse{Inputs: inRates, Currencies: []string{"chf"}}, false, moneyWhyRates},
		{"eur only, stale rates", func(in *moneyInputs) { in.Rates.FetchedAt = now.Add(-72 * time.Hour) }, moneyUse{Inputs: inFacts | ratesUse("eur"), Currencies: []string{"eur"}}, true, ""},
		{"eur only, no rates at all", func(in *moneyInputs) { in.Rates = eurRates{} }, moneyUse{Inputs: inPayments | ratesUse("eur", "eur"), Currencies: []string{"eur"}}, true, ""},
		{"platform reads the use's month", nil, moneyUse{Inputs: inPlatform, Month: "2026-11"}, false, moneyWhyPlatform},
		{"platform nil map", func(in *moneyInputs) { in.PlatformOK = nil }, moneyUse{Inputs: inPlatform, Month: "2026-10"}, false, moneyWhyPlatform},
		{"two broken: first in order", func(in *moneyInputs) {
			in.Unknown = 1
			in.Reconciled = time.Time{}
		}, moneyUse{Inputs: inAmounts | inPayments}, false, moneyWhyPayments},
		{"two broken: facts before everything", func(in *moneyInputs) {
			in.EconomicsComplete = false
			in.StaleFacts = 2
		}, moneyUse{Inputs: inEconomics | inFacts}, false, moneyWhyFacts},
		{"broken input not declared", func(in *moneyInputs) { in.StaleFacts = 3 }, moneyUse{Inputs: inPayments}, true, ""},
	}
	for _, c := range cases {
		in := goodMoneyInputs(now)
		if c.break_ != nil {
			c.break_(&in)
		}
		ok, why := moneyReady(in, c.use)
		if ok != c.ok || why != c.why {
			t.Errorf("%s: %v, %q; want %v, %q", c.name, ok, why, c.ok, c.why)
		}
	}
}

func TestRatesUse(t *testing.T) {
	if got := ratesUse(); got != 0 {
		t.Errorf("no currencies: %v", got)
	}
	if got := ratesUse("eur", "eur"); got != 0 {
		t.Errorf("eur only: %v", got)
	}
	if got := ratesUse("eur", "usd"); got != inRates {
		t.Errorf("eur and usd: %v", got)
	}
}

// tbRecorder is a testing.TB that records Errorf instead of failing.
type tbRecorder struct {
	testing.TB
	errs []string
}

func (r *tbRecorder) Helper() {}
func (r *tbRecorder) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func TestCheckGateInvariantCatchesOverDeclared(t *testing.T) {
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	good := goodMoneyInputs(now)
	figure := func(name string, declared moneyUse, checked moneyUse, in moneyInputs) moneyFigure {
		ok, why := moneyReady(in, checked)
		return moneyFigure{Name: name, Use: declared, Shown: ok, Why: why}
	}
	arr := moneyUse{Inputs: inFacts | inPayments | inAmounts | inRates, Currencies: []string{"usd"}}
	margin := moneyUse{Inputs: inFacts | inEconomics | inPlatform, Month: "2026-10"}

	// Honest: each figure is checked on what it declares.
	honest := func(in moneyInputs) []moneyFigure {
		return []moneyFigure{figure("arr", arr, arr, in), figure("margin", margin, margin, in)}
	}
	rec := &tbRecorder{TB: t}
	checkGateInvariantTB(rec, good, honest)
	if len(rec.errs) != 0 {
		t.Fatalf("honest build failed the helper: %v", rec.errs)
	}

	// Over-checked: refused on payments, which it does not declare.
	over := func(in moneyInputs) []moneyFigure {
		checked := margin
		checked.Inputs |= inPayments
		return []moneyFigure{figure("arr", arr, arr, in), figure("margin", margin, checked, in)}
	}
	rec = &tbRecorder{TB: t}
	checkGateInvariantTB(rec, good, over)
	if len(rec.errs) == 0 {
		t.Fatal("a figure refused on an undeclared input passed the helper")
	}

	// Under-checked: declares economics but is shown without it.
	under := func(in moneyInputs) []moneyFigure {
		checked := margin
		checked.Inputs &^= inEconomics
		return []moneyFigure{figure("arr", arr, arr, in), figure("margin", margin, checked, in)}
	}
	rec = &tbRecorder{TB: t}
	checkGateInvariantTB(rec, good, under)
	if len(rec.errs) == 0 {
		t.Fatal("a figure shown despite a declared broken input passed the helper")
	}

	// A wrong reason fails it too.
	wrongWhy := func(in moneyInputs) []moneyFigure {
		f := figure("arr", arr, arr, in)
		if !f.Shown {
			f.Why = moneyWhyEconomics
		}
		return []moneyFigure{f}
	}
	rec = &tbRecorder{TB: t}
	checkGateInvariantTB(rec, good, wrongWhy)
	if len(rec.errs) == 0 {
		t.Fatal("a refusal with the wrong reason passed the helper")
	}

	// And the real helper passes the honest build.
	checkGateInvariant(t, good, honest)
}
