package host

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/safefile"
)

var appTLSNow = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

// acmeEntry is an autocert cache entry: the key, then the certificate.
func acmeEntry(t *testing.T, notAfter time.Time, names ...string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: appTLSNow.Add(-time.Hour), NotAfter: notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return append(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
}

type appTLSRig struct {
	*appTLSPublisher
	t      *testing.T
	rows   []registry.Route
	rowErr error
	logs   []string
}

func newAppTLSRig(t *testing.T, hosts ...string) *appTLSRig {
	t.Helper()
	r := &appTLSRig{t: t}
	r.appTLSPublisher = &appTLSPublisher{
		routes:  func() ([]registry.Route, error) { return r.rows, r.rowErr },
		acmeDir: t.TempDir(), root: t.TempDir(),
		now:  func() time.Time { return appTLSNow },
		logf: func(f string, a ...any) { r.logs = append(r.logs, fmt.Sprintf(f, a...)) },
	}
	for _, h := range hosts {
		if err := os.Mkdir(filepath.Join(r.root, h), 0o755); err != nil {
			t.Fatal(err)
		}
		r.rows = append(r.rows, registry.Route{Host: h, Kind: "instance", App: "shop", Backing: registry.BackingUnit, Caps: "tls-cert"})
	}
	return r
}

func (r *appTLSRig) cache(name string, body []byte) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.acmeDir, name), body, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *appTLSRig) published(host string) []byte {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.root, host, caps.TLSFileName))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.t.Fatal(err)
	}
	return b
}

func TestAppTLSPublishesAndRenews(t *testing.T) {
	const host = "mail.example.com"
	r := newAppTLSRig(t, host)
	r.pass()
	r.pass()
	if r.published(host) != nil {
		t.Fatal("published with nothing in the cache")
	}
	if len(r.logs) != 1 || !strings.Contains(r.logs[0], "no current certificate") {
		t.Fatalf("logs = %q, want the wait said once", r.logs)
	}

	first := acmeEntry(t, appTLSNow.Add(90*24*time.Hour), host)
	r.cache(host, first)
	r.pass()
	if !bytes.Equal(r.published(host), first) {
		t.Fatal("the certificate did not reach the app's folder")
	}
	path := filepath.Join(r.root, host, caps.TLSFileName)
	// What an app is told to do: one read, both halves from those bytes.
	if body := r.published(host); len(body) > 0 {
		if _, err := tls.X509KeyPair(body, body); err != nil {
			t.Fatalf("one read does not hold a certificate and its key: %v", err)
		}
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("mode = %v, %v; want 0444", fi, err)
	}

	r.pass()
	if again, err := os.Stat(path); err != nil || !os.SameFile(fi, again) {
		t.Fatalf("an unchanged certificate was written again (%v)", err)
	}

	renewed := acmeEntry(t, appTLSNow.Add(180*24*time.Hour), host)
	r.cache(host, renewed)
	r.pass()
	if !bytes.Equal(r.published(host), renewed) {
		t.Fatal("the renewal did not reach the app's folder")
	}
	if entries, err := os.ReadDir(filepath.Join(r.root, host)); err != nil || len(entries) != 1 {
		t.Fatalf("folder holds %v, %v; want the one file", entries, err)
	}

	// The cache losing its entry takes nothing from a running app.
	if err := os.Remove(filepath.Join(r.acmeDir, host)); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if !bytes.Equal(r.published(host), renewed) {
		t.Fatal("the last certificate was removed when the cache lost it")
	}
}

// What an app may be given is a certificate for its own hostname alone.
func TestAppTLSNeverPublishesMoreThanTheHost(t *testing.T) {
	const host = "mail.example.com"
	later := appTLSNow.Add(24 * time.Hour)
	mismatched := append(bytes.SplitAfter(acmeEntry(t, later, host), []byte("-----END EC PRIVATE KEY-----\n"))[0],
		bytes.SplitAfter(acmeEntry(t, later, host), []byte("-----END EC PRIVATE KEY-----\n"))[1]...)
	for name, entry := range map[string]struct {
		file string
		body []byte
	}{
		"a wildcard under the host's name": {host, acmeEntry(t, later, "*.example.com")},
		"the host and its wildcard":        {host, acmeEntry(t, later, host, "*.example.com")},
		"the host and a sibling":           {host, acmeEntry(t, later, host, "shop.example.com")},
		"another host's certificate":       {host, acmeEntry(t, later, "shop.example.com")},
		"an expired certificate":           {host, acmeEntry(t, appTLSNow.Add(-time.Minute), host)},
		"a key that is not its own":        {host, mismatched},
		"the wildcard's own entry":         {"*.example.com", acmeEntry(t, later, "*.example.com")},
		"an imported certificate":          {host + "+import", acmeEntry(t, later, host)},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAppTLSRig(t, host)
			r.cache(entry.file, entry.body)
			r.pass()
			if r.published(host) != nil {
				t.Fatal("published")
			}
		})
	}
}

func TestAppTLSWithdrawsWhenTheGrantGoes(t *testing.T) {
	const host = "mail.example.com"
	for name, change := range map[string]func(*appTLSRig){
		"revoked":             func(r *appTLSRig) { r.rows[0].Caps = "port:993" },
		"route removed":       func(r *appTLSRig) { r.rows = nil },
		"no longer unit":      func(r *appTLSRig) { r.rows[0].Backing = "" },
		"now a platform name": func(r *appTLSRig) { r.rows[0].Platform = true },
	} {
		t.Run(name, func(t *testing.T) {
			r := newAppTLSRig(t, host)
			r.cache(host, acmeEntry(t, appTLSNow.Add(time.Hour), host))
			r.pass()
			if r.published(host) == nil {
				t.Fatal("not published to begin with")
			}
			change(r)
			r.pass()
			if r.published(host) != nil {
				t.Fatal("the key outlived its grant")
			}
		})
	}
}

// Not knowing the grants neither hands a key out nor takes one away.
func TestAppTLSLeavesFoldersAloneWhenGrantsAreUnknown(t *testing.T) {
	const host = "mail.example.com"
	for name, change := range map[string]func(*appTLSRig){
		"the registry cannot be read": func(r *appTLSRig) { r.rowErr = errors.New("locked") },
		"the caps column is damaged":  func(r *appTLSRig) { r.rows[0].Caps = "tls-cert,gpu" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newAppTLSRig(t, host)
			change(r)
			r.cache(host, acmeEntry(t, appTLSNow.Add(2*time.Hour), host))
			r.pass()
			if r.published(host) != nil {
				t.Fatal("published without a readable grant")
			}
			// The published one is older than the cache's, so a pass that
			// acted would replace it.
			body := acmeEntry(t, appTLSNow.Add(time.Hour), host)
			path := filepath.Join(r.root, host, caps.TLSFileName)
			if err := os.WriteFile(path, body, 0o444); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			r.pass()
			after, err := os.Stat(path)
			if err != nil || !os.SameFile(before, after) || !bytes.Equal(r.published(host), body) {
				t.Fatalf("the published certificate changed without a readable grant (%v)", err)
			}
		})
	}
}

// A stage too young to remove when the agent starts goes on a later pass.
func TestAppTLSRemovesAbandonedStages(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("safefile.Reap does its work on Linux only")
	}
	const host = "mail.example.com"
	r := newAppTLSRig(t, host)
	stage := filepath.Join(r.root, host, safefile.StagePrefix+strings.Repeat("ab", 16))
	data := filepath.Join(stage, "data")
	if err := os.Mkdir(stage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(data, acmeEntry(t, appTLSNow, host), 0o600); err != nil {
		t.Fatal(err)
	}
	r.pass()
	if _, err := os.Stat(data); err != nil {
		t.Fatalf("a stage that may still be in use was removed: %v", err)
	}
	old := time.Now().Add(-2 * time.Hour)
	for _, p := range []string{data, stage} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	r.pass()
	if _, err := os.Stat(stage); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the abandoned stage is still there: %v", err)
	}
}

// Root chowns the folders to the user the agent runs as, and the edge unit
// may write exactly the tree tmpfiles makes for them.
func TestAppTLSPathsAgree(t *testing.T) {
	if caps.TLSOwner != serviceUser {
		t.Fatalf("caps.TLSOwner = %q, the agent runs as %q", caps.TLSOwner, serviceUser)
	}
	if want := "d " + caps.TLSRoot + " 0750 root " + serviceUser + " -\n"; !strings.Contains(tmpfilesConf, want) {
		t.Fatalf("tmpfiles lacks %q", want)
	}
	unit, err := os.ReadFile("units/carlos-edge.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "\nReadWritePaths=-"+caps.TLSRoot+"\n") {
		t.Fatalf("carlos-edge.service cannot write %s", caps.TLSRoot)
	}
}
