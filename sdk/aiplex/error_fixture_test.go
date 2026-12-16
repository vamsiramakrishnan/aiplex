package aiplex

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"
)

// errorFixture is schemas/control-plane/testdata/errors.json. The Python and
// TypeScript SDK tests read the same file.
type errorFixture struct {
	Cases []struct {
		Name    string            `json:"name"`
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    json.RawMessage   `json:"body"`
		Text    *string           `json:"text"`
		Expect  struct {
			Code              string         `json:"code"`
			Details           map[string]any `json:"details"`
			RevisionConflict  bool           `json:"revision_conflict"`
			RevisionRequired  bool           `json:"revision_required"`
			RetryAfterSeconds *float64       `json:"retry_after_seconds"`
			RequestID         *string        `json:"request_id"`
			AttemptID         string         `json:"attempt_id"`
			ETag              string         `json:"etag"`
		} `json:"expect"`
	} `json:"cases"`
}

func TestSharedErrorFixtureClassifiesRefusals(t *testing.T) {
	data, err := os.ReadFile("../../schemas/control-plane/testdata/errors.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture errorFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("fixture has no cases")
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.Headers {
					w.Header().Set(k, v)
				}
				if tc.Text != nil {
					w.WriteHeader(tc.Status)
					_, _ = w.Write([]byte(*tc.Text))
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.Status)
				_, _ = w.Write(tc.Body)
			}))
			defer server.Close()
			_, err := NewClient(server.URL, WithToken("t")).GetBudget(context.Background(), "b")
			var apiErr *Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("want *Error, got %T %v", err, err)
			}
			if apiErr.StatusCode != tc.Status || apiErr.Code != tc.Expect.Code {
				t.Fatalf("status %d code %q, want %d %q", apiErr.StatusCode, apiErr.Code, tc.Status, tc.Expect.Code)
			}
			if IsBudgetExhausted(err) != (tc.Expect.Code == "QUOTA_BUDGET_EXHAUSTED") {
				t.Errorf("unexpected budget classification: %v", err)
			}
			if tc.Expect.Details["automatic_retry"] == false && (apiErr.AutomaticRetry == nil || *apiErr.AutomaticRetry) {
				t.Error("budget refusal is missing explicit no-retry guidance")
			}
			if tc.Expect.Details != nil && !reflect.DeepEqual(apiErr.Details, tc.Expect.Details) {
				t.Errorf("details = %#v, want %#v", apiErr.Details, tc.Expect.Details)
			}
			if got := IsRevisionConflict(err); got != tc.Expect.RevisionConflict {
				t.Errorf("IsRevisionConflict = %v", got)
			}
			if got := IsRevisionRequired(err); got != tc.Expect.RevisionRequired {
				t.Errorf("IsRevisionRequired = %v", got)
			}
			want := time.Duration(0)
			if tc.Expect.RetryAfterSeconds != nil {
				want = time.Duration(*tc.Expect.RetryAfterSeconds * float64(time.Second))
			}
			if apiErr.RetryAfter != want {
				t.Errorf("RetryAfter = %v, want %v", apiErr.RetryAfter, want)
			}
			if apiErr.AttemptID != tc.Expect.AttemptID || apiErr.ETag != tc.Expect.ETag {
				t.Errorf("attempt %q ETag %q, want %q %q", apiErr.AttemptID, apiErr.ETag, tc.Expect.AttemptID, tc.Expect.ETag)
			}
			wantID := ""
			if tc.Expect.RequestID != nil {
				wantID = *tc.Expect.RequestID
			}
			if apiErr.RequestID != wantID {
				t.Errorf("RequestID = %q, want %q", apiErr.RequestID, wantID)
			}
		})
	}
}
