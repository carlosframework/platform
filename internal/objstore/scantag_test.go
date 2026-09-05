package objstore

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func testSigner(t *testing.T, current, previous string) *TagSigner {
	t.Helper()
	s, err := NewTagSigner(current, previous)
	if err != nil {
		t.Fatalf("NewTagSigner: %v", err)
	}
	return s
}

// The signature is over ALL of it, and changing any single field must break
// it. This is the whole trust boundary: a verdict that verifies is one the
// console wrote, about these bytes, at that moment.
//
// The table is per-field on purpose. A signature over (verdict) alone would
// let an attacker move a clean signature from one object to another; over
// (key, verdict) it would survive an overwrite; without `at` two verdicts
// written a year apart are interchangeable.
func TestTagSignatureCoversEveryField(t *testing.T) {
	s := testSigner(t, "master-key-one", "")

	base := scanFacts{
		bucket:  "carlos-store-tito-bab-titogo",
		key:     "uploads/invoice.pdf",
		version: "d41d8cd98f00b204e9800998ecf8427e@2026-09-05T01:02:03Z",
		verdict: string(VerdictClean),
		at:      "2026-09-05T01:02:04Z",
	}
	sig := s.Sign(base)
	if ok, _ := s.Verify(base, sig); !ok {
		t.Fatal("a signature this signer just produced does not verify")
	}

	for _, tc := range []struct {
		name string
		edit func(*scanFacts)
	}{
		{"bucket", func(f *scanFacts) { f.bucket = "carlos-store-tito-bab-other" }},
		{"key", func(f *scanFacts) { f.key = "uploads/other.pdf" }},
		{"version", func(f *scanFacts) { f.version = "0000000000000000000000000000@2026-09-05T01:02:03Z" }},
		{"verdict", func(f *scanFacts) { f.verdict = string(VerdictInfected) }},
		{"at", func(f *scanFacts) { f.at = "2026-09-05T01:02:05Z" }},
	} {
		t.Run("changing the "+tc.name+" breaks it", func(t *testing.T) {
			f := base
			tc.edit(&f)
			if ok, _ := s.Verify(f, sig); ok {
				t.Fatalf("the signature still verified after changing the %s", tc.name)
			}
		})
	}
}

// THE ENCODING IS INJECTIVE, and this is the test that says why it cannot be
// string concatenation with a delimiter.
//
// An S3 object key may contain any UTF-8, including whatever separator looks
// safe — `|`, `\n`, `\x00`. With a delimiter, an attacker who controls a key
// can arrange for two different (bucket, key, version, verdict) tuples to
// serialise to the same bytes, and then a signature legitimately issued for
// one is valid for the other. Length-prefixing removes the possibility rather
// than hiding it behind a character nobody expects to appear.
func TestTagSignatureEncodingCannotBeConfused(t *testing.T) {
	s := testSigner(t, "master-key-one", "")

	// Two tuples that a naive `bucket|key|version|verdict|at` join renders
	// identically: the boundary between key and version is moved into the key.
	a := scanFacts{bucket: "b", key: "x", version: "y@z", verdict: "clean", at: "t"}
	b := scanFacts{bucket: "b", key: "x|y@z", version: "", verdict: "clean", at: "t"}

	if s.Sign(a) == s.Sign(b) {
		t.Fatal("two different tuples produced the same signature — the encoding is not injective, and a signature issued for one object is valid for another")
	}

	// The same confusion attempted with every separator a hand-rolled encoder
	// might have chosen, INCLUDING multi-byte ones.
	//
	// The first version of this test tried only single characters, and a
	// mutation replacing the length prefix with a constant four zero bytes —
	// a fixed four-byte delimiter, which is exactly the bug this test exists
	// to catch — SURVIVED it. The lesson is that a test against "a delimiter"
	// has to mean any delimiter, and a test written against the one the author
	// happened to imagine proves nothing about the others.
	for _, sep := range []string{
		"\n", "\x00", "|", ":", "\x1f",
		"\x00\x00\x00\x00", // four zero bytes: a zeroed length prefix
		"\x00\x00\x00\x01",
		"\xff\xff\xff\xff",
	} {
		// Move the boundary between two fields into the data of the first.
		c := scanFacts{bucket: "b", key: "x" + sep + "y", version: "v", verdict: "clean", at: "t"}
		d := scanFacts{bucket: "b", key: "x", version: "y" + sep + "v", verdict: "clean", at: "t"}
		if s.Sign(c) == s.Sign(d) {
			t.Fatalf("confusable across %q — the encoding is delimited, not length-prefixed", sep)
		}
	}

	// And the general property the length prefix actually buys, stated without
	// guessing at a separator: shifting one character across every adjacent
	// field boundary must change the signature. A delimiter scheme survives
	// this only while the delimiter cannot appear in the data, which for an S3
	// object key is never true.
	for _, pair := range []struct {
		name string
		a, b scanFacts
	}{
		{"bucket/key", scanFacts{bucket: "ab", key: "c", version: "v", verdict: "clean", at: "t"},
			scanFacts{bucket: "a", key: "bc", version: "v", verdict: "clean", at: "t"}},
		{"key/version", scanFacts{bucket: "b", key: "ab", version: "c", verdict: "clean", at: "t"},
			scanFacts{bucket: "b", key: "a", version: "bc", verdict: "clean", at: "t"}},
		{"version/verdict", scanFacts{bucket: "b", key: "k", version: "ab", verdict: "c", at: "t"},
			scanFacts{bucket: "b", key: "k", version: "a", verdict: "bc", at: "t"}},
		{"verdict/at", scanFacts{bucket: "b", key: "k", version: "v", verdict: "ab", at: "c"},
			scanFacts{bucket: "b", key: "k", version: "v", verdict: "a", at: "bc"}},
	} {
		if s.Sign(pair.a) == s.Sign(pair.b) {
			t.Fatalf("a character moved across the %s boundary did not change the signature", pair.name)
		}
	}
}

// A different deployment's key must not verify another's. Without this a
// single leaked or shared secret makes every deployment's verdicts
// interchangeable.
func TestTagSignatureIsPerKey(t *testing.T) {
	one := testSigner(t, "master-key-one", "")
	two := testSigner(t, "master-key-two", "")

	f := scanFacts{bucket: "b", key: "k", version: "v", verdict: "clean", at: "t"}
	if ok, _ := two.Verify(f, one.Sign(f)); ok {
		t.Fatal("one deployment's signature verified under another's key")
	}
}

// Rotation: the previous key still verifies, and says so, so the sweep can
// re-sign a still-valid verdict instead of re-scanning bytes it has already
// judged. `stale` is the whole reason Verify returns two values.
func TestTagSignatureAcceptsThePreviousKeyAndSaysSo(t *testing.T) {
	old := testSigner(t, "master-key-old", "")
	rotated := testSigner(t, "master-key-new", "master-key-old")

	f := scanFacts{bucket: "b", key: "k", version: "v", verdict: "clean", at: "t"}

	ok, stale := rotated.Verify(f, old.Sign(f))
	if !ok {
		t.Fatal("a verdict signed under the previous key stopped verifying after rotation — every stored verdict would be rescanned at once")
	}
	if !stale {
		t.Fatal("Verify did not report the previous key, so nothing would ever re-sign and the old key could never be dropped")
	}

	ok, stale = rotated.Verify(f, rotated.Sign(f))
	if !ok || stale {
		t.Fatalf("current key: ok=%v stale=%v, want true/false", ok, stale)
	}
}

// Dropping the previous key is what finishes a rotation, and it must actually
// stop accepting it — otherwise "rotated" means nothing after a compromise.
func TestTagSignatureRefusesADroppedKey(t *testing.T) {
	old := testSigner(t, "master-key-old", "")
	current := testSigner(t, "master-key-new", "")

	f := scanFacts{bucket: "b", key: "k", version: "v", verdict: "clean", at: "t"}
	if ok, _ := current.Verify(f, old.Sign(f)); ok {
		t.Fatal("a signature under a dropped key still verified")
	}
}

// The value carries a format version and a key id, so a deployment holding two
// keys knows which one to try first and a future format can be told apart from
// a corrupt one.
func TestTagSignatureValueShape(t *testing.T) {
	s := testSigner(t, "master-key-one", "")
	sig := s.Sign(scanFacts{bucket: "b", key: "k", version: "v", verdict: "clean", at: "t"})

	parts := strings.Split(sig, ":")
	if len(parts) != 3 {
		t.Fatalf("signature %q is not v1:<key-id>:<mac>", sig)
	}
	if parts[0] != "v1" {
		t.Fatalf("format = %q, want v1", parts[0])
	}
	if parts[1] == "" || parts[1] == "master-key-one" {
		t.Fatalf("key id = %q — it must identify the key without being the key", parts[1])
	}
	if len(parts[2]) != 64 {
		t.Fatalf("mac is %d hex chars, want 64 (HMAC-SHA256)", len(parts[2]))
	}
}

// Everything malformed reads as "no valid signature", never as an error and
// never as a pass. A verdict tag with a rubbish signature is exactly what a
// forgery looks like, and the caller's job is to treat it as unknown and scan.
func TestTagSignatureRefusesMalformedValues(t *testing.T) {
	s := testSigner(t, "master-key-one", "")
	f := scanFacts{bucket: "b", key: "k", version: "v", verdict: "clean", at: "t"}
	good := s.Sign(f)

	for _, tc := range []struct{ name, sig string }{
		{"empty", ""},
		{"no structure", "deadbeef"},
		{"two fields", "v1:abcd1234"},
		{"four fields", good + ":extra"},
		{"unknown format", "v2" + strings.TrimPrefix(good, "v1")},
		{"unknown key id", "v1:0000000000000000:" + strings.Split(good, ":")[2]},
		{"non-hex mac", "v1:" + strings.Split(good, ":")[1] + ":" + strings.Repeat("z", 64)},
		{"truncated mac", good[:len(good)-2]},
		{"empty mac", "v1:" + strings.Split(good, ":")[1] + ":"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ok, _ := s.Verify(f, tc.sig); ok {
				t.Fatalf("Verify accepted %q", tc.sig)
			}
		})
	}
}

// A signer needs a key. Constructing one without a current key must fail
// loudly at boot rather than producing something that signs with nothing —
// which would verify every forgery in the world.
func TestTagSignerRefusesAnEmptyKey(t *testing.T) {
	if _, err := NewTagSigner("", ""); err == nil {
		t.Fatal("NewTagSigner accepted an empty current key")
	}
	if _, err := NewTagSigner("", "previous-only"); err == nil {
		t.Fatal("NewTagSigner accepted a previous key with no current key")
	}
}

// Two keys that happen to be equal are a configuration mistake — a rotation
// that rotated to itself — and silently accepting it would make the operator
// believe a rotation had happened.
func TestTagSignerRefusesIdenticalKeys(t *testing.T) {
	if _, err := NewTagSigner("same", "same"); err == nil {
		t.Fatal("NewTagSigner accepted identical current and previous keys — a rotation that rotated to itself")
	}
}

// The constructor is where a missing key has to be caught, because it is the
// last moment at which nobody has been told anything.
//
// A scanner with no signer would write verdicts nothing can verify and, worse,
// read every forgery as genuine — so it would report an app's own
// `carlos-scan=clean` as a real clean verdict. That is strictly worse than
// having no scanner: no scanner reports nothing, this reports the attacker's
// answer. The console turns this refusal into a fatal at boot, naming the
// variable, before a single tenant byte is read.
func TestNewClamAVScannerRefusesWithoutASigner(t *testing.T) {
	_, err := NewClamAVScanner(context.Background(), "eu-west-1", "", "/run/clamav/clamd.ctl", 1<<20, nil)
	if !errors.Is(err, ErrNoTagKey) {
		t.Fatalf("NewClamAVScanner with no signer = %v, want ErrNoTagKey — a scanner that cannot sign reads every forgery as genuine", err)
	}
}
