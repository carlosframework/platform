package edge

import "testing"

// hunt H3-M4 (Opus verifier). annie really homes shop.example.com and
// publishes control/edges/annie.json. Anyone who can write the deployment
// bucket adds control/edges/zz.json naming a box that does not exist, an
// address it controls and a stamp no real claim will reach. Every other edge
// (carol here) folds it through the real Refresh -> refreshHosts ->
// foldHomes, where dialBeats (homemap.go:834) lets the higher stamp take the
// dial. SECURE: the dial target stays annie's.
//
// This pins only the narrowing (a body must name its key's box). The same
// writer can put control/edges/mallory.json naming mallory, which passes it:
// H3-M4 stays open until routing claims are authenticated (parseEdgesFile).
func TestHunt_H3_M4_ForgedEdgesFileTakesTheDial(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"annie","eip":"198.51.100.10","hosts":{"shop.example.com":{"role":"home","platform":true,"account":"bab","app":"shop","stamp":7}}}`)
	putJSON(t, s, "control/edges/zz.json", `{"v":1,"box":"mallory","eip":"203.0.113.66","hosts":{"shop.example.com":{"role":"home","platform":true,"account":"bab","app":"shop","stamp":9223372036854775807}}}`)
	m := newHomeMap(s, "carol")
	refreshHomeMap(t, m)
	eip, box, ok := m.Home("shop.example.com")
	if !ok || box != "annie" || eip != "198.51.100.10" {
		t.Fatalf("H3-M4: Home(shop.example.com) = %q %q %v; a file under control/edges/zz.json naming box %q took the dial from annie",
			eip, box, ok, box)
	}
}

// The object key and the body's box are never compared (parseEdgesFile,
// homemap.go:653): a file under one box's key names another box. SECURE:
// refused.
func TestHunt_H3_M4_EdgesFileKeyAndBoxDisagree(t *testing.T) {
	s := meshTestStore(t)
	putJSON(t, s, "control/edges/annie.json", `{"v":1,"box":"mallory","eip":"203.0.113.66","hosts":{"blog.example.com":{"role":"home"}}}`)
	m := newHomeMap(s, "carol")
	refreshHomeMap(t, m)
	if eip, box, ok := m.Home("blog.example.com"); ok {
		t.Fatalf("H3-M4: control/edges/annie.json whose body says box %q was folded: Home = %q %q", box, eip, box)
	}
}
