//go:build linux && rootrunner

package host

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

func TestG2PoolPeerEvidence(t *testing.T) {
	for _, tc := range []struct {
		name           string
		pool           string
		low, advertise bool
	}{
		{"eligible-low-headroom", "ha", true, false},
		{"host-advertised-wrong-pool", "other", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				original := map[string]json.RawMessage{
					"served_pools": g2JSON(t, []string{tc.pool}),
					"generation":   json.RawMessage(`"fixture-generation"`),
					"headroom":     json.RawMessage(`{"mem_free_mib":1024,"disk_free_mib":20000}`),
					"hosts":        json.RawMessage(`{}`),
					"future_field": json.RawMessage(`{"preserve":true}`),
				}
				raw := g2JSON(t, original)
				key := "control/edges/peer-B.json"
				puts := 0
				client := s3.New(s3.Options{
					Region: "eu-west-1", BaseEndpoint: aws.String("http://127.0.0.1"), UsePathStyle: true,
					Credentials:                credentials.NewStaticCredentialsProvider(g2Access, g2Secret, ""),
					RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
					HTTPClient: &http.Client{Transport: g2RoundTripFunc(func(req *http.Request) (*http.Response, error) {
						if req.URL.Path != "/"+g2Deploy+"/"+key {
							t.Fatalf("unexpected fixture key: %s", req.URL.Path)
						}
						body := raw
						switch req.Method {
						case "GET":
						case "PUT":
							if req.Header.Get("If-Match") != `"fixture-etag"` {
								t.Fatal("fixture overwrite lost conditional write")
							}
							var err error
							raw, err = io.ReadAll(req.Body)
							g2Must(t, err)
							puts++
							body = nil
						default:
							t.Fatalf("unexpected fixture method: %s", req.Method)
						}
						return &http.Response{StatusCode: 200, Header: http.Header{"Etag": {`"fixture-etag"`}}, Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
					})},
				})
				storage := &g2Storage{direct: client, deploy: &release.S3Store{Client: client, Bucket: g2Deploy}}
				g2PeerEvidence(t, storage, "peer-B", tc.low, tc.advertise)
				if puts != 1 || storage.heldPeer != key {
					t.Fatalf("puts=%d held peer=%q", puts, storage.heldPeer)
				}
				var got map[string]json.RawMessage
				g2Must(t, json.Unmarshal(raw, &got))
				for _, field := range []string{"served_pools", "generation", "future_field"} {
					if !bytes.Equal(got[field], original[field]) {
						t.Fatalf("changed %s: %s", field, got[field])
					}
				}
				var pools []string
				g2Must(t, json.Unmarshal(got["served_pools"], &pools))
				if !slices.Equal(pools, []string{tc.pool}) {
					t.Fatal(pools)
				}
				if tc.low {
					var headroom map[string]int
					g2Must(t, json.Unmarshal(got["headroom"], &headroom))
					if headroom["mem_free_mib"] != 1 || headroom["disk_free_mib"] != 1 || string(got["hosts"]) != "{}" {
						t.Fatalf("low headroom fixture: %s", raw)
					}
				} else {
					var hosts map[string]struct {
						Role, Account, App string
						Platform           bool
					}
					g2Must(t, json.Unmarshal(got["hosts"], &hosts))
					host := hosts[g2Host]
					if host.Role != "home" || host.Account != g2Account || host.App != g2App || !host.Platform || !bytes.Equal(got["headroom"], original["headroom"]) {
						t.Fatalf("wrong-pool advertised host fixture: %s", raw)
					}
				}
				g2WaitPeer(t, storage.deploy, "peer-B", pools)
				storage.holdPeer("")
				if storage.heldPeer != "" {
					t.Fatal("peer publication remains held")
				}
			})
		})
	}
}

func TestG2PoolWithdrawalEvidence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := release.NewDirStore(t.TempDir())
		if !g2Lock(t, store, g2Host).Absent {
			t.Fatal("missing lock reported present")
		}
		marker := hafresh.Marker{V: 1, Box: "peer-A", IID: "i-A", Lifetime: "fixture-lifetime", At: time.Now().UTC(), Clean: true}
		raw, err := hafresh.MarkerBody(7, marker)
		g2Must(t, err)
		g2Put(t, store, "instances/"+g2Host+"/lock.json", raw)
		view := g2Lock(t, store, g2Host)
		if view.Absent || view.Lock.Release == nil || *view.Lock.Release != marker || view.Lock.Generation != 7 {
			t.Fatalf("release evidence lost: %+v", view)
		}
		reads := 0
		client := s3.New(s3.Options{
			Region: "eu-west-1", BaseEndpoint: aws.String("http://127.0.0.1"), UsePathStyle: true,
			Credentials: credentials.NewStaticCredentialsProvider(g2Access, g2Secret, ""),
			HTTPClient: &http.Client{Transport: g2RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method != "GET" || req.URL.Path != "/"+g2Data+"/instances/"+g2Host+"/lock.json" {
					t.Fatalf("unexpected release request: %s %s", req.Method, req.URL.Path)
				}
				reads++
				m := marker
				if reads == 1 {
					m.IID = "i-B"
				}
				body, err := hafresh.MarkerBody(7, m)
				g2Must(t, err)
				return &http.Response{StatusCode: 200, Header: http.Header{"Etag": {`"fixture-etag"`}}, Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
			})},
		})
		storage := &g2Storage{data: &release.S3Store{Client: client, Bucket: g2Data}}
		view = g2WaitReleased(t, storage, "i-A")
		if reads != 2 || view.Lock.Release.IID != "i-A" {
			t.Fatalf("accepted another box's release: reads=%d view=%+v", reads, view)
		}
		g2Stopped(t, g2State{TenantPIDs: map[string]string{g2Host: "0"}, TenantCgroups: map[string]string{g2Host: "populated 0"}}, g2Host)
	})
}

func TestG2PoolBoxSnapshotsReady(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name      string
		boxes     []status.Box
		corrupt   bool
		wantReady bool
	}{
		{name: "missing both"},
		{name: "missing A", boxes: []status.Box{{Label: "box-b", GeneratedAt: now}}},
		{name: "missing B", boxes: []status.Box{{Label: "box-a", GeneratedAt: now}}},
		{name: "wrong label", boxes: []status.Box{{Label: "other", GeneratedAt: now}, {Label: "box-b", GeneratedAt: now}}},
		{name: "stale A", boxes: []status.Box{{Label: "box-a", GeneratedAt: now.Add(-16 * time.Minute)}, {Label: "box-b", GeneratedAt: now}}},
		{name: "fresh both", boxes: []status.Box{{Label: "box-a", GeneratedAt: now}, {Label: "box-b", GeneratedAt: now}}, wantReady: true},
		{name: "partial listing", boxes: []status.Box{{Label: "box-a", GeneratedAt: now}, {Label: "box-b", GeneratedAt: now}}, corrupt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := release.NewDirStore(t.TempDir())
			for _, box := range tc.boxes {
				g2Must(t, status.WriteBox(t.Context(), s, box))
			}
			if tc.corrupt {
				_, err := s.Put(t.Context(), "status/boxes/broken.json", []byte("not JSON"), "")
				g2Must(t, err)
			}
			err := g2BoxSnapshotsReady(t.Context(), s, []string{"box-a", "box-b"}, now)
			if (err == nil) != tc.wantReady {
				t.Fatalf("ready=%t, want %t: %v", err == nil, tc.wantReady, err)
			}
		})
	}
}

func TestG2PoolJournalBoundary(t *testing.T) {
	now := time.Unix(100, 123456000)
	for _, tc := range []struct{ output, previous, want string }{
		{"entry\n-- cursor: s=new;i=1", "s=old;i=0", "s=new;i=1"},
		{"-- No entries --", "s=old;i=0", "s=old;i=0"},
		{"", "s=old;i=0", "s=old;i=0"},
		{"-- No entries --", "", "since=@100.123456"},
		{"", "", "since=@100.123456"},
	} {
		got, err := g2JournalBoundary(tc.output, tc.previous, now)
		if err != nil || got != tc.want {
			t.Fatalf("output=%q previous=%q: %q, %v", tc.output, tc.previous, got, err)
		}
	}
	if _, err := g2JournalBoundary("entry without cursor", "old", now); err == nil {
		t.Fatal("malformed journal output accepted")
	}
	for _, marker := range []string{"s=new;i=1", "since=@100.123456"} {
		arg, err := g2JournalAfter(marker)
		g2Must(t, err)
		want := "--after-cursor=" + marker
		if strings.HasPrefix(marker, "since=") {
			want = "--" + marker
		}
		if arg != want {
			t.Fatalf("got %q want %q", arg, want)
		}
	}
	if _, err := g2JournalAfter(""); err == nil {
		t.Fatal("empty boundary accepted")
	}
}

func TestG2PoolPeerHelperFailure(t *testing.T) {
	calls := make(chan g2Call)
	handler := g2PeerHandler("fixture-token", calls)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for range 2 {
			call := <-calls
			call.result <- g2PeerAction(t, func(scope testing.TB) any {
				if call.request.Action == "fail" {
					g2Must(scope, errors.New("journalctl failed: permission denied"))
				}
				return g2State{IID: "peer-still-running"}
			})
		}
	}()
	for _, action := range []string{"fail", "state"} {
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{"Action":"`+action+`"}`))
		req.Header.Set("Authorization", "Bearer fixture-token")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		state, err := g2DecodePeer(action, response.Result())
		if action == "fail" {
			if response.Code != http.StatusInternalServerError || err == nil || !strings.Contains(err.Error(), "journalctl failed: permission denied") || !strings.Contains(err.Error(), g2FixtureError) {
				t.Fatalf("lost helper failure: status=%d err=%v body=%s", response.Code, err, response.Body.String())
			}
		} else if err != nil || state.IID != "peer-still-running" {
			t.Fatalf("peer did not survive: %+v %v", state, err)
		}
	}
	<-finished
}

func TestG2PoolSerialSignal(t *testing.T) {
	store := release.NewDirStore(t.TempDir())
	for want := int64(1); want <= 2; want++ {
		g2Serial(t, store)
		doc, _, err := release.ReadSerial(t.Context(), store)
		if err != nil || doc.Schema != 1 || doc.Serial != want {
			t.Fatalf("serial signal ignored: %+v %v; want %d", doc, err, want)
		}
	}
}

func TestG2PoolLeftoverResponse(t *testing.T) {
	valid := g2Response{Status: 503, Headers: http.Header{"Retry-After": {"10"}}, Body: []byte("instance failed to wake\n")}
	g2Must(t, g2LeftoverResponse(valid))
	for _, bad := range []g2Response{
		{Status: 503, Body: valid.Body},
		{Status: 200, Headers: valid.Headers, Body: valid.Body},
		{Status: 503, Headers: valid.Headers, Body: []byte(g2C1Body)},
		{Status: 503, Headers: valid.Headers, Body: valid.Body, Err: errors.New("read error")},
	} {
		if g2LeftoverResponse(bad) == nil {
			t.Fatalf("accepted unrelated refusal: %+v", bad)
		}
	}
}
