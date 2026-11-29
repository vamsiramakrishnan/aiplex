package aiplex_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func ExampleFormatTags() {
	header, err := aiplex.FormatTags(map[string]string{
		aiplex.TagByDAG:    "dag-42",
		aiplex.TagByBranch: "app/fix-login",
		aiplex.TagByTurn:   "turn-7",
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(header)
	// Output:
	// by_branch=app/fix-login,by_dag=dag-42,by_turn=turn-7
}

func ExampleNewClient() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]aiplex.AccessPointCallerView{{
			ID:          "local",
			DisplayName: "Local development",
			Endpoints:   []aiplex.AccessPointCallerEndpoint{{Kind: "models", URL: "http://127.0.0.1:8080/ap/local/v1/models"}},
		}})
	}))
	defer srv.Close()

	client := aiplex.NewClient(srv.URL,
		aiplex.WithToken("demo-token"),
		aiplex.WithTimeout(5*time.Second),
		aiplex.WithUserAgent("example-agent/1.0"),
	)
	aps, err := client.ListVisibleAccessPoints(context.Background())
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Printf("%s (%d endpoint)\n", aps[0].ID, len(aps[0].Endpoints))
	// Output:
	// local (1 endpoint)
}

func ExampleIsBudgetExhausted() {
	err := &aiplex.Error{
		StatusCode: http.StatusTooManyRequests,
		Code:       "QUOTA_BUDGET_EXHAUSTED",
		Message:    "budget exhausted",
	}
	fmt.Println(aiplex.IsBudgetExhausted(err), aiplex.IsRevisionConflict(err))
	// Output:
	// true false
}
