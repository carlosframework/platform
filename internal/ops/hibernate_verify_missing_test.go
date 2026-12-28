package ops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aws/smithy-go"
	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/seeds"
)

// replicaWithout is a real replica of files 1 to 4 without those named.
func replicaWithout(t *testing.T, gone ...ltx.TXID) string {
	t.Helper()
	dir := t.TempDir()
	dbdoortest.Replicate(t, dir, 4)
	for _, tx := range gone {
		if err := os.Remove(lsfile.NewReplicaClient(dir).LTXFilePath(0, tx, tx)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// A copy with a file missing fails its test the first night: the box's own
// alert rules then fire "Restore test failed" for that instance, and for no
// other. It goes through the real planner, the record and the rules.
func TestVerifyAMissingFileFailsTheSameNight(t *testing.T) {
	const host, whole = "gone.example.com", "whole.example.com"
	fx := newDrillFx(t, host, whole)
	fx.replicaFor[fx.prefix(host)] = replicaWithout(t, 3)
	opened, plans := openReplica, 0
	swap(t, &openReplica, func(ctx context.Context, bucket, prefix, region string) (dbdoor.ReplicaReader, error) {
		rd, err := opened(ctx, bucket, prefix, region)
		if prefix == fx.prefix(host) {
			rd = planCounter{ReplicaReader: rd, plans: &plans}
		}
		return rd, err
	})
	got := fx.run(context.Background(), fx.drill(), fx.routes(host, whole), nil)
	v := got[host]
	if v.Result != dbverify.ResultFailed || v.Reason != ReasonRestoreError || !strings.Contains(v.Detail, "have up to 0000000000000002 but next file starts at 0000000000000004") {
		t.Fatalf("verdict %+v, want failed, %s, naming where the files stop", v, ReasonRestoreError)
	}
	if plans != 2 {
		t.Errorf("%d plans, want a second to confirm the first", plans)
	}
	fx.scratchEmpty()

	now := fx.clock.Now()
	body, err := json.Marshal(dbverify.Merge(nil, "box", now, []string{host, whole}, got))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "verify.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	reading, err := metrics.ReadVerify(path, now)
	if err != nil {
		t.Fatal(err)
	}
	_, events := metrics.Evaluate(metrics.DefaultRules(), metrics.AlertState{V: 1, Box: "box"}, metrics.Observation{At: now, Verify: reading})
	if want := []metrics.Event{{Rule: metrics.RuleFor("verify_failed", host), Firing: true, Value: 1, Box: "box"}}; !slices.Equal(events, want) {
		t.Fatalf("alerts %+v, want %+v", events, want)
	}
}

// listFails answers a level's listing with an error.
type listFails struct {
	dbdoor.ReplicaReader
	level int
	err   error
}

func (r listFails) LTXFiles(ctx context.Context, level int, seek ltx.TXID, meta bool) (ltx.FileIterator, error) {
	if level == r.level {
		return nil, r.err
	}
	return r.ReplicaReader.LTXFiles(ctx, level, seek, meta)
}

// listBreaksOff answers a level's listing with its first file, then an error.
type listBreaksOff struct{ listFails }

func (r listBreaksOff) LTXFiles(ctx context.Context, level int, seek ltx.TXID, meta bool) (ltx.FileIterator, error) {
	itr, err := r.ReplicaReader.LTXFiles(ctx, level, seek, meta)
	if level == r.level {
		itr = &cutListing{FileIterator: itr, err: r.err}
	}
	return itr, err
}

type cutListing struct {
	ltx.FileIterator
	n   int
	err error
}

func (i *cutListing) Next() bool { i.n++; return i.n == 1 && i.FileIterator.Next() }
func (i *cutListing) Err() error { return i.err }

// headerFails answers every open with an error.
type headerFails struct {
	dbdoor.ReplicaReader
	err error
}

func (r headerFails) OpenLTXFile(context.Context, int, ltx.TXID, ltx.TXID, int64, int64) (rc io.ReadCloser, err error) {
	return nil, r.err
}

// Each way a plan can fail, by itself, on a copy with a file missing and on
// a whole one: what the files say is a failed test, and what the storage says
// is storage_unavailable, whichever copy is behind it.
func TestVerifyTellsTheCopyFromTheStorage(t *testing.T) {
	refused := &smithy.OperationError{ServiceID: "S3", OperationName: "ListObjectsV2",
		Err: &smithy.GenericAPIError{Code: "AccessDenied", Message: "Access Denied"}}
	timeout := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	reset := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	unknown := errors.New("words this code has never seen")
	whole := replicaWithout(t)
	badHeader := replicaWithout(t)
	if err := os.WriteFile(lsfile.NewReplicaClient(badHeader).LTXFilePath(0, 4, 4), []byte(strings.Repeat("x", 200)), 0o600); err != nil {
		t.Fatal(err)
	}
	type wrap = func(dbdoor.ReplicaReader) dbdoor.ReplicaReader
	as := func(r dbdoor.ReplicaReader) dbdoor.ReplicaReader { return r }
	fails := func(level int, err error) wrap {
		return func(r dbdoor.ReplicaReader) dbdoor.ReplicaReader { return listFails{r, level, err} }
	}
	cut := func(level int, err error) wrap {
		return func(r dbdoor.ReplicaReader) dbdoor.ReplicaReader { return listBreaksOff{listFails{r, level, err}} }
	}
	header := func(err error) wrap {
		return func(r dbdoor.ReplicaReader) dbdoor.ReplicaReader { return headerFails{r, err} }
	}
	failed := [2]string{dbverify.ResultFailed, ReasonRestoreError}
	storage := [2]string{dbverify.ResultUnverified, ReasonStorageUnavailable}
	for name, c := range map[string]struct {
		dir  string
		wrap wrap
		want [2]string
	}{
		"whole":                           {whole, as, [2]string{dbverify.ResultPassed, ""}},
		"a file missing":                  {replicaWithout(t, 2), as, failed},
		"two files missing":               {replicaWithout(t, 2, 3), as, failed},
		"the first file missing":          {replicaWithout(t, 1), as, failed},
		"the last header is no LTX":       {badHeader, as, failed},
		"uploads refused":                 {whole, fails(0, refused), storage},
		"uploads time out":                {whole, fails(0, timeout), storage},
		"uploads reset":                   {whole, fails(0, reset), storage},
		"uploads fail in unknown words":   {whole, fails(0, unknown), storage},
		"merged files refused":            {whole, fails(1, refused), storage},
		"snapshots refused":               {whole, fails(litestream.SnapshotLevel, refused), storage},
		"uploads break off":               {whole, cut(0, reset), storage},
		"file missing, uploads refused":   {replicaWithout(t, 2), fails(0, refused), storage},
		"file missing, snapshots refused": {replicaWithout(t, 2), fails(litestream.SnapshotLevel, refused), storage},
		"file missing, uploads break off": {replicaWithout(t, 2), cut(0, reset), storage},
		"last header refused":             {whole, header(refused), storage},
		"last header reset":               {whole, header(reset), storage},
		"last header gone":                {whole, header(os.ErrNotExist), [2]string{dbverify.ResultUnverified, ReasonPlanMoved}},
	} {
		t.Run(name, func(t *testing.T) {
			const host = "a.example.com"
			fx := newDrillFx(t, host)
			swap(t, &openReplica, func(context.Context, string, string, string) (dbdoor.ReplicaReader, error) {
				return c.wrap(lsfile.NewReplicaClient(c.dir)), nil
			})
			v := fx.run(context.Background(), fx.drill(), fx.routes(host), nil)[host]
			if got := [2]string{v.Result, v.Reason}; got != c.want {
				t.Fatalf("%v, want %v (%s)", got, c.want, v.Detail)
			}
		})
	}
}

// A first listing that shows a file missing is not a failed test when the
// second shows the copy whole.
func TestVerifyConfirmsAMissingFileOnce(t *testing.T) {
	const host = "a.example.com"
	fx := newDrillFx(t, host)
	lists := 0
	swap(t, &openReplica, func(context.Context, string, string, string) (dbdoor.ReplicaReader, error) {
		return firstListing{lsfile.NewReplicaClient(replicaWithout(t, 3)), lsfile.NewReplicaClient(replicaWithout(t)), &lists}, nil
	})
	if v := fx.run(context.Background(), fx.drill(), fx.routes(host), nil)[host]; !v.OK() || lists != 2 {
		t.Fatalf("after %d listings: %+v, want a pass after two", lists, v)
	}

	// Nor when the plan before it had moved: the second look is the gap's own.
	lists = -1
	swap(t, &openReplica, func(context.Context, string, string, string) (dbdoor.ReplicaReader, error) {
		return movedFirst{firstListing{lsfile.NewReplicaClient(replicaWithout(t, 3)), lsfile.NewReplicaClient(replicaWithout(t)), &lists}}, nil
	})
	if v := fx.run(context.Background(), fx.drill(), fx.routes(host), nil)[host]; !v.OK() || lists != 2 {
		t.Fatalf("a moved plan, then a file missing once: %d, %+v, want a pass at 2", lists, v)
	}
}

// firstListing reads one replica for the first listing of the uploads and
// what follows it, and another from the second on.
type firstListing struct {
	first, then dbdoor.ReplicaReader
	lists       *int
}

func (r firstListing) at() dbdoor.ReplicaReader {
	if *r.lists < 2 {
		return r.first
	}
	return r.then
}

func (r firstListing) LTXFiles(ctx context.Context, level int, seek ltx.TXID, meta bool) (ltx.FileIterator, error) {
	if level == 0 {
		*r.lists++
	}
	return r.at().LTXFiles(ctx, level, seek, meta)
}

func (r firstListing) OpenLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, off, size int64) (io.ReadCloser, error) {
	return r.at().OpenLTXFile(ctx, level, lo, hi, off, size)
}

// movedFirst is a firstListing that begins with a whole copy whose last file
// goes between its listing and its header's read.
type movedFirst struct{ firstListing }

func (r movedFirst) at() dbdoor.ReplicaReader {
	if *r.lists == 0 {
		return r.then
	}
	return r.firstListing.at()
}

func (r movedFirst) LTXFiles(ctx context.Context, level int, seek ltx.TXID, meta bool) (ltx.FileIterator, error) {
	if level == 0 {
		*r.lists++
	}
	return r.at().LTXFiles(ctx, level, seek, meta)
}

func (r movedFirst) OpenLTXFile(ctx context.Context, level int, lo, hi ltx.TXID, off, size int64) (io.ReadCloser, error) {
	if *r.lists == 0 {
		return nil, os.ErrNotExist
	}
	return r.at().OpenLTXFile(ctx, level, lo, hi, off, size)
}

// An aborted import's copy is deleted file by file, so what is left of it is
// no failed test. That is said only of a row behind the import's gate, which
// serves nobody: every instance that is served is tested, whatever an old
// record says of its import, and so is a gated one whose import goes on.
func TestVerifyOnlyAGatedAbortedImportIsNotTested(t *testing.T) {
	const host = "a.example.com"
	failed := [2]string{dbverify.ResultFailed, ReasonRestoreError}
	skipped := [2]string{dbverify.ResultUnverified, ReasonImportAborted}
	for name, c := range map[string]struct {
		gate, state string
		gone        ltx.TXID
		want        [2]string
	}{
		"aborted, files going":         {"hash", seeds.StateAborted, 3, skipped},
		"aborted, no first file":       {"hash", seeds.StateAborted, 1, skipped},
		"aborted, the gate closed":     {registry.ImportGateClosed, seeds.StateAborted, 3, skipped},
		"refused after its swap":       {"hash", seeds.StateRefused, 3, skipped},
		"served, its record refused":   {"", seeds.StateRefused, 3, failed},
		"refused, the gate closed":     {registry.ImportGateClosed, seeds.StateRefused, 3, skipped},
		"rolled back":                  {registry.ImportGateClosed, seeds.StateRolledBack, 3, skipped},
		"rolled back, the gate a hash": {"hash", seeds.StateRolledBack, 3, skipped},
		"placed, not committed":        {"hash", seeds.StatePlaced, 3, failed},
		"committed":                    {"", seeds.StateCommitted, 3, failed},
		"committed while the run ran":  {"hash", seeds.StateCommitted, 3, failed},
		"served, its record aborted":   {"", seeds.StateAborted, 3, failed},
		"served, its record goes back": {"", seeds.StateRolledBack, 3, failed},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newRunFx(t)
			fx.putRecord(fxAccount, host, fxCreated, func(r *provision.Record) {
				r.Seed = &provision.SeedSource{ID: "sd_aaaaaaaaaaaaaaaaaaaaaaaaaa", Kind: seeds.KindImport, State: c.state}
			})
			fx.addRoute(registry.Route{Host: host, Kind: "instance", Hibernate: true, ImportGate: c.gate})
			fx.replicaFor[fx.prefix(host)] = replicaWithout(t, c.gone)
			reg, err := registry.Open(fx.regPath)
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			v := fx.run(context.Background(), fx.drill(), mustHibernating(t, reg), nil)[host]
			if got := [2]string{v.Result, v.Reason}; got != c.want {
				t.Fatalf("%v, want %v (%s)", got, c.want, v.Detail)
			}
		})
	}
	t.Run("aborted during the test", func(t *testing.T) {
		fx := newDrillFx(t, host)
		fx.replicaFor[fx.prefix(host)] = replicaWithout(t, 3)
		fx.onList[fx.prefix(host)] = func() {
			fx.putRecord(fxAccount, host, fxCreated, func(r *provision.Record) {
				r.Seed = &provision.SeedSource{ID: "seed1", Kind: seeds.KindImport, State: seeds.StateAborted}
			})
		}
		routes := fx.routes(host)
		routes[0].Gated = true
		if v := fx.run(context.Background(), fx.drill(), routes, nil)[host]; !v.Unverified() || v.Reason != ReasonRecordChanged {
			t.Fatalf("%+v, want unverified, %s", v, ReasonRecordChanged)
		}
	})
}

// Three nights running of import_aborted raise "Restore test not running",
// with its reason, so an abort stuck behind its gate is heard about.
func TestVerifyThreeNightsOfAnAbortedImportAlert(t *testing.T) {
	const host = "a.example.com"
	night := map[string]dbverify.Verdict{host: {Result: dbverify.ResultUnverified, Reason: ReasonImportAborted}}
	var rec *dbverify.Record
	state := metrics.AlertState{V: 1, Box: "box"}
	for n := 1; n <= 3; n++ {
		now := fxCreated.Add(time.Duration(n) * 24 * time.Hour)
		rec = dbverify.Merge(rec, "box", now, []string{host}, night)
		v := rec.Hosts[host]
		var events []metrics.Event
		state, events = metrics.Evaluate(metrics.DefaultRules(), state, metrics.Observation{At: now, Verify: &metrics.VerifyReading{Box: "box", Hosts: []string{host},
			UnverifiedStreak: map[string]int{host: v.UnverifiedRuns}, UnverifiedReason: map[string]string{host: v.Reason}}})
		if n < 3 && len(events) != 0 {
			t.Fatalf("night %d: %+v, want nothing yet", n, events)
		}
		if n == 3 && (len(events) != 1 || events[0].Rule != metrics.RuleFor("verify_unverified", host) || events[0].Value != alerting.VerifyReasonValue(ReasonImportAborted) || events[0].Value == 0) {
			t.Fatalf("night 3: %+v, want verify_unverified with its reason", events)
		}
	}
}
