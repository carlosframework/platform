package rootfsimage

import (
	"archive/tar"
	"errors"
	"reflect"
	"sort"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// treeWith is a tree holding files (path to body), every one with mode.
func treeWith(t *testing.T, files map[string]string, mode int64) *Tree {
	t.Helper()
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	es := make([]tEntry, 0, len(names))
	for _, n := range names {
		es = append(es, tEntry{name: n, typ: tar.TypeReg, mode: mode, body: files[n]})
	}
	return archTree(t, es...)
}

func TestApplyImageConfigMergesEnvAndWorkdir(t *testing.T) {
	procs := map[string]release.Process{
		"web":    {Command: []string{"bin/server"}, Env: map[string]string{"RAILS_ENV": "staging"}},
		"worker": {Command: []string{"bin/jobs"}, WorkingDir: "/jobs"},
	}
	cfg := ImageConfig{
		Env:        []string{"PATH=/usr/local/bundle/bin:/usr/bin", "RAILS_ENV=production", "NOEQUALS", "A=1", "A=2", "EMPTY="},
		WorkingDir: "/rails",
	}
	got, err := ApplyImageConfig(procs, cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]release.Process{
		"web": {Command: []string{"bin/server"}, WorkingDir: "/rails", Env: map[string]string{
			"PATH": "/usr/local/bundle/bin:/usr/bin", "RAILS_ENV": "staging", "A": "2", "EMPTY": "",
		}},
		"worker": {Command: []string{"bin/jobs"}, WorkingDir: "/jobs", Env: map[string]string{
			"PATH": "/usr/local/bundle/bin:/usr/bin", "RAILS_ENV": "production", "A": "2", "EMPTY": "",
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if procs["web"].WorkingDir != "" || len(procs["web"].Env) != 1 || procs["worker"].Env != nil {
		t.Fatalf("ApplyImageConfig changed its input: %+v", procs)
	}
	got["web"].Command[0] = "changed"
	if procs["web"].Command[0] != "bin/server" {
		t.Fatal("the result shares its command with the input")
	}
}

func TestApplyImageConfigKeepsAProcessWithoutAnyEnvEmpty(t *testing.T) {
	procs := map[string]release.Process{"web": {Command: []string{"x"}}}
	got, err := ApplyImageConfig(procs, ImageConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, procs) {
		t.Fatalf("got %+v", got)
	}
}

func TestApplyImageConfigTakesARelativeWorkdirFromTheRoot(t *testing.T) {
	procs := map[string]release.Process{"web": {Command: []string{"x"}}}
	got, err := ApplyImageConfig(procs, ImageConfig{WorkingDir: "app/./srv/"})
	if err != nil {
		t.Fatal(err)
	}
	if wd := got["web"].WorkingDir; wd != "/app/srv" {
		t.Fatalf("working dir = %q", wd)
	}
}

func TestApplyImageConfigRefusesPlatformNames(t *testing.T) {
	procs := map[string]release.Process{"web": {Command: []string{"x"}}}
	_, err := ApplyImageConfig(procs, ImageConfig{Env: []string{"PATH=/bin", "CARLOS_DB=/x"}})
	if want := (ImageEnvError{"CARLOS_DB"}); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	// A name that only contains CARLOS_ is the image's own.
	if _, err := ApplyImageConfig(procs, ImageConfig{Env: []string{"MY_CARLOS_DB=/x"}}); err != nil {
		t.Fatal(err)
	}
}

func TestImageEnvErrorAndCommandErrorSpeakTheDeck(t *testing.T) {
	if got, want := (ImageEnvError{"CARLOS_DB"}).Error(), "the image sets CARLOS_DB in its environment. names that start with CARLOS_ belong to the platform, so remove it from the image"; got != want {
		t.Errorf("%q\nwant %q", got, want)
	}
	if got, want := (CommandError{"worker", "bin/jobs"}).Error(), "the worker process runs bin/jobs, which the image does not have. commands are looked up in the process's PATH, or from its working_dir when they contain a slash"; got != want {
		t.Errorf("%q\nwant %q", got, want)
	}
}

func commandTree(t *testing.T) *Tree {
	return archTree(t,
		tEntry{name: "usr/local/bundle/bin/rails", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "rails/bin/thrust", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "rails/bin/plain", typ: tar.TypeReg, mode: 0o644, body: "x"},
		tEntry{name: "rails/bin", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "usr/bin/ruby3.3", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "usr/bin/ruby", typ: tar.TypeSymlink, link: "ruby3.3"},
		tEntry{name: "bin/sh", typ: tar.TypeSymlink, link: "/usr/bin/ruby3.3"},
		tEntry{name: "usr/bin/loop", typ: tar.TypeSymlink, link: "loop"},
		tEntry{name: "usr/bin/dir/x", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "opt/escape", typ: tar.TypeSymlink, link: "../../../../usr/bin/ruby3.3"},
	)
}

func TestResolveCommands(t *testing.T) {
	tr := commandTree(t)
	path := map[string]string{"PATH": "/usr/local/bundle/bin:/usr/bin"}
	for _, c := range []struct {
		name string
		p    release.Process
		ok   bool
	}{
		{"a PATH lookup through the config's PATH", release.Process{Command: []string{"rails", "server"}, Env: path}, true},
		{"a PATH lookup falls to the next entry", release.Process{Command: []string{"ruby3.3"}, Env: path}, true},
		{"the default PATH", release.Process{Command: []string{"sh"}}, true},
		{"relative to the working dir", release.Process{Command: []string{"./bin/thrust"}, WorkingDir: "/rails"}, true},
		{"relative without slash-dot", release.Process{Command: []string{"bin/thrust"}, WorkingDir: "/rails"}, true},
		{"relative to the root without a working dir", release.Process{Command: []string{"rails/bin/thrust"}}, true},
		{"relative to the wrong dir", release.Process{Command: []string{"bin/thrust"}}, false},
		{"an absolute path", release.Process{Command: []string{"/usr/local/bundle/bin/rails"}}, true},
		{"through a symlink", release.Process{Command: []string{"/usr/bin/ruby"}}, true},
		{"an absolute symlink target is the image's root", release.Process{Command: []string{"/bin/sh"}}, true},
		{"a relative symlink cannot climb out of the root", release.Process{Command: []string{"/opt/escape"}}, true},
		{"a file without an exec bit", release.Process{Command: []string{"/rails/bin/plain"}}, false},
		{"a file without an exec bit on PATH", release.Process{Command: []string{"plain"}, Env: map[string]string{"PATH": "/rails/bin"}}, false},
		{"a directory", release.Process{Command: []string{"/usr/bin/dir"}}, false},
		{"a symlink loop", release.Process{Command: []string{"/usr/bin/loop"}}, false},
		{"missing", release.Process{Command: []string{"bin/jobs"}}, false},
		{"not on the PATH", release.Process{Command: []string{"rails"}, Env: map[string]string{"PATH": "/usr/bin"}}, false},
		{"an empty PATH entry is the working dir", release.Process{Command: []string{"thrust"}, WorkingDir: "/rails/bin", Env: map[string]string{"PATH": ":/nowhere"}}, true},
		{"a relative PATH entry is under the working dir", release.Process{Command: []string{"thrust"}, WorkingDir: "/rails", Env: map[string]string{"PATH": "bin"}}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := ResolveCommands(tr, map[string]release.Process{"web": c.p})
			if c.ok && err != nil {
				t.Fatalf("err = %v", err)
			}
			if !c.ok {
				want := CommandError{"web", c.p.Command[0]}
				if !errors.Is(err, want) {
					t.Fatalf("err = %v, want %v", err, want)
				}
			}
		})
	}
}

func TestResolveCommandsNamesTheFirstMissInNameOrder(t *testing.T) {
	tr := commandTree(t)
	procs := map[string]release.Process{
		"web":    {Command: []string{"/usr/bin/ruby"}},
		"worker": {Command: []string{"bin/jobs"}},
		"mailer": {Command: []string{"bin/mail"}},
	}
	err := ResolveCommands(tr, procs)
	if want := (CommandError{"mailer", "bin/mail"}); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	procs["mailer"] = release.Process{Command: []string{"/usr/bin/ruby"}}
	err = ResolveCommands(tr, procs)
	if want := (CommandError{"worker", "bin/jobs"}); !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}

// Final review finding 4: a command, a PATH entry and a working directory
// resolve ".." after the symlinks before it, as execve and chdir do. With
// lib -> usr/lib and x -> lib/../bin, x/../bin/foo is usr/bin/foo; cleaned
// lexically it would be bin/foo, which the image does not have.
func TestLookupCommandResolvesDotDotAfterTheSymlink(t *testing.T) {
	tr := NewTree(t.TempDir())
	apply(t, tr, layerTar(t,
		tEntry{name: "usr/bin/foo", typ: tar.TypeReg, mode: 0o755, body: "foo"},
		tEntry{name: "usr/lib/", typ: tar.TypeDir, mode: 0o755},
		tEntry{name: "lib", typ: tar.TypeSymlink, link: "usr/lib"},
		tEntry{name: "x", typ: tar.TypeSymlink, link: "lib/../bin"},
	))
	for _, c := range []struct {
		name string
		p    release.Process
	}{
		{"in the command", release.Process{Command: []string{"/x/../bin/foo"}}},
		{"in a relative command", release.Process{Command: []string{"x/../bin/foo"}, WorkingDir: "/"}},
		{"in the working dir", release.Process{Command: []string{"bin/foo"}, WorkingDir: "/x/.."}},
		{"in a PATH entry", release.Process{Command: []string{"foo"}, Env: map[string]string{"PATH": "/x/../bin"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			final, e, ok := lookupCommand(tr, c.p, c.p.Command[0])
			if !ok || final != "usr/bin/foo" || e == nil || readAll(t, tr, e) != "foo" {
				t.Fatalf("lookupCommand = %q, %v, %v; want usr/bin/foo", final, e, ok)
			}
		})
	}
	procs, err := ApplyImageConfig(map[string]release.Process{"web": {Command: []string{"bin/foo"}}}, ImageConfig{WorkingDir: "x/../"})
	if err != nil {
		t.Fatal(err)
	}
	if wd := procs["web"].WorkingDir; wd != "/x/.." {
		t.Fatalf("working dir = %q, want /x/.. kept for the walk", wd)
	}
	if err := ResolveCommands(tr, procs); err != nil {
		t.Fatalf("ResolveCommands through the config's x/..: %v", err)
	}
}

func TestResolveCommandsFollowsASymlinkedWorkingDir(t *testing.T) {
	tr := archTree(t,
		tEntry{name: "srv/app/bin/run", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "app", typ: tar.TypeSymlink, link: "/srv/app"},
	)
	procs := map[string]release.Process{"web": {Command: []string{"bin/run"}, WorkingDir: "/app"}}
	if err := ResolveCommands(tr, procs); err != nil {
		t.Fatal(err)
	}
}

func TestJITProgram(t *testing.T) {
	tr := archTree(t,
		tEntry{name: "usr/local/bin/node", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "usr/local/bin/npm", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "usr/local/bin/deno", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "usr/bin/bun-1.1", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "usr/bin/bun", typ: tar.TypeSymlink, link: "bun-1.1"},
		tEntry{name: "app/bin/www", typ: tar.TypeReg, mode: 0o755, body: "#!/usr/bin/env node\nrequire('x')\n"},
		tEntry{name: "app/bin/flagged", typ: tar.TypeReg, mode: 0o755, body: "#!/usr/bin/env -S bun run\n"},
		tEntry{name: "app/bin/direct", typ: tar.TypeReg, mode: 0o755, body: "#! /usr/local/bin/bun --smol\n"},
		tEntry{name: "app/bin/rails", typ: tar.TypeReg, mode: 0o755, body: "#!/usr/bin/env ruby\n"},
		tEntry{name: "app/bin/sh-node", typ: tar.TypeReg, mode: 0o755, body: "#!/bin/sh\nexec node x.js\n"},
		tEntry{name: "app/bin/nodefake", typ: tar.TypeReg, mode: 0o755, body: "#!/usr/bin/env nodemon\n"},
		tEntry{name: "app/bin/runner", typ: tar.TypeSymlink, link: "/usr/local/bin/node"},
		tEntry{name: "usr/bin/ruby", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "usr/bin/bundle", typ: tar.TypeReg, mode: 0o755, body: "x"},
	)
	for _, c := range []struct {
		name    string
		cmd     []string
		dir     string
		program string
	}{
		{"node", []string{"node", "server.js"}, "", "node"},
		{"npm", []string{"npm", "start"}, "", "npm"},
		{"a node script", []string{"bin/www"}, "/app", "node"},
		{"a bun script after env flags", []string{"bin/flagged"}, "/app", "bun"},
		{"a bun script by path", []string{"bin/direct"}, "/app", "bun"},
		{"bun through a symlink to bun-1.1", []string{"/usr/bin/bun", "run", "start"}, "", "bun"},
		{"deno", []string{"deno", "serve"}, "", "deno"},
		{"a link named something else to node", []string{"bin/runner"}, "/app", "node"},
		{"a command named like a package manager, in the tree or not", []string{"pnpm", "start"}, "", "pnpm"},
		{"a command that is not found is still named", []string{"/opt/bin/bunx", "x"}, "", "bunx"},
		{"ruby", []string{"bundle", "exec", "puma"}, "", ""},
		{"a ruby script", []string{"bin/rails", "server"}, "/app", ""},
		{"a shell script that runs node", []string{"bin/sh-node"}, "/app", ""},
		{"a similar name", []string{"bin/nodefake"}, "/app", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			procs := map[string]release.Process{"web": {Command: c.cmd, WorkingDir: c.dir}}
			name, program, ok := JITProgram(tr, procs)
			if c.program == "" {
				if ok {
					t.Fatalf("ok with %q in %q", program, name)
				}
				return
			}
			if !ok || name != "web" || program != c.program {
				t.Fatalf("got (%q, %q, %v), want (web, %q, true)", name, program, ok, c.program)
			}
		})
	}
}

func TestJITProgramIgnoresAnImageWhoseProcessesDoNotRunIt(t *testing.T) {
	tr := archTree(t,
		tEntry{name: "usr/local/bin/node", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "usr/bin/ruby", typ: tar.TypeReg, mode: 0o755, body: "x"},
	)
	procs := map[string]release.Process{"web": {Command: []string{"ruby", "app.rb"}}}
	if name, program, ok := JITProgram(tr, procs); ok {
		t.Fatalf("ok with %q in %q", program, name)
	}
}

func TestJITProgramAnswersTheFirstProcessInNameOrder(t *testing.T) {
	tr := archTree(t,
		tEntry{name: "usr/bin/ruby", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "usr/bin/node", typ: tar.TypeReg, mode: 0o755, body: "x"},
		tEntry{name: "usr/bin/deno", typ: tar.TypeReg, mode: 0o755, body: "x"},
	)
	procs := map[string]release.Process{
		"web":    {Command: []string{"ruby"}},
		"worker": {Command: []string{"node"}},
		"jobs":   {Command: []string{"deno"}},
	}
	name, program, ok := JITProgram(tr, procs)
	if !ok || name != "jobs" || program != "deno" {
		t.Fatalf("got (%q, %q, %v)", name, program, ok)
	}
}

func TestJITProgramReadsOnlyTheFirstBytes(t *testing.T) {
	// The interpreter sits past byte 256, so the line is not read that far.
	pad := make([]byte, 300)
	for i := range pad {
		pad[i] = ' '
	}
	tr := archTree(t, tEntry{name: "app/run", typ: tar.TypeReg, mode: 0o755, body: "#!/usr/bin/env" + string(pad) + "node\n"})
	procs := map[string]release.Process{"web": {Command: []string{"/app/run"}}}
	if name, program, ok := JITProgram(tr, procs); ok {
		t.Fatalf("ok with %q in %q", program, name)
	}
}
