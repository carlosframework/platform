package caps

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mailSet(t *testing.T) *Set {
	t.Helper()
	var s Set
	raw := `{"v": 1, "command": "mailhost", "daemon": true, "ports": [{"port": 993}, {"port": 465}], "tls_cert": true}`
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !s.TLSCert || len(s.Notes()) != 0 {
		t.Fatalf("decoded %+v, notes %v; want TLSCert and no notes", s, s.Notes())
	}
	return &s
}

func TestTLSCertRendersOnlyWhenDeclaredAndGranted(t *testing.T) {
	want := string(readGolden(t, "mailhost.service.conf"))
	got, err := RenderService("mailhost", mailSet(t), Grants{TLSCert: true})
	if err != nil || string(got) != want {
		t.Fatalf("RenderService = %q, %v; want %q", got, err, want)
	}

	ungranted, err := RenderService("mailhost", mailSet(t), Grants{})
	if err != nil || strings.Contains(string(ungranted), "tls") {
		t.Fatalf("ungranted = %q, %v; want no certificate lines", ungranted, err)
	}
	undeclared, err := RenderService("mailhost", &Set{V: 1}, Grants{TLSCert: true})
	if err != nil || undeclared != nil {
		t.Fatalf("undeclared = %q, %v; want nothing", undeclared, err)
	}
}

func TestTLSCertGrantColumn(t *testing.T) {
	col, err := Grant("port:993", TLSCertToken)
	if err != nil || col != "port:993,tls-cert" {
		t.Fatalf("Grant = %q, %v", col, err)
	}
	if again, err := Grant(col, TLSCertToken); err != nil || again != col {
		t.Fatalf("re-grant = %q, %v; want the same bytes", again, err)
	}
	g, err := ParseGrants(col)
	if err != nil || !g.TLSCert || !g.Has(TLSCertToken) || g.HostRole || g.DocEngine {
		t.Fatalf("ParseGrants = %+v, %v", g, err)
	}
	if _, err := ParseGrants("tls-cert,tls-cert"); err == nil {
		t.Fatal("a duplicate tls-cert parsed")
	}
	if col, err = Revoke(col, TLSCertToken); err != nil || col != "port:993" {
		t.Fatalf("Revoke = %q, %v", col, err)
	}
}

// The folder is there before the drop-in that binds it, and only for a route
// that both declares and holds the grant.
func TestConvergeMakesTheCertificateFolderFirst(t *testing.T) {
	o, _, _, _ := testOps(t)
	p := Plan{Host: "mail.example.com", App: "mailhost", Set: mailSet(t), Grants: Grants{TLSCert: true}}
	svc, _ := DropInPaths(o.EtcDir, p.Host)
	var made []string
	o.EnsureTLS = func(host string) error {
		made = append(made, host)
		mustNotExist(t, svc)
		return nil
	}
	if _, err := Converge(o, p); err != nil {
		t.Fatalf("Converge: %v", err)
	}
	if len(made) != 1 || made[0] != p.Host {
		t.Fatalf("folders made = %v, want one for %s", made, p.Host)
	}
	if got := string(readFile(t, svc)); !strings.Contains(got, "BindReadOnlyPaths=/etc/carlos/tls/%i:/opt/carlos/tls\n") {
		t.Fatalf("drop-in = %q", got)
	}

	made = nil
	o.EnsureTLS = func(host string) error { made = append(made, host); return nil }
	p.Grants = Grants{}
	if _, err := Converge(o, p); err != nil {
		t.Fatalf("Converge after revoke: %v", err)
	}
	if len(made) != 0 {
		t.Fatalf("an ungranted route had a folder made: %v", made)
	}
	if got := string(readFile(t, svc)); strings.Contains(got, "tls") {
		t.Fatalf("the revoked drop-in still binds the folder: %q", got)
	}
}

func TestCertificateFolderFailureRefusesThePlan(t *testing.T) {
	o, f, logs, _ := testOps(t)
	o.EnsureTLS = func(string) error { return errors.New("no such folder") }
	p := Plan{Host: "mail.example.com", App: "mailhost", Set: mailSet(t), Grants: Grants{TLSCert: true}}
	if _, err := Converge(o, p); err == nil {
		t.Fatal("Converge bound a folder it could not make")
	}
	svc, sock := DropInPaths(o.EtcDir, p.Host)
	mustNotExist(t, svc)
	mustNotExist(t, sock)
	if len(f.calls) != 0 || !hasLog(*logs, "refusing the whole plan") {
		t.Fatalf("calls %v, logs %v", f.calls, *logs)
	}
}

func TestMakeTLSDir(t *testing.T) {
	uid, gid := os.Getuid(), os.Getgid()
	base := filepath.Join(t.TempDir(), "tls")
	if err := makeTLSDir(base, "mail.example.com", uid, gid); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing base: %v, want ErrNotExist", err)
	}
	if err := os.Mkdir(base, 0o750); err != nil {
		t.Fatal(err)
	}
	for range 2 { // idempotent
		if err := makeTLSDir(base, "mail.example.com", uid, gid); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(base, "mail.example.com")
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
		t.Fatalf("folder = %v, %v", fi, err)
	}

	// A name that is not a hostname changes nothing, the base least of all.
	for _, host := range []string{"", ".", "..", "/", "//", "/mail.example.com", "a/b", "../tls", "mail.example.com/", "mail.example.com/.",
		".example.com", "mail..com", "-a.example.com", "*.example.com", "Mail.example.com", "a\nb", "a\x00b", strings.Repeat("a.", 127) + "aa"} {
		if err := makeTLSDir(base, host, uid, gid); err == nil {
			t.Errorf("makeTLSDir accepted %q", host)
		}
	}
	if fi, err := os.Lstat(base); err != nil || fi.Mode().Perm() != 0o750 {
		t.Fatalf("the base changed: %v, %v", fi, err)
	}
	if entries, err := os.ReadDir(base); err != nil || len(entries) != 1 {
		t.Fatalf("the base holds %v, %v; want the one folder", entries, err)
	}

	// Root must never chown through an entry it did not make.
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(base, "link.example.com")); err != nil {
		t.Fatal(err)
	}
	if err := makeTLSDir(base, "link.example.com", uid, gid); err == nil {
		t.Fatal("a symlink was accepted as the folder")
	}
	// Nor work in a base somebody else can write to.
	if err := os.Chmod(base, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := makeTLSDir(base, "mail.example.com", uid, gid); err == nil {
		t.Fatal("a group-writable base was accepted")
	}
}
