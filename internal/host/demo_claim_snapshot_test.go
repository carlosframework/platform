//go:build linux

package host

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
)

func TestDemoClaimSnapshotAdapterWAL(t *testing.T) {
	f := newClaimFixture(t)
	f.work.Action = "export"
	dd := t.TempDir()
	dbPath := provision.NestedDBPath(dd, f.work.Demo.Host)
	if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, query := range []string{"PRAGMA journal_mode=WAL", "PRAGMA wal_autocheckpoint=0", "CREATE TABLE items(value TEXT)", "PRAGMA wal_checkpoint(TRUNCATE)", "INSERT INTO items VALUES ('committed in WAL')"} {
		if _, err = db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	hash := func(path string) string {
		b, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		return fmt.Sprintf("%x", sha256.Sum256(b))
	}
	beforeDB, beforeWAL := hash(dbPath), hash(dbPath+"-wal")
	if err = f.w.holdDemoClaim(t.Context(), f.work); err != nil {
		t.Fatal(err)
	}
	rt, err := f.w.claimRoute(f.work)
	if err != nil {
		t.Fatal(err)
	}
	rt.DBPath = dbPath
	scratch := t.TempDir()
	calls, closed := 0, 0
	mutateSource := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/demo-snapshot/close" {
			closed++
			if err := os.RemoveAll(filepath.Join(scratch, "work")); err != nil {
				t.Error(err)
			}
			w.WriteHeader(204)
			return
		}
		if r.URL.Path != "/demo-snapshot" {
			t.Error(r.URL.Path)
			w.WriteHeader(404)
			return
		}
		calls++
		mr, e := r.MultipartReader()
		if e != nil {
			t.Error(e)
			w.WriteHeader(400)
			return
		}
		part, e := mr.NextPart()
		if e != nil {
			t.Error(e)
			return
		}
		var meta struct {
			Demo                    any `json:"demo"`
			OperationID, TransferID string
			DBBytes, WALBytes       int64
		}
		if e = json.NewDecoder(part).Decode(&meta); e != nil || part.FormName() != "metadata" || meta.OperationID != f.work.ID {
			t.Errorf("metadata %v %v", meta, e)
			return
		}
		work := filepath.Join(scratch, "work")
		os.Mkdir(work, 0700)
		for _, name := range []string{"db", "wal"} {
			part, e = mr.NextPart()
			if e != nil || part.FormName() != name || part.FileName() != "" {
				t.Error("bad multipart", e)
				return
			}
			base := "snapshot.db"
			want := meta.DBBytes
			if name == "wal" {
				base += "-wal"
				want = meta.WALBytes
			}
			out, e := os.Create(filepath.Join(work, base))
			if e != nil {
				t.Error(e)
				return
			}
			n, e := io.Copy(out, part)
			out.Close()
			if e != nil || n != want {
				t.Error("bad byte count", n, want, e)
				return
			}
		}
		if _, e = mr.NextPart(); e != io.EOF {
			t.Error("extra part", e)
			return
		}
		if e = democlaim.RunSnapshotWorkerIn(t.Context(), work); e != nil {
			t.Error(e)
			w.WriteHeader(422)
			return
		}
		raw, e := os.ReadFile(filepath.Join(work, "result.json"))
		if e != nil {
			t.Error(e)
			return
		}
		var result democlaim.Snapshot
		if e = json.Unmarshal(raw, &result); e != nil {
			t.Error(e)
			return
		}
		if mutateSource {
			if e := os.Chtimes(dbPath, time.Now(), time.Now().Add(time.Second)); e != nil {
				t.Error(e)
			}
		}
		w.Header().Set(democlaim.SnapshotBytesHeader, strconv.FormatInt(result.Bytes, 10))
		w.Header().Set(democlaim.SnapshotSHA256Header, result.SHA256)
		out, e := os.Open(filepath.Join(work, "snapshot.db"))
		if e != nil {
			t.Error(e)
			return
		}
		defer out.Close()
		io.Copy(w, out)
	}))
	defer server.Close()
	root := &instancectl.Client{Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}}
	f.w.wireDemoClaimSnapshot(root, dd)
	snapshot, err := f.w.claimSnapshot(t.Context(), f.work, *rt)
	if err != nil {
		t.Fatal(err)
	}
	result := filepath.Join(t.TempDir(), "snapshot.db")
	out, err := os.Create(result)
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(out, snapshot.Body)
	out.Close()
	if err != nil || n != snapshot.Bytes || hash(result) != snapshot.SHA256 {
		t.Fatal("snapshot mismatch", err)
	}
	if err = snapshot.Body.Close(); err != nil {
		t.Fatal(err)
	}
	resultDB, err := sql.Open("sqlite", "file:"+result+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer resultDB.Close()
	var value string
	if err = resultDB.QueryRow("SELECT value FROM items").Scan(&value); err != nil || value != "committed in WAL" {
		t.Fatal(value, err)
	}
	if hash(dbPath) != beforeDB || hash(dbPath+"-wal") != beforeWAL {
		t.Fatal("source changed")
	}
	if calls != 1 || closed != 1 {
		t.Fatal("transport or cleanup omitted", calls, closed)
	}
	for _, fault := range []string{"unquiesced", "uncertain", "unheld", "wrongPath", "symlink"} {
		t.Run(fault, func(t *testing.T) {
			route := *rt
			switch fault {
			case "unquiesced":
				f.act.quiet = false
				defer func() { f.act.quiet = true }()
			case "uncertain":
				f.act.uncertain = true
				defer func() { f.act.uncertain = false }()
			case "unheld":
				route.HoldOp = ""
			case "wrongPath":
				route.DBPath = filepath.Join(dd, "credentials")
			case "symlink":
				os.Rename(dbPath+"-wal", dbPath+"-saved")
				os.Symlink(dbPath+"-saved", dbPath+"-wal")
				defer func() { os.Remove(dbPath + "-wal"); os.Rename(dbPath+"-saved", dbPath+"-wal") }()
			}
			if got, e := f.w.claimSnapshot(t.Context(), f.work, route); e == nil {
				got.Body.Close()
				t.Fatal("unsafe source reached root")
			}
			if calls != 1 {
				t.Fatal("refusal contacted root")
			}
		})
	}
	t.Run("sourceChangedDuringTransfer", func(t *testing.T) {
		mutateSource = true
		if got, e := f.w.claimSnapshot(t.Context(), f.work, *rt); e == nil {
			got.Body.Close()
			t.Fatal("source mutation ignored")
		}
		if calls != 2 || closed != 2 {
			t.Fatal("failed source verification did not close root response", calls, closed)
		}
	})
}

func TestDemoClaimSnapshotProductionCapability(t *testing.T) {
	f := newClaimFixture(t)
	f.w.wireDemoClaimSnapshot(&instancectl.Client{}, t.TempDir())
	f.w.ready = demobuild.WorkerReady{ClaimCapability: democlaim.Capability}
	if !demoClaimSnapshotWired || f.w.demoHeartbeat(time.Now()).ClaimCapability != democlaim.Capability {
		t.Fatal("production wiring does not advertise")
	}
	for _, piece := range []string{"activator", "freeze", "snapshot", "root"} {
		t.Run(piece, func(t *testing.T) {
			oldAct, oldFreeze, oldSnapshot, oldReady := f.w.claimActivator, f.w.claimFreeze, f.w.claimSnapshot, f.w.ready
			defer func() {
				f.w.claimActivator, f.w.claimFreeze, f.w.claimSnapshot, f.w.ready = oldAct, oldFreeze, oldSnapshot, oldReady
			}()
			switch piece {
			case "activator":
				f.w.claimActivator = nil
			case "freeze":
				f.w.claimFreeze = nil
			case "snapshot":
				f.w.claimSnapshot = nil
			case "root":
				f.w.ready.ClaimCapability = ""
			}
			if got := f.w.demoHeartbeat(time.Now()).ClaimCapability; strings.TrimSpace(got) != "" {
				t.Fatal("incomplete wiring advertised", got)
			}
		})
	}
}
