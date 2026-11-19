package mediahandler

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// `carlos-media selftest <video|audio>` (plan 3 Task 7, preflight F25):
// the image's own ffmpeg makes each case's source from lavfi's test
// patterns, an in-process store on 127.0.0.1 serves it the way S3
// serves a presigned GET, Run converts it as a real job, and the
// outputs it stored are checked. R2 runs it once per class, before any
// tenant's file is converted.

// The two selftests: each preset's cases, run on its own classes
// (audio-short has 1 vCPU and does not run the 4K case).
const (
	SelftestVideo = "video"
	SelftestAudio = "audio"
)

// selftestCase is one source and what to check of its conversion.
type selftestCase struct {
	name, preset string
	// steps are ffmpeg's arguments after -hide_banner -nostdin
	// -loglevel error, one run each; "OUT" is the source's path, "TMP"
	// a scratch file, "COVER" a JPEG made by an earlier step.
	steps      [][]string
	durationMS int64
	// voice checks the output's loudness against the source's; silent
	// requires every peak 0; secrets must appear in no log line and no
	// stored object (preflight F19).
	voice, silent bool
	secrets       []string
}

// lavfiAV is a 1080p-style testsrc2 picture of size for seconds with a
// 440 Hz stereo tone.
func lavfiAV(size, seconds string) []string {
	return []string{"-f", "lavfi", "-i", "testsrc2=size=" + size + ":rate=30:duration=" + seconds,
		"-f", "lavfi", "-i", "sine=frequency=440:duration=" + seconds + ":sample_rate=48000", "-ac", "2",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-c:a", "aac", "-b:a", "128k"}
}

// selftestCases are each selftest's cases, in order.
var selftestCases = map[string][]selftestCase{
	SelftestVideo: {
		{name: "video-1080p", preset: media.PresetVideo720p, durationMS: 10000,
			steps: [][]string{append(lavfiAV("1920x1080", "10"), "-f", "mp4", "OUT")}},
		{name: "video-portrait-rotated", preset: media.PresetVideo720p, durationMS: 10000,
			steps: [][]string{
				append(lavfiAV("1080x1920", "10"), "-f", "mp4", "TMP"),
				{"-display_rotation:v:0", "90", "-i", "TMP", "-c", "copy", "-f", "mp4", "OUT"},
			}},
		{name: "video-pq-4k", preset: media.PresetVideo720p, durationMS: 5000,
			steps: [][]string{{"-f", "lavfi", "-i", "testsrc2=size=3840x2160:rate=30:duration=5",
				"-c:v", "libx265", "-preset", "ultrafast",
				"-x265-params", "log-level=error:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc",
				"-pix_fmt", "yuv420p10le", "-color_primaries", "bt2020", "-color_trc", "smpte2084", "-colorspace", "bt2020nc",
				"-tag:v", "hvc1", "-f", "mp4", "OUT"}}},
		{name: "video-location-tag", preset: media.PresetVideo720p, durationMS: 3000,
			secrets: []string{"+48.8584", "002.2945", "selftest-title-7c1", "selftest-comment-7c1"},
			steps: [][]string{append(lavfiAV("640x360", "3"),
				"-metadata", "location=+48.8584+002.2945/", "-metadata", "title=selftest-title-7c1",
				"-metadata", "comment=selftest-comment-7c1", "-f", "mov", "OUT")}},
	},
	SelftestAudio: {
		// A voice with a quiet stretch (a loudness range near 15 LU),
		// as Chrome's MediaRecorder writes it: Opus in WebM with no
		// duration or cues (-live 1).
		{name: "audio-voice-webm-live", preset: media.PresetAudioAAC, durationMS: 10000, voice: true,
			steps: [][]string{{"-f", "lavfi", "-i",
				"sine=frequency=220:duration=10:sample_rate=48000,volume=volume='if(between(t,3.5,7),0.08,0.9)':eval=frame",
				"-ac", "1", "-c:a", "libopus", "-b:a", "48k", "-live", "1", "-f", "webm", "OUT"}}},
		{name: "audio-silent-wav", preset: media.PresetAudioAAC, durationMS: 5000, silent: true,
			steps: [][]string{{"-f", "lavfi", "-i", "anullsrc=channel_layout=mono:sample_rate=48000", "-t", "5",
				"-c:a", "pcm_s16le", "-f", "wav", "OUT"}}},
		{name: "audio-mp3-cover-art", preset: media.PresetAudioAAC, durationMS: 5000,
			steps: [][]string{
				{"-f", "lavfi", "-i", "testsrc2=size=64x64:rate=1", "-frames:v", "1", "-f", "image2", "COVER"},
				{"-f", "lavfi", "-i", "sine=frequency=440:duration=5:sample_rate=44100", "-i", "COVER",
					"-map", "0:a", "-map", "1:v", "-c:a", "libmp3lame", "-b:a", "128k", "-c:v", "copy",
					"-disposition:v", "attached_pic", "-id3v2_version", "3", "-f", "mp3", "OUT"},
			}},
	},
}

// selftestDurationSlackMS is how far the converted duration may be
// from the source's: a frame or an AAC frame and the encoder's
// priming.
const selftestDurationSlackMS = 250

// Selftest runs kind's cases (SelftestVideo, SelftestAudio) in a
// directory of cfg's scratch, printing "PASS <case>" or "FAIL <case>:
// <reason>" for each to w. Run's own log lines go to cfg.Logf. It
// answers an error when any case failed (or kind is unknown). Reasons
// are fixed words and numbers: no URL, header or credential, and
// nothing of a source's metadata.
func Selftest(ctx context.Context, cfg Config, kind string, w io.Writer) error {
	cases, ok := selftestCases[kind]
	if !ok {
		return errors.New("selftest: unknown kind")
	}
	// The roots first: a binary that cannot verify S3 converts nothing,
	// whatever its ffmpeg does.
	failed := 0
	if selftestTLS(w, cfg.tlsRoots) != nil {
		failed++
	}
	cfg = cfg.withDefaults()
	dir, err := os.MkdirTemp(cfg.Scratch, "selftest-")
	if err != nil {
		// engine.selftest.no_scratch (approved, Luna pass 5).
		fmt.Fprintf(w, "FAIL selftest: no directory in the scratch: %s\n", sysReason(err))
		return err
	}
	defer os.RemoveAll(dir)
	store, err := newSelftestStore()
	if err != nil {
		fmt.Fprintf(w, "FAIL selftest: no local store: %s\n", sysReason(err))
		return err
	}
	defer store.Close()
	for _, c := range cases {
		caseDir := filepath.Join(dir, c.name)
		err := runSelftestCase(ctx, cfg, store, caseDir, c)
		_ = os.RemoveAll(caseDir)
		if err != nil {
			failed++
			// engine.selftest.fail (approved, Luna pass 5).
			fmt.Fprintf(w, "FAIL %s: %v\n", c.name, err)
			continue
		}
		// engine.selftest.pass (approved, Luna pass 5).
		fmt.Fprintf(w, "PASS %s\n", c.name)
	}
	if failed > 0 {
		return fmt.Errorf("selftest: %d of %d cases failed", failed, len(cases)+1)
	}
	return nil
}

// runSelftestCase makes c's source, converts it with Run and checks
// what was stored. Its errors are the case's FAIL reason.
func runSelftestCase(ctx context.Context, cfg Config, store *selftestStore, dir string, c selftestCase) error {
	probeCfg := cfg
	probeCfg.Scratch = filepath.Join(dir, "probe")
	runCfg := cfg
	runCfg.Scratch = filepath.Join(dir, "run")
	for _, d := range []string{dir, probeCfg.Scratch, runCfg.Scratch} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return fmt.Errorf("no case directory: %s", sysReason(err))
		}
	}
	if err := prepareScratch(probeCfg.Scratch); err != nil {
		return fmt.Errorf("no case directory: %s", sysReason(err))
	}
	if err := makeSelftestSource(ctx, probeCfg, c); err != nil {
		return err
	}
	data, err := os.ReadFile(sourcePath(probeCfg))
	if err != nil {
		return fmt.Errorf("the source cannot be read: %s", sysReason(err))
	}
	head, _ := readHead(sourcePath(probeCfg))
	demuxer, err := sniff(head, c.preset)
	if err != nil {
		return fmt.Errorf("the source does not sniff: %v", err)
	}
	src, err := probe(ctx, probeCfg, demuxer, c.preset)
	if err != nil {
		return fmt.Errorf("the source does not probe: %v", err)
	}

	var mu sync.Mutex
	var logs []string
	runCfg.Logf = func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		mu.Lock()
		logs = append(logs, line)
		mu.Unlock()
		cfg.Logf("%s: %s", c.name, line)
	}
	exec, p, err := store.job(c.preset, data, cfg.Now())
	if err != nil {
		return fmt.Errorf("no payload: %v", err)
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("no payload: %v", err)
	}
	if code := Run(ctx, runCfg, string(payload)); code != media.ExitDone {
		return fmt.Errorf("the conversion exited %d", code)
	}
	if bad := store.problems(); len(bad) > 0 {
		return fmt.Errorf("the handler broke the presigned contract: %s", bad[0])
	}
	r, err := media.ParseResult(store.object(exec, "result"), exec, c.preset)
	if err != nil || r.Error != "" || r.Source == nil {
		return errors.New("the result is not a success result")
	}
	if d := r.Source.DurationMS - c.durationMS; d < -selftestDurationSlackMS || d > selftestDurationSlackMS {
		return fmt.Errorf("converted %d ms of a %d ms source", r.Source.DurationMS, c.durationMS)
	}
	check := filepath.Join(dir, "check")
	if err := os.Mkdir(check, 0o700); err != nil {
		return fmt.Errorf("no case directory: %s", sysReason(err))
	}
	if err := checkSelftestOutputs(store, exec, r, check); err != nil {
		return err
	}
	switch c.preset {
	case media.PresetVideo720p:
		err = checkSelftestVideo(ctx, cfg, store, exec, r, src, check)
	case media.PresetAudioAAC:
		err = checkSelftestAudio(ctx, cfg, store, exec, c, check)
	}
	if err != nil {
		return err
	}
	return checkSelftestSecrets(c, logs, store, exec)
}

// makeSelftestSource runs c's steps with the image's ffmpeg, as the
// handler runs it (runChild), leaving the source at <scratch>/in/source.
func makeSelftestSource(ctx context.Context, cfg Config, c selftestCase) error {
	gen := filepath.Join(cfg.Scratch, "tmp")
	repl := strings.NewReplacer("OUT", sourcePath(cfg), "TMP", filepath.Join(gen, "step.tmp"), "COVER", filepath.Join(gen, "cover.jpg"))
	for _, step := range c.steps {
		args := []string{"-hide_banner", "-nostdin", "-loglevel", "error"}
		for _, a := range step {
			args = append(args, repl.Replace(a))
		}
		if _, err := runChild(ctx, cfg, cfg.FFmpeg, args, gen); err != nil {
			return fmt.Errorf("ffmpeg could not make the source: %v", err)
		}
	}
	return nil
}

// checkSelftestOutputs: every output the result names is stored with
// the size and MD5 the result reports; the media file reads as a
// fragmented MP4 and the playlist stored is the one its fragments
// make.
func checkSelftestOutputs(store *selftestStore, exec string, r media.Result, dir string) error {
	for _, o := range r.Outputs {
		b := store.object(exec, o.Name)
		sum := md5.Sum(b)
		if o.Bytes < 1 || int64(len(b)) != o.Bytes || hex.EncodeToString(sum[:]) != o.ETag {
			return fmt.Errorf("%s: stored %d bytes, the result says %d", o.Name, len(b), o.Bytes)
		}
	}
	names := []string{r.Outputs[0].Name, r.Outputs[1].Name}
	mediaFile := store.object(exec, names[0])
	initLen, frags, _, err := readFMP4(bytes.NewReader(mediaFile), int64(len(mediaFile)))
	if err != nil {
		return fmt.Errorf("%s does not read as a fragmented MP4: %v", names[0], err)
	}
	var want bytes.Buffer
	if err := writePlaylist(&want, names[0], initLen, frags); err != nil {
		return fmt.Errorf("%s: no playlist: %v", names[0], err)
	}
	if !bytes.Equal(store.object(exec, names[1]), want.Bytes()) {
		return fmt.Errorf("%s is not the playlist of %s", names[1], names[0])
	}
	return os.WriteFile(filepath.Join(dir, names[0]), mediaFile, 0o600)
}

// checkSelftestVideo: the result's dimensions for video.mp4 and the
// poster, video.mp4 as ffprobe reads it, and the poster as its JPEG
// header says, are all targetSize of the source (checkVideoGeometry).
func checkSelftestVideo(ctx context.Context, cfg Config, store *selftestStore, exec string, r media.Result, src probeFacts, dir string) error {
	w, h := targetSize(src.Width, src.Height, src.Rotation)
	for _, o := range r.Outputs {
		if (o.Name == "video.mp4" || o.Name == "poster.jpg") && (o.Width != w || o.Height != h) {
			return fmt.Errorf("the result gives %s as %dx%d, want %dx%d", o.Name, o.Width, o.Height, w, h)
		}
	}
	out, err := probeStored(ctx, cfg, filepath.Join(dir, "video.mp4"), media.PresetVideo720p, dir)
	if err != nil {
		return fmt.Errorf("video.mp4 does not probe: %v", err)
	}
	return checkVideoGeometry(w, h, out, store.object(exec, "poster.jpg"))
}

// checkVideoGeometry holds the encoded outputs to w x h exactly, as
// encoded: video.mp4 is h264 of that size with no rotation left to
// apply and square pixels (nothing normalised first: a 1920x1080 output
// is a FAIL, not "1280x720 once scaled"), and the poster is a JPEG whose
// own header gives that size.
func checkVideoGeometry(w, h int, out probeFacts, poster []byte) error {
	if out.VideoCodec != "h264" || out.Width != w || out.Height != h || out.Rotation != 0 ||
		(out.SARNum != 0 && out.SARNum != out.SARDen) {
		return fmt.Errorf("video.mp4 is %s %dx%d (rotation %d, SAR %d:%d), want h264 %dx%d", out.VideoCodec, out.Width, out.Height,
			out.Rotation, out.SARNum, out.SARDen, w, h)
	}
	pc, err := jpeg.DecodeConfig(bytes.NewReader(poster))
	if err != nil {
		return errors.New("poster.jpg is not a JPEG")
	}
	if pc.Width != w || pc.Height != h {
		return fmt.Errorf("poster.jpg is %dx%d, want %dx%d", pc.Width, pc.Height, w, h)
	}
	return nil
}

// checkSelftestAudio: peaks.json holds 1,000 peaks over the converted
// duration, all 0 for a silent source and not all 0 otherwise; for a
// voice, audio.mp4 measures -16 LUFS within 1 LU or is quieter (the
// ceiling won), its true peak is never over -1.5 dBTP, and its loudness
// range is at least the source's less 0.5 LU (spec §9, astra R6-5).
func checkSelftestAudio(ctx context.Context, cfg Config, store *selftestStore, exec string, c selftestCase, dir string) error {
	var pk struct {
		Version    int     `json:"version"`
		DurationMS int64   `json:"duration_ms"`
		Peaks      []int64 `json:"peaks"`
	}
	if err := json.Unmarshal(store.object(exec, "peaks.json"), &pk); err != nil || pk.Version != 1 || len(pk.Peaks) != peakCount {
		return fmt.Errorf("peaks.json does not hold %d peaks", peakCount)
	}
	loudest := int64(0)
	for _, v := range pk.Peaks {
		if v < 0 || v > 255 {
			return errors.New("peaks.json has a peak outside 0 to 255")
		}
		loudest = max(loudest, v)
	}
	switch {
	case c.silent && loudest != 0:
		return fmt.Errorf("a silent source has a peak of %d", loudest)
	case !c.silent && loudest == 0:
		return errors.New("every peak is 0")
	}
	if !c.voice {
		return nil
	}
	// runSelftestCase keeps the source in the probe scratch beside dir.
	srcPath := filepath.Join(filepath.Dir(dir), "probe", "in", "source")
	srcI, srcTP, srcLRA, err := selftestMeter(ctx, cfg, srcPath, dir)
	if err != nil {
		return fmt.Errorf("the source does not measure: %v", err)
	}
	outI, outTP, outLRA, err := selftestMeter(ctx, cfg, filepath.Join(dir, "audio.mp4"), dir)
	if err != nil {
		return fmt.Errorf("audio.mp4 does not measure: %v", err)
	}
	cfg.Logf("%s: source %.1f LUFS, %.1f dBTP, LRA %.1f LU; audio.mp4 %.1f LUFS, %.1f dBTP, LRA %.1f LU",
		c.name, srcI, srcTP, srcLRA, outI, outTP, outLRA)
	switch {
	case outTP > ceilingDBTP:
		return fmt.Errorf("audio.mp4's true peak is %.1f dBTP, over %.1f", outTP, ceilingDBTP)
	case outI > targetLUFS+1:
		return fmt.Errorf("audio.mp4 is %.1f LUFS, louder than %.0f LUFS", outI, targetLUFS)
	case outLRA < srcLRA-0.5:
		return fmt.Errorf("audio.mp4's loudness range is %.1f LU, the source's %.1f", outLRA, srcLRA)
	}
	return nil
}

// probeStored probes a file the selftest holds (an output) with the
// handler's own probe, under preset.
func probeStored(ctx context.Context, cfg Config, path, preset, dir string) (probeFacts, error) {
	pc := cfg
	pc.Scratch = filepath.Join(dir, "probe-out")
	if err := os.Mkdir(pc.Scratch, 0o700); err != nil {
		return probeFacts{}, err
	}
	if err := prepareScratch(pc.Scratch); err != nil {
		return probeFacts{}, err
	}
	if err := os.Rename(path, sourcePath(pc)); err != nil {
		return probeFacts{}, err
	}
	return probe(ctx, pc, "mov", preset)
}

// selftestMeter measures path's first audio stream with the loudness
// meter: integrated loudness, true peak and loudness range. Only the
// selftest's own files are measured, so the run is plain.
func selftestMeter(ctx context.Context, cfg Config, path, dir string) (i, tp, lra float64, err error) {
	args := []string{"-hide_banner", "-nostats", "-loglevel", "info", "-nostdin", "-i", path,
		"-map", "0:a:0", "-vn", "-af", meterFilter, "-f", "null", "-"}
	tail, err := runChild(ctx, cfg, cfg.FFmpeg, args, dir)
	if err != nil {
		return 0, 0, 0, err
	}
	if i, tp, _, err = parseMeter(tail); err != nil {
		return 0, 0, 0, err
	}
	lra, err = parseLRA(tail)
	return i, tp, lra, err
}

// parseLRA reads "LRA: <n> LU" from ebur128's last summary.
func parseLRA(stderr []byte) (float64, error) {
	at := bytes.LastIndex(stderr, append([]byte{'\n'}, meterPrefix...))
	if at < 0 {
		return 0, errors.New("no ebur128 summary")
	}
	for _, line := range strings.Split(string(stderr[at+1:]), "\n")[1:] {
		if line != "" && line[0] != ' ' {
			break
		}
		if f := strings.Fields(line); len(f) == 3 && f[0] == "LRA:" && f[2] == "LU" {
			v, err := strconv.ParseFloat(f[1], 64)
			if err != nil || math.IsNaN(v) {
				return 0, errors.New("the ebur128 summary's LRA is not a number")
			}
			return v, nil
		}
	}
	return 0, errors.New("the ebur128 summary has no LRA")
}

// checkSelftestSecrets: none of c's secrets (a location, a title, a
// comment the source carries) is in a log line of the run or in any
// object it stored (preflight F19; spec §5.1 strips them from outputs).
func checkSelftestSecrets(c selftestCase, logs []string, store *selftestStore, exec string) error {
	for _, s := range c.secrets {
		for _, line := range logs {
			if strings.Contains(line, s) {
				return errors.New("a log line carries the source's metadata")
			}
		}
		for _, name := range append(media.OutputNames(c.preset), "result") {
			if bytes.Contains(store.object(exec, name), []byte(s)) {
				return fmt.Errorf("%s carries the source's metadata", name)
			}
		}
	}
	return nil
}

// selftestStore is an in-process store on 127.0.0.1 for the selftest:
// it serves presigned-style transfers the way S3 does for the handler.
// Each request must be one it issued: the same method, exactly the
// query parameters it signed (in any order), and every signed header
// with its signed value
// (else 403, recorded as a problem). GET honours If-Match and a
// "bytes=N-" Range; PUT honours If-None-Match: * and answers the
// body's MD5 as the ETag.
type selftestStore struct {
	srv  *http.Server
	base string

	mu       sync.Mutex
	objects  map[string][]byte
	issued   map[string]selftestTransfer
	problem  []string
	putLimit int64
}

// selftestTransfer is what the store signed for one path.
type selftestTransfer struct {
	method, query string
	headers       map[string]string
}

func newSelftestStore() (*selftestStore, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &selftestStore{base: "http://" + ln.Addr().String(), objects: map[string][]byte{},
		issued: map[string]selftestTransfer{}, putLimit: 1 << 30}
	s.srv = &http.Server{Handler: s, ReadHeaderTimeout: 30 * time.Second, IdleTimeout: time.Minute}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

// Close stops the store.
func (s *selftestStore) Close() error { return s.srv.Close() }

func (s *selftestStore) problems() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.problem...)
}

// object is execution exec's stored object name ("result" for the
// result object); nil when absent.
func (s *selftestStore) object(exec, name string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.objects[s.path(exec, name)]
}

func (s *selftestStore) path(exec, name string) string {
	switch name {
	case "source":
		return "/src/" + exec + "/source"
	case "result":
		return "/results/" + exec + ".json"
	}
	return "/out/" + exec + "/" + name
}

// job stores data as a new source and presigns its five transfers.
func (s *selftestStore) job(preset string, data []byte, now time.Time) (string, media.Payload, error) {
	id := make([]byte, 24)
	if _, err := rand.Read(id); err != nil {
		return "", media.Payload{}, err
	}
	exec := hex.EncodeToString(id[:16])
	token := hex.EncodeToString(id[16:])
	sum := md5.Sum(data)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects[s.path(exec, "source")] = data
	tr := media.Transfers{OutPrefix: s.base + "/out/" + exec + "/"}
	presign := func(method, path string, headers map[string]string) (string, string, error) {
		sig := make([]byte, 32)
		if _, err := rand.Read(sig); err != nil {
			return "", "", err
		}
		date := now.UTC().Format("20060102T150405Z")
		signed := "host"
		for _, k := range []string{"content-type", "if-match", "if-none-match"} {
			if _, ok := headers[k]; ok {
				signed += "%3B" + k
			}
		}
		q := "X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=SELFTEST%2F" + date[:8] + "%2Fus-east-1%2Fs3%2Faws4_request" +
			"&X-Amz-Date=" + date + "&X-Amz-Expires=3600&X-Amz-Security-Token=" + token +
			"&X-Amz-SignedHeaders=" + signed + "&X-Amz-Signature=" + hex.EncodeToString(sig)
		base, shared, rest, err := media.SplitPresigned(s.base + path + "?" + q)
		if err != nil {
			return "", "", err
		}
		tr.Shared = shared // one grant: the same for every transfer
		s.issued[path] = selftestTransfer{method: method, query: q, headers: headers}
		return base, rest, nil
	}
	base, rest, err := presign(http.MethodGet, s.path(exec, "source"), map[string]string{"if-match": etag})
	if err != nil {
		return "", media.Payload{}, err
	}
	tr.Source = media.Transfer{URL: base, Method: http.MethodGet, Query: rest, Header: map[string]string{"If-Match": etag}}
	for _, name := range media.OutputNames(preset) {
		h := map[string]string{"content-type": media.ContentType(name), "if-none-match": "*"}
		_, rest, err := presign(http.MethodPut, s.path(exec, name), h)
		if err != nil {
			return "", media.Payload{}, err
		}
		tr.Outputs = append(tr.Outputs, media.Transfer{Name: name, Method: http.MethodPut, Query: rest,
			Header: map[string]string{"Content-Type": h["content-type"], "If-None-Match": "*"}})
	}
	h := map[string]string{"content-type": "application/json", "if-none-match": "*"}
	base, rest, err = presign(http.MethodPut, s.path(exec, "result"), h)
	if err != nil {
		return "", media.Payload{}, err
	}
	tr.Result = media.Transfer{URL: base, Method: http.MethodPut, Query: rest,
		Header: map[string]string{"Content-Type": "application/json", "If-None-Match": "*"}}
	p := media.Payload{
		V: media.PayloadVersion, Execution: exec, Preset: preset,
		Limits: media.JobLimits{SourceBytes: int64(len(data)), GrantedMS: 600_000, GrantedBy: grantedByClass,
			MaxMS: 3_600_000, MaxHiMS: 1_200_000, OutputBytes: 1 << 30},
		Expiry:    now.Add(time.Hour).Unix(),
		Transfers: tr,
	}
	return exec, p, p.Validate()
}

func (s *selftestStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	t, ok := s.issued[r.URL.Path]
	s.mu.Unlock()
	if !ok || r.Method != t.method || !sameRawQuery(r.URL.RawQuery, t.query) {
		s.refuse(w, "a request the store did not sign")
		return
	}
	for k, v := range t.headers {
		if r.Header.Get(k) != v {
			s.refuse(w, "a signed header missing or changed")
			return
		}
	}
	switch r.Method {
	case http.MethodGet:
		s.get(w, r)
	case http.MethodPut:
		s.put(w, r)
	}
}

// sameRawQuery reports whether two raw queries hold the same parameters,
// each byte for byte, in any order (Transfers.URL puts the shared ones
// last).
func sameRawQuery(a, b string) bool {
	pa, pb := strings.Split(a, "&"), strings.Split(b, "&")
	slices.Sort(pa)
	slices.Sort(pb)
	return slices.Equal(pa, pb)
}

func (s *selftestStore) refuse(w http.ResponseWriter, why string) {
	s.mu.Lock()
	s.problem = append(s.problem, why)
	s.mu.Unlock()
	w.WriteHeader(http.StatusForbidden)
}

func (s *selftestStore) get(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	data, ok := s.objects[r.URL.Path]
	s.mu.Unlock()
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	sum := md5.Sum(data)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	if r.Header.Get("If-Match") != etag {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	w.Header().Set("ETag", etag)
	start := int64(0)
	if rng := r.Header.Get("Range"); rng != "" {
		n, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-"), 10, 64)
		if err != nil || n < 0 || n >= int64(len(data)) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		start = n
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", n, len(data)-1, len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)-int(n)))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	}
	_, _ = w.Write(data[start:])
}

func (s *selftestStore) put(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, s.putLimit+1))
	if err != nil || int64(len(body)) > s.putLimit || int64(len(body)) != r.ContentLength {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.objects[r.URL.Path]; exists {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	s.objects[r.URL.Path] = body
	sum := md5.Sum(body)
	w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
	w.WriteHeader(http.StatusOK)
}
