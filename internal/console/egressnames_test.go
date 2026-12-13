package console

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
)

// Through the door (#1732): a name is split from the addresses into the
// policy's egress_names, held to EgressNamesFloor on every fresh box, and
// counted with the addresses toward the 8-entry limit. A list with no new
// name is never held up by the floor, and the audit names the names.
func TestPolicyDoorNamesNeedTheFloorOnEveryBox(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-names-floor")
	fx.srv.egressAddrs.lookup = fakeNameLookup(map[string][]string{"red.abc.euw1.cache.amazonaws.com": {"10.0.3.17"}})
	now := time.Now()
	putEdgesAddrs(t, fx.rel, "annie", []string{"10.0.1.5"})
	setBoxRelease(t, fx.rel, "annie", "v0.59.0", now)
	putEdgesAddrs(t, fx.rel, "betty", []string{"10.0.1.6"})
	setBoxRelease(t, fx.rel, "betty", "v0.58.0", now)

	st, _, out := fx.put(t, "shop", `{"egress_allow":["10.0.40.96","Red.ABC.euw1.cache.amazonaws.com."]}`, policyCreate)
	if want := "box betty reports v0.58.0. allowing a name needs v0.59.0 or later on every box. addresses and ranges are unaffected"; st != http.StatusConflict || errorOf(t, out) != want {
		t.Fatalf("a name with betty on v0.58.0 = %d %s, want 409 %q", st, out, want)
	}
	fx.noObject(t, "shop")
	addrOnly := fx.mustPut(t, "shop", `{"egress_allow":["10.0.40.96"]}`, policyCreate)

	setBoxRelease(t, fx.rel, "betty", "v0.59.0", now)
	named := fx.mustPut(t, "shop", `{"egress_allow":["10.0.40.96","Red.ABC.euw1.cache.amazonaws.com.","10.0.4.0/24"]}`, policyIfMatch(addrOnly.ETag))
	if want := []string{"10.0.4.0/24", "10.0.40.96"}; !slices.Equal(named.Policy.EgressAllow, want) {
		t.Fatalf("allow = %v, want %v", named.Policy.EgressAllow, want)
	}
	if want := []string{"red.abc.euw1.cache.amazonaws.com"}; !slices.Equal(named.Policy.EgressNames, want) {
		t.Fatalf("names = %v, want %v", named.Policy.EgressNames, want)
	}
	evs := fx.policyEvents(t, "shop")
	if len(evs) == 0 || !strings.Contains(evs[0].Detail, "10.0.4.0/24, 10.0.40.96, red.abc.euw1.cache.amazonaws.com") {
		t.Fatalf("audit = %+v, want the names in the detail", evs)
	}

	// Below the floor again: keeping the name, or dropping it, is not held up.
	setBoxRelease(t, fx.rel, "betty", "v0.58.0", now)
	kept := fx.mustPut(t, "shop", `{"egress_allow":["10.0.40.96","red.abc.euw1.cache.amazonaws.com"]}`, policyIfMatch(named.ETag))
	if !slices.Equal(kept.Policy.EgressNames, []string{"red.abc.euw1.cache.amazonaws.com"}) {
		t.Fatalf("names = %v", kept.Policy.EgressNames)
	}
	dropped := fx.mustPut(t, "shop", `{"egress_allow":["10.0.40.96"]}`, policyIfMatch(kept.ETag))
	if len(dropped.Policy.EgressNames) != 0 {
		t.Fatalf("names after dropping = %v", dropped.Policy.EgressNames)
	}
}

// Names count toward the 8 entries, and a bad name or a name with a port
// is refused with its own text.
func TestPolicyDoorRefusesBadNames(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-names-bad")
	fx.srv.egressAddrs.lookup = fakeNameLookup(nil)
	for body, want := range map[string]string{
		`{"egress_allow":["red.example.com:6379"]}`: `"red.example.com:6379" has a port. an allow opens a name's addresses, never a port`,
		`{"egress_allow":["*.example.com"]}`:        `"*.example.com" is a wildcard. name one host`,
		`{"egress_allow":["redis"]}`:                `"redis" needs at least two labels, like cache.example.com`,
		`{"egress_allow":["a.example.com","b.example.com","c.example.com","d.example.com","e.example.com","10.0.0.1","10.0.0.2","10.0.0.3","10.0.0.4"]}`: "at most 8 entries per app (9 given)",
	} {
		st, _, out := fx.put(t, "shop", body, policyCreate)
		if st != http.StatusBadRequest || errorOf(t, out) != want {
			t.Errorf("%s = %d %s, want 400 %q", body, st, out, want)
		}
	}
}

// allowOf is a policy holding only the address entries given.
func allowOf(entries ...string) apppolicy.Policy { return apppolicy.Policy{EgressAllow: entries} }

// fakeNameLookup answers the console's grant-time lookup from a table; a
// name not in it does not resolve.
func fakeNameLookup(table map[string][]string) func(context.Context, string) ([]netip.Addr, error) {
	return func(_ context.Context, name string) ([]netip.Addr, error) {
		ss, ok := table[name]
		if !ok {
			return nil, errors.New("no such host")
		}
		var out []netip.Addr
		for _, s := range ss {
			out = append(out, netip.MustParseAddr(s))
		}
		return out, nil
	}
}

// A name that resolves, from the console, to an address a box of the fleet
// publishes is refused like that address (#1732, Astra R1 P1-2); a name
// that does not resolve here is granted, and its boxes check it. A public
// answer is not checked.
func TestPolicyDoorChecksANamesAnswerAgainstTheFleet(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-names-fleet")
	now := time.Now()
	putEdgesAddrs(t, fx.rel, "annie", []string{"10.0.1.5"})
	setBoxRelease(t, fx.rel, "annie", "v0.59.0", now)
	fx.srv.egressAddrs.lookup = fakeNameLookup(map[string][]string{
		"sneaky.example.com": {"8.8.8.8", "10.0.1.5"},
		"pub.example.com":    {"8.8.8.8"},
	})
	st, _, out := fx.put(t, "shop", `{"egress_allow":["sneaky.example.com"]}`, policyCreate)
	if want := "10.0.1.5 is an address of box annie. an egress allow cannot open a box of this fleet"; st != http.StatusConflict || errorOf(t, out) != want {
		t.Fatalf("a name resolving to annie = %d %s, want 409 %q", st, out, want)
	}
	fx.noObject(t, "shop")
	got := fx.mustPut(t, "shop", `{"egress_allow":["pub.example.com","unresolved.example.com"]}`, policyCreate)
	if want := []string{"pub.example.com", "unresolved.example.com"}; !slices.Equal(got.Policy.EgressNames, want) {
		t.Fatalf("names = %v, want %v", got.Policy.EgressNames, want)
	}
}

// Ruling A3 (#1732): adding a name needs a system operator, the policy
// door's own set (an OPS owner or an address on SystemOperators), checked
// at the grant whatever let the caller through the door. An OPS member, an
// owner of another account and an empty caller are refused before any
// fleet read; keeping or dropping a name, and every address or range, are
// not affected.
func TestEgressNamesNeedASystemOperator(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-names-operator")
	fx.srv.egressAddrs.lookup = fakeNameLookup(map[string][]string{"red.abc.euw1.cache.amazonaws.com": {"10.0.3.17"}})
	fx.srv.cfg.SystemOperators = []string{"ops@keymail.dev"}
	if err := fx.st.AddMember(OpsAccountID, "sam@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	for addr, want := range map[string]bool{
		"paul@keymail.dev":  true,  // OPS owner
		"ops@keymail.dev":   true,  // listed system operator
		"sam@keymail.dev":   false, // OPS member
		"stranger@else.com": false,
		"":                  false,
	} {
		if got := fx.srv.egressNamesGrantor(addr); got != want {
			t.Errorf("egressNamesGrantor(%q) = %v, want %v", addr, got, want)
		}
	}

	ctx := context.Background()
	const red = "red.abc.euw1.cache.amazonaws.com"
	named := apppolicy.Policy{EgressAllow: []string{"10.0.40.96"}, EgressNames: []string{red}}
	for _, addr := range []string{"sam@keymail.dev", "stranger@else.com", ""} {
		_, st, msg := fx.srv.checkEgressGrant(ctx, nil, "shop", addr, allowOf("10.0.40.96"), named)
		if st != http.StatusForbidden || msg != egressNameOperatorMsg {
			t.Errorf("%q adding a name = %d %q, want 403 %q", addr, st, msg, egressNameOperatorMsg)
		}
		// Keeping the name, dropping it, or changing addresses is not a
		// name grant.
		if _, st, msg := fx.srv.checkEgressGrant(ctx, nil, "shop", addr, named, named); st != 0 {
			t.Errorf("%q keeping a name = %d %q, want 0", addr, st, msg)
		}
		if _, st, msg := fx.srv.checkEgressGrant(ctx, nil, "shop", addr, named, allowOf("10.0.40.96")); st != 0 {
			t.Errorf("%q dropping a name = %d %q, want 0", addr, st, msg)
		}
	}
}
