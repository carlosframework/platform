package inferencebox

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/wire"
)

// testGID stands in for group carlos-inference, which test machines lack.
const testGID = 4242

// withOwner makes every key file look owned by uid:gid, with group
// carlos-inference at testGID. Tests cannot chown to root.
func withOwner(t *testing.T, uid, gid int) {
	t.Helper()
	prevOwner, prevGID := ownerOf, inferenceGID
	ownerOf = func(os.FileInfo) (int, int, bool) { return uid, gid, true }
	inferenceGID = func() (int, bool) { return testGID, true }
	t.Cleanup(func() { ownerOf, inferenceGID = prevOwner, prevGID })
}

// rootOwned is the owner every good key file has.
func rootOwned(t *testing.T) { withOwner(t, 0, testGID) }

var fullCaps = wire.Caps{
	DeveloperRole:        true,
	PromptCacheKey:       true,
	PromptCacheRetention: true,
	StoreFalse:           true,
	ReasoningEcho:        []string{"reasoning_content", "reasoning", "reasoning_text"},
	MaxTokensField:       "max_tokens",
}

// doc is a key file with one vendor, openai, as JSON.
func doc(t *testing.T, baseURL, key string, caps *wire.Caps) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"v": 1,
		"vendors": map[string]any{
			"openai": map[string]any{"base_url": baseURL, "key": key, "caps": caps},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// keyAt is the syntax refusal for doc(https://a.example, key, fullCaps):
// the offset of the key's value.
func keyAt(t *testing.T, key string) func(p string) string {
	t.Helper()
	body := doc(t, "https://a.example", key, &fullCaps)
	enc, err := json.Marshal(key)
	if err != nil {
		t.Fatal(err)
	}
	at := strings.Index(body, `"key":`+string(enc))
	if at < 0 {
		t.Fatalf("no key in %s", body)
	}
	at += len(`"key":`)
	return func(p string) string { return fmt.Sprintf(msgKeySyntax, p, at) }
}

// writeFile writes body at path with exactly mode, through a rename, so
// every rewrite is a new inode as an editor's save is.
func writeFile(t *testing.T, path, body string, mode fs.FileMode) {
	t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tmp, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

func keyFilePath(t *testing.T) string { return filepath.Join(t.TempDir(), "vendor-key") }

func TestKeyFileLoads(t *testing.T) {
	rootOwned(t)
	p := keyFilePath(t)
	body := `{"v":1,"vendors":{
		"openai":{"base_url":"https://api.openai.com/v1","key":"k-one","caps":{}},
		"fake":{"base_url":"http://127.0.0.1:9911/v1","key":"k-two","caps":{"max_tokens_field":"max_tokens"}},
		"local":{"base_url":"http://localhost:9912","key":"k-three","caps":{}},
		"v6":{"base_url":"http://[::1]:9913","key":"k-four","caps":{}}}}`
	writeFile(t, p, body, 0o640)
	k, err := LoadKeyFile(p)
	if err != nil {
		t.Fatalf("LoadKeyFile: %v", err)
	}
	if got, want := k.Names(), []string{"fake", "local", "openai", "v6"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Names = %v, want %v", got, want)
	}
	if got := k.BaseURL("fake"); got != "http://127.0.0.1:9911/v1" {
		t.Fatalf("BaseURL(fake) = %q", got)
	}
	if got := k.Key("openai")(); got != "k-one" {
		t.Fatalf("Key(openai) = %q", got)
	}
	if got := k.Caps("fake").MaxTokensField; got != "max_tokens" {
		t.Fatalf("Caps(fake).MaxTokensField = %q", got)
	}
	if got := k.Key("absent")(); got != "" {
		t.Fatalf("Key(absent) = %q, want empty", got)
	}
	// 64 KiB exactly is allowed.
	padded := body + strings.Repeat(" ", maxKeyFileBytes-len(body))
	writeFile(t, p, padded, 0o640)
	if _, err := LoadKeyFile(p); err != nil {
		t.Fatalf("a 64 KiB file: %v", err)
	}
}

// TestKeyFileRefuses: one case per check, each the approved line.
func TestKeyFileRefuses(t *testing.T) {
	good := func(t *testing.T) string { return doc(t, "https://api.openai.com/v1", "k-good", &fullCaps) }
	syntaxAt := func(body string) int64 {
		var se *json.SyntaxError
		if err := json.Unmarshal([]byte(body), new(any)); !errors.As(err, &se) {
			panic(fmt.Sprintf("%q is valid JSON", body))
		}
		return se.Offset
	}
	truncated := `{"v":1,"vendors":{"openai":{"key":"k-`
	trailing := `{"v":1,"vendors":{}} {}`
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, p string)
		want  func(p string) string
	}{
		{"missing", func(t *testing.T, p string) {},
			func(p string) string { return fmt.Sprintf(msgKeyMissing, p) }},
		{"world-readable", func(t *testing.T, p string) { writeFile(t, p, good(t), 0o644) },
			func(p string) string { return fmt.Sprintf(msgKeyMode, p, fs.FileMode(0o644)) }},
		{"group-writable", func(t *testing.T, p string) { writeFile(t, p, good(t), 0o660) },
			func(p string) string { return fmt.Sprintf(msgKeyMode, p, fs.FileMode(0o660)) }},
		{"setgid", func(t *testing.T, p string) {
			writeFile(t, p, good(t), 0o640)
			if err := os.Chmod(p, 0o640|fs.ModeSetgid); err != nil {
				t.Fatal(err)
			}
		}, func(p string) string { return fmt.Sprintf(msgKeyMode, p, 0o640|fs.ModeSetgid) }},
		{"a symlink to a good file", func(t *testing.T, p string) {
			real := p + ".real"
			writeFile(t, real, good(t), 0o640)
			if err := os.Symlink(real, p); err != nil {
				t.Fatal(err)
			}
		}, func(p string) string {
			fi, _ := os.Lstat(p)
			return fmt.Sprintf(msgKeyMode, p, fi.Mode())
		}},
		{"a directory", func(t *testing.T, p string) {
			if err := os.Mkdir(p, 0o750); err != nil {
				t.Fatal(err)
			}
		}, func(p string) string {
			fi, _ := os.Lstat(p)
			return fmt.Sprintf(msgKeyMode, p, fi.Mode())
		}},
		{"owner not root", func(t *testing.T, p string) {
			writeFile(t, p, good(t), 0o640)
			withOwner(t, 1000, testGID)
		}, func(p string) string { return fmt.Sprintf(msgKeyOwner, p, "1000:4242") }},
		{"group not carlos-inference", func(t *testing.T, p string) {
			writeFile(t, p, good(t), 0o640)
			withOwner(t, 0, 999)
		}, func(p string) string { return fmt.Sprintf(msgKeyOwner, p, "0:999") }},
		{"owner unreadable", func(t *testing.T, p string) {
			writeFile(t, p, good(t), 0o640)
			rootOwned(t)
			ownerOf = func(os.FileInfo) (int, int, bool) { return 0, 0, false }
		}, func(p string) string { return fmt.Sprintf(msgKeyOwner, p, "unknown") }},
		{"no group carlos-inference", func(t *testing.T, p string) {
			writeFile(t, p, good(t), 0o640)
			rootOwned(t)
			inferenceGID = func() (int, bool) { return 0, false }
		}, func(p string) string { return fmt.Sprintf(msgKeyOwner, p, "0:4242") }},
		{"64 KiB + 1", func(t *testing.T, p string) {
			body := good(t)
			writeFile(t, p, body+strings.Repeat(" ", maxKeyFileBytes+1-len(body)), 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyTooLarge, p) }},
		{"not JSON", func(t *testing.T, p string) { writeFile(t, p, truncated, 0o640) },
			func(p string) string { return fmt.Sprintf(msgKeySyntax, p, len(truncated)) }},
		{"bad JSON", func(t *testing.T, p string) { writeFile(t, p, `{"v":1,}`, 0o640) },
			func(p string) string { return fmt.Sprintf(msgKeySyntax, p, syntaxAt(`{"v":1,}`)) }},
		{"empty file", func(t *testing.T, p string) { writeFile(t, p, "", 0o640) },
			func(p string) string { return fmt.Sprintf(msgKeySyntax, p, 0) }},
		{"trailing data", func(t *testing.T, p string) { writeFile(t, p, trailing, 0o640) },
			func(p string) string { return fmt.Sprintf(msgKeySyntax, p, len(`{"v":1,"vendors":{}} `)) }},
		{"wrong type", func(t *testing.T, p string) { writeFile(t, p, `{"v":"1"}`, 0o640) },
			func(p string) string { return fmt.Sprintf(msgKeySyntax, p, len(`{"v":"1"`)) }},
		{"unknown field", func(t *testing.T, p string) {
			writeFile(t, p, `{"v":1,"vendors":{},"extra":true}`, 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyUnknownField, p, `"extra"`) }},
		{"unknown field in a vendor", func(t *testing.T, p string) {
			writeFile(t, p, `{"v":1,"vendors":{"openai":{"base_url":"https://a.example","key":"k","caps":{},"model":"x"}}}`, 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyUnknownField, p, `"model"`) }},
		{"unknown field inside caps", func(t *testing.T, p string) {
			writeFile(t, p, `{"v":1,"vendors":{"openai":{"base_url":"https://a.example","key":"k","caps":{"temperature":true}}}}`, 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyUnknownField, p, `"temperature"`) }},
		{"v 2", func(t *testing.T, p string) {
			writeFile(t, p, strings.Replace(good(t), `"v":1`, `"v":2`, 1), 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyVersion, p) }},
		{"v absent", func(t *testing.T, p string) {
			writeFile(t, p, `{"vendors":{"openai":{"base_url":"https://a.example","key":"k","caps":{}}}}`, 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyVersion, p) }},
		{"no vendors", func(t *testing.T, p string) { writeFile(t, p, `{"v":1,"vendors":{}}`, 0o640) },
			func(p string) string { return fmt.Sprintf(msgKeyNoVendors, p) }},
		{"vendors absent", func(t *testing.T, p string) { writeFile(t, p, `{"v":1}`, 0o640) },
			func(p string) string { return fmt.Sprintf(msgKeyNoVendors, p) }},
		{"bad name", func(t *testing.T, p string) {
			writeFile(t, p, `{"v":1,"vendors":{"Open AI":{"base_url":"https://a.example","key":"k","caps":{}}}}`, 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyBadName, p, `"Open AI"`) }},
		{"name too long", func(t *testing.T, p string) {
			long := strings.Repeat("a", 33)
			writeFile(t, p, `{"v":1,"vendors":{"`+long+`":{"base_url":"https://a.example","key":"k","caps":{}}}}`, 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyBadName, p, strconv.Quote(strings.Repeat("a", 33))) }},
		{"empty key", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "https://api.openai.com/v1", "", &fullCaps), 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyEmptyKey, p, "openai") }},
		{"blank key", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "https://api.openai.com/v1", " \n", &fullCaps), 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyEmptyKey, p, "openai") }},
		{"caps absent", func(t *testing.T, p string) {
			writeFile(t, p, `{"v":1,"vendors":{"openai":{"base_url":"https://a.example","key":"k"}}}`, 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyNoCaps, p, "openai") }},
		{"caps null", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "https://api.openai.com/v1", "k", nil), 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyNoCaps, p, "openai") }},
		{"bad max_tokens_field", func(t *testing.T, p string) {
			c := fullCaps
			c.MaxTokensField = "max_output_tokens"
			writeFile(t, p, doc(t, "https://api.openai.com/v1", "k", &c), 0o640)
		}, func(p string) string {
			c := fullCaps
			c.MaxTokensField = "max_output_tokens"
			return fmt.Sprintf(msgKeyBadCaps, p, "openai", c.Validate().Error())
		}},
		{"unknown reasoning_echo entry", func(t *testing.T, p string) {
			c := fullCaps
			c.ReasoningEcho = []string{"reasoning", "thinking"}
			writeFile(t, p, doc(t, "https://api.openai.com/v1", "k", &c), 0o640)
		}, func(p string) string {
			c := fullCaps
			c.ReasoningEcho = []string{"reasoning", "thinking"}
			return fmt.Sprintf(msgKeyBadCaps, p, "openai", c.Validate().Error())
		}},
		// A key plan 1's adapter could never send is refused at load, at the
		// byte where its value starts (controller ruling, fix round 1).
		{"control byte in the key", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "https://a.example", "sk-ab\x01cd", &fullCaps), 0o640)
		}, keyAt(t, "sk-ab\x01cd")},
		{"newline at the end of the key", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "https://a.example", "sk-abcd\n", &fullCaps), 0o640)
		}, keyAt(t, "sk-abcd\n")},
		{"space in the key", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "https://a.example", "sk-ab cd", &fullCaps), 0o640)
		}, keyAt(t, "sk-ab cd")},
		{"non-ASCII in the key", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "https://a.example", "sk-abécd", &fullCaps), 0o640)
		}, keyAt(t, "sk-abécd")},
		{"zero-width space in the key", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "https://a.example", "sk-ab​cd", &fullCaps), 0o640)
		}, keyAt(t, "sk-ab​cd")},
		{"key over 4096 bytes", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "https://a.example", strings.Repeat("k", 4097), &fullCaps), 0o640)
		}, keyAt(t, strings.Repeat("k", 4097))},
		{"bad key after spaces, written twice", func(t *testing.T, p string) {
			writeFile(t, p, `{"v":1,"vendors":{"openai":{"key":"ok","base_url":"https://a.example","caps":{},"key" :  "b\u0000d"}}}`, 0o640)
		}, func(p string) string {
			body := `{"v":1,"vendors":{"openai":{"key":"ok","base_url":"https://a.example","caps":{},"key" :  "b\u0000d"}}}`
			return fmt.Sprintf(msgKeySyntax, p, strings.Index(body, `"b\u0000d"`))
		}},
		// A field name is echoed at most 64 bytes, as wire.EchoName cuts it,
		// so a key pasted in as a name never shows whole.
		{"long unknown field", func(t *testing.T, p string) {
			writeFile(t, p, `{"v":1,"`+strings.Repeat("x", 64)+`SECRETTAIL":1}`, 0o640)
		}, func(p string) string {
			return fmt.Sprintf(msgKeyUnknownField, p, `"`+strings.Repeat("x", 64)+`"`)
		}},
		{"http to a public host", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "http://api.openai.com/v1", "k", &fullCaps), 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyBadBaseURL, p, "openai") }},
		{"http to a private address", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "http://10.0.0.5:8080/v1", "k", &fullCaps), 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyBadBaseURL, p, "openai") }},
		{"no scheme", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "api.openai.com/v1", "k", &fullCaps), 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyBadBaseURL, p, "openai") }},
		{"empty base_url", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "", "k", &fullCaps), 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyBadBaseURL, p, "openai") }},
		{"credentials in base_url", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "https://user:pw@api.openai.com/v1", "k", &fullCaps), 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyBadBaseURL, p, "openai") }},
		{"query in base_url", func(t *testing.T, p string) {
			writeFile(t, p, doc(t, "https://api.openai.com/v1?x=1", "k", &fullCaps), 0o640)
		}, func(p string) string { return fmt.Sprintf(msgKeyBadBaseURL, p, "openai") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rootOwned(t)
			p := keyFilePath(t)
			tc.setup(t, p)
			k, err := LoadKeyFile(p)
			if err == nil {
				t.Fatalf("LoadKeyFile = %v, want a refusal", k)
			}
			if want := tc.want(p); err.Error() != want {
				t.Fatalf("refusal\n got %q\nwant %q", err.Error(), want)
			}
		})
	}
}

// TestKeyFileNeverPrintsKey: no refusal and no formatting of a loaded
// KeyFile or VendorEntry shows a key byte.
func TestKeyFileNeverPrintsKey(t *testing.T) {
	rootOwned(t)
	// The key's ^, | and ~ appear in no path and no approved line, so even
	// one quoted key byte (a decoder's "invalid character '^'") shows.
	const secret = "sk-SECRET-7f3a9c^|~"
	leaks := func(s string) bool {
		return strings.Contains(s, "SECRET") || strings.Contains(s, "7f3a9c") || strings.ContainsAny(s, "^|~") ||
			strings.Contains(strings.ToLower(s), hex.EncodeToString([]byte("SECRET")))
	}
	p := keyFilePath(t)
	for _, body := range []string{
		`{"v":1,"vendors":{"openai":{"key":"` + secret,                                   // truncated inside the key
		`{"v":1,"vendors":{"openai":{"key":"` + secret + `"`,                             // truncated after it
		`{"v":1,"vendors":{"openai":{"key":"` + secret + `",}}}`,                         // bad JSON after it
		`{"v":1,"vendors":{"openai":{"key":"sk-SECRET\^"}}}`,                             // a bad escape, quoted by the decoder
		`{"v":1,"vendors":{"openai":{"key":"sk-SECRET` + "\x01" + `"}}}`,                 // a control byte in the string
		`{"v":1,"vendors":{"openai":{"key":"sk-SECRET"^}}}`,                              // a stray key byte after the string
		`{"v":1,"vendors":{"openai":{"key":7123456789,"base_url":"https://a.example"}}}`, // a number where the key goes
		`{"v":1,"vendors":{"openai":{"key":["` + secret + `"]}}}`,                        // an array where the key goes
		`{"v":2,"vendors":{"openai":{"base_url":"https://a.example","key":"` + secret + `","caps":{}}}}`,
		`{"v":1,"vendors":{"openai":{"base_url":"http://a.example","key":"` + secret + `","caps":{}}}}`,
		`{"v":1,"vendors":{"openai":{"base_url":"https://a.example","key":"` + secret + `","caps":{"max_tokens_field":"x"}}}}`,
		`{"v":1,"vendors":{"openai":{"base_url":"https://a.example","key":"` + secret + `"}}}`,
	} {
		writeFile(t, p, body, 0o640)
		_, err := LoadKeyFile(p)
		if err == nil {
			t.Fatalf("%s: loaded", body)
		}
		if leaks(err.Error()) || strings.Contains(err.Error(), "7123456789") {
			t.Errorf("refusal shows a key byte: %q", err.Error())
		}
	}
	writeFile(t, p, doc(t, "https://a.example", secret, &fullCaps), 0o640)
	k, err := LoadKeyFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var e VendorEntry
	if err := json.Unmarshal([]byte(`{"base_url":"https://a.example","key":"`+secret+`","caps":{}}`), &e); err != nil {
		t.Fatal(err)
	}
	m := map[string]VendorEntry{"openai": e}
	// A KeyFile value, and one inside a struct where fmt can reach it only
	// by reflection (Astra R1 #1).
	kv := *k
	wrapped := struct{ kf KeyFile }{kv}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d"} {
		for name, v := range map[string]any{
			"*KeyFile": k, "KeyFile": kv, "wrapped KeyFile": wrapped, "wrapped *KeyFile": struct{ kf *KeyFile }{k},
			"VendorEntry": e, "*VendorEntry": &e, "map": m,
		} {
			if s := fmt.Sprintf(verb, v); leaks(s) {
				t.Errorf("%s of %s shows the key: %s", verb, name, s)
			}
		}
	}
	for name, s := range map[string]string{
		"Sprint":               fmt.Sprint(k, kv, wrapped, e),
		"Sprintln":             fmt.Sprintln(k, kv, wrapped, e),
		"KeyFile.String":       k.String(),
		"KeyFile.GoString":     k.GoString(),
		"VendorEntry.String":   e.String(),
		"VendorEntry.GoString": e.GoString(),
		"Errorf of a KeyFile":  fmt.Errorf("x %v %+v %#v %s", kv, kv, kv, kv).Error(),
		"Errorf of an entry":   fmt.Errorf("x %v %+v %#v %s", e, e, e, e).Error(),
	} {
		if leaks(s) {
			t.Errorf("%s shows the key: %s", name, s)
		}
	}
}

func TestKeyFileCapsRoundTrip(t *testing.T) {
	rootOwned(t)
	p := keyFilePath(t)
	writeFile(t, p, doc(t, "https://api.openai.com/v1", "k", &fullCaps), 0o640)
	k, err := LoadKeyFile(p)
	if err != nil {
		t.Fatal(err)
	}
	got := k.Caps("openai")
	if !reflect.DeepEqual(got, fullCaps) {
		t.Fatalf("Caps = %+v, want %+v", got, fullCaps)
	}
	// The caller's copy is its own.
	got.ReasoningEcho[0] = "changed"
	if again := k.Caps("openai"); !reflect.DeepEqual(again, fullCaps) {
		t.Fatalf("Caps shares its slice: %+v", again)
	}
}

// TestKeyFileLiteralFixture (P2-3): a literal file in R18's spelling loads
// to a Go literal, and a Go field name instead of the tag is refused.
func TestKeyFileLiteralFixture(t *testing.T) {
	rootOwned(t)
	raw, err := os.ReadFile("testdata/vendor-key.json")
	if err != nil {
		t.Fatal(err)
	}
	p := keyFilePath(t)
	writeFile(t, p, string(raw), 0o640)
	k, err := LoadKeyFile(p)
	if err != nil {
		t.Fatalf("LoadKeyFile: %v", err)
	}
	want := wire.Caps{
		DeveloperRole:        true,
		PromptCacheKey:       true,
		PromptCacheRetention: true,
		StoreFalse:           true,
		ReasoningEcho:        []string{"reasoning_content", "reasoning_text"},
		MaxTokensField:       "max_tokens",
	}
	if got := k.Caps("openai"); !reflect.DeepEqual(got, want) {
		t.Fatalf("Caps = %+v, want %+v", got, want)
	}
	if got := k.BaseURL("openai"); got != "https://api.openai.com/v1" {
		t.Fatalf("BaseURL = %q", got)
	}
	if got := k.Key("openai")(); got != "sk-fixture-not-a-real-key" {
		t.Fatalf("Key = %q", got)
	}
	goName := strings.Replace(string(raw), `"developer_role"`, `"DeveloperRole"`, 1)
	if goName == string(raw) {
		t.Fatal("fixture has no developer_role")
	}
	writeFile(t, p, goName, 0o640)
	_, err = LoadKeyFile(p)
	if want := fmt.Sprintf(msgKeyUnknownField, p, `"DeveloperRole"`); err == nil || err.Error() != want {
		t.Fatalf("Go field name: %v, want %q", err, want)
	}
}

// logRecorder collects Watch's lines.
type logRecorder struct {
	mu    sync.Mutex
	lines []string
	all   []string
}

func (r *logRecorder) logf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	line := fmt.Sprintf(format, args...)
	r.lines = append(r.lines, line)
	r.all = append(r.all, line)
}

// take returns the lines logged since the last take.
func (r *logRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.lines
	r.lines = nil
	return out
}

func TestKeyFileWatchReloads(t *testing.T) {
	rootOwned(t)
	p := keyFilePath(t)
	writeFile(t, p, doc(t, "https://api.openai.com/v1", "k-one", &fullCaps), 0o640)
	k, err := LoadKeyFile(p)
	if err != nil {
		t.Fatal(err)
	}
	key := k.Key("openai")

	ctx, cancel := context.WithCancel(context.Background())
	tick := make(chan time.Time)
	var rec logRecorder
	done := make(chan struct{})
	go func() {
		defer close(done)
		k.Watch(ctx, tick, rec.logf)
	}()
	defer func() {
		cancel()
		<-done
	}()
	// step sends two ticks on an unbuffered channel: Watch takes the second
	// only after it has handled the first.
	step := func() {
		tick <- time.Time{}
		tick <- time.Time{}
	}

	step()
	if lines := rec.take(); len(lines) != 0 || key() != "k-one" {
		t.Fatalf("no change: key %q, lines %q", key(), lines)
	}

	writeFile(t, p, doc(t, "https://api.openai.com/v1", "k-two", &fullCaps), 0o640)
	step()
	if lines := rec.take(); len(lines) != 0 {
		t.Fatalf("a key rotation logged %q", lines)
	}
	if got := key(); got != "k-two" {
		t.Fatalf("after a rewrite the key is %q, want k-two", got)
	}

	// A bad rewrite keeps the loaded key and logs one ALERT line, however
	// many ticks pass.
	writeFile(t, p, doc(t, "https://api.openai.com/v1", "k-bad", &fullCaps), 0o644)
	step()
	step()
	lines := rec.take()
	wantAlert := fmt.Sprintf(msgKeyAlert, p, fmt.Sprintf(msgKeyMode, p, fs.FileMode(0o644)))
	if len(lines) != 1 || lines[0] != wantAlert {
		t.Fatalf("bad rewrite logged %q, want one line %q", lines, wantAlert)
	}
	if !strings.HasPrefix(lines[0], "ALERT: ") {
		t.Fatalf("alert %q has no ALERT: prefix", lines[0])
	}
	if got := key(); got != "k-two" {
		t.Fatalf("after a bad rewrite the key is %q, want k-two", got)
	}

	// A caps-only change is logged once as restart to apply and ignored.
	other := fullCaps
	other.StoreFalse = false
	other.ReasoningEcho = []string{"reasoning"}
	writeFile(t, p, doc(t, "https://api.openai.com/v1", "k-two", &other), 0o640)
	step()
	step()
	lines = rec.take()
	if want := fmt.Sprintf(msgKeyRestart, p, "openai"); len(lines) != 1 || lines[0] != want {
		t.Fatalf("caps change logged %q, want one line %q", lines, want)
	}
	if got := k.Caps("openai"); !reflect.DeepEqual(got, fullCaps) {
		t.Fatalf("caps reloaded: %+v", got)
	}
	if got := key(); got != "k-two" {
		t.Fatalf("key %q after a caps change", got)
	}

	// A new base_url with a new key: the key would go to the old URL, so
	// neither applies until a restart.
	writeFile(t, p, doc(t, "https://other.example/v1", "k-three", &fullCaps), 0o640)
	step()
	lines = rec.take()
	if want := fmt.Sprintf(msgKeyRestart, p, "openai"); len(lines) != 1 || lines[0] != want {
		t.Fatalf("base_url change logged %q, want one line %q", lines, want)
	}
	if got, base := key(), k.BaseURL("openai"); got != "k-two" || base != "https://api.openai.com/v1" {
		t.Fatalf("after a base_url change: key %q, base_url %q", got, base)
	}

	// An added vendor is logged and ignored; the existing key still rotates.
	writeFile(t, p, `{"v":1,"vendors":{
		"openai":{"base_url":"https://api.openai.com/v1","key":"k-four","caps":`+capsJSON(t, fullCaps)+`},
		"newco":{"base_url":"https://newco.example","key":"k-new","caps":{}}}}`, 0o640)
	step()
	lines = rec.take()
	if want := fmt.Sprintf(msgKeyRestart, p, "newco"); len(lines) != 1 || lines[0] != want {
		t.Fatalf("added vendor logged %q, want one line %q", lines, want)
	}
	if got := key(); got != "k-four" {
		t.Fatalf("key %q, want k-four", got)
	}
	if names := k.Names(); !reflect.DeepEqual(names, []string{"openai"}) || k.Key("newco")() != "" {
		t.Fatalf("added vendor applied: names %v", names)
	}

	// A removed file is one ALERT; the key stays.
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	step()
	step()
	lines = rec.take()
	if want := fmt.Sprintf(msgKeyAlert, p, fmt.Sprintf(msgKeyMissing, p)); len(lines) != 1 || lines[0] != want {
		t.Fatalf("removed file logged %q, want one line %q", lines, want)
	}
	if got := key(); got != "k-four" {
		t.Fatalf("key %q after the file went", got)
	}
	// Back again, good: the key loads.
	writeFile(t, p, doc(t, "https://api.openai.com/v1", "k-five", &fullCaps), 0o640)
	step()
	if lines := rec.take(); len(lines) != 0 || key() != "k-five" {
		t.Fatalf("file back: key %q, lines %q", key(), lines)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for _, l := range rec.all {
		for _, secret := range []string{"k-one", "k-two", "k-bad", "k-three", "k-four", "k-new", "k-five"} {
			if strings.Contains(l, secret) {
				t.Fatalf("a log line shows a key: %q", l)
			}
		}
	}
}

// TestKeyFileWatchStops: Watch returns when ctx ends or tick closes.
func TestKeyFileWatchStops(t *testing.T) {
	rootOwned(t)
	p := keyFilePath(t)
	writeFile(t, p, doc(t, "https://api.openai.com/v1", "k", &fullCaps), 0o640)
	k, err := LoadKeyFile(p)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	k.Watch(ctx, make(chan time.Time), func(string, ...any) {})
	tick := make(chan time.Time)
	close(tick)
	k.Watch(context.Background(), tick, func(string, ...any) {})
}

func capsJSON(t *testing.T, c wire.Caps) string {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
