package instancectl

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
)

// The byte-identical proof for root (#329, plan 3 Task 12): with no size
// column every start, slice and parent line root writes is main's. Every
// literal below was produced by main's own code at 953b9fda (the plan's
// merge base, ruling C9), driven through the same fakes as here, and was
// confirmed unchanged at origin/main 6bead9d5. Main's startGen (236753a7,
// genView) skips the slice's set-property when it already carries the
// tier, so the generation start is pinned on both of its paths: a cold
// slice, and a slice already at the tier. The egress asserter is nil here,
// as in main's own golden tests; plan 2 proves its part separately.

const identicalHost = "shop-a.example.com"

// identicalTier is one tier's main output (953b9fda).
type identicalTier struct {
	name string
	tier cgroup.Limit
	// memory is the tier's memory as main writes it: MemoryMax, MemoryHigh
	// and MemorySwapMax in the show answer the fakes give back.
	max, high string
	// cpuShown is CPUQuotaPerSecUSec as systemd shows main's CPUQuota.
	cpuShown string
	// sliceTier is sliceTier's one set-property line (953b9fda).
	sliceTier string
	// dropIn is GenDropIn(identicalHost, 3, tier) (953b9fda).
	dropIn string
}

var identicalTiers = []identicalTier{
	{
		name: "TierDefault", tier: cgroup.TierDefault,
		max: "536870912", high: "483183819", cpuShown: "1s",
		// 953b9fda: sliceTier(ctx, systemctl, "shop-a.example.com", cgroup.TierDefault)
		sliceTier: `set-property --runtime carlos-instances-shop\x2da.example.com.slice MemoryMax=536870912 MemoryHigh=483183819 MemorySwapMax=536870912 CPUWeight=100 CPUQuota=100% IOWeight=100`,
		// 953b9fda: GenDropIn("shop-a.example.com", 3, cgroup.TierDefault)
		dropIn: `# Written by carlos instance-control for one generation; removed when it stops (zero-downtime plan 2).
[Service]
Slice=carlos-instances-shop\x2da.example.com.slice
BindPaths=/data/instances/shop-a.example.com /run/carlos/instances/shop-a.example.com
ReadWritePaths=/data/instances/shop-a.example.com /run/carlos/instances/shop-a.example.com
WorkingDirectory=/data/instances/shop-a.example.com
BindReadOnlyPaths=/run/carlos-control/exe/shop-a.example.com@3/app:/opt/carlos/app /run/carlos-control/exe/shop-a.example.com@3/live:/opt/carlos/live
StandardOutput=file:/run/carlos/logs/shop-a.example.com@3.run.sock
MemoryMax=536870912
MemoryHigh=483183819
MemorySwapMax=536870912
`,
	},
	{
		name: "TierChildren", tier: cgroup.TierChildren,
		max: "1073741824", high: "966367638", cpuShown: "2s",
		// 953b9fda: sliceTier(ctx, systemctl, "shop-a.example.com", cgroup.TierChildren)
		sliceTier: `set-property --runtime carlos-instances-shop\x2da.example.com.slice MemoryMax=1073741824 MemoryHigh=966367638 MemorySwapMax=1073741824 CPUWeight=100 CPUQuota=200% IOWeight=100`,
		// 953b9fda: GenDropIn("shop-a.example.com", 3, cgroup.TierChildren)
		dropIn: `# Written by carlos instance-control for one generation; removed when it stops (zero-downtime plan 2).
[Service]
Slice=carlos-instances-shop\x2da.example.com.slice
BindPaths=/data/instances/shop-a.example.com /run/carlos/instances/shop-a.example.com
ReadWritePaths=/data/instances/shop-a.example.com /run/carlos/instances/shop-a.example.com
WorkingDirectory=/data/instances/shop-a.example.com
BindReadOnlyPaths=/run/carlos-control/exe/shop-a.example.com@3/app:/opt/carlos/app /run/carlos-control/exe/shop-a.example.com@3/live:/opt/carlos/live
StandardOutput=file:/run/carlos/logs/shop-a.example.com@3.run.sock
MemoryMax=1073741824
MemoryHigh=966367638
MemorySwapMax=1073741824
`,
	},
}

// The unit and slice names main uses for identicalHost (953b9fda).
const (
	identicalRunUnit     = `carlos-instance@shop\x2da.example.com.service`
	identicalSidecarUnit = `carlos-instance-sidecar@shop\x2da.example.com.service`
	identicalGenUnit     = `carlos-instance-gen@shop\x2da.example.com:3.service`
	identicalSlice       = `carlos-instances-shop\x2da.example.com.slice`
	// identicalGenShow is main's startGen look at systemd, genView (236753a7,
	// as at 953b9fda), with the MemoryDenyWriteExecute #405 reads too: the
	// one property jit adds to the show, nothing about the size.
	identicalGenShow = "show -p Slice,NeedDaemonReload,MemoryMax,MemoryHigh,MemorySwapMax,CPUWeight,CPUQuotaPerSecUSec,IOWeight,MemoryDenyWriteExecute " + identicalGenUnit + " " + identicalSlice
)

func TestNoSizeColumnIsByteIdenticalToMain(t *testing.T) {
	for _, tc := range identicalTiers {
		t.Run(tc.name, func(t *testing.T) {
			memoryMax := strconv.FormatInt(tc.tier.MemoryMax, 10)

			// sliceTier's set-property line (953b9fda).
			ctl := &fakeCtl{}
			if err := sliceTier(context.Background(), ctl.run, identicalHost, tc.tier); err != nil {
				t.Fatal(err)
			}
			if got := ctl.joined(); got != tc.sliceTier {
				t.Errorf("sliceTier =\n%s\nmain (953b9fda) =\n%s", got, tc.sliceTier)
			}

			// The generation drop-in (953b9fda).
			if got := GenDropIn(identicalHost, 3, tc.tier); got != tc.dropIn {
				t.Errorf("GenDropIn =\n%s\nmain (953b9fda) =\n%s", got, tc.dropIn)
			}

			// A run and a sidecar start: main's /start (953b9fda) is the tier,
			// the start and the invocation read, nothing else. The read's
			// one added property, MemoryDenyWriteExecute, is jit's post-start
			// check (#405 Task 4), not size's.
			for role, unit := range map[string]string{"run": identicalRunUnit, "sidecar": identicalSidecarUnit} {
				ctl := &fakeCtl{answers: map[string]string{binaryPostStartShow: binaryPostStartAnswer("abc123")}}
				_, c := newServer(t, ctl)
				resp := post(t, c, "/start?host="+identicalHost+"&role="+role+"&memory_max="+memoryMax)
				resp.Body.Close()
				if resp.StatusCode != 200 {
					t.Fatalf("%s start: status %d, main (953b9fda) answers 200", role, resp.StatusCode)
				}
				// 953b9fda: the systemctl calls of POST /start?role=<role>.
				want := tc.sliceTier + "\n" +
					"start " + unit + "\n" +
					binaryPostStartShow + " " + unit
				if got := ctl.joined(); got != want {
					t.Errorf("%s start calls =\n%s\nmain (953b9fda) =\n%s", role, got, want)
				}
			}

			// A generation start on each of main's two paths (236753a7 genView,
			// as at 953b9fda): the slice is cold and gets the tier, or it
			// already carries the tier and set-property is skipped.
			unitShow := "Slice=" + identicalSlice + "\nNeedDaemonReload=no\nMemoryMax=" + tc.max + "\nMemoryHigh=" + tc.high + "\nMemorySwapMax=" + tc.max + "\nMemoryDenyWriteExecute=yes\n"
			sliceAtTier := "\nSlice=carlos.slice\nNeedDaemonReload=no\nMemoryMax=" + tc.max + "\nMemoryHigh=" + tc.high + "\nMemorySwapMax=" + tc.max +
				"\nCPUWeight=100\nCPUQuotaPerSecUSec=" + tc.cpuShown + "\nIOWeight=100\n"
			for _, path := range []struct {
				name, show, want string
			}{
				// 953b9fda: StartGen on a slice that does not carry the tier.
				{"cold slice", unitShow, identicalGenShow + "\n" +
					tc.sliceTier + "\n" +
					"start " + identicalGenUnit + "\n" +
					binaryPostStartShow + " " + identicalGenUnit},
				// 953b9fda: StartGen on a slice already at the tier.
				{"slice at the tier", unitShow + sliceAtTier, identicalGenShow + "\n" +
					"start " + identicalGenUnit + "\n" +
					binaryPostStartShow + " " + identicalGenUnit},
			} {
				ctl := genCtl()
				ctl.answers["show -p Slice,NeedDaemonReload,MemoryMax,MemoryHigh,MemorySwapMax"] = path.show
				_, sock, dropins := genServer(t, ctl)
				inv, err := NewClient(sock).StartGen(context.Background(), identicalHost, 3, tc.tier.MemoryMax)
				if err != nil || inv.InvocationID != "abc123" {
					t.Fatalf("%s: StartGen = %q, %v; main (953b9fda) answers abc123", path.name, inv, err)
				}
				if got := ctl.joined(); got != path.want {
					t.Errorf("%s: generation start calls =\n%s\nmain (953b9fda) =\n%s", path.name, got, path.want)
				}
				raw, err := os.ReadFile(filepath.Join(dropins, identicalGenUnit+".d", DropInName))
				if err != nil || string(raw) != tc.dropIn {
					t.Errorf("%s: drop-in on disk = %q, %v; main (953b9fda) writes\n%s", path.name, raw, err, tc.dropIn)
				}
			}
		})
	}
	t.Run("parent", identicalParent)
}

// identicalParent pins /parent's line for each tier and each overlap sum
// main's swap asks for (953b9fda): one tier, two of the same, and children
// plus default.
func identicalParent(t *testing.T) {
	for _, tc := range []struct {
		memoryMax int64
		want      string
	}{
		// 953b9fda: POST /parent?memory_max=536870912 (TierDefault)
		{536870912, `set-property --runtime carlos-instances-shop\x2da.example.com.slice MemoryMax=536870912 MemoryHigh=483183819 MemorySwapMax=536870912`},
		// 953b9fda: POST /parent?memory_max=1073741824 (TierChildren, or TierDefault twice)
		{1073741824, `set-property --runtime carlos-instances-shop\x2da.example.com.slice MemoryMax=1073741824 MemoryHigh=966367638 MemorySwapMax=1073741824`},
		// 953b9fda: POST /parent?memory_max=1610612736 (TierChildren plus TierDefault)
		{1610612736, `set-property --runtime carlos-instances-shop\x2da.example.com.slice MemoryMax=1610612736 MemoryHigh=1449551457 MemorySwapMax=1610612736`},
		// 953b9fda: POST /parent?memory_max=2147483648 (TierChildren twice)
		{2147483648, `set-property --runtime carlos-instances-shop\x2da.example.com.slice MemoryMax=2147483648 MemoryHigh=1932735276 MemorySwapMax=2147483648`},
	} {
		ctl := genCtl()
		_, c := newServer(t, ctl)
		resp := post(t, c, "/parent?host="+identicalHost+"&memory_max="+strconv.FormatInt(tc.memoryMax, 10))
		resp.Body.Close()
		if resp.StatusCode != 204 {
			t.Fatalf("/parent %d: status %d, main (953b9fda) answers 204", tc.memoryMax, resp.StatusCode)
		}
		if got := ctl.joined(); got != tc.want {
			t.Errorf("/parent %d =\n%s\nmain (953b9fda) =\n%s", tc.memoryMax, got, tc.want)
		}
	}
}
