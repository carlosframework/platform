package execsandbox

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestRunscLock(t *testing.T) {
	const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	wantPaths := []string{"gvisor-bin/gvisor-proc-umounter", "gvisor-bin/gvisor-sentry-prewarmer", "gvisor-bin/gvisor_sentry", "gvisor-bin/runsc-fd-parking", "runsc"}
	synthetic := RunscPin{SHA256: digest}
	for _, path := range wantPaths {
		synthetic.Files = append(synthetic.Files, RunscFile{Path: path, SHA256: digest})
	}
	const stableID = "6a1af9dfd38731b99f8ca28f91b1df1ee0ed0fef7486c26d6f649fa4ab95aec3"
	if synthetic.SetID() != stableID {
		t.Fatalf("canonical set ID = %s", synthetic.SetID())
	}
	if got := RunscObjectKey("linux-arm64", synthetic, "runsc"); got != "bootstrap/router/runsc-"+stableID+"/runsc-linux-arm64" {
		t.Fatalf("rev 5.2 object key: %s", got)
	}
	lock, err := LoadRunscLock()
	if err != nil {
		t.Fatal(err)
	}
	if lock.Release != "release-20261102.0" || len(lock.Platforms) != 2 {
		t.Fatalf("%+v", lock)
	}
	for _, platform := range []string{"linux-arm64", "linux-amd64"} {
		pin, err := RunscFor(platform)
		if err != nil {
			t.Fatal(err)
		}
		wantID := map[string]string{
			"linux-amd64": "b9f99c21c8c4eab387ca926cc073d93a7f4be25a76e0d4cc60947d9f87722437",
			"linux-arm64": "ef62daddb0405a6f30c3a23aea89d4c9b1f2dfe38a6bf59f8e8caad76bf1ff00",
		}[platform]
		if pin.SetID() != wantID {
			t.Fatalf("%s set ID: %s", platform, pin.SetID())
		}
		var paths []string
		for _, file := range pin.Files {
			paths = append(paths, file.Path)
		}
		if !reflect.DeepEqual(paths, wantPaths) {
			t.Fatalf("members: %v", paths)
		}
		if RunscDir(pin) != "/opt/carlos/runsc/"+pin.SetID() || RunscPath(pin) != RunscDir(pin)+"/runsc" {
			t.Fatal("runtime path")
		}
		for member, asset := range map[string]string{"runsc": "runsc", "gvisor-bin/gvisor_sentry": "gvisor-sentry", "gvisor-bin/runsc-fd-parking": "runsc-fd-parking", "gvisor-bin/gvisor-proc-umounter": "gvisor-proc-umounter", "gvisor-bin/gvisor-sentry-prewarmer": "gvisor-sentry-prewarmer"} {
			if RunscObjectKey(platform, pin, member) != "bootstrap/router/runsc-"+pin.SetID()+"/"+asset+"-"+platform {
				t.Fatalf("object key for %s", member)
			}
		}
		for _, member := range []string{"", "../runsc", "/runsc", "gvisor-bin/checkpointgofer", "gvisor-bin/runsc-metric-server", "containerd-shim-runsc-v1"} {
			if RunscObjectKey(platform, pin, member) != "" {
				t.Fatalf("unexpected member %s", member)
			}
		}
	}
	if _, err := RunscFor("darwin-arm64"); err == nil {
		t.Fatal("unsupported platform")
	}
	raw, err := json.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}
	base := string(raw)
	cases := map[string]string{
		"duplicate platform":   strings.Replace(base, `"platforms":{`, `"platforms":{"linux-arm64":{},`, 1),
		"duplicate field":      strings.Replace(base, `"release":`, `"release":"release-20261102.0","release":`, 1),
		"unknown field":        strings.Replace(base, `"release":`, `"extra":true,"release":`, 1),
		"unknown pin field":    strings.Replace(base, `"sha256":`, `"extra":true,"sha256":`, 1),
		"case alias":           strings.Replace(base, `"release":`, `"Release":`, 1),
		"unknown platform":     strings.Replace(base, `"linux-arm64":`, `"freebsd-arm64":`, 1),
		"uppercase pin field":  strings.Replace(base, `"sha256":`, `"SHA256":`, 1),
		"trailing":             base + ` {}`,
		"http":                 strings.Replace(base, "https://", "http://", 1),
		"latest":               strings.ReplaceAll(base, "/20261102.0/", "/latest/"),
		"other release":        strings.Replace(base, "/20261102.0/", "/20261101.0/", 1),
		"short digest":         strings.Replace(base, lock.Platforms["linux-arm64"].SHA256, "abc", 1),
		"uppercase digest":     strings.Replace(base, lock.Platforms["linux-arm64"].SHA256, strings.ToUpper(lock.Platforms["linux-arm64"].SHA256), 1),
		"short archive digest": strings.Replace(base, lock.Platforms["linux-arm64"].TarballSHA512, "abc", 1),
		"wrong architecture":   strings.Replace(base, "/aarch64/", "/x86_64/", 1),
		"member key alias":     strings.Replace(base, `"path":`, `"Path":`, 1),
		"duplicate member key": strings.Replace(base, `"path":`, `"path":"runsc","path":`, 1),
		"unknown member key":   strings.Replace(base, `"path":`, `"extra":0,"path":`, 1),
		"files object":         strings.Replace(base, `"files":[`, `"files":{`, 1),
	}
	for name, mutate := range map[string]func(*RunscPin){
		"missing member":        func(p *RunscPin) { p.Files = p.Files[:4] },
		"null files":            func(p *RunscPin) { p.Files = nil },
		"extra member":          func(p *RunscPin) { p.Files = append(p.Files, RunscFile{Path: "unexpected", SHA256: digest}) },
		"duplicate member":      func(p *RunscPin) { p.Files[0] = p.Files[1] },
		"unsorted":              func(p *RunscPin) { p.Files[0], p.Files[1] = p.Files[1], p.Files[0] },
		"excluded member":       func(p *RunscPin) { p.Files[0].Path = "gvisor-bin/checkpointgofer" },
		"traversal member":      func(p *RunscPin) { p.Files[0].Path = "../runsc" },
		"member hash":           func(p *RunscPin) { p.Files[0].SHA256 = "abc" },
		"uppercase member hash": func(p *RunscPin) { p.Files[0].SHA256 = strings.ToUpper(p.Files[0].SHA256) },
		"runsc hash mismatch":   func(p *RunscPin) { p.SHA256 = digest },
	} {
		var changed RunscLock
		if err := json.Unmarshal(raw, &changed); err != nil {
			t.Fatal(err)
		}
		p := changed.Platforms["linux-arm64"]
		mutate(&p)
		changed.Platforms["linux-arm64"] = p
		b, err := json.Marshal(changed)
		if err != nil {
			t.Fatal(err)
		}
		cases[name] = string(b)
		if p.SetID() != "" || RunscDir(p) != "" || RunscPath(p) != "" || RunscObjectKey("linux-arm64", p, "runsc") != "" {
			t.Errorf("invalid pin produces a runtime identity: %s", name)
		}
	}
	if RunscObjectKey("darwin-arm64", synthetic, "runsc") != "" {
		t.Fatal("unsupported object platform")
	}
	changed := synthetic
	changed.Files = append([]RunscFile(nil), synthetic.Files...)
	changed.Files[0].SHA256 = strings.Repeat("a", 64)
	if changed.SetID() == stableID || changed.SetID() == "" || synthetic.SetID() != stableID {
		t.Fatal("helper bytes must change set ID without changing original")
	}
	delete(lock.Platforms, "linux-arm64")
	missing, _ := json.Marshal(lock)
	cases["missing platform"] = string(missing)
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseRunscLock([]byte(raw)); err == nil {
				t.Fatal("accepted invalid lock")
			}
		})
	}
}
