package edge

// Shared scene for hunt H5-M5 and H5-M11 (verifier: opus): newBackhaulScene's
// production wiring (a real Edge per box, real cert mirror, real home map,
// real mesh key, real TLS hop) with the home edge ("annie") serving the
// routes the caller names and the sending edge ("betty") serving one local
// route.

import (
	"context"
	"crypto/x509"
	"net"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func huntBackhaulScene(t *testing.T, homed []string) *backhaulScene {
	t.Helper()
	e2eQuietLogs(t)
	bucket := t.TempDir()
	s := &backhaulScene{
		seed:    release.NewDirStore(bucket),
		ca:      newE2ECA(t),
		leaf:    map[string]*x509.Certificate{},
		deadEIP: e2eDeadEIP(t),
	}
	if err := MintMeshKey(context.Background(), s.seed); err != nil {
		t.Fatalf("mint mesh key: %v", err)
	}
	for _, host := range append(append([]string(nil), homed...), e2eSenderHost) {
		s.leaf[host] = s.ca.publish(t, s.seed, host)
	}
	from := e2eClientAddr(t)
	if from != nil {
		s.clientIP = from.IP.String()
	}
	routes := map[string]string{}
	for _, h := range homed {
		routes[h] = e2eApp(t, e2eHomeMarker).Listener.Addr().String()
	}
	s.a = newBackhaulEdge(t, bucket, "annie", s.ca, from, routes)
	s.b = newBackhaulEdge(t, bucket, "betty", s.ca, from, map[string]string{
		e2eSenderHost: e2eApp(t, e2eSenderMarker).Listener.Addr().String(),
	})
	eip, port, err := net.SplitHostPort(s.a.tlsAddr)
	if err != nil {
		t.Fatal(err)
	}
	oldPort, oldCAs := backhaulPort, backhaulRootCAs
	backhaulPort, backhaulRootCAs = port, s.ca.pool
	t.Cleanup(func() { backhaulPort, backhaulRootCAs = oldPort, oldCAs })
	bEIP, _, err := net.SplitHostPort(s.b.tlsAddr)
	if err != nil {
		t.Fatal(err)
	}
	s.publishEdgesFile(t, "annie", eip, homed...)
	s.publishEdgesFile(t, "betty", bEIP, e2eSenderHost)
	s.converge(t)
	return s
}
