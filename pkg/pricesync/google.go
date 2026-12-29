// Package pricesync turns the prices a Google Cloud billing account pays (the
// Cloud Billing Pricing API, which includes contract discounts) into AIPlex
// model-price specs. A Google SKU is described only in free text, so the link
// from a SKU to a model and a ledger meter is a reviewed mapping file the
// operator keeps; a model may draft entries for it, but only entries a person
// marked accepted are ever converted, and every converted price passes
// deterministic checks first (see Build).
package pricesync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// DefaultEndpoint is the Cloud Billing API host.
const DefaultEndpoint = "https://cloudbilling.googleapis.com"

// BillingScope is the narrowest OAuth scope the Pricing API accepts.
const BillingScope = "https://www.googleapis.com/auth/cloud-billing.readonly"

// maxPages bounds pagination so a misbehaving server cannot loop forever.
const maxPages = 500

var (
	billingAccountRE = regexp.MustCompile(`^[A-Z0-9]{6}-[A-Z0-9]{6}-[A-Z0-9]{6}$`)
	serviceIDRE      = regexp.MustCompile(`^[A-Z0-9]{4}-[A-Z0-9]{4}-[A-Z0-9]{4}$`)
	skuIDRE          = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
)

// NormalizeBillingAccount accepts "XXXXXX-XXXXXX-XXXXXX" or
// "billingAccounts/XXXXXX-XXXXXX-XXXXXX" and returns the bare id.
func NormalizeBillingAccount(v string) (string, error) {
	id := strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(v), "billingAccounts/"))
	if !billingAccountRE.MatchString(id) {
		return "", fmt.Errorf("billing account %q is not of the form XXXXXX-XXXXXX-XXXXXX", v)
	}
	return id, nil
}

// NormalizeService accepts "XXXX-XXXX-XXXX" or "services/XXXX-XXXX-XXXX". The
// id is checked so it cannot change the meaning of the API filter.
func NormalizeService(v string) (string, error) {
	id := strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(v), "services/"))
	if !serviceIDRE.MatchString(id) {
		return "", fmt.Errorf("service %q is not a Google service id of the form XXXX-XXXX-XXXX", v)
	}
	return id, nil
}

// SKU is one SKU the billing account can see.
type SKU struct {
	ID          string `json:"sku_id"`
	Description string `json:"description"`
	Service     string `json:"service"`
}

// Money is an amount as the API states it.
type Money struct {
	CurrencyCode string `json:"currencyCode"`
	Units        string `json:"units"`
	Nanos        int64  `json:"nanos"`
}

// Tier is one rate tier of a price.
type Tier struct {
	Start         string // startAmount.value, the usage the tier starts at
	ListPrice     *Money
	ContractPrice *Money
}

// SKUPrice is the price the account pays for one SKU.
type SKUPrice struct {
	SKU          string
	CurrencyCode string
	ValueType    string
	Unit         string // unitInfo.unit, e.g. "count"
	UnitDesc     string // unitInfo.unitDescription
	UnitQuantity string // unitInfo.unitQuantity.value: the price is per this many units
	Tiers        []Tier
}

// ErrUnreachable marks a request that got no answer from Google.
var ErrUnreachable = errors.New("Google did not answer")

// ErrNoToken marks a request for which the credentials gave no access token.
var ErrNoToken = errors.New("no access token from the Google credentials")

// APIError is a non-2xx answer of the Cloud Billing API. Message is Google's
// error status and text, bounded; it never holds a credential.
type APIError struct {
	StatusCode int
	Path       string
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("GET %s: HTTP %d: %s", e.Path, e.StatusCode, e.Message)
}

// Client reads SKUs and prices of a billing account.
type Client struct {
	HTTP     *http.Client
	Tokens   oauth2.TokenSource
	Endpoint string // DefaultEndpoint when empty
	// QuotaProject, when set, is sent as x-goog-user-project.
	QuotaProject string
}

// NewADCClient uses Application Default Credentials. The token source is
// never logged or placed in an error.
func NewADCClient(ctx context.Context) (*Client, error) {
	creds, err := google.FindDefaultCredentials(ctx, BillingScope)
	if err != nil {
		return nil, errors.New("no Application Default Credentials (run: gcloud auth application-default login)")
	}
	c := &Client{HTTP: &http.Client{Timeout: 60 * time.Second}, Tokens: creds.TokenSource}
	var meta struct {
		QuotaProject string `json:"quota_project_id"`
	}
	if len(creds.JSON) > 0 && json.Unmarshal(creds.JSON, &meta) == nil {
		c.QuotaProject = meta.QuotaProject
	}
	return c, nil
}

func (c *Client) base() string {
	if c.Endpoint != "" {
		return strings.TrimSuffix(c.Endpoint, "/")
	}
	return DefaultEndpoint
}

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	u := c.base() + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if c.QuotaProject != "" {
		req.Header.Set("x-goog-user-project", c.QuotaProject)
	}
	if c.Tokens == nil {
		return errors.New("no Google credentials")
	}
	tok, err := c.Tokens.Token()
	if err != nil {
		return fmt.Errorf("cannot obtain an access token from Application Default Credentials: %w", ErrNoToken)
	}
	tok.SetAuthHeader(req)
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: request failed: %w", c.base()+path, ErrUnreachable)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return fmt.Errorf("GET %s: read answer: %v", c.base()+path, err)
	}
	if resp.StatusCode/100 != 2 {
		return &APIError{StatusCode: resp.StatusCode, Path: c.base() + path, Message: googleMessage(data)}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("GET %s: the answer is not the expected JSON", c.base()+path)
	}
	return nil
}

func googleMessage(data []byte) string {
	var ge struct {
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &ge) != nil || ge.Error.Message == "" {
		return "no error message"
	}
	msg := ge.Error.Message
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	return strings.TrimSpace(ge.Error.Status + " " + msg)
}

// paginate calls fetch with successive page tokens until there are none.
func paginate(fetch func(token string) (next string, err error)) error {
	token, seen := "", map[string]bool{}
	for page := 0; page < maxPages; page++ {
		next, err := fetch(token)
		if err != nil {
			return err
		}
		if next == "" {
			return nil
		}
		if seen[next] {
			return errors.New("the Pricing API repeated a page token")
		}
		seen[next] = true
		token = next
	}
	return fmt.Errorf("the Pricing API returned more than %d pages", maxPages)
}

// ListSKUs lists the SKUs of one service visible to the billing account.
func (c *Client) ListSKUs(ctx context.Context, account, service string) ([]SKU, error) {
	path := "/v1beta/billingAccounts/" + url.PathEscape(account) + "/skus"
	var out []SKU
	err := paginate(func(token string) (string, error) {
		q := url.Values{"pageSize": {"5000"}, "filter": {`service="services/` + service + `"`}}
		if token != "" {
			q.Set("pageToken", token)
		}
		var page struct {
			Skus []struct {
				Name        string `json:"name"`
				SkuID       string `json:"skuId"`
				DisplayName string `json:"displayName"`
				Service     string `json:"service"`
			} `json:"billingAccountSkus"`
			Next string `json:"nextPageToken"`
		}
		if err := c.get(ctx, path, q, &page); err != nil {
			return "", err
		}
		for _, s := range page.Skus {
			id := s.SkuID
			if id == "" {
				id = lastSegment(s.Name, "skus")
			}
			if !skuIDRE.MatchString(id) {
				return "", fmt.Errorf("the Pricing API returned a SKU without a usable id")
			}
			out = append(out, SKU{ID: id, Description: clean(s.DisplayName, 300), Service: strings.TrimPrefix(s.Service, "services/")})
		}
		return page.Next, nil
	})
	return out, err
}

type wireMoney struct {
	CurrencyCode string          `json:"currencyCode"`
	Units        json.RawMessage `json:"units"`
	Nanos        int64           `json:"nanos"`
}

type wireDecimal struct {
	Value string `json:"value"`
}

type wirePrice struct {
	Name         string `json:"name"`
	CurrencyCode string `json:"currencyCode"`
	ValueType    string `json:"valueType"`
	Rate         *struct {
		Tiers []struct {
			StartAmount   *wireDecimal `json:"startAmount"`
			ListPrice     *wireMoney   `json:"listPrice"`
			ContractPrice *wireMoney   `json:"contractPrice"`
		} `json:"tiers"`
		UnitInfo *struct {
			Unit            string       `json:"unit"`
			UnitDescription string       `json:"unitDescription"`
			UnitQuantity    *wireDecimal `json:"unitQuantity"`
		} `json:"unitInfo"`
	} `json:"rate"`
}

func convertMoney(m *wireMoney) (*Money, error) {
	if m == nil {
		return nil, nil
	}
	units := strings.Trim(strings.TrimSpace(string(m.Units)), `"`)
	if units == "" || units == "null" {
		units = "0"
	}
	if _, err := strconv.ParseInt(units, 10, 64); err != nil {
		return nil, fmt.Errorf("money units %q are not an integer", units)
	}
	return &Money{CurrencyCode: m.CurrencyCode, Units: units, Nanos: m.Nanos}, nil
}

func (w wirePrice) convert() (SKUPrice, error) {
	sku := lastSegment(strings.TrimSuffix(w.Name, "/price"), "skus")
	if !skuIDRE.MatchString(sku) {
		return SKUPrice{}, errors.New("price without a usable SKU name")
	}
	p := SKUPrice{SKU: sku, CurrencyCode: w.CurrencyCode, ValueType: w.ValueType}
	if w.Rate == nil {
		return p, nil
	}
	if ui := w.Rate.UnitInfo; ui != nil {
		p.Unit, p.UnitDesc = clean(ui.Unit, 64), clean(ui.UnitDescription, 128)
		if ui.UnitQuantity != nil {
			p.UnitQuantity = strings.TrimSpace(ui.UnitQuantity.Value)
		}
	}
	for _, t := range w.Rate.Tiers {
		tier := Tier{Start: "0"}
		if t.StartAmount != nil && strings.TrimSpace(t.StartAmount.Value) != "" {
			tier.Start = strings.TrimSpace(t.StartAmount.Value)
		}
		var err error
		if tier.ListPrice, err = convertMoney(t.ListPrice); err != nil {
			return SKUPrice{}, err
		}
		if tier.ContractPrice, err = convertMoney(t.ContractPrice); err != nil {
			return SKUPrice{}, err
		}
		p.Tiers = append(p.Tiers, tier)
	}
	return p, nil
}

// ListPrices lists the account's prices for every SKU (skus/-/prices). A
// price the client cannot read is returned in bad, by SKU when known, so it
// stays unpriced rather than failing the whole sync.
func (c *Client) ListPrices(ctx context.Context, account string) (map[string]SKUPrice, map[string]string, error) {
	path := "/v1beta/billingAccounts/" + url.PathEscape(account) + "/skus/-/prices"
	out, bad := map[string]SKUPrice{}, map[string]string{}
	err := paginate(func(token string) (string, error) {
		q := url.Values{"pageSize": {"5000"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		var page struct {
			Prices []wirePrice `json:"billingAccountPrices"`
			Next   string      `json:"nextPageToken"`
		}
		if err := c.get(ctx, path, q, &page); err != nil {
			return "", err
		}
		for _, w := range page.Prices {
			p, err := w.convert()
			if err != nil {
				if sku := lastSegment(strings.TrimSuffix(w.Name, "/price"), "skus"); skuIDRE.MatchString(sku) {
					bad[sku] = err.Error()
				}
				continue
			}
			if _, dup := out[p.SKU]; dup {
				bad[p.SKU] = "the Pricing API returned two prices for this SKU"
				continue
			}
			out[p.SKU] = p
		}
		return page.Next, nil
	})
	for sku := range bad {
		delete(out, sku)
	}
	return out, bad, err
}

// lastSegment returns the path segment after "<collection>/" in a resource
// name such as billingAccounts/A/skus/B/price.
func lastSegment(name, collection string) string {
	parts := strings.Split(name, "/")
	for i := len(parts) - 2; i >= 0; i-- {
		if parts[i] == collection {
			return parts[i+1]
		}
	}
	return ""
}

// clean removes control characters and bounds length, for text that is shown
// and stored.
func clean(s string, max int) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
