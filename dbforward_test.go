package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbreads"
)

// These feed readDBForward crafted line streams, sealed with real keys:
// unit tests of the CLI's half (dbforward_e2e_test.go runs the binary).

const fwdID = "dbr_aaaaaaaaaaaaaaaaaaaaaaaaaa"

// stream builds a reads-route body: admitted, picked, the chunks, then end.
type stream struct {
	t   *testing.T
	pub *ecdh.PublicKey
	buf bytes.Buffer
}

func newStream(t *testing.T, key *ecdh.PrivateKey) *stream {
	s := &stream{t: t, pub: key.PublicKey()}
	s.line(dbreads.Line{Admitted: fwdID})
	s.line(dbreads.Line{Picked: "uk-1"})
	return s
}

func (s *stream) line(l dbreads.Line) {
	b, _ := json.Marshal(l)
	s.buf.Write(append(b, '\n'))
}

func (s *stream) chunk(seq int64, last bool, plain []byte) {
	sealed, err := dbreads.SealChunk(s.pub, fwdID, seq, dbreads.StreamRows, last, plain)
	if err != nil {
		s.t.Fatal(err)
	}
	s.line(dbreads.Line{Chunk: seq, Data: sealed})
}

func (s *stream) result(state, code string, last int64, sum dbreads.Summary) {
	sealed, _ := dbreads.SealSummary(s.pub, fwdID, sum)
	s.line(dbreads.Line{Result: &dbreads.Result{State: state, Code: code, LastSeq: last, Sealed: sealed}})
}

func summaryOf(rows string) dbreads.Summary {
	h := sha256.Sum256([]byte(rows))
	return dbreads.Summary{TXID: 7, At: time.Date(2026, 10, 7, 14, 0, 0, 0, time.UTC), Bytes: int64(len(rows)), SHA256: hex.EncodeToString(h[:])}
}

func readFwd(t *testing.T, s *stream, key *ecdh.PrivateKey) (dbForwardAnswer, string, error) {
	t.Helper()
	var status bytes.Buffer
	ans, err := readDBForward(context.Background(), &s.buf, key, "shop.example.com", "uk", &status)
	return ans, status.String(), err
}

func TestForwardedQueryPrintsOnlyACheckedAnswer(t *testing.T) {
	t.Parallel()
	key, _ := dbreads.NewReplyKey()
	s := newStream(t, key)
	s.chunk(1, false, []byte("n\n"))
	s.chunk(2, true, []byte("30\n"))
	s.result(dbreads.StateDone, "", 2, summaryOf("n\n30\n"))
	ans, status, err := readFwd(t, s, key)
	if err != nil || string(ans.rows) != "n\n30\n" || ans.summary.TXID != 7 {
		t.Fatalf("%q %v", ans.rows, err)
	}
	if status != fmt.Sprintf(dbfReading, "shop.example.com", "uk")+"\n" {
		t.Fatalf("status %q", status)
	}
}

// T11's unit half (codex 6): a dropped or bad last chunk and a summary that
// does not add up each print nothing.
func TestForwardedQueryRefusesAnAnswerThatDoesNotCheckOut(t *testing.T) {
	t.Parallel()
	unchecked := fmt.Sprintf(dbfUnchecked, "uk")
	for name, build := range map[string]func(s *stream){
		"the last chunk dropped": func(s *stream) {
			s.chunk(1, false, []byte("n\n"))
			s.result(dbreads.StateDone, "", 2, summaryOf("n\n30\n"))
		},
		"the last chunk not sealed as last": func(s *stream) {
			s.chunk(1, false, []byte("n\n"))
			s.chunk(2, false, []byte("30\n"))
			s.result(dbreads.StateDone, "", 2, summaryOf("n\n30\n"))
		},
		"a hash mismatch": func(s *stream) {
			s.chunk(1, true, []byte("n\n31\n"))
			s.result(dbreads.StateDone, "", 1, summaryOf("n\n30\n"))
		},
		"a chunk out of order": func(s *stream) {
			s.chunk(2, true, []byte("30\n"))
			s.result(dbreads.StateDone, "", 1, summaryOf("30\n"))
		},
	} {
		key, _ := dbreads.NewReplyKey()
		s := newStream(t, key)
		build(s)
		ans, _, err := readFwd(t, s, key)
		if err == nil || err.Error() != unchecked || ans.rows != nil {
			t.Errorf("%s: %q, %v", name, ans.rows, err)
		}
	}
}

func TestForwardedQueryEndsWithoutAResult(t *testing.T) {
	t.Parallel()
	key, _ := dbreads.NewReplyKey()
	s := newStream(t, key)
	s.chunk(1, false, []byte("n\n"))
	if _, _, err := readFwd(t, s, key); err == nil || err.Error() != fmt.Sprintf(dbfUnfinished, "shop.example.com", "uk") {
		t.Fatalf("no result: %v", err)
	}
	key2, _ := dbreads.NewReplyKey()
	s2 := &stream{t: t, pub: key2.PublicKey()}
	s2.line(dbreads.Line{Admitted: fwdID})
	s2.line(dbreads.Line{Wait: dbreads.WaitPickup})
	s2.line(dbreads.Line{Ended: dbreads.EndedNotPicked})
	if _, _, err := readFwd(t, s2, key2); err == nil || err.Error() != fmt.Sprintf(dbfNotPicked, "uk") {
		t.Fatalf("not picked: %v", err)
	}
}

func TestForwardedQueryMapsEveryCode(t *testing.T) {
	t.Parallel()
	host := "shop.example.com"
	for code, want := range map[string]string{
		dbreads.CodeTooLarge:          fmt.Sprintf(dbfTooLarge, host, "3.0GB", "2.0GB", "uk"),
		dbreads.CodeNoRoom:            fmt.Sprintf(dbfNoRoom, "uk", host),
		dbreads.CodeTimeout:           dbfTimeout,
		dbreads.CodeSQLError:          "no such table: nope",
		dbreads.CodeNothingReplicated: dbRestoreError(host, dbdoorErrNothing()).Error(),
		dbreads.CodeChangedTwice:      dbRestoreError(host, errVanished()).Error(),
		dbreads.CodeInterrupted:       fmt.Sprintf(dbfUnfinished, host, "uk"),
	} {
		key, _ := dbreads.NewReplyKey()
		s := newStream(t, key)
		sum := dbreads.Summary{Restored: 3 << 30, Cap: 2 << 30, Error: "no such table: nope"}
		s.result(dbreads.StateFailed, code, 0, sum)
		if _, _, err := readFwd(t, s, key); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", code, err, want)
		}
	}
	for code, want := range map[string]string{
		dbreads.CodeRecordChanged: fmt.Sprintf(dbfChanged, host),
		dbreads.CodeMoving:        fmt.Sprintf(dbfMovingCLI, host),
	} {
		key, _ := dbreads.NewReplyKey()
		s := newStream(t, key)
		s.result(dbreads.StateRefused, code, 0, dbreads.Summary{})
		if _, _, err := readFwd(t, s, key); err == nil || err.Error() != want {
			t.Errorf("%s: %v", code, err)
		}
	}
}

func TestForwardedQueryOutputCapPrintsTheRows(t *testing.T) {
	t.Parallel()
	key, _ := dbreads.NewReplyKey()
	s := newStream(t, key)
	s.chunk(1, true, []byte("cut"))
	s.result(dbreads.StateDone, dbreads.CodeOutputCap, 1, summaryOf("cut"))
	ans, _, err := readFwd(t, s, key)
	if err != nil || !ans.capped || string(ans.rows) != "cut" {
		t.Fatalf("%+v %v", ans, err)
	}
}

// Review Focus 2: a full-size chunk line, about 350 KiB, is read.
func TestForwardedQueryReadsAFullSizeChunkLine(t *testing.T) {
	t.Parallel()
	key, _ := dbreads.NewReplyKey()
	rows := strings.Repeat("x", dbreads.ChunkBytes)
	s := newStream(t, key)
	s.chunk(1, false, []byte(rows))
	s.chunk(2, true, nil)
	s.result(dbreads.StateDone, "", 2, summaryOf(rows))
	ans, _, err := readFwd(t, s, key)
	if err != nil || len(ans.rows) != dbreads.ChunkBytes {
		t.Fatalf("%d bytes, %v", len(ans.rows), err)
	}
}

// Review Focus 1: Ctrl-C mid-stream is "stopped", with nothing printed.
func TestForwardedQueryCtrlCPrintsNothing(t *testing.T) {
	t.Parallel()
	key, _ := dbreads.NewReplyKey()
	s := newStream(t, key)
	s.chunk(1, false, []byte("n\n"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var status bytes.Buffer
	ans, err := readDBForward(ctx, &cutReader{r: &s.buf}, key, "shop.example.com", "uk", &status)
	if err == nil || err.Error() != "stopped" || ans.rows != nil {
		t.Fatalf("%q %v", ans.rows, err)
	}
}

// Plan review finding 37: what the CLI holds before a result is bounded by
// count as well as bytes, and a malformed chunk is refused before it is
// kept. Each stream is otherwise one the CLI would accept, so each case is
// red under its own mutation of dbfChunkBound.admit: drop the size floor
// ("a chunk shorter than its seal" then ends DBF-12, the stream having no
// result, instead of DBF-13 at once); drop the empty-chunk rule or the
// count bound (the stream then opens and prints).
func TestForwardedQueryBoundsChunkCountAndSize(t *testing.T) {
	t.Parallel()
	key, _ := dbreads.NewReplyKey()
	unchecked := fmt.Sprintf(dbfUnchecked, "uk")
	many := newDBFChunkBound(dbreads.MaxOutputBytes, dbreads.ChunkBytes).maxChunks + 1
	for name, write := range map[string]func(s *stream){
		"a chunk shorter than its seal": func(s *stream) {
			s.line(dbreads.Line{Chunk: 1, Data: []byte("short")})
		},
		"a chunk after an empty one": func(s *stream) {
			s.chunk(1, false, nil)
			s.chunk(2, true, []byte("n\n"))
			s.result(dbreads.StateDone, "", 2, summaryOf("n\n"))
		},
		"more chunks than a read can make": func(s *stream) {
			for seq := int64(1); seq <= many; seq++ {
				s.chunk(seq, seq == many, []byte("x"))
			}
			s.result(dbreads.StateDone, "", many, summaryOf(strings.Repeat("x", int(many))))
		},
	} {
		s := newStream(t, key)
		write(s)
		var status bytes.Buffer
		if _, err := readDBForward(context.Background(), &s.buf, key, "shop.example.com", "uk", &status); err == nil || err.Error() != unchecked {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Plan review finding 36: SQL that JSON would rewrite is refused before
// anything is sent. Mutation: drop the check (red: the request goes out).
func TestForwardedQueryRefusesSQLThatIsNotUTF8(t *testing.T) {
	t.Parallel()
	var sent atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Store(true)
		http.Error(w, "no", http.StatusTeapot)
	}))
	defer ts.Close()
	target := dbTarget{sess: &apiSession{c: newConsoleClient(ts.URL, "tok"), console: ts.URL}, acct: apiAcct{Seg: "acme"},
		app: "shop", host: "shop.example.com"}
	for _, q := range []string{"SELECT '\xff'", "SELECT '�'"} {
		err := dbQueryForward(context.Background(), target, q, dbdoor.Forward{Region: "uk", Ops: []string{dbreads.OpQuery}})
		if err == nil || err.Error() != fmt.Sprintf(dbfNotUTF8, "uk") {
			t.Errorf("%q: %v", q, err)
		}
	}
	if sent.Load() {
		t.Fatal("a query JSON would rewrite was sent")
	}
}

// cutReader ends like a connection the context closed.
type cutReader struct{ r *bytes.Buffer }

func (c *cutReader) Read(p []byte) (int, error) {
	if c.r.Len() == 0 {
		return 0, context.Canceled
	}
	return c.r.Read(p)
}

// The errors the in-region restore answers with, for the mapping test.
func dbdoorErrNothing() error { return dbdoor.ErrNothingReplicated }

func errVanished() error { return os.ErrNotExist }
