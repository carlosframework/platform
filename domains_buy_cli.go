package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registrar"
	"github.com/mattn/go-isatty"
)

const domainBuyPollInterval = 3 * time.Second
const domainBuyLiveTimeout = 10 * time.Minute

func runDomainsCheck(args []string) { runDomainBuyVerb(args, false) }
func runDomainsBuy(args []string)   { runDomainBuyVerb(args, true) }

func runDomainBuyVerb(args []string, buy bool) {
	verb, usage := "check", domainsCheckUsage
	if buy {
		verb, usage = "buy", domainsBuyUsage
	}
	fs := flag.NewFlagSet("domains "+verb, flag.ExitOnError)
	acctRaw := fs.String("account", "", domainsBuyCopy["accountFlag"])
	acctID := fs.String("account-id", "", domainsBuyCopy["accountIDFlag"])
	console := consoleOption(fs, domainsBuyCopy["consoleFlag"])
	var app, contactFile, contactID, country string
	var yes, noWait, notYet bool
	if buy {
		fs.StringVar(&app, "app", "", domainsBuyCopy["appFlag"])
		fs.BoolVar(&notYet, "not-yet", false, domainsAccountCopy["notYetFlag"])
		fs.StringVar(&contactID, "contact", "", domainsAccountCopy["contactFlag"])
		fs.StringVar(&contactFile, "contact-file", "", domainsBuyCopy["contactFileFlag"])
		fs.BoolVar(&yes, "yes", false, domainsBuyCopy["yesFlag"])
		fs.BoolVar(&noWait, "no-wait", false, domainsBuyCopy["noWaitFlag"])
	} else {
		fs.StringVar(&country, "country", "", domainsBuyCopy["countryFlag"])
	}
	fs.Usage = flagUsage(fs, usage)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		log.Fatal(err)
	}
	app, contactID = strings.TrimSpace(app), strings.TrimSpace(contactID)
	// An unpointed domain is never a silent default: exactly one of --app
	// and --not-yet, and at most one way to name the contact.
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" || (buy && (app == "") == !notYet) || (contactID != "" && contactFile != "") {
		log.Fatal(usage)
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "country" {
			if len(country) != 2 {
				log.Fatal(domainsBuyCopy["countryInvalid"])
			}
			country = strings.ToUpper(country)
			if len(country) != 2 || country[0] < 'A' || country[0] > 'Z' || country[1] < 'A' || country[1] > 'Z' {
				log.Fatal(domainsBuyCopy["countryInvalid"])
			}
		}
	})
	sess := requireAPISession(verb, *console)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctID)
	ctx := context.Background()
	if buy {
		err = domainsBuy(ctx, sess, acct, strings.TrimSpace(pos[0]), app, domainBuyOptions{
			yes: yes, noWait: noWait, notYet: notYet, contactFile: contactFile, contactID: contactID,
			in: os.Stdin, out: stdout, terminal: isatty.IsTerminal(os.Stdin.Fd()),
			now: time.Now, wait: waitDomainBuy, spin: stderrSpinner(),
		})
	} else {
		err = domainsCheck(ctx, sess, acct, strings.TrimSpace(pos[0]), country, stdout)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func printDomainQuote(out io.Writer, q domainQuoteResp) {
	availability := domainsBuyCopy["unavailable"]
	if q.Available {
		availability = domainsBuyCopy["available"]
	}
	fmt.Fprintf(out, domainsBuyCopy["quote"], q.Domain, availability, plans.FormatMinor(q.Currency, q.Price), strings.ToUpper(q.Currency))
	if q.PublicWhois {
		fmt.Fprintln(out, domainsBuyCopy["publicWhois"])
	}
}

func domainsCheck(ctx context.Context, s *apiSession, acct apiAcct, name, country string, out io.Writer) error {
	q, err := s.postDomainCheck(ctx, acct, name, country)
	if err != nil {
		return err
	}
	printDomainQuote(out, q)
	return nil
}

// domainPurchaseReq is a purchase's body: App, or NotYet with no app; at
// most one of Contact and ContactID (neither buys with the last used).
type domainPurchaseReq struct {
	Name      string             `json:"name"`
	App       string             `json:"app"`
	NotYet    bool               `json:"not_yet,omitempty"`
	Contact   *registrar.Contact `json:"contact,omitempty"`
	ContactID string             `json:"contact_id,omitempty"`
	Currency  string             `json:"currency"`
	Price     int64              `json:"price"`
	// PublicWhois confirms the printed notice; absent for an older console.
	PublicWhois bool `json:"public_whois,omitempty"`
}

type domainBuyOptions struct {
	yes, noWait, terminal bool
	notYet                bool   // buy for no app; app is ""
	contactFile           string // a new contact, from a file
	contactID             string // a saved contact; "" with no file is the last used
	name, app             string // set by domainsBuy for the waiting messages
	in                    io.Reader
	out                   io.Writer
	now                   func() time.Time
	wait                  func(context.Context, time.Duration) error
	// spin starts the busy line (stderrSpinner) and returns its stop; nil
	// draws none, as when stderr is not a terminal.
	spin func(label string) (stop func())
}

func domainsBuy(ctx context.Context, s *apiSession, acct apiAcct, name, app string, o domainBuyOptions) error {
	o.name, o.app = name, app
	var contact *registrar.Contact
	var saved *apiSavedContact
	var contacts apiSavedContacts
	if o.contactFile != "" {
		var err error
		contact, err = readContactFile(o.contactFile, buyContactFileErrors)
		if err != nil {
			return err
		}
	}
	stop := startSpin(o.spin, fmt.Sprintf(domainsBuyCopy["spinCheck"], name))
	q, err := func() (domainQuoteResp, error) {
		if contact == nil {
			var err error
			if saved, contacts, err = pickSavedContact(ctx, s, acct, o.contactID); err != nil {
				return domainQuoteResp{}, err
			}
		}
		country := ""
		switch {
		case contact != nil:
			country = contact.Country
		case saved != nil:
			country = saved.Contact.Country
		}
		return s.postDomainCheck(ctx, acct, name, country)
	}()
	stop()
	if err != nil {
		return err
	}
	printDomainQuote(o.out, q)
	if !q.Available {
		return errors.New(domainsBuyCopy["unavailable"])
	}
	input := bufio.NewScanner(o.in)
	if o.yes && saved != nil {
		fmt.Fprintf(o.out, domainsAccountCopy["contactUsed"], savedContactLabel(saved.Contact))
	}
	if !o.yes {
		if !o.terminal {
			return errors.New(domainsBuyCopy["confirmNonTTY"])
		}
		prompt := domainsBuyCopy["confirm"]
		if saved != nil {
			prompt = fmt.Sprintf(domainsAccountCopy["confirmContact"], savedContactLabel(saved.Contact))
		}
		answer, err := domainBuyAnswer(input, o.out, prompt)
		if err != nil {
			return err
		}
		if !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "yes") {
			fmt.Fprintln(o.out, domainsBuyCopy["cancelled"])
			return nil
		}
	}
	var p domainPurchaseResp
	contactRetried, priceRetried, typed := false, false, false
	// keep ends a purchase that did not start: details typed into the form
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
		req := domainPurchaseReq{Name: name, App: app, NotYet: o.notYet, Contact: contact}
		if contact == nil && saved != nil {
			req.ContactID = saved.ID
		}
		stop := startSpin(o.spin, domainsBuyCopy["spinStartBuy"])
		p, err = s.postDomainPurchase(ctx, acct, req, q)
		stop()
		var contactErr *domainContactError
		var priceErr *domainPriceChangedError
		if errors.As(err, &contactErr) && !contactRetried {
			if !o.terminal {
				return fmt.Errorf(domainsBuyCopy["contactNonTTY"], err)
			}
			contactRetried = true
			fmt.Fprintln(o.out, err)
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
		}
		if errors.As(err, &priceErr) {
			printDomainQuote(o.out, priceErr.Quote)
			if priceRetried {
				return keep(err)
			}
			priceRetried = true
			if o.yes {
				if q.Currency != priceErr.Quote.Currency || q.Price != priceErr.Quote.Price {
					return keep(err)
				}
			} else {
				if !o.terminal {
					return err
				}
				answer, askErr := domainBuyAnswer(input, o.out, domainsBuyCopy["confirmChanged"])
				if askErr != nil {
					return askErr
				}
				if !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "yes") {
					fmt.Fprintln(o.out, domainsBuyCopy["cancelled"])
					return keep(nil)
				}
			}
			q = priceErr.Quote
			continue
		}
		if err != nil {
			return keep(err)
		}
		break
	}
	fmt.Fprintf(o.out, domainsBuyCopy["purchaseID"], p.ID)
	if p.CheckoutURL != "" {
		fmt.Fprintf(o.out, domainsBuyCopy["checkout"], p.CheckoutURL)
	}
	return waitDomainPurchase(ctx, s, acct, p, o)
}

// contactFileErrors are the errors readContactFile words by the flag that
// named the file: buy's --contact-file, or contacts' --file.
type contactFileErrors struct{ read, json, size string }

var (
	buyContactFileErrors      = contactFileErrors{domainsBuyCopy["contactFile"], domainsBuyCopy["contactJSON"], domainsBuyCopy["contactSize"]}
	contactsContactFileErrors = contactFileErrors{domainsAccountCopy["fileRead"], domainsAccountCopy["fileJSON"], domainsAccountCopy["fileSize"]}
)

// readContactFile reads one contact JSON object from path.
func readContactFile(path string, words contactFileErrors) (*registrar.Contact, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf(words.read, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (16<<10)+1))
	if err != nil {
		return nil, fmt.Errorf(words.read, err)
	}
	if len(data) > 16<<10 {
		return nil, errors.New(words.size)
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	var contact *registrar.Contact
	if err := dec.Decode(&contact); err != nil {
		return nil, fmt.Errorf(words.read, err)
	}
	if contact == nil {
		return nil, errors.New(words.json)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New(words.json)
	}
	return contact, nil
}

func domainBuyAnswer(input *bufio.Scanner, out io.Writer, prompt string) (string, error) {
	pauseBusyLine()
	fmt.Fprint(out, prompt)
	if !input.Scan() {
		if err := input.Err(); err != nil {
			return "", err
		}
		return "", errors.New(domainsBuyCopy["inputEnded"])
	}
	return strings.TrimSpace(input.Text()), nil
}

func waitDomainBuy(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func waitDomainPurchase(ctx context.Context, s *apiSession, acct apiAcct, p domainPurchaseResp, o domainBuyOptions) error {
	id := p.ID
	seen, domainSeen := map[string]bool{}, map[string]bool{}
	var doneAt time.Time
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if p.State != "" && !seen[p.State] {
			fmt.Fprintf(o.out, domainsBuyCopy["purchaseState"], p.State)
			seen[p.State] = true
		}
		switch p.State {
		case "failed":
			if p.Reason == "" {
				return errors.New(domainsBuyCopy["failedNoReason"])
			}
			return fmt.Errorf(domainsBuyCopy["failed"], p.Reason)
		case "expired", "unpaid":
			return errors.New(domainsBuyCopy[p.State])
		case "done":
			// No app (Not yet, or the app went away): nothing will serve
			// it, so there is no domain state to wait for.
			if p.Pointed != nil && !*p.Pointed {
				printDomainUnpointed(o.out, p, o)
				return nil
			}
			if doneAt.IsZero() {
				doneAt = o.now()
			}
			if !domainSeen[p.DomainState] {
				fmt.Fprintf(o.out, domainsBuyCopy["domainState"], p.DomainState)
				domainSeen[p.DomainState] = true
			}
			if p.DomainState == "live" {
				return nil
			}
		}
		if o.noWait {
			return nil
		}
		delay := domainBuyPollInterval
		if !doneAt.IsZero() {
			remaining := domainBuyLiveTimeout - o.now().Sub(doneAt)
			if remaining <= 0 {
				fmt.Fprintln(o.out, domainsBuyCopy["background"])
				return nil
			}
			delay = min(delay, remaining)
		}
		if id == "" {
			return errors.New(domainsBuyCopy["missingID"])
		}
		stop := startSpin(o.spin, fmt.Sprintf(domainsBuyCopy["spinWait"], o.name))
		if err := o.wait(ctx, delay); err != nil {
			stop()
			return err
		}
		if !doneAt.IsZero() && o.now().Sub(doneAt) >= domainBuyLiveTimeout {
			stop()
			fmt.Fprintln(o.out, domainsBuyCopy["background"])
			return nil
		}
		pollCtx := ctx
		cancel := func() {}
		if !doneAt.IsZero() {
			pollCtx, cancel = context.WithTimeout(ctx, domainBuyLiveTimeout-o.now().Sub(doneAt))
		}
		var err error
		p, err = s.getDomainPurchase(pollCtx, acct, id)
		liveTimeout := errors.Is(pollCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
		cancel()
		stop()
		if liveTimeout {
			fmt.Fprintln(o.out, domainsBuyCopy["background"])
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// printDomainUnpointed is the end of a purchase that finished pointed at no
// app: bought with --not-yet, or its app went away first (app_gone).
func printDomainUnpointed(out io.Writer, p domainPurchaseResp, o domainBuyOptions) {
	domain := p.Domain
	if domain == "" {
		domain = o.name
	}
	if p.Reason == "app_gone" && o.app != "" {
		fmt.Fprintln(out, fmt.Sprintf(domainsAccountCopy["appGone"], o.app, domain, domain))
		return
	}
	fmt.Fprintln(out, fmt.Sprintf(domainsAccountCopy["notPointed"], domain, domain))
}
