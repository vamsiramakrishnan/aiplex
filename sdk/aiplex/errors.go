package aiplex

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Codes of the refusals that concern a revision. The Python and TypeScript SDKs
// classify them the same way; schemas/control-plane/testdata/errors.json is the
// shared fixture.
const (
	// CodeRevisionConflict refuses a write whose expected revision is not the
	// stored one. Revisioned resources such as access points and budgets answer
	// 409 with it; configuration objects, tenants and alert webhooks answer 412.
	CodeRevisionConflict = "REVISION_CONFLICT"
	// CodeRevisionRequired and CodePreconditionRequired refuse a write that
	// sent no revision (428). Which one depends on the resource.
	CodeRevisionRequired     = "REVISION_REQUIRED"
	CodePreconditionRequired = "PRECONDITION_REQUIRED"
)

// noCode reports whether the response carried no AIPlex code.
func noCode(apiErr *Error) bool { return apiErr.Code == "" || apiErr.Code == "unknown" }

// IsRevisionConflict reports whether err is a stale-revision refusal: the code
// REVISION_CONFLICT with any status (409 or 412), or a 412 Precondition Failed
// that carries no code. Other 409 refusals, such as QUOTAPLEX_REQUIRED,
// BUDGET_HAS_CHILDREN or ALREADY_EXISTS, return false: reading the current
// revision and sending the same change again does not resolve them.
func IsRevisionConflict(err error) bool {
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.Code == CodeRevisionConflict {
		return true
	}
	return apiErr.StatusCode == http.StatusPreconditionFailed && noCode(apiErr)
}

// IsRevisionRequired reports whether err refuses a write that sent no revision:
// REVISION_REQUIRED or PRECONDITION_REQUIRED, or a 428 Precondition Required
// that carries no code. Read the resource and send its revision.
func IsRevisionRequired(err error) bool {
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.Code == CodeRevisionRequired || apiErr.Code == CodePreconditionRequired {
		return true
	}
	return apiErr.StatusCode == http.StatusPreconditionRequired && noCode(apiErr)
}

// IsNotFound reports whether err is an HTTP 404 Not Found API error.
func IsNotFound(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// IsUnauthorized reports whether err is an HTTP 401 Unauthorized API error.
func IsUnauthorized(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized
}

// IsForbidden reports whether err is an HTTP 403 Forbidden API error.
func IsForbidden(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden
}

// IsBudgetExhausted reports whether err is a QuotaPlex budget exhaustion refusal.
func IsBudgetExhausted(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.Code == "QUOTA_BUDGET_EXHAUSTED"
}

// IsBudgetCostUnknown reports whether err is a QuotaPlex refusal because a
// request's cost could not be determined for a cost budget.
func IsBudgetCostUnknown(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.Code == "QUOTA_BUDGET_COST_UNKNOWN"
}

// IsMembershipUnavailable reports whether err is a fail-closed QuotaPlex
// membership availability refusal (principal or actor).
func IsMembershipUnavailable(err error) bool {
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.Code == "QUOTA_MEMBERSHIP_UNAVAILABLE" || apiErr.Code == "QUOTA_ACTOR_MEMBERSHIP_UNAVAILABLE"
}

func decodeAPIError(resp *http.Response, raw []byte) *Error {
	var apiErr Error
	var numericCode string
	if json.Unmarshal(raw, &apiErr) != nil || (apiErr.Code == "" && apiErr.Message == "") {
		apiErr, numericCode = decodeFallbackErrorEnvelope(resp, raw)
	}
	apiErr.StatusCode = resp.StatusCode
	applyErrorHeaders(resp, &apiErr, numericCode)
	apiErr.Message = redactSensitiveText(apiErr.Message)
	if apiErr.Details != nil {
		apiErr.Details = redactSensitiveMap(apiErr.Details)
	}
	return &apiErr
}

func decodeFallbackErrorEnvelope(resp *http.Response, raw []byte) (Error, string) {
	var nested struct {
		Error struct {
			Code    any            `json:"code"`
			Message string         `json:"message"`
			Data    map[string]any `json:"data"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &nested) == nil && (nested.Error.Message != "" || nested.Error.Code != nil) {
		out := Error{Message: nested.Error.Message, Details: nested.Error.Data}
		if s, ok := nested.Error.Code.(string); ok {
			out.Code = strings.TrimSpace(s)
			return out, ""
		}
		return out, formatJSONCode(nested.Error.Code)
	}
	var top struct {
		Code      any            `json:"code"`
		Message   string         `json:"message"`
		Details   map[string]any `json:"details"`
		RequestID string         `json:"request_id"`
		TraceID   string         `json:"trace_id"`
	}
	if json.Unmarshal(raw, &top) == nil && (top.Message != "" || top.Code != nil) {
		out := Error{
			Message:   top.Message,
			Details:   top.Details,
			RequestID: top.RequestID,
			TraceID:   top.TraceID,
		}
		if s, ok := top.Code.(string); ok {
			out.Code = strings.TrimSpace(s)
			return out, ""
		}
		return out, formatJSONCode(top.Code)
	}
	return Error{Code: "unknown", Message: plainErrorText(raw, resp.Status)}, ""
}

func formatJSONCode(v any) string {
	switch c := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(c)
	case float64:
		if float64(int64(c)) == c {
			return strconv.FormatInt(int64(c), 10)
		}
		return strconv.FormatFloat(c, 'f', -1, 64)
	case json.Number:
		return c.String()
	default:
		return ""
	}
}

func applyErrorHeaders(resp *http.Response, apiErr *Error, numericCode string) {
	if headerCode := strings.TrimSpace(resp.Header.Get("X-Aiplex-Error-Code")); headerCode != "" {
		// Native providers use these aliases too. Only the local 429 marker
		// establishes that an AIPlex budget blocked this request.
		if resp.StatusCode == http.StatusTooManyRequests && headerCode == "QUOTA_BUDGET_EXHAUSTED" &&
			(noCode(apiErr) || apiErr.Code == headerCode || apiErr.Code == "insufficient_quota" || apiErr.Code == "quota_budget_exhausted") {
			apiErr.Code = headerCode
			if apiErr.Details == nil {
				apiErr.Details = make(map[string]any)
			}
			apiErr.AutomaticRetry = new(bool)
			apiErr.Details["automatic_retry"] = false
			for key, name := range map[string]string{
				"budget_id": "X-Aiplex-Budget-ID", "reservation": "X-Aiplex-Reservation",
				"remaining": "X-Aiplex-Remaining", "self_service_topup_url": "X-Aiplex-Top-Up-URL",
			} {
				if value := strings.TrimSpace(resp.Header.Get(name)); value != "" {
					apiErr.Details[key] = value
				}
			}
		} else if noCode(apiErr) {
			apiErr.Code = headerCode
		}
	}
	if noCode(apiErr) && numericCode != "" {
		apiErr.Code = numericCode
	}
	if apiErr.Code == "" {
		apiErr.Code = "unknown"
	}
	upstreamID := strings.TrimSpace(resp.Header.Get("X-Upstream-Request-Id"))
	apiErr.UpstreamRequestID = upstreamID
	if apiErr.RequestID == "" {
		switch {
		case strings.TrimSpace(resp.Header.Get("X-Aiplex-Request-Id")) != "":
			apiErr.RequestID = strings.TrimSpace(resp.Header.Get("X-Aiplex-Request-Id"))
		case strings.TrimSpace(resp.Header.Get("X-Request-Id")) != "":
			apiErr.RequestID = strings.TrimSpace(resp.Header.Get("X-Request-Id"))
		case upstreamID != "":
			apiErr.RequestID = upstreamID
		}
	}
	apiErr.ETag = resp.Header.Get("ETag")
	apiErr.AttemptID = strings.TrimSpace(resp.Header.Get("X-Aiplex-Attempt-ID"))
	if d, ok := parseRetryAfter(resp.Header.Get("Retry-After")); ok {
		apiErr.RetryAfter = d
	}
}

var (
	reAuthBearer    = regexp.MustCompile(`(?i)(authorization\s*:\s*bearer\s+)\S+`)
	reAuthBasic     = regexp.MustCompile(`(?i)(authorization\s*:\s*basic\s+)\S+`)
	reBearerToken   = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{8,}`)
	reJWTToken      = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{5,}\b`)
	reProviderToken = regexp.MustCompile(`\b(?:sk-(?:proj-|ant-|live-|test-)?[A-Za-z0-9_-]{12,}|AIza[A-Za-z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9_]{16,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|aiplex_(?:pat|tok|sec)_[A-Za-z0-9_-]{8,})\b`)
	reURLUserInfo   = regexp.MustCompile(`(https?://)[^/\s:@]+:[^/\s@]+@`)
	reKeyValueSec   = regexp.MustCompile(`(?i)\b(access_token|refresh_token|id_token|client_secret|api_key|apikey|secret|password|token)\s*([:=])\s*("[^"\r\n]{6,}"|'[^'\r\n]{6,}'|[A-Za-z0-9._~+/=-]{8,})`)
)

func redactSensitiveText(s string) string {
	if s == "" {
		return ""
	}
	out := reAuthBearer.ReplaceAllString(s, `${1}[REDACTED]`)
	out = reAuthBasic.ReplaceAllString(out, `${1}[REDACTED]`)
	out = reBearerToken.ReplaceAllString(out, "Bearer [REDACTED]")
	out = reJWTToken.ReplaceAllString(out, "[REDACTED]")
	out = reProviderToken.ReplaceAllString(out, "[REDACTED]")
	out = reURLUserInfo.ReplaceAllString(out, `${1}[REDACTED]@`)
	out = reKeyValueSec.ReplaceAllString(out, `${1}${2}[REDACTED]`)
	return out
}

func isSensitiveDetailKey(k string) bool {
	low := strings.ToLower(strings.TrimSpace(k))
	switch low {
	case "authorization", "access_token", "refresh_token", "id_token", "client_secret", "api_key", "apikey", "secret", "password", "token", "bearer_token":
		return true
	default:
		return false
	}
}

func redactSensitiveMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		if isSensitiveDetailKey(k) {
			out[k] = "[REDACTED]"
			continue
		}
		out[k] = redactSensitiveValue(v)
	}
	return out
}

func redactSensitiveValue(v any) any {
	switch x := v.(type) {
	case string:
		return redactSensitiveText(x)
	case map[string]any:
		return redactSensitiveMap(x)
	case []any:
		cp := make([]any, len(x))
		for i, item := range x {
			cp[i] = redactSensitiveValue(item)
		}
		return cp
	default:
		return v
	}
}

const maxRetryAfter = 24 * time.Hour

// parseRetryAfter stays self-contained in the public SDK so sdk/aiplex remains
// free of server-side package imports (the server uses pkg/routing.RetryAfter).
func parseRetryAfter(value string) (time.Duration, bool) {
	return parseRetryAfterAt(value, time.Now())
}

func parseRetryAfterAt(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	const maxSeconds = int64(maxRetryAfter / time.Second)
	if secs, err := strconv.ParseInt(value, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		if secs < 0 {
			return 0, false
		}
		if secs > maxSeconds {
			return maxRetryAfter, true
		}
		return time.Duration(secs) * time.Second, true
	}
	if when, err := http.ParseTime(value); err == nil {
		d := when.Sub(now)
		if d < 0 {
			d = 0
		}
		if d > maxRetryAfter {
			d = maxRetryAfter
		}
		return d, true
	}
	return 0, false
}
