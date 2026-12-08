package instancectl

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// The size read-back and process sizes (#1743, spec §6.5, §6.7): GET /size
// reads each worker slice of the copy physically present (HostSlices)
// beside the copy's own, and lists those with a size of their own under
// workers. A reverted residue (MemoryMax=infinity) has none and is left
// out. POST /size still writes the copy's slice alone: a worker slice's
// shares are its own size's, set at the worker's start.
func TestSizeReadBackListsWorkerSlices(t *testing.T) {
	sidekiq := WorkerSliceName(sizeHost, "sidekiq")
	mailJobs := WorkerSliceName(sizeHost, "mail-jobs")
	other := WorkerSliceName("shop-b.example.com", "sidekiq")
	const show = "show -p MemoryMax -p CPUQuotaPerSecUSec -p CPUWeight -p IOWeight "
	newCtl := func() *fakeCtl {
		return &fakeCtl{answers: map[string]string{
			sizeReadBack:    "MemoryMax=12884901888\nCPUQuotaPerSecUSec=24s\nCPUWeight=200\nIOWeight=200\n",
			show + sidekiq:  "MemoryMax=12884901888\nCPUQuotaPerSecUSec=24s\nCPUWeight=200\nIOWeight=200\n",
			show + mailJobs: "MemoryMax=infinity\nCPUQuotaPerSecUSec=infinity\nCPUWeight=[not set]\nIOWeight=[not set]\n",
			show + other:    "MemoryMax=8589934592\n",
		}}
	}
	layOut := func(s *Server) {
		for _, slice := range []string{sizeSlice, sidekiq, mailJobs, other} {
			if err := os.MkdirAll(filepath.Join(s.CgroupRoot, parentSlices, slice), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}

	ctl := newCtl()
	s, c := newServer(t, ctl)
	layOut(s)
	resp, err := c.Get("http://control/size?host=" + sizeHost)
	if err != nil {
		t.Fatal(err)
	}
	var rb SizeReadBack
	err = json.NewDecoder(resp.Body).Decode(&rb)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || err != nil {
		t.Fatalf("GET /size: %d, %v", resp.StatusCode, err)
	}
	want := SizeReadBack{SliceMemoryMax: 12884901888, CPUQuotaPercent: 2400, CPUWeight: 200, IOWeight: 200,
		Workers: map[string]SizeReadBack{"sidekiq": {SliceMemoryMax: 12884901888, CPUQuotaPercent: 2400, CPUWeight: 200, IOWeight: 200}}}
	if !reflect.DeepEqual(rb, want) {
		t.Errorf("read-back = %+v, want %+v", rb, want)
	}
	if got := rb.Workers["sidekiq"].SliceMemoryMax; got != 12884901888 {
		t.Errorf("workers.sidekiq.slice_memory_max = %d, want 12884901888", got)
	}
	if _, listed := rb.Workers["mail-jobs"]; listed {
		t.Error("a worker slice whose MemoryMax is infinity is listed; a reverted residue has no size of its own")
	}
	for _, call := range strings.Split(ctl.joined(), "\n") {
		if strings.HasSuffix(call, other) {
			t.Errorf("GET /size read another copy's worker slice: %s", call)
		}
		if !strings.HasPrefix(call, show) {
			t.Errorf("GET /size made a call that is not a read: %s", call)
		}
	}

	// POST /size writes the copy's slice alone, then reads every slice.
	ctl = newCtl()
	s, c = newServer(t, ctl)
	layOut(s)
	status, body := postSize(t, c, "host="+sizeHost+"&size=large")
	if status != http.StatusOK {
		t.Fatalf("POST /size: %d: %s", status, body)
	}
	var writes int
	for _, call := range strings.Split(ctl.joined(), "\n") {
		if !strings.HasPrefix(call, "set-property") {
			continue
		}
		writes++
		if !strings.HasPrefix(call, "set-property --runtime "+sizeSlice+" ") {
			t.Errorf("POST /size wrote a slice other than the copy's: %s", call)
		}
	}
	if writes != 1 {
		t.Errorf("POST /size made %d writes, want 1:\n%s", writes, ctl.joined())
	}
	if !strings.Contains(body, `"workers":{"sidekiq":`) {
		t.Errorf("POST /size answered %s, want the worker slice's read-back too", body)
	}
}

// The plain case is byte-identical: a copy with no worker slice answers
// the read-back it always did, with no workers key and no further call.
func TestSizeReadBackWithoutWorkerSlicesIsUnchanged(t *testing.T) {
	ctl := sizeCtl("CPUWeight=100\nIOWeight=100\nMemoryMax=536870912\nCPUQuotaPerSecUSec=1s\n")
	s, c := newServer(t, ctl)
	// The parent is there, with the copy's slice alone in it.
	if err := os.MkdirAll(filepath.Join(s.CgroupRoot, parentSlices, sizeSlice), 0o755); err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get("http://control/size?host=" + sizeHost)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["workers"]; ok {
		t.Errorf("a copy with no worker slice answers a workers key: %v", raw)
	}
	if len(raw) != 4 {
		t.Errorf("read-back keys = %v, want the four it always had", raw)
	}
	if got := ctl.joined(); got != sizeReadBack {
		t.Errorf("GET /size calls =\n%s\nwant the read-back only", got)
	}
}

// A worker slice that cannot be read back is a 502, as the copy's is: the
// caller cannot tell what is in force.
func TestSizeReadBackWorkerSliceFailureIs502(t *testing.T) {
	sidekiq := WorkerSliceName(sizeHost, "sidekiq")
	ctl := sizeCtl("MemoryMax=536870912\n")
	ctl.fail = map[string]error{"show -p MemoryMax -p CPUQuotaPerSecUSec -p CPUWeight -p IOWeight " + sidekiq: errSizeWrite}
	s, c := newServer(t, ctl)
	if err := os.MkdirAll(filepath.Join(s.CgroupRoot, parentSlices, sidekiq), 0o755); err != nil {
		t.Fatal(err)
	}
	resp, err := c.Get("http://control/size?host=" + sizeHost)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("GET /size with an unreadable worker slice: %d, want 502", resp.StatusCode)
	}
}
