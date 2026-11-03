package openprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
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
	}{Domain: d, Period: in.Years, Autorenew: "off", Owner: in.OwnerHandle, Admin: in.OwnerHandle, Tech: in.OwnerHandle, Billing: in.OwnerHandle, Private: true}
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
	var response struct {
		Results *[]domainRecord `json:"results"`
		Total   int             `json:"total"`
	}
	if err := c.call(ctx, http.MethodGet, "/domains?full_name="+url.QueryEscape(domain), nil, &response); err != nil {
		return registrar.Registered{}, false, err
	}
	if response.Results == nil {
		return registrar.Registered{}, false, errors.New("openprovider: missing domain results")
	}
	records := *response.Results
	if len(records) == 0 && response.Total == 0 {
		return registrar.Registered{}, false, nil
	}
	if len(records) != 1 || records[0].Domain.Name+"."+records[0].Domain.Extension != domain {
		return registrar.Registered{}, false, errors.New("openprovider: unexpected domain results")
	}
	if records[0].Deleted {
		return registrar.Registered{}, false, nil
	}
	result, err := records[0].registered()
	return result, err == nil, err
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
}

func (e *providerError) Error() string {
	return fmt.Sprintf("openprovider: HTTP %d code %d: %s: %v", e.status, e.code, e.message, e.kind)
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

func responseError(method, path, message string) error {
	if method == http.MethodPost && path == "/domains" {
		return fmt.Errorf("%w: openprovider: %s", registrar.ErrIndeterminate, message)
	}
	return fmt.Errorf("openprovider: %s", message)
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
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	if status >= 500 || status < 200 || (status >= 300 && status < 400) {
		return nil, status, &providerError{kind: responseError(method, path, fmt.Sprintf("HTTP %d", status)), status: status, code: code, message: message}
	}
	if status >= 400 || (decodeErr == nil && answer.Code != nil && code != 0) {
		kind := registrar.ErrRefused
		if status < 400 && method == http.MethodPost && path == "/domains" && code != 19006 && code != 19007 {
			// A provider error inside HTTP 200 is not a definite refusal unless
			// its code documents that nothing was registered.
			kind = registrar.ErrIndeterminate
		}
		if code == 311 {
			kind = registrar.ErrUnavailable
		}
		if code == 309 || code == 19010 {
			kind = errors.Join(registrar.ErrRefused, registrar.ErrSetup)
		}
		return nil, status, &providerError{kind: kind, status: status, code: code, message: message}
	}
	if readErr != nil || len(raw) > 1<<20 || decodeErr != nil || answer.Code == nil || len(answer.Data) == 0 || string(answer.Data) == "null" {
		return nil, status, responseError(method, path, "invalid response")
	}
	return answer.Data, status, nil
}
