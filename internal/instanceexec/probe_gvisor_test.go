package instanceexec

import (
	"errors"
	"testing"
)

func TestGVisorProbeChecks(t *testing.T) {
	good := gvisorProbeFacts{UID: 999, GID: 999, WantUID: 999, WantGID: 999, CapInh: "0000000000000000", CapPrm: "0000000000000000", CapBnd: "0000000000000000", CapAmb: "0000000000000000", CapEff: "0000000000000000", NoNewPrivs: "1", Release: "4.19.0-gvisor", Version: "Linux version 4.19.0-gvisor #1 SMP Sun Jan 10 15:06:54 PST 2016", LoopbackOnly: true, UringENOSYS: true, TCPRefused: true, AbstractRefused: true, FixtureAbsent: true, SocketConnected: true, Openat2: true}
	if rep := checkGVisorFacts(good); !rep.Ready {
		t.Fatal(rep)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*gvisorProbeFacts)
	}{
		{"uid", func(f *gvisorProbeFacts) { f.UID = 1000 }}, {"gid", func(f *gvisorProbeFacts) { f.GID = 1000 }},
		{"CapInh", func(f *gvisorProbeFacts) { f.CapInh = "1" }}, {"CapPrm", func(f *gvisorProbeFacts) { f.CapPrm = "1" }}, {"CapBnd", func(f *gvisorProbeFacts) { f.CapBnd = "1" }}, {"CapAmb", func(f *gvisorProbeFacts) { f.CapAmb = "1" }},
		{"CapEff", func(f *gvisorProbeFacts) { f.CapEff = "1" }}, {"NoNewPrivs", func(f *gvisorProbeFacts) { f.NoNewPrivs = "0" }},
		{"uname", func(f *gvisorProbeFacts) { f.Release = "6.12" }}, {"proc-version", func(f *gvisorProbeFacts) { f.Version = "Linux" }},
		{"io-uring", func(f *gvisorProbeFacts) { f.UringENOSYS = false }}, {"loopback", func(f *gvisorProbeFacts) { f.LoopbackOnly = false }},
		{"public-tcp", func(f *gvisorProbeFacts) { f.TCPRefused = false }}, {"host-abstract", func(f *gvisorProbeFacts) { f.AbstractRefused = false }},
		{"host-fixture", func(f *gvisorProbeFacts) { f.FixtureAbsent = false }}, {"host-socket", func(f *gvisorProbeFacts) { f.SocketConnected = false }},
		{"openat2", func(f *gvisorProbeFacts) { f.Openat2 = false }}, {"read-error", func(f *gvisorProbeFacts) { f.Err = errors.New("read failed") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := good
			tc.mutate(&bad)
			rep := checkGVisorFacts(bad)
			if rep.Ready {
				t.Fatal("accepted failed check")
			}
			found := false
			for _, line := range rep.Lines {
				if line.Check == tc.name && line.Verdict == "fail" {
					found = true
				}
			}
			if !found {
				t.Fatal(rep)
			}
		})
	}
}

func TestGVisorProbeProcInterfaces(t *testing.T) {
	const header = "Inter-|   Receive                                                |  Transmit\n face |bytes packets errs drop fifo frame compressed multicast|bytes packets errs drop fifo colls carrier compressed\n"
	const lo = "    lo: 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n"
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"loopback", header + lo, true},
		{"empty", "", false},
		{"headers only", header, false},
		{"other interface", header + lo + "eth0: 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n", false},
		{"duplicate", header + lo + lo, false},
		{"short row", header + "lo: 0\n", false},
		{"missing colon", header + "lo 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := gvisorLoopbackOnly([]byte(tc.body)); got != tc.want {
				t.Fatalf("loopback=%v want %v", got, tc.want)
			}
		})
	}
}
