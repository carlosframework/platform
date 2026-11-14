package host

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The mailer's two directories (platform mail submission design §5): both
// root's. The socket directory is group carlos with search, so the agent
// can dial the socket; the key directory is group carlos-mailer, so uid
// carlos cannot traverse it and the key in it is the mailer's alone.
func TestTmpfilesMailerLines(t *testing.T) {
	lines := strings.Split(tmpfilesConf, "\n")
	for _, want := range []string{
		"d /run/carlos-mailer 0750 root carlos -",
		"d /etc/carlos-mailer 0750 root carlos-mailer -",
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("tmpfilesConf lacks %q", want)
		}
	}
	// Nothing else in the conf names the mailer: no tmpfiles line may
	// create, own or seed the key file. The operator writes it by hand.
	for _, l := range lines {
		if strings.Contains(l, "carlos-mailer/") {
			t.Errorf("tmpfilesConf touches a path inside a mailer directory: %q", l)
		}
	}
}

// The sysusers snippet creates the mailer's user (and its group) before
// the group line, so the tmpfiles line naming group carlos-mailer resolves
// on a box whose confs arrive by a staged-tree refresh, with no live
// useradd: systemd-sysusers runs before systemd-tmpfiles-setup, and a
// tmpfiles line whose group does not resolve is dropped.
func TestSysusersCreatesMailer(t *testing.T) {
	root := t.TempDir()
	if err := bootstrap(root, nil); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(root, "etc", "sysusers.d", "carlos.conf"))
	if err != nil {
		t.Fatal(err)
	}
	want := "u carlos-mailer - \"CARLOS mailer\" - /usr/sbin/nologin\ng carlos-sockets -\n"
	if string(b) != want {
		t.Fatalf("sysusers conf = %q, want %q", b, want)
	}
	// The tmpfiles conf bootstrap writes beside it names the group.
	tf, err := os.ReadFile(filepath.Join(root, "etc", "tmpfiles.d", "carlos.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(tf), "d /etc/carlos-mailer 0750 root carlos-mailer -\n") {
		t.Fatal("the staged tmpfiles conf lacks the key directory")
	}
}

// A live bootstrap creates the mailer's user with the same guarded useradd
// as carlos's, and before the tmpfiles conf that names its group is
// written (privilegedPlan runs first on a live root).
func TestPrivilegedPlanCreatesMailer(t *testing.T) {
	plan := privilegedPlan(nil)
	want := []string{"useradd", "--system", "--user-group", "--no-create-home", "--shell", "/usr/sbin/nologin", "carlos-mailer"}
	i := slices.IndexFunc(plan, func(a []string) bool { return slices.Equal(a, want) })
	if i < 0 {
		t.Fatalf("privilegedPlan lacks %v: %v", want, plan)
	}
	if plan[0][len(plan[0])-1] != "carlos" || i != 1 {
		t.Fatalf("the mailer's useradd is step %d, want 1, right after carlos's: %v", i, plan)
	}
	// runPrivileged's existence guard keys on the command's own last
	// argument, so a box that already has the user re-runs cleanly.
	if plan[i][0] != "useradd" || plan[i][len(plan[i])-1] != mailerUser {
		t.Fatalf("the guard cannot see the subject: %v", plan[i])
	}
}
