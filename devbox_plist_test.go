package main

// The macOS LaunchDaemon (infra/devbox/com.carlosframework.devbox.plist,
// macOS plan #488 Task 4). plutil does not run on Linux, so this reads the
// plist as XML with encoding/xml, builds its values, and checks each key
// the plan sets. launchd binds the socket as root; the service runs as its
// own user and reads its secrets from the env file, so the plist, which
// every account can read, carries none.

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
)

const devboxPlistPath = "infra/devbox/com.carlosframework.devbox.plist"

// plistValue reads the value element start opened: a dict, an array, a
// string, an integer (kept as its text) or true/false.
func plistValue(d *xml.Decoder, start xml.StartElement) (any, error) {
	switch start.Name.Local {
	case "true", "false":
		if err := d.Skip(); err != nil {
			return nil, err
		}
		return start.Name.Local == "true", nil
	case "string", "integer", "key":
		var s string
		if err := d.DecodeElement(&s, &start); err != nil {
			return nil, err
		}
		return s, nil
	case "array":
		var out []any
		for {
			tok, err := d.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.StartElement:
				v, err := plistValue(d, t)
				if err != nil {
					return nil, err
				}
				out = append(out, v)
			case xml.EndElement:
				return out, nil
			}
		}
	case "dict":
		out := map[string]any{}
		key := ""
		for {
			tok, err := d.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.StartElement:
				v, err := plistValue(d, t)
				if err != nil {
					return nil, err
				}
				if t.Name.Local == "key" {
					if key != "" {
						return nil, fmt.Errorf("key %q has no value", key)
					}
					key = v.(string)
					if _, dup := out[key]; dup {
						return nil, fmt.Errorf("key %q twice", key)
					}
					continue
				}
				if key == "" {
					return nil, fmt.Errorf("a <%s> with no key", t.Name.Local)
				}
				out[key], key = v, ""
			case xml.EndElement:
				if key != "" {
					return nil, fmt.Errorf("key %q has no value", key)
				}
				return out, nil
			}
		}
	}
	return nil, fmt.Errorf("unexpected <%s>", start.Name.Local)
}

// parsePlist reads a whole plist document: <plist version="1.0"> holding
// one value, and nothing after it.
func parsePlist(raw []byte) (any, error) {
	d := xml.NewDecoder(bytes.NewReader(raw))
	var top any
	inPlist := false
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			if top == nil {
				return nil, errors.New("no <plist> value")
			}
			return top, nil
		}
		if err != nil {
			return nil, err
		}
		t, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if !inPlist {
			if t.Name.Local != "plist" {
				return nil, fmt.Errorf("the root is <%s>, not <plist>", t.Name.Local)
			}
			inPlist = true
			continue
		}
		if top != nil {
			return nil, fmt.Errorf("a second value, <%s>", t.Name.Local)
		}
		if top, err = plistValue(d, t); err != nil {
			return nil, err
		}
	}
}

func TestDevboxPlistIsWellFormed(t *testing.T) {
	raw, err := os.ReadFile(devboxPlistPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "AWS_") {
		t.Fatal("the plist names an AWS_ variable; every account can read it, so secrets go in the env file")
	}
	top, err := parsePlist(raw)
	if err != nil {
		t.Fatalf("%s: %v", devboxPlistPath, err)
	}
	got, ok := top.(map[string]any)
	if !ok {
		t.Fatalf("the plist's value is %T, want a dict", top)
	}
	want := map[string]any{
		"Label":            "com.carlosframework.devbox",
		"ProgramArguments": []any{"/usr/local/bin/carlos", "devbox", "serve", "--env-file", "/usr/local/etc/carlos-devbox/env"},
		"UserName":         "_carlos-devbox",
		"GroupName":        "_carlos-devbox",
		"Sockets": map[string]any{
			"Listeners": map[string]any{
				"SockNodeName":    "100.64.0.10",
				"SockServiceName": "443",
				"SockType":        "stream",
				"SockFamily":      "IPv4",
			},
		},
		"RunAtLoad":            true,
		"KeepAlive":            true,
		"StandardOutPath":      "/usr/local/var/log/carlos-devbox.log",
		"StandardErrorPath":    "/usr/local/var/log/carlos-devbox.log",
		"EnvironmentVariables": map[string]any{"CARLOS_DEVBOX_LAUNCHD_SOCKET": "Listeners"},
	}
	if !reflect.DeepEqual(got, want) {
		for k := range want {
			if !reflect.DeepEqual(got[k], want[k]) {
				t.Errorf("%s = %#v, want %#v", k, got[k], want[k])
			}
		}
		for k := range got {
			if _, ok := want[k]; !ok {
				t.Errorf("unexpected key %s = %#v", k, got[k])
			}
		}
	}
}

// The reader itself refuses what plutil would.
func TestDevboxPlistReaderRefuses(t *testing.T) {
	for _, bad := range []string{
		`<plist version="1.0"><dict><key>A</key></dict></plist>`,
		`<plist version="1.0"><dict><key>A</key><string>x</string><key>A</key><string>y</string></dict></plist>`,
		`<plist version="1.0"><dict><string>x</string></dict></plist>`,
		`<plist version="1.0"><dict><key>A</key><string>x</string></plist>`,
		`<dict></dict>`,
		`<plist version="1.0"><dict></dict><dict></dict></plist>`,
	} {
		if _, err := parsePlist([]byte(bad)); err == nil {
			t.Errorf("parsePlist(%q) = nil error", bad)
		}
	}
}
