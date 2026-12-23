package main

// mail_instance_cli.go is `carlos email instance`, `carlos email addresses`
// and `carlos email per-instance` (instance senders design §5): give one
// instance of an app its own email sender and exact addresses, and switch
// the app to sending only through them. Every run function returns an
// error (AGENTS.md "Writing Go here"); the dispatcher prints it.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// apiInstanceSender decodes the console's apiInstanceSenderReply.
type apiInstanceSender struct {
	Host      string         `json:"host"`
	ID        string         `json:"id"`
	Addresses []string       `json:"addresses"`
	Pending   []string       `json:"pending,omitempty"`
	Removing  *time.Time     `json:"removing,omitempty"`
	State     string         `json:"state"`
	Pause     *apiEmailPause `json:"pause,omitempty"`
	DailyCap  int            `json:"daily_cap"`
	Counts    apiEmailCounts `json:"counts"`
	// Notice is who was emailed about a raised cap.
	Notice *apiLimitNotice `json:"notice,omitempty"`
}

// instanceStateWord is the state, as the status line leads with it.
func instanceStateWord(state string, pz *apiEmailPause) string {
	kind := ""
	if pz != nil {
		kind = pz.Kind
	}
	switch state {
	case "paused":
		return fmt.Sprintf(instanceCLICopy.Paused, orManual(kind))
	case "held":
		return fmt.Sprintf(instanceCLICopy.Held, orManual(kind))
	case "removing":
		return instanceCLICopy.Removing
	default:
		return instanceCLICopy.Sending
	}
}

func orManual(kind string) string {
	if kind == "" {
		return "manual"
	}
	return kind
}

// printInstanceSender is one instance's line, state first, then its
// pending addresses on a second line when there are any.
func printInstanceSender(w io.Writer, s apiInstanceSender) {
	addrs := instanceCLICopy.NoAddresses
	if len(s.Addresses) > 0 {
		addrs = strings.Join(s.Addresses, ", ")
	}
	fmt.Fprintf(w, instanceCLICopy.Line+"\n", s.Host, instanceStateWord(s.State, s.Pause), addrs,
		s.Counts.Sends, s.DailyCap, s.Counts.Bounces)
	if len(s.Pending) > 0 {
		fmt.Fprintf(w, "  "+instanceCLICopy.Pending+"\n", strings.Join(s.Pending, ", "))
	}
}

// instanceFlags parses --app, --host and the account/console flags shared
// by every instance verb.
type instanceArgs struct {
	app, host, console string
	acctRaw, acctID    *string
	addresses          multiFlag
	rest               []string
}

func parseInstanceArgs(verb string, args []string, withAddress bool) (*instanceArgs, error) {
	fs := flag.NewFlagSet(verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	out := &instanceArgs{}
	app := appFlag(fs, "app the instance belongs to")
	host := fs.String("host", "", "the instance's host name")
	out.acctRaw, out.acctID, _ = accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin (API mode only; default: the only logged-in one)")
	if withAddress {
		fs.Var(&out.addresses, "address", "an address to grant as the sender is created (repeat for more)")
	}
	if err := fs.Parse(args); err != nil {
		return nil, fmt.Errorf("%s: %w", verb, err)
	}
	out.app, out.host, out.console, out.rest = strings.TrimSpace(*app), strings.TrimSpace(*host), *consoleFlag, fs.Args()
	if out.app == "" || out.host == "" {
		return nil, fmt.Errorf("usage: carlos %s --app <a> --host <h>", verb)
	}
	if err := validAppName(out.app); err != nil {
		return nil, fmt.Errorf("%s: %w", verb, err)
	}
	return out, nil
}

func (a *instanceArgs) session() (*apiSession, apiAcct, error) {
	return mailSessionE(a.console, a.acctRaw, a.acctID)
}

// mailSessionE is requireMailAPISession plus resolvedAccount, returning
// their refusals instead of exiting (AGENTS.md "Writing Go here").
func mailSessionE(consoleFlag string, acctRaw, acctID *string) (*apiSession, apiAcct, error) {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		return nil, apiAcct{}, err
	}
	if sess == nil {
		return nil, apiAcct{}, errors.New(mailDirectModeRefusal)
	}
	id, err := checkAccountIDE(*acctID)
	if err != nil {
		return nil, apiAcct{}, err
	}
	printUsing(stdout, sess)
	acct := apiAcct{Seg: strings.TrimSpace(*acctRaw)}
	if id != "" {
		acct = apiAcct{Seg: id, Exact: true}
	}
	if acct.Seg == "" {
		if acct, err = sess.defaultAccount(context.Background()); err != nil {
			return nil, apiAcct{}, err
		}
	}
	return sess, acct, nil
}

func instanceSenderPath(a apiAcct, app, host, tail string) string {
	return apiPath(a, app, "/instances/"+url.PathEscape(host)+"/email"+tail)
}

func decodeInstanceSender(status int, body []byte, ok int) (apiInstanceSender, error) {
	if status != ok {
		return apiInstanceSender{}, mailAPIError(status, body)
	}
	var out apiInstanceSender
	if err := json.Unmarshal(body, &out); err != nil {
		return apiInstanceSender{}, fmt.Errorf("unreadable response: %w", err)
	}
	return out, nil
}

func runEmailInstanceCreate(args []string) error {
	a, err := parseInstanceArgs("email instance create", args, true)
	if err != nil {
		return err
	}
	sess, acct, err := a.session()
	if err != nil {
		return err
	}
	status, body, err := sess.postJSON(context.Background(), instanceSenderPath(acct, a.app, a.host, ""),
		struct {
			Addresses []string `json:"addresses"`
		}{a.addresses})
	if err != nil {
		return err
	}
	s, err := decodeInstanceSender(status, body, http.StatusOK)
	if err != nil {
		return fmt.Errorf("email instance create: %w", err)
	}
	fmt.Fprintf(stdout, instanceCLICopy.Created+"\n", s.Host)
	printInstanceSender(stdout, s)
	return nil
}

func runEmailInstanceStatus(args []string) error {
	a, err := parseInstanceArgs("email instance status", args, false)
	if err != nil {
		return err
	}
	sess, acct, err := a.session()
	if err != nil {
		return err
	}
	status, body, err := sess.getJSON(context.Background(), instanceSenderPath(acct, a.app, a.host, ""))
	if err != nil {
		return err
	}
	s, err := decodeInstanceSender(status, body, http.StatusOK)
	if err != nil {
		return fmt.Errorf("email instance status: %w", err)
	}
	printInstanceSender(stdout, s)
	return nil
}

func runEmailInstanceRm(args []string) error {
	a, err := parseInstanceArgs("email instance rm", args, false)
	if err != nil {
		return err
	}
	sess, acct, err := a.session()
	if err != nil {
		return err
	}
	status, body, err := sess.deleteJSON(context.Background(), instanceSenderPath(acct, a.app, a.host, ""))
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("email instance rm: %w", mailAPIError(status, body))
	}
	fmt.Fprintf(stdout, instanceCLICopy.Removed+"\n", a.host)
	return nil
}

func runEmailAddresses(args []string, add bool) error {
	verb := "email addresses rm"
	if add {
		verb = "email addresses add"
	}
	a, err := parseInstanceArgs(verb, args, false)
	if err != nil {
		return err
	}
	if len(a.rest) != 1 {
		return fmt.Errorf("usage: carlos %s --app <a> --host <h> <address>", verb)
	}
	address := a.rest[0]
	sess, acct, err := a.session()
	if err != nil {
		return err
	}
	path := instanceSenderPath(acct, a.app, a.host, "/addresses/"+url.PathEscape(address))
	var status int
	var body []byte
	if add {
		status, body, err = sess.putJSON(context.Background(), path, struct{}{})
	} else {
		status, body, err = sess.deleteJSON(context.Background(), path)
	}
	if err != nil {
		return err
	}
	s, err := decodeInstanceSender(status, body, http.StatusOK)
	if err != nil {
		return fmt.Errorf("%s: %w", verb, err)
	}
	if add {
		fmt.Fprintf(stdout, instanceCLICopy.AddressAdded+"\n", s.Host, strings.ToLower(address))
	} else {
		fmt.Fprintf(stdout, instanceCLICopy.AddressRemoved+"\n", s.Host, strings.ToLower(address))
	}
	return nil
}

func runEmailPerInstance(args []string, on bool) error {
	verb := "email per-instance off"
	if on {
		verb = "email per-instance on"
	}
	fs := flag.NewFlagSet(verb, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	app := appFlag(fs, "app to switch")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin (API mode only; default: the only logged-in one)")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%s: %w", verb, err)
	}
	name := strings.TrimSpace(*app)
	if name == "" {
		return fmt.Errorf("usage: carlos %s --app <a>", verb)
	}
	if err := validAppName(name); err != nil {
		return fmt.Errorf("%s: %w", verb, err)
	}
	sess, acct, err := mailSessionE(*consoleFlag, acctRaw, acctIDRaw)
	if err != nil {
		return err
	}
	status, body, err := sess.postJSON(context.Background(), apiPath(acct, name, "/email/per-instance"), struct {
		On bool `json:"on"`
	}{on})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("%s: %w", verb, mailAPIError(status, body))
	}
	if on {
		fmt.Fprintf(stdout, instanceCLICopy.PerInstanceOn+"\n", name)
	} else {
		fmt.Fprintf(stdout, instanceCLICopy.PerInstanceOff+"\n", name)
	}
	return nil
}

// pauseInstanceSender is `carlos email pause|resume --host`: one instance's
// own sender, through the operator pause door's host field.
func pauseInstanceSender(sess *apiSession, acct apiAcct, app, host string, paused bool, dailyCap int) error {
	status, body, err := sess.postJSON(context.Background(), apiPath(acct, app, "/email/pause"), struct {
		Paused   *bool  `json:"paused"`
		Host     string `json:"host"`
		DailyCap int    `json:"daily_cap,omitempty"`
	}{&paused, host, dailyCap})
	if err != nil {
		return err
	}
	s, err := decodeInstanceSender(status, body, http.StatusOK)
	if err != nil {
		return err
	}
	printInstanceSender(stdout, s)
	return nil
}

// prefixWriter indents every line written through it.
type prefixWriter struct {
	w      io.Writer
	prefix string
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	lines := strings.SplitAfter(string(b), "\n")
	for _, l := range lines {
		if l == "" {
			continue
		}
		if _, err := io.WriteString(p.w, p.prefix+l); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}
