package main_test

// scripts/hosts-used-scan-aws.sh, the hostname history's AWS adapter
// (nearest-region never-reuse plan Task 11), run against a fake `aws`: this
// test binary, re-executed under the name aws (TestMain). The fake pages S3
// listings two keys at a time and runs an SSM command's script with sh
// against a local directory, keeping at most SSM's 24,000 characters of its
// output. The happy path goes through the real verbs: `console hosts-used
// roster`, the scan, then `console hosts-used activate`.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	boxlayout "github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/provision"
)

const scanScript = "../../scripts/hosts-used-scan-aws.sh"

// fakeAWSConfig is the fake's world, in config.json under FAKE_AWS_DIR.
type fakeAWSConfig struct {
	Buckets   map[string]fakeBucket   `json:"buckets"`
	Instances map[string]fakeInstance `json:"instances"`
}

type fakeBucket struct {
	Keys     []string `json:"keys"`
	Fail     string   `json:"fail"`      // every call fails with this
	FailPage int      `json:"fail_page"` // the call for this page (1-based) fails
	// Malformed answers a page that is no listing: one of the keys of
	// malformedPages.
	Malformed string `json:"malformed"`
}

type fakeInstance struct {
	SendFail string `json:"send_fail"` // send-command fails with this
	Truncate int    `json:"truncate"`  // keep only this many characters of output
	GrowDir  string `json:"grow_dir"`  // send-commands add a file here: every one...
	GrowAt   int    `json:"grow_at"`   // ...or only this instance's nth
	// Break replaces one tool the box's script runs with one that fails
	// after writing part of its output.
	Break string `json:"break"`
	// Lose runs this instance's nth command but loses its result, which
	// reads as TimedOut with no output.
	Lose int `json:"lose"`
}

// fakeAWS is the fake aws CLI. It logs every call's arguments, one JSON
// array per line, to calls.jsonl, and refuses any operation the scan has no
// business making.
func fakeAWS(args []string) int {
	dir := os.Getenv("FAKE_AWS_DIR")
	if f, err := os.OpenFile(filepath.Join(dir, "calls.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		b, _ := json.Marshal(args)
		f.Write(append(b, '\n'))
		f.Close()
	}
	var cfg fakeAWSConfig
	if b, err := os.ReadFile(filepath.Join(dir, "config.json")); err != nil || json.Unmarshal(b, &cfg) != nil {
		fmt.Fprintln(os.Stderr, "fake aws: no config")
		return 99
	}
	opts, words := map[string]string{}, []string{}
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--no-paginate":
		case strings.HasPrefix(args[i], "--") && i+1 < len(args):
			opts[args[i]] = args[i+1]
			i++
		default:
			words = append(words, args[i])
		}
	}
	op := strings.Join(words, " ")
	switch op {
	case "s3api list-objects-v2":
		return fakeListObjects(cfg, opts)
	case "ssm send-command":
		return fakeSendCommand(dir, cfg, opts)
	case "ssm get-command-invocation":
		return fakeGetInvocation(dir, opts)
	}
	fmt.Fprintf(os.Stderr, "fake aws: unexpected call %q\n", op)
	return 99
}

func fakeListObjects(cfg fakeAWSConfig, opts map[string]string) int {
	b, ok := cfg.Buckets[opts["--bucket"]]
	if !ok {
		fmt.Fprintln(os.Stderr, "An error occurred (NoSuchBucket) when calling the ListObjectsV2 operation: The specified bucket does not exist")
		return 254
	}
	start := 0
	if tok := opts["--continuation-token"]; tok != "" {
		start, _ = strconv.Atoi(strings.TrimPrefix(tok, "tok-"))
	}
	if b.Fail != "" || (b.FailPage > 0 && start/2+1 == b.FailPage) {
		fmt.Fprintf(os.Stderr, "An error occurred (AccessDenied) when calling the ListObjectsV2 operation: %s\n", b.Fail)
		return 254
	}
	if page, ok := malformedPages[b.Malformed]; ok {
		fmt.Println(page)
		return 0
	}
	var keys []string
	for _, k := range b.Keys {
		if strings.HasPrefix(k, opts["--prefix"]) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	end := min(start+2, len(keys))
	resp := map[string]any{"IsTruncated": end < len(keys), "KeyCount": end - start}
	if end > start {
		var contents []map[string]string
		for _, k := range keys[start:end] {
			contents = append(contents, map[string]string{"Key": k})
		}
		resp["Contents"] = contents
	}
	if end < len(keys) {
		resp["NextContinuationToken"] = "tok-" + strconv.Itoa(end)
	}
	json.NewEncoder(os.Stdout).Encode(resp)
	return 0
}

// malformedPages are list-objects-v2 replies that are no listing.
var malformedPages = map[string]string{
	"nokey":               `{"IsTruncated":false,"KeyCount":1,"Contents":[{"Size":1}]}`,
	"key-number":          `{"IsTruncated":false,"KeyCount":1,"Contents":[{"Key":5}]}`,
	"empty":               `{}`,
	"outside":             `{"IsTruncated":false,"KeyCount":1,"Contents":[{"Key":"elsewhere/a.example.com/x"}]}`,
	"contents-false":      `{"IsTruncated":false,"KeyCount":0,"Contents":false}`,
	"contents-null":       `{"IsTruncated":false,"KeyCount":0,"Contents":null}`,
	"two-objects":         "{\"IsTruncated\":true,\"KeyCount\":0,\"NextContinuationToken\":\"t\"}\n{\"IsTruncated\":false,\"KeyCount\":0}",
	"truncated-no-token":  `{"IsTruncated":true,"KeyCount":0}`,
	"token-not-truncated": `{"IsTruncated":false,"KeyCount":0,"NextContinuationToken":"t"}`,
	"array":               `[{"IsTruncated":false,"KeyCount":0}]`,
}

func fakeSendCommand(dir string, cfg fakeAWSConfig, opts map[string]string) int {
	inst, ok := cfg.Instances[opts["--instance-ids"]]
	if !ok || inst.SendFail != "" {
		fmt.Fprintf(os.Stderr, "An error occurred (InvalidInstanceId) when calling the SendCommand operation: %s\n", inst.SendFail)
		return 254
	}
	var params struct {
		Commands []string `json:"commands"`
	}
	if err := json.Unmarshal([]byte(opts["--parameters"]), &params); err != nil || len(params.Commands) != 1 {
		fmt.Fprintln(os.Stderr, "fake aws: bad --parameters")
		return 99
	}
	n := fakeCounter(dir, "commands")
	mine := fakeCounter(dir, "commands-"+opts["--instance-ids"])
	if inst.GrowDir != "" && (inst.GrowAt == 0 || mine == inst.GrowAt) {
		os.WriteFile(filepath.Join(inst.GrowDir, fmt.Sprintf("grow-%d.example.com.db", n)), nil, 0o600)
	}
	var stdout, stderr strings.Builder
	cmd := exec.Command("sh", "-c", params.Commands[0])
	if inst.Break != "" {
		shims := filepath.Join(dir, "shims-"+inst.Break)
		os.MkdirAll(shims, 0o755)
		os.WriteFile(filepath.Join(shims, inst.Break), []byte("#!/bin/sh\nhead -c 7\nexit 1\n"), 0o755)
		cmd.Env = append(os.Environ(), "PATH="+shims+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code, status := 0, "Success"
	if err := cmd.Run(); err != nil {
		code, status = 1, "Failed"
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
	}
	out := stdout.String()
	if inst.Lose == mine {
		code, status, out = 1, "TimedOut", ""
	}
	limit := 24000
	if inst.Truncate > 0 {
		limit = inst.Truncate
	}
	if len(out) > limit {
		out = out[:limit]
	}
	id := fmt.Sprintf("cmd-%d", n)
	b, _ := json.Marshal(map[string]any{"Status": status, "ResponseCode": code, "StandardOutputContent": out, "StandardErrorContent": stderr.String()})
	os.WriteFile(filepath.Join(dir, id+".json"), b, 0o600)
	fmt.Println(id)
	return 0
}

// fakeGetInvocation answers InvocationDoesNotExist on its first call for a
// command, as SSM does straight after send-command, then the result.
func fakeGetInvocation(dir string, opts map[string]string) int {
	id := opts["--command-id"]
	seen := filepath.Join(dir, id+".seen")
	if _, err := os.Stat(seen); err != nil {
		os.WriteFile(seen, nil, 0o600)
		fmt.Fprintln(os.Stderr, "An error occurred (InvocationDoesNotExist) when calling the GetCommandInvocation operation: ")
		return 254
	}
	b, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "An error occurred (InvalidCommandId) when calling the GetCommandInvocation operation: ")
		return 254
	}
	os.Stdout.Write(b)
	return 0
}

func fakeCounter(dir, name string) int {
	p := filepath.Join(dir, name)
	b, _ := os.ReadFile(p)
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	n++
	os.WriteFile(p, []byte(strconv.Itoa(n)), 0o600)
	return n
}

// scanWorld is one test's fake AWS, its PATH and its scratch.
type scanWorld struct {
	t           *testing.T
	dir, fake   string
	run         string // the boxes' scratch directory, standing in for /run
	env         []string
	coordsPath  string
	cfg         fakeAWSConfig
	coordinates map[string]map[string]string
}

func newScanWorld(t *testing.T) *scanWorld {
	t.Helper()
	for _, tool := range []string{"jq", "sh", "find", "gzip", "base64", "sha256sum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	w := &scanWorld{t: t, dir: dir, fake: filepath.Join(dir, "fake"), run: filepath.Join(dir, "run"),
		cfg:         fakeAWSConfig{Buckets: map[string]fakeBucket{}, Instances: map[string]fakeInstance{}},
		coordinates: map[string]map[string]string{}}
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{bin, w.fake, w.run} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(exe, filepath.Join(bin, "aws")); err != nil {
		t.Fatal(err)
	}
	w.coordsPath = filepath.Join(dir, "coords.json")
	w.env = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "FAKE_AWS_DIR=" + w.fake,
		"HOSTS_SCAN_POLL=0", "HOSTS_SCAN_WAIT=30", "HOSTS_SCAN_RUNDIR=" + w.run, "HOSTS_SCAN_EXPIRE=60", "TMPDIR=" + dir}
	return w
}

// box makes a data directory holding paths (a trailing "/" is a directory)
// behind instance inst, with the box's coordinates.
func (w *scanWorld) box(target, inst string, paths ...string) string {
	w.t.Helper()
	d := filepath.Join(w.dir, "data-"+inst)
	if err := os.MkdirAll(d, 0o755); err != nil {
		w.t.Fatal(err)
	}
	for _, p := range paths {
		full := filepath.Join(d, p)
		if strings.HasSuffix(p, "/") {
			os.MkdirAll(full, 0o755)
			continue
		}
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte("x"), 0o600); err != nil {
			w.t.Fatal(err)
		}
	}
	w.cfg.Instances[inst] = fakeInstance{}
	w.coordinates[target] = map[string]string{"instance": inst, "region": "eu-west-1", "data_dir": d}
	return d
}

func (w *scanWorld) bucket(target, prefix string, keys ...string) {
	name := strings.TrimPrefix(target, "bucket:")
	w.cfg.Buckets[name] = fakeBucket{Keys: keys}
	w.coordinates[target] = map[string]string{"prefix": prefix, "region": "eu-west-1"}
}

// scan writes the fake's config and the coords, runs the script and
// returns its output lines, its stderr and its exit code.
func (w *scanWorld) scan(rosterPath string, extraEnv ...string) ([]provision.TargetListing, string, int) {
	w.t.Helper()
	writeJSON(w.t, filepath.Join(w.fake, "config.json"), w.cfg)
	writeJSON(w.t, w.coordsPath, w.coordinates)
	out := filepath.Join(w.dir, "scan.jsonl")
	os.Remove(out)
	cmd := exec.Command(scanScript, "--profile", "scan-test", "--targets", w.coordsPath, rosterPath, out)
	cmd.Env = append(append(os.Environ(), w.env...), extraEnv...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		w.t.Fatalf("run the scan: %v", err)
	}
	f, err := os.Open(out)
	if err != nil {
		w.t.Fatalf("no scan output (exit %d): %v\n%s", code, err, stderr.String())
	}
	defer f.Close()
	// Every line is one JSON object, as activate's reader (readListings)
	// decodes them: strictly, with no unknown fields.
	var got []provision.TargetListing
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<24)
	for sc.Scan() {
		dec := json.NewDecoder(strings.NewReader(sc.Text()))
		dec.DisallowUnknownFields()
		var l provision.TargetListing
		if err := dec.Decode(&l); err != nil {
			w.t.Fatalf("line %q: %v", sc.Text(), err)
		}
		got = append(got, l)
	}
	return got, stderr.String(), code
}

// calls is every aws invocation the fake saw.
func (w *scanWorld) calls() [][]string {
	w.t.Helper()
	b, _ := os.ReadFile(filepath.Join(w.fake, "calls.jsonl"))
	var out [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if line == "" {
			continue
		}
		var args []string
		if err := json.Unmarshal([]byte(line), &args); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, args)
	}
	return out
}

// leftovers is every scratch listing still on the boxes' scratch directory.
func (w *scanWorld) leftovers() []string {
	w.t.Helper()
	ents, err := os.ReadDir(w.run)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func byTarget(ls []provision.TargetListing) map[string]provision.TargetListing {
	out := map[string]provision.TargetListing{}
	for _, l := range ls {
		out[l.Kind+":"+l.Target] = l
	}
	return out
}

// TestHostsUsedScanAWSActivates: a roster taken by the real console, scanned
// through paged S3 listings and paged SSM output, is accepted by the real
// activate, which marks every hostname the listings name. Every aws call
// names the profile, and is a listing, a send-command or a read of its
// result. Before that, a scan with a failed target is refused by activate.
func TestHostsUsedScanAWSActivates(t *testing.T) {
	bin := buildConsole(t)
	w := newScanWorld(t)
	deploy := filepath.Join(w.dir, "deploy")
	for box, edges := range map[string]string{
		"b1": `{"v":1,"box":"b1","eip":"192.0.2.1","region":"eu-west-1","placement":"","data_bucket":"data-ie","hosts":{}}`,
		"b2": `{"v":1,"box":"b2","eip":"192.0.2.2","region":"eu-west-2","placement":"uk","data_bucket":"data-uk","hosts":{}}`,
	} {
		p := filepath.Join(deploy, "control", "edges", box+".json")
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(edges), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(w.dir, "console"), 0o755)
	run := runner(t, bin, "CARLOS_DEPLOYMENT_DIR="+deploy, "CONSOLE_DB="+filepath.Join(w.dir, "console", "console.db"),
		"CARLOS_REGISTRY="+filepath.Join(w.dir, "registry.db"))
	rosterPath := filepath.Join(w.dir, "roster.json")
	if out, err := run("hosts-used", "roster", "-o", rosterPath); err != nil {
		t.Fatalf("roster: %v\n%s", err, out)
	}

	// Seven keys under the three roots, two keys a page: several pages per
	// prefix. other/ is outside them and never listed.
	ieKeys := []string{
		"instances/shop.example.com/db/000001", "instances/shop.example.com/generation", "instances/blog.example.org/db/1",
		"moves/moved.example.net/stage", "moves/@lanes/lane-1", "moves/@offline/off.example.com/x",
		"seeds/seed.example.com/snap",
	}
	w.bucket("bucket:data-ie", "instances", append(slices.Clone(ieKeys), "other/not-a-root")...)
	// An empty prefix: replicas at the top level, the whole bucket listed.
	ukKeys := []string{"uk.example.com/db/1", "moves/uk-moved.example.com/x", "seeds/uk-seed.example.com/y"}
	w.bucket("bucket:data-uk", "", ukKeys...)
	var filler []string
	for i := range 40 {
		filler = append(filler, fmt.Sprintf("static/asset-%02d.css", i))
	}
	w.box("box:b1", "i-0b1", append([]string{
		"shop.example.com.db", "shop.example.com.db-wal", "registry.db",
		"instances/blog.example.org/app.db", ".offline-moves/moved.example.net/x", "deep/a/b/c/too-deep.example.com.db",
	}, filler...)...)
	w.box("box:b2", "i-0b2", "uk.example.com.db")

	// A failed target: the scan says so, and activate refuses the listing.
	w.cfg.Buckets["data-ie"] = fakeBucket{Keys: w.cfg.Buckets["data-ie"].Keys, Fail: "Access Denied"}
	if _, stderr, code := w.scan(rosterPath); code != 1 || !strings.Contains(stderr, "FAIL bucket:data-ie") {
		t.Fatalf("scan with a denied bucket: exit %d\n%s", code, stderr)
	}
	listings := filepath.Join(w.dir, "scan.jsonl")
	if out, err := run("hosts-used", "activate", "-roster", rosterPath, "-listings", listings); err == nil ||
		!strings.Contains(out, "The listing of bucket:data-ie failed.") {
		t.Fatalf("activate took a failed listing: %v\n%s", err, out)
	}
	w.cfg.Buckets["data-ie"] = fakeBucket{Keys: w.cfg.Buckets["data-ie"].Keys}
	os.Remove(filepath.Join(w.fake, "calls.jsonl"))

	// 64 characters a page: the box listings take several SSM pages.
	got, stderr, code := w.scan(rosterPath, "HOSTS_SCAN_PAGE=64")
	if code != 0 {
		t.Fatalf("scan exit %d\n%s", code, stderr)
	}
	ls := byTarget(got)
	if len(got) != 4 || len(ls) != 4 {
		t.Fatalf("want one line for each of 4 targets, got %+v", got)
	}
	for k, l := range ls {
		if !l.OK || l.Error != "" {
			t.Fatalf("%s: %+v", k, l)
		}
	}
	sort.Strings(ieKeys)
	if ie := ls["bucket:data-ie"]; !slices.Equal(ie.Entries, ieKeys) || ie.Prefix != "instances" {
		t.Errorf("data-ie = %q prefix %q, want %q", ie.Entries, ie.Prefix, ieKeys)
	}
	sort.Strings(ukKeys)
	if uk := ls["bucket:data-uk"]; !slices.Equal(uk.Entries, ukKeys) || uk.Prefix != "" {
		t.Errorf("data-uk = %q prefix %q, want %q", uk.Entries, uk.Prefix, ukKeys)
	}
	b1 := ls["box:b1"].Entries
	for _, want := range []string{"shop.example.com.db", "instances", "instances/blog.example.org", "instances/blog.example.org/app.db",
		".offline-moves/moved.example.net/x", "deep/a/b", "static/asset-39.css"} {
		if !slices.Contains(b1, want) {
			t.Errorf("box b1 is missing %q: %q", want, b1)
		}
	}
	for _, e := range b1 {
		if strings.HasPrefix(e, "/") || strings.HasPrefix(e, "./") || e == "." || strings.Count(e, "/") > 2 {
			t.Errorf("box b1 entry %q is not relative to depth 3", e)
		}
	}
	hosts, unmapped := boxlayout.HostsFromBoxListing(b1)
	if len(unmapped) != 0 || !slices.Contains(hosts, "shop.example.com") || !slices.Contains(hosts, "blog.example.org") {
		t.Errorf("box b1 maps to %q, unmapped %q", hosts, unmapped)
	}

	// Pagination happened on both sides.
	lists, sends := 0, 0
	for _, c := range w.calls() {
		if len(c) < 2 || c[0] != "--profile" || c[1] != "scan-test" {
			t.Errorf("a call without the profile first: %q", c)
		}
		switch op := strings.Join(c[2:min(4, len(c))], " "); op {
		case "s3api list-objects-v2":
			lists++
		case "ssm send-command":
			sends++
		case "ssm get-command-invocation":
		default:
			t.Errorf("an unexpected aws call: %q", c)
		}
	}
	if lists < 7 || sends < 4 {
		t.Errorf("%d listings and %d commands: the scan did not page", lists, sends)
	}

	// The real activate accepts the scan and marks what it names.
	out, err := run("hosts-used", "activate", "-roster", rosterPath, "-listings", listings)
	if err != nil || !strings.Contains(out, "the hostname history is complete") {
		t.Fatalf("activate: %v\n%s", err, out)
	}
	for _, h := range []string{"shop.example.com", "blog.example.org", "moved.example.net", "off.example.com", "seed.example.com",
		"uk.example.com", "uk-moved.example.com", "uk-seed.example.com"} {
		if _, err := os.Stat(filepath.Join(deploy, "control", "hosts-used", h+".json")); err != nil {
			t.Errorf("%s is not marked: %v", h, err)
		}
	}
}

// TestHostsUsedScanAWSFailsATargetClosed: each failure gives its target one
// ok:false line with the reason and no entries, the other targets are still
// scanned, and the scan exits 1. A box that changes between SSM commands is
// still listed in full, from the one snapshot its first command took
// (#444). No snapshot is left on any box, whatever failed.
func TestHostsUsedScanAWSFailsATargetClosed(t *testing.T) {
	w := newScanWorld(t)
	w.bucket("bucket:ok", "instances", "instances/a.example.com/x", "moves/b.example.com/y", "seeds/c.example.com/z")
	w.bucket("bucket:denied", "instances", "instances/a.example.com/x")
	w.cfg.Buckets["denied"] = fakeBucket{Fail: "Access Denied"}
	w.bucket("bucket:page2", "instances", "instances/a.example.com/1", "instances/a.example.com/2", "instances/a.example.com/3")
	w.cfg.Buckets["page2"] = fakeBucket{Keys: w.cfg.Buckets["page2"].Keys, FailPage: 2}
	w.cfg.Buckets["noprefix"] = fakeBucket{}
	w.coordinates["bucket:noprefix"] = map[string]string{"region": "eu-west-1"}
	w.box("box:okbox", "i-0a0", "shop.example.com.db")
	w.box("box:unsent", "i-0a1", "shop.example.com.db")
	w.cfg.Instances["i-0a1"] = fakeInstance{SendFail: "Instances not in a valid state for account"}
	w.box("box:nodir", "i-0a2")
	w.coordinates["box:nodir"]["data_dir"] = filepath.Join(w.dir, "no-such-dir")
	w.box("box:cut", "i-0a3", "shop.example.com.db")
	w.cfg.Instances["i-0a3"] = fakeInstance{Truncate: 110}
	d := w.box("box:grows", "i-0a4", "shop.example.com.db")
	w.cfg.Instances["i-0a4"] = fakeInstance{GrowDir: d}
	d = w.box("box:grows-once", "i-0a5", "shop.example.com.db")
	w.cfg.Instances["i-0a5"] = fakeInstance{GrowDir: d, GrowAt: 2}
	w.coordinates["box:badinst"] = map[string]string{"instance": "i-0a6; rm -rf /", "region": "eu-west-1"}
	var malformed []string
	for m := range malformedPages {
		w.bucket("bucket:malformed-"+m, "instances")
		w.cfg.Buckets["malformed-"+m] = fakeBucket{Malformed: m}
		malformed = append(malformed, "bucket:malformed-"+m)
	}
	for i, tool := range []string{"gzip", "sha256sum", "wc", "find"} {
		inst := fmt.Sprintf("i-0b%d", i)
		w.box("box:broken-"+tool, inst, "shop.example.com.db")
		w.cfg.Instances[inst] = fakeInstance{Break: tool}
	}

	roster := map[string]any{"targets": []string{"bucket:ok", "bucket:denied", "bucket:page2", "bucket:noprefix", "bucket:nocoords",
		"box:okbox", "box:unsent", "box:nodir", "box:cut", "box:grows", "box:grows-once", "box:badinst", "box:nocoords", "pool:p1",
		"box:broken-gzip", "box:broken-sha256sum", "box:broken-wc", "box:broken-find"}}
	roster["targets"] = append(roster["targets"].([]string), malformed...)
	rosterPath := filepath.Join(w.dir, "roster.json")
	writeJSON(t, rosterPath, roster)
	got, stderr, code := w.scan(rosterPath, "HOSTS_SCAN_PAGE=40")
	if code != 1 {
		t.Fatalf("scan exit %d, want 1\n%s", code, stderr)
	}
	ls := byTarget(got)
	if want := 18 + len(malformedPages); len(got) != want || len(ls) != want {
		t.Fatalf("want one line for each of %d targets, got %d: %+v", want, len(got), got)
	}
	expect := func(target, want string) {
		t.Helper()
		l, ok := ls[target]
		switch {
		case !ok:
			t.Errorf("%s: no line", target)
		case want == "" && (!l.OK || l.Error != "" || len(l.Entries) == 0):
			t.Errorf("%s: want ok with entries, got %+v", target, l)
		case want != "" && (l.OK || !strings.Contains(l.Error, want) || len(l.Entries) != 0):
			t.Errorf("%s: want ok:false with %q and no entries, got %+v", target, want, l)
		}
	}
	for target, want := range map[string]string{
		"bucket:ok":            "",
		"box:okbox":            "",
		"box:grows-once":       "",
		"box:grows":            "",
		"bucket:denied":        "AccessDenied",
		"bucket:page2":         "AccessDenied",
		"bucket:noprefix":      "no prefix for bucket:noprefix",
		"bucket:nocoords":      "no prefix for bucket:nocoords",
		"box:unsent":           "InvalidInstanceId",
		"box:nodir":            "Failed (exit 3)",
		"box:cut":              "cut short",
		"box:badinst":          "is not an instance id",
		"box:nocoords":         "no instance for box:nocoords",
		"pool:p1":              "does not know this kind of target",
		"box:broken-gzip":      "does not decode",
		"box:broken-sha256sum": "Failed (exit 6)",
		"box:broken-wc":        "Failed (exit 6)",
		"box:broken-find":      "Failed (exit 4)",
	} {
		expect(target, want)
	}
	for m := range malformedPages {
		expect("bucket:malformed-"+m, "not a well-formed listing")
	}
	for _, c := range w.calls() {
		if slices.Contains(c, "i-0a6; rm -rf /") {
			t.Errorf("a bad instance id reached aws: %q", c)
		}
	}
	if left := w.leftovers(); len(left) != 0 {
		t.Errorf("scratch listings left on the boxes: %q", left)
	}
}

// TestHostsUsedScanAWSPagesOneSnapshot (#444): on a busy box, files come
// and go between SSM commands (SQLite -wal and -shm files on annie-welding),
// so a listing re-taken for every page never matched itself across about
// 23 pages and the box could not be scanned. Now the box runs find once
// into a scratch file, and every page is cut from that file: the listing
// is ok, and it is the directory as that one find saw it. The scratch file
// is removed afterwards, also when a page fails.
func TestHostsUsedScanAWSPagesOneSnapshot(t *testing.T) {
	w := newScanWorld(t)
	var paths []string
	for i := range 40 {
		paths = append(paths, fmt.Sprintf("app-%02d.example.com.db", i))
	}
	d := w.box("box:busy", "i-0c1", paths...)
	w.cfg.Instances["i-0c1"] = fakeInstance{GrowDir: d} // a new file before every command
	w.box("box:cut", "i-0c2", paths...)
	w.cfg.Instances["i-0c2"] = fakeInstance{Truncate: 110}
	rosterPath := filepath.Join(w.dir, "roster.json")
	writeJSON(t, rosterPath, map[string]any{"targets": []string{"box:busy", "box:cut"}})
	got, stderr, code := w.scan(rosterPath, "HOSTS_SCAN_PAGE=64")
	if code != 1 {
		t.Fatalf("scan exit %d, want 1 for box:cut alone\n%s", code, stderr)
	}
	ls := byTarget(got)
	busy := ls["box:busy"]
	if !busy.OK || busy.Error != "" {
		t.Fatalf("box:busy: %+v\n%s", busy, stderr)
	}
	for _, p := range paths {
		if !slices.Contains(busy.Entries, p) {
			t.Errorf("box:busy is missing %q", p)
		}
	}
	grown := 0
	for _, e := range busy.Entries {
		if strings.HasPrefix(e, "grow-") {
			grown++
		}
	}
	sends := 0
	for _, c := range w.calls() {
		if slices.Contains(c, "send-command") && slices.Contains(c, "i-0c1") {
			sends++
		}
	}
	// The first command's file is in the snapshot; the ones made before
	// every later page are not.
	if grown != 1 || sends < 4 {
		t.Errorf("box:busy has %d grown files over %d commands, want exactly the 1 its snapshot saw over several pages", grown, sends)
	}
	if cut := ls["box:cut"]; cut.OK || !strings.Contains(cut.Error, "cut short") {
		t.Errorf("box:cut: %+v, want ok:false, cut short", cut)
	}
	if left := w.leftovers(); len(left) != 0 {
		t.Errorf("scratch listings left on the boxes: %q", left)
	}
}

// TestHostsUsedScanAWSExpiresALostSnapshot (#444, Astra round 1 P2): when
// the first command's result is lost, the scan never learns the scratch
// file's name and cannot remove it, so the box removes that exact path
// itself once HOSTS_SCAN_EXPIRE runs out. The target fails.
func TestHostsUsedScanAWSExpiresALostSnapshot(t *testing.T) {
	w := newScanWorld(t)
	w.box("box:lost", "i-0d1", "shop.example.com.db")
	w.cfg.Instances["i-0d1"] = fakeInstance{Lose: 1}
	rosterPath := filepath.Join(w.dir, "roster.json")
	writeJSON(t, rosterPath, map[string]any{"targets": []string{"box:lost"}})
	got, stderr, code := w.scan(rosterPath, "HOSTS_SCAN_EXPIRE=5")
	if l := byTarget(got)["box:lost"]; code != 1 || l.OK || !strings.Contains(l.Error, "TimedOut") {
		t.Fatalf("box:lost: exit %d, %+v\n%s", code, l, stderr)
	}
	if left := w.leftovers(); len(left) != 1 {
		t.Fatalf("want the lost snapshot still on the box before it expires, got %q", left)
	}
	deadline := time.Now().Add(30 * time.Second)
	for len(w.leftovers()) != 0 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
	}
	if left := w.leftovers(); len(left) != 0 {
		t.Errorf("the lost snapshot did not expire: %q", left)
	}
}

// TestHostsUsedScanAWSPrefixInPlainFormOnly (Paul's cut on discussion 438):
// a bucket's prefix is taken only in plain form, segments of
// [A-Za-z0-9._-]+ joined by single slashes, none of them "." or "..", or
// "" (replicas at the top level). A prefix whose first segment is moves or
// seeds is refused too: the bucket mapper reads those roots first, so a
// replica under them would be taken for move or seed data of another host
// (Astra round 3). Any such prefix stops the whole run before any AWS call,
// with exit 2 and no output. A plain prefix is listed as written.
func TestHostsUsedScanAWSPrefixInPlainFormOnly(t *testing.T) {
	keys := []string{"top.example.com/db/1", "moves/m.example.com/x", "a/b.c-d_e/i.example.com/y", "instances/j.example.com/z"}
	refusals := map[string]string{"moves": "moves or seeds", "moves/x": "moves or seeds", "seeds/x": "moves or seeds"}
	for _, bad := range []string{"/instances", "instances/", "///", " //instances// ", "a//b", "a/./b", "./a", "a/..", "..", ".",
		"snapshots/../instances", " instances", "inst ances", "instances\t", "\u00edinstances", "a\nb", "a/b/"} {
		refusals[bad] = "plain form"
	}
	for bad, why := range refusals {
		w := newScanWorld(t)
		w.bucket("bucket:good", "instances", keys...)
		w.bucket("bucket:bad", bad, keys...)
		rosterPath := filepath.Join(w.dir, "roster.json")
		writeJSON(t, rosterPath, map[string]any{"targets": []string{"bucket:good", "bucket:bad"}})
		writeJSON(t, filepath.Join(w.fake, "config.json"), w.cfg)
		writeJSON(t, w.coordsPath, w.coordinates)
		out := filepath.Join(w.dir, "scan.jsonl")
		cmd := exec.Command(scanScript, "--profile", "scan-test", "--targets", w.coordsPath, rosterPath, out)
		cmd.Env = append(os.Environ(), w.env...)
		b, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 2 || !strings.Contains(string(b), "bucket:bad") || !strings.Contains(string(b), why) {
			t.Errorf("prefix %q: %v, want exit 2 naming bucket:bad and %q\n%s", bad, err, why, b)
		}
		if _, err := os.Stat(out); err == nil {
			t.Errorf("prefix %q: an output file was written", bad)
		}
		if calls := w.calls(); len(calls) != 0 {
			t.Errorf("prefix %q: %d aws calls before the refusal", bad, len(calls))
		}
	}
	w := newScanWorld(t)
	w.bucket("bucket:top", "", keys...)
	w.bucket("bucket:one", "instances", keys...)
	w.bucket("bucket:two", "a/b.c-d_e", keys...)
	w.bucket("bucket:movesish", "moves-archive", keys...)
	rosterPath := filepath.Join(w.dir, "roster.json")
	writeJSON(t, rosterPath, map[string]any{"targets": []string{"bucket:top", "bucket:one", "bucket:two", "bucket:movesish"}})
	got, stderr, code := w.scan(rosterPath)
	if code != 0 {
		t.Fatalf("plain prefixes: exit %d\n%s", code, stderr)
	}
	ls := byTarget(got)
	if l := ls["bucket:top"]; l.Prefix != "" || !slices.Equal(l.Entries, slices.Sorted(slices.Values(keys))) {
		t.Errorf("prefix \"\" = %+v, want the whole bucket", l)
	}
	if l := ls["bucket:one"]; l.Prefix != "instances" || !slices.Equal(l.Entries, []string{"instances/j.example.com/z", "moves/m.example.com/x"}) {
		t.Errorf("prefix instances = %+v", l)
	}
	if l := ls["bucket:movesish"]; !l.OK || l.Prefix != "moves-archive" {
		t.Errorf("prefix moves-archive = %+v, want it listed", l)
	}
	if l := ls["bucket:two"]; l.Prefix != "a/b.c-d_e" || !slices.Equal(l.Entries, []string{"a/b.c-d_e/i.example.com/y", "moves/m.example.com/x"}) {
		t.Errorf("prefix a/b.c-d_e = %+v", l)
	}
}

// TestHostsUsedScanAWSNeverPublishesAShortFile: when the output cannot be
// written in full, the scan exits 2 and the earlier output file is left as
// it was. Many targets with no coordinates fill the output past a
// one-block file size limit with no other file written.
func TestHostsUsedScanAWSNeverPublishesAShortFile(t *testing.T) {
	w := newScanWorld(t)
	var targets []string
	for i := range 30 {
		targets = append(targets, fmt.Sprintf("box:a-box-with-a-long-name-and-no-coordinates-%02d", i))
	}
	rosterPath := filepath.Join(w.dir, "roster.json")
	writeJSON(t, rosterPath, map[string]any{"targets": targets})
	writeJSON(t, filepath.Join(w.fake, "config.json"), w.cfg)
	writeJSON(t, w.coordsPath, w.coordinates)
	out := filepath.Join(w.dir, "scan.jsonl")
	if err := os.WriteFile(out, []byte("earlier\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// SIGXFSZ ignored, so a write past the limit fails with EFBIG instead.
	cmd := exec.Command("bash", "-c", `trap '' XFSZ; ulimit -f 1; exec "$0" "$@"`, scanScript,
		"--profile", "scan-test", "--targets", w.coordsPath, rosterPath, out)
	cmd.Env = append(os.Environ(), w.env...)
	b, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 2 || !strings.Contains(string(b), "could not write") {
		t.Fatalf("scan = %v, want exit 2 on a failed write\n%s", err, b)
	}
	if body, _ := os.ReadFile(out); string(body) != "earlier\n" {
		t.Errorf("the output file changed: %q", body)
	}
}
