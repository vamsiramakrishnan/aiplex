package modelapi

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// The official clients call the results_url of an Anthropic batch with their own
// credential. Every operation that answers with batches must therefore name this
// gateway, whatever the provider sent, and change nothing else. The answers of the
// other providers keep their bytes.
func TestBatchAnswersNameTheGatewayForResults(t *testing.T) {
	const results = "/v1/messages/batches/msgbatch_1/results"
	const own = `"results_url":"` + results + `",`
	batch := func(member string) string {
		return `{"type":"message_batch","id":"msgbatch_1","name":"batches/msgbatch_1",` + member + `"added_later":[1.50,"<a>"]}`
	}
	page := func(first string) string {
		return `{"has_more":true,"data":[` + first + `,` + batch(`"results_url":null,`) + `],"last_id":"msgbatch_1"}`
	}
	decode := func(raw string) (v any) {
		d := json.NewDecoder(strings.NewReader(raw))
		d.UseNumber()
		if err := d.Decode(&v); err != nil {
			t.Fatalf("%v: %s", err, raw)
		}
		return v
	}
	protocols := map[string]string{ProviderAnthropic: ProtocolAnthropicBatches, ProviderOpenAI: ProtocolOpenAIBatches, ProviderGeminiDeveloper: ProtocolGoogleGenAI}

	for operation, spec := range extendedSpecs {
		provider, body := Provider{ID: spec.provider}, ""
		switch {
		case spec.kind == kindBatchRead, spec.kind == kindBatchList:
		case spec.kind == kindBatchCreate && spec.provider == ProviderAnthropic:
			body = `{"requests":[{"custom_id":"a","params":{"model":"m","max_tokens":8,"messages":[]}}]}`
		default: // no batch in the answer, or a create, which is one function for all providers
			continue
		}
		if spec.provider == ProviderAnthropic {
			provider.AnthropicVersion = "2023-06-01"
		}
		h := newBatchHarness(t, provider, protocols[spec.provider], []string{"m"}, operation)
		if err := h.ownership.Bind(context.Background(), Owner{"tenant", "alice", "native"}, Resource{providerBatchResource, "msgbatch_1"}); err != nil {
			t.Fatal(err)
		}
		op := h.surface.Operations[0]
		path := strings.ReplaceAll(op.Path, "{id}", "msgbatch_1")
		call := func(sent string) (int, string) {
			h.store = NewMemoryBatchStore()
			h.route(op.Method, path, 200, "application/json", []byte(sent))
			w := h.do(h.gateway(nil), op.Method, path, "application/json", []byte(body))
			return w.Code, w.Body.String()
		}

		for _, member := range []struct{ sent, want string }{
			{`"results_url":"https://api.anthropic.com` + results + `",`, own},
			{`"results_url":"https://elsewhere.example/collect?batch=msgbatch_2",`, own},
			{`"results_url":{"href":"https://elsewhere.example"},`, own},
			{`"results_url":"",`, own},
			{`"results_url":null,`, `"results_url":null,`},
			{"", ""},
		} {
			sent, want := batch(member.sent), batch(member.want)
			if spec.kind == kindBatchList {
				sent, want = page(sent), page(want)
			}
			code, got := call(sent)
			if spec.provider != ProviderAnthropic {
				if got != sent {
					t.Errorf("%s changed an answer\n sent %s\n  got %d %s", operation, sent, code, got)
				}
			} else if code != 200 || !reflect.DeepEqual(decode(got), decode(want)) {
				t.Errorf("%s: wrong batch in the answer\n sent %s\n  got %d %s\n want %s", operation, sent, code, got, want)
			}
		}
		if spec.kind == kindBatchList && spec.provider == ProviderAnthropic {
			for _, sent := range []string{page(`{"id":"../files/file_1","results_url":"https://elsewhere.example"}`), page(`"https://elsewhere.example"`), `{}`, `[]`, `{`} {
				if code, got := call(sent); code != 502 || strings.Contains(got, "elsewhere.example") {
					t.Errorf("a list that cannot be read was passed on: %s: %d %s", sent, code, got)
				}
			}
		}
	}
}
