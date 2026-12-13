package imageurl

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// signVector is one entry of testdata/sign-vectors.json. The expected s
// values were computed by a Python script independent of Sign (hmac,
// base64), recorded in the commit that added the file. Plan 2's docs recipes
// run against the same file.
type signVector struct {
	Key     string `json:"key"`
	Options string `json:"options"`
	Source  string `json:"source"`
	Query   string `json:"query"`
	S       string `json:"s"`
}

func loadVectors(t *testing.T) []signVector {
	t.Helper()
	b, err := os.ReadFile("testdata/sign-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var vs []signVector
	if err := dec.Decode(&vs); err != nil {
		t.Fatal(err)
	}
	if len(vs) < 6 {
		t.Fatalf("%d vectors, want at least 6", len(vs))
	}
	return vs
}

func mustParseKey(t *testing.T, v string) Key {
	t.Helper()
	k, err := ParseKeyValue(v)
	if err != nil {
		t.Fatalf("ParseKeyValue(%q): %v", v, err)
	}
	return k
}

func TestSignMatchesVectors(t *testing.T) {
	t.Parallel()
	for _, v := range loadVectors(t) {
		k := mustParseKey(t, v.Key)
		if got := Sign(k, v.Options, v.Source, v.Query); got != v.S {
			t.Errorf("Sign(%q, %q, %q) = %q, want %q", v.Options, v.Source, v.Query, got, v.S)
		}
		if !Verify([]Key{k}, v.Options, v.Source, v.Query, v.S) {
			t.Errorf("Verify refused vector %q %q %q %q", v.Options, v.Source, v.Query, v.S)
		}
	}
}

// TestVectorsAreCanonical keeps the shared vectors honest: every one is a
// request the edge would accept, so a docs recipe tested against them signs
// real URLs.
func TestVectorsAreCanonical(t *testing.T) {
	t.Parallel()
	for _, v := range loadVectors(t) {
		o, err := ParseOptions(v.Options)
		if err != nil {
			t.Errorf("vector options %q: %v", v.Options, err)
			continue
		}
		if o.Canonical() != v.Options || o.WithoutSig() != v.Options {
			t.Errorf("vector options %q do not round-trip (%q)", v.Options, o.Canonical())
		}
		if !CanonicalSource(v.Source) {
			t.Errorf("vector source %q is not canonical", v.Source)
		}
		if strings.ContainsRune(v.Query, '\n') {
			t.Errorf("vector query %q holds a newline", v.Query)
		}
		withSig, err := ParseOptions(v.Options + ",s=" + v.S)
		if err != nil || withSig.Sig != v.S {
			t.Errorf("vector s %q does not parse as an s option: %v", v.S, err)
		}
		k := mustParseKey(t, v.Key)
		if !strings.HasPrefix(v.S, k.Kid+".") {
			t.Errorf("vector s %q does not carry its key's kid %q", v.S, k.Kid)
		}
	}
}

// testKey returns a fixed key: kid "testkey" plus c, the secret 32 bytes
// of b.
func testKey(c string, b byte) Key {
	return Key{Kid: "testkey" + c, Secret: bytes.Repeat([]byte{b}, 32)}
}

const (
	tOpts  = "w=80,h=80,fit=cover"
	tSrc   = "/media/avatar.jpg"
	tQuery = "v=3"
)

func TestVerifyAcceptsCurrentAndPrevious(t *testing.T) {
	t.Parallel()
	prev, cur := testKey("a", 0x01), testKey("b", 0x02)
	keys := []Key{cur, prev}
	for _, k := range keys {
		s := Sign(k, tOpts, tSrc, tQuery)
		if !Verify(keys, tOpts, tSrc, tQuery, s) {
			t.Errorf("Verify refused a signature by %s with keys current+previous", k.Kid)
		}
		if !Verify([]Key{prev, cur}, tOpts, tSrc, tQuery, s) {
			t.Errorf("Verify depends on key order for %s", k.Kid)
		}
	}
}

func TestVerifyRefusesRetiredKey(t *testing.T) {
	t.Parallel()
	oldest, prev, cur := testKey("a", 0x01), testKey("b", 0x02), testKey("c", 0x03)
	s := Sign(oldest, tOpts, tSrc, tQuery)
	if Verify([]Key{cur, prev}, tOpts, tSrc, tQuery, s) {
		t.Error("Verify accepted a signature by a key rotated out")
	}
	if Verify(nil, tOpts, tSrc, tQuery, s) {
		t.Error("Verify accepted a signature with no keys at all")
	}
}

// flipBit returns s with one bit of its mac flipped, still canonical.
func flipBit(t *testing.T, s string, byteIdx int, bit uint) string {
	t.Helper()
	kid, enc, _ := strings.Cut(s, ".")
	mac, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		t.Fatal(err)
	}
	mac[byteIdx] ^= 1 << bit
	return kid + "." + base64.RawURLEncoding.EncodeToString(mac)
}

func TestVerifyRefusesEachChangedField(t *testing.T) {
	t.Parallel()
	k := testKey("a", 0x01)
	keys := []Key{k}
	s := Sign(k, tOpts, tSrc, tQuery)
	if !Verify(keys, tOpts, tSrc, tQuery, s) {
		t.Fatal("Verify refused an untouched signature")
	}
	// Another key the verifier holds: the kid in s selects it, and its
	// secret does not make this mac.
	other := testKey("z", 0x09)
	cases := []struct {
		name             string
		keys             []Key
		opts, src, query string
		s                string
	}{
		{"options", keys, "w=80,h=80", tSrc, tQuery, s},
		{"options w", keys, "w=81,h=80,fit=cover", tSrc, tQuery, s},
		{"source", keys, tOpts, "/media/avatar.png", tQuery, s},
		{"source trailing slash", keys, tOpts, tSrc + "/", tQuery, s},
		{"query", keys, tOpts, tSrc, "v=4", s},
		{"query empty", keys, tOpts, tSrc, "", s},
		{"first bit", keys, tOpts, tSrc, tQuery, flipBit(t, s, 0, 0)},
		{"last bit", keys, tOpts, tSrc, tQuery, flipBit(t, s, macLen-1, 7)},
		{"different kid", []Key{k, other}, tOpts, tSrc, tQuery, "testkeyz" + s[kidLen:]},
		{"unknown kid", keys, tOpts, tSrc, tQuery, "testkeyy" + s[kidLen:]},
		{"field boundary moved", keys, tOpts + "\n" + tSrc, "", tQuery, s},
		{"newline in options", keys, tOpts + "\n", tSrc, tQuery, s},
		{"newline in source", keys, tOpts, tSrc + "\n", tQuery, s},
		{"newline in query", keys, tOpts, tSrc, tQuery + "\n", s},
		{"empty s", keys, tOpts, tSrc, tQuery, ""},
		{"no dot", keys, tOpts, tSrc, tQuery, strings.Replace(s, ".", "", 1)},
		{"padded", keys, tOpts, tSrc, tQuery, s + "=="},
		{"uppercase kid", keys, tOpts, tSrc, tQuery, strings.ToUpper(s[:kidLen]) + s[kidLen:]},
		{"truncated mac", keys, tOpts, tSrc, tQuery, s[:len(s)-1]},
		{"whitespace", keys, tOpts, tSrc, tQuery, s + " "},
		{"short secret", []Key{{Kid: k.Kid, Secret: k.Secret[:31]}}, tOpts, tSrc, tQuery, Sign(Key{Kid: k.Kid, Secret: k.Secret[:31]}, tOpts, tSrc, tQuery)},
		{"empty secret", []Key{{Kid: k.Kid}}, tOpts, tSrc, tQuery, Sign(Key{Kid: k.Kid}, tOpts, tSrc, tQuery)},
	}
	for _, c := range cases {
		if Verify(c.keys, c.opts, c.src, c.query, c.s) {
			t.Errorf("%s: Verify accepted %q for %q %q %q", c.name, c.s, c.opts, c.src, c.query)
		}
	}
	// The trailing bits of the 22nd character are unused: a non-zero spelling
	// of the same mac is not the signature.
	last := s[len(s)-1]
	alt := strings.IndexByte("AQgw", last)
	if alt >= 0 {
		noncanon := s[:len(s)-1] + string("BRhx"[alt])
		if Verify(keys, tOpts, tSrc, tQuery, noncanon) {
			t.Errorf("Verify accepted the non-canonical spelling %q of %q", noncanon, s)
		}
	}
}

// TestVerifyRefusesNewlines: a field holding a newline is refused even with
// a signature made over exactly those fields, so the three separators are
// unambiguous ("a\nb" as options with source "c" would otherwise sign the
// same bytes as options "a" with source "b\nc").
func TestVerifyRefusesNewlines(t *testing.T) {
	t.Parallel()
	k := testKey("a", 0x01)
	for _, f := range [][3]string{
		{tOpts + "\n" + tSrc, tQuery, ""},
		{tOpts, tSrc + "\n" + tQuery, ""},
		{tOpts, tSrc, tQuery + "\n"},
		{"\n", "\n", "\n"},
	} {
		if Verify([]Key{k}, f[0], f[1], f[2], Sign(k, f[0], f[1], f[2])) {
			t.Errorf("Verify accepted fields %q holding a newline", f)
		}
	}
}

// TestVerifyDuplicateKids:two keys under one kid never panic, and either
// may verify.
func TestVerifyDuplicateKids(t *testing.T) {
	t.Parallel()
	a, b := testKey("a", 0x01), Key{Kid: "testkeya", Secret: bytes.Repeat([]byte{0x02}, 32)}
	keys := []Key{a, b}
	for _, k := range keys {
		if !Verify(keys, tOpts, tSrc, tQuery, Sign(k, tOpts, tSrc, tQuery)) {
			t.Errorf("Verify refused a signature by one of two keys sharing a kid")
		}
	}
}

func TestRawQueryIsByteExact(t *testing.T) {
	t.Parallel()
	k := testKey("a", 0x01)
	encoded := Sign(k, "w=80", tSrc, "a=%2F")
	plain := Sign(k, "w=80", tSrc, "a=/")
	if encoded == plain {
		t.Fatalf("a=%%2F and a=/ signed alike: %q", plain)
	}
	if Verify([]Key{k}, "w=80", tSrc, "a=/", encoded) || Verify([]Key{k}, "w=80", tSrc, "a=%2F", plain) {
		t.Error("Verify accepted a signature across query spellings")
	}
	if Sign(k, "w=80", tSrc, "a=%2f") == encoded {
		t.Error("a=%2f and a=%2F signed alike")
	}
}

func TestNewKeyShape(t *testing.T) {
	t.Parallel()
	k1, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	k2, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []Key{k1, k2} {
		if !ValidKid(k.Kid) {
			t.Errorf("NewKey kid %q is not valid", k.Kid)
		}
		if len(k.Secret) != 32 {
			t.Errorf("NewKey secret is %d bytes, want 32", len(k.Secret))
		}
		if s := Sign(k, tOpts, tSrc, tQuery); !sigShape(s) || !Verify([]Key{k}, tOpts, tSrc, tQuery, s) {
			t.Errorf("a new key's signature %q does not verify", s)
		}
	}
	if k1.Kid == k2.Kid {
		t.Errorf("two NewKey calls gave the same kid %q", k1.Kid)
	}
	if bytes.Equal(k1.Secret, k2.Secret) {
		t.Error("two NewKey calls gave the same secret")
	}
}

func TestValidKid(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"abcdefgh", "aaaaaaaa", "234567zz", "testkeya"} {
		if !ValidKid(s) {
			t.Errorf("ValidKid(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "abcdefg", "abcdefghi", "ABCDEFGH", "abcdefg1", "abcdefg8", "abcdefg0", "abcdefg9", "abcd efg", "abcdefg.", "abcdefg-", "abcdefg\n", "abcdéfg"} {
		if ValidKid(s) {
			t.Errorf("ValidKid(%q) = true, want false", s)
		}
	}
}

func TestParseKeyValueRoundTrips(t *testing.T) {
	t.Parallel()
	for i := 0; i < 8; i++ {
		k, err := NewKey()
		if err != nil {
			t.Fatal(err)
		}
		v := k.Value()
		if len(v) != 8+1+43 {
			t.Errorf("Value() %q is %d characters, want 52", v, len(v))
		}
		got, err := ParseKeyValue(v)
		if err != nil {
			t.Fatalf("ParseKeyValue(%q): %v", v, err)
		}
		if got.Kid != k.Kid || !bytes.Equal(got.Secret, k.Secret) {
			t.Errorf("ParseKeyValue(%q) did not round-trip", v)
		}
		if got.Value() != v {
			t.Errorf("Value() after ParseKeyValue = %q, want %q", got.Value(), v)
		}
	}
	for _, v := range loadVectors(t) {
		if got := mustParseKey(t, v.Key).Value(); got != v.Key {
			t.Errorf("vector key %q re-renders as %q", v.Key, got)
		}
	}
}

func TestParseKeyValueRefusesTable(t *testing.T) {
	t.Parallel()
	good := testKey("a", 0x01).Value()
	kid, enc, _ := strings.Cut(good, ".")
	b31 := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 31))
	b33 := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 33))
	// 32 bytes end on a 43rd character with two unused bits: setting the
	// lowest spells the same secret non-canonically.
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	last := strings.IndexByte(alphabet, enc[42])
	if last%4 != 0 {
		t.Fatalf("fixture: last character %q is not canonical", enc[42])
	}
	noncanon := enc[:42] + string(alphabet[last|1])
	refused := map[string]string{
		"empty":            "",
		"no dot":           kid + enc,
		"kid only":         kid + ".",
		"secret only":      "." + enc,
		"extra dot":        good + ".",
		"dot in secret":    kid + "." + enc[:20] + "." + enc[20:],
		"two values":       good + "." + good,
		"kid short":        kid[:7] + "." + enc,
		"kid long":         kid + "a." + enc,
		"kid uppercase":    strings.ToUpper(kid) + "." + enc,
		"kid digit 1":      "testkey1." + enc,
		"secret 31 bytes":  kid + "." + b31,
		"secret 33 bytes":  kid + "." + b33,
		"padded":           good + "=",
		"std alphabet":     kid + "." + base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{0xfb}, 32)),
		"trailing bits":    kid + "." + noncanon,
		"leading space":    " " + good,
		"trailing space":   good + " ",
		"trailing newline": good + "\n",
		"crlf":             good + "\r\n",
		"inner newline":    kid + "." + enc[:20] + "\n" + enc[20:],
		"inner newline 42": kid + "." + enc[:41] + "\n",
		"tab":              kid + ".\t" + enc,
		"space after dot":  kid + ". " + enc,
	}
	for name, v := range refused {
		if k, err := ParseKeyValue(v); err == nil {
			t.Errorf("%s: ParseKeyValue(%q) = %v, want refused", name, v, k)
		}
	}
	if _, err := ParseKeyValue(good); err != nil {
		t.Errorf("ParseKeyValue(%q): %v", good, err)
	}
}

// TestKeyFormattingHidesSecret: a Key printed by mistake (a log line, an
// error) shows its kid, never its secret.
func TestKeyFormattingHidesSecret(t *testing.T) {
	t.Parallel()
	k := testKey("a", 0x5a)
	secret := base64.RawURLEncoding.EncodeToString(k.Secret)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		out := fmt.Sprintf(verb, k)
		if strings.Contains(out, secret) || strings.Contains(out, "90") || strings.Contains(out, "0x5a") || strings.Contains(out, "ZZ") {
			t.Errorf("fmt %s of a Key shows its secret: %q", verb, out)
		}
		if !strings.Contains(out, k.Kid) {
			t.Errorf("fmt %s of a Key does not show its kid: %q", verb, out)
		}
	}
	for _, verb := range []string{"%v", "%+v"} {
		if out := fmt.Sprintf(verb, []Key{k}); strings.Contains(out, "90") {
			t.Errorf("fmt %s of []Key shows a secret: %q", verb, out)
		}
	}
}
