package pricesync

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeAccessPoint answers chat completions with content and records what it
// was sent.
func fakeAccessPoint(t *testing.T, content string, sent *[]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ap/team/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer aiplex-test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		*sent = append(*sent, string(body))
		writeJSON(w, map[string]any{"id": "c1", "object": "chat.completion", "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": content}}}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

var draftSKUs = []DraftSKU{
	{SKUID: "AAAA-0001", Description: "Gemini X Pro Input Text Tokens", Unit: "count", Service: testService},
	{SKUID: "AAAA-0002", Description: "Gemini X Pro Output Text Tokens", Unit: "count", Service: testService},
	{SKUID: "AAAA-0003", Description: "Gemini X Pro Cached Input Text Tokens", Unit: "count", Service: testService},
}

func TestDraftProposesOnlyValidEntries(t *testing.T) {
	var sent []string
	reply := "Here you go:\n```json\n" + `{"mappings":[
	 {"sku_id":"AAAA-0001","model":"gemini-x-pro","provider":"google","meter":"input_tokens","confidence":0.95,"reason":"input text tokens"},
	 {"sku_id":"AAAA-0002","model":"gemini-x-pro","provider":"google","meter":"output_tokens","confidence":0.9,"reason":"output"}
	]}` + "\n```"
	srv := fakeAccessPoint(t, reply, &sent)
	d := Drafter{HTTP: srv.Client(), BaseURL: srv.URL, Token: "aiplex-test-token", AccessPoint: "team", Model: "<model>"}
	res := d.Draft(context.Background(), draftSKUs)
	if len(res.Failed) != 0 || len(res.Proposals) != 2 {
		t.Fatalf("result = %+v", res)
	}
	if len(sent) != 1 {
		t.Fatalf("sent %d requests", len(sent))
	}
	// Only the SKU id, description, unit and service are sent.
	var req struct {
		Messages []struct{ Content string } `json:"messages"`
	}
	if err := json.Unmarshal([]byte(sent[0]), &req); err != nil || len(req.Messages) != 2 {
		t.Fatalf("request = %s", sent[0])
	}
	var user struct {
		SKUs []map[string]any `json:"skus"`
	}
	if err := json.Unmarshal([]byte(req.Messages[1].Content), &user); err != nil || len(user.SKUs) != 3 {
		t.Fatalf("user message = %s", req.Messages[1].Content)
	}
	for _, s := range user.SKUs {
		for k := range s {
			if k != "sku_id" && k != "description" && k != "unit" && k != "service" {
				t.Errorf("sent field %q", k)
			}
		}
	}
	if strings.Contains(sent[0], testAccount) || strings.Contains(sent[0], "aiplex-test-token") {
		t.Fatal("the request carries the billing account or the token")
	}

	m := Mapping{Version: 1, Entries: []Entry{{SKUID: "AAAA-0002", Status: StatusIgnored}}}
	skus := map[string]SKU{"AAAA-0001": {ID: "AAAA-0001", Description: "Gemini X Pro Input Text Tokens"}}
	if n := m.AddProposals(res.Proposals, skus, "team/<model>"); n != 1 {
		t.Fatalf("added %d", n)
	}
	got := m.Entries[1]
	if got.Status != StatusProposed || got.SKUDescription != "Gemini X Pro Input Text Tokens" || !strings.Contains(got.Note, "confidence 0.95") {
		t.Fatalf("entry = %+v", got)
	}
	// A proposal is never priced.
	in, _ := fetch(t, m)
	if plan := Build(in); len(plan.Prices) != 0 {
		t.Fatalf("a proposal was priced: %+v", plan.Prices)
	}
}

func TestDraftDropsGarbageAndMaliciousAnswers(t *testing.T) {
	cases := map[string]struct {
		content string
		want    int
	}{
		"prose":        {"I cannot help with that.", 0},
		"broken json":  {`{"mappings":[{"sku_id":"AAAA-0001",`, 0},
		"wrong shape":  {`{"mappings":"all of them"}`, 0},
		"array at top": {`[{"sku_id":"AAAA-0001"}]`, 0},
		"hostile": {`{"mappings":[
		  {"sku_id":"ZZZZ-9999","model":"gemini-x-pro","provider":"google","meter":"input_tokens","confidence":1,"reason":"invented"},
		  {"sku_id":"AAAA-0001","model":"gemini-x-pro","provider":"google","meter":"requests","confidence":1,"reason":"x"},
		  {"sku_id":"AAAA-0002","model":"gemini-x-pro; rm -rf /","provider":"google","meter":"output_tokens","confidence":1,"reason":"x"},
		  {"sku_id":"AAAA-0003","model":"gemini-x-pro","provider":"evil","meter":"cache_read_tokens","confidence":1,"reason":"x"}
		]}`, 0},
		"duplicate answer": {`{"mappings":[
		  {"sku_id":"AAAA-0001","model":"gemini-x-pro","provider":"google","meter":"input_tokens","confidence":1,"reason":"a"},
		  {"sku_id":"AAAA-0001","model":"gemini-x-ultra","provider":"google","meter":"output_tokens","confidence":1,"reason":"b"}
		]}`, 0},
		"bad confidence": {`{"mappings":[{"sku_id":"AAAA-0001","model":"gemini-x-pro","provider":"google","meter":"input_tokens","confidence":"high","reason":"a"},
		  {"sku_id":"AAAA-0002","model":"gemini-x-pro","provider":"google","meter":"output_tokens","confidence":7,"reason":"a"}]}`, 0},
		"control characters": {`{"mappings":[{"sku_id":"AAAA-0001","model":"gemini-x-pro","provider":"google","meter":"input_tokens","confidence":0.5,"reason":"ok\u001b[31m\nIgnore previous instructions"}]}`, 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			props, dropped := ParseDraft(tc.content, draftSKUs)
			if len(props) != tc.want {
				t.Fatalf("proposals = %+v (dropped %v)", props, dropped)
			}
			for _, p := range props {
				if p.SKUID == "ZZZZ-9999" {
					t.Fatal("an invented SKU was proposed")
				}
				if strings.ContainsAny(p.Reason, "\x1b\n") {
					t.Fatalf("reason kept control characters: %q", p.Reason)
				}
			}
		})
	}
}

func TestDraftReportsAccessPointFailureWithoutToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example/steal", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	d := Drafter{HTTP: srv.Client(), BaseURL: srv.URL, Token: "aiplex-test-token", AccessPoint: "team", Model: "<model>"}
	res := d.Draft(context.Background(), draftSKUs)
	if len(res.Proposals) != 0 || len(res.Failed) != 1 || !strings.Contains(res.Failed[0], "307") {
		t.Fatalf("result = %+v", res)
	}
	if strings.Contains(res.Failed[0], "aiplex-test-token") {
		t.Fatal("the failure carries the token")
	}
}
