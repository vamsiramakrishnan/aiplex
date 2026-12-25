//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// Ann deletes a namespace and still writes to it, while Bob asks for its ID all the time.
// They share an API process, or two of them with E2E_REPLICAS=2.
func TestMemoryNamespaceChangesHands(t *testing.T) {
	e := start(t)
	as := func(user string) func(method, path, body string) httpResp {
		token := e.mustMint(fmt.Sprintf(`{"user":%q}`, user)).Token
		return func(method, path, body string) httpResp {
			return e.do(method, "/api/v1/memory/namespaces"+path, body, bearer(token)...)
		}
	}
	ann, bob := as("ann"), as("bob")
	expect := func(what string, r httpResp, status int, part string) {
		t.Helper()
		if r.Status != status || !strings.Contains(r.Body, part) {
			t.Fatalf("%s: %d %s, want %d %s", what, r.Status, r.Body, status, part)
		}
	}

	expect("create", ann("POST", "", `{"id":"diary"}`), http.StatusCreated, "")
	var wg sync.WaitGroup
	for w := range 10 {
		wg.Go(func() {
			for i := range 20 {
				if r := ann("PUT", fmt.Sprintf("/diary/entries/%d-%d", w, i), `{"text":"a note of ann"}`); r.Status != http.StatusOK {
					t.Errorf("a note: %d %s", r.Status, r.Body)
				}
			}
		})
	}
	wg.Wait()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	deleted := make(chan httpResp, 1)
	go func() { deleted <- ann("DELETE", "/diary", "") }()
	for bob("POST", "", `{"id":"diary"}`).Status != http.StatusCreated {
		if ctx.Err() != nil {
			t.Fatal("bob does not get the ID")
		}
		ann("PUT", "/diary/entries/0-0", `{"text":"a late note of ann"}`)
	}
	expect("bob's namespace", bob("GET", "/diary/entries", ""), http.StatusOK, `"entries":[]`)
	expect("a search in it", bob("POST", "/diary/search", `{"query":"note ann"}`), http.StatusOK, `"results":[]`)
	expect("ann's request for it", ann("GET", "/diary/entries", ""), http.StatusNotFound, "")
	expect("the answer to the delete", <-deleted, http.StatusNoContent, "")
}

// A time in milliseconds is no card number, and a mask changes the string that it is in.
func TestMemoryKeepsTheNumbersOfAValue(t *testing.T) {
	e := start(t)
	e.mustCLI("memory", "namespaces", "create", "runs")
	e.mustCLI("memory", "entries", "put", "runs", "last", "--value-json", `{"started_at": 1766653201116, "by": "ann@example.com"}`)
	read := e.mustCLI("memory", "entries", "get", "runs", "last", "-o", "json")
	var entry struct{ Value json.RawMessage }
	var value bytes.Buffer
	if err := errors.Join(json.Unmarshal([]byte(read.Out), &entry), json.Compact(&value, entry.Value)); err != nil {
		t.Fatalf("%v: %s", err, read)
	}
	if want := `{"started_at":1766653201116,"by":"[EMAIL]"}`; value.String() != want {
		t.Errorf("the value is %s, want %s", &value, want)
	}
}
