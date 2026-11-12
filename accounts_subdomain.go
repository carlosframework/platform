package main

// `carlos accounts subdomain set|remove|show|inventory`: a platform operator
// gives an account a readable name in its app addresses
// (<app>.<name>.<apps-domain> beside <app>.<sqid>.<apps-domain>), takes it
// away, shows it, or lists the labels under the apps domain nobody holds,
// through the console's subdomain doors (internal/console/apisubdomain.go;
// account subdomains spec §4.3, §4.8).
//
// A refusal's sentence is the console's: its answer carries the approved
// copy already formatted, so this side prints it as it comes, with the
// hosts it is about listed under it. Only an unknown account (code
// not_found, whose sentence is the mux's) and direct bucket mode are said
// in the CLI's own approved words.

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
)

const accountsSubdomainUsage = "usage: carlos accounts subdomain <set|remove|show|inventory>\n\n" +
	"  set --account <sqid> <name>  " + cliSubdomainCopySetShort + "\n" +
	"  remove --account <sqid>      " + cliSubdomainCopyRemoveShort + "\n" +
	"  show --account <sqid>        " + cliSubdomainCopyShowShort + "\n" +
	"  inventory                    " + cliSubdomainCopyInventoryShort + "\n"

// accountsSubdomainCommand is `carlos accounts subdomain`: a branch of the
// four verbs, operator-scoped like plan. Bare or any other word prints
// accountsSubdomainUsage (stderr, exit 1), as `carlos accounts` does.
func accountsSubdomainCommand() *clireg.Node {
	const op = clireg.Operator
	verb := func(name string) *clireg.Node {
		return raw(name, op, func(args []string) { runAccountsSubdomain(name, args) })
	}
	return &clireg.Node{
		Name:     "subdomain",
		Audience: op,
		Children: []*clireg.Node{verb("set"), verb("remove"), verb("show"), verb("inventory")},
		Fallback: func(args, consumed []string) {
			fmt.Fprint(os.Stderr, accountsSubdomainUsage)
			os.Exit(1)
		},
	}
}

// subdomainHost is one host the console names under a label: who holds it,
// for which app, and where it was found (claim, record, pending
// allocation).
type subdomainHost struct {
	Host    string `json:"host"`
	Account string `json:"account"`
	App     string `json:"app"`
	Source  string `json:"source"`
}

// accountSubdomainReply is the door's answer about one account: its name
// ("" for none), the host its apps answer under, and other accounts' hosts
// under it (show).
type accountSubdomainReply struct {
	Account string          `json:"account"`
	Name    string          `json:"name"`
	Host    string          `json:"host"`
	Foreign []subdomainHost `json:"foreign"`
	// CheckHost is set's answer only: one real name host of the account
	// (one of its apps under the name), "" when it has none.
	CheckHost string `json:"check_host"`
}

// subdomainInventoryReply is the inventory door's answer.
type subdomainInventoryReply struct {
	AppsDomain string `json:"apps_domain"`
	Labels     []struct {
		Label string          `json:"label"`
		Hosts []subdomainHost `json:"hosts"`
	} `json:"labels"`
}

// subdomainRefusal is a refusal from the doors: the console's sentence and
// the hosts it is about, listed one to a line under it.
type subdomainRefusal struct {
	msg   string
	hosts []subdomainHost
}

func (e *subdomainRefusal) Error() string {
	if len(e.hosts) == 0 {
		return e.msg
	}
	var b strings.Builder
	b.WriteString(e.msg)
	b.WriteString("\n")
	writeSubdomainHosts(&b, e.hosts, "  ")
	return strings.TrimRight(b.String(), "\n")
}

// writeSubdomainHosts lists hosts as aligned rows of host, account and app,
// each line starting with indent.
func writeSubdomainHosts(w io.Writer, hosts []subdomainHost, indent string) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, h := range hosts {
		fmt.Fprintf(tw, "%s%s\t%s\t%s\n", indent, h.Host, dashIfEmpty(h.Account), dashIfEmpty(h.App))
	}
	tw.Flush()
}

// subdomainError reads a refusal from the doors about account ("" for the
// inventory). An unknown account (code not_found) is the CLI's own answer
// naming the sqid; everything else is the console's sentence, with its
// hosts when it names some.
func subdomainError(account string, status int, body []byte) error {
	var e struct {
		Error string          `json:"error"`
		Code  string          `json:"code"`
		Hosts []subdomainHost `json:"hosts"`
	}
	if json.Unmarshal(body, &e) != nil || e.Error == "" {
		return apiErrorFromBody(status, body)
	}
	if e.Code == "not_found" {
		return fmt.Errorf(cliSubdomainCopyNotFound, account)
	}
	return &subdomainRefusal{msg: e.Error, hosts: e.Hosts}
}

func runAccountsSubdomain(verb string, args []string) {
	if err := runAccountsSubdomainWithSession(context.Background(), nil, verb, args, stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		log.Fatalf("accounts subdomain %s: %v", verb, err)
	}
}

// runAccountsSubdomainWithSession runs one verb. sess nil resolves the
// console session from --console; a test passes its own.
func runAccountsSubdomainWithSession(ctx context.Context, sess *apiSession, verb string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("accounts subdomain "+verb, flag.ContinueOnError)
	fs.SetOutput(out)
	var account *string
	header := ""
	switch verb {
	case "set":
		header = "usage: carlos accounts subdomain set --account <sqid> <name> [flags]"
		account = fs.String("account", "", cliSubdomainCopyFlagAccount)
	case "remove", "show":
		account = fs.String("account", "", cliSubdomainCopyFlagAccount)
	case "inventory":
	default:
		return fmt.Errorf("unknown verb %q", verb)
	}
	consoleFlag := consoleOption(fs, "console origin to use")
	fs.Usage = flagUsage(fs, header)
	words, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	want := 0
	if verb == "set" {
		want = 1
	}
	if len(words) > want {
		return fmt.Errorf("unexpected argument %q", words[want])
	}
	if len(words) < want {
		return errors.New("usage: carlos accounts subdomain set --account <sqid> <name>")
	}
	acct := ""
	if account != nil {
		if acct, err = explicitStoreAccount(*account); err != nil {
			return err
		}
	}
	if sess == nil {
		if sess, err = subdomainAPISession(*consoleFlag); err != nil {
			return err
		}
		printUsing(out, sess)
	}
	switch verb {
	case "set":
		res, err := sess.setAccountSubdomain(ctx, acct, words[0])
		if err != nil {
			return err
		}
		fmt.Fprintln(out, colorFor(out).ok(fmt.Sprintf(cliSubdomainCopySetDone, res.Account, res.Name, res.Host)))
		waitForSubdomainCertificate(ctx, out, res.Host, res.CheckHost)
	case "remove":
		res, err := sess.removeAccountSubdomain(ctx, acct)
		if err != nil {
			return err
		}
		fmt.Fprintln(out, colorFor(out).ok(fmt.Sprintf(cliSubdomainCopyRemoveDone, res.Account, res.Account)))
	case "show":
		res, err := sess.accountSubdomain(ctx, acct)
		if err != nil {
			return err
		}
		printAccountSubdomain(out, res)
	case "inventory":
		res, err := sess.subdomainInventory(ctx)
		if err != nil {
			return err
		}
		printSubdomainInventory(out, res)
	}
	return nil
}

// subdomainAPISession is the console session the subdomain doors need.
// Subdomains are namespace claims the console writes, so direct bucket mode
// has no equivalent.
func subdomainAPISession(consoleFlag string) (*apiSession, error) {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, errors.New(cliSubdomainCopyNeedsConsole)
	}
	return sess, nil
}

func subdomainPath(account string) string {
	return "/api/cli/accounts/" + url.PathEscape(account) + "/subdomain"
}

func (s *apiSession) accountSubdomain(ctx context.Context, account string) (accountSubdomainReply, error) {
	status, body, err := s.getJSON(ctx, subdomainPath(account))
	return decodeAccountSubdomain(account, status, body, err)
}

func (s *apiSession) setAccountSubdomain(ctx context.Context, account, name string) (accountSubdomainReply, error) {
	status, body, err := s.postJSON(ctx, subdomainPath(account), map[string]string{"name": name})
	return decodeAccountSubdomain(account, status, body, err)
}

func (s *apiSession) removeAccountSubdomain(ctx context.Context, account string) (accountSubdomainReply, error) {
	status, body, err := s.deleteJSON(ctx, subdomainPath(account))
	return decodeAccountSubdomain(account, status, body, err)
}

func (s *apiSession) subdomainInventory(ctx context.Context) (subdomainInventoryReply, error) {
	status, body, err := s.getJSON(ctx, "/api/cli/system/subdomain-inventory")
	if err != nil {
		return subdomainInventoryReply{}, err
	}
	if status != http.StatusOK {
		return subdomainInventoryReply{}, subdomainError("", status, body)
	}
	var out subdomainInventoryReply
	if err := json.Unmarshal(body, &out); err != nil {
		return subdomainInventoryReply{}, fmt.Errorf("unreadable response: %w", err)
	}
	return out, nil
}

func decodeAccountSubdomain(account string, status int, body []byte, err error) (accountSubdomainReply, error) {
	if err != nil {
		return accountSubdomainReply{}, err
	}
	if status != http.StatusOK {
		return accountSubdomainReply{}, subdomainError(account, status, body)
	}
	var out accountSubdomainReply
	if err := json.Unmarshal(body, &out); err != nil {
		return accountSubdomainReply{}, fmt.Errorf("unreadable response: %w", err)
	}
	return out, nil
}

func printAccountSubdomain(w io.Writer, r accountSubdomainReply) {
	if r.Name == "" {
		fmt.Fprintf(w, cliSubdomainCopyShowNone+"\n", r.Account)
		return
	}
	fmt.Fprintf(w, cliSubdomainCopyShowName+"\n", r.Account, r.Name)
	if len(r.Foreign) > 0 {
		fmt.Fprintln(w, cliSubdomainCopyShowForeign)
		writeSubdomainHosts(w, r.Foreign, "  ")
	}
}

func printSubdomainInventory(w io.Writer, r subdomainInventoryReply) {
	if len(r.Labels) == 0 {
		fmt.Fprintf(w, cliSubdomainCopyInventoryEmpty+"\n", r.AppsDomain)
		return
	}
	fmt.Fprintf(w, cliSubdomainCopyInventoryHeading+"\n", r.AppsDomain)
	for _, l := range r.Labels {
		fmt.Fprintf(w, "  %s\n", l.Label)
		writeSubdomainHosts(w, l.Hosts, "    ")
	}
}

// set's wait for the name's certificate (spec §4.8): one handshake every
// subdomainCheckEvery, all within subdomainCheckFor. Vars so a test can
// shorten them and stand in for the network.
var (
	subdomainCheckEvery = 5 * time.Second
	subdomainCheckFor   = 120 * time.Second
	subdomainHandshake  = tlsHandshake
)

// waitForSubdomainCertificate checks check, the one real name host the
// console named for the account, until a verified TLS handshake with it
// succeeds or the wait ends, and says which. A real host answers however
// the deployment issues certificates (the wildcard for root, or one per
// host). With no check host (the account has no app under the name yet)
// there is nothing to check, and nothing more is said. Neither outcome is
// a failure: the subdomain is set either way.
func waitForSubdomainCertificate(ctx context.Context, w io.Writer, root, check string) {
	if root == "" || check == "" {
		return
	}
	if subdomainServing(ctx, check) {
		fmt.Fprintln(w, colorFor(w).ok(fmt.Sprintf(cliSubdomainCopySetServing, check)))
		return
	}
	mutedf(w, cliSubdomainCopySetIssuing, root)
}

// subdomainServing reports whether a handshake with host succeeds within
// subdomainCheckFor, trying every subdomainCheckEvery. Every attempt runs
// under the one overall deadline, so none outlasts it, and a handshake that
// returns after it does not count.
func subdomainServing(ctx context.Context, host string) bool {
	ctx, cancel := context.WithTimeout(ctx, subdomainCheckFor)
	defer cancel()
	for {
		if subdomainHandshake(ctx, host) == nil && ctx.Err() == nil {
			return true
		}
		t := time.NewTimer(subdomainCheckEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return false
		case <-t.C:
		}
	}
}

// tlsHandshake dials host:443 and completes a TLS handshake that verifies
// the certificate for host against the system roots, within ctx and at most
// ten seconds.
func tlsHandshake(ctx context.Context, host string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	d := &tls.Dialer{Config: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, "443"))
	if err != nil {
		return err
	}
	return conn.Close()
}
