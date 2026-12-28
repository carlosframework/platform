package metrics

import (
	"reflect"
	"testing"
	"time"
)

func TestEvaluateCrashCopies(t *testing.T) {
	r, t0 := DefaultRules(), time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	shop, blog := RuleFor(CrashCopyRule, "shop.example.com"), RuleFor(CrashCopyRule, "blog.example.com")
	st := AlertState{V: 1, Box: "b"}
	for i, step := range []struct {
		copies map[string]int
		want   []Event
		rules  int
	}{
		{nil, nil, 0},
		{map[string]int{}, nil, 0},
		{map[string]int{"shop.example.com": 1}, []Event{{Rule: shop, Firing: true, Value: 1, Box: "b"}}, 1},
		{map[string]int{"shop.example.com": 1}, nil, 1},
		{nil, nil, 1}, // no reading holds the rule
		{map[string]int{"shop.example.com": 2, "blog.example.com": 1},
			[]Event{{Rule: blog, Firing: true, Value: 1, Box: "b"}, {Rule: shop, Firing: true, Value: 2, Box: "b"}}, 2},
		{map[string]int{"blog.example.com": 1}, []Event{{Rule: shop, Box: "b"}}, 2},
		{map[string]int{"blog.example.com": 1}, nil, 1}, // the quiet key goes a tick later
	} {
		var ev []Event
		st, ev = Evaluate(r, st, Observation{At: t0.Add(time.Duration(i) * time.Minute), CrashCopies: step.copies})
		if !reflect.DeepEqual(ev, step.want) || len(st.Rules) != step.rules {
			t.Fatalf("step %d: events %+v, rules %+v; want %+v and %d rules", i, ev, st.Rules, step.want, step.rules)
		}
	}
	if rs := st.Rules[blog]; !rs.Firing || !rs.FiredAt.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("the standing rule: %+v", rs)
	}
}
