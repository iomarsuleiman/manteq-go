package manteq

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	SDKName          = "manteq-go"
	SDKVersion       = "0.1.0"
	APIVersion       = "2026-11-23"
	DefaultBaseURL   = "https://manteq.wareed.io"
	MaxResponseBytes = 10 * 1024 * 1024
	MaxRetryWait     = 30 * time.Second
)

type APIError struct {
	Status            int    `json:"status"`
	Code              string `json:"code"`
	Message           string `json:"message"`
	Param             string `json:"param,omitempty"`
	RequestID         string `json:"request_id,omitempty"`
	RetryAfterSeconds int    `json:"retry_after_seconds,omitempty"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("manteq api error (%d %s): %s", e.Status, e.Code, e.Message)
}

type RequestOptions struct {
	IdempotencyKey string
	OrganizationID string
}

type RequestOption func(*RequestOptions)

func WithIdempotencyKey(key string) RequestOption {
	return func(o *RequestOptions) { o.IdempotencyKey = key }
}

func WithOrganizationID(orgID string) RequestOption {
	return func(o *RequestOptions) { o.OrganizationID = orgID }
}

type Client struct {
	apiKey     string
	baseURL    string
	apiVersion string
	maxRetries int
	httpClient *http.Client
}

type ClientOption func(*Client)

func refuseRedirect(req *http.Request, via []*http.Request) error {
	return http.ErrUseLastResponse
}

func WithBaseURL(baseURL string) ClientOption {
	return func(c *Client) { c.baseURL = strings.TrimRight(baseURL, "/") }
}

func WithHTTPClient(hc *http.Client) ClientOption {
	return func(c *Client) {
		if hc == nil {
			return
		}
		cp := *hc
		cp.CheckRedirect = refuseRedirect
		c.httpClient = &cp
	}
}

func WithTimeout(d time.Duration) ClientOption {
	return func(c *Client) { c.httpClient.Timeout = d }
}

func WithMaxRetries(n int) ClientOption {
	return func(c *Client) {
		if n < 0 { n = 0 }
		if n > 3 { n = 3 }
		c.maxRetries = n
	}
}

func validateBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", errors.New("baseURL must be a valid https URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("baseURL must not contain credentials, query, or fragment")
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "http" && host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return "", errors.New("baseURL must use https outside localhost")
	}
	return strings.TrimRight(strings.TrimSpace(raw), "/"), nil
}

func safeSeg(v string) string {
	return url.PathEscape(v)
}

func parseRetryAfter(raw string) (time.Duration, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if secs, err := strconv.Atoi(s); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second, true
	}
	if at, err := http.ParseTime(s); err == nil {
		d := time.Until(at)
		if d < 0 {
			d = 0
		}
		return d, true
	}
	return 0, false
}

func New(apiKey string, opts ...ClientOption) (*Client, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("manteq sdk requires an api key (mq_test_... or mq_live_...)")
	}
	c := &Client{
		apiKey:     apiKey,
		baseURL:    DefaultBaseURL,
		apiVersion: APIVersion,
		maxRetries: 2,
		httpClient: &http.Client{
			Timeout:       30 * time.Second,
			CheckRedirect: refuseRedirect,
		},
	}
	for _, opt := range opts {
		opt(c)
	}
	cp := *c.httpClient
	cp.CheckRedirect = refuseRedirect
	c.httpClient = &cp
	cleanBase, err := validateBaseURL(c.baseURL)
	if err != nil {
		return nil, err
	}
	c.baseURL = cleanBase
	return c, nil
}

func newIdempotencyKey() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func withQuery(path string, query map[string]string) string {
	if len(query) == 0 {
		return path
	}
	v := url.Values{}
	for k, val := range query {
		if val != "" {
			v.Set(k, val)
		}
	}
	if len(v) == 0 {
		return path
	}
	return path + "?" + v.Encode()
}

func (c *Client) Do(ctx context.Context, method, path string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	var ro RequestOptions
	for _, o := range opts {
		o(&ro)
	}
	var encoded []byte
	if method == http.MethodPost {
		if body == nil {
			body = map[string]any{}
		}
		var err error
		encoded, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
		if ro.IdempotencyKey == "" {
			ro.IdempotencyKey = newIdempotencyKey()
		}
	}

	endpoint := c.baseURL + "/api/v1" + path
	for attempt := 0; attempt <= c.maxRetries; attempt++ {
		var reader io.Reader
		if encoded != nil {
			reader = bytes.NewReader(encoded)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
		req.Header.Set("Manteq-Version", c.apiVersion)
		req.Header.Set("Manteq-SDK", SDKName+"/"+SDKVersion)
		req.Header.Set("Accept", "application/json")
		if ro.OrganizationID != "" {
			req.Header.Set("Manteq-Organization-Id", ro.OrganizationID)
		}
		if encoded != nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", ro.IdempotencyKey)
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			if attempt < c.maxRetries && ctx.Err() == nil {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(time.Duration(150<<attempt) * time.Millisecond):
				}
				continue
			}
			return nil, err
		}
		retryAfter, hasRetryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500) && attempt < c.maxRetries && (!hasRetryAfter || retryAfter <= MaxRetryWait) {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			wait := time.Duration(150<<attempt) * time.Millisecond
			if hasRetryAfter {
				wait = retryAfter
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(wait):
			}
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if len(raw) > MaxResponseBytes {
			return nil, &APIError{Status: resp.StatusCode, Code: "response_too_large", Message: fmt.Sprintf("Manteq API response exceeded %d bytes", MaxResponseBytes)}
		}

		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return nil, &APIError{Status: resp.StatusCode, Code: "redirect_not_allowed", Message: fmt.Sprintf("Unexpected redirect (%d)", resp.StatusCode)}
		}
		var payload map[string]any
		if len(raw) > 0 {
			if unmarshalErr := json.Unmarshal(raw, &payload); unmarshalErr != nil && resp.StatusCode < 400 {
				return nil, &APIError{Status: resp.StatusCode, Code: "invalid_response", Message: "Manteq API returned invalid JSON"}
			}
		}
		if payload == nil {
			payload = map[string]any{}
		}
		if resp.StatusCode >= 400 {
			apiErr := &APIError{Status: resp.StatusCode, Code: "api_error", Message: fmt.Sprintf("Manteq API error (%d)", resp.StatusCode)}
			if hasRetryAfter {
				apiErr.RetryAfterSeconds = int((retryAfter + time.Second - 1) / time.Second)
			}
			if errMap, ok := payload["error"].(map[string]any); ok {
				if v, ok := errMap["code"].(string); ok && v != "" { apiErr.Code = v }
				if v, ok := errMap["message"].(string); ok && v != "" { apiErr.Message = v }
				if v, ok := errMap["param"].(string); ok { apiErr.Param = v }
				if v, ok := errMap["request_id"].(string); ok { apiErr.RequestID = v }
			}
			return nil, apiErr
		}
		return payload, nil
	}
	return nil, &APIError{Status: 500, Code: "api_error", Message: "Manteq API request exhausted retries"}
}

func (c *Client) PostCheckouts(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/checkouts", body, opts...)
}

func (c *Client) GetCheckoutsById(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/checkouts/" + safeSeg(id), nil, opts...)
}

func (c *Client) PostCheckoutsByIdPay(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/checkouts/" + safeSeg(id) + "/pay", body, opts...)
}

func (c *Client) GetProducts(ctx context.Context, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", "/products", nil, opts...)
}

func (c *Client) PostProducts(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/products", body, opts...)
}

func (c *Client) GetProductsById(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/products/" + safeSeg(id), nil, opts...)
}

func (c *Client) GetCoupons(ctx context.Context, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", "/coupons", nil, opts...)
}

func (c *Client) PostCoupons(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/coupons", body, opts...)
}

func (c *Client) GetMeters(ctx context.Context, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", "/meters", nil, opts...)
}

func (c *Client) PostMeters(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/meters", body, opts...)
}

func (c *Client) PostMeterEvents(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/meter-events", body, opts...)
}

func (c *Client) GetPricingTablesById(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/pricing-tables/" + safeSeg(id), nil, opts...)
}

func (c *Client) GetOrders(ctx context.Context, query map[string]string, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", withQuery("/orders", query), nil, opts...)
}

func (c *Client) GetOrdersById(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/orders/" + safeSeg(id), nil, opts...)
}

func (c *Client) GetOrdersByIdRefunds(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/orders/" + safeSeg(id) + "/refunds", nil, opts...)
}

func (c *Client) PostOrdersByIdRefunds(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/orders/" + safeSeg(id) + "/refunds", body, opts...)
}

func (c *Client) PostCustomerPortalSessions(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/customer-portal-sessions", body, opts...)
}

func (c *Client) PostCustomers(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/customers", body, opts...)
}

func (c *Client) GetCustomersById(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/customers/" + safeSeg(id), nil, opts...)
}

func (c *Client) PostCustomersById(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/customers/" + safeSeg(id), body, opts...)
}

func (c *Client) DeleteCustomersById(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "DELETE", "/customers/" + safeSeg(id), nil, opts...)
}

func (c *Client) GetCustomersByIdCredits(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/customers/" + safeSeg(id) + "/credits", nil, opts...)
}

func (c *Client) PostCustomersByIdCredits(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/customers/" + safeSeg(id) + "/credits", body, opts...)
}

func (c *Client) GetCustomersByIdUnitCredits(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/customers/" + safeSeg(id) + "/unit-credits", nil, opts...)
}

func (c *Client) PostCustomersByIdUnitCredits(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/customers/" + safeSeg(id) + "/unit-credits", body, opts...)
}

func (c *Client) GetCustomersByIdEntitlements(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/customers/" + safeSeg(id) + "/entitlements", nil, opts...)
}

func (c *Client) GetEmbedOrigins(ctx context.Context, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", "/embed/origins", nil, opts...)
}

func (c *Client) PostEmbedOrigins(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/embed/origins", body, opts...)
}

func (c *Client) PostEmbedOriginsByIdVerify(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/embed/origins/" + safeSeg(id) + "/verify", body, opts...)
}

func (c *Client) PostEmbedOriginsByIdRevoke(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/embed/origins/" + safeSeg(id) + "/revoke", body, opts...)
}

func (c *Client) PostCheckoutsByIdEmbedSession(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/checkouts/" + safeSeg(id) + "/embed-session", body, opts...)
}

func (c *Client) GetEvents(ctx context.Context, query map[string]string, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", withQuery("/events", query), nil, opts...)
}

func (c *Client) GetEventsById(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/events/" + safeSeg(id), nil, opts...)
}

func (c *Client) PostEventsByIdRedeliver(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/events/" + safeSeg(id) + "/redeliver", body, opts...)
}

func (c *Client) GetEventsSchema(ctx context.Context, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", "/events/schema", nil, opts...)
}

func (c *Client) GetLicenses(ctx context.Context, query map[string]string, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", withQuery("/licenses", query), nil, opts...)
}

func (c *Client) GetLicensesById(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/licenses/" + safeSeg(id), nil, opts...)
}

func (c *Client) PostLicensesByIdRevoke(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/licenses/" + safeSeg(id) + "/revoke", body, opts...)
}

func (c *Client) PostLicensesByIdRestore(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/licenses/" + safeSeg(id) + "/restore", body, opts...)
}

func (c *Client) PostLicensesValidate(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/licenses/validate", body, opts...)
}

func (c *Client) PostLicensesActivate(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/licenses/activate", body, opts...)
}

func (c *Client) PostLicensesDeactivate(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/licenses/deactivate", body, opts...)
}

func (c *Client) GetFeatures(ctx context.Context, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", "/features", nil, opts...)
}

func (c *Client) PostFeatures(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/features", body, opts...)
}

func (c *Client) PostEntitlementsCheck(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/entitlements/check", body, opts...)
}

func (c *Client) PostEntitlementsOverrides(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/entitlements/overrides", body, opts...)
}

func (c *Client) GetSubscriptions(ctx context.Context, query map[string]string, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", withQuery("/subscriptions", query), nil, opts...)
}

func (c *Client) GetSubscriptionsById(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/subscriptions/" + safeSeg(id), nil, opts...)
}

func (c *Client) PostSubscriptionsByIdCancel(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/subscriptions/" + safeSeg(id) + "/cancel", body, opts...)
}

func (c *Client) PostSubscriptionsByIdResume(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/subscriptions/" + safeSeg(id) + "/resume", body, opts...)
}

func (c *Client) PostSubscriptionsByIdPause(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/subscriptions/" + safeSeg(id) + "/pause", body, opts...)
}

func (c *Client) PostSubscriptionsByIdUnpause(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/subscriptions/" + safeSeg(id) + "/unpause", body, opts...)
}

func (c *Client) PostSubscriptionsByIdChangePreview(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/subscriptions/" + safeSeg(id) + "/change-preview", body, opts...)
}

func (c *Client) PostSubscriptionsByIdChange(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/subscriptions/" + safeSeg(id) + "/change", body, opts...)
}

func (c *Client) PostSubscriptionsByIdPaymentMethodUpdateSession(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/subscriptions/" + safeSeg(id) + "/payment-method-update-session", body, opts...)
}

func (c *Client) GetSubscriptionsByIdInvoices(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/subscriptions/" + safeSeg(id) + "/invoices", nil, opts...)
}

func (c *Client) GetSubscriptionsByIdSeats(ctx context.Context, id string, query map[string]string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", withQuery("/subscriptions/" + safeSeg(id) + "/seats", query), nil, opts...)
}

func (c *Client) PostSubscriptionsByIdSeats(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/subscriptions/" + safeSeg(id) + "/seats", body, opts...)
}

func (c *Client) DeleteSubscriptionsByIdSeatsBySeatId(ctx context.Context, id string, seatId string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	if seatId == "" || seatId == "." || seatId == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "DELETE", "/subscriptions/" + safeSeg(id) + "/seats/" + safeSeg(seatId), nil, opts...)
}

func (c *Client) GetInvoicesById(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/invoices/" + safeSeg(id), nil, opts...)
}

func (c *Client) GetOrganizations(ctx context.Context, query map[string]string, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", withQuery("/organizations", query), nil, opts...)
}

func (c *Client) PostOrganizations(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/organizations", body, opts...)
}

func (c *Client) GetOrganizationsById(ctx context.Context, id string, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "GET", "/organizations/" + safeSeg(id), nil, opts...)
}

func (c *Client) PostOrganizationsByIdClaimLink(ctx context.Context, id string, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	if id == "" || id == "." || id == ".." {
		return nil, errors.New("invalid path parameter")
	}
	return c.Do(ctx, "POST", "/organizations/" + safeSeg(id) + "/claim-link", body, opts...)
}

func (c *Client) PostOnboardingSessions(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/onboarding-sessions", body, opts...)
}

func (c *Client) GetVerification(ctx context.Context, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", "/verification", nil, opts...)
}

func (c *Client) PostVerificationProfile(ctx context.Context, body map[string]any, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "POST", "/verification/profile", body, opts...)
}

func (c *Client) GetPayouts(ctx context.Context, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", "/payouts", nil, opts...)
}

func (c *Client) GetPayoutAccount(ctx context.Context, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", "/payout-account", nil, opts...)
}

func (c *Client) GetLegal(ctx context.Context, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", "/legal", nil, opts...)
}

func (c *Client) GetVersions(ctx context.Context, opts ...RequestOption) (map[string]any, error) {
	return c.Do(ctx, "GET", "/versions", nil, opts...)
}
