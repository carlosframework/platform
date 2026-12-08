package apppolicy

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// todaysPolicy is Policy as it was before process_sizes (#1743): the shape
// an older box decodes and an older console signs.
type todaysPolicy struct {
	EgressMode  string                  `json:"egress_mode,omitempty"`
	Demo        *demo.Descriptor        `json:"demo,omitempty"`
	V           int                     `json:"v"`
	Account     string                  `json:"account"`
	App         string                  `json:"app"`
	Revision    uint64                  `json:"revision"`
	SignedAt    time.Time               `json:"signed_at"`
	AppID       string                  `json:"app_id,omitempty"`
	EgressAllow []string                `json:"egress_allow,omitempty"`
	DefaultSize string                  `json:"default_size,omitempty"`
	Sizes       map[string]SizeOverride `json:"sizes,omitempty"`
}

func shopSizes() map[string]string { return map[string]string{"sidekiq": "12g", "mail-jobs": "8g"} }

func TestPolicyProcessSizesValidate(t *testing.T) {
	t.Parallel()
	p := p1(testNow)
	p.ProcessSizes = shopSizes()
	if err := p.Validate(); err != nil {
		t.Fatalf("Validate(%v) = %v", p.ProcessSizes, err)
	}
	_, priv := newKey(t)
	mustSign(t, priv, p)

	bad := []map[string]string{
		{"Sidekiq": "12g"},
		{"": "12g"},
		{"seed": "12g"},
		{"web": "12g"},
		{"release": "12g"},
		{"console": "12g"},
		{"sidekiq": "xlarge"},
		{"sidekiq": "small"},
		{"sidekiq": "10g"},
		{"sidekiq": ""},
		{"sidekiq": "12G"},
	}
	over := map[string]string{}
	for i := range release.MaxWorkers + 1 {
		over[fmt.Sprintf("worker-%d", i)] = "4g"
	}
	bad = append(bad, over)
	for _, m := range bad {
		q := p1(testNow)
		q.ProcessSizes = m
		if err := q.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("Validate(%v) = %v, want ErrInvalid", m, err)
		}
		if _, err := Sign(priv, q); !errors.Is(err, ErrInvalid) {
			t.Errorf("Sign(%v) = %v, want ErrInvalid", m, err)
		}
	}
	atMax := map[string]string{}
	for i := range release.MaxWorkers {
		atMax[fmt.Sprintf("worker-%d", i)] = "4g"
	}
	q := p1(testNow)
	q.ProcessSizes = atMax
	if err := q.Validate(); err != nil {
		t.Errorf("Validate(%d entries) = %v", len(atMax), err)
	}

	// A demo policy may not carry it.
	id, err := demo.NewIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	d := demo.Descriptor{ID: id.ID, Host: id.Name + ".example.com", Lifetime: "life", ExpiresAt: testNow.Add(time.Hour).Unix()}
	dp := Policy{V: 1, Account: "abc", App: id.App, Revision: 1, SignedAt: testNow, Demo: &d, EgressMode: "deny-all", DefaultSize: "small"}
	if err := dp.Validate(); err != nil {
		t.Fatalf("plain demo policy: %v", err)
	}
	dp.ProcessSizes = map[string]string{"sidekiq": "12g"}
	if err := dp.Validate(); !errors.Is(err, demo.ErrPolicy) {
		t.Fatalf("demo policy with process sizes: Validate = %v, want demo.ErrPolicy", err)
	}
}

// payloadOf is the signed payload inside a wire object.
func payloadOf(t *testing.T, wire []byte) []byte {
	t.Helper()
	var w signedWrapper
	if err := json.Unmarshal(wire, &w); err != nil {
		t.Fatal(err)
	}
	b, err := base64.StdEncoding.DecodeString(w.Payload)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Spec §9 goal 5: an app with no process sizes signs exactly today's bytes,
// and an older box decodes a policy that carries them, ignoring the field.
func TestPolicyWithoutProcessSizesIsByteIdentical(t *testing.T) {
	t.Parallel()
	_, priv := newKey(t)
	for _, m := range []map[string]string{nil, {}} {
		p := p1(testNow)
		p.DefaultSize = "large"
		p.ProcessSizes = m
		wire := mustSign(t, priv, p)
		if bytes.Contains(wire, []byte("process_sizes")) || bytes.Contains(payloadOf(t, wire), []byte("process_sizes")) {
			t.Fatalf("a policy with process sizes %v carries the field: %s", m, payloadOf(t, wire))
		}
		today, err := json.Marshal(todaysPolicy{V: p.V, Account: p.Account, App: p.App, Revision: p.Revision,
			SignedAt: p.SignedAt, EgressAllow: p.EgressAllow, DefaultSize: p.DefaultSize})
		if err != nil {
			t.Fatal(err)
		}
		if got := payloadOf(t, wire); !bytes.Equal(got, today) {
			t.Fatalf("payload %s, today's %s", got, today)
		}
	}

	p := p1(testNow)
	p.ProcessSizes = shopSizes()
	payload := payloadOf(t, mustSign(t, priv, p))
	if !bytes.Contains(payload, []byte(`"process_sizes":{"mail-jobs":"8g","sidekiq":"12g"}`)) {
		t.Fatalf("payload %s lacks the process sizes", payload)
	}
	var older todaysPolicy
	if err := json.Unmarshal(payload, &older); err != nil {
		t.Fatalf("an older box's decode: %v", err)
	}
	if older.Account != "abc" || older.App != "shop" || !slices.Equal(older.EgressAllow, p.EgressAllow) {
		t.Fatalf("an older box read %+v", older)
	}
}

func TestProcessSizesColumnRoundTrip(t *testing.T) {
	t.Parallel()
	p := p1(testNow)
	p.ProcessSizes = shopSizes()
	col := p.ProcessSizesColumn()
	if col != "mail-jobs=8g,sidekiq=12g" {
		t.Fatalf("ProcessSizesColumn = %q", col)
	}
	if got := registry.ParseProcessSizes(col); !maps.Equal(got, p.ProcessSizes) {
		t.Fatalf("ParseProcessSizes(%q) = %v, want %v", col, got, p.ProcessSizes)
	}
	rt := registry.Route{ProcessSizes: col}
	if size, ok := rt.ProcessSize("sidekiq"); !ok || size != "12g" {
		t.Fatalf("ProcessSize(sidekiq) = %q, %v", size, ok)
	}

	var none *Policy
	if got := none.ProcessSizesColumn(); got != "" {
		t.Fatalf("nil policy's column %q", got)
	}
	plain := p1(testNow)
	if got := plain.ProcessSizesColumn(); got != "" {
		t.Fatalf("no process sizes' column %q", got)
	}
	if got := registry.ParseProcessSizes("sidekiq"); got != nil {
		t.Fatalf(`ParseProcessSizes("sidekiq") = %v, want nil`, got)
	}
}

// TestFleetSizeNamesAreCgroupFleetSizes pins the sizes a process may carry,
// sizeNames[4:], to cgroup's fleet sizes: every one is cgroup.FleetSize and
// every name cgroup calls a fleet size is in it.
func TestFleetSizeNamesAreCgroupFleetSizes(t *testing.T) {
	t.Parallel()
	var want []string
	for _, n := range cgroup.SizeNames() {
		if cgroup.FleetSize(n) {
			want = append(want, n)
		}
	}
	if got := fleetSizeNames(); !slices.Equal(got, want) {
		t.Fatalf("apppolicy's fleet sizes %q, cgroup's %q", got, want)
	}
	if want := []string{"4g", "6g", "8g", "12g", "16g", "24g", "32g", "48g", "96g", "192g"}; !slices.Equal(fleetSizeNames(), want) {
		t.Fatalf("apppolicy's fleet sizes %q, want %q", fleetSizeNames(), want)
	}
	for _, n := range []string{"small", "standard", "large", "xlarge", "", "10g", "4G"} {
		if validFleetSize(n) {
			t.Errorf("validFleetSize(%q) = true", n)
		}
	}
}
