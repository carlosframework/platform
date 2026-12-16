package edge

import (
	"testing"
	"time"
)

// TestSigninFarEdgeRefusesBeforeSet: the 65-minute wait of the sign-in
// gate's password precondition (#852 spec §4.2, plan Task 10), against the
// far edge's own check (homeMap.AssetsFor). Every public block of the app
// was published by a pass that started before T_b, the touch's confirmed
// bump, so its at is before T_b on the home box's clock; the touch stamps
// gate_since at or after T_b, and set needs the console's clock over
// gate_since + 65 minutes. With the home box's clock leading the far
// edge's by up to the 5 minutes assetsFutureSkew allows, every far edge
// has stopped accepting every such block by the time set can pass. A wait
// of only the hour would not do.
func TestSigninFarEdgeRefusesBeforeSet(t *testing.T) {
	m := newHomeMap(meshTestStore(t), "annie")
	putAssetsFile(t, m, "betty", "2.2.2.2", "shop.example.com", assetsGolden(t))
	refreshHomeMap(t, m)
	at := goldenAt                            // the latest public block, on the home box's clock
	setPasses := 65*time.Minute + time.Second // set's first passing instant after gate_since
	for _, lead := range []time.Duration{0, time.Minute, assetsFutureSkew} {
		// T_b is after the block's pass began: on the home clock, after at.
		// gate_since is at or after T_b, so on the far edge's clock set
		// passes no earlier than at - lead + 65 min + 1 s.
		farNow := at.Add(-lead).Add(setPasses)
		if _, ok := m.AssetsFor("shop.example.com", farNow); ok {
			t.Errorf("home clock %v ahead: the far edge still accepts the block when set passes (%v after it)", lead, farNow.Sub(at))
		}
	}
	// The wait is the hour plus the skew: an hour alone leaves the block
	// accepted at a far edge 5 minutes behind.
	if _, ok := m.AssetsFor("shop.example.com", at.Add(-assetsFutureSkew).Add(time.Hour+time.Second)); !ok {
		t.Fatal("fixture: with an hour's wait a far edge 5 minutes behind should still accept the block")
	}
	if assetsFreshFor+assetsFutureSkew != 65*time.Minute {
		t.Fatalf("the far edge's bound is %v; the console's wait (65 minutes) must change with it", assetsFreshFor+assetsFutureSkew)
	}
}
