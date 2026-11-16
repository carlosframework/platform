package main

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/release"
)

func TestHACapacityServeActivation(t *testing.T) {
	// With neither activation setting, the helper never calls the server.
	t.Setenv("CARLOS_REGION_METRICS", "")
	done := startHACapacity(context.Background(), nil, console.Config{})
	select {
	case <-done:
	default:
		t.Fatal("non-HA started observer")
	}
	srv := &console.Server{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// A configured HA region starts independently of HostClaim. The bare
	// server's invalid config closes promptly and leaves evidence unavailable.
	done = startHACapacity(ctx, srv, console.Config{HARegions: []string{"ie"}})
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("invalid config runner stayed alive")
	}
	if _, ok := srv.HACapacity(); ok {
		t.Fatal("invalid config produced evidence")
	}
}
func TestHACapacityServeWiring(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var serve *ast.FuncDecl
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "serve" {
			serve = fn
		}
	}
	if serve == nil {
		t.Fatal("serve missing")
	}
	var starts, stops, handed int
	fields := map[string]string{}
	ast.Inspect(serve.Body, func(n ast.Node) bool {
		// The stop (stop.go) is handed the observer's cancel and its join;
		// TestConsoleStopOrder proves it cancels and joins it before the
		// lease release.
		if lit, ok := n.(*ast.CompositeLit); ok {
			if u, ok := lit.Type.(*ast.Ident); ok && u.Name == "consoleStop" {
				for _, e := range lit.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok {
						switch {
						case isIdent(kv.Key, "stopCapacity") && isIdent(kv.Value, "stopCapacity"),
							isIdent(kv.Key, "capacityDone") && isIdent(kv.Value, "capacityDone"):
							handed++
						}
					}
				}
			}
		}
		// The observer's context is the workers' context's child: a stop
		// cancels it with them.
		if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == 2 && isIdent(as.Lhs[0], "capacityCtx") && len(as.Rhs) == 1 {
			call, ok := as.Rhs[0].(*ast.CallExpr)
			sel, ok2 := call.Fun.(*ast.SelectorExpr)
			if !ok || !ok2 || sel.Sel.Name != "WithCancel" || len(call.Args) != 1 {
				t.Error("capacityCtx is not a WithCancel context")
			} else if arg, ok := call.Args[0].(*ast.SelectorExpr); !ok || !isIdent(arg.X, "work") || arg.Sel.Name != "ctx" {
				t.Error("capacityCtx does not derive from work.ctx")
			}
		}
		if kv, ok := n.(*ast.KeyValueExpr); ok {
			if k, ok := kv.Key.(*ast.Ident); ok {
				if call, ok := kv.Value.(*ast.CallExpr); ok && len(call.Args) == 1 {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && isIdent(sel.X, "os") && sel.Sel.Name == "Getenv" {
						if arg, ok := call.Args[0].(*ast.BasicLit); ok {
							fields[k.Name] = arg.Value
						}
					}
				}
			}
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if fun, ok := call.Fun.(*ast.Ident); ok {
				switch fun.Name {
				case "startHACapacity":
					starts++
					if len(call.Args) != 3 || !isIdent(call.Args[0], "capacityCtx") || !isIdent(call.Args[1], "srv") || !isIdent(call.Args[2], "cfg") {
						t.Error("observer not wired to serving lifetime/config")
					}
				case "stopCapacity":
					stops++
				}
			}
		}
		return true
	})
	if starts != 1 || stops != 1 || handed != 2 {
		t.Fatalf("start=%d deferred cancel=%d handed to the stop=%d", starts, stops, handed)
	}
	if fields["HACapacityConfig"] != `"CONSOLE_HA_CAPACITY_CONFIG"` || fields["HACapacityDirectory"] != `"CARLOS_DEPLOYMENT_DIR"` {
		t.Fatalf("configuration wiring: %v", fields)
	}
}

func TestHACapacityStartsWithoutClaims(t *testing.T) {
	for _, tc := range []struct {
		name        string
		ha, metrics bool
	}{
		{"both", true, true}, {"admission_only", true, false}, {"metrics_only", false, true}, {"disabled", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range []string{"AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_SESSION_TOKEN", "AWS_ENDPOINT_URL"} {
				t.Setenv(key, "")
			}
			t.Setenv("AWS_ACCESS_KEY_ID", "test")
			t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
			t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
			t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "absent"))
			t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "absent"))
			t.Setenv("CARLOS_REGION_METRICS", "")
			if tc.metrics {
				t.Setenv("CARLOS_REGION_METRICS", "cloudwatch")
			}
			var calls atomic.Int64
			wire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/cbor")
				w.Header().Set("smithy-protocol", "rpc-v2-cbor")
				w.Write([]byte{0xa0})
			}))
			defer wire.Close()
			t.Setenv("AWS_ENDPOINT_URL_CLOUDWATCH", wire.URL)
			var logs capacityStartupLogs
			previous := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(previous)
			root := t.TempDir()
			st, err := console.Open(filepath.Join(root, "console.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			_, pub, err := appconfig.GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			cfg := console.Config{HomeRegion: "ie", AWSAccount: "123456789012", SecretsPub: pub, Releases: release.NewDirStore(root), HACapacityDirectory: root,
				HACapacityConfig: `{"v":1,"regions":{"ie":{"aws_region":"eu-west-1","data_bucket":"test-data","data_bucket_region":"eu-west-1"}},"fixed_boxes":{}}`}
			if tc.ha {
				cfg.HARegions = []string{"ie"}
			}
			srv, err := console.NewServer(cfg, st)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := srv.HACapacity(); ok {
				t.Fatal("constructor started observation")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := startHACapacity(ctx, srv, cfg)
			defer func() {
				cancel()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Error("capacity cleanup timed out")
				}
			}()
			if tc.ha || tc.metrics {
				if again := startHACapacity(ctx, srv, cfg); done != again {
					t.Fatal("duplicate capacity lifecycle")
				}
				deadline := time.Now().Add(3 * time.Second)
				for {
					_, available := srv.HACapacity()
					if available && (!tc.metrics || calls.Load() > 0) {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("observer available=%v metric calls=%d", available, calls.Load())
					}
					time.Sleep(time.Millisecond)
				}
			}
			// Calling the real claim startup cannot add a second metric producer.
			srv.StartClaimRecoveryPass(ctx)
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("capacity workers did not stop")
			}
			want := int64(0)
			if tc.metrics {
				want = 1
			}
			wantObservers := 0
			if tc.ha || tc.metrics {
				wantObservers = 1
			}
			if got := strings.Count(logs.String(), "HA capacity observation started."); got != wantObservers {
				t.Fatalf("observer starts=%d want=%d", got, wantObservers)
			}
			if got := strings.Count(logs.String(), "eligible-capacity metric armed"); got != int(want) {
				t.Fatalf("metric starts=%d want=%d", got, want)
			}
			if calls.Load() != want {
				t.Fatalf("metric calls=%d want %d", calls.Load(), want)
			}
			if !tc.ha && !tc.metrics {
				if _, ok := srv.HACapacity(); ok {
					t.Fatal("disabled observer ran")
				}
			}
		})
	}
}

type capacityStartupLogs struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *capacityStartupLogs) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}
func (b *capacityStartupLogs) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func TestHACapacityClaimStartupOwnsNoMetric(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "../../internal/console/hostclaimops.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "StartClaimRecoveryPass" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && strings.Contains(strings.ToLower(id.Name), "capacity") {
				t.Errorf("claim recovery still starts capacity via %s", id.Name)
			}
			return true
		})
	}
}
