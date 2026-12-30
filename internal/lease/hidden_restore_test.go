package lease

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
)

var hiddenAt50 = with(aheadAt50,
	hf{0, 41, 41, takeover, 0, 3, 'n'}, hf{0, 42, 42, takeover + 1, 0, 1, 'n'})

// Every way a database is restored here asks, and a refusal is an
// ErrNoRestorableBackup that leaves nothing on disk.
func TestARestoreOfHiddenFilesIsRefused(t *testing.T) {
	ctx := context.Background()
	r := hfStore(t, hiddenAt50)
	old, oldProve := verifyReplicaClient, proveReplicaClient
	defer func() { verifyReplicaClient, proveReplicaClient = old, oldProve }()
	verifyReplicaClient = func(context.Context, string, string, string) (litestream.ReplicaClient, error) { return r, nil }
	proveReplicaClient = func(context.Context, string, string, string) (litestream.ReplicaClient, error) { return r, nil }
	for name, restore := range map[string]func(dir string) error{
		"the newest": func(dir string) error {
			_, err := restoreFrom(ctx, r, filepath.Join(dir, "o.db"), 0)
			return err
		},
		"a transaction": func(dir string) error {
			_, err := restoreFrom(ctx, r, filepath.Join(dir, "o.db"), 50)
			return err
		},
		"a wake": func(dir string) error {
			_, err := restoreResolved(ctx, Resolved{Client: r}, filepath.Join(dir, "o.db"), func() error { t.Error("a refused wake cleared the box"); return nil })
			return err
		},
		"a trial restore": func(dir string) error { return ProveRestore(ctx, "b", "one.example", "r", dir, "o") },
		"a move's landing": func(dir string) error {
			return ProveRestoreAt(ctx, "b", "one.example", "r", filepath.Join(dir, "o.db"), 50)
		},
		"the drill": func(dir string) error {
			_, err := VerifyReaderAt(ctx, r, "one.example", dir, 50)
			return err
		},
		"a verify": func(dir string) error {
			_, err := VerifyReplica(ctx, "b", "one.example", "r", dir)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			err := restore(dir)
			if !errors.Is(err, ErrHiddenFiles) || !errors.Is(err, ErrNoRestorableBackup) {
				t.Fatalf("got %v", err)
			}
			if left, _ := os.ReadDir(dir); len(left) > 0 {
				t.Errorf("it left %v", left)
			}
		})
	}
}

// What it costs before a restore of a replica that is well: the listing the
// restore reads anyway, the snapshot's header, and one for each file that
// arrived after the snapshot was made. The restore reads the same listing.
func TestTheHiddenCheckReadsLittle(t *testing.T) {
	ctx := context.Background()
	files := []hf{{0, 1, 1, 0, 0, 3, 'a'}, {snap, 1, 400, 400, 0, 3, 'S'}, {1, 1, 400, 399, 430, 3, 'a'}, {0, 401, 401, 500, 0, 1, 'a'}}
	for i := 2; i <= 400; i++ {
		files = append(files, hf{0, ltx.TXID(i), ltx.TXID(i), i - 1, 0, 1, 'a'})
	}
	r := hfStore(t, files)
	if err := CheckRestore(ctx, r, 0); err != nil {
		t.Fatal(err)
	}
	if r.lists != 10 || r.opens != 2 {
		t.Errorf("%d listings and %d reads, want 10 and 2", r.lists, r.opens)
	}
	r.lists = 0
	if ok, err := restoreFrom(ctx, r, filepath.Join(t.TempDir(), "o.db"), 0); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if r.lists != 10 {
		t.Errorf("a restore listed %d times, want 10", r.lists)
	}
}

// A file that can't be read is no verdict: the restore fails, and the next
// one asks again. A file whose bytes are not a backup file is a verdict,
// since asking again can't help.
func TestTheHiddenCheckCannotRead(t *testing.T) {
	ctx := context.Background()
	out := func() string { return filepath.Join(t.TempDir(), "o.db") }
	down := errors.New("no route to host")
	for _, at := range []string{"1-50", "41-41"} {
		r := hfStore(t, hiddenAt50)
		r.fail = map[string]error{at: down}
		if ok, err := restoreFrom(ctx, r, out(), 0); ok || !errors.Is(err, down) || errors.Is(err, ErrNoRestorableBackup) {
			t.Errorf("%s unreadable: %v, %v", at, ok, err)
		}
		r.fail = nil
		if _, err := restoreFrom(ctx, r, out(), 0); !errors.Is(err, ErrHiddenFiles) {
			t.Errorf("%s readable again: %v", at, err)
		}
	}
	other, err := os.ReadFile(hfStore(t, hiddenAt50).LTXFilePath(0, 40, 40))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		raw  string
		want error
	}{{"short", ErrShortBackupFile}, {string(make([]byte, 4096)), ErrNotABackupFile},
		{ltx.Magic + string(make([]byte, 4096)), ErrNotABackupFile}, {string(other), ErrNotABackupFile}} {
		r := hfStore(t, hiddenAt50)
		p := r.LTXFilePath(0, 41, 41)
		if err := os.WriteFile(p, []byte(tc.raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, sec(takeover), sec(takeover)); err != nil {
			t.Fatal(err)
		}
		if ok, err := restoreFrom(ctx, r, out(), 0); ok || !errors.Is(err, tc.want) || !errors.Is(err, ErrNoRestorableBackup) {
			t.Errorf("%d bytes: %v, %v", len(tc.raw), ok, err)
		}
	}
	// A read the caller stopped.
	r := hfStore(t, hiddenAt50)
	stopped, stop := context.WithCancel(ctx)
	stop()
	if ok, err := restoreFrom(stopped, r, out(), 0); ok || errors.Is(err, ErrNoRestorableBackup) {
		t.Errorf("stopped: %v, %v", ok, err)
	}
}

// v3Beside is a replica that also holds litestream v0.3 files.
type v3Beside struct{ *hfReplica }

func (v3Beside) GenerationsV3(context.Context) ([]string, error) {
	return []string{"0123456789abcdef"}, nil
}
func (v3Beside) SnapshotsV3(context.Context, string) ([]litestream.SnapshotInfoV3, error) {
	return nil, nil
}
func (v3Beside) WALSegmentsV3(context.Context, string) ([]litestream.WALSegmentInfoV3, error) {
	return nil, nil
}
func (v3Beside) OpenSnapshotV3(context.Context, string, int) (io.ReadCloser, error) {
	return nil, os.ErrNotExist
}
func (v3Beside) OpenWALSegmentV3(context.Context, string, int, int64) (io.ReadCloser, error) {
	return nil, os.ErrNotExist
}

// Not judged: a replica with v0.3 files beside, and a storage generation.
func TestWhatTheHiddenCheckLeavesAlone(t *testing.T) {
	ctx := context.Background()
	r := hfStore(t, hiddenAt50)
	if ok, err := restoreFrom(ctx, v3Beside{r}, filepath.Join(t.TempDir(), "o.db"), 0); err != nil || !ok {
		t.Errorf("beside v0.3 files: %v, %v", ok, err)
	}
	if ok, err := RestoreTake(ctx, filepath.Join(t.TempDir(), "o.db"), &Take{reader: r}); err != nil || !ok {
		t.Errorf("a storage generation: %v, %v", ok, err)
	}
	// And a restore still takes the v0.3 path where there is one.
	if _, ok := listed(v3Beside{r}, nil).(litestream.ReplicaClientV3); !ok {
		t.Error("the judged client hides the v0.3 files")
	}
	if _, ok := listed(readOnlyClient{rd: r}, nil).(litestream.ReplicaClientV3); ok {
		t.Error("the judged client offers v0.3 files there are none of")
	}
}

// A move copies the backup, and the copy's files are all as new as the copy. So
// what the landing would refuse is refused before the instance is taken offline,
// also where the store says that the files were there before the snapshot.
func TestAMoveIsJudgedAsItsLanding(t *testing.T) {
	ctx := context.Background()
	copied := func(files []hf) []hf {
		out := append([]hf{}, files...)
		for i := range out {
			out[i].stored = 9000
		}
		return out
	}
	// One box, whose clock ran ahead until just before its snapshot.
	ahead := []hf{{0, 1, 1, 0, 0, 3, 'a'}, {0, 2, 2, 90, 10, 1, 'a'}, {snap, 1, 2, 20, 0, 3, 'S'}, {0, 3, 3, 30, 0, 1, 'a'}}
	for name, tc := range map[string]struct {
		files   []hf
		refused bool
	}{"a clock that ran ahead": {ahead, true}, "two boxes": {hiddenAt50, true}, "one box": {aheadAt50, false}} {
		home, away := checkMoved(ctx, hfStore(t, tc.files)), CheckRestore(ctx, hfStore(t, copied(tc.files)), 0)
		if errors.Is(home, ErrHiddenFiles) != tc.refused || errors.Is(away, ErrHiddenFiles) != tc.refused || !tc.refused && (home != nil || away != nil) {
			t.Errorf("%s: refused at home %v, at the landing %v, want %v", name, home, away, tc.refused)
		}
	}
	if err := CheckRestore(ctx, hfStore(t, ahead), 0); err != nil {
		t.Errorf("a start of it: %v", err)
	}
}

// An empty file can't be read by range. It is a file that lost what it held, and
// not a store that is down.
func TestTheHiddenCheckOfAnEmptyFile(t *testing.T) {
	r := hfStore(t, hiddenAt50)
	if err := os.Truncate(r.LTXFilePath(0, 41, 41), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(r.LTXFilePath(0, 41, 41), sec(takeover), sec(takeover)); err != nil {
		t.Fatal(err)
	}
	r.fail = map[string]error{"41-41": errors.New("416: the range can't be satisfied")}
	if err := CheckRestore(context.Background(), r, 0); !errors.Is(err, ErrShortBackupFile) {
		t.Errorf("got %v", err)
	}
}
