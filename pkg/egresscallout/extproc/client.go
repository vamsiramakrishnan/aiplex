package extproc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/retry"
)

const (
	evaluatePath           = "/api/v1/egress/evaluate"
	settlePath             = "/api/v1/egress/settle"
	maxClientResponseBytes = egresscallout.MaxEnvelopeBytes
	defaultClientTimeout   = 10 * time.Second
)

// APIError represents a non-2xx HTTP response returned by the AIPlex egress
// callout API.
type APIError struct {
	Status            int
	Code              string
	Message           string
	RetryAfterSeconds int64
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" {
		return fmt.Sprintf("aiplex egress api status=%d code=%s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("aiplex egress api status=%d: %s", e.Status, e.Message)
}

// HTTPClientConfig configures an HTTPClient targeting an AIPlex deployment.
type HTTPClientConfig struct {
	BaseURL                   string
	HTTPClient                *http.Client
	StaticBearerToken         string
	AllowNonHumanWorkloadMode bool
	TokenProvider             func(ctx context.Context, caller CallerIdentity) (headerName, headerValue string, err error)
}

// HTTPClient calls AIPlex /api/v1/egress/evaluate and /api/v1/egress/settle.
type HTTPClient struct {
	baseURL    string
	httpClient *http.Client
	cfg        HTTPClientConfig
}

var _ Client = (*HTTPClient)(nil)

// NewHTTPClient constructs an HTTPClient after validating BaseURL and static
// credential configuration.
func NewHTTPClient(cfg HTTPClientConfig) (*HTTPClient, error) {
	parsed, err := validateBaseURL(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	if cfg.StaticBearerToken != "" && sanitizeHeaderValue(cfg.StaticBearerToken, 16384) == "" {
		return nil, fmt.Errorf("invalid static bearer token")
	}
	var httpClient *http.Client
	if cfg.HTTPClient != nil {
		cloned := *cfg.HTTPClient
		cloned.Jar = nil
		cloned.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		httpClient = &cloned
	} else {
		httpClient = &http.Client{
			Timeout: defaultClientTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &HTTPClient{
		baseURL:    parsed,
		httpClient: httpClient,
		cfg:        cfg,
	}, nil
}

func validateBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(trimmed, "\\\r\n\t ") {
		return "", fmt.Errorf("invalid aiplex base_url %q", raw)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

// Evaluate calls POST /api/v1/egress/evaluate for caller.
func (c *HTTPClient) Evaluate(ctx context.Context, caller CallerIdentity, req egresscallout.EvaluateRequest) (egresscallout.EvaluateResponse, error) {
	if c == nil {
		return egresscallout.EvaluateResponse{}, fmt.Errorf("nil egress http client")
	}
	var out egresscallout.EvaluateResponse
	hdr, err := c.doJSON(ctx, caller, evaluatePath, req, &out)
	if err != nil {
		return egresscallout.EvaluateResponse{}, err
	}
	if out.ElevationID == "" {
		out.ElevationID = sanitizeHeaderValue(hdr.Get("X-Aiplex-Elevation-Id"), 256)
	}
	if out.WWWAuthenticate == "" {
		out.WWWAuthenticate = sanitizeHeaderValue(hdr.Get("WWW-Authenticate"), 1024)
	}
	return out, nil
}

// Settle calls POST /api/v1/egress/settle for caller.
func (c *HTTPClient) Settle(ctx context.Context, caller CallerIdentity, req egresscallout.SettleRequest) (egresscallout.SettleResponse, error) {
	if c == nil {
		return egresscallout.SettleResponse{}, fmt.Errorf("nil egress http client")
	}
	var out egresscallout.SettleResponse
	if _, err := c.doJSON(ctx, caller, settlePath, req, &out); err != nil {
		return egresscallout.SettleResponse{}, err
	}
	return out, nil
}

func (c *HTTPClient) doJSON(ctx context.Context, caller CallerIdentity, endpoint string, payload any, out any) (http.Header, error) {
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		return nil, fmt.Errorf("encode egress request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+endpoint, &body)
	if err != nil {
		return nil, fmt.Errorf("build egress request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if err := c.applyAuth(ctx, req, caller); err != nil {
		return nil, err
	}
	if caller.RequestID != "" {
		req.Header.Set("X-Request-Id", caller.RequestID)
	}
	if caller.Traceparent != "" {
		req.Header.Set("Traceparent", caller.Traceparent)
	}
	if endpoint == evaluatePath {
		if assertion := sanitizeHeaderValue(caller.ProcessAssertion, egresscallout.MaxProcessAssertionBytes); assertion != "" {
			req.Header.Set(egresscallout.ProcessAssertionHeader, assertion)
			if caller.ProcessQueryDigest != "" {
				req.Header.Set(egresscallout.ProcessQueryDigestHeader, caller.ProcessQueryDigest)
			}
		}
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("egress callout transport error: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxClientResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read egress response: %w", err)
	}
	if len(raw) > maxClientResponseBytes {
		return nil, fmt.Errorf("egress callout response exceeds %d bytes", maxClientResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, decodeAPIError(resp.StatusCode, resp.Header, raw)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return nil, fmt.Errorf("decode egress response: %w", err)
	}
	return resp.Header, nil
}

func (c *HTTPClient) applyAuth(ctx context.Context, req *http.Request, caller CallerIdentity) error {
	if c.cfg.TokenProvider != nil {
		name, val, err := c.cfg.TokenProvider(ctx, caller)
		if err != nil {
			return fmt.Errorf("token provider failed: %w", err)
		}
		if name != "" && val != "" {
			cleanVal := sanitizeHeaderValue(val, 16384)
			cleanName := strings.TrimSpace(name)
			if cleanName == "" || cleanVal == "" || !isValidOutboundHeaderName(cleanName) {
				return fmt.Errorf("token provider returned invalid header")
			}
			req.Header.Set(cleanName, cleanVal)
			return nil
		}
	}
	if caller.IAPJWT != "" {
		clean := sanitizeHeaderValue(caller.IAPJWT, 16384)
		if clean == "" {
			return fmt.Errorf("invalid caller IAP JWT")
		}
		req.Header.Set("X-Goog-Iap-Jwt-Assertion", clean)
		return nil
	}
	if caller.BearerToken != "" {
		clean := sanitizeBearerValue(caller.BearerToken)
		if clean == "" {
			return fmt.Errorf("invalid caller bearer token")
		}
		req.Header.Set("Authorization", "Bearer "+clean)
		return nil
	}
	if c.cfg.StaticBearerToken != "" {
		if !c.cfg.AllowNonHumanWorkloadMode {
			return fmt.Errorf("static bearer token fallback forbidden when AllowNonHumanWorkloadMode is disabled")
		}
		clean := sanitizeBearerValue(c.cfg.StaticBearerToken)
		if clean == "" {
			return fmt.Errorf("invalid static bearer token")
		}
		req.Header.Set("Authorization", "Bearer "+clean)
	}
	return nil
}

func sanitizeBearerValue(raw string) string {
	clean := sanitizeHeaderValue(raw, 16384)
	if len(clean) > 7 && strings.EqualFold(clean[:7], "bearer ") {
		clean = strings.TrimSpace(clean[7:])
	}
	return clean
}

func isValidOutboundHeaderName(name string) bool {
	lower := strings.ToLower(name)
	for i := 0; i < len(lower); i++ {
		if !isHTTPTokenByte(lower[i]) {
			return false
		}
	}
	return true
}

func decodeAPIError(status int, hdr http.Header, raw []byte) *APIError {
	apiErr := &APIError{
		Status:  status,
		Code:    sanitizeHeaderValue(hdr.Get(errorcode.Header), 64),
		Message: "egress callout request failed",
	}
	// Delay-seconds or an HTTP-date, capped at a day; an invalid value is
	// absent. Whole seconds, rounded up, are what the server re-emits.
	if d, ok, _ := retry.ParseRetryAfter(hdr.Get("Retry-After"), time.Now(), retry.DefaultMaxRetryAfter); ok && d > 0 {
		apiErr.RetryAfterSeconds = int64((d + time.Second - 1) / time.Second)
	}
	var parsed struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if len(bytes.TrimSpace(raw)) > 0 && json.Unmarshal(raw, &parsed) == nil {
		if parsed.Code != "" {
			apiErr.Code = parsed.Code
		}
		if parsed.Message != "" {
			apiErr.Message = parsed.Message
		}
	}
	return apiErr
}
