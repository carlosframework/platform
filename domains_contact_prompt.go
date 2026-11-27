package main

// The contact form `carlos domains buy` and `carlos domains transfer` ask
// when the console wants a contact (cli-contact-prompts, Paul 2026-11-27).
// Each answer is checked as it is typed and asked again with a reason when
// it is wrong, so one bad field never costs the rest. Known values are
// offered as defaults: a saved contact picked first, else the contact file
// the console refused, else the signed-in address and a country inferred
// from the account's billing currency, when one is set. Details typed here and not used by a started
// purchase are offered for saving (offerSaveContact).

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/registrar"
)

// contactKnown is what the form can offer as defaults.
type contactKnown struct {
	saved   []apiSavedContact  // the account's saved contacts, most recent first
	prefill *registrar.Contact // a contact already given (a refused --contact-file)
	email   string             // the signed-in address, when it is one
	// billingCurrency is the account's own billing currency, for a
	// last-resort country: "" when none is set. Never the quote's currency,
	// which for such an account is only the price book's default.
	billingCurrency string
}

// keepsTrunkZero are the calling codes whose numbers keep their leading 0
// after the code: Italy's (+39 06 ...).
var keepsTrunkZero = map[string]bool{"39": true}

// currencyCountry is the one country an account's billing currency names,
// the last source of a default country. The euro names many, so none.
var currencyCountry = map[string]string{"gbp": "GB", "usd": "US"}

// serverValidContact passes registrar.Contact.Validate, the rule the
// console applies to every contact. A field is required when blanking it
// here fails that rule (contactFieldRequired): the CLI asks for what the
// server asks for and invents nothing.
var serverValidContact = registrar.Contact{FirstName: "A", LastName: "B", Email: "a@example.com",
	PhoneCountryCode: "1", Phone: "5550100", Street: "S", City: "C", PostalCode: "P", Country: "US"}

func contactFieldRequired(set func(*registrar.Contact, string)) bool {
	c := serverValidContact
	set(&c, "")
	return c.Validate() != nil
}

// contactField is one question of the form: its label, the default it
// shows for a known contact, and apply, which checks an answer and writes
// it, or says why it is wrong.
type contactField struct {
	key   string
	shown func(registrar.Contact) string
	apply func(c *registrar.Contact, answer string) error
}

func plainContactField(key string, get func(*registrar.Contact) *string) contactField {
	return contactField{key: key,
		shown: func(c registrar.Contact) string { return *get(&c) },
		apply: func(c *registrar.Contact, answer string) error {
			answer = strings.TrimSpace(answer)
			if answer == "" && contactFieldRequired(func(c *registrar.Contact, v string) { *get(c) = v }) {
				return fmt.Errorf(domainsBuyCopy["contactRequired"], strings.ToLower(domainsBuyCopy[key]))
			}
			*get(c) = answer
			return nil
		}}
}

// contactFields is the form in order: the country comes before the phone,
// so a number typed without its calling code takes the country's.
var contactFields = []contactField{
	plainContactField("firstName", func(c *registrar.Contact) *string { return &c.FirstName }),
	plainContactField("lastName", func(c *registrar.Contact) *string { return &c.LastName }),
	plainContactField("company", func(c *registrar.Contact) *string { return &c.Company }),
	{key: "email", shown: func(c registrar.Contact) string { return c.Email }, apply: applyContactEmail},
	plainContactField("street", func(c *registrar.Contact) *string { return &c.Street }),
	plainContactField("houseNumber", func(c *registrar.Contact) *string { return &c.HouseNumber }),
	plainContactField("city", func(c *registrar.Contact) *string { return &c.City }),
	plainContactField("state", func(c *registrar.Contact) *string { return &c.State }),
	plainContactField("postalCode", func(c *registrar.Contact) *string { return &c.PostalCode }),
	{key: "country", shown: func(c registrar.Contact) string { return c.Country }, apply: applyContactCountry},
	{key: "phone", shown: shownContactPhone, apply: applyContactPhone},
}

func applyContactEmail(c *registrar.Contact, answer string) error {
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return fmt.Errorf(domainsBuyCopy["contactRequired"], strings.ToLower(domainsBuyCopy["email"]))
	}
	if !looksLikeEmail(answer) {
		return errors.New(domainsBuyCopy["contactEmailInvalid"])
	}
	c.Email = answer
	return nil
}

// looksLikeEmail is a shape check, not a delivery check, kept loose enough
// to take what the server takes: split at the last @, a local part that is
// not empty (a quoted one, "a b" or "a@b", may hold spaces and @), and a
// dotted domain with no spaces. No control characters anywhere.
func looksLikeEmail(s string) bool {
	if len(s) > 254 || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return false
	}
	at := strings.LastIndexByte(s, '@')
	if at < 0 {
		return false
	}
	local, domain := s[:at], s[at+1:]
	quoted := len(local) >= 2 && local[0] == '"' && local[len(local)-1] == '"'
	if local == "" || (!quoted && strings.ContainsAny(local, " @")) {
		return false
	}
	dot := strings.LastIndexByte(domain, '.')
	return dot > 0 && dot < len(domain)-1 && !strings.Contains(domain, " ") && !strings.Contains(domain, "..") && domain[0] != '.'
}

func applyContactCountry(c *registrar.Contact, answer string) error {
	answer = strings.ToUpper(strings.TrimSpace(answer))
	if answer == "" {
		return fmt.Errorf(domainsBuyCopy["contactRequired"], strings.ToLower(domainsBuyCopy["country"]))
	}
	if len(answer) != 2 || answer[0] < 'A' || answer[0] > 'Z' || answer[1] < 'A' || answer[1] > 'Z' {
		return errors.New(domainsBuyCopy["contactCountryInvalid"])
	}
	c.Country = answer
	return nil
}

func shownContactPhone(c registrar.Contact) string {
	if c.PhoneCountryCode == "" || c.Phone == "" {
		return ""
	}
	return "+" + c.PhoneCountryCode + " " + c.Phone
}

func applyContactPhone(c *registrar.Contact, answer string) error {
	code, number, err := parseContactPhone(answer, c.Country)
	if err != nil {
		return err
	}
	c.PhoneCountryCode, c.Phone = code, number
	return nil
}

// parseContactPhone splits one phone answer into the calling code and the
// number the registrar takes, digits only. Spaces, dashes, dots and
// brackets may separate the digits, anywhere. With + (or 00) the calling
// code is the assigned one the digits start with (callingCodeOf), however
// they are spaced; an unassigned one is refused. Without, the code is
// country's. The trunk 0 after the code (087 in Ireland, +353 (0)87) is
// dropped, except where the number keeps it (keepsTrunkZero). The whole
// number, code included, must be 7 to 15 digits: E.164 allows 15, and the
// smallest plans (Saint Helena, Niue) have 7.
func parseContactPhone(answer, country string) (code, number string, err error) {
	s := strings.TrimSpace(answer)
	if s == "" {
		return "", "", errors.New(domainsBuyCopy["contactPhoneRequired"])
	}
	international := false
	switch {
	case strings.HasPrefix(s, "+"):
		international, s = true, s[1:]
	case strings.HasPrefix(s, "00"):
		international, s = true, s[2:]
	}
	var digits strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits.WriteRune(r)
		case r == ' ' || r == '-' || r == '.' || r == '(' || r == ')':
		default:
			return "", "", errors.New(domainsBuyCopy["contactPhoneChars"])
		}
	}
	all := digits.String()
	if international {
		if all == "" {
			return "", "", errors.New(domainsBuyCopy["contactPhoneNumber"])
		}
		if code = callingCodeOf(all); code == "" {
			return "", "", errors.New(domainsBuyCopy["contactPhoneCode"])
		}
		number = all[len(code):]
	} else {
		if code = callingCodes[strings.ToUpper(country)]; code == "" {
			return "", "", errors.New(domainsBuyCopy["contactPhoneCode"])
		}
		number = all
	}
	if !keepsTrunkZero[code] {
		number = strings.TrimLeft(number, "0")
	}
	if number == "" {
		return "", "", errors.New(domainsBuyCopy["contactPhoneNumber"])
	}
	if n := len(code) + len(number); n < 7 || n > 15 {
		return "", "", errors.New(domainsBuyCopy["contactPhoneLength"])
	}
	return code, number, nil
}

// promptDomainContact asks for a contact. typed is false when a saved
// contact was picked and used as it is; true when the details went through
// the form, and so are not saved anywhere until a purchase starts.
//
// The defaults are merged field by field (mergeContactDefaults), first
// known wins. A refused contact file is filled in only from the account
// (the signed-in address, then the country the billing currency names),
// never from a saved contact: that is someone else's details. Without a
// file, the first question picks a saved contact (Enter is the most
// recent), filled in from the account the same way; a new contact has
// only the account's two.
func promptDomainContact(input *bufio.Scanner, out io.Writer, known contactKnown) (c *registrar.Contact, typed bool, err error) {
	account := registrar.Contact{Email: known.email, Country: currencyCountry[strings.ToLower(known.billingCurrency)]}
	var prefill registrar.Contact
	switch {
	case known.prefill != nil:
		prefill = mergeContactDefaults(*known.prefill, account)
	case len(known.saved) > 0:
		picked, err := pickContactPrompt(input, out, known.saved)
		if err != nil {
			return nil, false, err
		}
		if picked == nil {
			prefill = account
			break
		}
		// A saved contact every check passes is used as it is; one that
		// fails some walks the form with its values as defaults.
		if ok, valid := checkedContact(*picked); ok {
			return &valid, false, nil
		}
		prefill = mergeContactDefaults(*picked, account)
	default:
		prefill = account
	}
	fmt.Fprintln(out, domainsBuyCopy["contactPrompt"])
	c = new(registrar.Contact)
	for _, f := range contactFields {
		def := f.shown(prefill)
		for {
			prompt := fmt.Sprintf(domainsBuyCopy["contactField"], domainsBuyCopy[f.key])
			if def != "" {
				prompt = fmt.Sprintf(domainsBuyCopy["contactFieldDefault"], domainsBuyCopy[f.key], def)
			}
			answer, err := domainBuyAnswer(input, out, prompt)
			if err != nil {
				return nil, true, err
			}
			if answer == "" {
				answer = def
			}
			if err := f.apply(c, answer); err != nil {
				fmt.Fprintln(out, err)
				continue
			}
			break
		}
	}
	return c, true, nil
}

// mergeContactDefaults is each field's first non-blank value across
// sources, in order. The phone's code and number travel as a pair, from
// the first source that has both.
func mergeContactDefaults(sources ...registrar.Contact) registrar.Contact {
	var out registrar.Contact
	first := func(get func(*registrar.Contact) *string) {
		for i := range sources {
			if v := strings.TrimSpace(*get(&sources[i])); v != "" {
				*get(&out) = v
				return
			}
		}
	}
	for _, get := range []func(*registrar.Contact) *string{
		func(c *registrar.Contact) *string { return &c.FirstName }, func(c *registrar.Contact) *string { return &c.LastName },
		func(c *registrar.Contact) *string { return &c.Company }, func(c *registrar.Contact) *string { return &c.Email },
		func(c *registrar.Contact) *string { return &c.Street }, func(c *registrar.Contact) *string { return &c.HouseNumber },
		func(c *registrar.Contact) *string { return &c.City }, func(c *registrar.Contact) *string { return &c.State },
		func(c *registrar.Contact) *string { return &c.PostalCode }, func(c *registrar.Contact) *string { return &c.Country },
	} {
		first(get)
	}
	for _, src := range sources {
		if src.PhoneCountryCode != "" && src.Phone != "" {
			out.PhoneCountryCode, out.Phone = src.PhoneCountryCode, src.Phone
			break
		}
	}
	return out
}

// checkedContact runs every field's check over a known contact, as if each
// default were accepted.
func checkedContact(known registrar.Contact) (bool, registrar.Contact) {
	var c registrar.Contact
	for _, f := range contactFields {
		if f.apply(&c, f.shown(known)) != nil {
			return false, registrar.Contact{}
		}
	}
	return true, c
}

// pickContactPrompt lists the saved contacts and asks which; Enter is the
// first, the most recently used. nil is a new contact.
func pickContactPrompt(input *bufio.Scanner, out io.Writer, saved []apiSavedContact) (*registrar.Contact, error) {
	fmt.Fprintln(out, domainsBuyCopy["contactPickHeader"])
	for i, sc := range saved {
		fmt.Fprintf(out, domainsBuyCopy["contactPickLine"], i+1, savedContactLabel(sc.Contact))
	}
	for {
		answer, err := domainBuyAnswer(input, out, domainsBuyCopy["contactPickPrompt"])
		if err != nil {
			return nil, err
		}
		if answer == "" {
			answer = "1"
		}
		if strings.EqualFold(answer, "n") || strings.EqualFold(answer, "new") {
			return nil, nil
		}
		if n, err := strconv.Atoi(answer); err == nil && n >= 1 && n <= len(saved) {
			c := saved[n-1].Contact
			return &c, nil
		}
		fmt.Fprintln(out, fmt.Sprintf(domainsBuyCopy["contactPickInvalid"], len(saved)))
	}
}

// sessionEmail is the signed-in address as a default for Email: "" for a
// service credential or anything that is not an address.
func sessionEmail(s *apiSession) string {
	if s == nil || !looksLikeEmail(s.address) {
		return ""
	}
	return s.address
}

// offerSaveContact keeps details typed into the form when no purchase or
// transfer started with them (a start saves its contact itself): it offers
// to save them as a contact, so the next run can name it with --contact.
// When saving fails, the details are printed as a contact file instead, so
// they are never lost without a word. Input that has ended asks nothing.
func offerSaveContact(ctx context.Context, s *apiSession, acct apiAcct, input *bufio.Scanner, out io.Writer, c *registrar.Contact, spin func(string) func()) {
	answer, err := domainBuyAnswer(input, out, domainsBuyCopy["contactSaveOffer"])
	if err != nil {
		fmt.Fprintln(out)
		return
	}
	if answer != "" && !strings.EqualFold(answer, "y") && !strings.EqualFold(answer, "yes") {
		return
	}
	stop := startSpin(spin, domainsBuyCopy["spinSaveContact"])
	sc, err := s.writeDomainContact(ctx, acct, "", c)
	stop()
	if err != nil {
		fmt.Fprintf(out, domainsBuyCopy["contactSaveFailed"], err)
		data, _ := json.MarshalIndent(c, "", "  ")
		fmt.Fprintln(out, string(data))
		return
	}
	fmt.Fprintf(out, domainsBuyCopy["contactSavedAs"], sc.ID, sc.ID)
}
