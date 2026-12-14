package edge

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/imagewire/imagewiretest"
)

// The one judge of a worker's exit (edge image resize plan 1, Task 8; Paul's
// choice of 2026-12-14 after two review rounds in the family).

// guardWorkerFile is a parsed file and its name.
type guardWorkerFile struct {
	name string
	file *ast.File
}

// imageWorkerFindings is the guard's rules over a package's non-test files:
//
//   - workerConn, mayRun and sawEnd are named only in imageworker.go;
//   - an imageWorker is built once, empty, in runImageJob, and is otherwise
//     only ever a *imageWorker receiver or parameter in the two files of the
//     job, neither of which assigns through a pointer, so no worker is reset,
//     copied or replaced;
//   - runImageJob binds w once;
//   - mayRun is set once, in start, and sawEnd once, in Read;
//   - startWorker is called once, in start;
//   - runImageJob names release twice: its parameter, and one call with
//     w.gone(). It is not aliased or handed on.
func imageWorkerFindings(files []guardWorkerFile) []string {
	var out []string
	sets := map[string][]string{} // field or method -> the functions that set or call it
	var releases []string
	built, binds, releaseNames := 0, 0, 0
	for _, f := range files {
		home := f.name == "imageworker.go"
		jobFile := home || f.name == "imagehelper.go"
		// The *imageWorker of receivers and parameters, the type's own
		// declaration, and the one literal: every other naming is a finding.
		allowed := map[*ast.Ident]bool{}
		ast.Inspect(f.file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				for _, list := range []*ast.FieldList{n.Recv, n.Type.Params} {
					if list == nil || !jobFile {
						continue
					}
					for _, field := range list.List {
						if star, ok := field.Type.(*ast.StarExpr); ok {
							if id, ok := star.X.(*ast.Ident); ok {
								allowed[id] = true
							}
						}
					}
				}
			case *ast.TypeSpec:
				if _, isStruct := n.Type.(*ast.StructType); home && isStruct {
					allowed[n.Name] = true
				}
			case *ast.CompositeLit:
				if id, ok := n.Type.(*ast.Ident); ok && id.Name == "imageWorker" && len(n.Elts) == 0 {
					allowed[id] = true
				}
			}
			return true
		})
		for _, d := range f.file.Decls {
			fn, _ := d.(*ast.FuncDecl)
			in := ""
			if fn != nil {
				in = fn.Name.Name
			}
			ast.Inspect(d, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.Ident:
					switch n.Name {
					case "workerConn", "mayRun", "sawEnd":
						if !home {
							out = append(out, f.name+": "+n.Name+" belongs to imageworker.go")
						}
					case "imageWorker":
						if !allowed[n] {
							out = append(out, f.name+": imageWorker named other than as a *imageWorker parameter or the one empty literal")
						}
					case "release":
						if in == "runImageJob" {
							releaseNames++
						}
					}
				case *ast.CompositeLit:
					if id, ok := n.Type.(*ast.Ident); ok && id.Name == "imageWorker" {
						built++
						if in != "runImageJob" {
							out = append(out, f.name+": an imageWorker built outside runImageJob")
						}
					}
				case *ast.ValueSpec:
					binds += guardBindsW(in, n.Names...)
				case *ast.Field:
					binds += guardBindsW(in, n.Names...)
				case *ast.RangeStmt:
					for _, x := range []ast.Expr{n.Key, n.Value} {
						if id, ok := x.(*ast.Ident); ok {
							binds += guardBindsW(in, id)
						}
					}
				case *ast.AssignStmt:
					for _, l := range n.Lhs {
						if _, through := l.(*ast.StarExpr); through && jobFile {
							out = append(out, f.name+": an assignment through a pointer could replace a worker whole")
						}
						if id, ok := l.(*ast.Ident); ok {
							binds += guardBindsW(in, id)
						}
						if s, ok := l.(*ast.SelectorExpr); ok && (s.Sel.Name == "mayRun" || s.Sel.Name == "sawEnd") {
							sets[s.Sel.Name] = append(sets[s.Sel.Name], in)
						}
					}
				case *ast.CallExpr:
					if s, ok := n.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "startWorker" {
						sets["startWorker"] = append(sets["startWorker"], in)
					}
					if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "release" && in == "runImageJob" {
						releases = append(releases, guardCallArgs(n))
					}
				}
				return true
			})
		}
	}
	for name, want := range map[string]string{"mayRun": "start", "sawEnd": "Read", "startWorker": "start"} {
		if got := strings.Join(sets[name], ","); got != want {
			out = append(out, name+" is set or called in ["+got+"], want once in "+want)
		}
	}
	if got := strings.Join(releases, "; "); got != "w.gone()" || releaseNames != 2 {
		out = append(out, fmt.Sprintf("runImageJob calls release with [%s] and names it %d times, want one call with w.gone() and the parameter", got, releaseNames))
	}
	if built != 1 || binds != 1 {
		out = append(out, fmt.Sprintf("%d imageWorkers built and w bound %d times in runImageJob, want one of each", built, binds))
	}
	return out
}

// guardBindsW counts the names w among ids bound inside runImageJob.
func guardBindsW(in string, ids ...*ast.Ident) int {
	n := 0
	for _, id := range ids {
		if in == "runImageJob" && id.Name == "w" {
			n++
		}
	}
	return n
}

// guardCallArgs spells a call's arguments when each is a plain method call on
// a name, and "?" for anything else.
func guardCallArgs(c *ast.CallExpr) string {
	var args []string
	for _, a := range c.Args {
		spelt := "?"
		if call, ok := a.(*ast.CallExpr); ok && len(call.Args) == 0 {
			if s, ok := call.Fun.(*ast.SelectorExpr); ok {
				if x, ok := s.X.(*ast.Ident); ok {
					spelt = x.Name + "." + s.Sel.Name + "()"
				}
			}
		}
		args = append(args, spelt)
	}
	return strings.Join(args, ", ")
}

func TestOneJudgeOfAWorkersExit(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var files []guardWorkerFile
	for _, e := range entries {
		if name := e.Name(); strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, guardWorkerFile{name, f})
		}
	}
	for _, f := range imageWorkerFindings(files) {
		t.Error(f)
	}

	// The rules fire on each way round them.
	const worker = `package edge
type imageWorker struct{ mayRun, sawEnd bool }
func (w *imageWorker) start() { w.mayRun = true; h.startWorker() }
func (w *imageWorker) Read() { w.sawEnd = true }
`
	const job = `package edge
func runImageJob(release func(bool)) { w := &imageWorker{}; release(w.gone()) }
`
	fixture := func(worker, job string) []string {
		t.Helper()
		var files []guardWorkerFile
		for n, src := range map[string]string{"imageworker.go": worker, "imagehelper.go": job} {
			f, err := parser.ParseFile(token.NewFileSet(), n, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, guardWorkerFile{n, f})
		}
		return imageWorkerFindings(files)
	}
	if got := fixture(worker, job); len(got) != 0 {
		t.Fatalf("the plain fixture has findings, so the ones below prove nothing: %v", got)
	}
	inJob := func(stmt string) string { return strings.Replace(job, "release(w.gone())", stmt, 1) }
	for name, c := range map[string]struct{ worker, job string }{
		"a second judge":                   {worker, strings.Replace(job, "w.gone()", "err == nil", 1)},
		"a second release":                 {worker, strings.Replace(job, "release(w.gone())", "release(w.gone()); release(true)", 1)},
		"a fact set elsewhere":             {worker, job + "func f() { w.sawEnd = true }\n"},
		"a fact set twice":                 {worker + "func (w *imageWorker) stop() { w.sawEnd = true }\n", job},
		"a dial elsewhere":                 {worker, job + "func f() { h.startWorker() }\n"},
		"the connection itself":            {worker, job + "func f() { w.workerConn.Read(nil) }\n"},
		"a worker built ended":             {worker, strings.Replace(job, "imageWorker{}", "imageWorker{sawEnd: true}", 1)},
		"a worker reset":                   {worker, inJob("*w = imageWorker{}; release(w.gone())")},
		"a worker restored":                {worker, inJob("old := *w; *w = old; release(w.gone())")},
		"a worker reset by its own method": {worker + "func (w *imageWorker) reset(o *imageWorker) { *w = *o }\n", job},
		"a fresh worker":                   {worker, inJob("w = new(imageWorker); release(w.gone())")},
		"a shadowed worker":                {worker, inJob("func(w *imageWorker) { release(w.gone()) }(nil)")},
		"a declared worker":                {worker, inJob("{ var w imageWorker; release(w.gone()) }")},
		"an aliased type":                  {worker, job + "type other = imageWorker\n"},
		"an aliased release":               {worker, inJob("r := release; r(true); release(w.gone())")},
		"a release handed on":              {worker, inJob("settle(release); release(w.gone())")},
	} {
		if len(fixture(c.worker, c.job)) == 0 {
			t.Errorf("%s: the guard found nothing", name)
		}
	}
}

// lateConn is a worker's connection whose end is seen only after the read
// deadline in force, as when the deadline's own timer is late.
type lateConn struct {
	*net.UnixConn
	by time.Time
}

func (c *lateConn) SetReadDeadline(t time.Time) error { c.by = t; return nil }

func (c *lateConn) Read(p []byte) (int, error) {
	_ = c.UnixConn.SetReadDeadline(time.Time{})
	n, err := c.UnixConn.Read(p)
	if errors.Is(err, io.EOF) && !c.by.IsZero() {
		<-time.After(time.Until(c.by) + 10*time.Millisecond)
	}
	return n, err
}

// TestAnEndSeenLateIsNotProof: the whole output arrived and the connection
// ended, but that was seen after the exit deadline. The job fails and its
// exit is unproven; the two never disagree.
func TestAnEndSeenLateIsNotProof(t *testing.T) {
	t.Parallel()
	sock, _ := imagewiretest.Serve(t, genSockDir(t), nil)
	j := newImgJob(t, "", []byte("source"))
	j.helper = dialFunc(func(ctx context.Context) (net.Conn, error) {
		conn, err := unixHelper(sock).startWorker(ctx)
		if err != nil {
			return nil, err
		}
		return &lateConn{UnixConn: conn.(*net.UnixConn)}, nil
	})
	j.requireInvalid(t, "did not end in time")
	j.requireSettled(t, false)
}

// TestAnErrnoAfterConnectingIsNotProof (Astra R2 P1): a dial can fail after
// its connection was made, with an errno like a refused one's (Go registers
// the connected socket with the poller last). Whatever the error, a tried
// connection is not proof that no worker runs.
func TestAnErrnoAfterConnectingIsNotProof(t *testing.T) {
	t.Parallel()
	sock, _ := imagewiretest.Serve(t, genSockDir(t), nil)
	j := newImgJob(t, "", []byte("source"))
	j.helper = dialFunc(func(ctx context.Context) (net.Conn, error) {
		conn, err := unixHelper(sock).startWorker(ctx)
		if err != nil {
			t.Error(err)
			return nil, err
		}
		conn.Close()
		return nil, &net.OpError{Op: "dial", Net: "unix", Err: syscall.ENOSPC}
	})
	if rep, fill, busy, err := j.run(context.Background()); !busy || fill != nil || rep.Status != "" || !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("job = %+v, fill %v, busy %v, %v, want busy", rep, fill != nil, busy, err)
	}
	j.requireSettled(t, false)
}
