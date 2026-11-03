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
	var app, contactFile, country string
	var yes, noWait bool
	if buy {
		fs.StringVar(&app, "app", "", domainsBuyCopy["appFlag"])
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
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" || (buy && strings.TrimSpace(app) == "") {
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
		err = domainsBuy(ctx, sess, acct, strings.TrimSpace(pos[0]), strings.TrimSpace(app), domainBuyOptions{
			yes: yes, noWait: noWait, contactFile: contactFile,
			in: os.Stdin, out: stdout, terminal: isatty.IsTerminal(os.Stdin.Fd()),
			now: time.Now, wait: waitDomainBuy,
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
}

func domainsCheck(ctx context.Context, s *apiSession, acct apiAcct, name, country string, out io.Writer) error {
	q, err := s.postDomainCheck(ctx, acct, name, country)
	if err != nil {
		return err
	}
	printDomainQuote(out, q)
	return nil
}

type domainBuyOptions struct {
	yes, noWait, terminal bool
	contactFile           string
	in                    io.Reader
	out                   io.Writer
	now                   func() time.Time
	wait                  func(context.Context, time.Duration) error
}

func domainsBuy(ctx context.Context, s *apiSession, acct apiAcct, name, app string, o domainBuyOptions) error {
	var contact *registrar.Contact
	if o.contactFile != "" {
		var err error
		contact, err = readDomainContact(o.contactFile)
		if err != nil {
			return err
		}
	}
	country := ""
	if contact != nil {
		country = contact.Country
	}
	q, err := s.postDomainCheck(ctx, acct, name, country)
	if err != nil {
		return err
	}
	printDomainQuote(o.out, q)
	if !q.Available {
		return errors.New(domainsBuyCopy["unavailable"])
	}
	input := bufio.NewScanner(o.in)
	if !o.yes {
		if !o.terminal {
			return errors.New(domainsBuyCopy["confirmNonTTY"])
		}
		answer, err := domainBuyAnswer(input, o.out, domainsBuyCopy["confirm"])
		if err != nil {
			return err
		}
		if !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "yes") {
			fmt.Fprintln(o.out, domainsBuyCopy["cancelled"])
			return nil
		}
	}
	var p domainPurchaseResp
	contactRetried, priceRetried := false, false
	for {
		p, err = s.postDomainPurchase(ctx, acct, name, app, contact, q)
		var contactErr *domainContactError
		var priceErr *domainPriceChangedError
		if errors.As(err, &contactErr) && !contactRetried {
			if !o.terminal {
				return fmt.Errorf(domainsBuyCopy["contactNonTTY"], err)
			}
			contactRetried = true
			fmt.Fprintln(o.out, err)
			contact, err = promptDomainContact(input, o.out)
			if err != nil {
				return err
			}
			continue
		}
		if errors.As(err, &priceErr) {
			printDomainQuote(o.out, priceErr.Quote)
			if priceRetried {
				return err
			}
			priceRetried = true
			if o.yes {
				if q.Currency != priceErr.Quote.Currency || q.Price != priceErr.Quote.Price {
					return err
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
					return nil
				}
			}
			q = priceErr.Quote
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	fmt.Fprintf(o.out, domainsBuyCopy["purchaseID"], p.ID)
	if p.CheckoutURL != "" {
		fmt.Fprintf(o.out, domainsBuyCopy["checkout"], p.CheckoutURL)
	}
	return waitDomainPurchase(ctx, s, acct, p, o)
}

func readDomainContact(path string) (*registrar.Contact, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf(domainsBuyCopy["contactFile"], err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (16<<10)+1))
	if err != nil {
		return nil, fmt.Errorf(domainsBuyCopy["contactFile"], err)
	}
	if len(data) > 16<<10 {
		return nil, errors.New(domainsBuyCopy["contactSize"])
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	var contact *registrar.Contact
	if err := dec.Decode(&contact); err != nil {
		return nil, fmt.Errorf(domainsBuyCopy["contactFile"], err)
	}
	if contact == nil {
		return nil, errors.New(domainsBuyCopy["contactJSON"])
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New(domainsBuyCopy["contactJSON"])
	}
	return contact, nil
}

func domainBuyAnswer(input *bufio.Scanner, out io.Writer, prompt string) (string, error) {
	fmt.Fprint(out, prompt)
	if !input.Scan() {
		if err := input.Err(); err != nil {
			return "", err
		}
		return "", errors.New(domainsBuyCopy["inputEnded"])
	}
	return strings.TrimSpace(input.Text()), nil
}

func promptDomainContact(input *bufio.Scanner, out io.Writer) (*registrar.Contact, error) {
	fmt.Fprintln(out, domainsBuyCopy["contactPrompt"])
	c := new(registrar.Contact)
	for _, field := range []struct {
		key string
		dst *string
	}{
		{"firstName", &c.FirstName}, {"lastName", &c.LastName}, {"company", &c.Company},
		{"email", &c.Email}, {"phoneCountryCode", &c.PhoneCountryCode}, {"phone", &c.Phone},
		{"street", &c.Street}, {"houseNumber", &c.HouseNumber}, {"city", &c.City},
		{"state", &c.State}, {"postalCode", &c.PostalCode}, {"country", &c.Country},
	} {
		answer, err := domainBuyAnswer(input, out, domainsBuyCopy[field.key])
		if err != nil {
			return nil, err
		}
		*field.dst = answer
	}
	return c, nil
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
		if err := o.wait(ctx, delay); err != nil {
			return err
		}
		if !doneAt.IsZero() && o.now().Sub(doneAt) >= domainBuyLiveTimeout {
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
		if liveTimeout {
			fmt.Fprintln(o.out, domainsBuyCopy["background"])
			return nil
		}
		if err != nil {
			return err
		}
	}
}
