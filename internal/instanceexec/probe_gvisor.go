package instanceexec

import (
	"github.com/carlosframework/platform/internal/instancectl"
	"strconv"
	"strings"
)

// These signatures were captured from the locked release-20261102.0 spike.
const gvisorRelease = "4.19.0-gvisor"
const gvisorVersion = "Linux version 4.19.0-gvisor #1 SMP Sun Jan 10 15:06:54 PST 2016"

type gvisorProbeFacts struct {
	UID, GID, WantUID, WantGID                                                                      int
	CapInh, CapPrm, CapEff, CapBnd, CapAmb, NoNewPrivs, Release, Version                            string
	LoopbackOnly, UringENOSYS, TCPRefused, AbstractRefused, FixtureAbsent, SocketConnected, Openat2 bool
	Err                                                                                             error
}

func checkGVisorFacts(f gvisorProbeFacts) instancectl.ProbeReport {
	v := &verdicts{}
	for _, c := range []struct {
		name string
		pass bool
	}{
		{"uid", f.WantUID > 0 && f.UID == f.WantUID}, {"gid", f.WantGID > 0 && f.GID == f.WantGID},
		{"guest-nonroot", f.UID > 0 && f.GID > 0}, {"CapInh", f.CapInh == "0000000000000000"}, {"CapPrm", f.CapPrm == "0000000000000000"}, {"CapBnd", f.CapBnd == "0000000000000000"}, {"CapAmb", f.CapAmb == "0000000000000000"}, {"CapEff", f.CapEff == "0000000000000000"}, {"NoNewPrivs", f.NoNewPrivs == "1"},
		{"uname", f.Release == gvisorRelease}, {"proc-version", f.Version == gvisorVersion},
		{"io-uring", f.UringENOSYS}, {"loopback", f.LoopbackOnly}, {"public-tcp", f.TCPRefused},
		{"host-abstract", f.AbstractRefused}, {"host-fixture", f.FixtureAbsent}, {"host-socket", f.SocketConnected},
		{"openat2", f.Openat2}, {"read-error", f.Err == nil},
	} {
		v.pass(c.name, "", c.pass)
	}
	return v.report()
}

func gvisorLoopbackOnly(raw []byte) bool {
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "Receive") || !strings.Contains(lines[0], "Transmit") || !strings.Contains(lines[1], "bytes") {
		return false
	}
	name, counters, ok := strings.Cut(lines[2], ":")
	if !ok || strings.TrimSpace(name) != "lo" {
		return false
	}
	fields := strings.Fields(counters)
	if len(fields) != 16 {
		return false
	}
	for _, field := range fields {
		if _, err := strconv.ParseUint(field, 10, 64); err != nil {
			return false
		}
	}
	return true
}
