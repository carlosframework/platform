package execsandbox

import "strings"

// Measured with run, probe and compiler-shaped guests in root-runner
// 20261108T230205-7f89b9. These constrain the host runtime; guest caps stay zero.
const gvisorHardeningLines = `ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectClock=yes
ProtectHostname=yes
ProtectControlGroups=yes
LockPersonality=yes
RestrictRealtime=yes
SystemCallArchitectures=native
`

// GVisorHardening returns a fresh copy of the measured host-unit properties.
func GVisorHardening() map[string]string {
	properties := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSuffix(gvisorHardeningLines, "\n"), "\n") {
		name, value, _ := strings.Cut(line, "=")
		properties[name] = value
	}
	return properties
}

// GVisorHardeningLines returns the same properties in pinned template order.
func GVisorHardeningLines() string { return gvisorHardeningLines }
