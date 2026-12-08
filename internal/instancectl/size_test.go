package instancectl

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

const sizeHost = "shop-a.example.com"

var errSizeWrite = errors.New("exit status 1")

var (
	sizeSlice = SliceName(sizeHost)
	// sizeReadBack is the read-back's one show.
	sizeReadBack = "show -p MemoryMax -p CPUQuotaPerSecUSec -p CPUWeight -p IOWeight " + sizeSlice
)

// sizeCtl answers the read-back with the given show.
func sizeCtl(show string) *fakeCtl {
	return &fakeCtl{answers: map[string]string{sizeReadBack: show}}
}

func postSize(t *testing.T, c *http.Client, query string) (int, string) {
	t.Helper()
	resp, err := c.Post("http://control/size?"+query, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// Ruling 12 (spec §5.4 rev 10): /size writes the slice's CPU and IO
// shares and nothing else, then reads the slice back. Memory stays where
// the slice's start put it.
func TestSizeWritesOnlyCPUAndIO(t *testing.T) {
	for _, tc := range []struct {
		size, write, show string
		want              SizeReadBack
	}{
		{"small", `set-property --runtime carlos-instances-shop\x2da.example.com.slice CPUWeight=50 CPUQuota=50% IOWeight=50`,
			"MemoryMax=536870912\nCPUQuotaPerSecUSec=500ms\nCPUWeight=50\nIOWeight=50\n",
			SizeReadBack{SliceMemoryMax: 536870912, CPUQuotaPercent: 50, CPUWeight: 50, IOWeight: 50}},
		{"xlarge", `set-property --runtime carlos-instances-shop\x2da.example.com.slice CPUWeight=200 CPUQuota=400% IOWeight=200`,
			"MemoryMax=536870912\nCPUQuotaPerSecUSec=4s\nCPUWeight=200\nIOWeight=200\n",
			SizeReadBack{SliceMemoryMax: 536870912, CPUQuotaPercent: 400, CPUWeight: 200, IOWeight: 200}},
	} {
		ctl := sizeCtl(tc.show)
		_, c := newServer(t, ctl)
		status, body := postSize(t, c, "host="+sizeHost+"&size="+tc.size)
		if status != http.StatusOK {
			t.Fatalf("%s: status %d: %s", tc.size, status, body)
		}
		if got, want := ctl.joined(), tc.write+"\n"+sizeReadBack; got != want {
			t.Errorf("%s: calls =\n%s\nwant\n%s", tc.size, got, want)
		}
		for _, line := range strings.Split(ctl.joined(), "\n") {
			if strings.HasPrefix(line, "set-property") && strings.Contains(line, "Memory") {
				t.Errorf("%s: /size wrote a memory property: %s", tc.size, line)
			}
		}
		var rb SizeReadBack
		if err := json.Unmarshal([]byte(body), &rb); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(rb, tc.want) {
			t.Errorf("%s: read-back = %+v, want %+v", tc.size, rb, tc.want)
		}
	}
}

// memory_max and gen no longer exist: a request carrying either is a
// caller from before ruling 12, refused before any systemctl call.
func TestSizeRefusesBadInputs(t *testing.T) {
	for _, q := range []string{
		"host=" + sizeHost + "&size=huge",
		"host=" + sizeHost + "&size=Large",
		"host=" + sizeHost,
		"host=" + sizeHost + "&size=large&memory_max=1073741824",
		"host=" + sizeHost + "&size=large&memory_max=",
		"host=" + sizeHost + "&size=large&gen=3",
		"host=" + sizeHost + "&size=large&gen=",
		"host=../etc&size=large",
		"host=&size=large",
	} {
		ctl := sizeCtl("")
		_, c := newServer(t, ctl)
		if status, body := postSize(t, c, q); status != http.StatusBadRequest {
			t.Errorf("%s: status %d: %s, want 400", q, status, body)
		}
		if got := ctl.joined(); got != "" {
			t.Errorf("%s: systemctl called:\n%s", q, got)
		}
	}
	for _, q := range []string{"host=../etc", "host=" + sizeHost + "&gen=3", "host=" + sizeHost + "&memory_max=536870912"} {
		ctl := sizeCtl("")
		_, c := newServer(t, ctl)
		resp, err := c.Get("http://control/size?" + q)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s: %d, want 400", q, resp.StatusCode)
		}
		if got := ctl.joined(); got != "" {
			t.Errorf("GET %s: systemctl called:\n%s", q, got)
		}
	}
}

func TestSizeWriteFailureIs502(t *testing.T) {
	ctl := sizeCtl("MemoryMax=536870912\n")
	ctl.fail = map[string]error{"set-property --runtime " + sizeSlice: errSizeWrite}
	_, c := newServer(t, ctl)
	if status, body := postSize(t, c, "host="+sizeHost+"&size=large"); status != http.StatusBadGateway {
		t.Fatalf("status %d: %s, want 502", status, body)
	}
	if got := ctl.joined(); strings.Contains(got, sizeReadBack) {
		t.Errorf("a failed write was read back as if applied:\n%s", got)
	}
	// A read-back that fails after the write is a 502 too: the caller
	// cannot tell what is in force.
	ctl = sizeCtl("")
	ctl.fail = map[string]error{sizeReadBack: errSizeWrite}
	_, c = newServer(t, ctl)
	if status, body := postSize(t, c, "host="+sizeHost+"&size=large"); status != http.StatusBadGateway {
		t.Fatalf("read-back failure: status %d: %s, want 502", status, body)
	}
}

func TestSizeReadBackServesTheSlice(t *testing.T) {
	ctl := sizeCtl("CPUWeight=100\nIOWeight=100\nMemoryMax=536870912\nCPUQuotaPerSecUSec=1s\n")
	_, c := newServer(t, ctl)
	resp, err := c.Get("http://control/size?host=" + sizeHost)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var rb SizeReadBack
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&rb) != nil {
		t.Fatalf("GET /size: %d", resp.StatusCode)
	}
	if want := (SizeReadBack{SliceMemoryMax: 536870912, CPUQuotaPercent: 100, CPUWeight: 100, IOWeight: 100}); !reflect.DeepEqual(rb, want) {
		t.Errorf("read-back = %+v, want %+v", rb, want)
	}
	if got := ctl.joined(); got != sizeReadBack {
		t.Errorf("GET /size calls =\n%s\nwant the read-back only", got)
	}
}

func TestSizeReadBackParsesSystemd(t *testing.T) {
	for _, tc := range []struct {
		slice string
		want  SizeReadBack
	}{
		{"MemoryMax=268435456\nCPUQuotaPerSecUSec=500ms\nCPUWeight=50\nIOWeight=50\n",
			SizeReadBack{SliceMemoryMax: 268435456, CPUQuotaPercent: 50, CPUWeight: 50, IOWeight: 50}},
		{"MemoryMax=536870912\nCPUQuotaPerSecUSec=1s\nCPUWeight=100\nIOWeight=100\n",
			SizeReadBack{SliceMemoryMax: 536870912, CPUQuotaPercent: 100, CPUWeight: 100, IOWeight: 100}},
		{"MemoryMax=1073741824\nCPUQuotaPerSecUSec=2s\nCPUWeight=100\nIOWeight=100\n",
			SizeReadBack{SliceMemoryMax: 1073741824, CPUQuotaPercent: 200, CPUWeight: 100, IOWeight: 100}},
		{"MemoryMax=2147483648\nCPUQuotaPerSecUSec=4s\nCPUWeight=200\nIOWeight=200\n",
			SizeReadBack{SliceMemoryMax: 2147483648, CPUQuotaPercent: 400, CPUWeight: 200, IOWeight: 200}},
		// #892 S2: fleet rows at a minute and over, as systemd 257 prints them.
		{"MemoryMax=34359738368\nCPUQuotaPerSecUSec=1min 4s\nCPUWeight=200\nIOWeight=200\n",
			SizeReadBack{SliceMemoryMax: 34359738368, CPUQuotaPercent: 6400, CPUWeight: 200, IOWeight: 200}},
		{"MemoryMax=51539607552\nCPUQuotaPerSecUSec=1min 36s\nCPUWeight=200\nIOWeight=200\n",
			SizeReadBack{SliceMemoryMax: 51539607552, CPUQuotaPercent: 9600, CPUWeight: 200, IOWeight: 200}},
		{"MemoryMax=103079215104\nCPUQuotaPerSecUSec=3min 12s\nCPUWeight=200\nIOWeight=200\n",
			SizeReadBack{SliceMemoryMax: 103079215104, CPUQuotaPercent: 19200, CPUWeight: 200, IOWeight: 200}},
		{"MemoryMax=206158430208\nCPUQuotaPerSecUSec=6min 24s\nCPUWeight=200\nIOWeight=200\n",
			SizeReadBack{SliceMemoryMax: 206158430208, CPUQuotaPercent: 38400, CPUWeight: 200, IOWeight: 200}},
		{"MemoryMax=25769803776\nCPUQuotaPerSecUSec=48s\nCPUWeight=200\nIOWeight=200\n",
			SizeReadBack{SliceMemoryMax: 25769803776, CPUQuotaPercent: 4800, CPUWeight: 200, IOWeight: 200}},
		{"MemoryMax=infinity\nCPUQuotaPerSecUSec=infinity\nCPUWeight=[not set]\nIOWeight=[not set]\n",
			SizeReadBack{}},
		{"MemoryMax=805306368\nCPUQuotaPerSecUSec=1.500000s\nCPUWeight=100\nIOWeight=100\n",
			SizeReadBack{SliceMemoryMax: 805306368, CPUWeight: 100, IOWeight: 100}},
		{"MemoryMax=x\nCPUQuotaPerSecUSec=3s\n", SizeReadBack{}},
	} {
		if got := parseSizeShow(tc.slice); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseSizeShow(%q) = %+v, want %+v", tc.slice, got, tc.want)
		}
	}
}

// /size and /parent both write the slice: one per-host lock keeps either
// from running, or being read back, in the middle of the other. The first
// /size is held inside its set-property; a second /size or a /parent of
// the same host makes no systemctl call until it is released.
func TestSizeSerializesWithOtherSliceWrites(t *testing.T) {
	for _, second := range []string{"size", "parent"} {
		t.Run(second, func(t *testing.T) {
			ctl := sizeCtl("MemoryMax=536870912\nCPUQuotaPerSecUSec=4s\nCPUWeight=200\nIOWeight=200\n")
			entered, release := make(chan struct{}), make(chan struct{})
			// The hold runs before the call is recorded, so nothing is
			// recorded while the first write is held, unless another
			// request ran.
			ctl.before = map[string]func(){"set-property": func() { close(entered); <-release }}
			_, c := newServer(t, ctl)
			first := make(chan int, 1)
			go func() {
				status, _ := postSize(t, c, "host="+sizeHost+"&size=xlarge")
				first <- status
			}()
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				t.Fatal("the first request never wrote the slice")
			}
			done := make(chan int, 1)
			go func() {
				if second == "size" {
					status, _ := postSize(t, c, "host="+sizeHost+"&size=small")
					done <- status
					return
				}
				resp, err := c.Post("http://control/parent?host="+sizeHost+"&memory_max=1073741824", "", nil)
				if err != nil {
					done <- 0
					return
				}
				resp.Body.Close()
				done <- resp.StatusCode
			}()
			time.Sleep(250 * time.Millisecond)
			if got := ctl.joined(); got != "" {
				t.Errorf("while the first write was held, the second request ran:\n%s", got)
			}
			close(release)
			if status := <-first; status != http.StatusOK {
				t.Fatalf("the first /size answered %d", status)
			}
			want := http.StatusOK
			if second == "parent" {
				want = http.StatusNoContent
			}
			if status := <-done; status != want {
				t.Fatalf("the second request answered %d, want %d", status, want)
			}
			calls := strings.Split(ctl.joined(), "\n")
			if len(calls) < 3 || !strings.Contains(calls[0], "CPUWeight=200") || calls[1] != sizeReadBack || !strings.HasPrefix(calls[2], "set-property") {
				t.Errorf("calls =\n%s\nwant the first write and read-back before the second's write", ctl.joined())
			}
		})
	}
}
