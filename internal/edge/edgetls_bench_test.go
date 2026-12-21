package edge

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"
)

// BenchmarkEdgeTLSFullHandshake measures full TLS handshakes served with a
// P-256 leaf versus a P-384 leaf, since wildcard certificate keys moved to
// P-384. Both sides run in-process over net.Pipe with session tickets off, so
// every iteration is a full handshake.
func BenchmarkEdgeTLSFullHandshake(b *testing.B) {
	for _, tc := range []struct {
		name  string
		curve elliptic.Curve
	}{
		{"P256", elliptic.P256()},
		{"P384", elliptic.P384()},
	} {
		b.Run(tc.name, func(b *testing.B) {
			key, err := ecdsa.GenerateKey(tc.curve, rand.Reader)
			if err != nil {
				b.Fatal(err)
			}
			tmpl := &x509.Certificate{
				SerialNumber: big.NewInt(1),
				Subject:      pkix.Name{CommonName: "bench.example"},
				DNSNames:     []string{"bench.example"},
				NotBefore:    time.Now().Add(-time.Hour),
				NotAfter:     time.Now().Add(24 * time.Hour),
				KeyUsage:     x509.KeyUsageDigitalSignature,
				ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			}
			der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
			if err != nil {
				b.Fatal(err)
			}
			leaf, err := x509.ParseCertificate(der)
			if err != nil {
				b.Fatal(err)
			}
			pool := x509.NewCertPool()
			pool.AddCert(leaf)
			srvCfg := &tls.Config{
				Certificates:           []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
				SessionTicketsDisabled: true,
			}
			cliCfg := &tls.Config{
				RootCAs:                pool,
				ServerName:             "bench.example",
				SessionTicketsDisabled: true,
				ClientSessionCache:     nil,
			}

			handshake := func() (tls.ConnectionState, error) {
				cp, sp := net.Pipe()
				defer cp.Close()
				defer sp.Close()
				srv := tls.Server(sp, srvCfg)
				cli := tls.Client(cp, cliCfg)
				errc := make(chan error, 1)
				go func() { errc <- srv.Handshake() }()
				cerr := cli.Handshake()
				if cerr != nil {
					// Unblock the server side before reading its result.
					sp.Close()
				}
				serr := <-errc
				if cerr != nil {
					return tls.ConnectionState{}, cerr
				}
				if serr != nil {
					return tls.ConnectionState{}, serr
				}
				return cli.ConnectionState(), nil
			}

			// Confirm the served leaf's curve once, outside the timed loop.
			st, err := handshake()
			if err != nil {
				b.Fatal(err)
			}
			if st.DidResume {
				b.Fatal("unexpected session resumption")
			}
			pub, ok := st.PeerCertificates[0].PublicKey.(*ecdsa.PublicKey)
			if !ok || pub.Curve != tc.curve {
				b.Fatalf("served leaf curve is not %s", tc.name)
			}

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				st, err := handshake()
				if err != nil {
					b.Fatal(err)
				}
				if st.DidResume {
					b.Fatal("unexpected session resumption")
				}
			}
		})
	}
}
