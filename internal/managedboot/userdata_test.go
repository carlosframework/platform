package managedboot

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"flag"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata/userdata-v1.golden")

func goldenInput() LaunchInput {
	return LaunchInput{
		Frozen: Frozen{
			Format:        FormatV1,
			ConsoleOrigin: "https://console.example.com",
			TunnelHost:    "tunnel.example.com",
			ReleasePubkey: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)),
			SeedVersion:   "v0.35.0",
			SeedKey:       "bootstrap/router/v0.35.0/carlos-linux-arm64",
			SeedSHA256:    strings.Repeat("ab", 32),
		},
		Fleet:   "shop",
		Label:   "box-1",
		Op:      "0123456789abcdef0123456789abcdef",
		Token:   strings.Repeat("5e", 32),
		Expires: time.Date(2026, 11, 9, 12, 30, 0, 0, time.UTC),
	}
}

func TestManagedUserDataGolden(t *testing.T) {
	in := goldenInput()
	got, err := RenderUserData(in)
	if err != nil {
		t.Fatal(err)
	}
	again, err := RenderUserData(in)
	if err != nil || again != got {
		t.Fatal("two renders differ", err)
	}
	if *updateGolden {
		if err = os.WriteFile("testdata/userdata-v1.golden", []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/userdata-v1.golden")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("render differs from the golden file; a template change is a new Format")
	}
	if len(got) > MaxUserDataBytes {
		t.Fatalf("%d bytes", len(got))
	}
	if !strings.HasPrefix(got, "#!/bin/sh\n") || bytes.HasPrefix([]byte(got), []byte{0x1f, 0x8b}) {
		t.Fatal("not a plain shell script")
	}
	// Nothing nondeterministic reaches the output: a different clock or
	// map iteration cannot change it, and only in's fields vary it.
	other := in
	other.Label = "box-2"
	o, err := RenderUserData(other)
	if err != nil || o == got || strings.Replace(got, `"label":"box-1"`, `"label":"box-2"`, 1) != o {
		t.Fatal("render is not a function of its input alone")
	}
}

func TestManagedUserDataAllowlist(t *testing.T) {
	type edit struct {
		name string
		fn   func(*LaunchInput)
	}
	str := func(field string, set func(*LaunchInput, string), bad ...string) []edit {
		var out []edit
		probes := []string{"'", `"`, "$(id)", "`id`", "\n", "\x00", " ", " "}
		for _, v := range append(bad, probes...) {
			v := v
			out = append(out, edit{field + "=" + v, func(in *LaunchInput) { set(in, v) }})
		}
		// Injection probes inside an otherwise valid value, too.
		for _, p := range probes {
			p := p
			out = append(out, edit{field + "+" + p, func(in *LaunchInput) { set(in, injectInto(in, field)+p) }})
		}
		return out
	}
	var edits []edit
	edits = append(edits, str("fleet", func(in *LaunchInput, v string) { in.Fleet = v }, "", "Shop", "shop_1", strings.Repeat("a", 33), "shop.x")...)
	edits = append(edits, str("label", func(in *LaunchInput, v string) { in.Label = v }, "", "Box-1", strings.Repeat("a", 33), "box/1")...)
	edits = append(edits, str("op", func(in *LaunchInput, v string) { in.Op = v }, "", strings.Repeat("a", 31), strings.Repeat("a", 33), strings.Repeat("A", 32), strings.Repeat("g", 32))...)
	edits = append(edits, str("token", func(in *LaunchInput, v string) { in.Token = v }, "", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("A", 64))...)
	edits = append(edits, str("origin", func(in *LaunchInput, v string) { in.Frozen.ConsoleOrigin = v }, "", "http://console.example.com", "https://console.example.com/", "https://console.example.com/x", "https://console.example.com?x=1", "https://u@console.example.com", "https://Console.example.com", "https://console.example.com:0", "https://console.example.com:65536", "https://console.example.com:080", "https://console.example.com#x", "https://", "https://-x.example.com")...)
	edits = append(edits, str("tunnel", func(in *LaunchInput, v string) { in.Frozen.TunnelHost = v }, "", "https://tunnel.example.com", "tunnel.example.com:443", "tunnel.example.com/", "Tunnel.example.com", "tunnel..example.com")...)
	edits = append(edits, str("pubkey", func(in *LaunchInput, v string) { in.Frozen.ReleasePubkey = v }, "", base64.StdEncoding.EncodeToString(make([]byte, 31)), base64.StdEncoding.EncodeToString(make([]byte, 33)), base64.RawStdEncoding.EncodeToString(make([]byte, 32)), base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{0xfb}, 32)))...)
	edits = append(edits, str("seed_version", func(in *LaunchInput, v string) { in.Frozen.SeedVersion = v }, "", "v0.36.0", "..", strings.Repeat("v", 65))...)
	edits = append(edits, str("seed_key", func(in *LaunchInput, v string) { in.Frozen.SeedKey = v }, "", "bootstrap/router/v0.35.0/carlos-linux-amd64", "bootstrap/console/v0.35.0/carlos-linux-arm64", "/bootstrap/router/v0.35.0/carlos-linux-arm64", "bootstrap/router/v0.35.0/carlos-linux-arm64/", "bootstrap/router//carlos-linux-arm64", "bootstrap/router/v0.35.0/x/carlos-linux-arm64")...)
	edits = append(edits, str("sha", func(in *LaunchInput, v string) { in.Frozen.SeedSHA256 = v }, "", strings.Repeat("a", 63), strings.Repeat("A", 64), strings.Repeat("a", 65))...)
	edits = append(edits,
		edit{"expires zero", func(in *LaunchInput) { in.Expires = time.Time{} }},
		edit{"expires local", func(in *LaunchInput) { in.Expires = in.Expires.In(time.FixedZone("x", 3600)) }},
		edit{"format 0", func(in *LaunchInput) { in.Frozen.Format = 0 }},
		edit{"format 2", func(in *LaunchInput) { in.Frozen.Format = 2 }},
	)
	for _, e := range edits {
		in := goldenInput()
		e.fn(&in)
		if out, err := RenderUserData(in); err == nil || out != "" {
			t.Errorf("%q: rendered (err=%v)", e.name, err)
		}
		if raw, err := json.Marshal(in); err == nil {
			if _, err = DecodeLaunchInput(raw); err == nil {
				t.Errorf("%q: decoded", e.name)
			}
		}
	}
	// Frozen alone validates the same way.
	f := goldenInput().Frozen
	if f.Validate() != nil || f.IsZero() || !(Frozen{}).IsZero() || (Frozen{}).Validate() == nil {
		t.Fatal("frozen validation")
	}
	// A valid port is fine.
	in := goldenInput()
	in.Frozen.ConsoleOrigin = "https://127.0.0.1:8443"
	if _, err := RenderUserData(in); err != nil {
		t.Fatal(err)
	}
	// Oversized output is refused even with valid fields.
	saved := templates[FormatV1]
	defer func() { templates[FormatV1] = saved }()
	templates[FormatV1] = saved.New("big")
	if _, err := templates[FormatV1].Parse(strings.Repeat("#", MaxUserDataBytes+1)); err != nil {
		t.Fatal(err)
	}
	if out, err := RenderUserData(goldenInput()); err == nil || out != "" {
		t.Fatal("oversized render accepted")
	}
}

// injectInto returns the field's current valid value, so a probe can be
// appended to it.
func injectInto(in *LaunchInput, field string) string {
	switch field {
	case "fleet":
		return in.Fleet
	case "label":
		return in.Label
	case "op":
		return in.Op
	case "token":
		return in.Token
	case "origin":
		return in.Frozen.ConsoleOrigin
	case "tunnel":
		return in.Frozen.TunnelHost
	case "pubkey":
		return in.Frozen.ReleasePubkey
	case "seed_version":
		return in.Frozen.SeedVersion
	case "seed_key":
		return in.Frozen.SeedKey
	case "sha":
		return in.Frozen.SeedSHA256
	}
	panic(field)
}

// heredocs returns each heredoc's delimiter and body lines, and the lines
// outside any heredoc.
func heredocs(script string) (bodies map[string][]string, outside []string) {
	bodies = map[string][]string{}
	start := regexp.MustCompile(`<<'?([A-Z]+)'?\s*$`)
	lines := strings.Split(script, "\n")
	for i := 0; i < len(lines); i++ {
		outside = append(outside, lines[i])
		m := start.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		name := m[1]
		key := name + ":" + lines[i]
		for i++; i < len(lines) && lines[i] != name; i++ {
			bodies[key] = append(bodies[key], lines[i])
		}
	}
	return bodies, outside
}

func TestManagedUserDataSecrets(t *testing.T) {
	in := goldenInput()
	script, err := RenderUserData(in)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(script, in.Token); n != 2 {
		t.Fatalf("token appears %d times", n)
	}
	if strings.Contains(script, "set -x") || strings.Contains(script, "set -o xtrace") {
		t.Fatal("tracing enabled")
	}
	bodies, outside := heredocs(script)
	for _, line := range outside {
		if strings.Contains(line, in.Token) {
			t.Fatalf("token outside a heredoc: %q", line)
		}
	}
	var input, request []string
	for key, body := range bodies {
		joined := strings.Join(body, "\n")
		switch key {
		case "BOOTINPUT:put /var/lib/carlos-managed-boot/boot-input.json 600 <<'BOOTINPUT'":
			input = body
		case "SEEDREQUEST:put /var/lib/carlos-managed-boot/seed-request.json 600 <<'SEEDREQUEST'":
			request = body
		default:
			if strings.Contains(joined, in.Token) {
				t.Fatalf("token inside heredoc %s", key)
			}
		}
	}
	if len(request) != 1 || request[0] != `{"token":"`+in.Token+`"}` {
		t.Fatalf("seed request %q", request)
	}
	if len(input) != 1 {
		t.Fatalf("boot input %q", input)
	}
	got, err := DecodeLaunchInput([]byte(input[0] + "\n"))
	if err != nil || !reflect.DeepEqual(got, in) {
		t.Fatalf("boot input decodes to %+v (%v)", got, err)
	}
	// Breadcrumbs never carry values.
	use := regexp.MustCompile(`\bcrumb (\S+)`)
	for _, line := range outside {
		for _, m := range use.FindAllStringSubmatch(line, -1) {
			code := strings.TrimSuffix(m[1], "'")
			if code != CodeSeedVerified && code != CodeBootstrapFailed {
				t.Fatalf("breadcrumb line %q", line)
			}
		}
	}
	if !strings.Contains(script, "crumb() { printf 'CARLOS_BOOT:%s\\n' \"$1\"; }\n") {
		t.Fatal("breadcrumb function changed")
	}
	// The only environment hooks are the bound marker and the two
	// test-only prefix variables.
	names := map[string]bool{}
	for _, m := range regexp.MustCompile(`CARLOS_[A-Z_]+`).FindAllString(script, -1) {
		names[m] = true
	}
	want := map[string]bool{"CARLOS_MANAGED_BOOT_BOUNDED": true, "CARLOS_MANAGED_BOOT_ROOT": true, "CARLOS_MANAGED_BOOT_OWNER": true, "CARLOS_BOOT": true}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("environment names %v", names)
	}
	if n := strings.Count(script, "CARLOS_MANAGED_BOOT_OWNER"); n != 2 {
		t.Fatalf("owner hook appears %d times", n)
	}
	for _, line := range strings.Split(script, "\n") {
		if strings.Contains(line, "CARLOS_MANAGED_BOOT_OWNER") && line != "O = tuple(int(x) for x in E.get('CARLOS_MANAGED_BOOT_OWNER', '0:0').split(':')) if R else (0, 0)" {
			t.Fatalf("owner hook outside the guarded line: %q", line)
		}
	}
}

func TestManagedDecodeLaunchInputStrict(t *testing.T) {
	in := goldenInput()
	raw, _ := json.Marshal(in)
	if _, err := DecodeLaunchInput(raw); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(string(raw), `"fleet"`, `"Fleet"`, 1),
		strings.Replace(string(raw), `{"frozen"`, `{"fleet":"other","frozen"`, 1),
		strings.Replace(string(raw), `"op"`, `"extra":1,"op"`, 1),
		string(raw) + `{}`,
		string(raw) + "\n\n",
		" " + string(raw),
	} {
		if _, err := DecodeLaunchInput([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

// A fresh box can have apt-daily or unattended-upgrades holding the dpkg lock
// when boot reaches apt. Both calls must wait for it instead of failing.
func TestManagedUserDataAptWaitsForDpkgLock(t *testing.T) {
	got, err := RenderUserData(goldenInput())
	if err != nil {
		t.Fatal(err)
	}
	// Both apt-get calls go through aptr, the one bounded retry (12 tries,
	// 10 s apart, apt's own status after the last); only install carries
	// DPkg::Lock::Timeout, the option that waits for the dpkg lock.
	var update, install, direct int
	for _, line := range strings.Split(got, "\n") {
		switch {
		case strings.HasPrefix(line, "aptr ") && strings.HasSuffix(line, " update"):
			update++
			if strings.Contains(line, "Lock::Timeout") {
				t.Fatalf("update carries a dpkg lock timeout: %s", line)
			}
		case strings.HasPrefix(line, "aptr ") && strings.Contains(line, " install "):
			install++
			if !strings.Contains(line, " -o DPkg::Lock::Timeout=120 ") {
				t.Fatalf("install has no dpkg lock timeout: %s", line)
			}
		case strings.Contains(line, "apt-get ") && strings.TrimSpace(line) != `apt-get "$@" || r=$?`:
			direct++
		}
	}
	if update != 1 || install != 1 || direct != 0 {
		t.Fatalf("apt calls: %d update, %d install, %d outside the retry", update, install, direct)
	}
	for _, want := range []string{"aptr() {\n  n=1\n  while :; do\n", `    apt-get "$@" || r=$?`, `    [ "$n" -lt 12 ] || exit "$r"`, "    sleep 10\n  done\n}\n"} {
		if strings.Count(got, want) != 1 {
			t.Fatalf("apt retry: want exactly one %q", want)
		}
	}
	if i, j, k := strings.Index(got, "aptr() {"), strings.Index(got, "aptr -q "), strings.Index(got, "aptr -y "); i < 0 || j < i || k < j {
		t.Fatal("aptr is not defined before update, or install runs before update")
	}
}
