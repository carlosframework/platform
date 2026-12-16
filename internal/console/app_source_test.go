package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/s3fake"
	"github.com/carlosframework/platform/internal/svcrole"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAppSourceClaimDownload(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	claimAdvance(t, s, op)
	s = sourceRouter(t, s)
	session, err := s.store.CreateSession(op.Person, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/a/"+op.Target.Sqid+"/apps/"+op.Target.App+"/source", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("download: %d %s", w.Code, w.Body.String())
	}
	if !bytes.Equal(w.Body.Bytes(), demoJobSource().Archive) {
		t.Fatal("source differs")
	}
	if w.Header().Get("Content-Type") != "application/gzip" || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal(w.Header())
	}
}

func sourceRouter(t *testing.T, seed *Server) *Server {
	t.Helper()
	cfg := seed.cfg
	fk := newFakeKeymail(t, "shop@example.com")
	cfg.Keymail = fk.srv.URL
	s, err := NewServer(cfg, seed.store)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sourceToken(t *testing.T, s *Server, person string) string {
	t.Helper()
	_, _, err := s.store.ResolveSignIn(MethodEmail, person, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	user, device, err := s.store.NewCLIAuth("source-test", "127.0.0.1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.ApproveCLIAuth(user, person, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, token, _, err := s.store.PollCLIAuth(device, time.Now())
	if err != nil || token == "" {
		t.Fatal(err)
	}
	return token
}
func sourceRequest(t *testing.T, s *Server, op claimOp, door, person, token string) *httptest.ResponseRecorder {
	t.Helper()
	path := "/a/" + op.Target.Sqid + "/apps/" + op.Target.App + "/source"
	if door == "cli" {
		path = "/api/cli/apps/" + op.Target.Sqid + "/" + op.Target.App + "/source?exact=sqid"
	}
	r := httptest.NewRequest("GET", path, nil)
	if person != "" && door == "browser" {
		session, err := s.store.CreateSession(person, "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("Range", "bytes=0-1")
	r.Header.Set("If-None-Match", "*")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestAppSourceDoors(t *testing.T) {
	seed, op, data := claimTransferFixture(t)
	claimToVerify(t, seed, op, data)
	claimAdvance(t, seed, op)
	s := sourceRouter(t, seed)
	if err := s.store.AddMember(op.Target.AccountID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	count := &sourceCountStore{Store: s.cfg.Releases}
	s.cfg.Releases = count
	for _, door := range []string{"browser", "cli"} {
		for _, person := range []string{op.Person, "member@example.com"} {
			token := sourceToken(t, s, person)
			count.reads = 0
			w := sourceRequest(t, s, op, door, person, token)
			if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), demoJobSource().Archive) {
				t.Fatalf("%s %s: %d %s", door, person, w.Code, w.Body)
			}
			if count.reads != 1 {
				t.Fatalf("reads %d", count.reads)
			}
			if w.Header().Get("Content-Encoding") != "" || w.Header().Get("Content-Type") != "application/gzip" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Length") == "" || w.Header().Get("X-Carlos-Source-SHA256") != demoJobSource().SHA256 {
				t.Fatal(w.Header())
			}
			events, err := s.store.Events(op.Target.AccountID, op.Target.App, 1)
			if err != nil || len(events) != 1 || events[0].Address != person || events[0].Action != "app-source-download" {
				t.Fatalf("audit: %+v %v", events, err)
			}
		}
	}
	if err := s.store.RemoveMember(op.Target.AccountID, "member@example.com"); err != nil {
		t.Fatal(err)
	}
	serviceToken, err := s.store.NewServicePrincipal(op.Target.AccountID, "source-service", op.Target.App, svcrole.Publish, op.Person, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	other := claimAccount(t, s, 888, "other@example.com", RoleOwner)
	if _, err = s.store.CreateAppIn(other.ID, op.Target.App, "other@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = s.store.AddMember(OpsAccountID, "operator@example.com", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	appToken, err := s.store.NewAppToken(op.Target.AccountID, op.Target.App, op.Person, "source test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, door := range []string{"browser", "cli"} {
		for _, person := range []string{"member@example.com", "stranger@example.com", "operator@example.com", "other@example.com"} {
			token := "invalid-demo-capability"
			if person != "" {
				token = sourceToken(t, s, person)
			}
			count.reads = 0
			w := sourceRequest(t, s, op, door, person, token)
			if w.Code != 404 || w.Body.String() != "404 page not found\n" || count.reads != 0 || w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatalf("%s %s: %d %q reads=%d", door, person, w.Code, w.Body, count.reads)
			}
		}
		for _, token := range []string{"", "invalid-demo-capability"} {
			count.reads = 0
			w := sourceRequest(t, s, op, door, "", token)
			want, cache := 404, "private, no-store"
			if door == "cli" {
				want, cache = 401, "no-store"
			}
			if w.Code != want || count.reads != 0 || w.Header().Get("Cache-Control") != cache {
				t.Fatalf("%s no credential: %d %s reads=%d", door, w.Code, w.Body, count.reads)
			}
			if door == "cli" && !strings.Contains(w.Body.String(), "not signed in") {
				t.Fatal("missing standard sign-in refusal", w.Body)
			}
			if door == "browser" && w.Body.String() != "404 page not found\n" {
				t.Fatal("browser refusal changed", w.Body)
			}
		}
		count.reads = 0
		denied := sourceRequest(t, s, op, door, "", serviceToken)
		if denied.Code != 404 || denied.Body.String() != "404 page not found\n" || count.reads != 0 {
			t.Fatalf("service: %d %s", denied.Code, denied.Body)
		}
		count.reads = 0
		w := sourceRequest(t, s, op, door, "", appToken)
		if w.Code != 404 || w.Body.String() != "404 page not found\n" || count.reads != 0 {
			t.Fatalf("app token: %d %s", w.Code, w.Body)
		}
	}
}

type sourceCountStore struct {
	release.Store
	reads, puts, lists         int
	failRead, failPut, loseAck bool
	beforeRead                 func()
}

func (s *sourceCountStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	s.reads++
	if s.beforeRead != nil {
		s.beforeRead()
	}
	if s.failRead {
		return nil, "", errors.New("injected source GET")
	}
	return release.OpenObjectStreaming(ctx, s.Store, key)
}
func (s *sourceCountStore) Put(ctx context.Context, key string, b []byte, etag string) (string, error) {
	s.puts++
	if s.failPut {
		return "", errors.New("injected source PUT")
	}
	tag, err := s.Store.Put(ctx, key, b, etag)
	if err == nil && s.loseAck {
		return "", errors.New("injected lost acknowledgement")
	}
	return tag, err
}
func (s *sourceCountStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.lists++
	return s.Store.List(ctx, prefix)
}

func TestAppSourceAuditFailureAndRate(t *testing.T) {
	for _, mode := range []string{"audit", "rate", "removed-during-read", "trash"} {
		t.Run(mode, func(t *testing.T) {
			seed, op, data := claimTransferFixture(t)
			claimToVerify(t, seed, op, data)
			claimAdvance(t, seed, op)
			s := sourceRouter(t, seed)
			token := sourceToken(t, s, op.Person)
			if mode == "audit" {
				if _, err := s.store.db.Exec(`CREATE TRIGGER fail_source_audit BEFORE INSERT ON audit WHEN NEW.action='app-source-download' BEGIN SELECT RAISE(ABORT,'audit failure'); END`); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "removed-during-read" {
				s.cfg.Releases = &sourceCountStore{Store: s.cfg.Releases, beforeRead: func() {
					if _, err := s.store.db.Exec(`DELETE FROM memberships WHERE account_id=? AND address=?`, op.Target.AccountID, op.Person); err != nil {
						t.Fatal(err)
					}
				}}
			}
			if mode == "trash" {
				if _, err := s.store.db.Exec(`UPDATE apps SET deleted_at=? WHERE account_id=? AND app=?`, time.Now().Unix(), op.Target.AccountID, op.Target.App); err != nil {
					t.Fatal(err)
				}
			}
			want := 503
			if mode == "removed-during-read" || mode == "trash" {
				want = 404
			}
			if mode == "rate" {
				for i := 0; i < 10; i++ {
					if w := sourceRequest(t, s, op, "cli", "", token); w.Code != 200 {
						t.Fatal(w.Code)
					}
				}
				want = 429
			}
			w := sourceRequest(t, s, op, "cli", "", token)
			if w.Code != want || bytes.Equal(w.Body.Bytes(), demoJobSource().Archive) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
}

func TestAppSourceCopyBoundaries(t *testing.T) {
	for _, boundary := range []string{"source-pin", "source-read", "source-object", "source-progress", "before-commit", "commit"} {
		t.Run(boundary, func(t *testing.T) {
			s, op, data := claimTransferFixture(t)
			hit := false
			s.demoClaimBoundary = func(at string) error {
				if at == boundary && !hit {
					hit = true
					return errors.New("crash")
				}
				return nil
			}
			if boundary == "before-commit" || boundary == "commit" {
				claimToVerify(t, s, op, data)
			}
			if err := s.advanceDemoClaim(t.Context(), op.ID); err == nil || !hit {
				t.Fatalf("boundary %s not hit: %v", boundary, err)
			}
			s.demoClaimBoundary = nil
			if boundary == "source-progress" {
				claimAdvance(t, s, op)
			} else if boundary == "source-pin" || boundary == "source-read" || boundary == "source-object" {
				claimAdvance(t, s, op)
			}
			current, err := s.store.demoClaimOp(t.Context(), op.ID)
			if err != nil {
				t.Fatal(err)
			}
			if current.Phase == "freezing" {
				if err = s.ackDemoClaim(t.Context(), op.ID, "freeze", uint64(op.Generation)); err != nil {
					t.Fatal(err)
				}
				claimAdvance(t, s, op)
				if err = claimSnapshot(t, s, op, data); err != nil {
					t.Fatal(err)
				}
			}
			claimAdvance(t, s, op)
			current, _ = s.store.demoClaimOp(t.Context(), op.ID)
			if current.Phase != "done" {
				t.Fatal(current.Phase)
			}
			s = sourceRouter(t, s)
			w := sourceRequest(t, s, op, "browser", op.Person, "")
			if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), demoJobSource().Archive) {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
}

func TestAppSourceCopyOperations(t *testing.T) {
	for _, mode := range []string{"normal", "lost-ack", "get-failure", "put-failure", "mismatch"} {
		t.Run(mode, func(t *testing.T) {
			s, op, _ := claimTransferFixture(t)
			if err := s.pinDemoClaim(t.Context(), &op); err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.db.Exec(`INSERT OR IGNORE INTO demo_claim_progress(operation_id) VALUES(?)`, op.ID); err != nil {
				t.Fatal(err)
			}
			count := &sourceCountStore{Store: s.cfg.Releases, loseAck: mode == "lost-ack", failRead: mode == "get-failure", failPut: mode == "put-failure"}
			if mode == "mismatch" {
				if _, err := count.Store.Put(t.Context(), claimedSourceKey(op.Target.Sqid, op.Target.App, op.ID), []byte("foreign bytes"), ""); err != nil {
					t.Fatal(err)
				}
			}
			s.cfg.Releases = count
			err := s.copyDemoClaimSource(t.Context(), &op)
			if mode == "normal" || mode == "lost-ack" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatal("failure accepted")
			}
			if count.lists != 0 {
				t.Fatal("copy listed storage")
			}
			if mode == "normal" && (count.reads != 1 || count.puts != 1) {
				t.Fatalf("GET=%d PUT=%d", count.reads, count.puts)
			}
			if mode == "lost-ack" && (count.reads != 2 || count.puts != 1) {
				t.Fatalf("GET=%d PUT=%d", count.reads, count.puts)
			}
		})
	}
}

func TestAppSourceMissingCorruptAbort(t *testing.T) {
	for _, mode := range []string{"missing", "corrupt", "oversized", "expired"} {
		t.Run(mode, func(t *testing.T) {
			s, op, _ := claimTransferFixture(t)
			if err := s.pinDemoClaim(t.Context(), &op); err != nil {
				t.Fatal(err)
			}
			d, err := s.store.demoByID(t.Context(), op.DemoID)
			if err != nil {
				t.Fatal(err)
			}
			key := "apps/" + d.AccountSqid + "/" + d.App + "/demo-build-data/" + op.SourceJobID + "/source.tar.gz"
			if mode == "expired" {
				if _, err = s.store.db.Exec(`UPDATE demo_claim_ops SET deadline=1 WHERE id=?`, op.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				if err = s.cfg.Releases.Delete(t.Context(), key); err != nil {
					t.Fatal(err)
				}
				if mode != "missing" {
					bad := []byte("corrupt")
					if mode == "oversized" {
						bad = bytes.Repeat([]byte("x"), 5_000_001)
					}
					if _, err = s.cfg.Releases.Put(t.Context(), key, bad, ""); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err = s.advanceDemoClaim(t.Context(), op.ID); err != nil {
				t.Fatal(err)
			}
			fresh, err := s.store.demoClaimOp(t.Context(), op.ID)
			if err != nil {
				t.Fatal(err)
			}
			if fresh.Phase != "aborted" && fresh.Phase != "aborting" {
				t.Fatal(fresh.Phase)
			}
			var n int
			if err = s.store.db.QueryRow(`SELECT count(*) FROM demo_claim_commits WHERE operation_id=?`, op.ID).Scan(&n); err != nil || n != 0 {
				t.Fatal(n, err)
			}
			if _, _, err = s.cfg.Releases.Get(t.Context(), claimedSourceKey(op.Target.Sqid, op.Target.App, op.ID)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("source survived abort", err)
			}
		})
	}
}

func TestAppSourceProvenanceAndRetention(t *testing.T) {
	s, op, data := claimTransferFixture(t)
	d, err := s.store.demoByID(t.Context(), op.DemoID)
	if err != nil {
		t.Fatal(err)
	}
	// A failed later publication has identical binary bytes but different source.
	var raw []byte
	if err = s.store.db.QueryRow(`SELECT job FROM demo_jobs WHERE demo_id=? AND state='published'`, d.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var a demobuild.Job
	if err = json.Unmarshal(raw, &a); err != nil {
		t.Fatal(err)
	}
	b := a
	b.ID, _ = demobuild.NewJobID()
	b.Generation++
	b.SourceSHA256 = strings.Repeat("f", 64)
	wire, _ := json.Marshal(b)
	if _, err = s.store.db.Exec(`INSERT INTO demo_jobs(id,demo_id,generation,attempt,box,deadline,state,wire,job,binary_sha256,publish_stage) SELECT ?,demo_id,?,attempt,box,deadline,'failed',wire,?,binary_sha256,'' FROM demo_jobs WHERE id=?`, b.ID, b.Generation, wire, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.db.Exec(`UPDATE demo_apps SET source_sha256=?,generation=? WHERE demo_id=?`, []byte(b.SourceSHA256), b.Generation, d.ID); err != nil {
		t.Fatal(err)
	}
	op.Generation = int64(b.Generation)
	if _, err = s.store.db.Exec(`UPDATE demo_claim_ops SET generation=? WHERE id=?`, op.Generation, op.ID); err != nil {
		t.Fatal(err)
	}
	claimToVerify(t, s, op, data)
	claimAdvance(t, s, op)
	op, err = s.store.demoClaimOp(t.Context(), op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if op.SourceJobID != a.ID || op.SourceSHA256 != a.SourceSHA256 {
		t.Fatal("wrong provenance", op.SourceJobID)
	}
	// The source demo and all of its metadata may disappear independently.
	keys, err := s.cfg.Releases.List(t.Context(), "apps/"+d.AccountSqid+"/"+d.App+"/")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		if err = s.cfg.Releases.Delete(t.Context(), key); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"demo_claim_progress", "demo_claim_commits", "demo_claim_outbox"} {
		if _, err = s.store.db.Exec("DELETE FROM "+table+" WHERE operation_id=?", op.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.store.db.Exec(`DELETE FROM demo_claim_ops WHERE id=?`, op.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.db.Exec(`DELETE FROM demo_jobs WHERE demo_id=?`, d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.db.Exec(`DELETE FROM demo_apps WHERE demo_id=?`, d.ID); err != nil {
		t.Fatal(err)
	}
	s = sourceRouter(t, s)
	for _, stage := range []string{"purged-demo", "deploy", "trash", "restore", "region"} {
		switch stage {
		case "deploy":
			m := release.Manifest{App: op.Target.App, Version: "v1", Kind: "binary", Artifacts: map[string]release.Artifact{"linux-arm64": {File: "app", SHA256: strings.Repeat("a", 64), Size: 1}}}
			// The serving pointer can advance without changing app-owned source metadata.
			raw, _ := json.Marshal(m)
			if _, err = s.cfg.Releases.Put(t.Context(), release.ManifestKey(op.Target.Sqid, op.Target.App, "v1"), raw, ""); err != nil {
				t.Fatal(err)
			}
		case "trash":
			if err = s.store.TrashAppRow(op.Target.AccountID, op.Target.App, time.Now()); err != nil {
				t.Fatal(err)
			}
		case "restore":
			if err = s.store.RestoreAppRow(op.Target.AccountID, op.Target.App); err != nil {
				t.Fatal(err)
			}
		case "region":
			if _, err = s.store.db.Exec(`UPDATE apps SET region='us-east-1' WHERE account_id=? AND app=?`, op.Target.AccountID, op.Target.App); err != nil {
				t.Fatal(err)
			}
		}
		w := sourceRequest(t, s, op, "browser", op.Person, "")
		if stage == "trash" {
			if w.Code != 404 {
				t.Fatal(w.Code)
			}
		} else if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), demoJobSource().Archive) {
			t.Fatalf("%s: %d %s", stage, w.Code, w.Body)
		}
	}
	if err = s.store.RenameAppIn(op.Target.AccountID, op.Target.App, "renamed"); err == nil {
		t.Fatal("renamed snapshot")
	}
	dest := claimAccount(t, s, 777, op.Person, RoleOwner)
	if err = s.store.MoveApp(op.Target.App, op.Target.AccountID, dest.ID); err == nil {
		t.Fatal("moved snapshot")
	}
	at := time.Now().Add(-31 * 24 * time.Hour)
	if err = release.TrashApp(t.Context(), s.cfg.Releases, op.Target.Sqid, op.Target.App, op.Person, at); err != nil {
		t.Fatal(err)
	}
	if err = s.store.TrashAppRow(op.Target.AccountID, op.Target.App, at); err != nil {
		t.Fatal(err)
	}
	if err = s.store.DeleteAccount(op.Target.AccountID, time.Now()); err == nil {
		t.Fatal("deleted account before Trash purge")
	}
	if err = release.PurgeApp(t.Context(), s.cfg.Releases, s.cfg.ReleasePub, op.Target.Sqid, op.Target.App, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = s.store.PurgeAppRow(op.Target.AccountID, op.Target.App); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.cfg.Releases.Get(t.Context(), claimedSourceKey(op.Target.Sqid, op.Target.App, op.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("source survived permanent purge", err)
	}
	if err = s.store.DeleteAccount(op.Target.AccountID, time.Now()); err != nil {
		t.Fatal("account deletion after purge", err)
	}
}

func TestAppSourceS3Adapter(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	if err := s.pinDemoClaim(t.Context(), &op); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.db.Exec(`INSERT OR IGNORE INTO demo_claim_progress(operation_id) VALUES(?)`, op.ID); err != nil {
		t.Fatal(err)
	}
	fake := s3fake.New(s.cfg.Releases.(*release.DirStore))
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method)
		fake.ServeHTTP(w, r)
	}))
	defer server.Close()
	client := awss3.New(awss3.Options{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("x", "y", ""), BaseEndpoint: aws.String(server.URL), UsePathStyle: true, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired})
	s.cfg.Releases = &release.S3Store{Client: client, Bucket: "local-source"}
	if err := s.copyDemoClaimSource(t.Context(), &op); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(methods, []string{"GET", "PUT"}) {
		t.Fatal(methods)
	}
	got, err := readClaimedSource(t.Context(), s.cfg.Releases, claimedSourceKey(op.Target.Sqid, op.Target.App, op.ID), op.SourceSHA256, op.SourceBytes)
	if err != nil || !bytes.Equal(got, demoJobSource().Archive) {
		t.Fatal(err)
	}
}

func TestAppSourceAbortAfterCopyAndLegacy(t *testing.T) {
	for _, mode := range []string{"abort-after-copy", "legacy-inflight", "legacy-done"} {
		t.Run(mode, func(t *testing.T) {
			s, op, data := claimTransferFixture(t)
			if mode == "legacy-done" {
				claimToVerify(t, s, op, data)
				claimAdvance(t, s, op)
				if _, err := s.store.db.Exec(`UPDATE apps SET claimed_source='' WHERE account_id=? AND app=?`, op.Target.AccountID, op.Target.App); err != nil {
					t.Fatal(err)
				}
				claimAdvance(t, s, op)
				s = sourceRouter(t, s)
				w := sourceRequest(t, s, op, "browser", op.Person, "")
				if w.Code != 404 || strings.TrimSpace(w.Body.String()) != sourceMissing {
					t.Fatalf("legacy source invented: %d %s", w.Code, w.Body)
				}
				return
			}
			s.demoClaimBoundary = func(at string) error {
				if at == "source-progress" {
					return errors.New("crash")
				}
				return nil
			}
			if err := s.advanceDemoClaim(t.Context(), op.ID); err == nil {
				t.Fatal("no copy boundary")
			}
			s.demoClaimBoundary = nil
			if mode == "legacy-inflight" {
				if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase='freezing',source_job_id='',source_sha256='',source_bytes=0 WHERE id=?`, op.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := s.store.db.Exec(`UPDATE demo_claim_progress SET source_copied=0 WHERE operation_id=?`, op.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET deadline=1 WHERE id=?`, op.ID); err != nil {
					t.Fatal(err)
				}
			}
			claimAdvance(t, s, op)
			fresh, err := s.store.demoClaimOp(t.Context(), op.ID)
			if err != nil || fresh.Phase != "aborted" {
				t.Fatalf("%s %v", fresh.Phase, err)
			}
			keys, err := s.cfg.Releases.List(t.Context(), "apps/"+op.Target.Sqid+"/"+op.Target.App+"/")
			if err != nil || len(keys) != 0 {
				t.Fatalf("abort leftovers: %v %v", keys, err)
			}
			var n int
			if err = s.store.db.QueryRow(`SELECT count(*) FROM apps WHERE account_id=? AND app=?`, op.Target.AccountID, op.Target.App).Scan(&n); err != nil || n != 0 {
				t.Fatal(n, err)
			}
		})
	}
}

func TestAppSourceSQLInventory(t *testing.T) {
	s := openGatedStore(t)
	tables, err := claimSQLCensus(s.bootDB(), claimSQLTables)
	if err != nil {
		t.Fatal(err)
	}
	for table, columns := range map[string][]string{"apps": {"claimed_source"}, "demo_claim_ops": {"source_job_id", "source_sha256", "source_bytes"}, "demo_claim_progress": {"source_copied"}} {
		for _, column := range columns {
			found := false
			for _, got := range tables[table].cols {
				found = found || got == column
			}
			if !found {
				t.Fatalf("%s.%s missing", table, column)
			}
		}
	}
	for _, columns := range claimAppsTerminal {
		for _, column := range columns {
			if column == "claimed_source" {
				t.Fatal("terminal update can replace snapshot")
			}
		}
	}
}

func TestAppSourcePinnedJobCannotChange(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	if err := s.pinDemoClaim(t.Context(), &op); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := s.store.db.QueryRow(`SELECT job FROM demo_jobs WHERE id=?`, op.SourceJobID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var job demobuild.Job
	if err := json.Unmarshal(raw, &job); err != nil {
		t.Fatal(err)
	}
	job.SourceSHA256 = strings.Repeat("e", 64)
	raw, _ = json.Marshal(job)
	if _, err := s.store.db.Exec(`UPDATE demo_jobs SET job=? WHERE id=?`, raw, op.SourceJobID); err != nil {
		t.Fatal(err)
	}
	if err := s.pinDemoClaim(t.Context(), &op); err == nil {
		t.Fatal("retry switched source identity")
	}
}

func TestAppSourceProgressTransactionFailure(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	if _, err := s.store.db.Exec(`CREATE TRIGGER fail_source_progress BEFORE UPDATE OF source_copied ON demo_claim_progress BEGIN SELECT RAISE(ABORT,'progress failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.advanceDemoClaim(t.Context(), op.ID); err == nil {
		t.Fatal("progress failure ignored")
	}
	fresh, err := s.store.demoClaimOp(t.Context(), op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.Phase != "reserved" || fresh.SourceJobID == "" || fresh.SourceBytes != 0 {
		t.Fatalf("partial progress committed: %+v", fresh)
	}
	if _, err = s.store.db.Exec(`DROP TRIGGER fail_source_progress`); err != nil {
		t.Fatal(err)
	}
	claimAdvance(t, s, op)
	fresh, err = s.store.demoClaimOp(t.Context(), op.ID)
	if err != nil || fresh.Phase != "freezing" || fresh.SourceBytes == 0 {
		t.Fatal(fresh.Phase, err)
	}
}

func TestAppSourceBufferAdmission(t *testing.T) {
	var limits sourceDownloads
	var done []func()
	now := time.Now()
	for _, key := range []string{"a", "b", "c", "d"} {
		release, ok := limits.take(key, now)
		if !ok {
			t.Fatal("early refusal")
		}
		done = append(done, release)
	}
	if _, ok := limits.take("e", now); ok {
		t.Fatal("unbounded buffering")
	}
	for _, release := range done {
		release()
	}
	for i := 0; i < 9; i++ {
		release, ok := limits.take("a", now)
		if !ok {
			t.Fatal("early rate refusal")
		}
		release()
	}
	if _, ok := limits.take("a", now); ok {
		t.Fatal("rate limit exceeded")
	}
	release, ok := limits.take("a", now.Add(time.Minute))
	if !ok {
		t.Fatal("window did not reset")
	}
	release()
}

func TestAppSourceDeletionRace(t *testing.T) {
	seed, op, data := claimTransferFixture(t)
	claimToVerify(t, seed, op, data)
	claimAdvance(t, seed, op)
	s := sourceRouter(t, seed)
	entered, finish := make(chan struct{}), make(chan struct{})
	count := &sourceCountStore{Store: s.cfg.Releases, beforeRead: func() { close(entered); <-finish }}
	s.cfg.Releases = count
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { result <- sourceRequest(t, s, op, "browser", op.Person, "") }()
	<-entered
	deleted := make(chan error, 1)
	go func() {
		unlock := s.lockApp(op.Target.Sqid, op.Target.App)
		defer unlock()
		deleted <- s.store.TrashAppRow(op.Target.AccountID, op.Target.App, time.Now())
	}()
	select {
	case err := <-deleted:
		t.Fatalf("deletion crossed download: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(finish)
	if w := <-result; w.Code != 200 {
		t.Fatal(w.Code)
	}
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	count.reads = 0
	count.beforeRead = nil
	w := sourceRequest(t, s, op, "browser", op.Person, "")
	if w.Code != 404 || count.reads != 0 {
		t.Fatalf("deleted: %d reads=%d", w.Code, count.reads)
	}
}

func TestAppSourceRealPublicationRollback(t *testing.T) {
	var accepted demobuild.Job
	s, op, data := claimTransferFixtureBefore(t, func(s *Server, d DemoRow, a demobuild.Job, out demobuild.Result) {
		accepted = a
		d, err := s.store.demoByID(t.Context(), d.ID)
		if err != nil {
			t.Fatal(err)
		}
		sourceB := demoJobSource("// changed upload B, same binary result\n")
		b, err := s.enqueueDemo(t.Context(), d, sourceB)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.pickupDemo(t.Context(), b.ID, b.Attempt, b.Fleet, b.Box); err != nil {
			t.Fatal(err)
		}
		row, err := s.readDemoJob(t.Context(), b.ID)
		if err != nil {
			t.Fatal(err)
		}
		b = row.Job
		out.JobID, out.Attempt, out.SourceSHA256, out.BinaryPath = b.ID, b.Attempt, b.SourceSHA256, ""
		if err = s.storeDemoResult(t.Context(), b, out, []byte("demo executable bytes")); err != nil {
			t.Fatal(err)
		}
		if err = s.store.db.QueryRow(`SELECT spool_path FROM demo_jobs WHERE id=?`, b.ID).Scan(&out.BinaryPath); err != nil {
			t.Fatal(err)
		}
		d, err = s.store.demoByID(t.Context(), d.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.publishDemo(t.Context(), testSigninHold(s), d, b, out); err != nil {
			t.Fatal(err)
		}
		demoAcceptReadiness(s, demoVersion(a))
		if err = s.finishDemoPublish(t.Context(), b, false); err != nil {
			t.Fatal(err)
		}
		ptr, err := release.Channel(t.Context(), s.cfg.Releases, s.cfg.ReleasePub, d.AccountSqid, d.App, "edge")
		if err != nil || ptr.Version != demoVersion(a) {
			t.Fatal("rollback did not restore A", err)
		}
		row, err = s.readDemoJob(t.Context(), b.ID)
		if err != nil || row.State != "failed" {
			t.Fatal(row.State, err)
		}
	})
	claimToVerify(t, s, op, data)
	claimAdvance(t, s, op)
	fresh, err := s.store.demoClaimOp(t.Context(), op.ID)
	if err != nil || fresh.SourceJobID != accepted.ID {
		t.Fatal("wrong source job", err)
	}
	d, err := s.store.demoByID(t.Context(), op.DemoID)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := s.cfg.Releases.List(t.Context(), "apps/"+d.AccountSqid+"/"+d.App+"/")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		if err = s.cfg.Releases.Delete(t.Context(), key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.store.db.Exec(`DELETE FROM demo_jobs WHERE demo_id=?`, d.ID); err != nil {
		t.Fatal(err)
	}
	s = sourceRouter(t, s)
	w := sourceRequest(t, s, op, "browser", op.Person, "")
	if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), demoJobSource().Archive) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestAppSourceLegacyArtifactPin(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	if _, err := s.store.db.Exec(`INSERT INTO demo_claim_progress(operation_id,copied) VALUES(?,1)`, op.ID); err != nil {
		t.Fatal(err)
	}
	op.Version = "v0.0.0-demo.999"
	if err := s.pinDemoClaim(t.Context(), &op); err == nil {
		t.Fatal("legacy copied artifact rebound")
	}
}

type sourceStalledWriter struct {
	*httptest.ResponseRecorder
	started, resume chan struct{}
	deadline        time.Time
}

func (w *sourceStalledWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}
func (w *sourceStalledWriter) Write(b []byte) (int, error) {
	close(w.started)
	<-w.resume
	return w.ResponseRecorder.Write(b)
}
func TestAppSourceStalledReaderReleasesLocks(t *testing.T) {
	seed, op, data := claimTransferFixture(t)
	claimToVerify(t, seed, op, data)
	claimAdvance(t, seed, op)
	s := sourceRouter(t, seed)
	token := sourceToken(t, s, op.Person)
	r := httptest.NewRequest("GET", "/api/cli/apps/"+op.Target.Sqid+"/"+op.Target.App+"/source?exact=sqid", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := &sourceStalledWriter{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{}), resume: make(chan struct{})}
	finished := make(chan struct{})
	go func() { defer close(finished); s.ServeHTTP(w, r) }()
	defer func() { close(w.resume); <-finished }()
	select {
	case <-w.started:
	case <-time.After(10 * time.Second):
		t.Fatal("write never started")
	}
	if w.deadline.IsZero() || time.Until(w.deadline) > 30*time.Second {
		t.Error("response has no bounded write deadline")
	}
	acquired := make(chan struct{})
	go func() {
		defer s.lockMembers(op.Target.Sqid)()
		defer s.lockAccount(op.Target.Sqid)()
		defer s.lockApp(op.Target.Sqid, op.Target.App)()
		close(acquired)
	}()
	select {
	case <-acquired:
	case <-time.After(time.Second):
		t.Error("stalled response blocks account locks")
	}
	s.sourceDownloads.mu.Lock()
	active := s.sourceDownloads.active
	s.sourceDownloads.mu.Unlock()
	if active != 0 {
		t.Error("stalled response holds buffer slot", active)
	}
}
func TestAppSourceStorageFailureLogged(t *testing.T) {
	seed, op, data := claimTransferFixture(t)
	claimToVerify(t, seed, op, data)
	claimAdvance(t, seed, op)
	s := sourceRouter(t, seed)
	token := sourceToken(t, s, op.Person)
	s.cfg.Releases = &sourceCountStore{Store: s.cfg.Releases, failRead: true}
	var logs bytes.Buffer
	before := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(before)
	w := sourceRequest(t, s, op, "cli", "", token)
	if w.Code != 503 || !strings.Contains(logs.String(), "app source download: storage read failed") {
		t.Fatalf("storage refusal not logged: %d %s", w.Code, logs.String())
	}
	for _, secret := range []string{token, string(demoJobSource().Archive)} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("source or secret in log")
		}
	}
}
