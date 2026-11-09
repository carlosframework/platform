package execsandbox

import (
	"reflect"
	"testing"
)

func TestGVisorHardening(t *testing.T) {
	want := map[string]string{
		"ProtectSystem": "strict", "ProtectHome": "yes", "PrivateTmp": "yes",
		"ProtectKernelTunables": "yes", "ProtectKernelModules": "yes", "ProtectKernelLogs": "yes",
		"ProtectClock": "yes", "ProtectHostname": "yes", "ProtectControlGroups": "yes",
		"LockPersonality": "yes", "RestrictRealtime": "yes", "SystemCallArchitectures": "native",
	}
	got := GVisorHardening()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hardening=%v, want %v", got, want)
	}
	got["ProtectSystem"] = "no"
	delete(got, "ProtectHome")
	got["Unmeasured"] = "yes"
	if !reflect.DeepEqual(GVisorHardening(), want) {
		t.Fatal("caller mutation changed the pinned contract")
	}
	const lines = "ProtectSystem=strict\nProtectHome=yes\nPrivateTmp=yes\nProtectKernelTunables=yes\nProtectKernelModules=yes\nProtectKernelLogs=yes\nProtectClock=yes\nProtectHostname=yes\nProtectControlGroups=yes\nLockPersonality=yes\nRestrictRealtime=yes\nSystemCallArchitectures=native\n"
	for range 3 {
		if got := GVisorHardeningLines(); got != lines {
			t.Fatalf("hardening lines=%q, want %q", got, lines)
		}
	}
}
