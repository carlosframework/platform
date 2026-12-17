package hostenv

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestAppsDomainAllowedEveryDoor: a group member may carry the
// deployment's apps domain (#1091), from the shared scope, through every
// door that builds or checks a host.env.
func TestAppsDomainAllowedEveryDoor(t *testing.T) {
	const v = "apps.example.test"
	env := today()
	env[appsDomainKey] = v
	shared, regional := Split(env)
	if shared[appsDomainKey] != v {
		t.Fatalf("Split put the apps domain in the region's scope: %v", regional)
	}
	got, err := Assemble(shared, regional)
	if err != nil || got[appsDomainKey] != v {
		t.Fatalf("Assemble: %q, %v", got[appsDomainKey], err)
	}
	p := &fakeParams{vals: map[string]string{}}
	s, err := Seed(t.Context(), p, "shop", "ie", env)
	if err != nil {
		t.Fatal(err)
	}
	if s.Shared != 6 || s.Regional != 7 || p.vals["/carlos/shop/shared/"+appsDomainKey] != v || p.vals["/carlos/shop/ie/"+appsDomainKey] != "" {
		t.Fatalf("seeded %+v, %v", s, p.vals)
	}
	body, err := Fetch(t.Context(), p, "shop", "ie")
	if err != nil {
		t.Fatal(err)
	}
	if back, err := Parse(body); err != nil || back[appsDomainKey] != v {
		t.Fatalf("round trip gave %q, %v", back[appsDomainKey], err)
	}
	gc, genv := groupEnvFixture()
	gotGroup, err := AssembleGroup(map[string]string{appsDomainKey: v}, genv, gc, "queue")
	if err != nil || gotGroup[appsDomainKey] != v {
		t.Fatalf("AssembleGroup: %q, %v", gotGroup[appsDomainKey], err)
	}
}

// TestAppsDomainRefusedEveryDoor: a value the edge could misread never
// reaches a box. The refusal names the variable, never the value, and a
// refused seed writes nothing.
func TestAppsDomainRefusedEveryDoor(t *testing.T) {
	label63 := strings.Repeat("a", 63)
	// 253 bytes exactly: three 63-byte labels, one 56-byte label, ".test".
	at253 := label63 + "." + label63 + "." + label63 + "." + strings.Repeat("b", 56) + ".test"
	if len(at253) != 253 {
		t.Fatalf("fixture is %d bytes", len(at253))
	}
	// 254 bytes, every label legal: only the total-length rule refuses it.
	legal254 := label63 + "." + label63 + "." + label63 + "." + strings.Repeat("b", 57) + ".test"
	if len(legal254) != 254 {
		t.Fatalf("fixture is %d bytes", len(legal254))
	}
	for _, c := range []struct {
		value   string
		valid   bool
		present bool // set even when empty
	}{
		{"", true, false}, {"", true, true}, {"apps.example.test", true, false}, {label63 + ".test", true, false}, {at253, true, false},
		{legal254, false, false},
		{"x-1.example.test", true, false},
		{"Apps.example.test", false, false}, {"apps.example.test.", false, false}, {"example", false, false},
		{"-a.example.test", false, false}, {"a-.example.test", false, false}, {"a..example.test", false, false},
		{"a b.test", false, false}, {" apps.example.test", false, false}, {".example.test", false, false},
		{strings.Repeat("a", 64) + ".test", false, false}, {"c" + at253, false, false},
		{"*.example.test", false, false}, {"a_b.example.test", false, false},
		{"10.0", false, false}, {"192.0.2.1", false, false}, {"apps.123", false, false}, {"apps.example.1test", true, false},
	} {
		t.Run(fmt.Sprintf("%.20q", c.value), func(t *testing.T) {
			refused := func(what string, err error) {
				t.Helper()
				if c.valid && err != nil {
					t.Fatalf("%s %q: %v", what, c.value, err)
				}
				if !c.valid && (!errors.Is(err, ErrValue) || !strings.Contains(err.Error(), appsDomainKey) || (len(c.value) > 3 && strings.Contains(err.Error(), c.value))) {
					t.Fatalf("%s %q: %v, want ErrValue naming %s only", what, c.value, err, appsDomainKey)
				}
			}
			env := today()
			if c.value != "" || c.present {
				env[appsDomainKey] = c.value
			}
			shared, regional := Split(env)
			_, err := Assemble(shared, regional)
			refused("Assemble", err)
			p := &fakeParams{vals: map[string]string{}}
			_, err = Seed(t.Context(), p, "shop", "ie", env)
			refused("Seed", err)
			if !c.valid && (len(p.vals) != 0 || len(p.sets) != 0) {
				t.Fatalf("a refused seed wrote %v", p.vals)
			}
			gc, genv := groupEnvFixture()
			gshared := map[string]string{}
			if c.value != "" || c.present {
				gshared[appsDomainKey] = c.value
			}
			_, err = AssembleGroup(gshared, genv, gc, "queue")
			refused("AssembleGroup", err)
		})
	}
}

// TestSeedEmptyAppsDomainWritesNoParameter: D1 accepts a present-empty
// apps domain, but SSM cannot hold an empty SecureString. A fresh region
// seeds every other key and leaves the apps-domain parameter absent; an
// existing different shared value is still a conflict.
func TestSeedEmptyAppsDomainWritesNoParameter(t *testing.T) {
	env := today()
	env[appsDomainKey] = ""
	p := &fakeParams{vals: map[string]string{}, refuseEmpty: true}
	s, err := Seed(t.Context(), p, "shop", "ie", env)
	if err != nil {
		t.Fatalf("seed with an empty apps domain: %v", err)
	}
	if _, ok := p.vals["/carlos/shop/shared/"+appsDomainKey]; ok {
		t.Fatalf("an empty apps domain was written: %v", p.vals)
	}
	if s.Shared != 5 || s.Regional != 7 {
		t.Fatalf("seeded %+v, want 5 shared and 7 regional", s)
	}
	body, err := Fetch(t.Context(), p, "shop", "ie")
	if err != nil {
		t.Fatal(err)
	}
	if back, err := Parse(body); err != nil || back[appsDomainKey] != "" {
		t.Fatalf("round trip gave %q, %v", back[appsDomainKey], err)
	}

	p = &fakeParams{vals: map[string]string{"/carlos/shop/shared/" + appsDomainKey: "apps.example.test"}, refuseEmpty: true}
	if _, err := Seed(t.Context(), p, "shop", "ie", env); !errors.Is(err, ErrConflict) {
		t.Fatalf("empty over an existing apps domain: %v, want ErrConflict", err)
	}
}

// TestAssembleGroupAppsDomainBothScopesConflicts: one scope per key.
func TestAssembleGroupAppsDomainBothScopesConflicts(t *testing.T) {
	gc, genv := groupEnvFixture()
	genv[appsDomainKey] = "apps.example.test"
	_, err := AssembleGroup(map[string]string{appsDomainKey: "apps.example.test"}, genv, gc, "queue")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("got %v, want ErrConflict", err)
	}
}
