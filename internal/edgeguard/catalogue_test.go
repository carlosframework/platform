package edgeguard

import (
	"fmt"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/reqrec"
)

func TestCatalogueParses(t *testing.T) {
	rs := Rules()
	if len(rs) == 0 {
		t.Fatal("no rules")
	}
	if _, v, err := parseCatalogue(catalogueData); err != nil || v != Version {
		t.Fatalf("catalogue.txt parses to version %d, %v; Version is %d", v, err, Version)
	}
	seen := map[string]bool{}
	sawProbe := false
	for _, r := range rs {
		parts := strings.Split(r.ID, ".")
		if len(parts) != 3 || parts[0] != r.Tier.String() || parts[1] != r.Group || parts[2] == "" {
			t.Errorf("rule %q (tier %s, group %s) is not tier.group.name", r.ID, r.Tier, r.Group)
		}
		if seen[r.ID] {
			t.Errorf("duplicate id %q", r.ID)
		}
		seen[r.ID] = true
		switch r.Tier {
		case reqrec.TierHard:
			if sawProbe {
				t.Errorf("hard rule %q comes after a probe rule", r.ID)
			}
		case reqrec.TierProbe:
			sawProbe = true
		default:
			t.Errorf("rule %q has tier %s", r.ID, r.Tier)
		}
	}
}

func TestCatalogueRuleHashesUnique(t *testing.T) {
	seen := map[uint32]string{}
	for _, r := range Rules() {
		h := reqrec.RuleHash(r.ID)
		if other, dup := seen[h]; dup {
			t.Errorf("%q and %q share hash %08x", r.ID, other, h)
		}
		seen[h] = r.ID
		got, ok := RuleByHash(h)
		if !ok || got.ID != r.ID {
			t.Errorf("RuleByHash(%08x) = %v, %v; want %q", h, got, ok, r.ID)
		}
	}
}

func TestRuleByID(t *testing.T) {
	for _, r := range Rules() {
		got, ok := RuleByID(r.ID)
		if !ok || got.ID != r.ID || got.Mode != r.Mode {
			t.Errorf("RuleByID(%q) = %v, %v", r.ID, got, ok)
		}
	}
	for _, id := range []string{"", "hard.secrets", "hard.secrets.nosuch", "HARD.SECRETS.ENV"} {
		if got, ok := RuleByID(id); ok {
			t.Errorf("RuleByID(%q) = %v, want no rule", id, got)
		}
	}
}

func TestCatalogueAdminIsBurst(t *testing.T) {
	admin := 0
	for _, r := range Rules() {
		if r.Group == "admin" {
			admin++
			if r.Mode != ModeBurst {
				t.Errorf("%s has mode %s, want burst", r.ID, r.Mode)
			}
		} else if r.Mode == ModeBurst {
			t.Errorf("%s is burst but not in group admin", r.ID)
		}
	}
	if admin == 0 {
		t.Error("no admin rules")
	}
}

func TestModeString(t *testing.T) {
	for m, want := range map[Mode]string{ModeWatch: "watch", ModeBlock: "block", ModeBurst: "burst"} {
		if got := m.String(); got != want {
			t.Errorf("Mode(%d).String() = %q, want %q", m, got, want)
		}
	}
}

func TestParseRejects(t *testing.T) {
	const ok = "hard a b segment .env watch\n"
	cases := []struct {
		name string
		in   string
		line int
	}{
		{"upper-case pattern", "# version 1\nhard a b segment .ENV watch\n", 2},
		{"unknown kind", "# version 1\n\nhard a b regex .env watch\n", 3},
		{"unknown mode", "# version 1\nhard a b segment .env ban\n", 2},
		{"unknown tier", "# version 1\ntenant a b segment .env watch\n", 2},
		{"duplicate id", "# version 1\n" + ok + "# again\n" + ok, 4},
		{"segglob without star", "# version 1\nhard a b segglob .env watch\n", 2},
		{"segglob with two stars", "# version 1\nhard a b segglob .env.*.* watch\n", 2},
		{"qparam without equals", "# version 1\nhard a b qparam s watch\n", 2},
		{"qparam without name", "# version 1\nhard a b qparam =x watch\n", 2},
		{"missing columns", "# version 1\nhard a b segment .env\n", 2},
		{"extra columns", "# version 1\nhard a b segment .env watch more\n", 2},
		{"bad name", "# version 1\nhard a B_c segment .env watch\n", 2},
		{"exact without slash", "# version 1\nhard a b exact db.sql watch\n", 2},
		{"prefix with trailing slash", "# version 1\nhard a b prefix /pma/ watch\n", 2},
		{"segment holding a slash", "# version 1\nhard a b segment a/b watch\n", 2},
		{"dotdot with a pattern", "# version 1\nhard a b dotdot .. watch\n", 2},
		{"hard after probe", "# version 1\nprobe a b segment .env watch\nhard a c segment .git watch\n", 3},
		{"missing version", ok, 1},
		{"version not a number", "# version x\n" + ok, 1},
		{"empty file", "", 1},
		{"rule before the version line", ok + "# version 1\n", 1},
		{"comment before the version line", "# notes\n# version 1\n" + ok, 1},
		{"second version line", "# version 1\n" + ok + "# version 2\n", 3},
		{"repeated version line", "# version 1\n# version 1\n" + ok, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, err := parseCatalogue([]byte(c.in))
			if err == nil {
				t.Fatal("parseCatalogue accepted it")
			}
			want := fmt.Sprintf("line %d", c.line)
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q does not name %q", err, want)
			}
		})
	}
}

func TestParseAccepts(t *testing.T) {
	rs, v, err := parseCatalogue([]byte("# version 7\n\n# note\nhard a b segment .env watch\nprobe a c qparam s=/x\\y burst\n"))
	if err != nil {
		t.Fatal(err)
	}
	if v != 7 || len(rs) != 2 || rs[0].ID != "hard.a.b" || rs[1].Mode != ModeBurst {
		t.Fatalf("got version %d, rules %+v", v, rs)
	}
}

// The probe-burst cool-down rule is the edge's, not the catalogue's: a
// reference code or a record naming it finds it like any rule, but no path
// ever matches it, because a cool-down is about the client, not the request.
func TestBurstRuleLookups(t *testing.T) {
	r := BurstRule
	if r.ID != "burst.probe-burst.cooldown" || r.Group != "probe-burst" || r.Tier != reqrec.TierBurst || r.Mode != ModeWatch {
		t.Fatalf("BurstRule = %+v", *r)
	}
	if got, ok := RuleByID(r.ID); !ok || got != r {
		t.Fatalf("RuleByID(%q) = %v, %v; want BurstRule", r.ID, got, ok)
	}
	if got, ok := RuleByHash(reqrec.RuleHash(r.ID)); !ok || got != r {
		t.Fatalf("RuleByHash = %v, %v; want BurstRule", got, ok)
	}
	for _, rule := range Rules() {
		if rule.ID == r.ID || rule.Tier == reqrec.TierBurst {
			t.Fatalf("the catalogue holds %+v; the burst rule is not a catalogue rule", rule)
		}
	}
	for _, p := range []string{"/", "/burst", "/probe-burst/cooldown", "/burst.probe-burst.cooldown", "/.env", "/wp-login.php", "/admin"} {
		if h, ok := Check(p, "q=burst.probe-burst.cooldown"); ok && h.Rule == r {
			t.Fatalf("Check(%q) returned the burst rule", p)
		}
		for _, tier := range []reqrec.Tier{reqrec.TierHard, reqrec.TierProbe, reqrec.TierBurst} {
			if h, ok := CheckTier(p, "", tier); ok && h.Rule == r {
				t.Fatalf("CheckTier(%q, %v) returned the burst rule", p, tier)
			}
		}
	}
}
