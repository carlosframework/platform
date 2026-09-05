package console

import (
	"context"
	"testing"
)

// The hosting half of armed (discussion #110). Before it, armed was
// reachability alone — an edge-membership fact — while every consumer reads
// the set as "regions that can take an instance right now". On tito those two
// diverged for five of six regions: reachable boxes that had never been told
// a CARLOS_HIBERNATE_BUCKET, so their activators never armed, so an instance
// placed there was accepted, staged and routed and then served 502 forever. A
// box's published data_bucket is its own answer to "can I host", and it is
// the same env that arms the activator.
func TestArmedPlacementsRequiresHosting(t *testing.T) {
	fx, _ := instanceFixture(t, "code-inst-armedhosting")
	ctx := context.Background()
	put := func(key, body string) {
		t.Helper()
		if _, err := fx.rel.Put(ctx, key, []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}

	// Dormant: no box in the fleet publishes a data bucket at all, so the
	// hosting gate must not fire and armed stays exactly the reachability
	// answer these boxes have always had. A fleet whose boxes predate the
	// field must not lose every region the day this console rolls.
	put("control/edges/uk-box.json", `{"v":1,"box":"uk-box","eip":"1.2.3.4","placement":"uk","hosts":{}}`)
	put("control/edges/se-box.json", `{"v":1,"box":"se-box","eip":"","placement":"se","hosts":{}}`)
	set, published := armedPlacements(ctx, fx.rel)
	if !published {
		t.Fatal("published = false, want true: both files carry a placement code")
	}
	if !set["uk"] {
		t.Error("uk unarmed while the fleet publishes no data bucket at all — the gate must stay dormant")
	}
	if set["se"] {
		t.Error("se armed with no EIP — the reachability half must still apply")
	}

	// One box publishes a data bucket. That is what makes every other box's
	// silence on the field meaningful, so uk — reachable, but never told a
	// hibernate bucket — is now correctly unarmed.
	put("control/edges/ie-box.json", `{"v":1,"box":"ie-box","eip":"5.6.7.8","placement":"ie","data_bucket":"carlos-tito-ie-1","hosts":{}}`)
	set, published = armedPlacements(ctx, fx.rel)
	if !published {
		t.Fatal("published = false, want true")
	}
	if !set["ie"] {
		t.Error("ie unarmed: it is reachable and publishes a data bucket")
	}
	if set["uk"] {
		t.Error("uk armed: reachable, but it publishes no data bucket, so its activator is not armed and an instance placed there would serve 502 forever")
	}
	if set["se"] {
		t.Error("se armed: neither reachable nor hosting")
	}

	// A region arms itself the moment its box's host.env grows the variable —
	// no console change and no console restart, just the box's next
	// edges-file pass republishing the file it always publishes.
	_, etag, err := fx.rel.Get(ctx, "control/edges/uk-box.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, "control/edges/uk-box.json",
		[]byte(`{"v":1,"box":"uk-box","eip":"1.2.3.4","placement":"uk","data_bucket":"carlos-tito-uk-1","hosts":{}}`), etag); err != nil {
		t.Fatal(err)
	}
	if set, _ = armedPlacements(ctx, fx.rel); !set["uk"] {
		t.Error("uk still unarmed after publishing a data bucket")
	}
}
