package edgesfile

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestParseKeepsAssets reads the golden host entry the real writer produced
// (internal/host TestPublishesAssetsForAnArmedHome pins the same bytes), so
// the writer and this reader share one shape. A file without the block, which
// is every file an unarmed box writes, parses with a nil Assets.
//
// Not acceptance: the golden bytes are the real writer's, but the file around
// them is assembled here; internal/host's TestPublishesAssetsForAnArmedHome
// drives the production writer.
func TestParseKeepsAssets(t *testing.T) {
	golden, err := os.ReadFile(filepath.Join("testdata", "assets-host.golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	body := `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{"shop.example.com":` + string(golden) +
		`,"plain.example.com":{"role":"home","platform":false}}}`
	f, err := Parse([]byte(body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	a := f.Hosts["shop.example.com"].Assets
	if a == nil {
		t.Fatal("shop.example.com lost its assets block")
	}
	if want := []string{"/_app/immutable/", "/assets/"}; !slices.Equal(a.Paths, want) {
		t.Fatalf("paths = %v, want %v", a.Paths, want)
	}
	if a.Gen != "0123456789abcdef" || a.At != 1792832400 || a.Primary != "shop.example.com" {
		t.Fatalf("assets = %+v", *a)
	}
	if p := f.Hosts["plain.example.com"].Assets; p != nil {
		t.Fatalf("a host without the block parsed %+v", *p)
	}
}

func TestParseReadsTheWireShape(t *testing.T) {
	f, err := Parse([]byte(`{"v":1,"box":"annie","eip":"1.1.1.1","region":"eu-west-1",` +
		`"generation":"2026-08-27T09:00:00Z","hosts":{"a.test":{"role":"home","platform":true},` +
		`"b.test":{"role":"home","alias":true},` +
		`"*.c.test":{"role":"wildcard","wildcard":true}}}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if f.Box != "annie" || f.EIP != "1.1.1.1" || f.Region != "eu-west-1" {
		t.Fatalf("identity fields = %+v", f)
	}
	if !f.Hosts["a.test"].Platform || f.Hosts["a.test"].Alias {
		t.Fatalf("a.test = %+v, want platform-class route", f.Hosts["a.test"])
	}
	if !f.Hosts["b.test"].Alias || f.Hosts["b.test"].Platform {
		t.Fatalf("b.test = %+v, want a claim-derived alias", f.Hosts["b.test"])
	}
	// A delegated wildcard parent (#305) decodes with its mark and its own
	// role. The reader must carry the role through verbatim rather than
	// normalising it: "wildcard" is the cert half alone, and a reader that
	// silently read it as RoleHome would dial a box that does not serve the
	// catch-all.
	if w := f.Hosts["*.c.test"]; !w.Wildcard || w.Role != "wildcard" {
		t.Fatalf("*.c.test = %+v, want a cert-only delegated parent", w)
	}
}

// V < 1 (no version field at all) is not a file this reader understands; a
// HIGHER version is accepted, because the schema grows additively and a newer
// box's file still carries box/eip/hosts verbatim. Mirrors the contract
// internal/edge/homemap.go and internal/steering already hold.
func TestParseRefusesUnversionedAndAcceptsNewer(t *testing.T) {
	if _, err := Parse([]byte(`{"box":"annie","eip":"1.1.1.1"}`)); err == nil {
		t.Fatal("an unversioned file must be refused")
	}
	if _, err := Parse([]byte(`{"v":9,"box":"annie","eip":"1.1.1.1"}`)); err != nil {
		t.Fatalf("a newer version must still parse: %v", err)
	}
}

func TestKeyIsThePrefixedBoxName(t *testing.T) {
	if got := Key("annie"); got != "control/edges/annie.json" {
		t.Fatalf("Key = %q", got)
	}
}

// BoxFromKey is Key's inverse and the binding every reader checks a body
// against (hunt H3-M4): only control/edges/<box>.json with a non-empty box
// names a publisher. Every other shape is refused rather than guessed at.
func TestBoxFromKeyIsKeysInverseAndRefusesEveryOtherShape(t *testing.T) {
	if box, ok := BoxFromKey(Key("quiet-harbour")); !ok || box != "quiet-harbour" {
		t.Fatalf("BoxFromKey(Key(quiet-harbour)) = %q %v, want quiet-harbour true", box, ok)
	}
	for _, key := range []string{
		"control/edges/",
		"control/edges/.json",
		"control/edges/annie",
		"control/edges/annie.json/",
		"control/edges/nested/annie.json",
		"control/certs/annie.json",
		"annie.json",
		"",
	} {
		if box, ok := BoxFromKey(key); ok {
			t.Errorf("BoxFromKey(%q) = %q true, want refused", key, box)
		}
	}
}
