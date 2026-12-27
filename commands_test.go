package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/version"
)

// TestCommandTreeIsValid is spec A8: Validate runs here, never at init
// or dispatch.
func TestCommandTreeIsValid(t *testing.T) {
	for _, err := range clireg.Validate(commandRoot()) {
		t.Error(err)
	}
}

// TestFailedAsIsKeepsItsWords: an error from carlos media or store
// uploads, which carries its own words, prints as it is (no "carlos
// <words>:" before it) and exits 1; exitCode's error prints nothing and
// keeps its code.
func TestFailedAsIsKeepsItsWords(t *testing.T) {
	var buf bytes.Buffer
	out, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(out)
		log.SetFlags(flags)
		failed.path, failed.err = nil, nil
	})
	path := []string{"store", "uploads", "enable"}
	for _, c := range []struct {
		err  error
		code int
		out  string
	}{
		{errors.New("store uploads enable: no such app"), 1, "store uploads enable: no such app\n"},
		{exitCode(2), 2, ""},
		{exitCode(1), 1, ""},
	} {
		buf.Reset()
		failedAsIs(path, c.err)
		if got := exitStatus(failed.path, failed.err); got != c.code || buf.String() != c.out {
			t.Errorf("%v: exit %d, printed %q; want exit %d, %q", c.err, got, buf.String(), c.code, c.out)
		}
	}
}

// TestTopLevelWordsUnchanged pins the words main dispatched on before the
// tree (the switch's cases, the six __ words checked before it, and the
// cgroup shim's two words), written out so a word cannot appear or vanish
// without this list changing too.
func TestTopLevelWordsUnchanged(t *testing.T) {
	want := []string{
		// The __ plumbing words main.go checked before its switch.
		"__demo-snapshot", "__drain-call", "__ingress-drain", "__registry-child",
		"__rootfs-check-probe", "__rootfs-check-prepare",
		// cgroup.RunShimIfRequested's words.
		"__cgexec", "__cgprobe",
		// The switch.
		"help", "-h", "--help", "version", "edge", "devbox", "add", "remove",
		"route", "instances", "sidecars", "routes", "domains", "features",
		"assets", "gate", "ratelimit", "ship", "promote", "deploy", "restart",
		"db", "run", "console", "steering", "schedule", "economics", "store",
		"relay", "email", "logs", "errors", "availability", "geo", "explain",
		"analytics", "protection", "channels", "pipeline", "skills",
		"releases", "rollback", "ledger", "auth", "config", "accounts",
		"billing", "apps", "link", "links", "fleets", "services", "env", "secrets",
		"release-keygen", "proof", "ops", "system", "move", "status", "agent",
		"bootstrap", "adopt", "instance-control", "instance-exec",
		"instance-exit", "instance-stop", "instance-probe", "vet", "update",
		"canary",
		// The box-local mailer (platform mail submission, Task 3).
		"mailer",
		// A platform account's customer accounts (platform accounts slice
		// 1, Task 11).
		"platform",
		// Media conversion (plan 2, Task 10).
		"media",
		// Platform push submission: the box-local pusher (Task 1) and an
		// app's push status and pause (Task 5).
		"pusher",
		"push",
		// Public shares (#1464, plan Task 7).
		"share",
		// Instance usage (carlos usage, instance-usage branch).
		"usage",
		// The inference gateway (inference plan 3, Task 4).
		"inference",
		// App edge rules (carlos reserved, #1689 Task 7).
		"reserved",
		// A deploy followed from outside it.
		"rollout",
		// Image resizing at the edge (edge image resize plan 1, Task 14).
		"images",
		// The operator pages' reads (#2120 and #2121, slice 1).
		"operator",
	}
	var got []string
	for _, c := range commandRoot().Children {
		got = append(got, c.Name)
		got = append(got, c.Aliases...)
	}
	sort.Strings(want)
	sort.Strings(got)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("top-level words changed\n got: %v\nwant: %v", got, want)
	}
}

// inertTree copies n with every Run, Fallback and FallbackErr replaced by
// one that does nothing, so a test can ask Dispatch which path a command
// line takes without running it.
func inertTree(n *clireg.Node) *clireg.Node {
	if n == nil {
		return nil
	}
	c := *n
	if c.Run != nil {
		c.Run = func(*clireg.Invocation) error { return nil }
	}
	if c.Fallback != nil {
		c.Fallback = func(args, consumed []string) {}
	}
	if c.FallbackErr != nil {
		c.FallbackErr = func(args, consumed []string) error { return nil }
	}
	c.Children = nil
	for _, ch := range n.Children {
		c.Children = append(c.Children, inertTree(ch))
	}
	c.DefaultLeaf = inertTree(n.DefaultLeaf)
	return &c
}

// pathFor is the path Dispatch takes for args, nothing run.
func pathFor(args ...string) []*clireg.Node {
	return clireg.Dispatch(inertTree(commandRoot()), args)
}

func pathSkipsHint(path []*clireg.Node) bool {
	for _, n := range path {
		if n.NoUpdateHint {
			return true
		}
	}
	return false
}

// TestUpdateHintSkippedPerPath is spec A7: the words in the old
// noHintVerbs map, and the __ words that returned from main before the
// hint, carry NoUpdateHint on their path; member verbs do not.
func TestUpdateHintSkippedPerPath(t *testing.T) {
	for _, line := range [][]string{
		{"edge"}, {"agent"}, {"adopt"}, {"bootstrap"}, {"add"}, {"remove"},
		{"route"}, {"ops"}, {"status"}, {"vet"}, {"release-keygen"},
		{"version"}, {"version", "target"}, {"help"}, {"-h"}, {"--help"},
		{"update"}, {"system"}, {"__demo-snapshot"}, {"__registry-child"},
		{"channels", "resign"}, {"channels", "digests"},
		{"releases", "retention"}, {"releases", "authorize"},
	} {
		if !pathSkipsHint(pathFor(line...)) {
			t.Errorf("carlos %s: path has no NoUpdateHint node", strings.Join(line, " "))
		}
	}
	for _, line := range [][]string{{"ship"}, {"apps", "list"}, {"canary"}, {"channels"}, {"releases"}, {"channels", "zz"}, {"releases", "--app", "x"}} {
		if pathSkipsHint(pathFor(line...)) {
			t.Errorf("carlos %s: path skips the update hint", strings.Join(line, " "))
		}
	}
}

// TestVersionJSONHasFeatures pins `carlos version --json` (edge PPv2 spec
// §7.3): one JSON line with the build and its features, which a box armed
// for PROXY protocol reads before it activates a binary. Bare `carlos
// version`, and every other argument, still prints the build id line that
// install scripts parse, byte for byte.
func TestVersionJSONHasFeatures(t *testing.T) {
	run := func(args ...string) string {
		out := captureStdout(t)
		clireg.Dispatch(commandRoot(), append([]string{"version"}, args...))
		return out.String()
	}
	bare := "carlos " + version.Build + "\n"
	for _, args := range [][]string{nil, {"foo"}, {"-h"}, {"--json", "x"}, {"--zz"}} {
		if got := run(args...); got != bare {
			t.Errorf("carlos version %v printed %q, want %q", args, got, bare)
		}
	}
	want := `{"version":"` + version.Build + `","features":["ingress-proxy-v2","replica-generations-1","replica-generations-single-1"]}` + "\n"
	for _, flag := range []string{"--json", "-json"} {
		got := run(flag)
		if got != want {
			t.Fatalf("carlos version %s printed %q, want %q", flag, got, want)
		}
		var v struct {
			Version  string   `json:"version"`
			Features []string `json:"features"`
		}
		if err := json.Unmarshal([]byte(got), &v); err != nil || v.Version != version.Build || !slices.Contains(v.Features, version.FeatureIngressProxyV2) {
			t.Fatalf("carlos version %s: %+v %v", flag, v, err)
		}
	}
}
