package mediahandler

import (
	"crypto/x509"
	_ "embed"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"time"
)

// The engine image has no CA bundle, so carlos-media embeds roots of its
// own (cmd/carlos-media's x509roots/fallback import, branch review round
// 1, P1-B). selftest's first case proves the roots the binary ends up
// with verify a real S3 certificate, offline: R2 runs it on Fargate before
// any tenant's file is converted, where a missing root would otherwise
// show only as every job failing unreadable.

// selftestS3Chain is a real S3 leaf and its issuing intermediate, as
// Certificate Transparency logged them (the file names both).
//
//go:embed selftest_s3_chain.pem
var selftestS3Chain []byte

// selftestTLSHost is a name the leaf covers, and selftestTLSTime a moment
// inside its validity (2026-09-14 to 2027-03-30), so the check never
// depends on today's date or reaches the network.
const selftestTLSHost = "s3.ap-south-1.amazonaws.com"

var selftestTLSTime = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// selftestTLSCase is the case's name on its PASS or FAIL line.
const selftestTLSCase = "tls-roots"

// SelftestTLS verifies selftestS3Chain against the process's roots (the
// system's when it has any, else the ones the binary embeds) and prints
// "PASS tls-roots" or "FAIL tls-roots: <reason>" to w. The reason is fixed
// words: a certificate's own text is never printed.
func SelftestTLS(w io.Writer) error { return selftestTLS(w, nil) }

// selftestTLS is SelftestTLS against roots, nil being the process's own.
func selftestTLS(w io.Writer, roots *x509.CertPool) error {
	err := verifySelftestChain(selftestS3Chain, roots)
	if err != nil {
		// engine.selftest.fail (approved, Luna pass 5).
		fmt.Fprintf(w, "FAIL %s: %v\n", selftestTLSCase, err)
		return err
	}
	// engine.selftest.pass (approved, Luna pass 5).
	fmt.Fprintf(w, "PASS %s\n", selftestTLSCase)
	return nil
}

// verifySelftestChain verifies chain's first certificate, with the rest
// as intermediates, for selftestTLSHost at selftestTLSTime against roots,
// nil being the process's own. Its errors are engine.selftest.reason.tls
// rows.
func verifySelftestChain(chain []byte, roots *x509.CertPool) error {
	var certs []*x509.Certificate
	for rest := chain; ; {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return errors.New("the embedded S3 chain does not parse")
		}
		certs = append(certs, c)
	}
	if len(certs) < 2 {
		return errors.New("the embedded S3 chain does not parse")
	}
	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	_, err := certs[0].Verify(x509.VerifyOptions{
		DNSName: selftestTLSHost, Intermediates: inter, Roots: roots, CurrentTime: selftestTLSTime,
	})
	var unknown x509.UnknownAuthorityError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &unknown):
		return errors.New("no root trusted by this binary can verify S3's certificate")
	}
	return errors.New("S3's certificate does not verify")
}
