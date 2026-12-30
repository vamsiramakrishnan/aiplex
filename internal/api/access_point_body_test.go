package api

import (
	"net/http"
	"strings"
	"testing"
)

// The refusals of a body that cannot be read for its model, through the router.
func TestModelBodyRefusals(t *testing.T) {
	f := newRouteFixture(t)
	f.model(AccessPointModel{Name: "m", Backends: backends("a/m")})
	const ambiguous = "request body must be one unambiguous JSON object"
	const unnamed = "request body must name a model"
	for _, c := range []struct{ name, body, message string }{
		{"empty", ``, ambiguous},
		{"truncated", `{"model":"m","messages":[`, ambiguous},
		{"trailing data", `{"model":"m"}{}`, ambiguous},
		{"duplicate model", `{"model":"m","model":"m"}`, ambiguous},
		{"case variant model", `{"model":"m","Model":"m"}`, ambiguous},
		{"escaped duplicate", `{"model":"m","mod\u0065l":"m"}`, ambiguous},
		{"nested duplicate", `{"model":"m","a":{"b":1,"b":2}}`, ambiguous},
		{"too deep", `{"model":"m","a":` + strings.Repeat("[", 200) + strings.Repeat("]", 200) + `}`, ambiguous},
		{"array root", `[{"model":"m"}]`, unnamed},
		{"string root", `"m"`, unnamed},
		{"null root", `null`, unnamed},
		{"no model", `{}`, unnamed},
		{"null model", `{"model":null}`, unnamed},
		{"empty model", `{"model":""}`, unnamed},
		{"number model", `{"model":1}`, unnamed},
		{"object model", `{"model":{"name":"m"}}`, unnamed},
		{"array model", `{"model":["m"]}`, unnamed},
	} {
		w := f.chat(c.body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"invalid_request"`) || !strings.Contains(w.Body.String(), c.message) {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body)
		}
	}
}

func TestBodyModelAndStatefulRequest(t *testing.T) {
	// The model field folds case, as encoding/json struct fields do.
	for body, want := range map[string]string{`{"model":"m"}`: "m", `{"Model":"m"}`: "m", ` {"MODEL":"a\u002fb"} `: "a/b"} {
		if got, err := bodyModel([]byte(body)); err != nil || got != want {
			t.Errorf("bodyModel(%s) = %q, %v", body, got, err)
		}
	}
	for _, c := range []struct {
		protocol, body string
		want           bool
	}{
		{WireOpenAIChat, `{"model":"m","messages":[]}`, false},
		{WireOpenAIChat, `[1]`, false},
		{WireOpenAIChat, `{"conversation":null}`, false},
		{WireOpenAIChat, `{"Conversation":"c"}`, false},
		{WireOpenAIChat, `{"previous_response_id":"r"}`, true},
		{WireOpenAIChat, `{"conversation":{"id":"c"}}`, true},
		{WireOpenAIChat, `{"container":[1]}`, true},
		{WireOpenAIChat, `{"cached_content":false}`, true},
		{WireOpenAIResponses, `{"model":"m"}`, true},
		{WireOpenAIResponses, `{"store": false }`, false},
		{WireOpenAIResponses, `{"store":null}`, true},
		{WireOpenAIResponses, `{"store":"false"}`, true},
		{WireOpenAIResponses, `[1]`, false},
		{WireOpenAIResponses, `null`, true},
	} {
		if got := statefulRequest(c.protocol, []byte(c.body)); got != c.want {
			t.Errorf("statefulRequest(%s, %s) = %v", c.protocol, c.body, got)
		}
	}
}

// A decode answers only for the bytes it came from.
func TestStatefulBodyDecodesOtherBytesAgain(t *testing.T) {
	_, decoded, err := decodeRequestBody([]byte(`{"model":"m","previous_response_id":"r"}`))
	if err != nil {
		t.Fatal(err)
	}
	if statefulBody(WireOpenAIChat, []byte(`{"model":"m","previous_response_id":null}`), decoded) {
		t.Error("the decode of other bytes was reused")
	}
	if !statefulBody(WireOpenAIChat, decoded.data, decoded) {
		t.Error("the decoded request is stateful")
	}
}
