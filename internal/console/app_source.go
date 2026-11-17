package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/release"
)

const sourceUnavailable = "Source download is temporarily unavailable. Try again."
const sourceMissing = "No saved source for this app."
const sourceRateLimited = "Too many source downloads. Try again in a minute."
const sourceMoveRefused = "This app has saved source. Moving it between accounts is not supported yet."

var errClaimSourceInvalid = errors.New("claim source: invalid archive or identity")

type claimedSource struct {
	Schema    int       `json:"schema"`
	Operation string    `json:"operation"`
	Lifetime  string    `json:"lifetime"`
	Job       string    `json:"job"`
	SHA256    string    `json:"sha256"`
	Bytes     int64     `json:"bytes"`
	Version   string    `json:"version"`
	ClaimedAt time.Time `json:"claimed_at"`
}

func (c claimedSource) valid() bool {
	return c.Schema == 1 && demobuild.ValidJobID(c.Operation) && demobuild.ValidJobID(c.Job) && c.Lifetime != "" && demobuild.ValidDigest(c.SHA256) && c.Bytes > 0 && c.Bytes <= demo.SourceMaxBytes && c.Version != "" && !c.ClaimedAt.IsZero()
}
func claimedSourceKey(sqid, app, op string) string {
	return "apps/" + sqid + "/" + app + "/source/claims/" + op + "/source.tar.gz"
}
func readClaimedSource(ctx context.Context, store release.Store, key, digest string, size int64) ([]byte, error) {
	r, _, err := release.OpenObjectStreaming(ctx, store, key)
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(r, demo.SourceMaxBytes+1))
	err = errors.Join(err, r.Close())
	if err != nil {
		return nil, err
	}
	if len(b) == 0 || len(b) > demo.SourceMaxBytes || size > 0 && int64(len(b)) != size {
		return nil, errClaimSourceInvalid
	}
	src, err := demobuild.ValidateArchive(bytes.NewReader(b))
	if err != nil || src.SHA256 != digest {
		return nil, errClaimSourceInvalid
	}
	return b, nil
}
func (s *Server) copyDemoClaimSource(ctx context.Context, op *claimOp) error {
	if !controlname.ValidAccount(op.Target.Sqid) || !release.ValidApp(op.Target.App) || !demobuild.ValidJobID(op.ID) || !demobuild.ValidJobID(op.SourceJobID) || !demobuild.ValidDigest(op.SourceSHA256) {
		return errClaimSourceInvalid
	}
	d, err := s.store.demoByID(ctx, op.DemoID)
	if err != nil {
		return err
	}
	if !controlname.ValidAccount(d.AccountSqid) || !release.ValidApp(d.App) {
		return errClaimSourceInvalid
	}
	sourceKey := "apps/" + d.AccountSqid + "/" + d.App + "/demo-build-data/" + op.SourceJobID + "/source.tar.gz"
	b, err := readClaimedSource(ctx, s.cfg.Releases, sourceKey, op.SourceSHA256, op.SourceBytes)
	if err != nil {
		return err
	}
	if err = s.claimBoundary("source-read"); err != nil {
		return err
	}
	key := claimedSourceKey(op.Target.Sqid, op.Target.App, op.ID)
	if _, err = s.cfg.Releases.Put(ctx, key, b, ""); err != nil {
		existing, readErr := readClaimedSource(ctx, s.cfg.Releases, key, op.SourceSHA256, int64(len(b)))
		if readErr != nil {
			if errors.Is(readErr, errClaimSourceInvalid) {
				return readErr
			}
			return err
		}
		if !bytes.Equal(b, existing) {
			return errClaimSourceInvalid
		}
	}
	if err = s.claimBoundary("source-object"); err != nil {
		return err
	}
	op.SourceBytes = int64(len(b))
	tx, err := s.store.demoTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE demo_claim_ops SET source_bytes=? WHERE id=? AND source_job_id=? AND source_sha256=? AND phase='reserved'`, op.SourceBytes, op.ID, op.SourceJobID, op.SourceSHA256)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errClaimSourceInvalid
	}
	if _, err = tx.ExecContext(ctx, `UPDATE demo_claim_progress SET source_copied=1 WHERE operation_id=?`, op.ID); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return s.claimBoundary("source-progress")
}

type sourceDownloads struct {
	mu      sync.Mutex
	active  int
	windows map[string]sourceWindow
}
type sourceWindow struct {
	at    time.Time
	count int
}

func (l *sourceDownloads) take(key string, now time.Time) (func(), bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.windows == nil {
		l.windows = map[string]sourceWindow{}
	}
	for k, v := range l.windows {
		if now.Sub(v.at) >= time.Minute {
			delete(l.windows, k)
		}
	}
	v := l.windows[key]
	if v.count >= 10 || l.active >= 4 {
		return nil, false
	}
	if v.count == 0 {
		v.at = now
	}
	v.count++
	l.windows[key] = v
	l.active++
	return func() { l.mu.Lock(); l.active--; l.mu.Unlock() }, true
}

// Authorization helpers may render or redirect on refusal. This door always
// emits the same 404; no rendered account detail crosses the gate.
type sourceGateWriter struct{ h http.Header }

func (w sourceGateWriter) Header() http.Header         { return w.h }
func (w sourceGateWriter) WriteHeader(int)             {}
func (w sourceGateWriter) Write(p []byte) (int, error) { return len(p), nil }
func (s *Server) sourceAdmission(next http.HandlerFunc, cli bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		if r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		if cli {
			// No usable credential is the gate's own question: it answers
			// 401 "not signed in" exactly as at every other CLI door. A real
			// principal that is not a person (a service or app credential)
			// gets the same 404 as a stranger, before any storage read. A
			// link credential is no credential here: it falls through to
			// the gate's 401, exactly as no bearer does.
			p, ok := s.store.CLIPrincipalContext(r.Context(), bearer(r), time.Now())
			if ok && p.Kind == PrincipalService {
				http.NotFound(w, r)
				return
			}
		}
		next(w, r)
	}
}
func (s *Server) handleBrowserAppSource(w http.ResponseWriter, r *http.Request) {
	s.sourceAdmission(s.handleAppSource, false)(w, r)
}

func (s *Server) handleAppSource(w http.ResponseWriter, r *http.Request) {
	gate := sourceGateWriter{make(http.Header)}
	actor, _, acct, _, app, ok := s.accountApp(gate, r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.serveAppSource(w, r, actor, acct, app)
}
func (s *Server) handleAPIAppSource(w http.ResponseWriter, r *http.Request) {
	gate := sourceGateWriter{make(http.Header)}
	if !s.apiPerson(gate, r) {
		http.NotFound(w, r)
		return
	}
	actor, acct, app, ok := s.apiAccountApp(gate, r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.serveAppSource(w, r, actor, acct, app)
}
func (s *Server) sourceForMember(ctx context.Context, actor string, acct *Account, app string) (claimedSource, string, error) {
	if !controlname.ValidAccount(acct.Sqid) || !release.ValidApp(app) {
		return claimedSource{}, "", errClaimSourceInvalid
	}
	var raw string
	err := s.store.db.QueryRowContext(ctx, `SELECT a.claimed_source FROM apps a JOIN accounts c ON c.id=a.account_id JOIN memberships m ON m.account_id=c.id
 WHERE a.account_id=? AND c.sqid=? AND a.app=? AND m.address=? AND m.role IN ('owner','member') AND c.deleted_at=0 AND a.deleted_at=0 AND a.restoring=0 AND a.demo_id='' AND a.demo_claim_op=''`, acct.ID, acct.Sqid, app, actor).Scan(&raw)
	if err != nil {
		return claimedSource{}, raw, err
	}
	var c claimedSource
	if raw != "" && (json.Unmarshal([]byte(raw), &c) != nil || !c.valid()) {
		return c, raw, errClaimSourceInvalid
	}
	return c, raw, nil
}
func (s *Server) serveAppSource(w http.ResponseWriter, r *http.Request, actor string, acct *Account, app string) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var c claimedSource
	var b []byte
	status, message := func() (int, string) {
		defer s.lockMembers(acct.Sqid)()
		defer s.lockAccount(acct.Sqid)()
		defer s.lockApp(acct.Sqid, app)()
		var raw string
		var err error
		c, raw, err = s.sourceForMember(ctx, actor, acct, app)
		if err != nil {
			return 404, "404 page not found"
		}
		if raw == "" {
			return 404, sourceMissing
		}
		done, ok := s.sourceDownloads.take(actor+"\x00"+acct.Sqid+"\x00"+app, time.Now())
		if !ok {
			return 429, sourceRateLimited
		}
		defer done()
		b, err = readClaimedSource(ctx, s.cfg.Releases, claimedSourceKey(acct.Sqid, app, c.Operation), c.SHA256, c.Bytes)
		if err != nil {
			log.Printf("app source download: storage read failed account=%s app=%s", acct.Sqid, app)
			return 503, sourceUnavailable
		}
		// Recheck membership and snapshot under the lifecycle locks before audit.
		_, current, err := s.sourceForMember(ctx, actor, acct, app)
		if err != nil || current != raw {
			return 404, "404 page not found"
		}
		if ctx.Err() != nil {
			return 503, sourceUnavailable
		}
		if err = s.store.RecordActivity(acct.ID, app, actor, Activity{Action: "app-source-download", TargetType: "claimed-source", Target: c.Operation, Detail: `{"state":"started","sha256":"` + c.SHA256 + `"}`}, time.Now().UTC()); err != nil {
			return 503, sourceUnavailable
		}
		return 200, ""
	}()
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Second))
	if status != 200 {
		http.Error(w, message, status)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Header().Set("Content-Disposition", `attachment; filename="`+app+`-source.tar.gz"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Carlos-Source-SHA256", c.SHA256)
	w.Header().Set("X-Carlos-Source-Claimed-At", c.ClaimedAt.UTC().Format(time.RFC3339))
	_, _ = w.Write(b)
}

func (s *Store) hasClaimedSource(ctx context.Context, accountID int64, app string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT claimed_source!='' FROM apps WHERE account_id=? AND app=?`, accountID, app).Scan(&exists)
	return exists, err
}
