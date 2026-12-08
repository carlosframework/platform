package console

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/release"
)

func overlapSize(t *testing.T, name string) cgroup.Size {
	t.Helper()
	s, ok := cgroup.SizeByName(name)
	if !ok {
		t.Fatalf("no size %q", name)
	}
	return s
}

// The worked values of the plan's global constraints (#892).
func TestFleetSizeOverlapWorkedValues(t *testing.T) {
	for _, tc := range []struct {
		total   int64
		largest string
		refused []string
	}{
		{31900, "12g", []string{"16g", "24g"}},
		{64000, "24g", []string{"32g"}},
		{16000, "6g", nil},
		{8000, "large", nil},
	} {
		got, ok := largestOverlapSize(tc.total)
		if !ok || got.Name != tc.largest {
			t.Errorf("largestOverlapSize(%d) = %q %t, want %q", tc.total, got.Name, ok, tc.largest)
		}
		for _, name := range tc.refused {
			s := overlapSize(t, name)
			if !sizeFits(tc.total, s) {
				t.Errorf("%s on %d: sizeFits false, want a size only the overlap rule refuses", name, tc.total)
			}
			if fleetSizeOverlapFits(tc.total, s) {
				t.Errorf("fleetSizeOverlapFits(%d, %s) = true, want false", tc.total, name)
			}
			box := []sizeBox{{Box: "box-1", TotalMiB: tc.total}}
			ref := fleetOverlapRefusal(box, s, 2, fleetOverlapPolicyMsg)
			want := fmt.Sprintf(fleetOverlapPolicyMsg, name, "box-1", tc.largest)
			if ref == nil || ref.Status != http.StatusConflict || ref.Msg != want {
				t.Errorf("fleetOverlapRefusal(%d, %s) = %+v, want 409 %q", tc.total, name, ref, want)
			}
		}
	}
}

var overlapSweepTotals = []int64{8000, 12000, 16000, 24000, 31900, 33000, 48000, 64000, 96000, 128000, 256000, 384000}

// The invariant sweep: every size, every reported total, copies 1 to 3.
func TestFleetOverlapRefusalInvariant(t *testing.T) {
	for _, total := range overlapSweepTotals {
		budget := cgroup.FleetMemoryBudget(total << 20)
		for i, size := range cgroup.Sizes {
			for copies := 1; copies <= 3; copies++ {
				box := []sizeBox{{Box: "box-1", TotalMiB: total}}
				ref := fleetOverlapRefusal(box, size, copies, fleetOverlapCopiesMsg)
				want := copies > 1 && cgroup.FleetSize(size.Name) && 2*size.Limit.MemoryMax > budget
				if (ref != nil) != want {
					t.Fatalf("total %d size %s copies %d: refused %t, want %t", total, size.Name, copies, ref != nil, want)
				}
				if ref == nil {
					continue
				}
				if ref.Status != http.StatusConflict {
					t.Fatalf("total %d size %s: status %d, want 409", total, size.Name, ref.Status)
				}
				named, ok := largestOverlapSize(total)
				if !ok {
					if ref.Msg != fmt.Sprintf(fleetSizeRoomMsg, size.Name, "box-1") {
						t.Fatalf("total %d size %s: %q, want PS-2-C01", total, size.Name, ref.Msg)
					}
					for _, row := range cgroup.Sizes {
						if sizeFits(total, row) && fleetSizeOverlapFits(total, row) {
							t.Fatalf("total %d: largestOverlapSize found none, but %s fits", total, row.Name)
						}
					}
					continue
				}
				if ref.Msg != fmt.Sprintf(fleetOverlapCopiesMsg, size.Name, "box-1", named.Name) {
					t.Fatalf("total %d size %s: %q, want %s named", total, size.Name, ref.Msg, named.Name)
				}
				if !sizeFits(total, named) || !fleetSizeOverlapFits(total, named) {
					t.Fatalf("total %d: named %s does not fit", total, named.Name)
				}
				j := overlapRowIndex(t, named.Name)
				if j >= i {
					t.Fatalf("total %d: named %s is not smaller than refused %s", total, named.Name, size.Name)
				}
				next := cgroup.Sizes[j+1]
				if sizeFits(total, next) && fleetSizeOverlapFits(total, next) {
					t.Fatalf("total %d: %s, the row after named %s, fits too", total, next.Name, named.Name)
				}
			}
		}
	}
}

func overlapRowIndex(t *testing.T, name string) int {
	t.Helper()
	for i, s := range cgroup.Sizes {
		if s.Name == name {
			return i
		}
	}
	t.Fatalf("no row %q", name)
	return -1
}

// Shared sizes are never the predicate's business, whatever the box.
func TestFleetSizeOverlapSharedSizesPass(t *testing.T) {
	for _, total := range append([]int64{0, -1, 100}, overlapSweepTotals...) {
		for _, size := range cgroup.Sizes {
			if cgroup.FleetSize(size.Name) {
				continue
			}
			if !fleetSizeOverlapFits(total, size) {
				t.Errorf("fleetSizeOverlapFits(%d, %s) = false, want true", total, size.Name)
			}
			if ref := fleetOverlapRefusal([]sizeBox{{Box: "box-1", TotalMiB: total}}, size, 3, fleetOverlapPolicyMsg); ref != nil {
				t.Errorf("fleetOverlapRefusal(%d, %s) = %+v, want nil", total, size.Name, ref)
			}
		}
	}
	if fleetSizeOverlapFits(0, overlapSize(t, "4g")) {
		t.Error("fleetSizeOverlapFits(0, 4g) = true, want false: an unknown total holds no fleet size")
	}
}

func TestLargestOverlapSizeNone(t *testing.T) {
	// An unknown total holds what sizeFits allows there: small and standard.
	if s, ok := largestOverlapSize(0); !ok || s.Name != "standard" {
		t.Errorf("largestOverlapSize(0) = %s %t, want standard", s.Name, ok)
	}
	// A 768 MiB box holds no row: small is more than a quarter of it.
	if s, ok := largestOverlapSize(768); ok {
		t.Errorf("largestOverlapSize(768) = %s, want none", s.Name)
	}
	// With no size to name, the refusal is PS-2-C01 for the box, never
	// one naming a size the box cannot hold either.
	for _, msg := range []string{fleetOverlapPolicyMsg, fleetOverlapCopiesMsg} {
		ref := fleetOverlapRefusal([]sizeBox{{Box: "tiny", TotalMiB: 768}}, overlapSize(t, "4g"), 2, msg)
		want := fmt.Sprintf(fleetSizeRoomMsg, "4g", "tiny")
		if ref == nil || ref.Status != http.StatusConflict || ref.Msg != want {
			t.Errorf("refusal = %+v, want 409 %q", ref, want)
		}
	}
}

// The smallest box decides, across mixed totals; ties go by label.
func TestFleetOverlapRefusalSmallestBox(t *testing.T) {
	boxes := []sizeBox{
		{Box: "box-a", TotalMiB: 128000},
		{Box: "box-c", TotalMiB: 31900},
		{Box: "box-b", TotalMiB: 64000},
		{Box: "box-0", TotalMiB: 256000},
		{Box: "box-bb", TotalMiB: 31900},
	}
	ref := fleetOverlapRefusal(boxes, overlapSize(t, "16g"), 2, fleetOverlapPolicyMsg)
	want := fmt.Sprintf(fleetOverlapPolicyMsg, "16g", "box-bb", "12g")
	if ref == nil || ref.Status != http.StatusConflict || ref.Msg != want {
		t.Fatalf("refusal = %+v, want 409 %q", ref, want)
	}
	if ref := fleetOverlapRefusal(boxes, overlapSize(t, "12g"), 2, fleetOverlapPolicyMsg); ref != nil {
		t.Fatalf("12g on a smallest box of 31900: %+v, want nil", ref)
	}
}

func TestFleetOverlapRefusalNoTotal(t *testing.T) {
	boxes := []sizeBox{{Box: "box-a", TotalMiB: 64000}, {Box: "box-b", TotalMiB: 0}}
	ref := fleetOverlapRefusal(boxes, overlapSize(t, "4g"), 2, fleetOverlapCopiesMsg)
	want := fmt.Sprintf(sizeNoTotalMsg, "box-b")
	if ref == nil || ref.Status != http.StatusConflict || ref.Msg != want {
		t.Fatalf("refusal = %+v, want 409 %q", ref, want)
	}
}

func TestFleetOverlapRefusalPasses(t *testing.T) {
	g32 := overlapSize(t, "32g")
	if ref := fleetOverlapRefusal(nil, g32, 2, fleetOverlapPolicyMsg); ref != nil {
		t.Errorf("no boxes: %+v, want nil", ref)
	}
	if ref := fleetOverlapRefusal([]sizeBox{{Box: "box-a", TotalMiB: 0}}, g32, 1, fleetOverlapPolicyMsg); ref != nil {
		t.Errorf("copies 1: %+v, want nil", ref)
	}
	if ref := fleetOverlapRefusal([]sizeBox{{Box: "box-a", TotalMiB: 0}}, g32, 0, fleetOverlapPolicyMsg); ref != nil {
		t.Errorf("copies 0: %+v, want nil", ref)
	}
}

func TestAppCopiesOf(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	s := &Server{cfg: Config{Releases: st}}
	acct := &Account{Sqid: "bac"}
	if n, err := s.appCopiesOf(ctx, acct, "shop"); err != nil || n != 1 {
		t.Fatalf("absent manifest: %d %v, want 1", n, err)
	}
	if _, err := appconfig.SetCopies(ctx, st, "bac", "shop", 3); err != nil {
		t.Fatal(err)
	}
	if n, err := s.appCopiesOf(ctx, acct, "shop"); err != nil || n != 3 {
		t.Fatalf("copies 3: %d %v, want 3", n, err)
	}
	if _, err := st.Put(ctx, appconfig.Key("bac", "broken"), []byte("{"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.appCopiesOf(ctx, acct, "broken"); err == nil {
		t.Fatal("unreadable manifest: no error")
	}
}
