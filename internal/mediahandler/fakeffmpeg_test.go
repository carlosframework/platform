package mediahandler

import (
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The fake ffmpeg and ffprobe: the test binary re-executed as either,
// with fakeEnv naming a scenario. TestMain runs the scenario instead of
// the tests, so the fake takes ffmpeg's own arguments, never the test
// flags. Tasks 4 to 7 add their scenarios to fakeScenarios: Task 7's
// hostile ones (fill-scratch, many-files, symlink-out, hardlink-out,
// fifo-out, oversize-out, fork-setsid, ignore-term, compromised and
// dref-alis) are registered by hostile_test.go, since each needs Linux;
// fail is here.
//
// A test points Config.FFprobe (or FFmpeg) at fakeBinary(t) and passes
// the scenario through Config.extraEnv, since runChild gives every
// child an explicit environment and nothing of the parent's.
const (
	// fakeEnv names the scenario.
	fakeEnv = "MEDIA_FAKE"
	// fakeRecordEnv, when set, is a file the fake appends one JSON line
	// to per run: its arguments and its environment.
	fakeRecordEnv = "MEDIA_FAKE_RECORD"
	// fakeNoPacketsEnv, when set, makes a probe fake fail its packet
	// pass.
	fakeNoPacketsEnv = "MEDIA_FAKE_NOPACKETS"
)

// probeFixtures are the ffprobe answers in testdata/probe. Each is
// ffprobe 7.1's -of json shape with every tags object removed; the
// <name>.packets.csv beside one is its answer to the packet pass. The
// four named for Paul's files are stand-ins until plan 1's spike saves
// the real ones (testdata/probe/stand-ins.txt).
//
//go:embed testdata/probe
var probeFixtures embed.FS

// fakeScenarios are the fakes by name; "probe-<fixture>" is handled by
// fakeProbe. Each answers the process's exit code.
var fakeScenarios = map[string]func(args []string) int{
	// block never exits by itself: it waits for a signal it never gets.
	"block": func([]string) int { return blockForever() },
	// fail prints to stderr and exits 1.
	"fail": func([]string) int {
		fmt.Fprintln(os.Stderr, "fake: Invalid data found when processing input")
		return 1
	},
	// env prints the fake's environment to stdout, one entry a line.
	"env": func([]string) int {
		for _, kv := range os.Environ() {
			fmt.Println(kv)
		}
		return 0
	},
	// flood writes a whole, valid ffprobe answer followed by 2 MiB of
	// white space: its first MiB parses, but it is more than probe
	// reads.
	"flood": func([]string) int {
		if code := fakeProbe("wav-mono", nil); code != 0 {
			return code
		}
		line := strings.Repeat(" ", 1023) + "\n"
		for range 2048 {
			if _, err := os.Stdout.WriteString(line); err != nil {
				return 1
			}
		}
		return 0
	},
	// noisy writes 100 KiB to stderr (each line numbered) and exits 1.
	"noisy": func([]string) int {
		for i := range 1000 {
			fmt.Fprintf(os.Stderr, "line %04d %s\n", i, strings.Repeat("x", 92))
		}
		return 1
	},
}

func TestMain(m *testing.M) {
	if scenario := os.Getenv(fakeEnv); scenario != "" {
		os.Exit(runFake(scenario, os.Args[1:]))
	}
	os.Exit(m.Run())
}

// runFake records the run, if asked, and runs the scenario.
func runFake(scenario string, args []string) int {
	if path := os.Getenv(fakeRecordEnv); path != "" {
		line, _ := json.Marshal(fakeRun{Scenario: scenario, Args: args, Env: os.Environ()})
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return 97
		}
		_, err = f.Write(append(line, '\n'))
		if f.Close() != nil || err != nil {
			return 97
		}
	}
	if name, ok := strings.CutPrefix(scenario, "probe-"); ok {
		return fakeProbe(name, args)
	}
	if f := fakeScenarios[scenario]; f != nil {
		return f(args)
	}
	fmt.Fprintf(os.Stderr, "fake: unknown scenario %q\n", scenario)
	return 98
}

// fakeProbe prints testdata/probe/<name>.json, or <name>.packets.csv
// when the arguments ask for the packet pass (exit 1 when the fixture
// has none).
func fakeProbe(name string, args []string) int {
	file := name + ".json"
	for i, a := range args {
		if a == "-show_entries" && i+1 < len(args) && strings.HasPrefix(args[i+1], "packet=") {
			if os.Getenv(fakeNoPacketsEnv) != "" {
				fmt.Fprintln(os.Stderr, "fake: the packet pass fails")
				return 1
			}
			file = name + ".packets.csv"
		}
	}
	b, err := probeFixtures.ReadFile("testdata/probe/" + file)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fake: no fixture %s\n", file)
		return 1
	}
	if _, err := os.Stdout.Write(b); err != nil {
		return 1
	}
	return 0
}

// blockForever waits on a signal nothing sends. signal.Notify keeps the
// runtime from calling it a deadlock; a fake that must outlive a test
// is ended with SIGKILL (and SIGKILL only: SIGTERM and SIGHUP are
// caught here too).
func blockForever() int {
	c := make(chan os.Signal, 1)
	signal.Notify(c, hostileSignals...)
	for {
		<-c
	}
}

// hostileSignals are the signals a blocking fake catches and ignores.
var hostileSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

// fakeRun is one recorded run of the fake.
type fakeRun struct {
	Scenario string
	Args     []string
	Env      []string
}

// fakeBinary is the test binary's path, for Config.FFprobe and FFmpeg.
func fakeBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

// fakeConfig is a Config whose ffprobe and ffmpeg are the fake running
// scenario, recording each run to a file it answers. Its scratch has
// in, out and tmp.
func fakeConfig(t *testing.T, scenario string) (Config, string) {
	t.Helper()
	record := filepath.Join(t.TempDir(), "runs.jsonl")
	cfg := Config{
		FFmpeg:   fakeBinary(t),
		FFprobe:  fakeBinary(t),
		Scratch:  t.TempDir(),
		Logf:     t.Logf,
		extraEnv: []string{fakeEnv + "=" + scenario, fakeRecordEnv + "=" + record},
	}
	if err := prepareScratch(cfg.Scratch); err != nil {
		t.Fatal(err)
	}
	return cfg.withDefaults(), record
}

// fakeRuns reads the runs recorded in path; none when it does not exist.
func fakeRuns(t *testing.T, path string) []fakeRun {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var runs []fakeRun
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r fakeRun
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("record %q: %v", line, err)
		}
		runs = append(runs, r)
	}
	return runs
}
