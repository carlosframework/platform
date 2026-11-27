// The account-level `carlos domains` verbs (domain registration Plan 2a,
// spec §11): `list` without --app (every domain the account uses), `point`
// (a bought domain at an app) and `contacts` (the saved registrant
// contacts), over the console's account doors in
// internal/console/apidomainbuy.go and the per-app point door in
// internal/console/domainpoint.go. API mode only, as the rest of the family.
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
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/registrar"
)

// apiAccountDomain is one entry of GET /api/cli/accounts/{account}/domains.
type apiAccountDomain struct {
	Domain  string     `json:"domain"`
	Bought  bool       `json:"bought"`
	Expires *time.Time `json:"expires"`
	// DNSElsewhere: registered here with its DNS hosted elsewhere (moved in
	// by a transfer): nothing to point, its addresses are attached instead.
	// False from a console that predates it.
	DNSElsewhere bool `json:"dns_elsewhere"`
	Purchase     *struct {
		ID    string `json:"id"`
		State string `json:"state"`
		Kind  string `json:"kind"` // "transfer" for a move in; "" or "buy" otherwise
	} `json:"purchase"`
	Addresses []struct {
		Host    string `json:"host"`
		App     string `json:"app"`
		InTrash bool   `json:"in_trash"`
		State   string `json:"state"`
	} `json:"addresses"`
}

// apiSavedContact is one saved contact, as the contacts doors answer it.
type apiSavedContact struct {
	ID      string            `json:"id"`
	Contact registrar.Contact `json:"contact"`
}

func (s *apiSession) accountDomains(ctx context.Context, acct apiAcct) ([]apiAccountDomain, error) {
	status, body, err := s.getJSON(ctx, domainBuyAPIPath(acct, ""))
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, apiErrorFromBody(status, body)
	}
	var out struct {
		Domains []apiAccountDomain `json:"domains"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf(domainsAccountCopy["unreadableList"], err)
	}
	return out.Domains, nil
}

// noContactsDoorError is a contacts list answered 404: a console that
// predates the door, or a caller it does not admit. It reads as the
// console's own refusal.
type noContactsDoorError struct{ error }

func (e *noContactsDoorError) Unwrap() error { return e.error }

// apiSavedContacts is the contacts list door's answer: the saved contacts,
// most recently used first, and the account's own billing currency, ""
// while none is set (and from a console that predates the field).
type apiSavedContacts struct {
	Contacts        []apiSavedContact `json:"contacts"`
	BillingCurrency string            `json:"billing_currency"`
}

func (s *apiSession) domainContacts(ctx context.Context, acct apiAcct) (apiSavedContacts, error) {
	var out apiSavedContacts
	status, body, err := s.getJSON(ctx, domainBuyAPIPath(acct, "/contacts"))
	if err != nil {
		return out, err
	}
	if status == http.StatusNotFound {
		return out, &noContactsDoorError{apiErrorFromBody(status, body)}
	}
	if status != http.StatusOK {
		return out, apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return apiSavedContacts{}, fmt.Errorf(domainsAccountCopy["unreadableContacts"], err)
	}
	return out, nil
}

// writeDomainContact adds (id "") or edits a saved contact.
func (s *apiSession) writeDomainContact(ctx context.Context, acct apiAcct, id string, c *registrar.Contact) (apiSavedContact, error) {
	var out apiSavedContact
	var status int
	var body []byte
	var err error
	if id == "" {
		status, body, err = s.postJSON(ctx, domainBuyAPIPath(acct, "/contacts"), c)
	} else {
		status, body, err = s.putJSON(ctx, domainBuyAPIPath(acct, "/contacts/"+url.PathEscape(id)), c)
	}
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		return out, apiErrorFromBody(status, body)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf(domainsAccountCopy["unreadableContacts"], err)
	}
	return out, nil
}

func (s *apiSession) removeDomainContact(ctx context.Context, acct apiAcct, id string) error {
	status, body, err := s.deleteJSON(ctx, domainBuyAPIPath(acct, "/contacts/"+url.PathEscape(id)))
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	return nil
}

// pickSavedContact is the saved contact a buy registers to: id, or with
// id "" the most recently used (the door lists that one first), and the
// whole list (every saved contact and the billing currency) for the contact
// form's defaults. A nil contact is none saved, or a console without the
// door, where the purchase door picks for itself and asks for a contact
// when it has none (Plan 1).
func pickSavedContact(ctx context.Context, s *apiSession, acct apiAcct, id string) (*apiSavedContact, apiSavedContacts, error) {
	list, err := s.domainContacts(ctx, acct)
	var missing *noContactsDoorError
	if errors.As(err, &missing) && id == "" {
		return nil, apiSavedContacts{}, nil
	}
	if err != nil {
		return nil, apiSavedContacts{}, err
	}
	contacts := list.Contacts
	if id == "" {
		if len(contacts) == 0 {
			return nil, list, nil
		}
		return &contacts[0], list, nil
	}
	for i := range contacts {
		if contacts[i].ID == id {
			return &contacts[i], list, nil
		}
	}
	return nil, apiSavedContacts{}, fmt.Errorf(domainsAccountCopy["contactUnknown"], id)
}

// savedContactLabel names a contact in one line: its name, else its
// company, then its email address.
func savedContactLabel(c registrar.Contact) string {
	name := strings.TrimSpace(c.FirstName + " " + c.LastName)
	if name == "" {
		name = c.Company
	}
	if c.Email == "" {
		return name
	}
	return name + " (" + c.Email + ")"
}

// domainsAccountList prints the account's domains: one block per domain,
// its addresses indented beneath it.
func domainsAccountList(ctx context.Context, s *apiSession, acct apiAcct, out io.Writer) error {
	ds, err := s.accountDomains(ctx, acct)
	if err != nil {
		return err
	}
	if len(ds) == 0 {
		mutedf(out, "%s", domainsAccountCopy["noDomains"])
		return nil
	}
	for _, d := range ds {
		var about string
		switch {
		case d.Purchase != nil && d.Purchase.Kind == "transfer":
			about = fmt.Sprintf(domainsAccountCopy["moving"], d.Purchase.State)
		case d.Purchase != nil:
			about = fmt.Sprintf(domainsAccountCopy["buying"], d.Purchase.State)
		case d.Bought && d.Expires != nil:
			about = fmt.Sprintf(domainsAccountCopy["bought"], d.Expires.UTC().Format("2006-01-02"))
		case d.Bought:
			about = domainsAccountCopy["boughtNoDate"]
		default:
			about = domainsAccountCopy["elsewhere"]
		}
		fmt.Fprintf(out, "%s  %s\n", d.Domain, about)
		if len(d.Addresses) == 0 {
			switch {
			case d.Bought && d.Purchase == nil && d.DNSElsewhere:
				// Nothing to point: its DNS is elsewhere (domains point
				// refuses it), so its addresses are attached instead.
				fmt.Fprintf(out, "  %s\n", fmt.Sprintf(domainsAccountCopy["dnsElsewhere"], d.Domain))
			case d.Bought && d.Purchase == nil:
				fmt.Fprintf(out, "  %s\n", fmt.Sprintf(domainsAccountCopy["unpointed"], d.Domain))
			}
			continue
		}
		w := newTable(out)
		for _, a := range d.Addresses {
			app := a.App
			if a.InTrash {
				app = fmt.Sprintf(domainsAccountCopy["inTrash"], app)
			}
			fmt.Fprintf(w, "  %s\t%s\t%s\n", a.Host, app, a.State)
		}
		w.Flush()
	}
	return nil
}

func runDomainsPoint(args []string) error {
	fs := flag.NewFlagSet("domains point", flag.ContinueOnError)
	app := appFlag(fs, domainsAccountCopy["pointAppFlag"])
	consoleFlag := consoleOption(fs, domainsBuyCopy["consoleFlag"])
	acctRaw := fs.String("account", "", domainsBuyCopy["accountFlag"])
	acctIDRaw := fs.String("account-id", "", domainsBuyCopy["accountIDFlag"])
	fs.Usage = flagUsage(fs, domainsPointUsage)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return errors.New(domainsPointUsage)
	}
	sess := requireAPISession("point", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, strings.TrimSpace(*app), domainsPointUsage)
	if err := domainsPoint(context.Background(), sess, acct, app2, pos[0]); err != nil {
		return fmt.Errorf("domains point: %w", err)
	}
	return nil
}

// domainsPoint points a domain bought here at app through the console's
// point door, then prints each address's state as `domains attach` does.
// A pending answer (an attach waiting for its proof) says the domain is
// not live yet, never that it points at the app.
func domainsPoint(ctx context.Context, s *apiSession, acct apiAcct, app, domain string) error {
	domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	status, body, err := s.postJSON(ctx, apiPath(acct, app, "/domains/point"), map[string]string{"domain": domain})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return apiErrorFromBody(status, body)
	}
	var res struct {
		Pending bool `json:"pending"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return fmt.Errorf(domainsAccountCopy["unreadablePoint"], err)
	}
	if res.Pending {
		warnf(stdout, domainsAccountCopy["pointWaiting"], domain, app)
	} else {
		fmt.Fprintln(stdout, fmt.Sprintf(domainsAccountCopy["pointed"], domain, app))
	}
	// The states are a courtesy: the point happened. A failed read, as
	// with attach's DNS line, prints nothing rather than a guess.
	recs, err := s.domainList(ctx, acct, app)
	if err != nil {
		return nil
	}
	for _, host := range []string{domain, "www." + domain} {
		for _, r := range recs {
			if r.Host != host {
				continue
			}
			state := r.State
			if state == "" {
				state = r.Status
			}
			if r.Detail != "" {
				fmt.Fprintf(stdout, domainsAccountCopy["hostStateDetail"], host, state, r.Detail)
			} else {
				fmt.Fprintf(stdout, domainsAccountCopy["hostState"], host, state)
			}
			printDomainRecords(r.Records)
		}
	}
	return nil
}

// domainsContactsCommand is `carlos domains contacts`: list (the default,
// bare, with flags first, or for an unknown word, which list refuses with
// the usage), add, edit and remove. Errors end at domains's OnError.
func domainsContactsCommand() *clireg.Node {
	const cust = clireg.Customer
	verb := func(name string) *clireg.Node {
		return &clireg.Node{Name: name, Audience: cust, Run: clireg.RawArgsErr(func(args []string) error {
			return runDomainsContacts(name, args)
		})}
	}
	return &clireg.Node{
		Name:      "contacts",
		Audience:  cust,
		Children:  []*clireg.Node{verb("list"), verb("add"), verb("edit"), verb("remove")},
		Default:   "list",
		DefaultOn: clireg.OnAbsent | clireg.OnFlag | clireg.OnWord,
	}
}

func runDomainsContacts(verb string, args []string) error {
	fs := flag.NewFlagSet("domains contacts "+verb, flag.ContinueOnError)
	var file string
	if verb == "add" || verb == "edit" {
		fs.StringVar(&file, "file", "", domainsAccountCopy["fileFlag"])
	}
	consoleFlag := consoleOption(fs, domainsBuyCopy["consoleFlag"])
	acctRaw := fs.String("account", "", domainsBuyCopy["accountFlag"])
	acctIDRaw := fs.String("account-id", "", domainsBuyCopy["accountIDFlag"])
	fs.Usage = flagUsage(fs, domainsContactsUsage)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	wantIDs := 0
	if verb == "edit" || verb == "remove" {
		wantIDs = 1
	}
	if len(pos) != wantIDs || (wantIDs == 1 && strings.TrimSpace(pos[0]) == "") || ((verb == "add" || verb == "edit") && file == "") {
		return errors.New(domainsContactsUsage)
	}
	sess := requireAPISession("contacts", *consoleFlag)
	printUsing(stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	ctx := context.Background()
	switch verb {
	case "list":
		err = domainsContactsList(ctx, sess, acct, stdout)
	case "add":
		err = domainsContactsAdd(ctx, sess, acct, file, stdout)
	case "edit":
		err = domainsContactsEdit(ctx, sess, acct, strings.TrimSpace(pos[0]), file, stdout)
	case "remove":
		err = domainsContactsRemove(ctx, sess, acct, strings.TrimSpace(pos[0]), stdout)
	}
	if err != nil {
		return fmt.Errorf("domains contacts %s: %w", verb, err)
	}
	return nil
}

func domainsContactsList(ctx context.Context, s *apiSession, acct apiAcct, out io.Writer) error {
	list, err := s.domainContacts(ctx, acct)
	if err != nil {
		return err
	}
	contacts := list.Contacts
	if len(contacts) == 0 {
		mutedf(out, "%s", domainsAccountCopy["noContacts"])
		return nil
	}
	w := newTable(out)
	fmt.Fprintln(w, domainsAccountCopy["contactsHeader"])
	for _, c := range contacts {
		name := strings.TrimSpace(c.Contact.FirstName + " " + c.Contact.LastName)
		if name == "" {
			name = c.Contact.Company
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", c.ID, name, c.Contact.Email, c.Contact.Country)
	}
	return w.Flush()
}

func domainsContactsAdd(ctx context.Context, s *apiSession, acct apiAcct, file string, out io.Writer) error {
	c, err := readContactFile(file, contactsContactFileErrors)
	if err != nil {
		return err
	}
	sc, err := s.writeDomainContact(ctx, acct, "", c)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, domainsAccountCopy["contactAdded"], sc.ID)
	return nil
}

func domainsContactsEdit(ctx context.Context, s *apiSession, acct apiAcct, id, file string, out io.Writer) error {
	c, err := readContactFile(file, contactsContactFileErrors)
	if err != nil {
		return err
	}
	if _, err := s.writeDomainContact(ctx, acct, id, c); err != nil {
		return err
	}
	fmt.Fprintf(out, domainsAccountCopy["contactSaved"], id)
	return nil
}

func domainsContactsRemove(ctx context.Context, s *apiSession, acct apiAcct, id string, out io.Writer) error {
	if err := s.removeDomainContact(ctx, acct, id); err != nil {
		return err
	}
	fmt.Fprintf(out, domainsAccountCopy["contactRemoved"], id)
	return nil
}
