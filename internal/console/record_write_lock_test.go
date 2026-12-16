package console

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// witnessRecordWritesLocked checks, in every console fixture, the invariant
// the canary retire's final check rests on (#407): every console write that
// could make a record follow a channel it did not follow before (a create,
// or a write that changes the record's channel) holds the record's app lock
// (s.lockApp), which the retire holds from its last re-list through the
// pointer delete. Other record writes (a move, a seed or run state, a
// tombstone, a delete) cannot add a follower and are not checked. A write
// the test itself makes (a frame in a _test.go file calls the store
// directly) is not checked either. A violation fails the test when it ends,
// naming the key and the console function that wrote it.
func witnessRecordWritesLocked(t *testing.T, srv *Server, rel release.Store) {
	t.Helper()
	ds, ok := rel.(*deletableStore)
	if !ok {
		return
	}
	var (
		mu         sync.Mutex
		done       bool
		violations []string
	)
	w := func(key string, body, prev []byte) {
		acct, app, ok := recordOwnerOfKey(key)
		if !ok {
			return
		}
		caller, console := consoleCaller()
		if console && retires(body, prev) && destroysEvidence(ds, key, prev) {
			mu.Lock()
			if !done {
				violations = append(violations, key+" retired by "+caller+" with its mark missing and the history still active (#1952)")
			}
			mu.Unlock()
		}
		if !console || !followerWrite(body, prev) || (witnessLockHeld(ds, acct+"/"+app) && stackHoldsAppLock(t)) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if !done {
			violations = append(violations, key+" written by "+caller+" without the app lock of "+acct+"/"+app)
		}
	}
	ds.putWitness.Store(&w)
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		done = true
		for _, v := range violations {
			t.Errorf("record write (#407, #1952): %s", v)
		}
	})
}

// retires reports whether body is a tombstone written over a live record.
func retires(body, prev []byte) bool {
	var next, cur struct {
		Retired bool `json:"retired"`
	}
	return prev != nil && json.Unmarshal(body, &next) == nil && next.Retired && (json.Unmarshal(prev, &cur) != nil || !cur.Retired)
}

// followerWrite reports whether a write that replaced prev (nil: no record
// there) with body could make the record follow a channel it did not
// follow before: no record there yet, or another channel. A tombstone
// (retired) follows nothing. Anything it cannot read counts as one.
func followerWrite(body, prev []byte) bool {
	var next, cur struct {
		Channel string `json:"channel"`
		Retired bool   `json:"retired"`
	}
	if json.Unmarshal(body, &next) != nil {
		return true
	}
	if next.Retired {
		return false
	}
	if prev == nil || json.Unmarshal(prev, &cur) != nil || cur.Retired {
		return true
	}
	return cur.Channel != next.Channel
}

// stackHoldsAppLock reports whether the calling goroutine is inside a
// function that holds an app lock for its whole body: one that defers
// s.lockApp or s.lockAppHost, or withAppHost and withRecordLock. With
// witnessLockHeld, that is the writing goroutine's own lock, not one some
// other goroutine (a retire) happens to hold.
func stackHoldsAppLock(t *testing.T) bool {
	holders := appLockHolders(t)
	pcs := make([]uintptr, 128)
	n := runtime.Callers(2, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		name := f.Function[strings.LastIndex(f.Function, ".")+1:]
		if strings.Contains(f.Function, "/internal/console.") && holders[name] {
			return true
		}
		if !more {
			return false
		}
	}
}

var (
	appLockHoldersOnce sync.Once
	appLockHoldersSet  map[string]bool
)

// appLockHolders is the console's functions that hold an app lock for their
// whole body, by name, parsed from the package source once.
func appLockHolders(t *testing.T) map[string]bool {
	appLockHoldersOnce.Do(func() {
		set := map[string]bool{"withAppHost": true, "withRecordLock": true, "withRecordLockUntil": true}
		fset := token.NewFileSet()
		files, err := filepath.Glob("*.go")
		if err != nil {
			panic(err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, file, nil, 0)
			if err != nil {
				panic(err)
			}
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				lockHandles := map[string]bool{}
				for _, st := range fd.Body.List {
					if assign, ok := st.(*ast.AssignStmt); ok && len(assign.Rhs) == 1 && len(assign.Lhs) == 3 {
						if call, ok := assign.Rhs[0].(*ast.CallExpr); ok {
							if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "beginCopiesMutation" {
								if id, ok := assign.Lhs[1].(*ast.Ident); ok {
									lockHandles[id.Name] = true
								}
							}
						}
					}
					if ds, ok := st.(*ast.DeferStmt); ok {
						if id, ok := ds.Call.Fun.(*ast.Ident); ok && lockHandles[id.Name] {
							set[fd.Name.Name] = true
						}
					}
					ds, ok := st.(*ast.DeferStmt)
					if !ok {
						continue
					}
					inner, ok := ds.Call.Fun.(*ast.CallExpr)
					if !ok {
						continue
					}
					if sel, ok := inner.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "lockApp" || sel.Sel.Name == "lockAppHost") {
						set[fd.Name.Name] = true
					}
				}
			}
		}
		appLockHoldersSet = set
	})
	return appLockHoldersSet
}

// witnessLockHeld reports whether the app lock key is held on any console
// the test built over ds (witnessServer: the fixture's own, and a restarted
// one), since the witness cannot tell which server made the write.
func witnessLockHeld(ds *deletableStore, key string) bool {
	witnessServersMu.Lock()
	defer witnessServersMu.Unlock()
	v, ok := witnessServers.Load(ds)
	if !ok {
		return false
	}
	for _, srv := range *v.(*[]*Server) {
		if srv.appLocks.held(key) {
			return true
		}
	}
	return false
}

// consoleCaller walks the write's stack, past the store doubles and any
// other package (release, provision), to the first frame in
// internal/console, and reports its function and whether it is console code.
// A _test.go frame reached first is the test writing behind the console's
// back.
func consoleCaller() (string, bool) {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(3, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		switch {
		case strings.HasSuffix(f.File, "/internal/console/record_write_lock_test.go"),
			strings.HasSuffix(f.File, "/internal/console/image_keys_witness_test.go"),
			strings.HasSuffix(f.File, "/internal/console/view_test.go"):
		case strings.HasSuffix(f.File, "_test.go") && writeStoreMethod(f.Function):
			// A test's store wrapper passing the console's write on.
		case strings.HasSuffix(f.File, "_test.go"):
			return f.Function, false
		case strings.Contains(f.File, "/internal/console/"):
			return f.Function, true
		}
		if !more {
			return "", false
		}
	}
}

// writeStoreMethod reports whether fn is a Put method of some type (a
// test's wrapper around the fixture's bucket). Only Put: a wrapper's Get or
// List that writes something is the test's own doing.
func writeStoreMethod(fn string) bool {
	parts := strings.Split(fn[strings.LastIndex(fn, "/")+1:], ".")
	if len(parts) < 3 {
		return false // a plain function, not a method
	}
	switch parts[len(parts)-1] {
	case "Put":
		return true
	}
	return false
}

// #407: a console write that would make a follower of the canary, starting
// once the retire holds the app lock (between its follower check and its
// final re-list), waits for the lock. It cannot land between the re-list
// and the pointer delete: the retire goes through, and the write lands
// after it, on a channel with no pointer.
func TestRetireSerialisesWithFollowerWrites(t *testing.T) {
	for _, tc := range []struct {
		name, start string // start: the channel the existing instance follows
		write       func(tb *twoBoxes) (int, string)
		want        int
	}{
		{"create", "stable", func(tb *twoBoxes) (int, string) {
			code, _, out := rawReq(t, http.MethodPost, instancesURL(tb.fx, tb.sqid, "shop"), tb.token,
				`{"host":"late.shop.example.com","region":"uk","channel":"canary/rc"}`)
			return code, out
		}, http.StatusCreated},
		{"channel", "canary/next", func(tb *twoBoxes) (int, string) {
			code, _, out := rawReq(t, http.MethodPost, instancesURL(tb.fx, tb.sqid, "shop")+"/"+remoteHost+"/channel", tb.token,
				`{"channel":"canary/rc"}`)
			return code, out
		}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb := newTwoBoxes(t)
			shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
			shipAndPromote(t, tb.fx, tb.sqid, "shop", "v5", "canary/next")
			tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", tc.start)
			tb.reconcile(t, "v3")
			report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
			ageRecords(t, tb)
			tb.fx.srv.boxReports.expire()

			appKey := tb.sqid + "/shop"
			waiting := make(chan struct{}, 8)
			hook := func(kind, key, event string) {
				if kind == "app" && key == appKey && event == lockWaiting {
					select {
					case waiting <- struct{}{}:
					default:
					}
				}
			}
			t.Cleanup(func() { lifetimeLockHook.Store(nil) })
			type result struct {
				code int
				out  string
			}
			wrote := make(chan result, 1)
			tb.fx.srv.retireBeforeDeleteHook = func() {
				lifetimeLockHook.Store(&hook)
				go func() {
					code, out := tc.write(tb)
					wrote <- result{code, out}
				}()
				select {
				case <-waiting: // the write waits for the retire's lock
				case r := <-wrote:
					t.Errorf("the %s landed (%d) while the retire held the app lock", tc.name, r.code)
					wrote <- r
				case <-time.After(10 * time.Second):
					t.Errorf("the %s neither waited for the app lock nor finished", tc.name)
				}
				lifetimeLockHook.Store(nil)
			}
			if page := retireRC(t, tb); !strings.Contains(page, "Retired canary rc") || rcPointer(t, tb) {
				t.Fatalf("retire with a %s waiting on the lock:\n%s", tc.name, page)
			}
			select {
			case r := <-wrote:
				if r.code != tc.want {
					t.Fatalf("the %s after the retire = %d %s, want %d", tc.name, r.code, r.out, tc.want)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("the %s never finished after the retire", tc.name)
			}
		})
	}
}

// #407 review (Astra round 1, P2 1): the witness takes the lock as held only
// when the writing goroutine itself is inside a lock holder. A lock another
// goroutine holds (a retire in flight) does not vouch for an unlocked write.
func TestRecordWriteWitnessNeedsTheWritersOwnLock(t *testing.T) {
	srv := &Server{}
	if h := appLockHolders(t); !h["createRecordMarked"] || !h["createSidecarMarked"] || !h["sweepTrashedApp"] {
		t.Fatalf("the holder set misses known holders: %v", appLockHolders(t))
	}
	held := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.withRecordLock("abc", "shop", func() error {
			if !stackHoldsAppLock(t) {
				t.Error("inside withRecordLock the writer's own lock is not seen")
			}
			close(held)
			<-done
			return nil
		})
	}()
	<-held
	if !srv.appLocks.held("abc/shop") {
		t.Fatal("the probe's lock is not held")
	}
	if stackHoldsAppLock(t) {
		t.Fatal("a goroutine outside every lock holder counted another goroutine's lock as its own")
	}
	done <- struct{}{}
}
