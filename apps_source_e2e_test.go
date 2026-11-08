package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func TestAppsSourceThreeSteps(t *testing.T) {
	bin := buildCarlos(t)
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	const app = "kept"
	const account = "bab"
	const person = "source@example.com"
	const host = "kept.bab.oncarlos.test"
	store := release.NewDirStore(filepath.Join(dir, "store"))
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dbpath := filepath.Join(dir, "console.db")
	st, err := console.Open(dbpath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err = st.AddMember(console.OpsAccountID, person, console.RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err = st.CreateAppIn(console.OpsAccountID, app, person, time.Now()); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	for _, file := range [][2]string{{"go.mod", "module demo.local/app\n\ngo 1.22\n"}, {"main.go", "package main\nfunc main() {}\n"}} {
		if err = tw.WriteHeader(&tar.Header{Name: file[0], Size: int64(len(file[1])), Mode: 0600}); err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(tw, file[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err = tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err = gz.Close(); err != nil {
		t.Fatal(err)
	}
	op, _ := demobuild.NewJobID()
	job, _ := demobuild.NewJobID()
	sum := sha256.Sum256(archive.Bytes())
	sourceKey := "apps/" + account + "/" + app + "/source/claims/" + op + "/source.tar.gz"
	if _, err = store.Put(ctx, sourceKey, archive.Bytes(), ""); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbpath)
	if err != nil {
		t.Fatal(err)
	}
	var lifetime string
	if err = db.QueryRow(`SELECT lifetime FROM apps WHERE account_id=? AND app=?`, console.OpsAccountID, app).Scan(&lifetime); err != nil {
		t.Fatal(err)
	}
	descriptor, _ := json.Marshal(map[string]any{"schema": 1, "operation": op, "lifetime": lifetime, "job": job, "sha256": hex.EncodeToString(sum[:]), "bytes": archive.Len(), "version": "v0.0.0-demo.1", "claimed_at": time.Now().UTC().Truncate(time.Second)})
	if _, err = db.Exec(`UPDATE apps SET claimed_source=? WHERE account_id=? AND app=?`, string(descriptor), console.OpsAccountID, app); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err = release.SetPipeline(ctx, store, key, account, app, release.DefaultPipelineChannels(), person); err != nil {
		t.Fatal(err)
	}
	manifest := provision.Manifest{Schema: 1, App: app, Domain: account + ".oncarlos.test", Channel: "edge"}
	if err = provision.PutManifestIfMatch(ctx, store, account, app, manifest, ""); err != nil {
		t.Fatal(err)
	}
	if err = provision.CreateRecord(ctx, store, provision.Record{Host: host, App: app, Account: account, Channel: "edge", CreatedAt: time.Now().UTC(), Region: "eu-west-1"}); err != nil {
		t.Fatal(err)
	}
	var srv *console.Server
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/cli/start" {
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, r)
			var start struct {
				UserCode string `json:"user_code"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &start); err != nil {
				t.Error(err)
			}
			if err := st.ApproveCLIAuth(start.UserCode, person, time.Now()); err != nil {
				t.Error(err)
			}
			for k, vs := range rec.Header() {
				w.Header()[k] = vs
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		srv.ServeHTTP(w, r)
	}))
	defer api.Close()
	srv, err = console.NewServer(console.Config{Origin: api.URL, Keymail: "http://keymail.invalid", Registry: filepath.Join(dir, "registry.db"), Releases: store, ReleasePub: public, Key: key, AppScheme: "http", AppsDomain: "oncarlos.test"}, st)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"", "expired-token"} {
		out := filepath.Join(dir, "unsigned-source.tar.gz")
		_, err := pullAppSource(ctx, newConsoleClient(api.URL, token), "/api/cli/apps/"+account+"/"+app+"/source?exact=sqid", out)
		if err == nil || err.Error() != "Sign in with `carlos auth login --console "+api.URL+"`." {
			t.Fatalf("production 401 sign-in branch: %v", err)
		}
		if _, err := os.Lstat(out); !os.IsNotExist(err) {
			t.Fatal("unsigned output created", err)
		}
	}
	// Route only the fixture hostname through loopback TLS; the subprocess
	// still exercises its ordinary HTTPS deploy watch without DNS changes.
	proxy, ca := sourceLoopbackEdge(t, host, func(w http.ResponseWriter, r *http.Request) {
		ptr, err := release.Channel(r.Context(), store, public, account, app, "edge")
		if err != nil || ptr == nil {
			http.Error(w, "not ready", 503)
			return
		}
		w.Header().Set("X-Carlos-Version", ptr.Version)
		w.WriteHeader(200)
	})
	creds := filepath.Join(dir, "credentials")
	env := carlosTestEnv(t, "CARLOS_CREDENTIALS="+creds, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=", "HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy, "NO_PROXY=127.0.0.1,localhost", "SSL_CERT_FILE="+ca)
	run := func(cwd string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = env
		cmd.Dir = cwd
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run(dir, "auth", "login", "--console", api.URL)
	out := run(dir, "apps", "source", "pull", "--console", api.URL, "--account-id", account, "--app", app)
	if !strings.Contains(out, "Saved claimed-at source to kept-source.tar.gz") {
		t.Fatal(out)
	}
	project := filepath.Join(dir, app)
	if err = os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	unpack := exec.CommandContext(ctx, "tar", "--no-same-owner", "--no-same-permissions", "-xzf", app+"-source.tar.gz", "-C", app)
	unpack.Dir = dir
	if out, err := unpack.CombinedOutput(); err != nil {
		t.Fatalf("tar %v %s", err, out)
	}
	build := exec.CommandContext(ctx, "go", "build", "-trimpath", "-buildvcs=false", "-o", "app", ".")
	build.Dir = project
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=arm64", "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build %v %s", err, out)
	}
	out = run(project, "deploy", "--console", api.URL, "--account-id", account, "--app", app, "--channel", "edge", "--kind", "binary", "--target", "linux-arm64", "--version", "v1", "--swap", "hold", "--no-assets", "./app")
	if !strings.Contains(out, "live https://"+host) {
		t.Fatal(out)
	}
	m, err := release.GetManifest(ctx, store, account, app, "v1")
	if err != nil {
		t.Fatal(err)
	}
	built, err := os.ReadFile(filepath.Join(project, "app"))
	if err != nil {
		t.Fatal(err)
	}
	builtSum := sha256.Sum256(built)
	if m.Artifacts["linux-arm64"].SHA256 != hex.EncodeToString(builtSum[:]) {
		t.Fatal("deployed wrong binary")
	}
	saved, _, err := store.Get(ctx, sourceKey)
	if err != nil || !bytes.Equal(saved, archive.Bytes()) {
		t.Fatal("deploy changed snapshot", err)
	}
}

func sourceLoopbackEdge(t *testing.T, host string, h http.HandlerFunc) (string, string) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemCert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	pair, err := tls.X509KeyPair(pemCert, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}))
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err = os.WriteFile(ca, pemCert, 0600); err != nil {
		t.Fatal(err)
	}
	edge := httptest.NewUnstartedServer(h)
	edge.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	edge.StartTLS()
	t.Cleanup(edge.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != host+":443" {
			http.Error(w, "refused", 403)
			return
		}
		upstream, err := net.Dial("tcp", edge.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			return
		}
		defer upstream.Close()
		client, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer client.Close()
		_, _ = fmt.Fprint(rw, "HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = rw.Flush()
		done := make(chan struct{})
		go func() { _, _ = io.Copy(upstream, rw); close(done) }()
		_, _ = io.Copy(client, upstream)
		client.Close()
		<-done
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL, ca
}
