package mediahandler

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/media"
)

// testdata/fmp4 holds three files Debian 13's ffmpeg 7.1.5 wrote with
// this package's own videoArgs and audioArgs (TestRegenerateFMP4Fixtures;
// args.txt is each one's exact arguments), each beside the real
// ffprobe's packets for it (stream_index,dts_time,duration_time,size,pos:
// ffprobe's own order).
// They are plan 1's spike regeneration, made on arm64 in the real media
// image (testdata/fmp4/provenance.txt). Nothing here is hand-built.

// fmp4Fixture is one testdata/fmp4 file: its source recipe and the
// grant it was encoded under.
type fmp4Fixture struct {
	file, recipe string
	grantedMS    int64
}

var fmp4Fixtures = []fmp4Fixture{
	{"video.mp4", "fixture-av", 9000},
	{"video-noaudio.mp4", "fixture-video", 9000},
	{"audio.mp4", "fixture-audio", 9000},
}

// scrubScratch writes the scratch directory as <scratch>.
func scrubScratch(cfg Config, args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = strings.ReplaceAll(a, cfg.Scratch, "<scratch>")
	}
	return out
}

// argsLine is one line of testdata/fmp4/args.txt: a fixture and the
// exact ffmpeg arguments that made it.
type argsLine struct {
	File string   `json:"file"`
	Args []string `json:"args"`
}

func readFixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "fmp4", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// topBoxes walks a file's top-level boxes independently of readFMP4:
// each one's type, offset and size.
type topBoxEntry struct {
	typ       string
	off, size int64
}

func topBoxes(t *testing.T, b []byte) []topBoxEntry {
	t.Helper()
	var out []topBoxEntry
	for off := int64(0); off < int64(len(b)); {
		size := int64(binary.BigEndian.Uint32(b[off:]))
		if size == 1 {
			size = int64(binary.BigEndian.Uint64(b[off+8:]))
		}
		if size < 8 || off+size > int64(len(b)) {
			t.Fatalf("box at %d: size %d", off, size)
		}
		out = append(out, topBoxEntry{string(b[off+4 : off+8]), off, size})
		off += size
	}
	return out
}

// packet is one line of a fixture's packets file.
type packet struct {
	stream    int
	dts, dur  float64 // seconds; dur is NaN for N/A
	pos, size int64
}

func readPackets(t *testing.T, name string) []packet {
	t.Helper()
	var out []packet
	sc := bufio.NewScanner(bytes.NewReader(readFixture(t, name+".packets.csv")))
	for sc.Scan() {
		f := strings.Split(sc.Text(), ",")
		if len(f) < 5 {
			t.Fatalf("packet line %q", sc.Text())
		}
		var p packet
		var err error
		p.stream, _ = strconv.Atoi(f[0])
		p.dts, _ = strconv.ParseFloat(f[1], 64)
		if p.dur, err = strconv.ParseFloat(f[2], 64); err != nil {
			p.dur = math.NaN()
		}
		p.size, _ = strconv.ParseInt(f[3], 10, 64)
		p.pos, _ = strconv.ParseInt(f[4], 10, 64)
		out = append(out, p)
	}
	return out
}

// TestReadFMP4Fixtures: for each of the real ffmpeg's files, readFMP4
// answers the header length and fragments that an independent walk of
// the top-level boxes finds (ftyp, moov, then moof/mdat pairs and no
// trailer box); every packet ffprobe lists lies inside one fragment's
// mdat; each fragment's duration is within 1 ms of the timeline
// stream's packet times, and the last one runs to the latest end of any
// stream's packets (fix 1); every fragment but the last is 4 s (video
// exactly, at its 2 s keyframes; audio within one AAC frame); and the
// duration is ffprobe's for the file, within 1 ms.
func TestReadFMP4Fixtures(t *testing.T) {
	const aacFrame = 1024.0 / 48000
	for _, c := range []struct {
		file       string
		frags      int
		durationMS int64
		tolerance  float64 // a whole fragment's distance from 4 s
		lastTrim   float64 // how much -t may trim the last frame
	}{
		// The file's end is its latest track's (fix 1): the audio, which
		// the muxer delays with the video by the video's two-frame
		// decoder delay, ends at 9.0667 s.
		{"video.mp4", 3, 9067, 0.0005, aacFrame},
		{"video-noaudio.mp4", 3, 9000, 0.0005, 0},
		// 1,024 priming samples, then 9 s cut by -t (its last frame
		// trimmed to 896 samples): 9.021333 s, past the grant (F15:
		// packageOutput clamps it).
		{"audio.mp4", 3, 9022, aacFrame, aacFrame},
	} {
		t.Run(c.file, func(t *testing.T) {
			b := readFixture(t, c.file)
			initLen, frags, durationMS, err := readFMP4(bytes.NewReader(b), int64(len(b)))
			if err != nil {
				t.Fatal(err)
			}
			boxes := topBoxes(t, b)
			var types []string
			for _, x := range boxes {
				types = append(types, x.typ)
			}
			want := []string{"ftyp", "moov"}
			for range c.frags {
				want = append(want, "moof", "mdat")
			}
			if !slices.Equal(types, want) {
				t.Fatalf("top-level boxes %v, want %v (no trailer, no free)", types, want)
			}
			if initLen != boxes[0].size+boxes[1].size {
				t.Errorf("initLen %d, want ftyp+moov %d", initLen, boxes[0].size+boxes[1].size)
			}
			if len(frags) != c.frags {
				t.Fatalf("%d fragments, want %d", len(frags), c.frags)
			}
			for i, f := range frags {
				moof, mdat := boxes[2+2*i], boxes[3+2*i]
				if f.Offset != moof.off || f.Length != moof.size+mdat.size {
					t.Errorf("fragment %d: %d@%d, want %d@%d", i, f.Length, f.Offset, moof.size+mdat.size, moof.off)
				}
			}
			if !fragmentsValid(initLen, frags, int64(len(b))) {
				t.Errorf("fragments are not contiguous over the file: %+v", frags)
			}
			// The packets: each inside one fragment's mdat; the timeline
			// (stream 0: video first, or the only audio) per fragment.
			pk := readPackets(t, c.file)
			first := make([]float64, len(frags))
			for i := range first {
				first[i] = -1
			}
			end := 0.0
			for _, p := range pk {
				i := slices.IndexFunc(frags, func(f fragment) bool { return p.pos >= f.Offset && p.pos < f.Offset+f.Length })
				mdat := boxes[3+2*max(i, 0)]
				if i < 0 || p.pos < mdat.off+8 || p.pos+p.size > mdat.off+mdat.size {
					t.Fatalf("packet at %d+%d is not inside a fragment's mdat", p.pos, p.size)
				}
				// The file's end is any stream's (fix 1); the cut points
				// are the timeline's (stream 0).
				if !math.IsNaN(p.dur) {
					end = max(end, p.dts+p.dur)
				}
				if p.stream == 0 && first[i] < 0 {
					first[i] = p.dts
				}
			}
			// Whole fragments: from one's first packet to the next's. The
			// last: its timeline packets start before its end, and every
			// stream's nominal end is at most one frame past it (-t trims the last AAC
			// frame's duration in the trun, which is what plays; ffprobe
			// lists the frame's nominal length).
			lastStart := 0.0
			for _, p := range pk {
				if p.stream == 0 {
					lastStart = max(lastStart, p.dts)
				}
			}
			for i, f := range frags {
				if i+1 < len(frags) {
					if got := first[i+1] - first[i]; math.Abs(got-f.DurationS) > 0.001 {
						t.Errorf("fragment %d: %.6f s, packets say %.6f", i, f.DurationS, got)
					}
					if math.Abs(f.DurationS-4) > c.tolerance {
						t.Errorf("fragment %d: %.6f s, want 4 s within %.4f", i, f.DurationS, c.tolerance)
					}
					continue
				}
				if f.DurationS <= lastStart-first[i] || f.DurationS > end-first[i]+0.001 || f.DurationS < end-first[i]-c.lastTrim-0.001 {
					t.Errorf("last fragment: %.6f s; its packets start %.6f and end %.6f after it begins",
						f.DurationS, lastStart-first[i], end-first[i])
				}
			}
			// The whole: ffprobe's own duration of the file.
			probed, err := strconv.ParseFloat(strings.TrimSpace(string(readFixture(t, c.file+".duration"))), 64)
			if err != nil {
				t.Fatal(err)
			}
			if durationMS != c.durationMS || math.Abs(float64(durationMS)/1000-probed) > 0.001 {
				t.Errorf("durationMS %d, want %d; ffprobe says %.6f s", durationMS, c.durationMS, probed)
			}
		})
	}
}

// TestMuxerArgsMatchTheFixtures: the arguments this package builds today
// for each fixture's source are, every one of them, the ones that made
// testdata/fmp4 (args.txt), so the fixtures readFMP4 is tested against
// are what the encodes write. The muxer flags alone are not enough: the
// audio filter gained sample_fmts=fltp while args.txt still read the
// older filter, and a muxer-only check passed (media spike, 2026-11-20).
// A change to videoArgs or audioArgs fails here until the fixtures are
// regenerated (TestRegenerateFMP4Fixtures), with one stated exception:
// fixturePreset.
//
// fixturePreset is the x264 preset the committed fixtures were encoded
// at: the spike's arm64 regeneration ran before its Task 5 Step 2 set
// x264Preset to medium (spike report, "Values for plans 2 and 3"). A
// video fixture's -preset value may be fixturePreset or x264Preset, and
// every other argument must match exactly. What readFMP4 is tested on
// does not depend on the preset: the box sequence comes from the muxer
// flags, the fragment and keyframe times from -min_frag_duration,
// -force_key_frames and -sc_threshold 0, and the decoder delay from the
// B-frame count, which veryfast and medium share (3); the preset changes
// packet sizes, which the fixtures' own packets files carry. The spike
// also ran the handler at medium on every video class, playlist (and so
// readFMP4) included (report, Task 5). Drop this exception once the
// fixtures are next regenerated, which needs an ffmpeg 7.1.5 run.
const fixturePreset = "veryfast"

func TestMuxerArgsMatchTheFixtures(t *testing.T) {
	cfg := Config{Scratch: "/scratch"}
	// Each recipe's source as the real probe answers it, under the 9 s
	// grant TestRegenerateFMP4Fixtures encodes with (realencode_test.go).
	av := probeFacts{VideoIndex: 0, AudioIndex: 1, Width: 160, Height: 90, SARNum: 1, SARDen: 1, FPS: 30,
		VideoCodec: "h264", AudioCodec: "aac", Channels: 2, DurationMS: 9000}
	videoOnly := probeFacts{VideoIndex: 0, AudioIndex: -1, Width: 160, Height: 90, SARNum: 1, SARDen: 1, FPS: 30,
		VideoCodec: "h264", DurationMS: 9000}
	audio := probeFacts{VideoIndex: -1, AudioIndex: 0, AudioCodec: "pcm_s16le", Channels: 2, DurationMS: 9000}
	payload := func(preset string, grantedMS int64) media.Payload {
		l := limitsFor(preset)
		l.GrantedMS = grantedMS
		return media.Payload{Preset: preset, Limits: l}
	}
	// The recipes' demuxer and preset (realencode_test.go's recipes, which
	// only Linux builds).
	sources := map[string]struct {
		facts           probeFacts
		demuxer, preset string
	}{
		"fixture-av":    {av, "mov", media.PresetVideo720p},
		"fixture-video": {videoOnly, "mov", media.PresetVideo720p},
		"fixture-audio": {audio, "wav", media.PresetAudioAAC},
	}
	built := map[string][]string{}
	for _, fx := range fmp4Fixtures {
		src, ok := sources[fx.recipe]
		if !ok {
			t.Fatalf("no source for %s's recipe %s", fx.file, fx.recipe)
		}
		p := payload(src.preset, fx.grantedMS)
		if src.preset == media.PresetVideo720p {
			built[fx.file] = scrubScratch(cfg, videoArgs(cfg, src.facts, p, src.demuxer))
		} else {
			built[fx.file] = scrubScratch(cfg, audioArgs(cfg, src.facts, p, src.demuxer, 0))
		}
	}
	lines := strings.Split(strings.TrimSpace(string(readFixture(t, "args.txt"))), "\n")
	seen := 0
	for _, l := range lines {
		if strings.HasPrefix(l, "#") {
			if !strings.Contains(l, "ffmpeg version 7.1.5-0+deb13u1") {
				t.Errorf("the fixtures were made by %q, not Debian 13's 7.1.5", l)
			}
			continue
		}
		var a argsLine
		if err := json.Unmarshal([]byte(l), &a); err != nil {
			t.Fatal(err)
		}
		want, ok := built[a.File]
		if !ok {
			t.Fatalf("args.txt names %s", a.File)
		}
		seen++
		if i := slices.Index(want, "-preset"); i >= 0 && i+1 < len(a.Args) && a.Args[i] == "-preset" && a.Args[i+1] == fixturePreset {
			// The one stated difference: the fixture's preset, read as
			// the code's, so every other argument still compares exactly.
			a.Args = slices.Clone(a.Args)
			a.Args[i+1] = want[i+1]
		}
		if !slices.Equal(a.Args, want) {
			t.Errorf("%s was made with\n%q\nthe encode builds\n%q\nregenerate testdata/fmp4 (provenance.txt)", a.File, a.Args, want)
		}
	}
	if seen != len(built) {
		t.Errorf("args.txt records %d fixtures, want %d", seen, len(built))
	}
}

// TestReadFMP4Refuses: one change at a time to a real file, each one
// a sequence readFMP4 must refuse.
func TestReadFMP4Refuses(t *testing.T) {
	orig := readFixture(t, "video.mp4")
	be32 := func(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
	box := func(typ string, body []byte) []byte {
		return append(append(be32(uint32(8+len(body))), typ...), body...)
	}
	cut := func(b []byte, n int) []byte { return b[:len(b)-n] }
	boxes := topBoxes(t, orig)
	moov := boxes[1]
	moof := boxes[2]
	setType := func(off int64, typ string) []byte {
		b := bytes.Clone(orig)
		copy(b[off+4:], typ)
		return b
	}
	setSize := func(off int64, size uint32) []byte {
		b := bytes.Clone(orig)
		binary.BigEndian.PutUint32(b[off:], size)
		return b
	}
	// The first trun's data offset: moof, mfhd (16), traf header (8),
	// tfhd, tfdt, then the trun's header (8), flags (4) and count (4).
	firstTraf := moof.off + 8 + 16
	tfhdSize := int64(binary.BigEndian.Uint32(orig[firstTraf+8:]))
	tfdtSize := int64(binary.BigEndian.Uint32(orig[firstTraf+8+tfhdSize:]))
	trun := firstTraf + 8 + tfhdSize + tfdtSize
	if string(orig[trun+4:trun+8]) != "trun" {
		t.Fatalf("the fixture's first traf is not tfhd, tfdt, trun")
	}
	dataOff := trun + 16
	setDataOffset := func(v int32) []byte {
		b := bytes.Clone(orig)
		binary.BigEndian.PutUint32(b[dataOff:], uint32(v))
		return b
	}
	for name, b := range map[string][]byte{
		"empty":                    {},
		"ftyp only":                orig[:boxes[0].size],
		"header only":              orig[:moov.off+moov.size],
		"a trailer box":            append(bytes.Clone(orig), box("mfra", make([]byte, 8))...),
		"a free box after moov":    slices.Concat(orig[:moof.off], box("free", nil), orig[moof.off:]),
		"a free box at the end":    append(bytes.Clone(orig), box("free", nil)...),
		"cut inside the last mdat": cut(orig, 1),
		"cut inside a box header":  append(bytes.Clone(orig), 0, 0, 0),
		"moov first":               setType(0, "moov"),
		"two moofs":                setType(boxes[3].off, "moof"),
		"mdat before moof":         setType(moof.off, "mdat"),
		"a size past the file":     setSize(boxes[len(boxes)-1].off, uint32(boxes[len(boxes)-1].size+1)),
		"a size under its header":  setSize(moof.off, 7),
		"a size of 0 (to the end)": setSize(boxes[len(boxes)-1].off, 0),
		"overlapping moof":         setSize(moof.off, uint32(moof.size+8)),
		"data offset into moof":    setDataOffset(int32(moof.size)),
		"data offset past mdat":    setDataOffset(int32(moof.size + boxes[3].size)),
		"negative data offset":     setDataOffset(-8),
		"tfhd not base-is-moof":    func() []byte { b := bytes.Clone(orig); b[firstTraf+8+8+1] = 0; return b }(),
	} {
		if _, _, _, err := readFMP4(bytes.NewReader(b), int64(len(b))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, _, err := readFMP4(bytes.NewReader(orig[:moov.off+moov.size]), moov.off+moov.size); err != errNoFragments {
		t.Errorf("header only: %v, want errNoFragments", err)
	}
}

// TestReadFMP4FragmentLimit: a real fragment repeated, each copy's
// tfdt moved on by one fragment's duration: 1,000,000 are read, the
// 1,000,001st is refused. The same copies with one tfdt are refused
// for their order.
func TestReadFMP4FragmentLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("reads a million fragments")
	}
	b := readFixture(t, "video-noaudio.mp4")
	boxes := topBoxes(t, b)
	moof := boxes[2]
	// moof header, mfhd (16), traf header: then tfhd, then tfdt (v1).
	tfhd := moof.off + 8 + 16 + 8
	tfdt := tfhd + int64(binary.BigEndian.Uint32(b[tfhd:]))
	if string(b[tfdt+4:tfdt+8]) != "tfdt" || b[tfdt+8] != 1 {
		t.Fatal("the fixture's first traf is not tfhd then a version 1 tfdt")
	}
	r := &repeatReader{
		head: b[:moof.off], frag: b[moof.off : boxes[3].off+boxes[3].size],
		tfdtAt: tfdt + 12 - moof.off, step: 1 << 20,
	}
	r.n = maxFragments
	if _, frags, _, err := readFMP4(r, r.size()); err != nil || len(frags) != maxFragments {
		t.Fatalf("%d fragments: %d, %v", maxFragments, len(frags), err)
	}
	r.n = maxFragments + 1
	if _, _, _, err := readFMP4(r, r.size()); err == nil || !strings.Contains(err.Error(), "over 1000000 fragments") {
		t.Fatalf("%d fragments: %v", maxFragments+1, err)
	}
	r.n, r.step = 3, 0
	if _, _, _, err := readFMP4(r, r.size()); err == nil || !strings.Contains(err.Error(), "tfdt does not increase") {
		t.Fatalf("3 copies with one tfdt: %v", err)
	}
}

// repeatReader is head followed by n copies of frag, without holding
// them; copy i's 8-byte tfdt (at tfdtAt in frag) is i*step.
type repeatReader struct {
	head, frag []byte
	n          int64
	tfdtAt     int64
	step       uint64
}

func (r *repeatReader) size() int64 { return int64(len(r.head)) + r.n*int64(len(r.frag)) }

func (r *repeatReader) ReadAt(p []byte, off int64) (int, error) {
	n := 0
	for n < len(p) {
		at := off + int64(n)
		if at < int64(len(r.head)) {
			n += copy(p[n:], r.head[at:])
			continue
		}
		i, in := (at-int64(len(r.head)))/int64(len(r.frag)), (at-int64(len(r.head)))%int64(len(r.frag))
		if i >= r.n {
			return n, io.EOF
		}
		var tfdt [8]byte
		binary.BigEndian.PutUint64(tfdt[:], uint64(i)*r.step)
		k := copy(p[n:], r.frag[in:])
		for j := range k {
			if x := in + int64(j) - r.tfdtAt; x >= 0 && x < 8 {
				p[n+j] = tfdt[x]
			}
		}
		n += k
	}
	return n, nil
}

// fragmentsValid reports whether frags are what readFMP4 promises: at
// least one, contiguous from initLen to size, each with a positive
// length and a positive, finite duration.
func fragmentsValid(initLen int64, frags []fragment, size int64) bool {
	if initLen <= 0 || len(frags) == 0 {
		return false
	}
	at := initLen
	for _, f := range frags {
		if f.Offset != at || f.Length <= 0 || f.Length > size-at || !(f.DurationS > 0) || math.IsInf(f.DurationS, 0) {
			return false
		}
		at += f.Length
	}
	return at == size
}

// FuzzReadFMP4: arbitrary bytes never panic, and anything readFMP4
// accepts is a header and contiguous, in-bounds fragments with a
// positive duration.
func FuzzReadFMP4(f *testing.F) {
	for _, name := range []string{"video.mp4", "video-noaudio.mp4", "audio.mp4"} {
		b := readFixture(f, name)
		f.Add(b)
		f.Add(b[:len(b)/2])
	}
	f.Add(goodSynth().bytes())
	wrap := goodSynth()
	wrapSynth(&wrap)
	f.Add(wrap.bytes())
	f.Add([]byte{})
	f.Add([]byte("\x00\x00\x00\x08ftyp\x00\x00\x00\x08moov"))
	f.Fuzz(func(t *testing.T, b []byte) {
		initLen, frags, durationMS, err := readFMP4(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			return
		}
		if !fragmentsValid(initLen, frags, int64(len(b))) || durationMS <= 0 {
			t.Fatalf("accepted %d, %+v, %d ms", initLen, frags, durationMS)
		}
		if err := writePlaylist(&bytes.Buffer{}, "video.mp4", initLen, frags); err != nil {
			t.Fatalf("accepted fragments the playlist refuses: %v", err)
		}
	})
}
