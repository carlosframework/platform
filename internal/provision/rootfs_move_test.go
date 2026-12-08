package provision

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// Rootfs apps Plan 3 Task 13: a record with a runtime does not move. Every
// transition that starts a move, and SetRecordRegion when the region
// changes, refuses it with a RootfsMoveError (an ErrMoveConflict), beside
// the seed rule; WriteRecord refuses any write that changes such a
// record's region or gives it a move, whoever wrote the mutation.

const rootfsMoveID = "mv_abcdefghijklmnopqrstuvwxyz"

// rootfsMoveStarts is every transition that starts a move, as the doors
// call them, for a record in ie moving to uk.
func rootfsMoveStarts(now time.Time) map[string]func(*Record) error {
	return map[string]func(*Record) error{
		"MoveRequest": MoveRequest("uk", now),
		"MoveStartTransition": MoveStartTransition(MoveStart{ID: rootfsMoveID, Incarnation: strings.Repeat("a", 64),
			From: "ie", To: "uk", Cut: "auto", By: "op@example.com", Now: now}),
		"OfflineStart": OfflineStart(rootfsMoveID, "ie", "uk", "op@example.com", now),
		"OfflineStage": OfflineStage(rootfsMoveID, "ie", "uk", "op@example.com",
			StageTarget{Stager: "box-a", Bucket: "uk-data", Region: "eu-west-2"}, now),
	}
}

func wantRootfsMoveError(t *testing.T, what string, err error, host string) {
	t.Helper()
	var refusal *RootfsMoveError
	if !errors.As(err, &refusal) || refusal.Host != host {
		t.Fatalf("%s: err = %v, want a RootfsMoveError for %s", what, err, host)
	}
	if !errors.Is(err, ErrMoveConflict) {
		t.Fatalf("%s: err = %v, want an ErrMoveConflict", what, err)
	}
}

func TestMoveTransitionsRefuseRootfs(t *testing.T) {
	now := time.Now()
	// The transitions themselves, on a record in memory: a binary record
	// starts each (the control), and any runtime, rootfs-v1 or one this
	// build does not know, is refused and left as it was.
	for name := range rootfsMoveStarts(now) {
		bin := rootfsTestRecord(rootfsHost, false)
		bin.Runtime, bin.Hibernate = "", nil
		if err := rootfsMoveStarts(now)[name](&bin); err != nil || bin.Move == nil {
			t.Fatalf("%s on a binary record: %v, move %+v", name, err, bin.Move)
		}
		for _, runtime := range []string{RuntimeRootfsV1, "rootfs-v9"} {
			rec := rootfsTestRecord(rootfsHost, false)
			rec.Runtime = runtime
			before := mustJSON(t, rec)
			wantRootfsMoveError(t, name+" on "+runtime, rootfsMoveStarts(now)[name](&rec), rootfsHost)
			if !bytes.Equal(mustJSON(t, rec), before) {
				t.Fatalf("%s on %s changed the record: %s", name, runtime, mustJSON(t, rec))
			}
		}
	}

	// Through the record writer: refused, and the stored bytes unchanged.
	s, sqid := rootfsSetup(t)
	if err := CreateRecord(ctx, s, rootfsRecord(sqid, rootfsHost, false)); err != nil {
		t.Fatal(err)
	}
	key := RecordKey(sqid, "shop", rootfsHost)
	stored, _, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	for name, start := range rootfsMoveStarts(now) {
		_, err := SetRecordMove(ctx, s, sqid, "shop", rootfsHost, start)
		wantRootfsMoveError(t, name+" through SetRecordMove", err, rootfsHost)
		if got, _, err := s.Get(ctx, key); err != nil || !bytes.Equal(got, stored) {
			t.Fatalf("%s: the stored record changed: %s, %v", name, got, err)
		}
	}

	// [pf 2.3] The held mint is a move participant's: a box's Hold answers
	// only for a record that carries a move. The refused record carries
	// none, so a pass that would hold any moving record mints its row ready.
	reg := regWith(t)
	cfg := rootfsCfg(nil)
	cfg.Hold = func(rec Record) (string, string, bool) {
		if rec.Host == rootfsHost && rec.Move != nil {
			t.Errorf("the hold was asked about a rootfs record with a move: %+v", rec.Move)
		}
		if rec.Move == nil {
			return "", "", false
		}
		return "moving", rec.Move.ID, true
	}
	reconcileOnce(t, s, reg, cfg)
	got := mustGet(t, reg, rootfsHost)
	if got.Status != "ready" || got.HoldOp != "" {
		t.Fatalf("the rootfs row was minted held: status %q hold_op %q", got.Status, got.HoldOp)
	}
}

func TestSetRecordRegionRefusesARootfsMove(t *testing.T) {
	s, sqid := rootfsSetup(t)
	if err := CreateRecord(ctx, s, rootfsRecord(sqid, rootfsHost, false)); err != nil {
		t.Fatal(err)
	}
	key := RecordKey(sqid, "shop", rootfsHost)
	stored, _, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"uk", "fleet/pi", ""} {
		wantRootfsMoveError(t, "SetRecordRegion to "+target, SetRecordRegion(ctx, s, sqid, "shop", rootfsHost, target), rootfsHost)
		if got, _, err := s.Get(ctx, key); err != nil || !bytes.Equal(got, stored) {
			t.Fatalf("to %q: the stored record changed: %s, %v", target, got, err)
		}
	}
	// A placement that leaves the instance where it is still succeeds.
	if err := SetRecordRegion(ctx, s, sqid, "shop", rootfsHost, "ie"); err != nil {
		t.Fatalf("same region: %v", err)
	}
}

// TestSetRecordRegionKeepsASizedAppsBoxLabel (#1743, Task 14 review
// ruling a): `carlos apps place` repoints each record with SetRecordRegion,
// which would clear a record's box label on a region change. An app with
// a process size is rootfs (the door refuses any other record, PZ-05), and
// a rootfs record never changes region, so a sized app's labelled record
// keeps its label: every place to another region is refused and leaves the
// stored record byte for byte, and a place onto its own fleet keeps it.
func TestSetRecordRegionKeepsASizedAppsBoxLabel(t *testing.T) {
	s, sqid := rootfsSetup(t)
	rec := rootfsRecord(sqid, rootfsHost, false)
	rec.Region, rec.FleetBox, rec.FleetBoxAt = "fleet/pi", "pi-1", time.Now().UTC().Format(time.RFC3339Nano)
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	key := RecordKey(sqid, "shop", rootfsHost)
	stored, _, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"fleet/big", "ie", ""} {
		wantRootfsMoveError(t, "place onto "+target, SetRecordRegion(ctx, s, sqid, "shop", rootfsHost, target), rootfsHost)
		if got, _, err := s.Get(ctx, key); err != nil || !bytes.Equal(got, stored) {
			t.Fatalf("onto %q: the stored record changed: %s, %v", target, got, err)
		}
	}
	if err := SetRecordRegion(ctx, s, sqid, "shop", rootfsHost, "fleet/pi"); err != nil {
		t.Fatalf("its own fleet: %v", err)
	}
	got, err := GetRecord(ctx, s, sqid, "shop", rootfsHost)
	if err != nil || got.FleetBox != "pi-1" || got.FleetBoxAt != rec.FleetBoxAt {
		t.Fatalf("after a place onto its own fleet: %+v, %v; want it still labelled to pi-1", got, err)
	}
}

// The invariant in one place: WriteRecord refuses a write that changes the
// region of a stored record with a runtime, or gives it a move, whichever
// writer built the body (hostops, a console door, a transition this test
// has not heard of). A write that leaves both alone, and the tombstone,
// pass; a binary record moves as before.
func TestWriteRecordKeepsARootfsRecordInPlace(t *testing.T) {
	s, sqid := rootfsSetup(t)
	if err := CreateRecord(ctx, s, rootfsRecord(sqid, rootfsHost, false)); err != nil {
		t.Fatal(err)
	}
	key := RecordKey(sqid, "shop", rootfsHost)
	write := func(mut func(*Record)) error {
		raw, etag, err := s.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := DecodeRecord(raw)
		if err != nil {
			t.Fatal(err)
		}
		mut(&rec)
		_, _, err = WriteRecord(WithRecordSequence(ctx), s, key, raw, mustJSON(t, rec), etag)
		return err
	}
	refused := map[string]func(*Record){
		"region":      func(r *Record) { r.Region = "uk" },
		"region home": func(r *Record) { r.Region = "" },
		"legacy move": func(r *Record) { r.Move = &MoveState{To: "uk", State: MovePreparing, RequestedAt: time.Now().UTC()} },
		"offline move": func(r *Record) {
			r.Move = &MoveState{Kind: MoveKindOffline, ID: rootfsMoveID, From: "ie", To: "uk", State: OfflineStaging}
		},
	}
	for name, mut := range refused {
		wantRootfsMoveError(t, name, write(mut), rootfsHost)
	}
	if err := write(func(r *Record) { r.Channel = "edge" }); err != nil {
		t.Fatalf("a write that moves nothing: %v", err)
	}
	raw, etag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	tomb, err := TombstoneBody(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteRecord(WithRecordSequence(ctx), s, key, raw, tomb, etag); err != nil {
		t.Fatalf("the tombstone: %v", err)
	}

	bin := rootfsRecord(sqid, "plain.shop.example.com", false)
	bin.Runtime, bin.Hibernate = "", nil
	if err := CreateRecord(ctx, s, bin); err != nil {
		t.Fatal(err)
	}
	if err := SetRecordRegion(ctx, s, sqid, "shop", bin.Host, "uk"); err != nil {
		t.Fatalf("a binary record's region: %v", err)
	}
}

// rootfsRefusalCallers is every function of the package that calls
// seedMoveRefusal: the writes that move a record. Each calls
// rootfsMoveRefusal on the same record. A new move write joins this list,
// and so gets the runtime rule, in the commit that adds it.
var rootfsRefusalCallers = []string{"MoveRequest", "MoveStartTransition", "SetRecordRegion", "offlineBegin"}

// rootfsMoveStartWriters is every function that writes a new MoveState onto
// a record (a move's start), and rootfsRegionWriters every function that
// assigns a record's region. A start is a refusal caller. A region writer
// is SetRecordRegion or a continuation of a move already on the record,
// which no record with a runtime ever carries; WriteRecord refuses the
// write either way.
var (
	rootfsMoveStartWriters = []string{"MoveRequest", "MoveStartTransition", "offlineBegin"}
	rootfsRegionWriters    = []string{"MoveComplete", "MoveFlip", "MoveRollBack", "OfflineAbort", "OfflineFlip", "SetRecordRegion"}
)

func TestEverySeedMoveRefusalSiteRefusesRootfs(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	render := func(e ast.Expr) string {
		var b bytes.Buffer
		if err := printer.Fprint(&b, fset, e); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	seedArgs, rootfsArgs := map[string][]string{}, map[string][]string{}
	var starts, regions []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := fn.Name.Name
			var start, region bool
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					id, ok := n.Fun.(*ast.Ident)
					if !ok || len(n.Args) != 1 {
						return true
					}
					switch id.Name {
					case "seedMoveRefusal":
						seedArgs[name] = append(seedArgs[name], render(n.Args[0]))
					case "rootfsMoveRefusal":
						rootfsArgs[name] = append(rootfsArgs[name], render(n.Args[0]))
					}
				case *ast.AssignStmt:
					for i, lhs := range n.Lhs {
						sel, ok := lhs.(*ast.SelectorExpr)
						if !ok || i >= len(n.Rhs) {
							continue
						}
						switch sel.Sel.Name {
						case "Region":
							region = true
						case "Move":
							if u, ok := n.Rhs[i].(*ast.UnaryExpr); ok {
								if lit, ok := u.X.(*ast.CompositeLit); ok && render(lit.Type) == "MoveState" {
									start = true
								}
							}
						}
					}
				}
				return true
			})
			if start {
				starts = append(starts, name)
			}
			if region {
				regions = append(regions, name)
			}
		}
	}
	var callers []string
	for name, args := range seedArgs {
		callers = append(callers, name)
		for _, a := range args {
			if !slices.Contains(rootfsArgs[name], a) {
				t.Errorf("%s calls seedMoveRefusal(%s) and not rootfsMoveRefusal(%s)", name, a, a)
			}
		}
	}
	for _, list := range []*[]string{&callers, &starts, &regions} {
		sort.Strings(*list)
	}
	pinned := slices.Clone(rootfsRefusalCallers)
	sort.Strings(pinned)
	if !slices.Equal(callers, pinned) {
		t.Errorf("seedMoveRefusal's callers are %v, pinned %v", callers, pinned)
	}
	for _, s := range starts {
		if !slices.Contains(rootfsRefusalCallers, s) {
			t.Errorf("%s starts a move and is not a refusal caller", s)
		}
	}
	if want := sortedClone(rootfsMoveStartWriters); !slices.Equal(starts, want) {
		t.Errorf("move starts are %v, pinned %v", starts, want)
	}
	if want := sortedClone(rootfsRegionWriters); !slices.Equal(regions, want) {
		t.Errorf("region writers are %v, pinned %v", regions, want)
	}
}

func sortedClone(s []string) []string {
	c := slices.Clone(s)
	sort.Strings(c)
	return c
}

// A region under another key spelling is the same field to encoding/json,
// so a body that carries one is refused outright (ErrRecordSequence):
// the guard never has to guess which spelling readers will see.
func TestRootfsMoveGuardRefusesAnAliasedRegion(t *testing.T) {
	s, sqid := rootfsSetup(t)
	if err := CreateRecord(ctx, s, rootfsRecord(sqid, rootfsHost, false)); err != nil {
		t.Fatal(err)
	}
	key := RecordKey(sqid, "shop", rootfsHost)
	raw, etag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "region")
	m["REGION"] = json.RawMessage(`"uk"`)
	body, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = WriteRecord(ctx, s, key, raw, body, etag); !errors.Is(err, ErrRecordSequence) {
		t.Fatalf("REGION: err = %v, want ErrRecordSequence", err)
	}
}

// Round 1 finding 2: a stored body that spells region or move twice
// ("region" and "REGION") reads as the last one, and a sequenced
// write-back re-sorts the keys, which would change what readers see
// while the field maps compare equal. Every field the runtime guard reads
// is alias-protected (protectedKeys is derived from runtimeFields), and the
// refusal runs before the write-back and tombstone exemptions.
func TestRootfsMoveAliasesRefusedOnSequencedWriteBack(t *testing.T) {
	for name, alias := range map[string]string{
		"region": `"region":"uk","REGION":"ie"`,
		"move":   `"region":"ie","move":{"to":"uk","state":"preparing"},"MOVE":null`,
		"host":   `"region":"ie","HOST":"` + rootfsHost + `"`,
	} {
		s, sqid := rootfsSetup(t)
		if err := CreateRecord(ctx, s, rootfsRecord(sqid, rootfsHost, false)); err != nil {
			t.Fatal(err)
		}
		key := RecordKey(sqid, "shop", rootfsHost)
		raw, _, err := s.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(raw, []byte(`"region":"ie"`)) {
			t.Fatalf("stored body has no region: %s", raw)
		}
		putReplace(t, s, key, bytes.Replace(raw, []byte(`"region":"ie"`), []byte(alias), 1))
		stored, etag, err := s.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := WriteRecord(WithRecordSequence(ctx), s, key, stored, stored, etag); !errors.Is(err, ErrRecordSequence) {
			t.Fatalf("%s alias: sequenced write-back = %v, want ErrRecordSequence", name, err)
		}
		tomb, err := TombstoneBody(stored)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := WriteRecord(WithRecordSequence(ctx), s, key, stored, tomb, etag); !errors.Is(err, ErrRecordSequence) {
			t.Fatalf("%s alias: tombstone over an aliased body = %v, want ErrRecordSequence", name, err)
		}
		if got, _, err := s.Get(ctx, key); err != nil || !bytes.Equal(got, stored) {
			t.Fatalf("%s alias: the stored record changed: %s, %v", name, got, err)
		}
	}

	// The legitimate forms still pass: a sequenced write-back of a plain
	// rootfs record (the lifetime fence), then its tombstone.
	s, sqid := rootfsSetup(t)
	if err := CreateRecord(ctx, s, rootfsRecord(sqid, rootfsHost, false)); err != nil {
		t.Fatal(err)
	}
	key := RecordKey(sqid, "shop", rootfsHost)
	raw, etag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteRecord(WithRecordSequence(ctx), s, key, raw, raw, etag); err != nil {
		t.Fatalf("plain sequenced write-back: %v", err)
	}
	raw, etag, err = s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	tomb, err := TombstoneBody(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteRecord(WithRecordSequence(ctx), s, key, raw, tomb, etag); err != nil {
		t.Fatalf("plain tombstone: %v", err)
	}
}
