//go:build linux

package mediahandler

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/media"
)

// Plan 3 Task 7: the hostile-input corpus (testdata/corpus), the
// hostile children of spec §9 and the outputs they leave, and the
// fuzz targets for what the handler parses from outside. None of these
// tests runs in parallel: runChild makes the test process a child
// subreaper and kills every child it has, so another test's child
// process alongside would be killed.

// The scenarios of plan 3 Task 7 (fakeffmpeg_test.go's list; they live
// here because each needs Linux):
//
//   - fill-scratch, many-files: probe ok-av; the video encode is
//     HostileChild's act in the output directory (exit 1);
//   - symlink-out, hardlink-out, fifo-out, oversize-out: probe ok-av,
//     encodes as ok-video, but the poster is left as that hostile file
//     (makeHostileOutput), exit 0;
//   - fork-setsid: the probe starts a grandchild in its own session
//     (the block scenario, which ignores SIGTERM, SIGINT and SIGHUP),
//     writes its pid to fakePIDFileEnv's file, and exits 1;
//   - ignore-term: the probe writes its pid, ignores SIGTERM, SIGINT
//     and SIGHUP, and blocks until SIGKILL;
//   - compromised: the video encode writes the video, starts a
//     grandchild in its own session that keeps replacing the outputs
//     with links to /etc/passwd, waits for its first swap, and exits 0;
//   - dref-alis: answers as the real ffprobe and ffmpeg do for
//     testdata/corpus/dref-alis-etc-passwd.mp4 (the probe lists the
//     streams; decoding finds no packet, exit 183).
func init() {
	for _, kind := range []string{HostileFillScratch, HostileManyFiles} {
		fakeScenarios[kind] = func(args []string) int {
			return fakeOK("ok-av", args, func(name string) (int, bool) {
				if name != "video.mp4" {
					return 0, false
				}
				return HostileChild(kind, filepath.Dir(args[len(args)-1])), true
			})
		}
	}
	for scenario, kind := range map[string]string{
		"symlink-out": HostileSymlink, "hardlink-out": HostileHardlink, "fifo-out": HostileFIFO, "oversize-out": HostileOversize,
	} {
		fakeScenarios[scenario] = func(args []string) int {
			return fakeOK("ok-av", args, func(name string) (int, bool) {
				if name != "poster.jpg" {
					return 0, false
				}
				if err := makeHostileOutput(filepath.Dir(args[len(args)-1]), name, kind, posterBound); err != nil {
					fmt.Fprintln(os.Stderr, "fake:", err)
					return 1, true
				}
				return 0, true
			})
		}
	}
	fakeScenarios["fork-setsid"] = func([]string) int {
		cmd := exec.Command(os.Args[0])
		cmd.Env = []string{fakeEnv + "=block"}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return 1
		}
		if err := os.WriteFile(os.Getenv(fakePIDFileEnv), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
			return 1
		}
		fmt.Fprintln(os.Stderr, "fake: Invalid data found when processing input")
		return 1
	}
	fakeScenarios["ignore-term"] = func([]string) int {
		signal.Ignore(hostileSignals...)
		if err := os.WriteFile(os.Getenv(fakePIDFileEnv), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			return 1
		}
		return blockForever()
	}
	fakeScenarios["compromised"] = func(args []string) int {
		return fakeOK("ok-av", args, func(name string) (int, bool) {
			if name != "poster.jpg" {
				return 0, false
			}
			out := filepath.Dir(args[len(args)-1])
			cmd := exec.Command(os.Args[0])
			cmd.Env = []string{fakeEnv + "=swap-loop", "MEDIA_FAKE_OUT=" + out, fakePIDFileEnv + "=" + os.Getenv(fakePIDFileEnv)}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if err := cmd.Start(); err != nil {
				return 1, true
			}
			// Exit only once the grandchild has made its first swap.
			for range 2000 {
				if fi, err := os.Lstat(filepath.Join(out, "poster.jpg")); err == nil && fi.Mode()&os.ModeSymlink != 0 {
					return 0, true
				}
				<-time.After(5 * time.Millisecond)
			}
			return 1, true
		})
	}
	// swap-loop is compromised's grandchild: it writes its pid, then
	// keeps replacing every output with a link to /etc/passwd.
	fakeScenarios["swap-loop"] = func([]string) int {
		signal.Ignore(hostileSignals...)
		if err := os.WriteFile(os.Getenv(fakePIDFileEnv), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			return 1
		}
		out := os.Getenv("MEDIA_FAKE_OUT")
		for {
			for _, n := range videoNames {
				tmp := filepath.Join(out, "."+n+".swap")
				_ = os.Symlink("/etc/passwd", tmp)
				_ = os.Rename(tmp, filepath.Join(out, n))
			}
			<-time.After(time.Millisecond)
		}
	}
	fakeScenarios["dref-alis"] = func(args []string) int {
		if slices.Contains(args, "-of") {
			return fakeProbe("dref-alis", args)
		}
		fmt.Fprintln(os.Stderr, "Cannot determine format of input 0:0 after EOF")
		return 183
	}
}

// corpusCase is one corpus file's expected end under a preset.
type corpusCase struct {
	file, scenario string
	want           map[string]string // preset → code
	probes         bool              // ffprobe runs (sniff accepts it)
}

// corpusCases are testdata/corpus, each with the fake that answers as
// the real ffprobe and ffmpeg do for it (provenance.txt), and the code
// it must end in.
var corpusCases = []corpusCase{
	{"playlist-metadata.m3u8", "fail", bothPresets(media.CodeUnsupportedContainer), false},
	{"playlist-local-file.m3u8", "fail", bothPresets(media.CodeUnsupportedContainer), false},
	{"concat-list.ffconcat", "fail", bothPresets(media.CodeUnsupportedContainer), false},
	{"empty.bin", "fail", bothPresets(media.CodeUnsupportedContainer), false},
	{"random-4k.bin", "fail", bothPresets(media.CodeUnsupportedContainer), false},
	{"page.html", "fail", bothPresets(media.CodeUnsupportedContainer), false},
	{"archive.zip", "fail", bothPresets(media.CodeUnsupportedContainer), false},
	{"truncated.mp4", "fail", bothPresets(media.CodeUnreadable), true},
	{"dref-alis-etc-passwd.mp4", "dref-alis", bothPresets(media.CodeUnreadable), true},
}

func bothPresets(code string) map[string]string {
	return map[string]string{media.PresetVideo720p: code, media.PresetAudioAAC: code}
}

// readCorpus reads testdata/corpus/name.
func readCorpus(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "corpus", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// corpusSetup is runJobSetup with data as the source.
func corpusSetup(t *testing.T, preset, scenario string, data []byte) (*harness, media.Payload, Config, string) {
	t.Helper()
	h, _, cfg, record := runJobSetup(t, preset, scenario)
	p := h.s.payload(t, preset, data, 8*mib)
	p.Limits.GrantedMS = 9000
	return h, p, cfg, record
}

// TestCorpusEndsInNamedErrors: every corpus file, under each preset,
// with the fake answering as the real binaries do for it, ends in its
// named code from media.HandlerCodes: Run exits 1 (never 0), the result
// names the code, and the store saw the source's GET and the result's
// PUT and nothing else. The two probe fixtures of a lying duration and
// a decompression bomb end the same way.
func TestCorpusEndsInNamedErrors(t *testing.T) {
	needChildren(t)
	type run struct {
		name, preset, scenario, want string
		data                         []byte
		probes                       bool
	}
	var runs []run
	for _, c := range corpusCases {
		for preset, want := range c.want {
			runs = append(runs, run{c.file, preset, c.scenario, want, readCorpus(t, c.file), c.probes})
		}
	}
	src := readFixture(t, "video.mp4")
	runs = append(runs,
		run{"lying-10h", media.PresetVideo720p, "probe-lying-10h", media.CodeSourceTooLong, src, true},
		run{"bomb-30000", media.PresetVideo720p, "probe-bomb-30000", media.CodeSourceDimensions, src, true})
	for _, r := range runs {
		t.Run(r.name+"/"+r.preset, func(t *testing.T) {
			if !media.HandlerCodes[r.want] {
				t.Fatalf("%s is not a handler code", r.want)
			}
			h, p, cfg, record := corpusSetup(t, r.preset, r.scenario, r.data)
			if code := runFor(t, cfg, p); code != media.ExitFailed {
				t.Fatalf("Run = %d, want 1; logs %q", code, h.Logs())
			}
			wantOnlyResult(t, h, r.preset, r.want)
			if ran := fakeRuns(t, record); r.probes != (len(ran) > 0) {
				t.Fatalf("fake runs %q; ffprobe should run: %t", passKinds(ran), r.probes)
			}
			h.s.CheckClean(t)
		})
	}
}

// TestErrorResultCarriesProbeFacts (branch review round 1, P2-3): a job
// refused after its probe writes the probe's facts into the error result,
// the console names source_too_long's maximum from its dimensions; a fact
// the result's schema would refuse is left out; and a job refused before
// the probe ran writes none.
func TestErrorResultCarriesProbeFacts(t *testing.T) {
	needChildren(t)
	src := readFixture(t, "video.mp4")
	var limits media.JobLimits
	resultOf := func(t *testing.T, preset, scenario string, data []byte, code string) media.Result {
		t.Helper()
		h, p, cfg, _ := corpusSetup(t, preset, scenario, data)
		limits = p.Limits
		if got := runFor(t, cfg, p); got != media.ExitFailed {
			t.Fatalf("Run = %d, want 1; logs %q", got, h.Logs())
		}
		wantOnlyResult(t, h, preset, code)
		b, _ := h.s.Object(resultPath)
		r, err := media.ParseResult(b, testExec, preset)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	t.Run("too long", func(t *testing.T) {
		r := resultOf(t, media.PresetVideo720p, "probe-lying-10h", src, media.CodeSourceTooLong)
		want := media.SourceFacts{DurationMS: 36000000, Width: 1280, Height: 720, VideoCodec: "h264"}
		if r.Source == nil || *r.Source != want {
			t.Fatalf("source facts %+v, want %+v", r.Source, want)
		}
		// ProbeFailure, which the console's tests build their failure
		// results with, answers exactly what Run wrote.
		if pf, ok := ProbeFailure(testExec, media.PresetVideo720p, limits, fixture(t, "lying-10h")); !ok || !reflect.DeepEqual(pf, r) {
			t.Fatalf("ProbeFailure = %+v (%v), Run wrote %+v", pf, ok, r)
		}
	})
	t.Run("dimensions the schema refuses", func(t *testing.T) {
		r := resultOf(t, media.PresetVideo720p, "probe-bomb-30000", src, media.CodeSourceDimensions)
		want := media.SourceFacts{DurationMS: 1000, VideoCodec: "h264"}
		if r.Source == nil || *r.Source != want {
			t.Fatalf("source facts %+v, want %+v", r.Source, want)
		}
	})
	t.Run("refused before the probe", func(t *testing.T) {
		r := resultOf(t, media.PresetVideo720p, "fail", readCorpus(t, "playlist-metadata.m3u8"), media.CodeUnsupportedContainer)
		if r.Source != nil {
			t.Fatalf("source facts %+v from a job ffprobe never read", r.Source)
		}
	})
}

// TestRealCorpusEndsInNamedErrors is TestCorpusEndsInNamedErrors on
// the real ffprobe and ffmpeg (skipped without them, realConfig).
func TestRealCorpusEndsInNamedErrors(t *testing.T) {
	real := realConfig(t)
	for _, c := range corpusCases {
		for preset, want := range c.want {
			t.Run(c.file+"/"+preset, func(t *testing.T) {
				h := newHarness(t)
				p := h.s.payload(t, preset, readCorpus(t, c.file), 8*mib)
				cfg := h.cfg
				cfg.Scratch = t.TempDir()
				cfg.FFmpeg, cfg.FFprobe, cfg.extraEnv = real.FFmpeg, real.FFprobe, real.extraEnv
				if code := runFor(t, cfg, p); code != media.ExitFailed {
					t.Fatalf("Run = %d, want 1; logs %q", code, h.Logs())
				}
				wantOnlyResult(t, h, preset, want)
				t.Logf("logs %q", h.Logs())
			})
		}
	}
}

// TestPlaylistStyleFileMakesNoRequest: the playlist naming
// http://169.254.169.254/ is unsupported_container under both presets:
// ffmpeg and ffprobe never start, and the store saw one GET (the
// source's) and the result's PUT.
func TestPlaylistStyleFileMakesNoRequest(t *testing.T) {
	needChildren(t)
	data := readCorpus(t, "playlist-metadata.m3u8")
	if !bytes.Contains(data, []byte("http://169.254.169.254/")) {
		t.Fatal("the corpus playlist does not name the metadata address")
	}
	for _, preset := range []string{media.PresetVideo720p, media.PresetAudioAAC} {
		h, p, cfg, record := corpusSetup(t, preset, "fail", data)
		if code := runFor(t, cfg, p); code != media.ExitFailed {
			t.Fatalf("%s: Run = %d, want 1", preset, code)
		}
		wantOnlyResult(t, h, preset, media.CodeUnsupportedContainer)
		gets := 0
		for _, r := range h.s.Requests() {
			if r.Method == http.MethodGet {
				gets++
			}
		}
		if gets != 1 {
			t.Fatalf("%s: %d GETs, want 1", preset, gets)
		}
		if _, err := os.Stat(record); !os.IsNotExist(err) {
			t.Fatalf("%s: ffmpeg or ffprobe started: %q", preset, passKinds(fakeRuns(t, record)))
		}
	}
}

// nsEnv tells a re-executed test binary it runs in its own user and
// mount namespace, where it may mount a small tmpfs.
const nsEnv = "MEDIA_TEST_IN_NAMESPACE"

// inNamespace reruns t's own test (name is t.Name(), a subtest's
// included) in a new user and mount namespace (so it can mount a tmpfs
// without root), and reports whether it passed there; it skips t when
// such namespaces are not allowed here, or the test skipped there.
func inNamespace(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var run []string
	for _, part := range strings.Split(t.Name(), "/") {
		run = append(run, "^"+part+"$")
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run="+strings.Join(run, "/"), "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), nsEnv+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Skipf("no user and mount namespace here: %v", err)
	}
	err := cmd.Wait()
	switch {
	case strings.Contains(out.String(), "--- SKIP: "+t.Name()):
		t.Skipf("skipped in the namespace:\n%s", out.String())
	case err != nil || !strings.Contains(out.String(), "--- PASS: "+t.Name()):
		t.Fatalf("in the namespace: %v\n%s", err, out.String())
	}
	t.Logf("in the namespace:\n%s", out.String())
}

// tmpfsMagic is statfs's f_type for tmpfs.
const tmpfsMagic = 0x01021994

// smallTmpfs mounts a 48 MiB tmpfs on a new directory and answers it;
// only inside inNamespace. 48 MiB is over scratchFullBytes, so the
// scratch is not full until the child fills it.
func smallTmpfs(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		t.Skipf("mounts cannot be made private: %v", err)
	}
	if err := unix.Mount("tmpfs", dir, "tmpfs", 0, "size=48m,mode=0700"); err != nil {
		t.Skipf("no tmpfs: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(dir, unix.MNT_DETACH) })
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil || st.Type != tmpfsMagic || st.Blocks*uint64(st.Bsize) > 64<<20 {
		t.Fatalf("the scratch is not the small tmpfs: %v, type %#x, %d bytes", err, st.Type, st.Blocks*uint64(st.Bsize))
	}
	return dir
}

// childrenOf are the processes whose parent is pid.
func childrenOf(pid int) []int {
	var out []int
	for _, p := range procPIDsForTest() {
		if b, err := os.ReadFile("/proc/" + strconv.Itoa(p) + "/stat"); err == nil && parentFromStat(b) == pid {
			out = append(out, p)
		}
	}
	return out
}

func procPIDsForTest() []int {
	ents, _ := os.ReadDir("/proc")
	var out []int
	for _, e := range ents {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, pid)
		}
	}
	return out
}

// TestHostileChildrenFailOnlyTheirJob: a child that fills the scratch
// (on a small tmpfs: Linux, in a user namespace, skipped where that is
// not allowed), makes a hundred thousand files, leaves a grandchild in
// its own session, or ignores SIGTERM, fails its job with a named
// error within 30 s: Run exits 1, the result names the code, nothing
// is uploaded, no process it started is left, and the next job on the
// same handler converts. compromised (a grandchild that keeps swapping
// the outputs for links to /etc/passwd) is the same, and the child
// never saw the payload or a credential in its environment.
func TestHostileChildrenFailOnlyTheirJob(t *testing.T) {
	needChildren(t)
	t.Setenv(media.PayloadEnv, `{"v":1,"x":"in the handler's environment only"}`)
	t.Setenv("AWS_SECRET_ACCESS_KEY", "handler-environment-secret")
	for _, c := range []struct {
		scenario, want string
		pidFile        bool
		probeTimeout   time.Duration
	}{
		{HostileFillScratch, media.CodeEngineFailed, false, 0},
		{HostileManyFiles, media.CodeUnreadable, false, 0},
		{"fork-setsid", media.CodeUnreadable, true, 0},
		{"ignore-term", media.CodeUnreadable, true, 500 * time.Millisecond},
		{"compromised", media.CodeEngineFailed, true, 0},
	} {
		t.Run(c.scenario, func(t *testing.T) {
			if c.scenario == HostileFillScratch && os.Getenv(nsEnv) == "" {
				inNamespace(t)
				return
			}
			h, p, cfg, record := runJobSetup(t, media.PresetVideo720p, c.scenario)
			if c.scenario == HostileFillScratch {
				cfg.Scratch = smallTmpfs(t)
			}
			cfg.probeTimeout = c.probeTimeout
			pidFile := filepath.Join(t.TempDir(), "pid")
			cfg.extraEnv = append(append([]string(nil), cfg.extraEnv...), fakePIDFileEnv+"="+pidFile)
			start := time.Now()
			if code := runFor(t, cfg, p); code != media.ExitFailed {
				t.Fatalf("Run = %d, want 1; logs %q", code, h.Logs())
			}
			if took := time.Since(start); took > 30*time.Second {
				t.Fatalf("the job took %s", took)
			}
			wantOnlyResult(t, h, media.PresetVideo720p, c.want)
			if c.pidFile {
				b, err := os.ReadFile(pidFile)
				if err != nil {
					t.Fatalf("the fake left no pid: %v", err)
				}
				pid, _ := strconv.Atoi(string(b))
				wantGone(t, pid)
			}
			if kids := childrenOf(os.Getpid()); len(kids) != 0 {
				t.Fatalf("processes left: %v", kids)
			}
			for _, r := range fakeRuns(t, record) {
				for _, kv := range r.Env {
					if strings.HasPrefix(kv, media.PayloadEnv+"=") || strings.HasPrefix(kv, "AWS_") {
						t.Fatalf("a child saw %q", kv)
					}
				}
			}
			for _, name := range videoNames {
				if held, ok := h.s.Object(outPrefix + name); ok {
					t.Fatalf("%s was uploaded (%d bytes)", name, len(held))
				}
			}
			switch c.scenario {
			case HostileFillScratch:
				if !scratchFull(cfg.Scratch) || !slices.Contains(h.Logs(), "codec: ffmpeg (video) failed with the scratch disk full") {
					t.Fatalf("the scratch was not filled; logs %q", h.Logs())
				}
			case HostileManyFiles:
				if ents, err := os.ReadDir(filepath.Join(cfg.Scratch, "out")); err != nil || len(ents) < manyFilesCount {
					t.Fatalf("the child made %d files, %v", len(ents), err)
				}
			}
			// The next job on this handler converts.
			h2, p2, cfg2, _ := runJobSetup(t, media.PresetVideo720p, "ok-video")
			if code := runFor(t, cfg2, p2); code != media.ExitDone {
				t.Fatalf("the next job: Run = %d; logs %q", code, h2.Logs())
			}
		})
	}
}

// TestBadOutputsUploadNothing: a child that leaves the poster as a
// symlink to /etc/passwd, a hard link, a FIFO or a file one byte over
// its bound: Run exits 1, engine_failed, and none of the three outputs
// is PUT. Then the bad-outputs drill (DrillBadOutputs), with the
// harness's payload and with none (its synthetic one): every hostile
// kind under every output name is refused, and no PUT is attempted.
func TestBadOutputsUploadNothing(t *testing.T) {
	needChildren(t)
	for _, scenario := range []string{"symlink-out", "hardlink-out", "fifo-out", "oversize-out"} {
		t.Run(scenario, func(t *testing.T) {
			h, p, cfg, _ := runJobSetup(t, media.PresetVideo720p, scenario)
			if code := runFor(t, cfg, p); code != media.ExitFailed {
				t.Fatalf("Run = %d, want 1; logs %q", code, h.Logs())
			}
			wantOnlyResult(t, h, media.PresetVideo720p, media.CodeEngineFailed)
		})
	}
	for _, withPayload := range []bool{true, false} {
		t.Run(fmt.Sprintf("drill payload %t", withPayload), func(t *testing.T) {
			h, p, cfg, _ := runJobSetup(t, media.PresetVideo720p, "ok-video")
			payload := ""
			if withPayload {
				payload = marshal(t, p)
			}
			rounds, puts, err := DrillBadOutputs(context.Background(), cfg, payload)
			if err != nil || puts != 0 || len(rounds) != len(HostileOutputKinds)*len(videoNames) {
				t.Fatalf("DrillBadOutputs: %d rounds, %d PUTs, %v", len(rounds), puts, err)
			}
			for _, r := range rounds {
				if !r.Refused || !strings.Contains(r.Reason, "output "+r.Name+" refused: ") {
					t.Errorf("%s as %s: %+v", r.Name, r.Kind, r)
				}
			}
			if len(h.s.Requests()) != 0 {
				t.Fatalf("the store saw %q", requestLines(h.s.Requests()))
			}
		})
	}
}

// TestDrillBadOutputsCountsPUTs: the drill's PUT count is real: with
// every hostile file made a regular one (collect then accepts the
// outputs), the drill counts as many PUTs as the store saw, at least
// the first round's three, and reports those rounds not refused.
func TestDrillBadOutputsCountsPUTs(t *testing.T) {
	needChildren(t)
	h, p, cfg, _ := runJobSetup(t, media.PresetVideo720p, "ok-video")
	saved := hostileOutputMaker
	hostileOutputMaker = func(dir, name, _ string, _ int64) error {
		return os.WriteFile(filepath.Join(dir, name), []byte("regular output"), 0o600)
	}
	defer func() { hostileOutputMaker = saved }()
	rounds, n, err := DrillBadOutputs(context.Background(), cfg, marshal(t, p))
	if err != nil {
		t.Fatal(err)
	}
	if seen := int64(len(puts(h.s.Requests()))); n < 3 || n != seen {
		t.Fatalf("%d PUTs counted, the store saw %d", n, seen)
	}
	if len(rounds) == 0 || rounds[0].Refused {
		t.Fatalf("rounds %+v", rounds)
	}
}

// TestFillScratchRefusesABigFileSystem: the fill-scratch child does
// nothing on a file system over fillScratchMaxBytes (a developer's
// disk, not a task's scratch): no file, exit hostileExitRefused.
func TestFillScratchRefusesABigFileSystem(t *testing.T) {
	saved := statfs
	defer func() { statfs = saved }()
	statfs = func(path string, st *unix.Statfs_t) error {
		*st = unix.Statfs_t{Bsize: 4096, Blocks: (fillScratchMaxBytes / 4096) + 1, Bavail: 1 << 40}
		return nil
	}
	// Read-only, so that without the guard the child fails at its open
	// (exit hostileExitBroken) rather than write to this disk.
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if code := HostileChild(HostileFillScratch, dir); code != hostileExitRefused {
		t.Fatalf("HostileChild = %d, want %d", code, hostileExitRefused)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("it wrote %v", ents)
	}
}

// FuzzParsePayload: whatever the payload variable holds, parsePayload
// never panics, and a payload it accepts validates and has a positive
// cap and expiry; its errors never quote the input.
func FuzzParsePayload(f *testing.F) {
	f.Add(`{"v":1}`)
	f.Add(`{"v":2}`)
	f.Add(``)
	f.Add(string(readCorpusF(f, "page.html")))
	f.Add(`{"v":1,"x":"0123456789abcdef0123456789abcdef","p":"video-720p","l":{"b":1,"g":1,"gb":"class","d":1,"dh":1,"o":1},"e":1,` +
		`"tr":{"s":"a","src":{"u":"http://x/s","m":"GET","q":"q"},"op":"http://x/o/","out":[{"n":"video.mp4","m":"PUT","q":""},` +
		`{"n":"video.m3u8","m":"PUT","q":""},{"n":"poster.jpg","m":"PUT","q":""}],"res":{"u":"http://x/r","m":"PUT","q":""}}}`)
	f.Fuzz(func(t *testing.T, s string) {
		p, err := parsePayload(s)
		if err != nil {
			if len(s) > 8 && strings.Contains(err.Error(), s) {
				t.Fatalf("the error quotes the input: %v", err)
			}
			return
		}
		if p.Validate() != nil || p.Limits.SourceBytes <= 0 || p.Expiry <= 0 {
			t.Fatalf("accepted %+v", p)
		}
	})
}

// FuzzParseMeter: whatever an info-level ffmpeg run prints (the
// source's tags among it), parseMeter and parseLRA never panic and
// never answer NaN.
func FuzzParseMeter(f *testing.F) {
	f.Add([]byte(summary("-16.0", "-1.6")))
	f.Add([]byte("\n[Parsed_ebur128_0 @ 0x1] Summary:\n  LRA:   5.0 LU\n  I: nan LUFS\n"))
	f.Add(readCorpusF(f, "page.html"))
	f.Fuzz(func(t *testing.T, b []byte) {
		i, tp, _, err := parseMeter(b)
		if err == nil && (i != i || tp != tp) {
			t.Fatalf("NaN: %v %v", i, tp)
		}
		if lra, err := parseLRA(b); err == nil && lra != lra {
			t.Fatal("NaN LRA")
		}
	})
}

func readCorpusF(f *testing.F, name string) []byte {
	b, err := os.ReadFile(filepath.Join("testdata", "corpus", name))
	if err != nil {
		f.Fatal(err)
	}
	return b
}

func init() {
	// hostile-direct is the drill's own child: HostileChild with the
	// kind and directory it is given (DrillEncode's arguments).
	fakeScenarios["hostile-direct"] = func(args []string) int { return HostileChild(args[0], args[1]) }
	// unremovable leaves a directory in out that cannot be emptied (read
	// only), and exits 1.
	fakeScenarios["unremovable"] = func(args []string) int {
		d := filepath.Join(args[1], "locked")
		if os.Mkdir(d, 0o700) != nil || os.WriteFile(filepath.Join(d, "f"), []byte("x"), 0o600) != nil || os.Chmod(d, 0o500) != nil {
			return hostileExitBroken
		}
		return 1
	}
}

// drillConfig is a Config whose child is the fake running scenario,
// with an empty scratch for DrillEncode to prepare.
func drillConfig(t *testing.T, scenario, scratch string) Config {
	t.Helper()
	cfg, _ := fakeConfig(t, scenario)
	cfg.Scratch = scratch
	return cfg
}

func drillArgs(kind string) func(string) []string {
	return func(out string) []string { return []string{kind, out} }
}

// TestDrillEncodeEvidence: DrillEncode answers what it saw apart from
// its cleanup's errors. many-files: the hundred thousand files counted
// and unreadable; a child that only fails: no exhaustion reported; a
// child that leaves an undeletable directory: the reset's error, never
// swallowed.
func TestDrillEncodeEvidence(t *testing.T) {
	needChildren(t)
	ctx := context.Background()
	o, err := DrillEncode(ctx, drillConfig(t, "hostile-direct", t.TempDir()), fakeBinary(t), drillArgs(HostileManyFiles))
	if err != nil || o.Code != media.CodeUnreadable || o.Files != manyFilesCount || o.Exhausted != "" {
		t.Fatalf("many-files: %+v, %v", o, err)
	}
	o, err = DrillEncode(ctx, drillConfig(t, "fail", t.TempDir()), fakeBinary(t), drillArgs(HostileFillScratch))
	if err != nil || o.Exhausted != "" || o.ScratchFull || o.Code != media.CodeUnreadable {
		t.Fatalf("a failing child: %+v, %v", o, err)
	}
	scratch := t.TempDir()
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(scratch, "out", "locked"), 0o700) })
	o, err = DrillEncode(ctx, drillConfig(t, "unremovable", scratch), fakeBinary(t), drillArgs("x"))
	if err == nil || !strings.Contains(err.Error(), "the outputs were not reset") || o.Code != media.CodeUnreadable {
		t.Fatalf("an undeletable output: %+v, %v", o, err)
	}
}

// TestDrillEncodeFillsTheScratch: on a small tmpfs (in a user and mount
// namespace; skipped where those are not allowed), the fill-scratch
// child reports ENOSPC, the scratch reads full, the job is
// engine_failed, and the reset empties it again.
func TestDrillEncodeFillsTheScratch(t *testing.T) {
	needChildren(t)
	if os.Getenv(nsEnv) == "" {
		inNamespace(t)
		return
	}
	scratch := smallTmpfs(t)
	o, err := DrillEncode(context.Background(), drillConfig(t, "hostile-direct", scratch), fakeBinary(t), drillArgs(HostileFillScratch))
	if err != nil || o.Exhausted != "ENOSPC" || !o.ScratchFull || o.Code != media.CodeEngineFailed {
		t.Fatalf("fill-scratch: %+v, %v", o, err)
	}
	if scratchFull(scratch) {
		t.Fatal("the reset left the scratch full")
	}
}

// aliasDref rewrites an MP4 whose moov is its last top-level box so that
// every track's dref is one Mac alias entry whose absolute path is path:
// what ffmpeg's mov demuxer opens as the track's data when external
// references are on. The samples' offsets do not move.
func aliasDref(t *testing.T, mp4 []byte, path string) []byte {
	t.Helper()
	p := []byte(path)
	if len(p)%2 == 1 {
		p = append(p, 0)
	}
	be16 := func(v int) []byte { return []byte{byte(v >> 8), byte(v)} }
	be32 := func(v int) []byte { return []byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)} }
	body := make([]byte, 0, 256)
	body = append(body, 0, 0, 0, 0)          // version, flags
	body = append(body, make([]byte, 10)...) // record header
	body = append(body, 0)                   // volume name length
	body = append(body, make([]byte, 27)...)
	body = append(body, make([]byte, 12)...)
	body = append(body, 6)
	body = append(body, append([]byte("canary"), make([]byte, 57)...)...)
	body = append(body, make([]byte, 16)...)
	body = append(body, 0xff, 0xff, 0xff, 0xff) // nlvl_from, nlvl_to: -1
	body = append(body, make([]byte, 16)...)
	body = append(body, be16(2)...) // type 2: absolute path
	body = append(body, be16(len(path))...)
	body = append(body, p...)
	body = append(body, 0xff, 0xff, 0, 0) // end
	entry := append(append(be32(8+len(body)), "alis"...), body...)
	containers := map[string]bool{"moov": true, "trak": true, "mdia": true, "minf": true, "dinf": true}
	var walk func(b []byte) []byte
	walk = func(b []byte) []byte {
		var out []byte
		for off := 0; off+8 <= len(b); {
			size := int(b[off])<<24 | int(b[off+1])<<16 | int(b[off+2])<<8 | int(b[off+3])
			typ := string(b[off+4 : off+8])
			if size < 8 || off+size > len(b) {
				t.Fatalf("box %q at %d has size %d", typ, off, size)
			}
			inner := b[off+8 : off+size]
			switch {
			case containers[typ]:
				inner = walk(inner)
			case typ == "dref":
				inner = append(append(append([]byte(nil), inner[:4]...), be32(1)...), entry...)
			}
			out = append(append(append(out, be32(8+len(inner))...), typ...), inner...)
			off += size
		}
		return out
	}
	for off := 0; off+8 <= len(mp4); {
		size := int(mp4[off])<<24 | int(mp4[off+1])<<16 | int(mp4[off+2])<<8 | int(mp4[off+3])
		if string(mp4[off+4:off+8]) == "moov" {
			if off+size != len(mp4) {
				t.Fatal("moov is not the last box")
			}
			return append(append([]byte(nil), mp4[:off]...), walk(mp4[off:])...)
		}
		off += size
	}
	t.Fatal("no moov")
	return nil
}

// watchOpens watches path for any open or read, and answers a function
// that reports how many happened since.
func watchOpens(t *testing.T, path string) func() int {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Skipf("no inotify: %v", err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_ACCESS); err != nil {
		t.Fatal(err)
	}
	return func() int {
		n := 0
		buf := make([]byte, 64<<10)
		for {
			m, err := unix.Read(fd, buf)
			if m <= 0 || err != nil {
				return n
			}
			for off := 0; off+unix.SizeofInotifyEvent <= m; {
				ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[off]))
				if ev.Mask&(unix.IN_OPEN|unix.IN_ACCESS) != 0 {
					n++
				}
				off += unix.SizeofInotifyEvent + int(ev.Len)
			}
		}
	}
}

// TestRealExternalReferenceIsNeverOpened: an MP4 whose tracks name a
// canary file this test made, by absolute path, goes through Run under
// both presets on the real ffprobe and ffmpeg (skipped without them):
// it ends in a named error and the canary is never opened (inotify).
// The positive control: the same file through the same ffprobe with
// external references switched on opens the canary, so the watch sees
// what it is looking for.
func TestRealExternalReferenceIsNeverOpened(t *testing.T) {
	real := realConfig(t)
	canary := filepath.Join(t.TempDir(), "canary.bin")
	base := readCorpus(t, "dref-alis-etc-passwd.mp4")
	if err := os.WriteFile(canary, base, 0o600); err != nil {
		t.Fatal(err)
	}
	src := aliasDref(t, base, canary)
	if !bytes.Contains(src, []byte(canary)) || bytes.Contains(src, []byte("/etc/passwd")) {
		t.Fatal("the fixture does not name the canary alone")
	}
	opens := watchOpens(t, canary)
	for _, preset := range []string{media.PresetVideo720p, media.PresetAudioAAC} {
		h := newHarness(t)
		p := h.s.payload(t, preset, src, 8*mib)
		cfg := h.cfg
		cfg.Scratch = t.TempDir()
		cfg.FFmpeg, cfg.FFprobe, cfg.extraEnv = real.FFmpeg, real.FFprobe, real.extraEnv
		if code := runFor(t, cfg, p); code != media.ExitFailed {
			t.Fatalf("%s: Run = %d, want 1; logs %q", preset, code, h.Logs())
		}
		wantOnlyResult(t, h, preset, media.CodeUnreadable)
		if n := opens(); n != 0 {
			t.Fatalf("%s: the canary was opened or read %d times", preset, n)
		}
	}

	path := filepath.Join(t.TempDir(), "source.mp4")
	if err := os.WriteFile(path, src, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(real.FFprobe, "-hide_banner", "-loglevel", "error", "-f", "mov", "-enable_drefs", "1",
		"-use_absolute_path", "1", "-show_entries", "stream=index", "-of", "csv", "-i", path)
	cmd.Env = append(os.Environ(), real.extraEnv...)
	out, _ := cmd.CombinedOutput()
	if n := opens(); n == 0 {
		t.Fatalf("the positive control: ffprobe with external references on did not open the canary:\n%s", out)
	}
}
