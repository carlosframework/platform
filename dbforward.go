// dbforward.go is the CLI's half of a forwarded `carlos db query` (spec
// docs/superpowers/specs/2026-10-22-db-region-forward-design.md §5.5): when
// the db door answers with the forward marker, the CLI makes an ephemeral
// key, holds one request to the console's reads route open, buffers every
// sealed chunk, and prints nothing until a done result's summary checks out
// against the bytes (codex 6).
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbreads"
)

// The forwarded read's CLI sentences (copy record DBF-3 to DBF-8, DBF-11 to
// DBF-13, DBF-15, DBF-16, DBF-32). PENDING copy review: each is reached only
// after a console with CARLOS_DB_FORWARD=1 answered the forward marker
// (approved_db_forward_copy_test.go, dbForwardCopyWired).
const (
	dbfNotPicked  = "no server in region %s picked up the read within 60 seconds. try again in a few minutes."                                                        // DBF-3
	dbfTooLarge   = "%s's database is %s once restored. carlos db can query at most %s in region %s."                                                                 // DBF-4
	dbfNoRoom     = "the server in region %s does not have room to restore %s's database right now. try again later."                                                 // DBF-5
	dbfOutputCap  = "the result was cut off at 64 MB. narrow the query with WHERE or LIMIT and run it again."                                                         // DBF-6
	dbfTimeout    = "the query ran for 5 minutes and was stopped. narrow it and run it again."                                                                        // DBF-7
	dbfNoPull     = "%s keeps its data in region %s. carlos db pull cannot fetch a copy from there yet. carlos db query can read it."                                 // DBF-8
	dbfReading    = "reading a copy of %s's database in region %s."                                                                                                   // DBF-11
	dbfUnfinished = "the read of %s's database in region %s did not finish, so nothing was printed. try again."                                                       // DBF-12
	dbfUnchecked  = "the answer from region %s did not check out, so carlos db showed none of it. try again."                                                         // DBF-13
	dbfChanged    = "%s changed while the read was waiting. try again."                                                                                               // DBF-15
	dbfMovingCLI  = "%s is moving between regions. read its database once the move has finished."                                                                     // DBF-16
	dbfNotUTF8    = "this query cannot be sent to region %s, because it holds bytes that are not UTF-8 text or the character U+FFFD. fix the query and run it again." // DBF-32
)

// errDBForward is the db door's forward marker, handed back by dbRestore so
// a verb can switch to the forwarded read.
type errDBForward struct {
	door *dbdoor.DoorError
}

func (e *errDBForward) Error() string { return e.door.Error() }

type dbForwardAnswer struct {
	rows    []byte
	summary dbreads.Summary
	capped  bool
}

// dbQueryForward is spec §5.5 steps 2 and 8 for a query.
func dbQueryForward(ctx context.Context, t dbTarget, sqlText string, fwd dbdoor.Forward) error {
	// json.Marshal would send U+FFFD for bytes that are not UTF-8, and the
	// box would run SQL nobody typed; the console refuses U+FFFD for the
	// same reason (plan review finding 36). First, so no other check can
	// read the bytes differently.
	if !utf8.ValidString(sqlText) || strings.ContainsRune(sqlText, utf8.RuneError) {
		return fmt.Errorf(dbfNotUTF8, fwd.Region)
	}
	if err := checkQuerySQL(sqlText); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, dbreads.CLIBound)
	defer cancel()
	key, err := dbreads.NewReplyKey()
	if err != nil {
		return err
	}
	at := ""
	if !t.at.IsZero() {
		at = t.at.UTC().Format(time.RFC3339Nano)
	}
	body, err := json.Marshal(dbreads.ReadBody{Op: dbreads.OpQuery, SQL: sqlText, At: at, ReplyKey: dbreads.EncodeReplyKey(key.PublicKey())})
	if err != nil {
		return err
	}
	res, err := t.sess.c.doStream(ctx, http.MethodPost, apiPath(t.acct, t.app, "/db/"+url.PathEscape(t.host)+"/reads"),
		bytes.NewReader(body), int64(len(body)), http.Header{"Content-Type": {"application/json"}})
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return errors.New("stopped")
		}
		return fmt.Errorf(dbfUnfinished, t.host, fwd.Region)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		return apiErrorFromBody(res.StatusCode, raw)
	}
	ans, err := readDBForward(ctx, res.Body, key, t.host, fwd.Region, os.Stderr)
	if err != nil {
		return err
	}
	fmt.Fprint(os.Stderr, dbQueryStatus(t.host, &dbdoor.Restored{TXID: ans.summary.TXID, At: ans.summary.At}, t.at))
	if _, err := stdout.Write(ans.rows); err != nil {
		return err
	}
	if ans.capped {
		return errors.New(dbfOutputCap)
	}
	return nil
}

// dbfChunkBound is what a reader keeps before a result arrives (plan review
// finding 37). Every chunk is at least a sealed empty one; only the last
// may be empty, so nothing may follow an empty chunk; there are at most as
// many chunks as a read can make (full ones for the payload, plus one per
// flush interval over the owner's deadline, plus the last); and their
// plaintext, ciphertext less each seal, stays within the payload cap.
type dbfChunkBound struct {
	maxBytes, maxChunks int64
	n, plain            int64
	sawEmpty            bool
}

func newDBFChunkBound(maxBytes, chunkBytes int64) *dbfChunkBound {
	return &dbfChunkBound{maxBytes: maxBytes,
		maxChunks: (maxBytes+chunkBytes-1)/chunkBytes + int64(dbreads.OwnerDeadline/dbreads.ChunkEvery) + 1}
}

// admit says whether a chunk may be kept; false is DBF-13.
func (b *dbfChunkBound) admit(sealed []byte) bool {
	size := int64(len(sealed)) - int64(dbreads.SealOverhead)
	if size < 0 || b.sawEmpty || b.n >= b.maxChunks || b.plain+size > b.maxBytes {
		return false
	}
	b.n++
	b.plain += size
	b.sawEmpty = size == 0
	return true
}

// readDBForward reads the reads route's lines (spec §5.5 steps 6 to 8). It
// says DBF-11 once admitted, buffers every chunk in sequence, and opens and
// checks the answer only when the result arrives.
func readDBForward(ctx context.Context, body io.Reader, key *ecdh.PrivateKey, host, region string, status io.Writer) (dbForwardAnswer, error) {
	unchecked := fmt.Errorf(dbfUnchecked, region)
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), dbreads.MaxLineBytes)
	var id, ended string
	var sealed [][]byte
	bound := newDBFChunkBound(dbreads.MaxOutputBytes, dbreads.ChunkBytes)
	for sc.Scan() {
		var l dbreads.Line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return dbForwardAnswer{}, unchecked
		}
		switch {
		case l.Admitted != "":
			if id != "" || !dbreads.ValidID(l.Admitted) {
				return dbForwardAnswer{}, unchecked
			}
			id = l.Admitted
			fmt.Fprintln(status, fmt.Sprintf(dbfReading, host, region))
		case l.Chunk != 0:
			if id == "" || l.Chunk != int64(len(sealed))+1 || !bound.admit(l.Data) {
				return dbForwardAnswer{}, unchecked
			}
			sealed = append(sealed, l.Data)
		case l.Result != nil:
			if id == "" {
				return dbForwardAnswer{}, unchecked
			}
			return openDBForward(id, key, sealed, *l.Result, host, region)
		case l.Ended != "":
			ended = l.Ended
		}
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return dbForwardAnswer{}, errors.New("stopped")
	}
	if ended == dbreads.EndedNotPicked {
		return dbForwardAnswer{}, fmt.Errorf(dbfNotPicked, region)
	}
	return dbForwardAnswer{}, fmt.Errorf(dbfUnfinished, host, region)
}

// openDBForward opens a result: a done one's every chunk and its summary,
// checked against each other before anything is returned; any other state
// mapped to its sentence (spec §5.6, §10).
func openDBForward(id string, key *ecdh.PrivateKey, sealed [][]byte, res dbreads.Result, host, region string) (dbForwardAnswer, error) {
	unchecked := fmt.Errorf(dbfUnchecked, region)
	if res.Valid() != nil {
		return dbForwardAnswer{}, unchecked
	}
	s, err := dbreads.OpenSummary(key, id, res.Sealed)
	if err != nil {
		return dbForwardAnswer{}, unchecked
	}
	switch res.State {
	case dbreads.StateDone:
		if res.LastSeq != int64(len(sealed)) {
			return dbForwardAnswer{}, unchecked
		}
		var rows bytes.Buffer
		for i, c := range sealed {
			seq := int64(i + 1)
			plain, err := dbreads.OpenChunk(key, id, seq, dbreads.StreamRows, seq == res.LastSeq, c)
			if err != nil {
				return dbForwardAnswer{}, unchecked
			}
			rows.Write(plain)
		}
		sum := sha256.Sum256(rows.Bytes())
		if int64(rows.Len()) != s.Bytes || hex.EncodeToString(sum[:]) != s.SHA256 {
			return dbForwardAnswer{}, unchecked
		}
		return dbForwardAnswer{rows: rows.Bytes(), summary: s, capped: res.Code == dbreads.CodeOutputCap}, nil
	case dbreads.StateRefused:
		if res.Code == dbreads.CodeMoving {
			return dbForwardAnswer{}, fmt.Errorf(dbfMovingCLI, host)
		}
		return dbForwardAnswer{}, fmt.Errorf(dbfChanged, host)
	case dbreads.StateFailed:
		switch res.Code {
		case dbreads.CodeNothingReplicated:
			return dbForwardAnswer{}, dbRestoreError(host, dbdoor.ErrNothingReplicated)
		case dbreads.CodeHistoryGone:
			if !s.Oldest.IsZero() {
				return dbForwardAnswer{}, dbRestoreError(host, &dbdoor.BeforeHistoryError{Oldest: s.Oldest})
			}
		case dbreads.CodeCheckFailed:
			return dbForwardAnswer{}, dbRestoreError(host, fmt.Errorf("%w: %s", dbdoor.ErrCheckFailed, s.Error))
		case dbreads.CodeChangedTwice:
			return dbForwardAnswer{}, dbRestoreError(host, os.ErrNotExist)
		case dbreads.CodeTooLarge:
			return dbForwardAnswer{}, fmt.Errorf(dbfTooLarge, host, humanBytes(&s.Restored), humanBytes(&s.Cap), region)
		case dbreads.CodeNoRoom:
			return dbForwardAnswer{}, fmt.Errorf(dbfNoRoom, region, host)
		case dbreads.CodeSQLError:
			return dbForwardAnswer{}, errors.New(s.Error)
		case dbreads.CodeTimeout:
			return dbForwardAnswer{}, errors.New(dbfTimeout)
		}
	}
	return dbForwardAnswer{}, fmt.Errorf(dbfUnfinished, host, region)
}
