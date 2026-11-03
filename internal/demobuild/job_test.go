package demobuild

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestDemoJobSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	j := Job{ID: base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)), DemoID: base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 16)), Account: "shop", App: "tmp-demo-bright-otter-42", Host: "bright-otter-42.demo.example.com", Lifetime: "abcdef0123456789", Fleet: "demo", Box: "box-1", SourceSHA256: strings.Repeat("a", 64), BundleSHA256: strings.Repeat("b", 64), Generation: 1, Attempt: 1, Deadline: now.Add(30 * time.Second)}
	wire, err := SignJob(priv, j)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyJob(pub, wire, now)
	if err != nil || got != j {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if _, err := VerifyJob(pub, wire, j.Deadline); err == nil {
		t.Fatal("accepted at deadline")
	}
	if _, err := VerifyJob(nil, wire, now); err == nil {
		t.Fatal("accepted without key")
	}
	for _, mutate := range []func(*Job){
		func(j *Job) { j.ID = "../escape" },
		func(j *Job) { j.DemoID = "invalid" },
		func(j *Job) { j.Account = "../shop" },
		func(j *Job) { j.App = "shop" },
		func(j *Job) { j.Host = "other.demo.example.com" },
		func(j *Job) { j.Box = "../box" },
		func(j *Job) { j.Fleet = "../demo" },
		func(j *Job) { j.Lifetime = "" },
		func(j *Job) { j.Generation = 0 },
		func(j *Job) { j.Attempt = 0 },
		func(j *Job) { j.SourceSHA256 = strings.Repeat("A", 64) },
		func(j *Job) { j.BundleSHA256 = "" },
		func(j *Job) { j.Deadline = time.Time{} },
	} {
		bad := j
		mutate(&bad)
		if _, err := SignJob(priv, bad); err == nil {
			t.Fatalf("signed invalid job: %+v", bad)
		}
	}
	var envelope map[string]string
	if err := json.Unmarshal(wire, &envelope); err != nil {
		t.Fatal(err)
	}
	// Signatures from other platform protocols cannot authorize a build.
	envelope["sig"] = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte("carlos other v1\n"+envelope["payload"])))
	bad, _ := json.Marshal(envelope)
	if _, err := VerifyJob(pub, bad, now); err == nil {
		t.Fatal("accepted wrong signature domain")
	}
	// Even a valid signature cannot add an executable input to the schema.
	payload, _ := json.Marshal(j)
	payload = append(payload[:len(payload)-1], []byte(`,"shell":"sh"}`)...)
	envelope["payload"] = base64.StdEncoding.EncodeToString(payload)
	envelope["sig"] = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte("carlos demo-build v1\n"+envelope["payload"])))
	bad, _ = json.Marshal(envelope)
	if _, err := VerifyJob(pub, bad, now); err == nil {
		t.Fatal("accepted shell field")
	}
	for _, bad := range [][]byte{
		append(append([]byte{}, wire...), []byte(` {}`)...),
		append([]byte(`{"payload":"duplicate",`), wire[1:]...),
		append([]byte(`{"Payload":"duplicate",`), wire[1:]...),
		append([]byte(`{"path":"/bin/sh",`), wire[1:]...),
		bytes.Repeat([]byte{' '}, MaxJobWire+1),
	} {
		if _, err := VerifyJob(pub, bad, now); err == nil {
			t.Fatal("accepted ambiguous, extended or oversized envelope")
		}
	}
}

func TestDemoJobResultHasNoWirePath(t *testing.T) {
	r := Result{JobID: "job", BinaryPath: "/console/local/spool"}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(r.BinaryPath)) {
		t.Fatal("spool path leaked onto wire")
	}
	if strictJobJSON([]byte(`{"job_id":"job","binary_path":"/chosen/path"}`), new(Result)) == nil {
		t.Fatal("accepted a remote spool path")
	}
}
