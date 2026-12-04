package usage

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestInstanceDayKeyRoundTrip(t *testing.T) {
	key, err := InstanceDayKey("box-1", "2026-11-30", "bab", "patrix-sites")
	if err != nil {
		t.Fatal(err)
	}
	if want := "usage/instances/box-1/2026-11-30/bab/patrix-sites.json"; key != want {
		t.Fatalf("key = %q, want %q", key, want)
	}
	box, date, account, app, ok := ParseInstanceDayKey(key)
	if !ok || box != "box-1" || date != "2026-11-30" || account != "bab" || app != "patrix-sites" {
		t.Fatalf("parse = %q %q %q %q %v", box, date, account, app, ok)
	}
	if _, _, _, _, ok := ParseInstanceDayKey(InstanceFromKey); ok {
		t.Fatal("@from.json parsed as a day key")
	}
}

func TestInstanceDayKeyRefusesUnsafe(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "a/b"} {
		args := [][4]string{
			{bad, "2026-11-30", "bab", "app"},
			{"box", bad, "bab", "app"},
			{"box", "2026-11-30", bad, "app"},
			{"box", "2026-11-30", "bab", bad},
		}
		for _, a := range args {
			if _, err := InstanceDayKey(a[0], a[1], a[2], a[3]); !errors.Is(err, ErrInstanceKey) {
				t.Errorf("%q: err = %v, want ErrInstanceKey", a, err)
			}
		}
	}
	if _, err := InstanceDayKey("box", "2026-13-01", "bab", "app"); !errors.Is(err, ErrInstanceKey) {
		t.Fatalf("bad date: err = %v", err)
	}
}

func TestDecodeInstanceDayChecksKey(t *testing.T) {
	key, _ := InstanceDayKey("box-1", "2026-11-30", "bab", "shop")
	good := InstanceDay{V: 1, Box: "box-1", Date: "2026-11-30", Account: "bab", App: "shop",
		Instances: map[string]InstanceCount{"": {Requests: 1}}}
	raw, _ := json.Marshal(good)
	got, err := DecodeInstanceDay(key, raw)
	if err != nil || got.Instances[""].Requests != 1 {
		t.Fatalf("good: %+v %v", got, err)
	}
	for name, mut := range map[string]func(*InstanceDay){
		"v":       func(d *InstanceDay) { d.V = 2 },
		"box":     func(d *InstanceDay) { d.Box = "box-2" },
		"date":    func(d *InstanceDay) { d.Date = "2026-11-29" },
		"account": func(d *InstanceDay) { d.Account = "bdk" },
		"app":     func(d *InstanceDay) { d.App = "other" },
	} {
		d := good
		mut(&d)
		raw, _ := json.Marshal(d)
		if _, err := DecodeInstanceDay(key, raw); !errors.Is(err, ErrInstanceDayMismatch) {
			t.Errorf("%s: err = %v, want ErrInstanceDayMismatch", name, err)
		}
	}
	if _, err := DecodeInstanceDay(key, []byte("{")); err == nil || errors.Is(err, ErrInstanceDayMismatch) {
		t.Errorf("bad json: err = %v", err)
	}
}

func TestMergeKeepsEveryMarker(t *testing.T) {
	var d InstanceDay
	d.Merge("A", "1", map[string]InstanceCount{"h": {Requests: 1, BytesOut: 10}, "": {Requests: 1}})
	d.Merge("B", "1", map[string]InstanceCount{"h": {Requests: 2, BytesOut: 20, HopRequests: 1, HopBytesOut: 5}})
	d.Merge("A", "2", map[string]InstanceCount{"h": {Requests: 4, BytesOut: 40}})
	if want := map[string]string{"A": "2", "B": "1"}; !reflect.DeepEqual(d.Applied, want) {
		t.Fatalf("Applied = %v, want %v", d.Applied, want)
	}
	if want := (InstanceCount{Requests: 7, BytesOut: 70, HopRequests: 1, HopBytesOut: 5}); d.Instances["h"] != want {
		t.Fatalf("h = %+v, want %+v", d.Instances["h"], want)
	}
	if d.Instances[""].Requests != 1 {
		t.Fatalf("unattributable = %+v", d.Instances[""])
	}
}

// Pins behaviour: UpsertEdgeDay never looked at Instances, so this passes as
// soon as EdgeFlush has the field.
func TestUpsertEdgeDayIgnoresInstances(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	f := EdgeFlush{Instances: map[InstanceBucket]InstanceCount{
		{Hour: 1, Account: "bab", App: "shop", Instance: "a.example.com"}: {Requests: 1},
	}}
	at := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	if err := UpsertEdgeDay(context.Background(), s, "box1", at, f); err != nil {
		t.Fatal(err)
	}
	keys, err := s.List(context.Background(), "usage/")
	if err != nil || len(keys) != 0 {
		t.Fatalf("keys = %v, err = %v; want none", keys, err)
	}
}

func TestHourDate(t *testing.T) {
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{time.Date(2026, 11, 30, 23, 58, 30, 0, time.UTC), "2026-11-30"},
		{time.Date(2026, 12, 1, 0, 3, 0, 0, time.UTC), "2026-12-01"},
	} {
		if got := HourDate(c.at.Unix() / 3600); got != c.want {
			t.Errorf("HourDate(%v) = %q, want %q", c.at, got, c.want)
		}
	}
}

func TestInstanceDaySizeTable(t *testing.T) {
	host := func(n int, tag byte) string { return strings.Repeat(string(tag), n) }
	counter := func(digits int) int64 {
		v := int64(1)
		for i := 1; i < digits; i++ {
			v = v*10 + 1
			if i == 18 {
				break
			}
		}
		return v
	}
	size := func(n, hostLen, digits int) int {
		d := InstanceDay{V: 1, Box: "b", Date: "2026-11-30", Account: "a", App: "p",
			Applied: map[string]string{}, Instances: map[string]InstanceCount{}}
		c := counter(digits)
		for i := 0; i < n; i++ {
			h := []byte(host(hostLen, 'h'))
			h[0], h[1], h[2], h[3] = byte('a'+i/17576%26), byte('a'+i/676%26), byte('a'+i/26%26), byte('a'+i%26)
			d.Instances[string(h)] = InstanceCount{Requests: c, BytesOut: c, HopRequests: c, HopBytesOut: c}
		}
		raw, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		return len(raw)
	}
	for _, f := range []struct{ host, digits, want int }{
		{25, 10, 128}, {32, 12, 143}, {144, 19, 283}, {253, 19, 392},
	} {
		per := size(11, f.host, f.digits) - size(10, f.host, f.digits)
		if per < f.want-3 || per > f.want+3 {
			t.Errorf("host %d digits %d: %d bytes a row, want %d +-3", f.host, f.digits, per, f.want)
		}
		t.Logf("host %d digits %d: %d bytes a row", f.host, f.digits, per)
	}
	if n := size(10000, 253, 19); n >= 8<<20 {
		t.Errorf("10,000 rows = %d bytes, want under 8 MiB", n)
	}
}
