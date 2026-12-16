package instancectl

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
)

const fleetGiB = int64(1) << 30

func fleetGate(total int64) func(*Server) {
	return func(s *Server) {
		s.Fleet = cgroup.FleetGate{Fleet: true, MemTotal: func() (int64, error) { return total, nil }}
	}
}

// TestFleetSizeRootValidator: root takes a fleet size only from its own
// fleet gate (#892 S2, P2/P4/P6), through the real handlers. A shared box
// (the zero gate) refuses a fleet start and a parent only a fleet row
// makes valid, and still takes today's 4 GiB parent; a fleet box with the
// budget takes a fleet start; a gVisor slice and a claim never take one.
func TestFleetSizeRootValidator(t *testing.T) {
	const host = "bill-2.example.com"
	t.Run("zero gate", func(t *testing.T) {
		ctl := &fakeCtl{answers: map[string]string{"show -p InvocationID --value": "abc123\n"}}
		_, c := newServer(t, ctl)
		for _, path := range []string{
			"/parent?host=" + host + "&memory_max=" + strconv.FormatInt(6*fleetGiB, 10),
			"/start?host=" + host + "&role=run&memory_max=" + strconv.FormatInt(4*fleetGiB, 10),
		} {
			resp := post(t, c, path)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("%s: status %d (%s), want 400", path, resp.StatusCode, body)
			}
		}
		if got := ctl.joined(); got != "" {
			t.Fatalf("a refused fleet size reached systemctl:\n%s", got)
		}
		resp := post(t, c, "/parent?host="+host+"&memory_max="+strconv.FormatInt(4*fleetGiB, 10))
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Errorf("/parent 4 GiB (xlarge+xlarge): status %d, want 204", resp.StatusCode)
		}
	})
	t.Run("fleet gate 8 GiB", func(t *testing.T) {
		ctl := &fakeCtl{answers: map[string]string{binaryPostStartShow: binaryPostStartAnswer("abc123")}}
		_, c := newServer(t, ctl, fleetGate(8*fleetGiB))
		six := strconv.FormatInt(6*fleetGiB, 10)
		resp := post(t, c, "/start?host="+host+"&role=run&memory_max="+six)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("start 6g: status %d, want 200", resp.StatusCode)
		}
		want := "set-property --runtime carlos-instances-bill\\x2d2.example.com.slice MemoryMax=" + six + " MemoryHigh=" + strconv.FormatInt(cgroup.HighOf(6*fleetGiB), 10) + " MemorySwapMax=" + six + " CPUWeight=200 CPUQuota=1200% IOWeight=200"
		if first, _, _ := strings.Cut(ctl.joined(), "\n"); first != want {
			t.Errorf("first systemctl line\n%s\nwant\n%s", first, want)
		}
		// 8g is over the budget (7 GiB): refused before systemctl.
		ctl2 := &fakeCtl{}
		_, c2 := newServer(t, ctl2, fleetGate(8*fleetGiB))
		resp = post(t, c2, "/start?host="+host+"&role=run&memory_max="+strconv.FormatInt(8*fleetGiB, 10))
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || ctl2.joined() != "" {
			t.Errorf("start 8g on an 8 GiB box: status %d, calls %q; want 400 and none", resp.StatusCode, ctl2.joined())
		}
	})
	t.Run("gvisor slice tier", func(t *testing.T) {
		ctl := &fakeCtl{}
		s, _ := newServer(t, ctl, fleetGate(64*fleetGiB), func(s *Server) { s.SandboxEffective = execsandbox.EffectiveGVisor })
		four, _ := cgroup.SizeByName("4g")
		if err := s.setTier(context.Background(), host, four.Limit); err == nil {
			t.Error("setTier 4g on a gVisor box: nil, want a refusal")
		}
		if got := ctl.joined(); got != "" {
			t.Errorf("a refused gVisor tier reached systemctl: %s", got)
		}
		xl, _ := cgroup.SizeByName("xlarge")
		if err := s.setTier(context.Background(), host, xl.Limit); err != nil {
			t.Errorf("setTier xlarge on a gVisor box: %v", err)
		}
	})
	t.Run("claim tier", func(t *testing.T) {
		if _, ok := claimTier(4 * fleetGiB); ok {
			t.Error("claimTier(4g) took a fleet size")
		}
	})
}

// TestFleetSizeLiveSizeRefused: /size naming a fleet size on a box whose
// gate refuses it is refused before any write; a shared size still
// applies.
func TestFleetSizeLiveSizeRefused(t *testing.T) {
	ctl := sizeCtl("MemoryMax=536870912\nCPUQuotaPerSecUSec=4s\nCPUWeight=200\nIOWeight=200\n")
	_, c := newServer(t, ctl)
	status, body := postSize(t, c, "host="+sizeHost+"&size=192g")
	if status != http.StatusBadRequest {
		t.Errorf("/size 192g: status %d (%s), want 400", status, body)
	}
	if got := ctl.joined(); got != "" {
		t.Fatalf("/size 192g called systemctl:\n%s", got)
	}
	status, body = postSize(t, c, "host="+sizeHost+"&size=xlarge")
	if status != http.StatusOK {
		t.Errorf("/size xlarge: status %d (%s), want 200", status, body)
	}
	if !strings.Contains(ctl.joined(), "CPUQuota=400%") {
		t.Errorf("/size xlarge did not apply: %s", ctl.joined())
	}
}

// TestFleetSizeSliceAtTier: a slice systemd shows at a fleet tier (the
// quota at a minute and over, "1min 4s") reads as at that tier, so a start
// skips the set-property it does not need, and a different quota does not.
// The shows are literal, as systemd 257 prints them.
func TestFleetSizeSliceAtTier(t *testing.T) {
	for _, tc := range []struct {
		gib  int64
		show string
	}{
		{24, "MemoryMax=25769803776\nMemoryHigh=23192823393\nMemorySwapMax=25769803776\nCPUWeight=200\nCPUQuotaPerSecUSec=48s\nIOWeight=200\n"},
		{32, "MemoryMax=34359738368\nMemoryHigh=30923764524\nMemorySwapMax=34359738368\nCPUWeight=200\nCPUQuotaPerSecUSec=1min 4s\nIOWeight=200\n"},
		{48, "MemoryMax=51539607552\nMemoryHigh=46385646795\nMemorySwapMax=51539607552\nCPUWeight=200\nCPUQuotaPerSecUSec=1min 36s\nIOWeight=200\n"},
		{96, "MemoryMax=103079215104\nMemoryHigh=92771293590\nMemorySwapMax=103079215104\nCPUWeight=200\nCPUQuotaPerSecUSec=3min 12s\nIOWeight=200\n"},
		{192, "MemoryMax=206158430208\nMemoryHigh=185542587180\nMemorySwapMax=206158430208\nCPUWeight=200\nCPUQuotaPerSecUSec=6min 24s\nIOWeight=200\n"},
	} {
		tier := cgroup.Limit{MemoryMax: tc.gib * fleetGiB}
		if !sliceAtTier(parseShow(tc.show), tier) {
			t.Errorf("%dg: sliceAtTier = false for systemd's own show", tc.gib)
		}
		other := strings.Replace(tc.show, "CPUQuotaPerSecUSec=", "CPUQuotaPerSecUSec=1h ", 1)
		if sliceAtTier(parseShow(other), tier) {
			t.Errorf("%dg: sliceAtTier = true with another quota", tc.gib)
		}
	}
}

// TestFleetSizeLiveSizeReadsBack: /size 32g on a fleet box with the budget
// writes 32g's shares and reads systemd's "1min 4s" back as 6400 percent,
// so the activator sees the resize land.
func TestFleetSizeLiveSizeReadsBack(t *testing.T) {
	ctl := sizeCtl("MemoryMax=34359738368\nCPUQuotaPerSecUSec=1min 4s\nCPUWeight=200\nIOWeight=200\n")
	_, c := newServer(t, ctl, fleetGate(64*fleetGiB))
	status, body := postSize(t, c, "host="+sizeHost+"&size=32g")
	if status != http.StatusOK {
		t.Fatalf("/size 32g: status %d (%s)", status, body)
	}
	if !strings.Contains(ctl.joined(), "CPUWeight=200 CPUQuota=6400% IOWeight=200") {
		t.Errorf("/size 32g wrote: %s", ctl.joined())
	}
	if !strings.Contains(body, `"cpu_quota_percent":6400`) {
		t.Errorf("/size 32g read back %s, want cpu_quota_percent 6400", body)
	}
}
