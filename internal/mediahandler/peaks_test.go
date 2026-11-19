package mediahandler

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/media"
)

// s16le encodes samples as peaks.raw holds them.
func s16le(samples []int16) []byte {
	b := make([]byte, 2*len(samples))
	for i, s := range samples {
		binary.LittleEndian.PutUint16(b[2*i:], uint16(s))
	}
	return b
}

// referencePeaks is computePeaks written the slow, obvious way: slice i
// covers samples [i·N/1000, (i+1)·N/1000); its value is
// min(255, (max|s|·255 + 16383)/32767); an empty slice is 0.
func referencePeaks(samples []int16) [peakCount]uint8 {
	var out [peakCount]uint8
	n := int64(len(samples))
	for i := range int64(peakCount) {
		var m int64
		for _, s := range samples[i*n/peakCount : (i+1)*n/peakCount] {
			m = max(m, abs64(int64(s)))
		}
		out[i] = uint8(min(255, (m*255+16383)/32767))
	}
	return out
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// TestComputePeaksSlices: each slice's peak in equal slices of N.
func TestComputePeaksSlices(t *testing.T) {
	check := func(name string, samples []int16, want [peakCount]uint8) {
		t.Helper()
		got, err := computePeaks(bytes.NewReader(s16le(samples)), int64(len(samples)))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != want {
			for i := range got {
				if got[i] != want[i] {
					t.Errorf("%s: slice %d is %d, want %d", name, i, got[i], want[i])
					break
				}
			}
		}
		if ref := referencePeaks(samples); ref != got {
			t.Errorf("%s: differs from the reference", name)
		}
	}

	// A ramp over N = 1000: slice i is sample i alone, i·32: the value
	// is (i·32·255 + 16383)/32767, so 0 → 0, 2 (64: 32,703/32,767) → 0,
	// 3 (96: 40,863/32,767) → 1, 999 (31,968: 8,168,223/32,767) → 249.
	ramp := make([]int16, 1000)
	var want [peakCount]uint8
	for i := range ramp {
		ramp[i] = int16(i * 32)
		want[i] = uint8((i*32*255 + 16383) / 32767)
	}
	if want[0] != 0 || want[2] != 0 || want[3] != 1 || want[999] != 249 {
		t.Fatalf("ramp arithmetic: %v %v %v %v", want[0], want[2], want[3], want[999])
	}
	check("ramp, N = 1000", ramp, want)

	// N = 999: slice i covers [i·999/1000, (i+1)·999/1000), so slice 0
	// is empty ([0, 0)) and slice i ≥ 1 holds sample i-1 alone.
	s999 := make([]int16, 999)
	for i := range s999 {
		s999[i] = 32767
	}
	want = [peakCount]uint8{}
	for i := 1; i < peakCount; i++ {
		want[i] = 255 // (32767·255 + 16383)/32767 = 255
	}
	check("N = 999, slice 0 empty", s999, want)

	// N = 3: slices 333, 666 and 999 each take one sample
	// (333·3/1000 = 0 to 334·3/1000 = 1, and so on); the rest are empty.
	want = [peakCount]uint8{}
	want[333], want[666], want[999] = 255, (16384*255+16383)/32767, 1
	check("N = 3", []int16{-32767, 16384, 129}, want)

	// N = 2,500,000: 2,500 samples a slice. Each slice's one loud
	// sample sits at its last position, a slice boundary away from the
	// next slice's.
	big := make([]int16, 2_500_000)
	want = [peakCount]uint8{}
	for i := range peakCount {
		v := int16((i % 256) * 128)
		big[(i+1)*2500-1] = v
		big[i*2500] = -v / 2
		want[i] = uint8(min(255, (int(v)*255+16383)/32767))
	}
	check("N = 2,500,000", big, want)

	// All-zero silence: 1,000 zeros.
	check("silence", make([]int16, 48_000), [peakCount]uint8{})
	// N = 0: 1,000 zeros.
	check("N = 0", nil, [peakCount]uint8{})

	// -32768, whose magnitude is over int16's: 255, not a wrap.
	neg := make([]int16, 2000)
	neg[1234] = math.MinInt16
	want = [peakCount]uint8{}
	want[617] = 255 // 1234 in [617·2, 618·2)
	check("a -32768 sample", neg, want)
}

// TestComputePeaksRefuses: fewer bytes than N samples (an N far past
// them included) or a negative N is an error; bytes past N are not
// read.
func TestComputePeaksRefuses(t *testing.T) {
	if _, err := computePeaks(bytes.NewReader(make([]byte, 1999)), 1000); err == nil {
		t.Error("short by one byte: no error")
	}
	if _, err := computePeaks(bytes.NewReader(nil), -1); err == nil {
		t.Error("negative N: no error")
	}
	if _, err := computePeaks(strings.NewReader("\x01\x00"), math.MaxInt64); err == nil {
		t.Error("N of MaxInt64: no error")
	}
	r := bytes.NewReader(append(s16le([]int16{100, 200}), 0xff, 0x7f))
	got, err := computePeaks(r, 2)
	if err != nil || got[999] != 2 || got[499] != 1 {
		t.Errorf("extra bytes: %v %v %v", got[499], got[999], err)
	}
	if r.Len() != 2 {
		t.Errorf("read %d bytes past N", 2-r.Len())
	}
}

// FuzzComputePeaks: never panics; for any N within the bytes it agrees
// with the reference; past them it is an error.
func FuzzComputePeaks(f *testing.F) {
	f.Add([]byte{0x00, 0x80, 0xff, 0x7f}, int64(2))
	f.Add(make([]byte, 3000), int64(1500))
	f.Add([]byte{1}, int64(1))
	f.Add([]byte{}, int64(0))
	f.Fuzz(func(t *testing.T, b []byte, n int64) {
		got, err := computePeaks(bytes.NewReader(b), n)
		if n < 0 || n > int64(len(b)/2) {
			if err == nil {
				t.Fatalf("N %d over %d bytes: no error", n, len(b))
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		samples := make([]int16, n)
		for i := range samples {
			samples[i] = int16(binary.LittleEndian.Uint16(b[2*i:]))
		}
		if want := referencePeaks(samples); got != want {
			t.Fatalf("N %d: differs from the reference", n)
		}
	})
}

// TestPeaksJSONShape: exactly {"version":1,"duration_ms":N,"peaks":[…]}
// with the keys in that order and exactly 1,000 integers 0..255, within
// peaks.json's 64 KiB bound.
func TestPeaksJSONShape(t *testing.T) {
	var p [peakCount]uint8
	for i := range p {
		p[i] = uint8(i * 7)
	}
	p[999] = 255
	var b bytes.Buffer
	if err := writePeaks(&b, 90500, p); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	if !strings.HasPrefix(s, `{"version":1,"duration_ms":90500,"peaks":[0,7,14,21,`) || !strings.HasSuffix(s, `,255]}`) {
		t.Errorf("shape %.80q … %q", s, s[len(s)-20:])
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var keys []string
	tok := func() json.Token {
		tk, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}
	if tok() != json.Delim('{') {
		t.Fatal("not an object")
	}
	var peaks []json.Number
	for dec.More() {
		k := tok().(string)
		keys = append(keys, k)
		switch k {
		case "version", "duration_ms":
			tok()
		case "peaks":
			if err := dec.Decode(&peaks); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !slices.Equal(keys, []string{"version", "duration_ms", "peaks"}) {
		t.Errorf("keys %q", keys)
	}
	if len(peaks) != 1000 {
		t.Fatalf("%d peaks", len(peaks))
	}
	for i, n := range peaks {
		v, err := n.Int64()
		if err != nil || v != int64(p[i]) || strings.ContainsAny(n.String(), ".eE-") {
			t.Fatalf("peak %d: %s", i, n)
		}
	}
	// The worst case is far under the bound: 1,000 three-digit values
	// and the longest duration.
	for i := range p {
		p[i] = 255
	}
	b.Reset()
	if err := writePeaks(&b, math.MaxInt64, p); err != nil || b.Len() > 64<<10 {
		t.Errorf("worst case %d bytes, %v", b.Len(), err)
	}
	if err := writePeaks(io.Discard, -1, p); err == nil {
		t.Error("a negative duration: no error")
	}
}

// TestPeaksArgs: the chosen audio stream, stripped and granted as the
// encode is, mixed to mono at 8 kHz with the job's gain, as raw 16-bit
// samples to <scratch>/tmp/peaks.raw (preflight F21).
func TestPeaksArgs(t *testing.T) {
	cfg := Config{Scratch: "/srv/scratch-7"}
	p := media.Payload{Preset: media.PresetAudioAAC, Limits: limitsFor(media.PresetAudioAAC)}
	p.Limits.GrantedMS = 4000
	f := probeFacts{VideoIndex: -1, AudioIndex: 1, AudioCodec: "aac", Channels: 6, DurationMS: 4000}
	want := append(ffmpegInputArgs(cfg, "mov"),
		"-map", "0:1", "-vn", "-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1", "-t", "4.000",
		"-af", "aformat=channel_layouts=mono:sample_rates=8000,volume=-6.50dB",
		"-f", "s16le", "-c:a", "pcm_s16le", "/srv/scratch-7/tmp/peaks.raw")
	if got := peaksArgs(cfg, f, p, "mov", -6.5); !slices.Equal(got, want) {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
	if af := argAfter(peaksArgs(cfg, f, p, "mov", math.NaN()), "-af"); !strings.HasSuffix(af, ",volume=0.00dB") {
		t.Errorf("NaN gain: %q", af)
	}
}
