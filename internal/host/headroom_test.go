package host

import "testing"

func TestParseMemAvailable(t *testing.T) {
	const meminfo = "MemTotal:       16000000 kB\nMemFree:          500000 kB\nMemAvailable:    2263040 kB\n"
	if got := parseMemAvailableMiB(meminfo); got != 2210 {
		t.Fatalf("got %d, want 2210", got)
	}
	if got := parseMemAvailableMiB("MemTotal: 1 kB\n"); got != 0 {
		t.Fatalf("no MemAvailable line: got %d, want 0", got)
	}
	if got := parseMemAvailableMiB("MemAvailable: lots kB\n"); got != 0 {
		t.Fatalf("unparseable: got %d, want 0", got)
	}
}

func TestHeadroomOnlyPublishedWithTheCapability(t *testing.T) {
	reg := edgesTestRegistry(t)
	if got := headroomFor(nil, t.TempDir(), reg); got != nil {
		t.Fatalf("flag off: headroom = %+v, want nil", got)
	}
	if got := headroomFor([]string{capRegionHA1}, t.TempDir(), reg); got == nil {
		t.Fatal("flag on: headroom is nil")
	}
}
