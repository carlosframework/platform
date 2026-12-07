package pushsubmit

import (
	"encoding/json"
	"strings"
	"testing"
)

func good() Request {
	return Request{
		DeviceToken: strings.Repeat("ab", 32), Topic: "works.oficina.equipo", PushType: "alert", Priority: 10,
		Environment: "production", Payload: json.RawMessage(`{"aps": {"alert": "hi <b>"}}`),
	}
}

// A case per design §4.1 rule.
func TestValidateRules(t *testing.T) {
	neg := int64(-1)
	zero := int64(0)
	cases := []struct {
		name string
		mut  func(*Request)
		code string
	}{
		{"valid", func(*Request) {}, ""},
		{"valid background at 5", func(r *Request) { r.PushType, r.Priority = "background", 5 }, ""},
		{"valid liveactivity", func(r *Request) { r.PushType, r.Topic = "liveactivity", "works.oficina.equipo.push-type.liveactivity" }, ""},
		{"valid upper-case hex, long token", func(r *Request) { r.DeviceToken = strings.Repeat("AB", 512) }, ""},
		{"valid expiration 0", func(r *Request) { r.Expiration = &zero }, ""},
		{"valid apns_id", func(r *Request) { r.APNsID = "0a6f8c1e-6c1b-4b8e-9d3c-2f0a1b2c3d4e" }, ""},
		{"valid development", func(r *Request) { r.Environment = "development" }, ""},
		{"empty token", func(r *Request) { r.DeviceToken = "" }, CodeBadRequest},
		{"odd-length token", func(r *Request) { r.DeviceToken = "abc" }, CodeBadRequest},
		{"non-hex token", func(r *Request) { r.DeviceToken = "zz" }, CodeBadRequest},
		{"token over the cap", func(r *Request) { r.DeviceToken = strings.Repeat("ab", 513) }, CodeBadRequest},
		{"voip", func(r *Request) { r.PushType = "voip" }, CodeBadRequest},
		{"no push type", func(r *Request) { r.PushType = "" }, CodeBadRequest},
		{"background at 10", func(r *Request) { r.PushType = "background" }, CodeBadRequest},
		{"priority 1", func(r *Request) { r.Priority = 1 }, CodeBadRequest},
		{"liveactivity without the suffix", func(r *Request) { r.PushType = "liveactivity" }, CodeBadRequest},
		{"the suffix on an alert", func(r *Request) { r.Topic = "works.oficina.equipo.push-type.liveactivity" }, CodeBadRequest},
		{"topic not a bundle", func(r *Request) { r.Topic = "equipo" }, CodeBadRequest},
		{"topic with a slash", func(r *Request) { r.Topic = "works/oficina.equipo" }, CodeBadRequest},
		{"collapse id 65 bytes", func(r *Request) { r.CollapseID = strings.Repeat("c", 65) }, CodeBadRequest},
		{"negative expiration", func(r *Request) { r.Expiration = &neg }, CodeBadRequest},
		{"upper-case apns_id", func(r *Request) { r.APNsID = "0A6F8C1E-6C1B-4B8E-9D3C-2F0A1B2C3D4E" }, CodeBadRequest},
		{"apns_id not a UUID", func(r *Request) { r.APNsID = "card-123" }, CodeBadRequest},
		{"sandbox", func(r *Request) { r.Environment = "sandbox" }, CodeBadRequest},
		{"no payload", func(r *Request) { r.Payload = nil }, CodeBadRequest},
		{"payload an array", func(r *Request) { r.Payload = json.RawMessage(`[1,2]`) }, CodeBadRequest},
		{"payload null", func(r *Request) { r.Payload = json.RawMessage(`null`) }, CodeBadRequest},
		{"payload not JSON", func(r *Request) { r.Payload = json.RawMessage(`{"a":`) }, CodeBadRequest},
		{"payload 4097 compacted", func(r *Request) {
			r.Payload = json.RawMessage(`{"a": "` + strings.Repeat("x", MaxPayload-8+1) + `"}`)
		}, CodePayloadTooLarge},
	}
	for _, c := range cases {
		r := good()
		c.mut(&r)
		if _, code := r.Validate(); code != c.code {
			t.Errorf("%s: code %q, want %q", c.name, code, c.code)
		}
	}
	// 4096 compacted bytes pass; the whitespace does not count.
	r := good()
	r.Payload = json.RawMessage(`{"a":   "` + strings.Repeat("x", MaxPayload-8) + `"}`)
	p, code := r.Validate()
	if code != "" || len(p) != MaxPayload {
		t.Fatalf("4096 compacted: %q, %d bytes", code, len(p))
	}
}

// Validate's payload is compacted and keeps <, > and & as they are; Encode
// carries it to the pusher unchanged.
func TestPayloadBytesSurviveTheHop(t *testing.T) {
	r := good()
	p, _ := r.Validate()
	if string(p) != `{"aps":{"alert":"hi <b>"}}` {
		t.Fatalf("compacted %s", p)
	}
	r.Payload = p
	b, err := Encode(SendRequest{Account: "abcxyz", App: "equipo", Host: "h.example.com", Request: r})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"payload":{"aps":{"alert":"hi <b>"}}`) || strings.Contains(string(b), `\u003c`) {
		t.Fatalf("encoded %s", b)
	}
	var back SendRequest
	if err := json.Unmarshal(b, &back); err != nil || back.Host != "h.example.com" || back.DeviceToken != r.DeviceToken {
		t.Fatalf("decoded %+v, %v", back, err)
	}
	if again, _ := back.Validate(); string(again) != string(p) {
		t.Fatalf("the pusher's compaction %s differs from the agent's %s", again, p)
	}
}
