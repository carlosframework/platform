package caps

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// keymailSet is the full declared set the worked example in spec §4a
// renders from: command, runtime_dir, children, host_role and a single
// privileged port, plus a `data` capability that (being self-service and
// directive-free) must never show up in the rendered bytes.
func keymailSet(t *testing.T) *Set {
	t.Helper()
	var s Set
	raw := `{
		"v": 1,
		"command": "relay",
		"daemon": true,
		"children": true,
		"runtime_dir": "keymail",
		"ports": [{"port": 25, "name": "mx"}],
		"data": {"replicate": "platform", "dbs": ["registry.db"]},
		"host_role": true
	}`
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatalf("decode keymail set: %v", err)
	}
	return &s
}

func keymailGrants() Grants {
	return Grants{Ports: map[int]bool{25: true}, HostRole: true}
}

func consoleSet(t *testing.T) *Set {
	t.Helper()
	var s Set
	raw := `{"v": 1, "daemon": true, "host_role": true}`
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatalf("decode console set: %v", err)
	}
	return &s
}

func consoleGrants() Grants {
	return Grants{HostRole: true}
}

func readGolden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	return b
}

func TestRenderServiceMatchesKeymailGolden(t *testing.T) {
	got, err := RenderService("keymail", keymailSet(t), keymailGrants())
	if err != nil {
		t.Fatalf("RenderService: %v", err)
	}
	want := readGolden(t, "keymail.service.conf")
	if !bytes.Equal(got, want) {
		t.Fatalf("RenderService mismatch:\n got:  %q\n want: %q", got, want)
	}
}

func TestRenderSocketMatchesKeymailGolden(t *testing.T) {
	got, err := RenderSocket(keymailSet(t), keymailGrants())
	if err != nil {
		t.Fatalf("RenderSocket: %v", err)
	}
	want := readGolden(t, "keymail.socket.conf")
	if !bytes.Equal(got, want) {
		t.Fatalf("RenderSocket mismatch:\n got:  %q\n want: %q", got, want)
	}
}

func TestRenderServiceMatchesConsoleGolden(t *testing.T) {
	got, err := RenderService("console", consoleSet(t), consoleGrants())
	if err != nil {
		t.Fatalf("RenderService: %v", err)
	}
	want := readGolden(t, "console.service.conf")
	if !bytes.Equal(got, want) {
		t.Fatalf("RenderService mismatch:\n got:  %q\n want: %q", got, want)
	}
}

// TestRenderIsDeterministic renders the same effective set from two
// independently-decoded Sets whose "ports" arrays are given in different
// orders, and asserts byte-identical output with ports in ascending order
// regardless of declaration order.
func TestRenderIsDeterministic(t *testing.T) {
	const a = `{"v":1,"command":"relay","ports":[{"port":587,"name":"submission"},{"port":25,"name":"mx"}]}`
	const b = `{"v":1,"command":"relay","ports":[{"port":25,"name":"mx"},{"port":587,"name":"submission"}]}`

	var sa, sb Set
	if err := json.Unmarshal([]byte(a), &sa); err != nil {
		t.Fatalf("decode a: %v", err)
	}
	if err := json.Unmarshal([]byte(b), &sb); err != nil {
		t.Fatalf("decode b: %v", err)
	}

	g := Grants{Ports: map[int]bool{25: true, 587: true}}

	gotA, err := RenderSocket(&sa, g)
	if err != nil {
		t.Fatalf("RenderSocket(a): %v", err)
	}
	gotB, err := RenderSocket(&sb, g)
	if err != nil {
		t.Fatalf("RenderSocket(b): %v", err)
	}
	if !bytes.Equal(gotA, gotB) {
		t.Fatalf("render not deterministic across declaration order:\n a: %q\n b: %q", gotA, gotB)
	}

	want := []byte(Marker + "\n[Socket]\nListenStream=25\nListenStream=587\n")
	if !bytes.Equal(gotA, want) {
		t.Fatalf("ports not sorted ascending: %q", gotA)
	}

	// Rendering again from the same Set must reproduce the identical bytes.
	again, err := RenderSocket(&sa, g)
	if err != nil {
		t.Fatalf("RenderSocket(a) again: %v", err)
	}
	if !bytes.Equal(gotA, again) {
		t.Fatalf("render not repeatable: %q vs %q", gotA, again)
	}

	svcA, err := RenderService("keymail", &sa, g)
	if err != nil {
		t.Fatalf("RenderService(a): %v", err)
	}
	svcAgain, err := RenderService("keymail", &sa, g)
	if err != nil {
		t.Fatalf("RenderService(a) again: %v", err)
	}
	if !bytes.Equal(svcA, svcAgain) {
		t.Fatalf("service render not repeatable: %q vs %q", svcA, svcAgain)
	}
}

// TestUngrantedCapabilitiesMaterializeNothing: keymail's full set with no
// grants at all still renders the self-service lines (command, runtime_dir,
// children) but none of the operator-consented ones — no DynamicUser/
// RestrictSUIDSGID/User/Group, and a nil socket body. keymail with no
// port:25 grant serves HTTP and does not bind the MX; it does not refuse
// to start.
func TestUngrantedCapabilitiesMaterializeNothing(t *testing.T) {
	got, err := RenderService("keymail", keymailSet(t), Grants{})
	if err != nil {
		t.Fatalf("RenderService: %v", err)
	}
	if got == nil {
		t.Fatal("service body is nil, want the self-service lines")
	}
	for _, want := range []string{
		"ExecStart=\n",
		"ExecStart=/opt/carlos/live/%i relay\n",
		"RuntimeDirectory=keymail\n",
		"KillMode=control-group\n",
	} {
		if !bytes.Contains(got, []byte(want)) {
			t.Errorf("service body missing self-service line %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"DynamicUser", "RestrictSUIDSGID", "User=", "Group=", "IPAddressAllow"} {
		if bytes.Contains(got, []byte(unwanted)) {
			t.Errorf("service body has ungranted host_role directive %q:\n%s", unwanted, got)
		}
	}

	sock, err := RenderSocket(keymailSet(t), Grants{})
	if err != nil {
		t.Fatalf("RenderSocket: %v", err)
	}
	if sock != nil {
		t.Fatalf("socket body = %q, want nil when port:25 is not granted", sock)
	}
}

// TestHostRoleGrantLingersButManifestNoLongerDeclaresFallsBackToDynamicUser
// covers the asymmetric case where an operator grant survives a build that
// stopped asking for it: the grant alone must never materialize
// DynamicUser=no/RestrictSUIDSGID=yes/User=/Group= — only a Set that STILL
// declares host_role does.
func TestHostRoleGrantLingersButManifestNoLongerDeclaresFallsBackToDynamicUser(t *testing.T) {
	s := &Set{V: 1, Command: "relay"}
	got, err := RenderService("keymail", s, Grants{HostRole: true})
	if err != nil {
		t.Fatalf("RenderService: %v", err)
	}
	for _, want := range []string{"ExecStart=\n", "ExecStart=/opt/carlos/live/%i relay\n"} {
		if !bytes.Contains(got, []byte(want)) {
			t.Errorf("service body missing %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"DynamicUser", "RestrictSUIDSGID", "User=", "Group=", "IPAddressAllow"} {
		if bytes.Contains(got, []byte(unwanted)) {
			t.Errorf("service body has host_role directive %q though the manifest no longer declares host_role:\n%s", unwanted, got)
		}
	}
}

// TestRenderSocketOnlyEmitsGrantedPorts: a Set declaring two ports with
// only one of them granted must emit exactly that one ListenStream= line.
func TestRenderSocketOnlyEmitsGrantedPorts(t *testing.T) {
	s := &Set{V: 1, Ports: []Port{{Port: 25, Name: "mx"}, {Port: 587, Name: "submission"}}}
	got, err := RenderSocket(s, Grants{Ports: map[int]bool{587: true}})
	if err != nil {
		t.Fatalf("RenderSocket: %v", err)
	}
	want := []byte(Marker + "\n[Socket]\nListenStream=587\n")
	if !bytes.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestRenderSocketGrantOfAnUndeclaredPortRendersNil: a grant naming a port
// the Set never declared materializes nothing — the grant alone is not a
// declaration.
func TestRenderSocketGrantOfAnUndeclaredPortRendersNil(t *testing.T) {
	s := &Set{V: 1, Ports: []Port{{Port: 25, Name: "mx"}}}
	got, err := RenderSocket(s, Grants{Ports: map[int]bool{587: true}})
	if err != nil {
		t.Fatalf("RenderSocket: %v", err)
	}
	if got != nil {
		t.Fatalf("got %q, want nil — the grant names a port the manifest never declared", got)
	}
}

// TestEmptyEffectiveSetRendersNil: daemon and data emit no directives, and
// nothing else is declared, so both bodies are nil.
func TestEmptyEffectiveSetRendersNil(t *testing.T) {
	s := &Set{V: 1, Daemon: true, Data: &Data{Replicate: DataReplicatePlatform, DBs: []string{"console.db"}}}
	got, err := RenderService("console", s, Grants{})
	if err != nil {
		t.Fatalf("RenderService: %v", err)
	}
	if got != nil {
		t.Fatalf("RenderService = %q, want nil", got)
	}
	sock, err := RenderSocket(s, Grants{})
	if err != nil {
		t.Fatalf("RenderSocket: %v", err)
	}
	if sock != nil {
		t.Fatalf("RenderSocket = %q, want nil", sock)
	}
}

// TestNilSetRendersNil: a nil *Set (every manifest before this feature, and
// every route that never declared capabilities) must render (nil, nil),
// not panic and not error.
func TestNilSetRendersNil(t *testing.T) {
	got, err := RenderService("console", nil, Grants{HostRole: true})
	if err != nil {
		t.Fatalf("RenderService(nil): %v", err)
	}
	if got != nil {
		t.Fatalf("RenderService(nil) = %q, want nil", got)
	}
	sock, err := RenderSocket(nil, Grants{Ports: map[int]bool{25: true}})
	if err != nil {
		t.Fatalf("RenderSocket(nil): %v", err)
	}
	if sock != nil {
		t.Fatalf("RenderSocket(nil) = %q, want nil", sock)
	}
}

// TestRenderServiceRefusesAnInvalidSet closes the direct-injection path: a
// *Set built by hand, never having passed through UnmarshalJSON's strict
// decode, still has to clear ValidCapabilities before anything renders. A
// command with an embedded newline would otherwise inject a second
// directive line into the unit.
func TestRenderServiceRefusesAnInvalidSet(t *testing.T) {
	bad := &Set{V: 1, Command: "relay\nUser=root"}
	if _, err := RenderService("keymail", bad, Grants{}); err == nil {
		t.Fatal("RenderService accepted a command with an embedded newline")
	}
}

// TestRenderServiceRefusesHostRoleWithAnEmptyApp: an empty app would
// otherwise render "User=carlos-" — a real, if odd, system user name that
// names no app. ValidCapabilities's app-charset check refuses it here.
func TestRenderServiceRefusesHostRoleWithAnEmptyApp(t *testing.T) {
	s := &Set{V: 1, HostRole: true}
	if _, err := RenderService("", s, Grants{HostRole: true}); err == nil {
		t.Fatal("RenderService accepted host_role with an empty app name")
	}
}

// TestRenderSocketRefusesAnInvalidSet: the same direct-injection path,
// for RenderSocket — a non-privileged or reserved port built by hand must
// still be refused before it renders a ListenStream= line.
func TestRenderSocketRefusesAnInvalidSet(t *testing.T) {
	bad := &Set{V: 1, Ports: []Port{{Port: 8080}}}
	if _, err := RenderSocket(bad, Grants{Ports: map[int]bool{8080: true}}); err == nil {
		t.Fatal("RenderSocket accepted a non-privileged port")
	}
}

// TestRenderStartsWithTheMarker checks every non-nil body this file
// produces opens with the marker line.
func TestRenderStartsWithTheMarker(t *testing.T) {
	svc, err := RenderService("keymail", keymailSet(t), keymailGrants())
	if err != nil {
		t.Fatalf("RenderService(keymail): %v", err)
	}
	sock, err := RenderSocket(keymailSet(t), keymailGrants())
	if err != nil {
		t.Fatalf("RenderSocket(keymail): %v", err)
	}
	consoleSvc, err := RenderService("console", consoleSet(t), consoleGrants())
	if err != nil {
		t.Fatalf("RenderService(console): %v", err)
	}

	bodies := [][]byte{svc, sock, consoleSvc}
	for i, b := range bodies {
		if b == nil {
			t.Fatalf("body %d is nil, want non-nil to check its marker", i)
		}
		if !bytes.HasPrefix(b, []byte(Marker+"\n")) {
			t.Errorf("body %d does not start with the marker:\n%s", i, b)
		}
	}
}

// A command identical to the template's default ("serve") is still an
// explicit declaration: the reset+rewrite pair is still correct and still
// deterministic, even though the rewritten value matches what the template
// already says.
func TestCommandIdenticalToTemplateDefaultStillEmitsReset(t *testing.T) {
	s := &Set{V: 1, Command: "serve"}
	got, err := RenderService("console", s, Grants{})
	if err != nil {
		t.Fatalf("RenderService: %v", err)
	}
	want := []byte(Marker + "\n[Service]\nExecStart=\nExecStart=/opt/carlos/live/%i serve\n")
	if !bytes.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
