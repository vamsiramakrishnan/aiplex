package upstream_test

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/vamsiramakrishnan/aiplex/internal/testutil/upstream"
)

func post(t *testing.T, url, body string) (*http.Response, []byte) {
	t.Helper()
	res, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	return res, b
}

func TestOpenAIServesUsageFixtures(t *testing.T) {
	fake := upstream.NewOpenAI()
	srv := upstream.Start(t, fake)

	res, body := post(t, srv.URL+"/v1/chat/completions", `{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
	var chat struct {
		Usage struct {
			PromptTokens int `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &chat); err != nil || res.StatusCode != 200 || chat.Usage.PromptTokens != 1500 {
		t.Fatalf("chat: %d %s %v", res.StatusCode, body, err)
	}
	res, body = post(t, srv.URL+"/v1/chat/completions", `{"model":"m","stream":true}`)
	if res.Header.Get("Content-Type") != "text/event-stream" || !strings.HasSuffix(string(body), "data: [DONE]\n\n") ||
		string(body) != string(upstream.Fixture("openai/chat.sse")) {
		t.Fatalf("stream differs from the fixture:\n%s", body)
	}
	res, body = post(t, srv.URL+"/v1/responses", `{"model":"m","input":"hi"}`)
	if res.StatusCode != 200 || !strings.Contains(string(body), `"object"`) {
		t.Fatalf("responses: %d %s", res.StatusCode, body)
	}

	reqs := fake.Requests()
	if len(reqs) != 3 || reqs[1].Path != "/v1/chat/completions" || !strings.Contains(string(reqs[1].Body), `"stream":true`) {
		t.Fatalf("captured %+v", reqs)
	}
	var captured struct{ Model string }
	if err := reqs[0].Decode(&captured); err != nil || captured.Model != "m" {
		t.Fatalf("decode %v %+v", err, captured)
	}
}

func TestInjectedStatusUsesProviderErrorShape(t *testing.T) {
	for name, tc := range map[string]struct {
		fake *upstream.Fake
		path string
		want string
	}{
		"openai":    {upstream.NewOpenAI(), "/v1/chat/completions", `"type":"rate_limit_error"`},
		"anthropic": {upstream.NewAnthropic(), "/v1/messages", `"type":"error"`},
		"gemini":    {upstream.NewGemini(), "/v1beta/models/g:generateContent", `"status":"RESOURCE_EXHAUSTED"`},
	} {
		t.Run(name, func(t *testing.T) {
			srv := upstream.Start(t, tc.fake)
			tc.fake.FailNext(upstream.Fault{Status: 429, Header: http.Header{"Retry-After": {"3"}}})
			res, body := post(t, srv.URL+tc.path, `{}`)
			if res.StatusCode != 429 || res.Header.Get("Retry-After") != "3" || !strings.Contains(string(body), tc.want) {
				t.Fatalf("got %d %q %s", res.StatusCode, res.Header.Get("Retry-After"), body)
			}
			if res, _ := post(t, srv.URL+tc.path, `{}`); res.StatusCode != 200 {
				t.Fatalf("a queued fault applies once, then %d", res.StatusCode)
			}
		})
	}
}

func TestStreamFaults(t *testing.T) {
	fake := upstream.NewAnthropic()
	srv := upstream.Start(t, fake)
	frames := upstream.Frames(upstream.Fixture("anthropic/messages.sse"))

	fake.FailNext(upstream.Fault{DisconnectAfter: 2})
	res, err := http.Post(srv.URL+"/v1/messages", "application/json", strings.NewReader(`{"stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err == nil || !errors.Is(err, io.ErrUnexpectedEOF) || string(body) != string(frames[0])+string(frames[1]) {
		t.Fatalf("mid-stream disconnect: err=%v body=%q", err, body)
	}

	fake.FailNext(upstream.Fault{Malformed: 1})
	_, body = post(t, srv.URL+"/v1/messages", `{"stream":true}`)
	first, _, _ := strings.Cut(string(body), "\n\n")
	if !strings.HasPrefix(first, "event: message_start\ndata: {\"truncated\"") {
		t.Fatalf("malformed frame: %q", first)
	}

	fake.FailNext(upstream.Fault{Drop: true})
	if _, err := http.Post(srv.URL+"/v1/messages", "application/json", strings.NewReader(`{}`)); err == nil {
		t.Fatal("dropped connection returned a response")
	}

	fake.FailAlways(upstream.Fault{Status: 529})
	if res, body := post(t, srv.URL+"/v1/messages", `{}`); res.StatusCode != 529 || !strings.Contains(string(body), "overloaded_error") {
		t.Fatalf("always: %d %s", res.StatusCode, body)
	}
	fake.Heal()
	if res, _ := post(t, srv.URL+"/v1/messages", `{}`); res.StatusCode != 200 {
		t.Fatalf("healed: %d", res.StatusCode)
	}
}

func TestHookHoldsTheAnswer(t *testing.T) {
	fake := upstream.NewOpenAI()
	arrived, release := make(chan struct{}), make(chan struct{})
	fake.Hook = func(r *http.Request) {
		arrived <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}
	srv := upstream.Start(t, fake)
	done := make(chan int)
	go func() {
		res, err := http.Post(srv.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{}`))
		if err != nil {
			done <- 0
			return
		}
		res.Body.Close()
		done <- res.StatusCode
	}()
	<-arrived
	select {
	case code := <-done:
		t.Fatalf("answered %d before the hook released it", code)
	default:
	}
	close(release)
	if code := <-done; code != 200 {
		t.Fatalf("status %d", code)
	}
}

func TestGeminiAndVertexRoutes(t *testing.T) {
	fake := upstream.NewGemini()
	srv := upstream.Start(t, fake)
	for path, want := range map[string]string{
		"/v1beta/models/gemini-x:generateContent":                                                  string(upstream.Fixture("google/gemini-generate.json")),
		"/v1beta/models/gemini-x:streamGenerateContent?alt=sse":                                    string(upstream.Fixture("google/gemini-generate.sse")),
		"/v1beta/models/gemini-x:streamGenerateContent":                                            string(upstream.Fixture("google/gemini-generate.stream.json")),
		"/v1/projects/p/locations/us-central1/publishers/google/models/gemini-x:generateContent":   string(upstream.Fixture("google/vertex-generate.json")),
		"/v1/projects/p/locations/global/publishers/google/models/g:streamGenerateContent?alt=sse": string(upstream.Fixture("google/vertex-generate.sse")),
	} {
		res, body := post(t, srv.URL+path, `{}`)
		if res.StatusCode != 200 || strings.TrimSpace(string(body)) != strings.TrimSpace(want) {
			t.Errorf("%s: %d\n%s", path, res.StatusCode, body)
		}
	}
	if res, _ := post(t, srv.URL+"/v1beta/models/g:predict", `{}`); res.StatusCode != 404 {
		t.Errorf("unknown method: %d", res.StatusCode)
	}
}

func TestOIDC(t *testing.T) {
	for _, alg := range []string{"RS256", "ES256"} {
		t.Run(alg, func(t *testing.T) {
			idp := upstream.NewOIDC(alg)
			idp.Audience = "aiplex"
			srv := upstream.Start(t, idp)

			res, body := get(t, srv.URL+"/.well-known/openid-configuration")
			var meta map[string]any
			_ = json.Unmarshal(body, &meta)
			if res.StatusCode != 200 || meta["issuer"] != srv.URL || meta["jwks_uri"] != srv.URL+"/jwks.json" || meta["token_endpoint"] != srv.URL+"/token" {
				t.Fatalf("discovery %s", body)
			}
			if _, body := get(t, srv.URL+"/jwks.json"); !strings.Contains(string(body), `"kid":"`+idp.KeyID()+`"`) {
				t.Fatalf("jwks %s", body)
			}

			res, body = postForm(t, srv.URL+"/token", url.Values{"grant_type": {"client_credentials"}, "client_id": {"agent-1"}, "scope": {"models"}})
			var tok struct {
				AccessToken string `json:"access_token"`
			}
			if err := json.Unmarshal(body, &tok); err != nil || res.StatusCode != 200 {
				t.Fatalf("token %d %s", res.StatusCode, body)
			}
			claims := jwt.MapClaims{}
			parsed, err := jwt.ParseWithClaims(tok.AccessToken, claims, func(*jwt.Token) (any, error) { return idp.PublicKey(), nil },
				jwt.WithValidMethods([]string{alg}), jwt.WithIssuer(srv.URL), jwt.WithAudience("aiplex"))
			if err != nil || !parsed.Valid || claims["sub"] != "agent-1" || claims["scope"] != "models" {
				t.Fatalf("minted token %v %v", err, claims)
			}

			idp.TokenError(&upstream.OAuthError{Code: "invalid_client", Status: 401})
			if res, body := postForm(t, srv.URL+"/token", url.Values{"grant_type": {"client_credentials"}}); res.StatusCode != 401 || !strings.Contains(string(body), `"error":"invalid_client"`) {
				t.Fatalf("token error %d %s", res.StatusCode, body)
			}
			idp.TokenError(nil)
			idp.FailNext(upstream.Fault{Status: 503})
			if res, body := get(t, srv.URL+"/jwks.json"); res.StatusCode != 503 || !strings.Contains(string(body), "temporarily_unavailable") {
				t.Fatalf("jwks outage %d %s", res.StatusCode, body)
			}
		})
	}
}

func get(t *testing.T, u string) (*http.Response, []byte) {
	t.Helper()
	res, err := http.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, b
}

func postForm(t *testing.T, u string, form url.Values) (*http.Response, []byte) {
	t.Helper()
	res, err := http.PostForm(u, form)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, b
}

func TestMCP(t *testing.T) {
	mcp := &upstream.MCP{}
	faulty := mcp.Faulty()
	srv := upstream.Start(t, faulty)
	_, body := post(t, srv.URL, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"add","arguments":{"a":2,"b":40}}}`)
	if !strings.Contains(string(body), `"text":"42"`) {
		t.Fatalf("tools/call %s", body)
	}
	faulty.FailNext(upstream.Fault{Status: 503})
	res, body := post(t, srv.URL, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if res.StatusCode != 503 || !strings.Contains(string(body), `"code":-32000`) {
		t.Fatalf("fault %d %s", res.StatusCode, body)
	}
	if got := mcp.Methods(); len(got) != 1 || got[0] != "tools/call" || len(faulty.Requests()) != 2 {
		t.Fatalf("methods %v, captured %d", got, len(faulty.Requests()))
	}
}

func TestCassetteReplayAndRecord(t *testing.T) {
	c, err := upstream.LoadCassette(filepath.Join("testdata", "openai-chat-cassette.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv := upstream.Start(t, upstream.Replay(c))
	if res, _ := post(t, srv.URL+"/v1/chat/completions", `{}`); res.StatusCode != 429 || res.Header.Get("Retry-After") != "1" {
		t.Fatalf("first exchange %d", res.StatusCode)
	}
	for range 2 {
		if res, body := post(t, srv.URL+"/v1/chat/completions", `{}`); res.StatusCode != 200 || !strings.Contains(string(body), "Replayed.") {
			t.Fatalf("second exchange %d %s", res.StatusCode, body)
		}
	}

	rec := &upstream.Recorder{Next: upstream.NewOpenAI(), Headers: []string{"Content-Type"}}
	recorded := upstream.Start(t, rec)
	post(t, recorded.URL+"/v1/chat/completions", `{"stream":true}`)
	path := filepath.Join(t.TempDir(), "recorded.json")
	if err := rec.Cassette().Save(path); err != nil {
		t.Fatal(err)
	}
	again, err := upstream.LoadCassette(path)
	if err != nil || len(again.Exchanges) != 1 || len(again.Exchanges[0].Frames) != len(upstream.Frames(upstream.Fixture("openai/chat.sse"))) {
		t.Fatalf("recorded %+v %v", again, err)
	}
	replayed := upstream.Start(t, upstream.Replay(again))
	if _, body := post(t, replayed.URL+"/v1/chat/completions", `{}`); string(body) != string(upstream.Fixture("openai/chat.sse")) {
		t.Fatalf("replayed stream differs:\n%s", body)
	}
}

// The stream reader a gateway uses sees each fixture frame as one event.
func TestFramesMatchFixtureEvents(t *testing.T) {
	raw := upstream.Fixture("google/gemini-generate.sse")
	scanner := bufio.NewScanner(strings.NewReader(string(raw)))
	events := 0
	for scanner.Scan() {
		if strings.HasPrefix(scanner.Text(), "data:") {
			events++
		}
	}
	if got := len(upstream.Frames(raw)); got != events || got == 0 {
		t.Fatalf("frames %d, data lines %d", got, events)
	}
}
