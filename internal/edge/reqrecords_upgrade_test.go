package edge

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/reqrec"
)

// chanRecorder hands each filed Response to the test as it is filed.
type chanRecorder struct{ resp chan reqrec.Response }

func (c chanRecorder) Response(x reqrec.Response) { c.resp <- x }
func (chanRecorder) Match(reqrec.Match)           {}
func (chanRecorder) Trip(reqrec.Trip)             {}

// minuteSink keeps the minute count records a reqrec.Recorder files.
type minuteSink struct {
	mu   sync.Mutex
	recs []map[string]string
}

func (s *minuteSink) Edge(string, string, string, string, string, map[string]string) {}
func (s *minuteSink) EdgeSummary(_, _, _, _, _ string, f map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recs = append(s.recs, f)
}

// TestUpgradeRecordedAs101 is drill 3's H2 hub half: the hub filed every
// websocket dial it relayed as a 200, because the 101 goes out on the
// hijacked connection and the counting writer never saw a status. Its
// minute counts then had one 2xx per dial that the client (rightly) did
// not count as one: 5 of the 41 extra 2xx. A relayed upgrade is filed as
// the 101 it was, and a minute count leaves it out of every status class.
func TestUpgradeRecordedAs101(t *testing.T) {
	e := edgeWithBackend(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		io.WriteString(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		rw.Flush()
		io.Copy(conn, rw)
	}))
	rec := chanRecorder{resp: make(chan reqrec.Response, 4)}
	e.EnableRequestRecords(rec)
	front := httptest.NewServer(e)
	defer front.Close()
	c, br, resp, body, err := rawUpgrade(front.URL, "app.test")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		c.Close()
		t.Fatalf("upgrade: %d %q", resp.StatusCode, body)
	}
	io.WriteString(c, "ping\n")
	if line, err := br.ReadString('\n'); err != nil || line != "ping\n" {
		c.Close()
		t.Fatalf("socket: %q %v", line, err)
	}
	c.Close()
	var x reqrec.Response
	select {
	case x = <-rec.resp:
	case <-time.After(5 * time.Second):
		t.Fatal("the upgrade was never filed")
	}
	// TestUpgradeRecordedAs101
	if x.Status != http.StatusSwitchingProtocols || x.Method != "GET" {
		t.Fatalf("filed as %d %s, want 101 GET", x.Status, x.Method)
	}
	now := time.Date(2026, 11, 12, 13, 13, 30, 0, time.UTC)
	sink := &minuteSink{}
	r := reqrec.NewRecorder(sink, nil, func() time.Time { return now })
	x.When = now
	r.Response(x)
	r.Flush(now.Add(time.Minute))
	var minute map[string]string
	for _, f := range sink.recs {
		if f["kind"] == "minute" {
			minute = f
		}
	}
	if minute == nil || minute["s2xx"] != "0" || minute["s3xx"] != "0" || minute["s4xx"] != "0" || minute["s5xx"] != "0" || minute["m_get"] != "1" {
		t.Fatalf("minute counts for one websocket dial: %v", minute)
	}
}
