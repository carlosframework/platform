// `carlos domains cert import|remove` (#1429): a platform operator imports
// a certificate and key they already hold for an attached hostname, so
// every edge serves it before the name's DNS points here, and removes it.
// The CLI reads the two files and sends them over the console's HTTPS
// connection; the console validates and stores them
// (internal/console/apidomaincert.go). Nothing here prints a byte of
// either file. Strings: domains_cert_copy.go.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
)

// certFileMax is the console's body cap: a file larger than this cannot be
// sent, so it is refused here before anything is read past it.
const certFileMax = 64 << 10

// domainsCertCommand is `carlos domains cert`: import and remove, for
// platform operators.
func domainsCertCommand() *clireg.Node {
	const op = clireg.Operator
	return &clireg.Node{
		Name:     "cert",
		Audience: op,
		Children: []*clireg.Node{
			rawErr("import", op, runDomainsCertImport),
			rawErr("remove", op, runDomainsCertRemove),
		},
		FallbackErr: func(args, consumed []string) error { return errors.New(domainsCertUsage) },
	}
}

func runDomainsCertImport(args []string) error {
	fs := flag.NewFlagSet("domains cert import", flag.ContinueOnError)
	app := appFlag(fs, certFlagApp)
	certPath := fs.String("cert", "", certFlagCert)
	keyPath := fs.String("key", "", certFlagKey)
	allowWildcard := fs.Bool("allow-wildcard", false, certFlagAllowWildcard)
	consoleFlag := consoleOption(fs, certFlagConsole)
	acctRaw := fs.String("account", "", certFlagAccount)
	acctIDRaw := fs.String("account-id", "", certFlagAccountID)
	fs.Usage = flagUsage(fs, domainsCertImportUsage)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New(domainsCertImportUsage)
	}
	if strings.TrimSpace(*certPath) == "" || strings.TrimSpace(*keyPath) == "" {
		return errors.New(certFilesRequired)
	}
	sess := requireAPISession("cert import", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, strings.TrimSpace(*app), domainsCertImportUsage)
	return domainsCertImport(context.Background(), sess, acct, app2, strings.TrimSpace(pos[0]), *certPath, *keyPath, *allowWildcard)
}

func runDomainsCertRemove(args []string) error {
	fs := flag.NewFlagSet("domains cert remove", flag.ContinueOnError)
	app := appFlag(fs, certFlagApp)
	consoleFlag := consoleOption(fs, certFlagConsole)
	acctRaw := fs.String("account", "", certFlagAccount)
	acctIDRaw := fs.String("account-id", "", certFlagAccountID)
	fs.Usage = flagUsage(fs, domainsCertRemoveUsage)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New(domainsCertRemoveUsage)
	}
	sess := requireAPISession("cert remove", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, strings.TrimSpace(*app), domainsCertRemoveUsage)
	return domainsCertRemove(context.Background(), sess, acct, app2, strings.TrimSpace(pos[0]))
}

// readCertFile reads one of the two files, refusing one larger than the
// console accepts. Its errors name the flag and the path, never contents.
func readCertFile(path, flagName string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf(certFileUnreadable, flagName, err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, certFileMax+1))
	if err != nil {
		return nil, fmt.Errorf(certFileUnreadable, flagName, err)
	}
	if len(raw) > certFileMax {
		return nil, fmt.Errorf(certFileTooLarge, flagName)
	}
	return raw, nil
}

// domainsCertImport reads the files, sends them, and prints the console's
// summary of what it stored, then the check to run before moving DNS.
func domainsCertImport(ctx context.Context, s *apiSession, acct apiAcct, app, host, certPath, keyPath string, allowWildcard bool) error {
	cert, err := readCertFile(certPath, "--cert")
	if err != nil {
		return err
	}
	key, err := readCertFile(keyPath, "--key")
	if err != nil {
		return err
	}
	res, err := s.domainCertImport(ctx, acct, app, host, cert, key, allowWildcard)
	if err != nil {
		return fmt.Errorf(certImportFailed, err)
	}
	expires := res.NotAfter
	if t, err := time.Parse(time.RFC3339, res.NotAfter); err == nil {
		expires = t.UTC().Format(time.DateOnly)
	}
	fmt.Fprintf(stdout, certImported+"\n", res.Host, res.Issuer, expires, res.SHA256)
	if res.Wildcard {
		fmt.Fprintf(stdout, certImportedWildcard+"\n", res.Host)
	}
	mutedf(stdout, certCheckBeforeDNS, res.Host, res.Host)
	return nil
}

// domainsCertRemove removes host's import and says whether there was one.
func domainsCertRemove(ctx context.Context, s *apiSession, acct apiAcct, app, host string) error {
	removed, err := s.domainCertRemove(ctx, acct, app, host)
	if err != nil {
		return fmt.Errorf(certRemoveFailed, err)
	}
	if removed {
		fmt.Fprintf(stdout, certRemoved+"\n", host)
	} else {
		mutedf(stdout, certNotPresent, host)
	}
	return nil
}

// apiImportedCert is the console's summary of an imported certificate:
// the import answer, and the per-host read's imported_cert.
type apiImportedCert struct {
	Host     string `json:"host"`
	SHA256   string `json:"sha256"`
	Issuer   string `json:"issuer"`
	SANs     int    `json:"sans"`
	NotAfter string `json:"not_after"`
	Wildcard bool   `json:"wildcard"`
}

func certAPIPath(a apiAcct, app, host string) string {
	return apiPath(a, app, "/domains/"+url.PathEscape(host)+"/cert")
}

// domainCertImport is PUT .../domains/{host}/cert.
func (s *apiSession) domainCertImport(ctx context.Context, a apiAcct, app, host string, cert, key []byte, allowWildcard bool) (apiImportedCert, error) {
	status, body, err := s.putJSON(ctx, certAPIPath(a, app, host), map[string]any{
		"cert": string(cert), "key": string(key), "allow_wildcard": allowWildcard,
	})
	if err != nil {
		return apiImportedCert{}, err
	}
	if status != http.StatusOK {
		return apiImportedCert{}, apiErrorFromBody(status, body)
	}
	var out apiImportedCert
	if err := json.Unmarshal(body, &out); err != nil {
		return apiImportedCert{}, fmt.Errorf(certUnreadable, err)
	}
	return out, nil
}

// domainCertRemove is DELETE .../domains/{host}/cert.
func (s *apiSession) domainCertRemove(ctx context.Context, a apiAcct, app, host string) (bool, error) {
	status, body, err := s.deleteJSON(ctx, certAPIPath(a, app, host))
	if err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, apiErrorFromBody(status, body)
	}
	var out struct {
		Removed bool `json:"removed"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return false, fmt.Errorf(certUnreadable, err)
	}
	return out.Removed, nil
}
