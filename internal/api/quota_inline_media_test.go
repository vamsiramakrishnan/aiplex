package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	inlineTestImage = `{"inlineData":{"mimeType":"image/png","data":"iVBORw0KGgo="}}`
	inlineTestPDF   = `{"inline_data":{"mime_type":"application/pdf","data":"JVBERi0="}}`
)

// An image or a PDF in a turn or in a tool result is admitted and settled with the
// input tokens that the provider reports for it.
func TestInlineMediaSettlesAsInput(t *testing.T) {
	for _, test := range []struct {
		name, parts string
		code        int
	}{
		{"image", inlineTestImage + `,{"text":"what is this"}`, 200},
		{"PDF", inlineTestPDF + `,{"text":"summarise"}`, 200},
		{"image in a tool result", `{"functionResponse":{"name":"read_file","response":{"result":"see image"},"parts":[` + inlineTestImage + `,{"text":"a chart"}]}}`, 200},
		{"image with a thought signature", `{"inlineData":{"mimeType":"image/webp","data":"UklGRg=="},"thoughtSignature":"c2ln"}`, 200},
		{"audio", `{"inlineData":{"mimeType":"audio/wav","data":"UklGRg=="}}`, 400},
		{"audio in a tool result", `{"functionResponse":{"name":"read_file","response":{"result":"ok"},"parts":[{"inlineData":{"mimeType":"audio/wav","data":"UklGRg=="}}]}}`, 400},
		{"no media type", `{"inlineData":{"data":"UklGRg=="}}`, 400},
		{"no data", `{"inlineData":{"mimeType":"image/png"}}`, 400},
		{"two spellings", `{"inlineData":{"mimeType":"image/png","mime_type":"image/png","data":"UklGRg=="}}`, 400},
		{"resolution of a part", `{"inlineData":{"mimeType":"image/png","data":"UklGRg=="},"mediaResolution":{"level":"MEDIA_RESOLUTION_ULTRA_HIGH"}}`, 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := inlineMediaFixture(t, test.name)
			w := httptest.NewRecorder()
			f.handler.NativeModel(w, f.request("generateContent", "media", `{"contents":[{"role":"user","parts":[`+test.parts+`]}],"generationConfig":{"maxOutputTokens":2}}`, false))
			if w.Code != test.code {
				t.Fatalf("status %d, want %d: %s", w.Code, test.code, w.Body.String())
			}
			if test.code != 200 {
				return
			}
			info := quotaHostModelAttempt(t, f, w.Header().Get("X-Aiplex-Attempt-ID"))
			if info.Decision.State != "settled" || info.Actual["uncached_input_tokens"] != 9 || info.Actual["usd"] != 9*2+3+3 {
				t.Fatalf("not settled at the input price: %s %v", info.Decision.State, info.Actual)
			}
		})
	}
	f := inlineMediaFixture(t, "system")
	w := httptest.NewRecorder()
	f.handler.NativeModel(w, f.request("generateContent", "media", `{"systemInstruction":{"parts":[`+inlineTestImage+`]},"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":2}}`, false))
	if w.Code != 400 {
		t.Errorf("an image in the system instruction got %d: %s", w.Code, w.Body.String())
	}
}

func inlineMediaFixture(t *testing.T, name string) *quotaHostModelFixture {
	return tokenProfileFixture(t, tokenProfileCase{name: name, profile: quotaProfileGeminiAgentic, operation: "models.generateContent", provider: "google", google: true,
		meters: map[string]int64{"uncached_input_tokens": 2, "cached_tokens": 1, "output_tokens": 3, "thought_tokens": 3},
		upstream: func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"OK"}]},"finishReason":"STOP"}],"modelVersion":"model-v1","usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":1,"thoughtsTokenCount":1,"totalTokenCount":11,"promptTokensDetails":[{"modality":"IMAGE","tokenCount":6},{"modality":"TEXT","tokenCount":3}]}}`)
		}})
}

// The size of an image says nothing about its tokens. A string that only looks like
// one counts like any other text.
func TestInlineImageIsNoTextInAnEstimate(t *testing.T) {
	data := strings.Repeat("iVBORw0KGgo=", 100_000) // 1.2 MB
	image := `{"inlineData":{"mimeType":"image/png","data":"` + data + `"}}`
	turn := func(parts string) string { return `{"contents":[{"role":"user","parts":[` + parts + `]}]}` }
	frame := func(parts string) int64 { return quotaTextTokens(quotaRequestText([]byte(turn(parts)))) }
	empty := frame(`{"inlineData":{"mimeType":"image/png","data":""}}`)
	for _, tc := range []struct {
		name, profile, body string
		want                int64
	}{
		{"image", quotaProfileGeminiAgentic, turn(image), empty + quotaImageTokens},
		{"two images", quotaProfileGeminiAgentic, turn(image + `,` + image), frame(`{"inlineData":{"mimeType":"image/png","data":""}},{"inlineData":{"mimeType":"image/png","data":""}}`) + 2*quotaImageTokens},
		{"snake case", quotaProfileGeminiAgentic, turn(`{"inline_data":{"mime_type":"image/png","data":"` + data + `"}}`), frame(`{"inline_data":{"mime_type":"image/png","data":""}}`) + quotaImageTokens},
		{"tool result", quotaProfileGeminiAgentic, turn(`{"functionResponse":{"name":"view","response":{},"parts":[` + image + `]}}`), frame(`{"functionResponse":{"name":"view","response":{},"parts":[{"inlineData":{"mimeType":"image/png","data":""}}]}}`) + quotaImageTokens},
		{"Cloud Code", quotaProfileGeminiAgentic, `{"model":"m","request":` + turn(image) + `}`, quotaTextTokens(quotaRequestText([]byte(`{"model":"m","request":`+turn(`{"inlineData":{"mimeType":"image/png","data":""}}`)+`}`))) + quotaImageTokens},
		{"PDF counts by size", quotaProfileGeminiAgentic, turn(`{"inlineData":{"mimeType":"application/pdf","data":"` + data + `"}}`), frame(`{"inlineData":{"mimeType":"application/pdf","data":"` + data + `"}}`)},
		{"text that looks like an image", quotaProfileGeminiAgentic, turn(`{"text":"{\"inlineData\":{\"mimeType\":\"image/png\",\"data\":\"` + data + `\"}}"}`), frame(`{"text":"{\"inlineData\":{\"mimeType\":\"image/png\",\"data\":\"` + data + `\"}}"}`)},
		{"tool result that looks like an image", quotaProfileGeminiAgentic, turn(`{"functionResponse":{"name":"view","response":` + image + `}}`), frame(`{"functionResponse":{"name":"view","response":` + image + `}}`)},
		{"no request", quotaProfileGeminiAgentic, `{"inlineData`, 3},
		{"other profile", quotaProfileGemini, turn(image), frame(image)},
	} {
		if got := quotaRequestTokens(tc.profile, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: %d tokens, want %d", tc.name, got, tc.want)
		}
	}
}
