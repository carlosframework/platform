//go:build linux

package demobuild

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDemoBuildUnitFailureDiagnostics(t *testing.T) {
	for _, operation := range []string{"prepareUnit", "runUnit", "cleanUnit"} {
		t.Run(operation, func(t *testing.T) {
			fakeUnitController(t)
			w, j, _, _ := workerFixture(t)
			var journal bytes.Buffer
			old := log.Writer()
			log.SetOutput(&journal)
			t.Cleanup(func() { log.SetOutput(old) })
			path := filepath.Join(w.root, "host-private")
			cause := &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
			dir := filepath.Join(w.root, j.ID, "1")
			var err error
			step := ""
			switch operation {
			case "prepareUnit":
				w.root = path
				dir = filepath.Join(w.root, j.ID, "1")
				step = "open-root"
				_, err = w.prepareUnit(t.Context(), dir, Source{})
			case "runUnit":
				systemctl = func(context.Context, ...string) (string, error) { return "", cause }
				step = "assert-unit"
				_, err = w.runUnit(t.Context(), dir, testLock(t))
			case "cleanUnit":
				l, e := layoutIn(w.root, dir)
				if e != nil {
					t.Fatal(e)
				}
				step = "remove-sandbox"
				w.removeSandbox = func(string) error { return cause }
				err = w.cleanUnit(t.Context(), l)
			}
			if !errors.Is(err, ErrBuild) || err != ErrBuild || strings.Contains(err.Error(), path) {
				t.Fatalf("client error must be exactly ErrBuild: %v", err)
			}
			got := journal.String()
			if !strings.Contains(got, operation+"."+step) || !strings.Contains(got, path) {
				t.Fatalf("missing step or underlying path error: %s", got)
			}
		})
	}
}
