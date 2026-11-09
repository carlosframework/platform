package edge

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type BackhaulHolderScene struct {
	sender, first, holder *backhaulEdge
	store                 release.Store
	app                   *fwAppServer
	http2                 bool
}

func NewBackhaulHolderScene(t *testing.T, bucket string, act Activator, rt registry.Route) *BackhaulHolderScene {
	t.Helper()
	t.Setenv("CARLOS_REGION_HA", "true")
	t.Setenv("CARLOS_RATE_LIMIT", "observe")
	s := &BackhaulHolderScene{store: release.NewDirStore(bucket)}
	ca := newE2ECA(t)
	ca.publish(t, s.store, rt.Host)
	if err := MintMeshKey(t.Context(), s.store); err != nil {
		t.Fatal(err)
	}
	s.first = newBackhaulEdgeWith(t, bucket, "annie", ca, nil, act, []registry.Route{rt})
	app := fwApp(t, "holder")
	s.app = app
	s.holder = newBackhaulEdge(t, bucket, "betty", ca, nil, map[string]string{rt.Host: app.srv.Listener.Addr().String()})
	s.sender = newBackhaulEdge(t, bucket, "dennis", ca, nil, nil)
	old := backhaulRootCAs
	backhaulRootCAs = ca.pool
	t.Cleanup(func() { backhaulRootCAs = old })
	for i, be := range []*backhaulEdge{s.first, s.holder, s.sender} {
		region := "eu"
		if be == s.sender {
			region = "us"
		}
		ip := fmt.Sprintf("127.0.0.%d", i+1)
		putJSON(t, s.store, "control/edges/"+be.box+".json", fmt.Sprintf(`{"v":1,"box":%q,"eip":%q,"region":%q,"placement":"p","data_bucket":"data","secrets_key_fp":"fp","box_role":"serve","admitted":true,"drained":false,"generation":%q,"hosts":{%q:{"role":"home","account":%q,"app":%q}}}`, be.box, ip, region, time.Now().UTC().Format(time.RFC3339Nano), rt.Host, rt.Account, rt.App))
		addr := be.tlsAddr
		tr := s.sender.edge.backhaulTransport(ip)
		tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		}
		t.Cleanup(tr.CloseIdleConnections)
	}
	for _, be := range []*backhaulEdge{s.first, s.holder, s.sender} {
		refreshHomeMap(t, be.homes)
		if err := be.mirror.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func (s *BackhaulHolderScene) Request(t *testing.T, method, path, body string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(method, "https://"+HAForwardHost+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.sender.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if s.http2 && resp.ProtoMajor != 2 {
		t.Fatalf("protocol=%s, want HTTP/2", resp.Proto)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

func (s *BackhaulHolderScene) Counts() (int64, int64) {
	return s.first.calls.Load(), s.holder.calls.Load()
}

func (s *BackhaulHolderScene) HolderFile(t *testing.T, field string, value any) {
	t.Helper()
	key := "control/edges/betty.json"
	data, _, err := s.store.Get(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	f[field] = value
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	putJSON(t, s.store, key, string(b))
	refreshHomeMap(t, s.sender.homes)
}

func (s *BackhaulHolderScene) HolderActivator(t *testing.T, act Activator, rt registry.Route) {
	t.Helper()
	s.holder.edge.act = act
	if err := s.holder.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := s.holder.edge.Reload(); err != nil {
		t.Fatal(err)
	}
}

func (s *BackhaulHolderScene) HolderDown() {
	s.holder.door.Listener.Close()
	s.holder.door.CloseClientConnections()
	s.sender.edge.backhaulTransport("127.0.0.2").CloseIdleConnections()
}

func (s *BackhaulHolderScene) HolderTLSFailure() {
	tr := s.sender.edge.backhaulTransport("127.0.0.2")
	tr.CloseIdleConnections()
	tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	tr.TLSClientConfig.RootCAs = x509.NewCertPool()
}

func (s *BackhaulHolderScene) FirstApp(t *testing.T) {
	t.Helper()
	app := fwApp(t, "first")
	s.first.edge.act = nil
	if err := s.first.reg.Delete(HAForwardHost); err != nil {
		t.Fatal(err)
	}
	if err := s.first.reg.Upsert(registry.Route{Host: HAForwardHost, Kind: "service", Addr: app.srv.Listener.Addr().String(), Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := s.first.edge.Reload(); err != nil {
		t.Fatal(err)
	}
}

func (s *BackhaulHolderScene) Upgrade(t *testing.T) {
	t.Helper()
	raw, err := net.DialTimeout("tcp", s.sender.tlsAddr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := tls.Client(raw, &tls.Config{ServerName: HAForwardHost, RootCAs: backhaulRootCAs, MinVersion: tls.VersionTLS12})
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(c, "GET /socket HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", HAForwardHost)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 101 {
		t.Fatalf("upgrade: %d", resp.StatusCode)
	}
	if v, ok := s.sender.edge.backhaulInflight.Load("annie"); !ok || v.(*atomic.Int64).Load() != 0 {
		t.Fatal("completed first hop retained its capacity slot during the upgrade")
	}
	fmt.Fprint(c, "ping\n")
	if line, err := br.ReadString('\n'); err != nil || line != "holder:ping\n" {
		t.Fatalf("echo=%q %v", line, err)
	}
}

func (s *BackhaulHolderScene) ExpireMemory() {
	c := &s.sender.edge.backhaulHolders
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.entries[HAForwardHost]; el != nil {
		entry := el.Value.(backhaulHolderEntry)
		entry.until = time.Now().Add(-time.Nanosecond)
		el.Value = entry
	}
}

func (s *BackhaulHolderScene) UseHTTP2(t *testing.T) {
	t.Helper()
	tr := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{RootCAs: backhaulRootCAs, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, s.sender.tlsAddr)
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	s.sender.client = &http.Client{Transport: tr, Timeout: 10 * time.Second}
	s.http2 = true
}

func (s *BackhaulHolderScene) CancelHeldRequest(t *testing.T) {
	t.Helper()
	defer s.app.release()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "https://"+HAForwardHost+"/assets/held.js", nil)
	if err != nil {
		t.Fatal(err)
	}
	served := s.sender.calls.Load() + 1
	done := make(chan error, 1)
	go func() {
		resp, err := s.sender.client.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		done <- err
	}()
	select {
	case <-s.app.started:
	case <-time.After(5 * time.Second):
		t.Fatal("holder app did not receive the request")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled request succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled client did not return")
	}
	deadline := time.Now().Add(5 * time.Second)
	for s.sender.served.Load() < served {
		if time.Now().After(deadline) {
			t.Fatal("sender did not finish the canceled request")
		}
		time.Sleep(time.Millisecond)
	}
}

// SenderFoldsDrained runs the sender's drained effects for ref, as its
// fold does before a drained acknowledgement (§25.4 step 4).
func (s *BackhaulHolderScene) SenderFoldsDrained(ref string) { s.sender.edge.runPeerDrained(ref) }

// SenderFoldsUndrained runs the sender's effects of a later publication
// of ref that no longer says drained.
func (s *BackhaulHolderScene) SenderFoldsUndrained(ref string) { s.sender.edge.runPeerUndrained(ref) }
