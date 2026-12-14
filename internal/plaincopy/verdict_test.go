package plaincopy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

const verdictBucket = "example-data"

var verdictT0 = time.Date(2026, 12, 13, 3, 0, 0, 0, time.UTC)

// goodVerdict is a complete verdict on verdictBucket, verified at verdictT0.
func goodVerdict() Verdict {
	return Verdict{
		V: VerdictVersion, Bucket: verdictBucket, Region: "eu-west-1",
		Checks: []string{"lifecycle", "versioning"}, OffsiteEvidence: "plain/ is excluded",
		ProbeKey: "plain/r7/_probes/jolly-otter-1.json", Verifier: "arn:aws:iam::123456789012:role/operator",
		VerifiedAt: verdictT0, ExpiresAt: verdictT0.AddDate(0, 0, 35),
	}
}

func verdictBody(t *testing.T, v any) []byte {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// verdictStore opens as body, or fails with err, and keeps the keys asked
// for.
type verdictStore struct {
	body []byte
	err  error
	gets []string
}

func (s *verdictStore) open(_ context.Context, key string) (io.ReadCloser, string, error) {
	s.gets = append(s.gets, key)
	if s.err != nil {
		return nil, "", s.err
	}
	return io.NopCloser(bytes.NewReader(s.body)), "etag", nil
}

// at is a clock that stands still.
func at(t time.Time) func() time.Time { return func() time.Time { return t } }

func TestPlainVerdictAllows(t *testing.T) {
	v := goodVerdict()
	for _, tc := range []struct {
		name, bucket string
		when         time.Time
		want         Reason
	}{
		{"current", verdictBucket, verdictT0, OK},
		{"two days old", verdictBucket, verdictT0.AddDate(0, 0, 2), OK},
		{"a second before it expires", verdictBucket, v.ExpiresAt.Add(-time.Second), OK},
		{"expired", verdictBucket, v.ExpiresAt, BucketUnverified},
		{"another bucket", "other-data", verdictT0, BucketUnverified},
		{"another case", "EXAMPLE-DATA", verdictT0, BucketUnverified},
		{"a longer name", verdictBucket + "-2", verdictT0, BucketUnverified},
		{"no bucket", "", verdictT0, BucketUnverified},
	} {
		s := &verdictStore{body: verdictBody(t, v)}
		got, err := NewRunVerdict(s.open, tc.bucket).Allows(context.Background(), at(tc.when))
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		if tc.name == "another bucket" && !errors.Is(err, ErrVerdict) {
			t.Errorf("%s: error %v, want ErrVerdict", tc.name, err)
		}
	}
}

// One run asks the bucket once, whatever the answer, and only when a host
// gets as far as needing it. Expiry is still asked for each host.
func TestPlainVerdictOneGetPerRun(t *testing.T) {
	ctx := context.Background()
	good := verdictBody(t, goodVerdict())
	for name, tc := range map[string]struct {
		body []byte
		err  error
		want Reason
	}{
		"verified":  {good, nil, OK},
		"none":      {nil, os.ErrNotExist, BucketUnverified},
		"malformed": {[]byte("{"), nil, BucketUnverified},
		"S3 down":   {nil, errors.New("503"), BucketUnverified},
	} {
		s := &verdictStore{body: tc.body, err: tc.err}
		run := NewRunVerdict(s.open, verdictBucket)
		if len(s.gets) != 0 {
			t.Errorf("%s: read before any host needed it", name)
		}
		for range 20 {
			if got, _ := run.Allows(ctx, at(verdictT0)); got != tc.want {
				t.Fatalf("%s: %q, want %q", name, got, tc.want)
			}
		}
		if want := []string{"control/plain-verdicts/example-data.json"}; len(s.gets) != 1 || s.gets[0] != want[0] {
			t.Errorf("%s: asked for %v, want %v", name, s.gets, want)
		}
	}
	run := NewRunVerdict((&verdictStore{body: good}).open, verdictBucket)
	if got, _ := run.Allows(ctx, at(verdictT0)); got != OK {
		t.Fatalf("setup: %q, want ok", got)
	}
	// A run longer than the drill's own budget does not stretch what one
	// read is good for.
	for after, want := range map[time.Duration]Reason{45 * time.Minute: OK, 46 * time.Minute: BucketUnverified} {
		if got, _ := run.Allows(ctx, at(verdictT0.Add(after))); got != want {
			t.Errorf("%s after the read: %q, want %q", after, got, want)
		}
	}
	v := goodVerdict()
	v.ExpiresAt = verdictT0.Add(time.Minute)
	run = NewRunVerdict((&verdictStore{body: verdictBody(t, v)}).open, verdictBucket)
	if got, _ := run.Allows(ctx, at(verdictT0)); got != OK {
		t.Fatalf("setup: %q, want ok", got)
	}
	if got, _ := run.Allows(ctx, at(v.ExpiresAt)); got != BucketUnverified {
		t.Errorf("expired during the run: %q, want %q", got, BucketUnverified)
	}
}

// The clock is read after the verdict is: one that expires while it is
// being fetched grants nothing, to the first host either.
func TestPlainVerdictExpiresDuringRead(t *testing.T) {
	now := goodVerdict().ExpiresAt.Add(-time.Second)
	s := &verdictStore{body: verdictBody(t, goodVerdict())}
	slow := func(ctx context.Context, key string) (io.ReadCloser, string, error) {
		now = now.Add(2 * time.Second)
		return s.open(ctx, key)
	}
	if got, _ := NewRunVerdict(slow, verdictBucket).Allows(context.Background(), func() time.Time { return now }); got != BucketUnverified {
		t.Fatalf("%q, want %q", got, BucketUnverified)
	}
}

// A body cut short fails the run's read, even where what came is whole.
func TestPlainVerdictBodyCutShort(t *testing.T) {
	cut, opens := errors.New("connection reset"), 0
	run := NewRunVerdict(func(context.Context, string) (io.ReadCloser, string, error) {
		opens++
		return io.NopCloser(io.MultiReader(bytes.NewReader(verdictBody(t, goodVerdict())), iotest.ErrReader(cut))), "etag", nil
	}, verdictBucket)
	for range 2 {
		if got, err := run.Allows(context.Background(), at(verdictT0)); got != BucketUnverified || !errors.Is(err, cut) {
			t.Errorf("%q, %v, want %q and the read's error", got, err, BucketUnverified)
		}
	}
	if opens != 1 {
		t.Errorf("%d opens, want 1", opens)
	}
}

// A verdict taken back grants nothing from the next run on.
func TestPlainVerdictWithdrawn(t *testing.T) {
	ctx := context.Background()
	s := &verdictStore{body: verdictBody(t, goodVerdict())}
	if got, err := NewRunVerdict(s.open, verdictBucket).Allows(ctx, at(verdictT0)); got != OK {
		t.Fatalf("setup: %q, %v, want ok", got, err)
	}
	s.err = os.ErrNotExist
	got, err := NewRunVerdict(s.open, verdictBucket).Allows(ctx, at(verdictT0))
	if got != BucketUnverified || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("after the withdrawal: %q, %v, want %q and not-exist", got, err, BucketUnverified)
	}
}

// A body that is not a whole verdict verifies nothing.
func TestPlainVerdictMalformed(t *testing.T) {
	good := verdictBody(t, goodVerdict())
	bodies := map[string][]byte{
		"empty":      {},
		"not JSON":   good[:len(good)-1],
		"null":       []byte("null"),
		"two values": append(append([]byte{}, good...), "{}"...),
		"too large":  append(append([]byte{}, good...), strings.Repeat(" ", VerdictMax)...),
	}
	with := func(field string, value any) []byte {
		m := map[string]any{}
		if err := json.Unmarshal(good, &m); err != nil {
			t.Fatal(err)
		}
		if value == nil {
			delete(m, field)
		} else {
			m[field] = value
		}
		return verdictBody(t, m)
	}
	for _, field := range []string{"v", "bucket", "region", "checks", "offsite_evidence", "probe_key", "verifier", "verified_at", "expires_at"} {
		bodies["no "+field] = with(field, nil)
	}
	for _, field := range []string{"bucket", "region", "offsite_evidence", "probe_key", "verifier"} {
		bodies["a blank "+field] = with(field, " \t\n")
	}
	bodies["another version"] = with("v", 2)
	bodies["no checks listed"] = with("checks", []string{})
	bodies["a null check"] = with("checks", []any{nil})
	bodies["a blank check among others"] = with("checks", []string{"lifecycle", " \t"})
	for name, body := range bodies {
		got, err := NewRunVerdict((&verdictStore{body: body}).open, verdictBucket).Allows(context.Background(), at(verdictT0))
		if got != BucketUnverified || !errors.Is(err, ErrVerdict) {
			t.Errorf("%s: %q, %v, want %q and ErrVerdict", name, got, err, BucketUnverified)
		}
	}
	// A field a later build adds is not a reason to refuse.
	if got, err := NewRunVerdict((&verdictStore{body: with("note", "later")}).open, verdictBucket).Allows(context.Background(), at(verdictT0)); got != OK {
		t.Errorf("an unknown field: %q, %v, want ok", got, err)
	}
}
