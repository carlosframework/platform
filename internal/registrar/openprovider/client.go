package openprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/registrar"
	"golang.org/x/text/currency"
)

type Config struct {
	BaseURL, Username, Password string
	HTTP                        *http.Client
}

type Client struct {
	baseURL, endpoint, username, password string
	http                                  *http.Client
	mu                                    sync.Mutex
	token                                 string
}

var _ registrar.Registrar = (*Client)(nil)

func New(cfg Config) (*Client, error) {
	for _, f := range []struct{ name, value string }{{"BaseURL", cfg.BaseURL}, {"Username", cfg.Username}, {"Password", cfg.Password}} {
		if strings.TrimSpace(f.value) == "" {
			return nil, fmt.Errorf("openprovider: %s is required", f.name)
		}
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("openprovider: invalid BaseURL")
	}
	endpoint := strings.TrimRight(cfg.BaseURL, "/")
	if !strings.HasSuffix(endpoint, "/v1") {
		endpoint += "/v1"
	}
	hc := http.Client{Timeout: 30 * time.Second}
	if cfg.HTTP != nil {
		hc = *cfg.HTTP
	}
	// A redirect could resend a purchase or send credentials to another endpoint.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{baseURL: cfg.BaseURL, endpoint: endpoint, username: cfg.Username, password: cfg.Password, http: &hc}, nil
}

func (c *Client) String() string   { return "openprovider(" + c.baseURL + ")" }
func (c *Client) GoString() string { return c.String() }

type domainName struct {
	Name      string `json:"name"`
	Extension string `json:"extension"`
}

func splitDomain(domain string) (domainName, error) {
	name, extension, ok := strings.Cut(domain, ".")
	if !ok || name == "" || extension == "" || strings.ContainsAny(domain, " /?#\t\r\n") {
		return domainName{}, fmt.Errorf("%w: invalid domain", registrar.ErrRefused)
	}
	return domainName{Name: name, Extension: extension}, nil
}

func (c *Client) Check(ctx context.Context, domain string) (registrar.Availability, error) {
	result := registrar.Availability{Domain: domain}
	d, err := splitDomain(domain)
	if err != nil {
		return result, err
	}
	request := struct {
		Domains   []domainName `json:"domains"`
		WithPrice bool         `json:"with_price"`
	}{[]domainName{d}, true}
	var response struct {
		Results []struct {
			Domain  string `json:"domain"`
			Status  string `json:"status"`
			Premium bool   `json:"is_premium"`
			Price   struct {
				Reseller struct {
					Currency string      `json:"currency"`
					Price    json.Number `json:"price"`
				} `json:"reseller"`
			} `json:"price"`
		} `json:"results"`
	}
	if err := c.call(ctx, http.MethodPost, "/domains/check", request, &response); err != nil {
		return result, err
	}
	if len(response.Results) != 1 || response.Results[0].Domain != domain || response.Results[0].Status == "" {
		return result, errors.New("openprovider: invalid availability response")
	}
	r := response.Results[0]
	result.Available, result.Premium = r.Status == "free", r.Premium
	// Unavailable names can lack prices. An available name must have a usable cost.
	if !result.Available && r.Price.Reseller.Price == "" {
		return result, nil
	}
	result.Cost, err = money(r.Price.Reseller.Currency, r.Price.Reseller.Price)
	return result, err
}

type contactName struct {
	First string `json:"first_name"`
	Last  string `json:"last_name"`
}

type contactFields struct {
	Email   string `json:"email"`
	Address struct {
		Street  string `json:"street"`
		Number  string `json:"number,omitempty"`
		City    string `json:"city"`
		State   string `json:"state,omitempty"`
		Zipcode string `json:"zipcode"`
		Country string `json:"country"`
	} `json:"address"`
	Phone struct {
		CountryCode string `json:"country_code"`
		AreaCode    string `json:"area_code"`
		Subscriber  string `json:"subscriber_number"`
	} `json:"phone"`
}

func (c *Client) EnsureContact(ctx context.Context, handle string, in registrar.Contact) (string, error) {
	if err := in.Validate(); err != nil {
		return "", fmt.Errorf("%w: %v", registrar.ErrRefused, err)
	}
	identity := contactName{First: in.FirstName, Last: in.LastName}
	if handle != "" {
		var previous struct {
			Name    *contactName `json:"name"`
			Company string       `json:"company_name"`
		}
		if err := c.call(ctx, http.MethodGet, "/customers/"+url.PathEscape(handle), nil, &previous); err != nil {
			return "", err
		}
		if previous.Name == nil || previous.Name.First == "" || previous.Name.Last == "" {
			return "", errors.New("openprovider: missing customer identity")
		}
		if *previous.Name != identity || previous.Company != in.Company {
			handle = ""
		}
	}
	var fields contactFields
	fields.Email = in.Email
	fields.Address.Street, fields.Address.Number = streetNumber(in.Street, in.HouseNumber)
	fields.Address.City, fields.Address.State, fields.Address.Zipcode, fields.Address.Country = in.City, in.State, in.PostalCode, in.Country
	// The split preserves the national number. Short numbers go to the provider
	// with an empty area code so its validation can refuse them before payment.
	split := max(0, min(3, len(in.Phone)-4))
	fields.Phone.CountryCode = "+" + in.PhoneCountryCode
	fields.Phone.AreaCode, fields.Phone.Subscriber = in.Phone[:split], in.Phone[split:]
	if handle != "" {
		var response struct {
			Success bool `json:"success"`
		}
		if err := c.call(ctx, http.MethodPut, "/customers/"+url.PathEscape(handle), fields, &response); err != nil {
			return "", err
		}
		if !response.Success {
			return "", fmt.Errorf("%w: customer update unsuccessful", registrar.ErrRefused)
		}
		return handle, nil
	}
	request := struct {
		contactFields
		Name    contactName `json:"name"`
		Company string      `json:"company_name,omitempty"`
	}{fields, identity, in.Company}
	var response struct {
		Handle string `json:"handle"`
	}
	if err := c.call(ctx, http.MethodPost, "/customers", request, &response); err != nil {
		return "", err
	}
	if response.Handle == "" {
		return "", errors.New("openprovider: missing customer handle")
	}
	return response.Handle, nil
}

func streetNumber(street, number string) (string, string) {
	if number != "" {
		return street, number
	}
	words := strings.Fields(street)
	numeric := func(s string) bool {
		if s == "" {
			return false
		}
		for _, ch := range s {
			if ch < '0' || ch > '9' {
				return false
			}
		}
		return true
	}
	if len(words) > 1 {
		if numeric(words[0]) {
			return strings.Join(words[1:], " "), words[0]
		}
		if numeric(words[len(words)-1]) {
			return strings.Join(words[:len(words)-1], " "), words[len(words)-1]
		}
	}
	return street, ""
}

type nameserver struct {
	Name string `json:"name"`
}

type domainRecord struct {
	ID          int64        `json:"id"`
	Domain      domainName   `json:"domain"`
	Status      string       `json:"status"`
	Expires     string       `json:"expiration_date"`
	Created     string       `json:"creation_date"`
	Nameservers []nameserver `json:"name_servers"`
	Deleted     bool         `json:"is_deleted"`
}

func (c *Client) Register(ctx context.Context, in registrar.Registration) (registrar.Registered, error) {
	d, err := splitDomain(in.Domain)
	if err != nil {
		return registrar.Registered{}, err
	}
	if in.Years < 1 || in.OwnerHandle == "" || len(in.Nameservers) == 0 {
		return registrar.Registered{}, fmt.Errorf("%w: incomplete registration", registrar.ErrRefused)
	}
	request := struct {
		Domain      domainName   `json:"domain"`
		Period      int          `json:"period"`
		Autorenew   string       `json:"autorenew"`
		Owner       string       `json:"owner_handle"`
		Admin       string       `json:"admin_handle"`
		Tech        string       `json:"tech_handle"`
		Billing     string       `json:"billing_handle"`
		Nameservers []nameserver `json:"name_servers"`
		Private     bool         `json:"is_private_whois_enabled"`
	}{Domain: d, Period: in.Years, Autorenew: "off", Owner: in.OwnerHandle, Admin: in.OwnerHandle, Tech: in.OwnerHandle, Billing: in.OwnerHandle, Private: !in.PublicWhois}
	for _, name := range in.Nameservers {
		request.Nameservers = append(request.Nameservers, nameserver{Name: name})
	}
	// Openprovider has no registration idempotency key; in.Key is deliberately
	// unused. After an indeterminate outcome the caller must reconcile by Lookup.
	var response domainRecord
	err = c.call(ctx, http.MethodPost, "/domains", request, &response)
	if err != nil {
		return registrar.Registered{}, err
	}
	response.Domain = d
	response.Nameservers = request.Nameservers
	return response.registered()
}

func (c *Client) Lookup(ctx context.Context, domain string) (registrar.Registered, bool, error) {
	record, found, err := c.listDomain(ctx, domain)
	if err != nil || !found {
		return registrar.Registered{}, false, err
	}
	result, err := record.registered()
	return result, err == nil, err
}

// listDomain finds the domain in our account, in any status. found is false
// when the account has no such domain or only a deleted one.
func (c *Client) listDomain(ctx context.Context, domain string) (domainRecord, bool, error) {
	records, total, err := c.listDomainRecords(ctx, domain)
	if err != nil {
		return domainRecord{}, false, err
	}
	if len(records) == 0 && total == 0 {
		return domainRecord{}, false, nil
	}
	if len(records) != 1 {
		return domainRecord{}, false, errors.New("openprovider: unexpected domain results")
	}
	if records[0].Deleted {
		return domainRecord{}, false, nil
	}
	return records[0], true, nil
}

// listDomainRecords is the records one answer holds for domain, deleted
// ones included, and the total the answer claims. A record for another
// name is an error.
func (c *Client) listDomainRecords(ctx context.Context, domain string) ([]domainRecord, int, error) {
	var response struct {
		Results *[]domainRecord `json:"results"`
		Total   int             `json:"total"`
	}
	if err := c.call(ctx, http.MethodGet, "/domains?full_name="+url.QueryEscape(domain), nil, &response); err != nil {
		return nil, 0, err
	}
	if response.Results == nil {
		return nil, 0, errors.New("openprovider: missing domain results")
	}
	records := *response.Results
	for _, r := range records {
		if r.Domain.Name+"."+r.Domain.Extension != domain {
			return nil, 0, errors.New("openprovider: unexpected domain results")
		}
	}
	return records, response.Total, nil
}

// created is the record's creation_date, read as UTC (the reference gives
// no zone); zero when absent or unreadable.
func (r domainRecord) created() time.Time {
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, r.Created); err == nil {
			return parsed.UTC()
		}
	}
	return time.Time{}
}

func (r domainRecord) ref() string {
	if r.ID <= 0 {
		return ""
	}
	return strconv.FormatInt(r.ID, 10)
}

func (r domainRecord) registered() (registrar.Registered, error) {
	// A queued registration is not proof of ownership. Keep the purchase pending.
	if r.ID <= 0 || r.Status != "ACT" {
		return registrar.Registered{}, fmt.Errorf("%w: registration is not confirmed active", registrar.ErrIndeterminate)
	}
	var expires time.Time
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, r.Expires); err == nil {
			expires = parsed
			break
		}
	}
	if expires.IsZero() {
		return registrar.Registered{}, fmt.Errorf("%w: invalid registration expiry", registrar.ErrIndeterminate)
	}
	result := registrar.Registered{Domain: r.Domain.Name + "." + r.Domain.Extension, RegistrarID: strconv.FormatInt(r.ID, 10), Expires: expires}
	for _, ns := range r.Nameservers {
		result.Nameservers = append(result.Nameservers, ns.Name)
	}
	return result, nil
}

func (c *Client) Balance(ctx context.Context) (registrar.Money, error) {
	var response struct {
		Balance  json.Number `json:"balance"`
		Settings struct {
			Currency string `json:"currency"`
		} `json:"settings"`
	}
	if err := c.call(ctx, http.MethodGet, "/resellers?with_settings=true", nil, &response); err != nil {
		return registrar.Money{}, err
	}
	return money(response.Settings.Currency, response.Balance)
}

func money(code string, amount json.Number) (registrar.Money, error) {
	unit, err := currency.ParseISO(code)
	if err != nil || code == "" {
		return registrar.Money{}, errors.New("openprovider: invalid currency")
	}
	scale, _ := currency.Standard.Rounding(unit)
	value, ok := new(big.Rat).SetString(string(amount))
	if !ok {
		return registrar.Money{}, errors.New("openprovider: invalid monetary amount")
	}
	value.Mul(value, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil)))
	// Round decimal amounts to minor units without passing through float64.
	sign := value.Sign()
	value.Abs(value)
	value.Add(value, big.NewRat(1, 2))
	rounded := new(big.Int).Quo(value.Num(), value.Denom())
	if sign < 0 {
		rounded.Neg(rounded)
	}
	if !rounded.IsInt64() {
		return registrar.Money{}, errors.New("openprovider: monetary amount overflows minor units")
	}
	return registrar.Money{Currency: strings.ToLower(code), Minor: rounded.Int64()}, nil
}

type providerError struct {
	kind         error
	status, code int
	message      string
	// readable: the whole body was read and decoded, with a code, from a
	// 2xx or 4xx answer. Only then does the code say anything definite.
	readable bool
}

func (e *providerError) Error() string {
	if e.message == "" {
		return fmt.Sprintf("openprovider: HTTP %d code %d: %v", e.status, e.code, e.kind)
	}
	return fmt.Sprintf("openprovider: HTTP %d code %d: %s: %v", e.status, e.code, e.message, e.kind)
}

// trusted drops provider text from err. Transfer errors carry only our
// classification and the provider's numeric codes: a description can echo
// an auth code, and a status read has no code to scrub it with.
func trusted(err error) error {
	var answer *providerError
	if errors.As(err, &answer) {
		return &providerError{kind: answer.kind, status: answer.status, code: answer.code, readable: answer.readable}
	}
	return err
}
func (e *providerError) Unwrap() error { return e.kind }

type envelope struct {
	Code        *int            `json:"code"`
	Description string          `json:"desc"`
	Data        json.RawMessage `json:"data"`
}

func (c *Client) bearer(ctx context.Context, invalid string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && c.token != invalid {
		return c.token, nil
	}
	c.token = ""
	request := struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}{c.username, c.password}
	payload, _ := json.Marshal(request)
	data, _, err := c.send(ctx, http.MethodPost, "/auth/login", payload, "")
	if err != nil {
		return "", err
	}
	var response struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &response); err != nil || response.Token == "" {
		return "", errors.New("openprovider: missing login token")
	}
	c.token = response.Token
	return c.token, nil
}

func (c *Client) call(ctx context.Context, method, path string, input, output any) error {
	var payload []byte
	if input != nil {
		var err error
		payload, err = json.Marshal(input)
		if err != nil {
			return errors.New("openprovider: cannot encode request")
		}
	}
	token, err := c.bearer(ctx, "")
	if err != nil {
		return err
	}
	for attempt := 0; attempt < 2; attempt++ {
		data, status, err := c.send(ctx, method, path, payload, token)
		if status == http.StatusUnauthorized && attempt == 0 {
			token, err = c.bearer(ctx, token)
			if err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, output); err != nil {
			return responseError(method, path, "invalid response data")
		}
		return nil
	}
	return errors.New("openprovider: authentication failed")
}

// sends reports whether a request can create something at the registrar.
// Once one is sent, an answer that is not a documented refusal is
// indeterminate.
func sends(method, path string) bool {
	return method == http.MethodPost && (path == "/domains" || path == "/domains/transfer")
}

func responseError(method, path, message string) error {
	if sends(method, path) {
		return fmt.Errorf("%w: openprovider: %s", registrar.ErrIndeterminate, message)
	}
	return fmt.Errorf("openprovider: %s", message)
}

// refusalKind classifies a provider error answer (HTTP 4xx, or a non-zero
// code in a 2xx answer). readable: the body was read and decoded whole.
func refusalKind(method, path string, status, code int, readable bool) error {
	if method == http.MethodPost && path == "/domains/transfer" {
		// After a transfer is sent, only a documented refusal in an answer
		// read whole is definite. Unknown codes (199 "unknown error"
		// included), 326/514 (which can describe our own transfer) and
		// unreadable bodies stay indeterminate, whatever the HTTP status.
		switch {
		case readable && transferRefusals[code] != "":
			return registrar.ErrRefused
		case readable && (code == 309 || code == 19010):
			return errors.Join(registrar.ErrRefused, registrar.ErrSetup)
		}
		return registrar.ErrIndeterminate
	}
	if code == 309 || code == 19010 {
		return errors.Join(registrar.ErrRefused, registrar.ErrSetup)
	}
	kind := registrar.ErrRefused
	if status < 400 && method == http.MethodPost && path == "/domains" && code != 19006 && code != 19007 {
		// A provider error inside HTTP 200 is not a definite refusal unless
		// its code documents that nothing was registered.
		kind = registrar.ErrIndeterminate
	}
	if code == 311 {
		kind = registrar.ErrUnavailable
	}
	return kind
}

// redact removes a secret from provider text in every case and in the
// escaped forms a provider might echo it in.
func redact(message, secret string) string {
	if secret == "" {
		return message
	}
	quoted, _ := json.Marshal(secret)
	for _, form := range []string{secret, url.QueryEscape(secret), url.PathEscape(secret), html.EscapeString(secret), string(quoted[1 : len(quoted)-1])} {
		message = regexp.MustCompile("(?i)"+regexp.QuoteMeta(form)).ReplaceAllLiteralString(message, "[redacted]")
	}
	return message
}

func (c *Client) send(ctx context.Context, method, path string, payload []byte, token string) (json.RawMessage, int, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint+path, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, errors.New("openprovider: invalid request")
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		// Transport errors can contain URLs or headers from a custom transport.
		return nil, 0, responseError(method, path, "request failed")
	}
	defer res.Body.Close()
	status := res.StatusCode
	raw, readErr := io.ReadAll(io.LimitReader(res.Body, 1<<20+1))
	var answer envelope
	decodeErr := json.Unmarshal(raw, &answer)
	code := 0
	if answer.Code != nil {
		code = *answer.Code
	}
	message := answer.Description
	for _, secret := range []string{c.username, c.password, token} {
		message = redact(message, secret)
	}
	if status >= 500 || status < 200 || (status >= 300 && status < 400) {
		return nil, status, &providerError{kind: responseError(method, path, fmt.Sprintf("HTTP %d", status)), status: status, code: code, message: message}
	}
	if status >= 400 || (decodeErr == nil && answer.Code != nil && code != 0) {
		readable := readErr == nil && len(raw) <= 1<<20 && decodeErr == nil && answer.Code != nil
		return nil, status, &providerError{kind: refusalKind(method, path, status, code, readable), status: status, code: code, message: message, readable: readable}
	}
	if readErr != nil || len(raw) > 1<<20 || decodeErr != nil || answer.Code == nil || len(answer.Data) == 0 || string(answer.Data) == "null" {
		return nil, status, responseError(method, path, "invalid response")
	}
	return answer.Data, status, nil
}

// transferRefusals are the documented codes (API error catalogue) that
// refuse a transfer request with nothing pending, and their neutral reasons.
// Setup codes 309 and 19010 also refuse, with reason "rejected".
var transferRefusals = map[int]string{
	317: "auth_code", 318: "auth_code", 352: "auth_code", 358: "auth_code",
	328: "locked", 369: "locked",
	19004: "recent",
	313:   "not_registered",
	322:   "unsupported", 547: "unsupported",
	327: "expired", 542: "expired",
	315: "rejected", 316: "rejected", 19006: "rejected", 19007: "rejected",
}

// CheckTransfer is best effort. /v1 has no transfer check: the domain
// check says whether the name is registered and returns its WHOIS text, and
// the price list gives the transfer price. A lock the WHOIS text does not
// show is found by the registrar after submit.
func (c *Client) CheckTransfer(ctx context.Context, domain string) (registrar.TransferCheck, error) {
	result := registrar.TransferCheck{Domain: domain}
	d, err := splitDomain(domain)
	if err != nil {
		return result, err
	}
	request := struct {
		Domains   []domainName `json:"domains"`
		WithWhois bool         `json:"with_whois"`
	}{[]domainName{d}, true}
	var response struct {
		Results []struct {
			Domain  string `json:"domain"`
			Status  string `json:"status"`
			Premium bool   `json:"is_premium"`
			Whois   string `json:"whois"`
		} `json:"results"`
	}
	if err := c.call(ctx, http.MethodPost, "/domains/check", request, &response); err != nil {
		return result, err
	}
	if len(response.Results) != 1 || response.Results[0].Domain != domain || response.Results[0].Status == "" {
		return result, errors.New("openprovider: invalid availability response")
	}
	checked := response.Results[0]
	result.Premium = checked.Premium
	switch checked.Status {
	case "free":
		result.Reason = "not_registered"
		return result, nil
	case "reserved":
		result.Reason = "unsupported"
		return result, nil
	}
	var price struct {
		Premium bool `json:"is_premium"`
		Price   struct {
			Reseller struct {
				Currency string      `json:"currency"`
				Price    json.Number `json:"price"`
			} `json:"reseller"`
		} `json:"price"`
	}
	query := url.Values{"domain.name": {d.Name}, "domain.extension": {d.Extension}, "operation": {"transfer"}}
	if err := c.call(ctx, http.MethodGet, "/domains/prices?"+query.Encode(), nil, &price); err != nil {
		var refusal *providerError
		if errors.As(err, &refusal) && refusal.readable && refusal.code == 322 {
			result.Reason = "unsupported"
			return result, nil
		}
		return result, err
	}
	result.Premium = result.Premium || price.Premium
	cost, err := money(price.Price.Reseller.Currency, price.Price.Reseller.Price)
	if err != nil {
		return result, err
	}
	result.Cost = cost
	result.Reason = whoisTransferBlock(checked.Whois)
	result.Transferable = result.Reason == ""
	return result, nil
}

// whoisTransferBlock reads EPP statuses from WHOIS text, best effort: only
// lines whose label names a status count, and text it cannot read blocks
// nothing.
func whoisTransferBlock(text string) string {
	expired := false
	for _, line := range strings.Split(text, "\n") {
		label, value, ok := strings.Cut(line, ":")
		if !ok || !strings.Contains(strings.ToLower(label), "status") {
			continue
		}
		for _, word := range strings.Fields(strings.ToLower(value)) {
			switch strings.Trim(word, ",;") {
			case "clienttransferprohibited", "servertransferprohibited":
				return "locked"
			case "redemptionperiod", "pendingdelete", "pendingrestore":
				expired = true
			}
		}
	}
	if expired {
		return "expired"
	}
	return ""
}

// RequestTransfer sends the transfer once, keeping the domain's own
// nameservers (registration only), with auto-renew off and WHOIS privacy
// on. Openprovider has no idempotency key: in.Key is deliberately unused,
// and after an indeterminate answer the caller settles by TransferStatus.
func (c *Client) RequestTransfer(ctx context.Context, in registrar.TransferRequest) (registrar.TransferStatus, error) {
	refused := registrar.TransferStatus{State: registrar.TransferFailed, Reason: "rejected"}
	d, err := splitDomain(in.Domain)
	if err != nil {
		return refused, err
	}
	blank := func(s string) bool { return strings.TrimSpace(s) == "" }
	if blank(in.AuthCode) || blank(in.OwnerHandle) || len(in.Nameservers) == 0 || slices.ContainsFunc(in.Nameservers, blank) {
		return refused, fmt.Errorf("%w: incomplete transfer", registrar.ErrRefused)
	}
	request := struct {
		Domain      domainName   `json:"domain"`
		Period      int          `json:"period"`
		AuthCode    string       `json:"auth_code"`
		Autorenew   string       `json:"autorenew"`
		Owner       string       `json:"owner_handle"`
		Admin       string       `json:"admin_handle"`
		Tech        string       `json:"tech_handle"`
		Billing     string       `json:"billing_handle"`
		Nameservers []nameserver `json:"name_servers"`
		Private     bool         `json:"is_private_whois_enabled"`
	}{Domain: d, Period: 1, AuthCode: in.AuthCode, Autorenew: "off", Owner: in.OwnerHandle, Admin: in.OwnerHandle, Tech: in.OwnerHandle, Billing: in.OwnerHandle, Private: true}
	for _, name := range in.Nameservers {
		request.Nameservers = append(request.Nameservers, nameserver{Name: name})
	}
	var response struct {
		ID      int64  `json:"id"`
		Status  string `json:"status"`
		Expires string `json:"expiration_date"`
	}
	if err := c.call(ctx, http.MethodPost, "/domains/transfer", request, &response); err != nil {
		err = trusted(err)
		if !errors.Is(err, registrar.ErrRefused) || errors.Is(err, registrar.ErrIndeterminate) {
			return registrar.TransferStatus{}, err
		}
		var refusal *providerError
		if errors.As(err, &refusal) && transferRefusals[refusal.code] != "" {
			refused.Reason = transferRefusals[refusal.code]
		}
		return refused, err
	}
	// The answer's id is the new transfer record's: later reads name it.
	ref := domainRecord{ID: response.ID}.ref()
	switch response.Status {
	case "REQ":
		return registrar.TransferStatus{State: registrar.TransferPending, Ref: ref}, nil
	case "ACT":
		// A realtime transfer. Without its ID and expiry it is accepted but
		// not yet readable as a registration: the status read completes it.
		record := domainRecord{ID: response.ID, Domain: d, Status: response.Status, Expires: response.Expires, Nameservers: request.Nameservers}
		if registered, err := record.registered(); err == nil {
			return registrar.TransferStatus{State: registrar.TransferCompleted, Registered: registered, Ref: ref}, nil
		}
		return registrar.TransferStatus{State: registrar.TransferPending, Ref: ref}, nil
	}
	return registrar.TransferStatus{}, fmt.Errorf("%w: openprovider: unrecognised transfer status", registrar.ErrIndeterminate)
}

// TransferStatus reads one of the domain's records in our account: the one
// whose id is ref, or with no ref the newest by creation date (an earlier
// failed transfer of the same domain keeps its own record). Documented
// statuses: ACT (active), REQ (requested, awaiting approval), FAI (failed
// transfer), DEL; the API's domain statistics add PEN (pending) and REJ
// (rejected). Any answer it cannot read is indeterminate, never a refusal
// or "none".
func (c *Client) TransferStatus(ctx context.Context, domain, ref string) (registrar.TransferStatus, error) {
	records, total, err := c.listDomainRecords(ctx, domain)
	if err == nil && len(records) != total {
		// A partial list may leave out the record asked for, or the newest.
		err = errors.New("openprovider: domain results incomplete")
	}
	if err != nil {
		var answer *providerError
		if errors.As(err, &answer) && answer.readable && (answer.code == 320 || answer.code == 500) {
			// 320 "not in your account", 500 "not registered with Openprovider",
			// from an answer read whole (not a redirect or a 5xx).
			return registrar.TransferStatus{State: registrar.TransferNone}, nil
		}
		// %s, not %w: no refusal kind of the read reaches the caller.
		return registrar.TransferStatus{}, fmt.Errorf("%w: openprovider: transfer status unreadable: %s", registrar.ErrIndeterminate, trusted(err).Error())
	}
	var record *domainRecord
	for i := range records {
		r := &records[i]
		switch {
		case ref != "":
			if r.ref() == ref {
				record = r
			}
		case record == nil:
			record = r
		default:
			newest, this := record.created(), r.created()
			if newest.IsZero() || this.IsZero() {
				return registrar.TransferStatus{}, fmt.Errorf("%w: openprovider: several records and no creation date", registrar.ErrIndeterminate)
			}
			if this.After(newest) {
				record = r
			}
		}
	}
	if record == nil || record.Deleted {
		return registrar.TransferStatus{State: registrar.TransferNone}, nil
	}
	return record.transferStatus()
}

// TransferRecords reads every live record of the name, each as
// TransferStatus reads one. A partial list, or a record it cannot read, is
// indeterminate: the caller decides which record is its own, so it needs
// them all.
func (c *Client) TransferRecords(ctx context.Context, domain string) ([]registrar.TransferStatus, error) {
	records, total, err := c.listDomainRecords(ctx, domain)
	if err == nil && len(records) != total {
		err = errors.New("openprovider: domain results incomplete")
	}
	if err != nil {
		var answer *providerError
		if errors.As(err, &answer) && answer.readable && (answer.code == 320 || answer.code == 500) {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: openprovider: transfer records unreadable: %s", registrar.ErrIndeterminate, trusted(err).Error())
	}
	var out []registrar.TransferStatus
	for _, r := range records {
		if r.Deleted {
			continue
		}
		st, err := r.transferStatus()
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// transferStatus reads one record as a transfer's status.
func (r domainRecord) transferStatus() (registrar.TransferStatus, error) {
	st := registrar.TransferStatus{Ref: r.ref(), Created: r.created()}
	switch r.Status {
	case "REQ", "PEN":
		st.State = registrar.TransferPending
	case "FAI":
		st.State = registrar.TransferFailed
	case "REJ":
		st.State, st.Reason = registrar.TransferFailed, "rejected"
	case "ACT":
		registered, err := r.registered()
		if err != nil {
			return registrar.TransferStatus{}, err
		}
		st.State, st.Registered = registrar.TransferCompleted, registered
	default:
		return registrar.TransferStatus{}, fmt.Errorf("%w: openprovider: unrecognised domain status", registrar.ErrIndeterminate)
	}
	return st, nil
}
