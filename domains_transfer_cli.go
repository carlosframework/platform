package main

// carlos domains transfer (transfers in, Task 10): move a domain registered
// elsewhere here, by name. The console's transfer doors
// (internal/console/apidomainbuy.go) check and start it; its status is the
// purchase status door's, which `buy` waits on too.
//
// The transfer code is a secret: it is read from the flag or one line of
// stdin (on a terminal without echo, readTransferCodeTerminal), sent only
// in the start's POST body, and never printed, in output or in an error
// (redactTransferCode).

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/mattn/go-isatty"
	"golang.org/x/term"
)

// domainTransferWaitPoll is how often the wait asks while the current
// registrar has the domain: an answer there takes hours or days, not
// seconds.
const domainTransferWaitPoll = time.Minute

// The wait outlasts a console it cannot reach: a poll that fails in
// transport (before the headers or while reading the body), with a 5xx or
// with a 429 is tried again after domainTransferRetryFirst, doubling to
// domainTransferRetryMax, keeping the last state it read. A Retry-After
// (seconds or an HTTP date, RFC 9110) is a minimum: the wait is never
// shorter. After domainTransferGiveUp of nothing but failures, or when a
// Retry-After asks for longer than what is left of it, it stops, saying
// the move carries on and how to check on it.
const (
	domainTransferRetryFirst = 5 * time.Second
	domainTransferRetryMax   = 5 * time.Minute
	domainTransferGiveUp     = 30 * time.Minute
)

// domainTransferQuoteResp is the transfer check's answer.
type domainTransferQuoteResp struct {
	Domain      string   `json:"domain"`
	Price       int64    `json:"price"`
	Currency    string   `json:"currency"`
	Nameservers []string `json:"nameservers"`
}

// domainTransferReq is a start's body: at most one of Contact and
// ContactID (neither registers to the contact used last).
type domainTransferReq struct {
	Name      string             `json:"name"`
	AuthCode  string             `json:"auth_code"`
	Contact   *registrar.Contact `json:"contact,omitempty"`
	ContactID string             `json:"contact_id,omitempty"`
	Currency  string             `json:"currency"`
	Price     int64              `json:"price"`
}

type domainTransferOptions struct {
	authCode              string // the code, or "-" to read one line from in
	contactFile           string // a new contact, from a file
	contactID             string // a saved contact; "" with no file is the last used
	yes, noWait, terminal bool
	// readSecret reads the code from a terminal without echo; nil reads it
	// as a line, as from a pipe.
	readSecret func() (string, error)
	in         io.Reader
	out        io.Writer
	now        func() time.Time
	wait       func(context.Context, time.Duration) error
	// spin starts the busy line (stderrSpinner) and returns its stop; nil
	// draws none. It never runs while the transfer code is read.
	spin func(label string) (stop func())
}

func runDomainsTransfer(args []string) error {
	fs := flag.NewFlagSet("domains transfer", flag.ContinueOnError)
	acctRaw := fs.String("account", "", domainsBuyCopy["accountFlag"])
	acctID := fs.String("account-id", "", domainsBuyCopy["accountIDFlag"])
	console := consoleOption(fs, domainsBuyCopy["consoleFlag"])
	authCode := fs.String("auth-code", "", domainsTransferCopy["authCodeFlag"])
	contactID := fs.String("contact", "", domainsAccountCopy["contactFlag"])
	contactFile := fs.String("contact-file", "", domainsBuyCopy["contactFileFlag"])
	yes := fs.Bool("yes", false, domainsTransferCopy["yesFlag"])
	noWait := fs.Bool("no-wait", false, domainsBuyCopy["noWaitFlag"])
	fs.Usage = flagUsage(fs, domainsTransferUsage)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	id := strings.TrimSpace(*contactID)
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" || *authCode == "" || (id != "" && *contactFile != "") {
		return errors.New(domainsTransferUsage)
	}
	sess := requireAPISession("transfer", *console)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctID)
	return domainsTransfer(context.Background(), sess, acct, strings.TrimSpace(pos[0]), domainTransferOptions{
		authCode: *authCode, contactFile: *contactFile, contactID: id, yes: *yes, noWait: *noWait,
		in: os.Stdin, out: stdout, terminal: isatty.IsTerminal(os.Stdin.Fd()),
		readSecret: func() (string, error) { return readTransferCodeTerminal(int(os.Stdin.Fd())) },
		now:        time.Now, wait: waitDomainBuy, spin: stderrSpinner(),
	})
}

// readTransferCodeTerminal reads one line from the terminal fd without
// echoing it. The terminal is restored when the read returns, and on an
// interrupt, termination, quit or hangup (the last two on Unix only,
// transferCodeSignals) during it, after which the signal is delivered
// again with its default action, so the process ends as it would have
// (where a signal cannot be sent to itself, as on Windows, it is killed).
func readTransferCodeTerminal(fd int) (string, error) {
	state, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, transferCodeSignals...)
	done := make(chan struct{})
	defer func() {
		signal.Stop(signals)
		close(done)
	}()
	go func() {
		select {
		case sig := <-signals:
			_ = term.Restore(fd, state)
			fmt.Fprintln(os.Stderr)
			signal.Stop(signals)
			if self, err := os.FindProcess(os.Getpid()); err == nil && self.Signal(sig) != nil {
				_ = self.Kill()
			}
		case <-done:
		}
	}()
	line, err := term.ReadPassword(fd)
	return string(line), err
}

// domainsTransfer checks name, shows the price and the nameservers it keeps,
// confirms, starts the transfer, prints the Checkout link and waits. Every
// error it returns has the transfer code taken out.
func domainsTransfer(ctx context.Context, s *apiSession, acct apiAcct, name string, o domainTransferOptions) error {
	input := bufio.NewScanner(o.in)
	code := strings.TrimSpace(o.authCode)
	if o.authCode == "-" {
		code = ""
		switch {
		case o.terminal && o.readSecret != nil:
			// Typed at a terminal: never echoed, so it stays out of the
			// scrollback and any recording.
			fmt.Fprint(o.out, domainsTransferCopy["codePrompt"])
			line, err := o.readSecret()
			fmt.Fprintln(o.out)
			if err != nil {
				return errors.New(domainsTransferCopy["codeEmpty"])
			}
			code = strings.TrimSpace(line)
		default:
			if o.terminal {
				fmt.Fprint(o.out, domainsTransferCopy["codePrompt"])
			}
			if input.Scan() {
				code = strings.TrimSpace(input.Text())
			}
		}
		if code == "" {
			return errors.New(domainsTransferCopy["codeEmpty"])
		}
	}
	return redactTransferCode(startDomainTransfer(ctx, s, acct, name, code, input, o), code)
}

func startDomainTransfer(ctx context.Context, s *apiSession, acct apiAcct, name, code string, input *bufio.Scanner, o domainTransferOptions) error {
	var contact *registrar.Contact
	var saved *apiSavedContact
	var contacts apiSavedContacts
	var err error
	if o.contactFile != "" {
		if contact, err = readContactFile(o.contactFile, buyContactFileErrors); err != nil {
			return err
		}
	}
	stop := startSpin(o.spin, fmt.Sprintf(domainsBuyCopy["spinCheck"], name))
	tq, err := func() (domainTransferQuoteResp, error) {
		if contact == nil {
			var err error
			if saved, contacts, err = pickSavedContact(ctx, s, acct, o.contactID); err != nil {
				return domainTransferQuoteResp{}, err
			}
		}
		country := ""
		switch {
		case contact != nil:
			country = contact.Country
		case saved != nil:
			country = saved.Contact.Country
		}
		return s.postDomainTransferCheck(ctx, acct, name, country)
	}()
	stop()
	if err != nil {
		return err
	}
	q := domainQuoteResp{Domain: tq.Domain, Currency: tq.Currency, Price: tq.Price, Available: true}
	printDomainTransferQuote(o.out, q)
	fmt.Fprintf(o.out, domainsTransferCopy["nameservers"], strings.Join(tq.Nameservers, ", "))
	if o.yes && saved != nil {
		fmt.Fprintf(o.out, domainsAccountCopy["contactUsed"], savedContactLabel(saved.Contact))
	}
	if !o.yes {
		if !o.terminal {
			return errors.New(domainsTransferCopy["confirmNonTTY"])
		}
		prompt := domainsTransferCopy["confirm"]
		if saved != nil {
			prompt = fmt.Sprintf(domainsTransferCopy["confirmContact"], savedContactLabel(saved.Contact))
		}
		if ok, err := domainTransferYes(input, o.out, prompt); !ok || err != nil {
			return err
		}
	}
	var p domainPurchaseResp
	contactRetried, priceRetried, typed := false, false, false
	// keep ends a transfer that did not start: details typed into the form
	// are offered for saving first, after a definite refusal or a declined
	// price (err nil) only. An uncertain outcome offers nothing: the start
	// may have happened and saved the contact, and the add door does not
	// deduplicate.
	keep := func(err error) error {
		if typed && contact != nil && (err == nil || startDefinitelyRefused(err)) {
			offerSaveContact(ctx, s, acct, input, o.out, contact, o.spin)
		}
		return err
	}
	for {
		req := domainTransferReq{Name: name, AuthCode: code, Contact: contact}
		if contact == nil && saved != nil {
			req.ContactID = saved.ID
		}
		stop := startSpin(o.spin, domainsBuyCopy["spinStartTransfer"])
		p, err = s.postDomainTransfer(ctx, acct, req, q)
		stop()
		var contactErr *domainContactError
		var priceErr *domainPriceChangedError
		switch {
		case errors.As(err, &contactErr) && !contactRetried:
			if !o.terminal {
				return fmt.Errorf(domainsBuyCopy["contactNonTTY"], err)
			}
			contactRetried = true
			fmt.Fprintln(o.out, redactTransferCode(err, code))
			if o.contactFile != "" {
				// The contact file's path has not read the list: read it now,
				// for the account's defaults. Best effort: a refusal leaves
				// none, and the form still asks.
				contacts, _ = s.domainContacts(ctx, acct)
			}
			known := contactKnown{saved: contacts.Contacts, prefill: contact, email: sessionEmail(s), billingCurrency: contacts.BillingCurrency}
			if contact, typed, err = promptDomainContact(input, o.out, known); err != nil {
				return err
			}
			continue
		case errors.As(err, &priceErr):
			printDomainTransferQuote(o.out, priceErr.Quote)
			if priceRetried || (o.yes && (q.Currency != priceErr.Quote.Currency || q.Price != priceErr.Quote.Price)) || (!o.yes && !o.terminal) {
				return keep(err)
			}
			priceRetried = true
			if !o.yes {
				if ok, err := domainTransferYes(input, o.out, domainsTransferCopy["confirmChanged"]); !ok || err != nil {
					if err != nil {
						return err
					}
					return keep(nil)
				}
			}
			q = priceErr.Quote
			continue
		case err != nil:
			return keep(err)
		}
		break
	}
	fmt.Fprintf(o.out, domainsTransferCopy["transferID"], p.ID)
	if p.CheckoutURL != "" {
		fmt.Fprintf(o.out, domainsBuyCopy["checkout"], p.CheckoutURL)
	}
	if p.Domain == "" {
		p.Domain = q.Domain
	}
	return waitDomainTransfer(ctx, s, acct, p, plans.FormatMinor(q.Currency, q.Price), o)
}

// domainTransferYes asks prompt; anything but y or yes cancels, saying so.
func domainTransferYes(input *bufio.Scanner, out io.Writer, prompt string) (bool, error) {
	answer, err := domainBuyAnswer(input, out, prompt)
	if err != nil {
		return false, err
	}
	if !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "yes") {
		fmt.Fprintln(out, domainsTransferCopy["cancelled"])
		return false, nil
	}
	return true, nil
}

func printDomainTransferQuote(out io.Writer, q domainQuoteResp) {
	fmt.Fprintf(out, domainsTransferCopy["quote"], q.Domain, plans.FormatMinor(q.Currency, q.Price), strings.ToUpper(q.Currency))
}

// waitDomainTransfer polls the purchase status door, printing each new
// state and stage once, until the transfer is done or ends without moving.
// It never waits for the domain to serve: its DNS is hosted elsewhere.
// amount is the confirmed price, which a refund returns.
func waitDomainTransfer(ctx context.Context, s *apiSession, acct apiAcct, p domainPurchaseResp, amount string, o domainTransferOptions) error {
	id, domain := p.ID, p.Domain
	seen := map[string]bool{}
	noted := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if key := p.State + "/" + p.Stage; p.State != "" && !seen[key] {
			seen[key] = true
			// An ended transfer's stage is its state: print it once.
			if p.Stage == "" || p.Stage == p.State {
				fmt.Fprintf(o.out, domainsTransferCopy["state"], p.State)
			} else {
				fmt.Fprintf(o.out, domainsTransferCopy["stateStage"], p.State, p.Stage)
			}
		}
		switch p.State {
		case "done":
			if p.Domain != "" {
				domain = p.Domain
			}
			fmt.Fprintln(o.out, fmt.Sprintf(domainsTransferCopy["done"], domain))
			return nil
		case "failed":
			return transferFailedError(p, amount)
		case "expired", "unpaid":
			return errors.New(domainsTransferCopy[p.State])
		}
		if o.noWait {
			return nil
		}
		if id == "" {
			return errors.New(domainsBuyCopy["missingID"])
		}
		delay := domainBuyPollInterval
		if p.Stage == "waiting" {
			delay = domainTransferWaitPoll
			if !noted {
				fmt.Fprintln(o.out, domainsTransferCopy["waitingNote"])
				noted = true
			}
		}
		stop := startSpin(o.spin, fmt.Sprintf(domainsBuyCopy["spinWait"], domain))
		next, err := func() (domainPurchaseResp, error) {
			if err := o.wait(ctx, delay); err != nil {
				return domainPurchaseResp{}, err
			}
			return pollDomainTransfer(ctx, s, acct, id, o)
		}()
		stop()
		if err != nil {
			return err
		}
		p = next
	}
}

// pollDomainTransfer reads the transfer's status, trying again over a
// failure the console may get over (transportError, a 5xx, a 429) as
// domainTransferRetryFirst says. Any other refusal ends the wait at once.
func pollDomainTransfer(ctx context.Context, s *apiSession, acct apiAcct, id string, o domainTransferOptions) (domainPurchaseResp, error) {
	var failingSince time.Time
	backoff := domainTransferRetryFirst
	for {
		p, after, err := getDomainTransferStatus(ctx, s, acct, id)
		var transient *transientPollError
		if err == nil || !errors.As(err, &transient) || ctx.Err() != nil {
			return p, err
		}
		now := o.now()
		if failingSince.IsZero() {
			failingSince = now
		}
		left := domainTransferGiveUp - now.Sub(failingSince)
		// The console's Retry-After is a minimum; one longer than the wait
		// has left gives up now rather than ask early.
		delay := max(backoff, after.wait(now))
		if left <= 0 || delay > left {
			return p, fmt.Errorf(domainsTransferCopy["pollGaveUp"], transient.err)
		}
		backoff = min(backoff*2, domainTransferRetryMax)
		if err := o.wait(ctx, delay); err != nil {
			return p, err
		}
	}
}

// transientPollError is a status poll that failed in a way worth trying
// again: no answer, a 5xx or a 429.
type transientPollError struct{ err error }

func (e *transientPollError) Error() string { return e.err.Error() }
func (e *transientPollError) Unwrap() error { return e.err }

// retryAfter is a response's Retry-After: a delay in seconds, or an HTTP
// date (RFC 9110 section 10.2.3). The zero value says nothing.
type retryAfter struct {
	delay time.Duration
	at    time.Time
}

// parseRetryAfter reads a Retry-After header value; anything it cannot
// read says nothing.
func parseRetryAfter(v string) retryAfter {
	v = strings.TrimSpace(v)
	if v == "" {
		return retryAfter{}
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		if n <= 0 {
			return retryAfter{}
		}
		return retryAfter{delay: time.Duration(min(n, int64(1<<31))) * time.Second}
	}
	if at, err := http.ParseTime(v); err == nil {
		return retryAfter{at: at}
	}
	return retryAfter{}
}

// wait is how long from now the header asks to wait; 0 for none or a date
// already past.
func (r retryAfter) wait(now time.Time) time.Duration {
	if !r.at.IsZero() {
		return max(r.at.Sub(now), 0)
	}
	return r.delay
}

// getDomainTransferStatus is one status read: the reply, a 429's or 5xx's
// Retry-After, and an error that is a *transientPollError when the read
// may succeed later. A failure after the headers (a reset, a body cut
// short, a timeout reading it) is transient whatever the status, and keeps
// a 429's or 5xx's Retry-After; only a console that has moved (consoleMoved, a permanent redirect) is not.
func getDomainTransferStatus(ctx context.Context, s *apiSession, acct apiAcct, id string) (domainPurchaseResp, retryAfter, error) {
	var out domainPurchaseResp
	status, header, body, err := s.getJSONHeader(ctx, domainBuyAPIPath(acct, "/purchases/"+url.PathEscape(id)))
	if err != nil {
		if status == http.StatusMovedPermanently || status == http.StatusPermanentRedirect {
			return out, retryAfter{}, err
		}
		// A 429 or 5xx whose body was cut short still asked for its wait.
		var ra retryAfter
		if status == http.StatusTooManyRequests || status >= 500 {
			ra = parseRetryAfter(header.Get("Retry-After"))
		}
		return out, ra, &transientPollError{err}
	}
	switch {
	case status == http.StatusTooManyRequests || status >= 500:
		return out, parseRetryAfter(header.Get("Retry-After")), &transientPollError{apiErrorFromBody(status, body)}
	case status != http.StatusOK:
		return out, retryAfter{}, apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, retryAfter{}, fmt.Errorf(domainsBuyCopy["unreadablePurchase"], err)
	}
	return out, retryAfter{}, nil
}

// transferFailedError is a failed transfer's line: its reason in plain
// words, then what happened to the money as the card says it (the status
// reply's money), else the general line. A refund states what the console
// says it returned (tax included), else amount, the confirmed price, from a
// console that predates it.
func transferFailedError(p domainPurchaseResp, amount string) error {
	if p.Refund > 0 && p.Currency != "" {
		amount = plans.FormatMinor(p.Currency, p.Refund)
	}
	reason, ok := domainsTransferFailureReason[p.Reason]
	if !ok {
		reason = domainsTransferFailureReason[""]
	}
	switch p.Money {
	case "not_charged":
		return fmt.Errorf(domainsTransferCopy["failedNotCharged"], reason)
	case "refunded":
		return fmt.Errorf(domainsTransferCopy["failedRefunded"], reason, amount)
	case "refunded_outside":
		return fmt.Errorf(domainsTransferCopy["failedRefundedOutside"], reason, amount)
	}
	return fmt.Errorf(domainsTransferCopy["failed"], reason)
}

// redactTransferCode takes the transfer code out of err's text, in case
// anything on the way (a console's refusal, a decode error) repeated it.
func redactTransferCode(err error, code string) error {
	if err == nil || code == "" || !strings.Contains(err.Error(), code) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), code, domainsTransferCopy["redacted"]))
}

func (s *apiSession) postDomainTransferCheck(ctx context.Context, acct apiAcct, name, country string) (domainTransferQuoteResp, error) {
	var out domainTransferQuoteResp
	status, body, err := s.postJSON(ctx, domainBuyAPIPath(acct, "/transfers/check"), struct {
		Name    string `json:"name"`
		Country string `json:"country,omitempty"`
	}{name, country})
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		return out, apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf(domainsTransferCopy["unreadableCheck"], err)
	}
	return out, nil
}

// postDomainTransfer starts the transfer at the confirmed price. The code
// travels only in this body.
func (s *apiSession) postDomainTransfer(ctx context.Context, acct apiAcct, in domainTransferReq, confirmed domainQuoteResp) (domainPurchaseResp, error) {
	var out domainPurchaseResp
	in.Currency, in.Price = confirmed.Currency, confirmed.Price
	status, body, err := s.postJSON(ctx, domainBuyAPIPath(acct, "/transfers"), in)
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		return out, domainStartError(status, body)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf(domainsTransferCopy["unreadableStart"], err)
	}
	return out, nil
}

// domainStartError is a refused purchase or transfer start: a changed
// price to confirm, a contact to put right, or the console's words. A
// readable 4xx (the console's own refusal in its JSON) is a
// *domainStartRefusedError: nothing started.
func domainStartError(status int, body []byte) error {
	err := apiErrorFromBody(status, body)
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
		domainQuoteResp
	}
	if status == http.StatusConflict && json.Unmarshal(body, &refusal) == nil && refusal.Code == "price_changed" && refusal.Currency != "" && refusal.Price > 0 {
		return &domainPriceChangedError{err, refusal.domainQuoteResp}
	}
	if status == http.StatusUnprocessableEntity && json.Unmarshal(body, &refusal) == nil && refusal.Code == "contact" {
		return &domainContactError{err}
	}
	if status >= 400 && status < 500 && json.Unmarshal(body, &refusal) == nil && refusal.Error != "" {
		return &domainStartRefusedError{err}
	}
	return err
}

// domainStartRefusedError is a start the console refused in words, with a
// 4xx: definitely nothing started.
type domainStartRefusedError struct{ error }

func (e *domainStartRefusedError) Unwrap() error { return e.error }

// startDefinitelyRefused reports whether err is a start the console
// definitely refused before anything started: a readable 4xx, a contact
// refusal or a changed price. A transport error, a 5xx, a lost or
// unreadable answer is not: the start may have happened, and saved its
// contact itself.
func startDefinitelyRefused(err error) bool {
	var refused *domainStartRefusedError
	var contactErr *domainContactError
	var priceErr *domainPriceChangedError
	return errors.As(err, &refused) || errors.As(err, &contactErr) || errors.As(err, &priceErr)
}
