package aiplex

import (
	"encoding/json"
	"errors"
	"net/http"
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
	if json.Unmarshal(raw, &apiErr) != nil || (apiErr.Code == "" && apiErr.Message == "") {
		// Try nested {"error": {"code": ..., "message": ...}} envelope (e.g.
		// provider/model gateway errors or legacy resource conflict envelopes).
		var nested struct {
			Error struct {
				Code    any    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &nested) == nil && (nested.Error.Message != "" || nested.Error.Code != nil) {
			if s, ok := nested.Error.Code.(string); ok {
				apiErr.Code = s
			}
			apiErr.Message = nested.Error.Message
		} else {
			apiErr = Error{Code: "unknown", Message: plainErrorText(raw, resp.Status)}
		}
	}
	apiErr.StatusCode = resp.StatusCode
	if headerCode := strings.TrimSpace(resp.Header.Get("X-Aiplex-Error-Code")); headerCode != "" {
		if apiErr.Code == "" || apiErr.Code == "unknown" {
			apiErr.Code = headerCode
		}
	}
	if apiErr.Code == "" {
		apiErr.Code = "unknown"
	}
	if apiErr.RequestID == "" {
		if rid := strings.TrimSpace(resp.Header.Get("X-Aiplex-Request-Id")); rid != "" {
			apiErr.RequestID = rid
		} else if rid := strings.TrimSpace(resp.Header.Get("X-Request-Id")); rid != "" {
			apiErr.RequestID = rid
		}
	}
	apiErr.ETag = resp.Header.Get("ETag")
	apiErr.AttemptID = strings.TrimSpace(resp.Header.Get("X-Aiplex-Attempt-ID"))
	if d, ok := parseRetryAfter(resp.Header.Get("Retry-After")); ok {
		apiErr.RetryAfter = d
	}
	return &apiErr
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
