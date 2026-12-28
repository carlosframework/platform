package console

// The deprecated CBOR package is the only public codec for the bytes these
// tests put on the wire and read back; its replacement is internal to
// smithy-go. No production code here uses it.
//lint:file-ignore SA1019 smithy-go's replacement for encoding/cbor is internal to it

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/smithy-go/encoding/cbor"
)

func TestCapacityCloudWatchWireAndRecovery(t *testing.T) {
	o, local, _ := haFixture(t)
	var reads atomic.Int64
	o.store = newHACapacityStore(haS3(t, func(r *http.Request) (*http.Response, error) {
		reads.Add(1)
		if r.URL.Query().Get("list-type") == "2" {
			prefix := r.URL.Query().Get("prefix")
			now := haTestNow.Format(time.RFC3339)
			return haResponse(r, 200, io.NopCloser(strings.NewReader(haListXML([]haXMLObject{{Key: prefix + "leo.json", LastModified: &now}}, false)))), nil
		}
		key := strings.TrimPrefix(r.URL.Path, "/control-test/")
		body, _, err := local.Get(r.Context(), key)
		if err != nil {
			return nil, err
		}
		return haResponse(r, 200, io.NopCloser(strings.NewReader(string(body)))), nil
	}), "")
	o.clock = newHATestClock()
	o.current.Store(haObserve(t, o))
	if reads.Load() != 5 {
		t.Fatalf("observation attempts=%d", reads.Load())
	}
	s := &Server{}
	s.haCapacity.Store(o)

	type request struct {
		host, auth, path, contentType string
		body                          []byte
	}
	var mu sync.Mutex
	var requests []request
	var fail atomic.Bool
	fail.Store(true)
	wire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			z, err := gzip.NewReader(r.Body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			defer z.Close()
			body = z
		}
		b, err := io.ReadAll(body)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		requests = append(requests, request{r.Host, r.Header.Get("Authorization"), r.URL.Path, r.Header.Get("Content-Type"), b})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/cbor")
		w.Header().Set("smithy-protocol", "rpc-v2-cbor")
		if strings.Contains(r.Host, "eu-central-1") && fail.Load() {
			w.WriteHeader(500)
			w.Write(cbor.Encode(cbor.Map{"__type": cbor.String("InternalServiceFault"), "message": cbor.String("test failure")}))
			return
		}
		w.Write(cbor.Encode(cbor.Map{}))
	}))
	defer wire.Close()
	endpoint, err := url.Parse(wire.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := wire.Client()
	cfg := aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("test", "test", ""),
		Retryer: func() aws.Retryer {
			return retry.NewStandard(func(o *retry.StandardOptions) { o.MaxAttempts = 3; o.MaxBackoff = time.Millisecond })
		},
		HTTPClient: haDoer(func(r *http.Request) (*http.Response, error) {
			// Retain the SDK's destination in Host; route every packet to loopback.
			local := r.Clone(r.Context())
			local.Host = r.URL.Host
			local.URL.Scheme = endpoint.Scheme
			local.URL.Host = endpoint.Host
			return client.Do(local)
		}),
	}
	pub := newCloudWatchCapacity(cfg)
	pub.now = func() time.Time { return haTestNow }
	var logs haLogBuffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	clock := newHATestClock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.runCapacityPass(ctx, pub, clock) }()
	defer func() { cancel(); haAwait(t, done) }()
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(requests) }
	for pass := 1; pass <= 11; pass++ {
		if pass > 1 {
			clock.tick <- haTestNow
		}
		haWait(t, func() bool { return count() >= pass*2 })
		if pass == 1 {
			haWait(t, func() bool { return strings.Contains(logs.String(), "failure #1)") })
		}
		// No automatic retry between ticks, even after a retryable HTTP 500.
		time.Sleep(10 * time.Millisecond)
		if count() != pass*2 {
			t.Fatalf("pass %d: attempts=%d want=%d", pass, count(), pass*2)
		}
	}
	fail.Store(false)
	clock.tick <- haTestNow
	haWait(t, func() bool { return strings.Contains(logs.String(), "recovered after 11 failure(s)") })
	cancel()
	haAwait(t, done)
	if count() != 24 {
		t.Fatalf("attempts=%d want=24", count())
	}
	if reads.Load() != 5 {
		t.Fatalf("metric reloaded evidence: reads=%d", reads.Load())
	}
	if strings.Count(logs.String(), "eligible-capacity metric (failure #") != 2 || strings.Count(logs.String(), "metric recovered") != 1 || strings.Count(logs.String(), "metric armed") != 1 {
		t.Fatalf("logs: %s", logs.String())
	}
	for i, r := range requests {
		region, placement, value := "eu-central-1", "de", float64(0)
		if i%2 == 1 {
			region, placement, value = "eu-west-1", "ie", 1
		}
		if r.host != "monitoring."+region+".amazonaws.com" || !strings.Contains(r.auth, "/"+region+"/monitoring/aws4_request") {
			t.Fatalf("destination: %+v", r)
		}
		// Every captured call must be PutMetricData: no metric reads or other services.
		if r.path != "/service/GraniteServiceVersion20100801/operation/PutMetricData" || r.contentType != "application/cbor" {
			t.Fatalf("operation=%s content-type=%s", r.path, r.contentType)
		}
		decoded, rest := capacityWireCBOR(t, r.body)
		if len(rest) != 0 {
			t.Fatalf("trailing CBOR: %x", rest)
		}
		body, ok := decoded.(cbor.Map)
		if !ok {
			t.Fatalf("body=%#v", decoded)
		}
		if body["Namespace"] != cbor.String("Carlos/Region") {
			t.Fatalf("namespace=%#v", body)
		}
		data, ok := body["MetricData"].(cbor.List)
		if !ok || len(data) != 1 {
			t.Fatalf("data=%#v", body)
		}
		datum, ok := data[0].(cbor.Map)
		if !ok {
			t.Fatalf("datum=%#v", data)
		}
		wantDims := cbor.List{cbor.Map{"Name": cbor.String("Region"), "Value": cbor.String(placement)}}
		if datum["MetricName"] != cbor.String("EligibleBoxes") || datum["Unit"] != cbor.String("Count") || !reflect.DeepEqual(datum["Dimensions"], wantDims) {
			t.Fatalf("datum=%#v", datum)
		}
		number, err := cbor.AsFloat64(datum["Value"])
		if err != nil || number != value {
			t.Fatalf("value=%v %v", number, err)
		}
		stamp, ok := datum["Timestamp"].(*cbor.Tag)
		if !ok {
			t.Fatalf("timestamp=%#v", datum["Timestamp"])
		}
		seconds, err := cbor.AsFloat64(stamp.Value)
		if err != nil || stamp.ID != 1 || seconds != float64(haTestNow.Unix()) {
			t.Fatalf("timestamp=%+v %v", stamp, err)
		}
		if resolution, ok := datum["StorageResolution"]; ok && fmt.Sprint(resolution) != "60" {
			t.Fatalf("resolution=%v", resolution)
		}
	}
}

// The SDK emits indefinite maps/lists; encoding/cbor.Decode handles only
// definite containers. Decode this fixture's containers and delegate scalar
// decoding to the SDK. Its scalar encoding is canonical and preserves lengths.
func capacityWireCBOR(t *testing.T, p []byte) (cbor.Value, []byte) {
	t.Helper()
	if len(p) == 0 {
		t.Fatal("truncated CBOR")
	}
	if p[0] != 0xbf && p[0] != 0x9f {
		v, err := cbor.Decode(p)
		if err != nil {
			t.Fatalf("scalar %x: %v", p, err)
		}
		n := len(cbor.Encode(v))
		if n > len(p) {
			t.Fatal("truncated scalar")
		}
		return v, p[n:]
	}
	isMap := p[0] == 0xbf
	p = p[1:]
	m := cbor.Map{}
	var list cbor.List
	for len(p) > 0 && p[0] != 0xff {
		v, rest := capacityWireCBOR(t, p)
		p = rest
		if isMap {
			key, ok := v.(cbor.String)
			if !ok {
				t.Fatalf("map key=%#v", v)
			}
			value, rest := capacityWireCBOR(t, p)
			p = rest
			if _, exists := m[string(key)]; exists {
				t.Fatalf("duplicate key %s", key)
			}
			m[string(key)] = value
		} else {
			list = append(list, v)
		}
	}
	if len(p) == 0 {
		t.Fatal("unterminated CBOR")
	}
	if isMap {
		return m, p[1:]
	}
	return list, p[1:]
}
