package edge

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
)

// viewFile is one edges file body for the holder view tests. gen is an RFC 3339
// generation; the dial fields are the same EIP and private address for every
// box so the dial is the only thing a case reads off the address.
func viewFile(box, region, placement string, gen time.Time, bucket, fp string) string {
	return fmt.Sprintf(`{"v":1,"box":%q,"eip":"9.9.9.%d","private_ip":"10.0.1.%d","private_cidr":"10.0.0.0/16","region":%q,"placement":%q,"generation":%q,"data_bucket":%q,"secrets_key_fp":%q,"hosts":{}}`,
		box, len(box), len(box), region, placement, gen.UTC().Format(time.RFC3339), bucket, fp)
}

// boxOf is the box label a test file body carries.
func boxOf(t *testing.T, body string) string {
	t.Helper()
	var f edgesFileView
	if err := json.Unmarshal([]byte(body), &f); err != nil {
		t.Fatal(err)
	}
	return f.Box
}

func TestHolderViewRules(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	type peer struct {
		name string
		body string
		in   bool
	}
	own := viewFile("a", "ie", "p", now, "bkt", "fp1")
	peers := []peer{
		{"fresh", viewFile("b", "ie", "p", now.Add(-time.Minute), "bkt", "fp1"), true},
		// A generation moves only when the file is rewritten, so a healthy
		// box's is arbitrarily old: the view does not age files.
		{"old", viewFile("c", "ie", "p", now.Add(-12*time.Hour), "bkt", "fp1"), true},
		{"region", viewFile("e", "uk", "p", now, "bkt", "fp1"), false},
		{"placement", viewFile("f", "ie", "q", now, "bkt", "fp1"), false},
		{"nobucket", viewFile("g", "ie", "p", now, "", "fp1"), false},
		{"bucket", viewFile("h", "ie", "p", now, "other", "fp1"), false},
		{"fp", viewFile("i", "ie", "p", now, "bkt", "fp2"), false},
		{"emptyfp", viewFile("j", "ie", "p", now, "bkt", ""), false},
		{"nogen", `{"v":1,"box":"k","eip":"1.2.3.4","region":"ie","placement":"p","data_bucket":"bkt","secrets_key_fp":"fp1","hosts":{}}`, true},
		{"badgen", `{"v":1,"box":"l","eip":"1.2.3.4","region":"ie","placement":"p","generation":"yesterday","data_bucket":"bkt","secrets_key_fp":"fp1","hosts":{}}`, true},
	}
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/a.json", own)
	for _, p := range peers {
		// Under its own box's key: a body is read only there (hunt H3-M4).
		putJSON(t, s, edgesfile.Key(boxOf(t, p.body)), p.body)
	}
	m := newHomeMap(s, "a")
	refreshHomeMap(t, m)
	for _, p := range peers {
		_, ok := m.boxInView(boxOf(t, p.body), now)
		if ok != p.in {
			t.Errorf("%s: in view = %v, want %v", p.name, ok, p.in)
		}
	}
	if _, ok := m.boxInView("a", now); ok {
		t.Error("this box is in its own view")
	}
	if _, ok := m.boxInView("nobody", now); ok {
		t.Error("an unknown box is in view")
	}
	if _, ok := m.boxInView("", now); ok {
		t.Error("the empty label is in view")
	}

	// Both empty secrets fingerprints are equal.
	s2 := meshTestStore(t)
	putJSON(t, s2, "control/edges/a.json", viewFile("a", "ie", "p", now, "bkt", ""))
	putJSON(t, s2, "control/edges/b.json", viewFile("b", "ie", "p", now, "bkt", ""))
	putJSON(t, s2, "control/edges/c.json", viewFile("c", "ie", "p", now, "bkt", "fp1"))
	m2 := newHomeMap(s2, "a")
	refreshHomeMap(t, m2)
	if _, ok := m2.boxInView("b", now); !ok {
		t.Error("both fingerprints empty is a mismatch")
	}
	if _, ok := m2.boxInView("c", now); ok {
		t.Error("own fingerprint empty and the peer's set is in view")
	}

	// This box's own file absent: nothing is in view.
	s3 := meshTestStore(t)
	putJSON(t, s3, "control/edges/b.json", viewFile("b", "ie", "p", now, "bkt", "fp1"))
	m3 := newHomeMap(s3, "a")
	refreshHomeMap(t, m3)
	if _, ok := m3.boxInView("b", now); ok {
		t.Error("a box is in view with no file of our own")
	}
	// Own bucket empty: nothing is in view either.
	s4 := meshTestStore(t)
	putJSON(t, s4, "control/edges/a.json", viewFile("a", "ie", "p", now, "", "fp1"))
	putJSON(t, s4, "control/edges/b.json", viewFile("b", "ie", "p", now, "", "fp1"))
	m4 := newHomeMap(s4, "a")
	refreshHomeMap(t, m4)
	if _, ok := m4.boxInView("b", now); ok {
		t.Error("a box is in view with no data bucket on either side")
	}
}

func TestHolderViewDialsPrivateWithRegionHA(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/a.json", viewFile("a", "ie", "p", now, "bkt", "fp"))
	putJSON(t, s, "control/edges/bb.json", viewFile("bb", "ie", "p", now, "bkt", "fp"))
	for _, ha := range []bool{false, true} {
		m := newHomeMap(s, "a")
		m.privateDial = ha
		refreshHomeMap(t, m)
		dial, ok := m.boxInView("bb", now)
		want := "9.9.9.2"
		if ha {
			want = "10.0.1.2"
		}
		if !ok || dial != want {
			t.Errorf("region HA %v: dial = %q (ok=%v), want %q", ha, dial, ok, want)
		}
	}
}

func TestHopVerifiedExported(t *testing.T) {
	r := httptest.NewRequest("GET", "http://x.test/", nil)
	if HopVerified(r) {
		t.Error("a plain request is a verified hop")
	}
	if !HopVerified(r.WithContext(withHopVerified(r.Context()))) {
		t.Error("a request marked as a verified hop is not")
	}
}
