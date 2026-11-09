package parity

import (
	"bytes"
	"strings"
	"testing"
)

func pageFixture(t *testing.T) ([]Row, []Package) {
	t.Helper()
	rows := mustParse(t, tsv(
		row("logs", "zeta", "both", "logs", "GET /a/{sqid}/apps/{app}/logs", "", "", "tail | follow"),
		row("apps-list", "apps", "both", "apps ; apps show", "GET /a/{sqid}/apps", "", "", ""),
		row("moves", "apps", "gap", "instances move [--region]", "", "wp-instances", "", ""),
		row("login", "auth", "auth", "login", "GET /login", "", "", "sign-in plumbing"),
		row("snap", "demo", "internal", "__demo-snapshot", "", "", "", "runs before the switch"),
	))
	pkgs := []Package{
		{ID: "wp-instances", Title: "Instances, including region moves", Discussion: 812, Line: 2},
		{ID: "wp-settings", Title: "Small settings forms", Line: 3},
	}
	return rows, pkgs
}

func TestRenderHeaderAndNotice(t *testing.T) {
	rows, pkgs := pageFixture(t)
	out := string(Render(rows, pkgs))
	if !strings.HasPrefix(out, "# CLI and console parity\n\n") {
		t.Fatalf("page does not start with the title:\n%s", out)
	}
	notice := strings.SplitN(out, "\n", 4)[2]
	if !strings.Contains(notice, "parity/parity.tsv") || !strings.Contains(notice, "make parity-doc") {
		t.Fatalf("second paragraph %q is not the generated-file notice", notice)
	}
}

func TestRenderCountsCustomerOnly(t *testing.T) {
	rows, pkgs := pageFixture(t)
	out := string(Render(rows, pkgs))
	counts := section(t, out, "## Counts")
	for _, want := range []string{"| both | 2 |", "| gap | 1 |", "| partial | 0 |", "| Total | 3 |"} {
		if !strings.Contains(counts, want) {
			t.Errorf("counts lack %q:\n%s", want, counts)
		}
	}
	if strings.Contains(counts, "auth") || strings.Contains(counts, "internal") {
		t.Errorf("counts include a non-customer status:\n%s", counts)
	}
	line := "Only top-level CLI commands are checked against main.go. Subcommand rows stay hand-maintained until slice 4's registry."
	i, j := strings.Index(counts, line), strings.Index(counts, "| Status |")
	if i < 0 || j < 0 || i > j {
		t.Errorf("the slice 4 line is not above the counts table:\n%s", counts)
	}
}

func TestRenderAreas(t *testing.T) {
	rows, pkgs := pageFixture(t)
	out := string(Render(rows, pkgs))
	ia, iz := strings.Index(out, "\n## apps\n"), strings.Index(out, "\n## zeta\n")
	if ia < 0 || iz < 0 || ia > iz {
		t.Fatalf("areas missing or not alphabetical:\n%s", out)
	}
	if strings.Contains(out, "\n## auth\n") || strings.Contains(out, "\n## demo\n") {
		t.Fatalf("an area with only non-customer rows got a section:\n%s", out)
	}
	apps := section(t, out, "## apps")
	il, im := strings.Index(apps, "| apps-list |"), strings.Index(apps, "| moves |")
	if il < 0 || im < 0 || il > im {
		t.Fatalf("apps rows missing or not in file order:\n%s", apps)
	}
	for _, want := range []string{"`apps`<br>`apps show`", "`GET /a/{sqid}/apps`", "`instances move [--region]`", "[wp-instances](#wp-instances)"} {
		if !strings.Contains(apps, want) {
			t.Errorf("apps section lacks %q:\n%s", want, apps)
		}
	}
	if zeta := section(t, out, "## zeta"); !strings.Contains(zeta, `tail \| follow`) {
		t.Errorf("pipe in note not escaped:\n%s", zeta)
	}
}

func TestRenderWorkPackages(t *testing.T) {
	rows, pkgs := pageFixture(t)
	wp := section(t, string(Render(rows, pkgs)), "## Work packages")
	if !strings.Contains(wp, `<a id="wp-instances"></a>`) || !strings.Contains(wp, `<a id="wp-settings"></a>`) {
		t.Fatalf("package anchors missing:\n%s", wp)
	}
	inst := wp[strings.Index(wp, `<a id="wp-instances">`):strings.Index(wp, `<a id="wp-settings">`)]
	if !strings.Contains(inst, "Instances, including region moves") || !strings.Contains(inst, "#812") || !strings.Contains(inst, "`moves`") {
		t.Errorf("wp-instances lacks title, discussion or its gap row:\n%s", inst)
	}
	settings := wp[strings.Index(wp, `<a id="wp-settings">`):]
	if strings.Contains(settings, "Discussion #") || !strings.Contains(settings, "No gap rows") {
		t.Errorf("wp-settings shows a discussion it does not have, or lists rows:\n%s", settings)
	}
}

func TestRenderOutsideCustomerParity(t *testing.T) {
	rows, pkgs := pageFixture(t)
	outside := section(t, string(Render(rows, pkgs)), "## Outside customer parity")
	ia, ii := strings.Index(outside, "### auth"), strings.Index(outside, "### internal")
	if ia < 0 || ii < 0 || ia > ii {
		t.Fatalf("outside groups missing or out of order:\n%s", outside)
	}
	if !strings.Contains(outside, "| login |") || !strings.Contains(outside, "`__demo-snapshot`") {
		t.Fatalf("outside rows missing:\n%s", outside)
	}
	if strings.Contains(outside, "### operator") {
		t.Fatalf("empty status group rendered:\n%s", outside)
	}
	if !strings.HasSuffix(string(Render(rows, pkgs)), outside) {
		t.Fatalf("outside customer parity is not the final section")
	}
}

func TestRenderDeterministic(t *testing.T) {
	rows, pkgs := pageFixture(t)
	a, b := Render(rows, pkgs), Render(rows, pkgs)
	if !bytes.Equal(a, b) {
		t.Fatal("two renders differ")
	}
	if !bytes.HasSuffix(a, []byte("\n")) || bytes.HasSuffix(a, []byte("\n\n")) {
		t.Fatal("page should end with exactly one newline")
	}
}

// section returns the text from heading to the next heading of the same
// level, or the end.
func section(t *testing.T, page, heading string) string {
	t.Helper()
	i := strings.Index(page, "\n"+heading+"\n")
	if i < 0 {
		t.Fatalf("no %q section in:\n%s", heading, page)
	}
	rest := page[i+1:]
	level := heading[:strings.Index(heading, " ")+1]
	if j := strings.Index(rest[len(heading):], "\n"+level); j >= 0 {
		return rest[:len(heading)+j+1]
	}
	return rest
}
