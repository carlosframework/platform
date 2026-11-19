package replicagen_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/replicagen"
)

func TestNameSortsAndRoundTrips(t *testing.T) {
	if got := replicagen.Name(42); got != "g-00000000000000000042" {
		t.Fatalf("Name(42) = %q", got)
	}
	if !(replicagen.Name(9) < replicagen.Name(10)) {
		t.Fatalf("Name(9) = %q does not sort before Name(10) = %q", replicagen.Name(9), replicagen.Name(10))
	}
	for _, n := range []int64{0, 1, 42, 1 << 40, 1<<63 - 1} {
		if name := replicagen.Name(n); !replicagen.Valid(name) {
			t.Errorf("Valid(Name(%d) = %q) = false", n, name)
		}
	}
	for name, want := range map[string]bool{
		"@root":                   true,
		"g-00000000000000000042":  true,
		"g-42":                    false, // a claim name is not a head.json name
		"g-00000000000000000042/": false,
		"g-0000000000000000042":   false, // 19 digits
		"g-000000000000000000042": false, // 21 digits
		"g-0000000000000000004a":  false,
		"G-00000000000000000042":  false,
		"../x":                    false,
		"":                        false,
		"@root/":                  false,
		"00000000000000000042":    false,
	} {
		if got := replicagen.Valid(name); got != want {
			t.Errorf("Valid(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestValidClaimKeepsTheTwinsChecks(t *testing.T) {
	for gen, want := range map[string]bool{
		"42":                     true,
		"cur":                    true,
		"00000000000000000042":   false, // a head.json generation's twenty digits
		"":                       false,
		hostclaim.RootGeneration: false,
		".":                      false,
		"..":                     false,
		"a/b":                    false,
		"a\\b":                   false,
		"a\x00b":                 false,
	} {
		if got := replicagen.ValidClaim(gen); got != want {
			t.Errorf("ValidClaim(%q) = %v, want %v", gen, got, want)
		}
	}
	if got := replicagen.ClaimName("42"); got != "g-42" {
		t.Errorf("ClaimName(42) = %q", got)
	}
}

// A claim generation never shares a head.json generation's directory:
// retirement may delete an unnamed g-<20 digits> below its holder's lock
// generation (lease.RetireGenerations), so every twenty-digit claim name,
// below any lock generation, is refused, and the claim code's real names
// (32 hex characters, 16 random bytes) and near misses are not.
func TestValidClaimRefusesHeadGenerationNames(t *testing.T) {
	for _, gen := range []string{"00000000000000000000", "00000000000000000002", "00000000000000000004", "99999999999999999999"} {
		if replicagen.ValidClaim(gen) {
			t.Errorf("ValidClaim(%q) = true: g-%s is a head.json generation", gen, gen)
		}
		if !replicagen.Valid(replicagen.ClaimName(gen)) {
			t.Errorf("ClaimName(%q) is not Valid: the case is not the collision", gen)
		}
	}
	for _, gen := range []string{"0123456789abcdef0123456789abcdef", "01234567890123456789012345678901", "0000000000000000002", "000000000000000000002", "0000000000000000000a"} {
		if !replicagen.ValidClaim(gen) {
			t.Errorf("ValidClaim(%q) = false, want a usable claim generation", gen)
		}
	}
}

func TestRootIsTheClaimRoot(t *testing.T) {
	if replicagen.Root != hostclaim.RootGeneration {
		t.Fatalf("replicagen.Root = %q, hostclaim.RootGeneration = %q", replicagen.Root, hostclaim.RootGeneration)
	}
}

// twinTable is the three twins' outputs captured before the fold, as
// literal strings. genselect's TestPrefixMatchesReplicagen pins the same
// table against its unexported prefix.
var twinTable = []struct{ location, gen, want string }{
	{"instances/shop.example.com", "@root", "instances/shop.example.com/"},
	{"instances/shop.example.com/", "@root", "instances/shop.example.com/"},
	{"instances/shop.example.com", "42", "instances/shop.example.com/g-42/"},
	{"instances/shop.example.com", "00000000000000000042", "instances/shop.example.com/g-00000000000000000042/"},
	{"instances/shop.example.com/inc1", "cur", "instances/shop.example.com/inc1/g-cur/"},
	{"instances/shop.example.com/inc1/", "cur", "instances/shop.example.com/inc1/g-cur/"},
}

func TestPrefixMatchesTheThreeTwins(t *testing.T) {
	for _, tc := range twinTable {
		loc := strings.TrimSuffix(tc.location, "/")
		name := replicagen.Root
		if tc.gen != hostclaim.RootGeneration {
			name = replicagen.ClaimName(tc.gen)
		}
		if got := replicagen.Prefix(loc, name); got != tc.want {
			t.Errorf("Prefix(%q, %q) = %q, want %q", loc, name, got, tc.want)
		}
		h := hostclaim.Holder{Location: tc.location, Generation: tc.gen, Session: 1}
		if got, _ := moves.ReplicaSource(h); got != tc.want {
			t.Errorf("moves.ReplicaSource(%q, %q) = %q, want %q", tc.location, tc.gen, got, tc.want)
		}
		got, err := hostbox.GenerationPrefix(h)
		if tc.gen == hostclaim.RootGeneration || !replicagen.ValidClaim(tc.gen) {
			// The root, and a twenty-digit name (a head.json generation's,
			// never a claim's), are refused.
			if !errors.Is(err, hostbox.ErrUnsupported) {
				t.Errorf("hostbox.GenerationPrefix(%q, root) = %q, %v; want ErrUnsupported", tc.location, got, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("hostbox.GenerationPrefix(%q, %q) = %q, %v; want %q", tc.location, tc.gen, got, err, tc.want)
		}
	}
	// moves reads an empty generation as the root.
	if got, _ := moves.ReplicaSource(hostclaim.Holder{Location: "instances/shop.example.com"}); got != "instances/shop.example.com/" {
		t.Errorf("moves.ReplicaSource(no generation) = %q", got)
	}
	if got := replicagen.Prefix("instances/shop.example.com", replicagen.Name(42)); got != "instances/shop.example.com/g-00000000000000000042/" {
		t.Errorf("Prefix(Name(42)) = %q", got)
	}
}

func TestClientPathHasNoTrailingSlash(t *testing.T) {
	loc := "instances/shop.example.com"
	if got := replicagen.ClientPath(loc, replicagen.Root); got != loc {
		t.Errorf("ClientPath(root) = %q, want %q", got, loc)
	}
	if got := replicagen.ClientPath(loc, replicagen.Name(42)); got != loc+"/g-00000000000000000042" {
		t.Errorf("ClientPath(Name(42)) = %q", got)
	}
	// Litestream joins ClientPath and a level with "/": the result is Prefix.
	for _, name := range []string{replicagen.Root, replicagen.Name(7)} {
		if got, want := replicagen.ClientPath(loc, name)+"/", replicagen.Prefix(loc, name); got != want {
			t.Errorf("ClientPath(%q)+/ = %q, Prefix = %q", name, got, want)
		}
	}
}
