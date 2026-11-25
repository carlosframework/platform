package console

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/managedboot"
)

// TestManagedEnrolWireMatchesConsole pins the box's wire types to the
// console's: every field of each side survives a round trip through the
// other, byte for byte, with unknown fields refused.
func TestManagedEnrolWireMatchesConsole(t *testing.T) {
	strict := func(raw []byte, v any) {
		t.Helper()
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(v); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	reply := managedEnrolReply{Fleet: "shop", Label: "box-1", TunnelURL: "https://tunnel.example.com", TunnelToken: "token",
		Credentials: fleetstore.Credentials{ID: "AKIAEXAMPLE", Secret: []byte("secret")}, Joining: true,
		Bucket: "bucket", BucketRegion: "eu-west-1", Operation: "op"}
	consoleRaw, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	var box managedboot.EnrolReply
	strict(consoleRaw, &box)
	boxRaw, err := json.Marshal(box)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(consoleRaw, boxRaw) {
		t.Errorf("reply:\nconsole %s\nbox     %s", consoleRaw, boxRaw)
	}
	var back managedEnrolReply
	strict(boxRaw, &back)
	if back.Fleet != reply.Fleet || back.Label != reply.Label || back.TunnelURL != reply.TunnelURL || back.TunnelToken != reply.TunnelToken ||
		back.Credentials.ID != reply.Credentials.ID || !bytes.Equal(back.Credentials.Secret, reply.Credentials.Secret) || back.Joining != reply.Joining ||
		back.Bucket != reply.Bucket || back.BucketRegion != reply.BucketRegion || back.Operation != reply.Operation {
		t.Errorf("reply round trip: %+v", back)
	}

	req := managedboot.EnrolRequest{Token: "t", DataDirEmpty: true, DataDirEntries: 3}
	boxReq, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var consoleReq managedEnrolRequest
	strict(boxReq, &consoleReq)
	again, err := json.Marshal(consoleReq)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(boxReq, again) || consoleReq.Token != "t" || !consoleReq.DataDirEmpty || consoleReq.DataDirEntries != 3 {
		t.Errorf("request:\nbox     %s\nconsole %s", boxReq, again)
	}
	// The handler's own wire reads both fields as present.
	var wire struct {
		Token   string `json:"token"`
		Empty   *bool  `json:"data_dir_empty"`
		Entries *int   `json:"data_dir_entries"`
	}
	strict(boxReq, &wire)
	if wire.Empty == nil || wire.Entries == nil {
		t.Error("the box's request omits a field the enrol handler requires")
	}
}
