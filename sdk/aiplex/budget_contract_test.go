package aiplex

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestBudgetTypedReadRefusesUnmodeledReplacementFields(t *testing.T) {
	for _, spec := range []string{
		`{"id":"team","future_policy":{"generation":9007199254740993}}`,
		`{"id":"team","members":{"groups":[{"source":"okta","id":"eng","future_policy":true}]}}`,
		`{"id":"team","windows":[{"id":"day","limit":{"unit":"requests","amount":"1","future_ceiling":2}}]}`,
		`{"id":"team","limit":{"unit":"requests","amount":"1"},"Limit":{"unit":"requests","amount":"999"}}`,
		`{"id":"team","members":{"principals":["first"],"Principalſ":["second"]}}`,
	} {
		t.Run(spec, func(t *testing.T) {
			wire := `{"id":"team","revision":1,"spec":` + spec + `}`
			var record BudgetRecord
			if err := json.Unmarshal([]byte(wire), &record); err == nil || !strings.Contains(err.Error(), "complete raw specification") {
				t.Fatalf("typed read would silently drop replacement fields: %v", err)
			}
			type replacement struct {
				body     string
				revision string
			}
			writes := make(chan replacement, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					body, err := io.ReadAll(r.Body)
					if err != nil {
						t.Error(err)
					}
					writes <- replacement{body: string(body), revision: r.Header.Get("If-Match")}
				}
				_, _ = w.Write([]byte(wire))
			}))
			defer server.Close()
			client := NewClient(server.URL)
			if _, err := client.GetBudget(context.Background(), "team"); err == nil {
				t.Fatal("HTTP typed read did not refuse unsupported fields")
			}
			raw, err := client.GetResource(context.Background(), Budgets, "team")
			if err != nil || string(raw.Spec) != spec {
				t.Fatalf("raw resource escape hatch lost extension: %#v %v", raw, err)
			}
			if _, err := client.PutResource(context.Background(), Budgets, raw.ID, raw.Spec, raw.Revision); err != nil {
				t.Fatal(err)
			}
			if write := <-writes; write.body != spec || write.revision != "1" {
				t.Fatalf("raw replacement changed specification or revision: %#v", write)
			}
		})
	}
}

func TestBudgetCurrentSharedFixturesRemainReadable(t *testing.T) {
	for _, name := range []string{"budget", "budget-windows"} {
		data, err := os.ReadFile("../../schemas/control-plane/testdata/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var record BudgetRecord
		if err := json.Unmarshal(append(append([]byte(`{"id":"b","revision":1,"spec":`), data...), '}'), &record); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if record.Spec.ID == "" {
			t.Fatalf("%s: missing spec", name)
		}
	}
}
