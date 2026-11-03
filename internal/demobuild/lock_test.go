package demobuild

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestDemoLock(t *testing.T) {
	l := testLock(t)
	if l.GoVersion != "1.26.10" || l.Rastrillo.Path != "amadan.net/rastrillo/rastrillo" || l.Rastrillo.Version != "v0.30.2" || l.EntryPackage != "." {
		t.Fatalf("unexpected pins: %+v", l)
	}
	if len(l.Modules) != 28 || len(l.ModulesDigest()) != 64 {
		t.Fatalf("modules=%d digest=%s", len(l.Modules), l.ModulesDigest())
	}
	// Independently computed from the documented compact JSON serialization.
	if got := l.ModulesDigest(); got != "0875320b5f1ae3f37cfe2ab9275c1c327e53f408cdd9938038d2a8ccd50bbf73" {
		t.Fatalf("canonical digest changed: %s", got)
	}
	data, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Lock){
		"toolchain":        func(l *Lock) { l.GoVersion = "1.26.0" },
		"pin":              func(l *Lock) { l.Rastrillo.Version = "v0.30.1" },
		"entry":            func(l *Lock) { l.EntryPackage = "./..." },
		"prefix":           func(l *Lock) { l.ImportPrefixes = append(l.ImportPrefixes, "modernc.org/sqlite") },
		"duplicate-module": func(l *Lock) { l.Modules = append(l.Modules, l.Modules[0]) },
		"missing-framework": func(l *Lock) {
			l.Modules = slices.DeleteFunc(l.Modules, func(m Module) bool { return m.Path == l.Rastrillo.Path })
		},
		"sum":         func(l *Lock) { l.Modules[0].Sum = "h1:bad" },
		"gomod-sum":   func(l *Lock) { l.Modules[0].GoModSum = "" },
		"module-path": func(l *Lock) { l.Modules[0].Path = "../bad" },
		"version":     func(l *Lock) { l.Modules[0].Version = "latest" },
	} {
		t.Run(name, func(t *testing.T) {
			var bad Lock
			if err := json.Unmarshal(data, &bad); err != nil {
				t.Fatal(err)
			}
			mutate(&bad)
			b, _ := json.Marshal(bad)
			if _, err := ReadLock(bytes.NewReader(b)); err == nil {
				t.Fatal("accepted invalid lock")
			}
			if _, _, err := ValidateSource(bytes.NewReader(nil), bad); err != ErrLock {
				t.Fatalf("unvalidated lock: %v", err)
			}
		})
	}
	for _, bad := range []string{
		string(data) + "{}", strings.Replace(string(data), "{", `{"bundle_sha256":"abc",`, 1),
		strings.Replace(string(data), "{", `{"go_version":"1.26.10",`, 1), "null", "{}",
		strings.Replace(string(data), "{", `{"GO_VERSION":"1.26.10",`, 1),
	} {
		if _, err := ReadLock(strings.NewReader(bad)); err == nil {
			t.Fatal("accepted ambiguous JSON")
		}
	}
	shuffled := l
	shuffled.Modules = slices.Clone(l.Modules)
	slices.Reverse(shuffled.Modules)
	if shuffled.ModulesDigest() != l.ModulesDigest() {
		t.Fatal("digest depends on module order")
	}
	for _, mutate := range []func(*Lock){
		func(l *Lock) { l.GoVersion += "x" }, func(l *Lock) { l.Rastrillo.Version += "x" },
		func(l *Lock) { l.EntryPackage += "x" }, func(l *Lock) { l.ImportPrefixes = []string{"example.com"} },
		func(l *Lock) { l.Modules[0].Version += "x" }, func(l *Lock) { l.Modules[0].Sum += "x" },
		func(l *Lock) { l.Modules[0].GoModSum += "x" },
	} {
		var other Lock
		json.Unmarshal(data, &other)
		mutate(&other)
		if other.ModulesDigest() == l.ModulesDigest() {
			t.Fatal("digest omitted a field")
		}
	}
}
