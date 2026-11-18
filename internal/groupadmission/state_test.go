package groupadmission

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type completeFunc func(context.Context, Launch) error

func (f completeFunc) Complete(c context.Context, l Launch) error { return f(c, l) }
func allFacts() Facts                                             { return Facts{true, true, true, true} }
func TestAdmissionFacts(t *testing.T) {
	for i := 0; i < 4; i++ {
		s := &State{}
		f := allFacts()
		switch i {
		case 0:
			f.EnvLoaded = false
		case 1:
			f.Reconciled = false
		case 2:
			f.RolePublished = false
		case 3:
			f.TerminationStarted = false
		}
		s.Observe(f)
		calls := 0
		if s.Admit(t.Context(), &Launch{}, completeFunc(func(context.Context, Launch) error { calls++; return nil }), func() bool { return true }) == nil || s.Admitted() || calls != 0 {
			t.Fatalf("missing fact %d admitted", i)
		}
		s.Observe(allFacts())
		if err := s.Admit(t.Context(), nil, nil, func() bool { return true }); err != nil || !s.Admitted() {
			t.Fatal(err)
		}
	}
	s := &State{}
	s.Observe(allFacts())
	if s.Admit(t.Context(), nil, nil, func() bool { return false }) == nil || s.Admitted() {
		t.Fatal("unhealthy admitted")
	}
}
func TestAdmissionCloudAck(t *testing.T) {
	for _, mode := range []string{"failed", "late", "cancelled", "success"} {
		t.Run(mode, func(t *testing.T) {
			s := &State{}
			s.Observe(allFacts())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			healthy := true
			err := s.Admit(ctx, &Launch{Group: "g", Hook: "h", Instance: "i"}, completeFunc(func(context.Context, Launch) error {
				if s.Admitted() {
					t.Fatal("admitted before ack")
				}
				switch mode {
				case "failed":
					return errors.New("failed")
				case "late":
					healthy = false
				case "cancelled":
					cancel()
				}
				return nil
			}), func() bool { return healthy })
			if mode == "success" {
				if err != nil || !s.Admitted() {
					t.Fatal(err)
				}
			} else if err == nil || s.Admitted() {
				t.Fatal("ambiguous completion admitted")
			}
		})
	}
}
func TestAdmissionSingleFlight(t *testing.T) {
	s := &State{}
	s.Observe(allFacts())
	var n atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	c := completeFunc(func(context.Context, Launch) error {
		if n.Add(1) == 1 {
			close(entered)
		}
		<-release
		return nil
	})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _ = s.Admit(t.Context(), &Launch{}, c, func() bool { return true }) }()
	}
	<-entered
	close(release)
	wg.Wait()
	if !s.Admitted() || n.Load() != 1 {
		t.Fatalf("admitted %v calls %d", s.Admitted(), n.Load())
	}
	_ = s.Admit(t.Context(), &Launch{}, c, func() bool { return true })
	if n.Load() != 1 {
		t.Fatal(n.Load())
	}
}
func TestAdmissionCloseWins(t *testing.T) {
	s := &State{}
	s.Observe(allFacts())
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_ = s.Admit(t.Context(), &Launch{}, completeFunc(func(context.Context, Launch) error { close(entered); <-release; return nil }), func() bool { return true })
	}()
	<-entered
	s.Close()
	close(release)
	<-done
	s.Observe(allFacts())
	if s.Admitted() || s.Admit(t.Context(), nil, nil, func() bool { return true }) == nil {
		t.Fatal("close reopened")
	}
}
func TestAdmissionCoreImports(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), e.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			v, _ := strconv.Unquote(imp.Path.Value)
			if strings.Contains(v, "aws") {
				t.Fatal(v)
			}
		}
	}
}
