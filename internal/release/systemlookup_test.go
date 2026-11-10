package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The router pointer fixtures come from the parked branch
// held-floor-sha-map (scripts/testdata), byte for byte: the golden pointer
// release.PromoteSystem wrote with the seed bytes 1..32, and the signed
// differential cases its Python test writes (diff_cases). cases.json gives
// Go's GetSystemPointer verdict ("go") and the roll tool's ("tool") for
// each. ReleaseForArtifact must give the tool's.
const (
	lookupGolden  = "testdata/router-pointer-golden.json"
	lookupPub     = "testdata/router-pointer-golden.pub"
	lookupDiffDir = "testdata/router-pointer-diff"
)

var (
	lookupCurrent    = strings.Repeat("11", 32) // v0.35.1 linux-arm64
	lookupAMD64      = strings.Repeat("22", 32) // v0.35.1 linux-amd64
	lookupHistory    = strings.Repeat("55", 32) // v0.35.0 linux-arm64
	lookupOldHistory = strings.Repeat("33", 32) // v0.34.9 linux-arm64
)

func lookupSeedKey() ed25519.PrivateKey {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	return ed25519.NewKeyFromSeed(seed)
}

func lookupRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func lookupPubKey(t *testing.T) ed25519.PublicKey {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(lookupRead(t, lookupPub))))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		t.Fatalf("golden pub: %v", err)
	}
	if !bytes.Equal(raw, lookupSeedKey().Public().(ed25519.PublicKey)) {
		t.Fatal("golden pub is not the seed 1..32 key")
	}
	return raw
}

// lookupStore is a bucket of router pointers by channel; a channel without
// one fails the GET as a missing object.
type lookupStore struct {
	Store
	pointers map[string][]byte
	gets     []string
}

func (s *lookupStore) Get(_ context.Context, key string) ([]byte, string, error) {
	s.gets = append(s.gets, key)
	for ch, body := range s.pointers {
		if key == SystemPointerKey("router", ch) {
			return body, "etag", nil
		}
	}
	return nil, "", os.ErrNotExist
}

// lookupSign is the wrapper a root key writes for these payload bytes
// (signSystemPointer: the signature covers the base64 payload string).
func lookupSign(t *testing.T, payload []byte) []byte {
	t.Helper()
	encoded := base64.StdEncoding.EncodeToString(payload)
	sig := ed25519.Sign(lookupSeedKey(), []byte(encoded))
	w, err := json.MarshalIndent(map[string]string{"payload": encoded, "sig": base64.StdEncoding.EncodeToString(sig)}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// lookupPayload is the payload bytes of a signed wrapper on disk.
func lookupPayload(t *testing.T, path string) []byte {
	t.Helper()
	var w struct{ Payload string }
	if err := json.Unmarshal(lookupRead(t, path), &w); err != nil {
		t.Fatal(err)
	}
	p, err := base64.StdEncoding.DecodeString(w.Payload)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// routerPayload is the Python test's router_payload over one release.
func routerPayload(t *testing.T, version, arm64, channel string, extra map[string]any) []byte {
	t.Helper()
	p := map[string]any{
		"schema": 1, "component": "router", "channel": channel, "spread": "5m0s",
		"promoted_at": "2026-11-09T12:00:00Z",
		"current": map[string]any{
			"release_tag": version, "version": version, "source": "release:" + version,
			"released_at": "2026-11-09T12:00:00Z",
			"artifacts": map[string]any{"linux-arm64": map[string]any{
				"key": "bootstrap/router/" + version + "/carlos-linux-arm64", "sha256": arm64}},
		},
	}
	for k, v := range extra {
		p[k] = v
	}
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func pointerFault(err error) PointerFault {
	var pe *PointerError
	if errors.As(err, &pe) {
		return pe.Fault
	}
	return ""
}

func TestReleaseForArtifactGolden(t *testing.T) {
	ctx := context.Background()
	pub := lookupPubKey(t)
	golden := lookupRead(t, lookupGolden)
	stable := []string{"stable"}

	for _, c := range []struct {
		name, platform, sha, want string
	}{
		{"current", "linux-arm64", lookupCurrent, "v0.35.1"},
		{"current other platform", "linux-amd64", lookupAMD64, "v0.35.1"},
		{"history", "linux-arm64", lookupHistory, "v0.35.0"},
		{"older history", "linux-arm64", lookupOldHistory, "v0.34.9"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &lookupStore{pointers: map[string][]byte{"stable": golden}}
			got, err := ReleaseForArtifact(ctx, s, pub, stable, c.platform, c.sha)
			if err != nil || got != c.want {
				t.Fatalf("ReleaseForArtifact = %q, %v; want %q", got, err, c.want)
			}
			if !reflect.DeepEqual(s.gets, []string{"control/system/router/stable.json"}) {
				t.Fatalf("gets = %v", s.gets)
			}
		})
	}

	t.Run("unknown", func(t *testing.T) {
		for _, c := range []struct{ platform, sha string }{
			{"linux-arm64", strings.Repeat("77", 32)},
			{"linux-amd64", lookupCurrent}, // the arm64 artifact, asked for amd64
		} {
			s := &lookupStore{pointers: map[string][]byte{"stable": golden}}
			if _, err := ReleaseForArtifact(ctx, s, pub, stable, c.platform, c.sha); !errors.Is(err, ErrUnknownArtifact) {
				t.Fatalf("%s %s: err = %v, want ErrUnknownArtifact", c.platform, c.sha[:4], err)
			}
		}
	})

	t.Run("two channels, one version", func(t *testing.T) {
		s := &lookupStore{pointers: map[string][]byte{"stable": golden,
			"canary": lookupSign(t, routerPayload(t, "v0.35.1", lookupCurrent, "canary", nil))}}
		got, err := ReleaseForArtifact(ctx, s, pub, []string{"stable", "canary"}, "linux-arm64", lookupCurrent)
		if err != nil || got != "v0.35.1" {
			t.Fatalf("got %q, %v", got, err)
		}
		if len(s.gets) != 2 {
			t.Fatalf("gets = %v, want one per channel", s.gets)
		}
	})

	t.Run("two versions", func(t *testing.T) {
		s := &lookupStore{pointers: map[string][]byte{"stable": golden,
			"canary": lookupSign(t, routerPayload(t, "v0.36.0", lookupCurrent, "canary", nil))}}
		_, err := ReleaseForArtifact(ctx, s, pub, []string{"stable", "canary"}, "linux-arm64", lookupCurrent)
		var amb *AmbiguousArtifactError
		if !errors.Is(err, ErrAmbiguousArtifact) || !errors.As(err, &amb) ||
			!reflect.DeepEqual(amb.Versions, []string{"v0.35.1", "v0.36.0"}) {
			t.Fatalf("err = %v, want ambiguous v0.35.1, v0.36.0", err)
		}
	})

	t.Run("a channel that cannot be read refuses, even with a match elsewhere", func(t *testing.T) {
		s := &lookupStore{pointers: map[string][]byte{"stable": golden}}
		_, err := ReleaseForArtifact(ctx, s, pub, []string{"stable", "canary"}, "linux-arm64", lookupCurrent)
		var pe *PointerError
		if !errors.As(err, &pe) || pe.Fault != PointerUnreadable || pe.Key != "control/system/router/canary.json" ||
			pe.Channel != "canary" || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("err = %#v", err)
		}
	})

	t.Run("scoped key", func(t *testing.T) {
		var w map[string]any
		if err := json.Unmarshal(golden, &w); err != nil {
			t.Fatal(err)
		}
		w["grant"] = map[string]any{"payload": "e30=", "sig": "AA=="}
		body, _ := json.Marshal(w)
		s := &lookupStore{pointers: map[string][]byte{"stable": body}}
		_, err := ReleaseForArtifact(ctx, s, pub, stable, "linux-arm64", lookupCurrent)
		if pointerFault(err) != PointerScoped || !errors.Is(err, ErrBadSystemPointer) {
			t.Fatalf("err = %v, want scoped", err)
		}
	})

	t.Run("wrong channel", func(t *testing.T) {
		// The stable pointer's bytes, read as the canary channel's.
		s := &lookupStore{pointers: map[string][]byte{"canary": golden}}
		_, err := ReleaseForArtifact(ctx, s, pub, []string{"canary"}, "linux-arm64", lookupCurrent)
		var pe *PointerError
		if !errors.As(err, &pe) || pe.Fault != PointerInvalid || pe.Channel != "canary" {
			t.Fatalf("err = %v, want invalid for canary", err)
		}
	})

	t.Run("bad signature", func(t *testing.T) {
		var w map[string]string
		if err := json.Unmarshal(golden, &w); err != nil {
			t.Fatal(err)
		}
		sig, _ := base64.StdEncoding.DecodeString(w["sig"])
		sig[len(sig)-1] ^= 1
		flipped, _ := json.Marshal(map[string]string{"payload": w["payload"], "sig": base64.StdEncoding.EncodeToString(sig)})
		other := ed25519.NewKeyFromSeed(make([]byte, 32))
		otherSig := ed25519.Sign(other, []byte(w["payload"]))
		otherKey, _ := json.Marshal(map[string]string{"payload": w["payload"], "sig": base64.StdEncoding.EncodeToString(otherSig)})
		newline, _ := json.Marshal(map[string]string{"payload": w["payload"], "sig": w["sig"][:10] + "\n" + w["sig"][10:]})
		for name, body := range map[string][]byte{"flipped": flipped, "other key": otherKey, "line break in sig": newline} {
			s := &lookupStore{pointers: map[string][]byte{"stable": body}}
			if _, err := ReleaseForArtifact(ctx, s, pub, stable, "linux-arm64", lookupCurrent); pointerFault(err) != PointerSignature {
				t.Fatalf("%s: err = %v, want signature", name, err)
			}
		}
	})

	t.Run("cancelled channel", func(t *testing.T) {
		p, _ := json.MarshalIndent(map[string]any{"schema": 1, "component": "router", "channel": "stable",
			"cancellation_id": "c1", "spread": "5m0s", "promoted_at": "2026-11-09T12:00:00Z",
			"current": map[string]any{"version": "", "artifacts": map[string]any{}, "released_at": "0001-01-01T00:00:00Z"}}, "", "  ")
		s := &lookupStore{pointers: map[string][]byte{"stable": lookupSign(t, p)}}
		if _, err := ReleaseForArtifact(ctx, s, pub, stable, "linux-arm64", lookupCurrent); pointerFault(err) != PointerCancelled {
			t.Fatalf("err = %v, want cancelled", err)
		}
	})

	t.Run("a mapped version is returned as signed, suffix and all", func(t *testing.T) {
		s := &lookupStore{pointers: map[string][]byte{"stable": lookupSign(t, routerPayload(t, "v0.35.1-rc1", lookupCurrent, "stable", nil))}}
		got, err := ReleaseForArtifact(ctx, s, pub, stable, "linux-arm64", lookupCurrent)
		if err != nil || got != "v0.35.1-rc1" {
			t.Fatalf("got %q, %v", got, err)
		}
	})
}

// TestReleaseForArtifactDifferential is held-floor-sha-map's
// scripts/witness-pointer/diff_test.go for the Go verb: every signed case
// gets the tool's verdict from ReleaseForArtifact, and GetSystemPointer's
// own verdict still matches the "go" column (so the five conservative
// cases are exactly where the strict read adds a refusal).
func TestReleaseForArtifactDifferential(t *testing.T) {
	ctx := context.Background()
	pub := lookupPubKey(t)
	var cases map[string]struct{ Go, Tool string }
	if err := json.Unmarshal(lookupRead(t, filepath.Join(lookupDiffDir, "cases.json")), &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 29 {
		t.Fatalf("%d differential cases, want the branch's 29", len(cases))
	}
	conservative := 0
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			body := lookupRead(t, filepath.Join(lookupDiffDir, name+".json"))
			s := &lookupStore{pointers: map[string][]byte{"stable": body}}
			_, _, goErr := GetSystemPointer(ctx, s, pub, "router", "stable")
			if got := map[bool]string{true: "accept", false: "reject"}[goErr == nil]; got != c.Go {
				t.Fatalf("GetSystemPointer %s (%v), manifest says %s", got, goErr, c.Go)
			}
			version, err := ReleaseForArtifact(ctx, s, pub, []string{"stable"}, "linux-arm64", lookupCurrent)
			switch c.Tool {
			case "accept":
				if err != nil || version != "v0.35.1" {
					t.Fatalf("tool accepts; got %q, %v", version, err)
				}
			case "refuse":
				var pe *PointerError
				if !errors.As(err, &pe) {
					t.Fatalf("tool refuses the pointer; got %q, %v", version, err)
				}
			default:
				t.Fatalf("tool verdict %q", c.Tool)
			}
		})
		if c.Go == "accept" && c.Tool == "refuse" {
			conservative++
		}
	}
	if conservative != 5 {
		t.Fatalf("%d conservative cases, want 5", conservative)
	}
}

// replaceNth replaces the nth (1-based) occurrence of old in s.
func replaceNth(t *testing.T, s []byte, old, new string, n int) []byte {
	t.Helper()
	at := 0
	for i := 0; i < n; i++ {
		j := bytes.Index(s[at:], []byte(old))
		if j < 0 {
			t.Fatalf("occurrence %d of %q not found", n, old)
		}
		at += j
		if i < n-1 {
			at += len(old)
		}
	}
	out := append([]byte{}, s[:at]...)
	out = append(out, new...)
	return append(out, s[at+len(old):]...)
}

// TestReleaseForArtifactEscapedTimestamps: round 2's four cases on the
// floor branch (review F2.1). A JSON escape inside a timestamp reads as a
// valid time once unescaped, but Go's time.Time.UnmarshalJSON parses the
// raw token and refuses it. The tool must refuse all four positions.
func TestReleaseForArtifactEscapedTimestamps(t *testing.T) {
	ctx := context.Background()
	pub := lookupPubKey(t)
	full := lookupPayload(t, filepath.Join(lookupDiffDir, "accept-full.json"))
	esc := "\\" + "u002d" // an escaped "-"
	for name, payload := range map[string][]byte{
		"promoted_at":         replaceNth(t, full, `"promoted_at": "2026-11-09T13`, `"promoted_at": "2026`+esc+`11-09T13`, 1),
		"current released_at": replaceNth(t, full, `"released_at": "2026-11`, `"released_at": "2026`+esc+`11`, 1),
		"history released_at": replaceNth(t, full, `"released_at": "2026-11`, `"released_at": "2026`+esc+`11`, 2),
		"audit at":            replaceNth(t, full, `"at": "2026-11`, `"at": "2026`+esc+`11`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			var p map[string]any
			if err := json.Unmarshal(payload, &p); err != nil {
				t.Fatalf("the case is not JSON: %v", err)
			}
			s := &lookupStore{pointers: map[string][]byte{"stable": lookupSign(t, payload)}}
			if _, _, err := GetSystemPointer(ctx, s, pub, "router", "stable"); err == nil {
				t.Fatal("GetSystemPointer accepts an escaped timestamp")
			}
			if _, err := ReleaseForArtifact(ctx, s, pub, []string{"stable"}, "linux-arm64", lookupCurrent); pointerFault(err) != PointerInvalid {
				t.Fatalf("err = %v, want invalid", err)
			}
		})
	}
	// The unescaped original is accepted: the refusal is the escape's.
	s := &lookupStore{pointers: map[string][]byte{"stable": lookupSign(t, full)}}
	if v, err := ReleaseForArtifact(ctx, s, pub, []string{"stable"}, "linux-arm64", lookupCurrent); err != nil || v != "v0.35.1" {
		t.Fatalf("re-signed accept-full: %q, %v", v, err)
	}
}

// TestReleaseForArtifactConservative: the rest of the floor branch's
// conservative decoder, where Go's decoder is more lenient than the tool
// or reads a value differently. Each refuses as invalid.
func TestReleaseForArtifactConservative(t *testing.T) {
	ctx := context.Background()
	pub := lookupPubKey(t)
	base := string(routerPayload(t, "v0.35.1", lookupCurrent, "stable", nil))
	sub := func(old, new string) []byte {
		if !strings.Contains(base, old) {
			t.Fatalf("%q not in the base payload", old)
		}
		return []byte(strings.Replace(base, old, new, 1))
	}
	for name, payload := range map[string][]byte{
		"lone surrogate":              sub(`"source": "release:v0.35.1"`, `"source": "release:`+"\\ud800"+`"`),
		"invalid UTF-8 in a string":   sub(`"source": "release:v0.35.1"`, "\"source\": \"release:\xff\""),
		"comma fraction":              sub(`"promoted_at": "2026-11-09T12:00:00Z"`, `"promoted_at": "2026-11-09T12:00:00,5Z"`),
		"ten fraction digits":         sub(`"promoted_at": "2026-11-09T12:00:00Z"`, `"promoted_at": "2026-11-09T12:00:00.1234567890Z"`),
		"year zero":                   sub(`"released_at": "2026-11-09T12:00:00Z"`, `"released_at": "0000-11-09T12:00:00Z"`),
		"promoted before year one":    sub(`"promoted_at": "2026-11-09T12:00:00Z"`, `"promoted_at": "0001-01-01T00:30:00+01:00"`),
		"schema 1.0":                  sub(`"schema": 1`, `"schema": 1.0`),
		"null release_tag":            sub(`"release_tag": "v0.35.1"`, `"release_tag": null`),
		"null artifact":               sub(`"artifacts": {`, `"artifacts": {"linux-amd64": null,`),
		"artifact unknown field":      sub(`"sha256": "`+lookupCurrent+`"`, `"sha256": "`+lookupCurrent+`", "size": 1`),
		"artifact platform case pair": sub(`"artifacts": {`, `"artifacts": {"LINUX-ARM64": {"key": "x", "sha256": "y"},`),
		"payload cased field":         sub(`"schema": 1`, `"Schema": 1`),
		"payload with a BOM":          append([]byte("\xef\xbb\xbf"), base...),
	} {
		t.Run(name, func(t *testing.T) {
			s := &lookupStore{pointers: map[string][]byte{"stable": lookupSign(t, payload)}}
			if _, err := ReleaseForArtifact(ctx, s, pub, []string{"stable"}, "linux-arm64", lookupCurrent); pointerFault(err) != PointerInvalid {
				t.Fatalf("err = %v, want invalid", err)
			}
		})
	}
	// A valid surrogate pair is one character, as in Python: accepted.
	s := &lookupStore{pointers: map[string][]byte{"stable": lookupSign(t, sub(`"source": "release:v0.35.1"`, `"source": "release:`+"\\ud83d\\ude00"+`"`))}}
	if v, err := ReleaseForArtifact(ctx, s, pub, []string{"stable"}, "linux-arm64", lookupCurrent); err != nil || v != "v0.35.1" {
		t.Fatalf("surrogate pair: %q, %v", v, err)
	}

	// The wrapper: an extra field or a cased one is invalid, never scoped.
	golden := lookupRead(t, lookupGolden)
	var w map[string]any
	if err := json.Unmarshal(golden, &w); err != nil {
		t.Fatal(err)
	}
	for name, extra := range map[string]string{"note": "note", "cased grant": "Grant"} {
		m := map[string]any{"payload": w["payload"], "sig": w["sig"], extra: map[string]any{"payload": "e30=", "sig": "AA=="}}
		body, _ := json.Marshal(m)
		s := &lookupStore{pointers: map[string][]byte{"stable": body}}
		if _, err := ReleaseForArtifact(ctx, s, pub, []string{"stable"}, "linux-arm64", lookupCurrent); pointerFault(err) != PointerInvalid {
			t.Fatalf("wrapper %s: err = %v, want invalid", name, err)
		}
	}
}

// TestReleaseForArtifactNestingBound: the strict walk recurses, and
// json.Decoder.Token has no nesting limit, so a deeply nested wrapper or
// payload must refuse at maxPointerDepth, before any signature is read
// (the wrapper) or any field is typed (the payload), and quickly.
func TestReleaseForArtifactNestingBound(t *testing.T) {
	ctx := context.Background()
	pub := lookupPubKey(t)
	const n = 1 << 20
	deep := strings.Repeat("[", n) + strings.Repeat("]", n)
	payload := routerPayload(t, "v0.35.1", lookupCurrent, "stable", nil)
	nestedPayload := bytes.Replace(payload, []byte(`"source": "release:v0.35.1"`), []byte(`"source": `+deep), 1)
	for name, body := range map[string][]byte{
		"wrapper":           []byte(`{"payload": ` + deep + `, "sig": "AA=="}`),
		"wrapper top level": []byte(deep),
		"payload":           lookupSign(t, nestedPayload),
	} {
		t.Run(name, func(t *testing.T) {
			s := &lookupStore{pointers: map[string][]byte{"stable": body}}
			start := time.Now()
			_, err := ReleaseForArtifact(ctx, s, pub, []string{"stable"}, "linux-arm64", lookupCurrent)
			var pe *PointerError
			if !errors.As(err, &pe) || pe.Fault != PointerInvalid || !strings.Contains(err.Error(), "nested deeper than 64") {
				t.Fatalf("err = %v, want invalid for nesting", err)
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Fatalf("refusal took %s", d)
			}
		})
	}
	// The bound itself: 64 nested levels decode (a top-level object and
	// 63 arrays); a 65th refuses.
	at := strings.Repeat("[", 63) + strings.Repeat("]", 63)
	if _, err := strictJSON([]byte(`{"a": ` + at + `}`)); err != nil {
		t.Fatalf("depth 64: %v", err)
	}
	if _, err := strictJSON([]byte(`{"a": [` + at + `]}`)); err == nil {
		t.Fatal("depth 65 read")
	}
}
