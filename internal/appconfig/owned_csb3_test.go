package appconfig

// A fork before activation (PQ secrets spec decision 12, its pre-activation
// half): nothing writes CSB3 yet, so a fork that would carry a CSB3 envelope
// into the new bundle is refused before the bundle exists. A CSB3 var the
// fork strips is no obstacle, and CSB2 and v1 vars copy as they always have.

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// forkCSB3World is a store holding bab/docs's environment src with the given
// vars, written raw so a stored name the doors would refuse can sit there.
func forkCSB3World(t *testing.T, vars map[string]Var) (context.Context, release.Store) {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	m := &Manifest{App: "docs", Vars: vars}
	if _, _, err := putManifestAt(ctx, s, EnvironmentKey("bab", "docs", "src"), "docs", m, ""); err != nil {
		t.Fatal(err)
	}
	return ctx, s
}

// forkTargetAbsent fails t if the fork wrote its destination.
func forkTargetAbsent(t *testing.T, ctx context.Context, s release.Store) {
	t.Helper()
	if _, _, found, err := GetEnvironment(ctx, s, "bab", "docs", "forked"); err != nil || found {
		t.Fatalf("destination after a refused fork: found %v, err %v", found, err)
	}
}

func docsCSB3(t *testing.T, plain string) string {
	t.Helper()
	_, kpub := kemKeys(t)
	return sealCSB3(t, kpub, Binding{Account: "bab", App: "docs"}, plain)
}

func TestForkRefusesRetainedCSB3(t *testing.T) {
	_, pub := bindKeys(t)
	csb2, err := SealBound(pub, Binding{Account: "bab", App: "docs"}, []byte("a"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, s := forkCSB3World(t, map[string]Var{
		"A": {Kind: "secret", Envelope: csb2},
		"B": {Kind: "secret", Envelope: docsCSB3(t, "b")},
		"C": {Kind: "env", Value: "1"},
	})
	err = ForkEnvironment(ctx, s, "bab", "docs", "src", "forked", "alta", nil)
	var fe *ForkFormatError
	if !errors.As(err, &fe) {
		t.Fatalf("fork = %v, want *ForkFormatError", err)
	}
	if !slices.Equal(fe.Vars, []string{"B"}) || fe.Invalid != 0 {
		t.Fatalf("ForkFormatError = %+v, want Vars [B], Invalid 0", fe)
	}
	forkTargetAbsent(t, ctx, s)
}

func TestForkFormatErrorHidesInvalidNames(t *testing.T) {
	ctx, s := forkCSB3World(t, map[string]Var{
		"B":   {Kind: "secret", Envelope: docsCSB3(t, "b")},
		"x y": {Kind: "secret", Envelope: docsCSB3(t, "xy")},
		"A":   {Kind: "env", Value: "1"},
	})
	err := ForkEnvironment(ctx, s, "bab", "docs", "src", "forked", "alta", nil)
	var fe *ForkFormatError
	if !errors.As(err, &fe) {
		t.Fatalf("fork = %v, want *ForkFormatError", err)
	}
	if !slices.Equal(fe.Vars, []string{"B"}) || fe.Invalid != 1 {
		t.Fatalf("ForkFormatError = %+v, want Vars [B], Invalid 1", fe)
	}
	msg := fe.Error()
	if !strings.Contains(msg, "B") || strings.Contains(msg, "x y") || !strings.Contains(msg, envelopeBadNamesPhrase(1)) {
		t.Fatalf("Error() = %q, want B and the invalid-name phrase, never x y", msg)
	}
	forkTargetAbsent(t, ctx, s)
	// No valid name at all: no list, so Names is empty and the console
	// words the refusal itself (fork.sealedformat.allbadnames,
	// TestAPIEnvForkRefusalAllBadNames). Error() counts them.
	none := &ForkFormatError{Invalid: 2}
	if got := none.Names(); got != "" {
		t.Fatalf("Names() with no valid name = %q, want \"\"", got)
	}
	if msg := none.Error(); !strings.Contains(msg, "2, none with a valid stored name") || strings.Contains(msg, "and ") {
		t.Fatalf("Error() with no valid name = %q, want the count and no \"and\"", msg)
	}
}

// envelopeBadNamesPhrase is the fixed phrase for n invalid stored names.
func envelopeBadNamesPhrase(n int) string {
	return strings.ReplaceAll(ForkFormatBadNames, "{count}", strconv.Itoa(n))
}

func TestForkAllowsStrippedCSB3(t *testing.T) {
	ctx, s := forkCSB3World(t, map[string]Var{
		"A": {Kind: "env", Value: "1"},
		"B": {Kind: "secret", Envelope: docsCSB3(t, "b")},
	})
	if err := ForkEnvironment(ctx, s, "bab", "docs", "src", "forked", "alta", []string{"B"}); err != nil {
		t.Fatalf("fork stripping the CSB3 var = %v", err)
	}
	m, _, found, err := GetEnvironment(ctx, s, "bab", "docs", "forked")
	if err != nil || !found {
		t.Fatalf("forked bundle: %v %v", found, err)
	}
	if _, ok := m.Vars["B"]; ok || m.Vars["A"].Value != "1" {
		t.Fatalf("forked vars = %+v, want A and not B", m.Vars)
	}
}

func TestForkCopiesCSB2AndV1Unchanged(t *testing.T) {
	_, pub := bindKeys(t)
	v1, err := SealUnbound(pub, []byte("v1"))
	if err != nil {
		t.Fatal(err)
	}
	csb2, err := SealBound(pub, Binding{Account: "bab", App: "docs"}, []byte("v2"))
	if err != nil {
		t.Fatal(err)
	}
	src := map[string]Var{
		"S1": {Kind: "secret", Envelope: v1},
		"S2": {Kind: "secret", Envelope: csb2, SealedTo: "fp"},
		"E":  {Kind: "env", Value: "1"},
	}
	ctx, s := forkCSB3World(t, src)
	if err := ForkEnvironment(ctx, s, "bab", "docs", "src", "forked", "alta", nil); err != nil {
		t.Fatalf("fork = %v", err)
	}
	m, _, found, err := GetEnvironment(ctx, s, "bab", "docs", "forked")
	if err != nil || !found {
		t.Fatalf("forked bundle: %v %v", found, err)
	}
	if len(m.Vars) != len(src) {
		t.Fatalf("forked vars = %+v, want %+v", m.Vars, src)
	}
	for k, v := range src {
		if !m.Vars[k].Equal(v) {
			t.Errorf("forked %s = %+v, want %+v verbatim", k, m.Vars[k], v)
		}
	}
}
