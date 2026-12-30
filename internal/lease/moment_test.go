package lease

import (
	"bytes"
	"database/sql"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"

	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
)

// A restore to a moment, of real databases: row by row, before, at and after
// the last upload of a merge. dbdoor.TestAMomentIsOneRule asks the same of
// the door, its planner and the history it shows.
func TestRestoreToAMoment(t *testing.T) {
	for _, tc := range dbdoortest.AllMoments(t) {
		t.Run(tc.Name, func(t *testing.T) {
			c := lsfile.NewReplicaClient(tc.Dir)
			for _, m := range tc.Of {
				out := filepath.Join(t.TempDir(), "o.db")
				ok, short, err := restoreAt(t.Context(), c, out, m.At)
				at := m.At.Sub(dbdoortest.Day)
				switch m.Rows {
				case dbdoortest.None:
					if ok || err != nil {
						t.Errorf("%v: %v, %v; want nothing", at, ok, err)
					}
					continue
				case dbdoortest.Gap:
					if !errors.Is(err, ErrChainGap) || !errors.Is(err, ErrNoRestorableBackup) {
						t.Errorf("%v: %v, %v; want a gap", at, ok, err)
					}
					continue
				}
				if err != nil || !ok {
					t.Errorf("%v: %v, %v", at, ok, err)
					continue
				}
				if got := rowsIn(t, out); got != m.Rows {
					t.Errorf("%v: %d rows, want %d", at, got, m.Rows)
				}
				j, err := atMoment(t, c, m.At)
				if err != nil {
					t.Fatal(err)
				}
				if j.MayStopShort != m.Short || short != m.Short {
					t.Errorf("%v: may stop short: %v, the restore says %v; want %v", at, j.MayStopShort, short, m.Short)
				}
			}
			// Every half minute: never a row from after the moment, and never
			// one too few without saying so.
			for at := dbdoortest.Day; at.Before(dbdoortest.Minute(510, 0)); at = at.Add(30 * time.Second) {
				j, err := atMoment(t, c, at)
				if errors.Is(err, ErrChainGap) {
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				plan, err := litestream.CalcRestorePlan(t.Context(), &pinnedLTX{infos: j.Files}, 0, at, slog.Default())
				if err != nil || len(plan) == 0 {
					continue // nothing from so early
				}
				got, had := tc.RowsThrough(uint64(plan[len(plan)-1].MaxTXID)), tc.RowsAt(at)
				if got > had || got < had && !j.MayStopShort {
					t.Errorf("%v: %d rows of the %d there, may stop short: %v", at.Sub(dbdoortest.Day), got, had, j.MayStopShort)
				}
			}
		})
	}
}

func rowsIn(t *testing.T, path string) (n int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var id int
	if err := db.QueryRow(`SELECT count(*), coalesce(max(id), 0) FROM t`).Scan(&n, &id); err != nil || id != n {
		t.Fatalf("%d rows, the last %d: %v", n, id, err)
	}
	return n
}

// The files that plan or make a restore to a moment. It counts calls and no more:
// a new place that plans one goes red here, so that somebody asks whether it
// judges the moment with AtMoment. It can't see that a listed one stopped doing
// so. TestRestoreToAMoment and dbdoor.TestAMomentIsOneRule restore for that.
func TestOnlyOneRuleForMoments(t *testing.T) {
	allowed := map[string]int{
		"internal/lease/moment.go":     1,
		"internal/lease/restoreat.go":  1,
		"internal/dbdoor/plan_from.go": 1,
		"internal/dbdoor/restore.go":   1,
	}
	got := map[string]int{}
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == "third_party" || n == "node_modules" || path != root && strings.HasPrefix(n, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil || !bytes.Contains(src, []byte("benbjohnson/litestream")) {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				// CalcRestorePlan(ctx, client, txid, moment, log)
				if s, ok := n.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "CalcRestorePlan" && len(n.Args) == 5 {
					if _, zero := n.Args[3].(*ast.CompositeLit); !zero {
						got[filepath.ToSlash(rel)]++
					}
				}
			case *ast.AssignStmt:
				for _, l := range n.Lhs {
					if s, ok := l.(*ast.SelectorExpr); ok && s.Sel.Name == "Timestamp" {
						if x, ok := s.X.(*ast.Ident); ok && strings.HasPrefix(x.Name, "opt") {
							got[filepath.ToSlash(rel)]++
						}
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, allowed) {
		t.Errorf("restores to a moment are planned in %v, want %v: judge it with lease.AtMoment, and add it here", got, allowed)
	}
}
