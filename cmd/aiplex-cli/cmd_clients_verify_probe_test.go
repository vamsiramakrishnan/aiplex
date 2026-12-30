package main

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

func clientVerifyProbeFixture(protocol string) (aiplex.ClientRegistration, *aiplex.AccessPointConnect) {
	return aiplex.ClientRegistration{ID: "dev", Mode: "gateway", Protocol: protocol, DestinationRef: "models", ModelID: "reg-model"},
		&aiplex.AccessPointConnect{AccessPointID: "models", BaseURLs: map[string]string{
			"anthropic": "https://gw.example/ap/models",
			"openai":    "https://gw.example/ap/models/v1",
			"genai":     "https://gw.example/ap/models",
		}}
}

func TestClientVerifyProbeByProtocol(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, mode, model, url, body, version string
	}{
		{"anthropic", clientplex.Messages, "gateway", "", "https://gw.example/ap/models/v1/messages",
			`{"model":"reg-model","max_tokens":1,"messages":[{"role":"user","content":"ping"}]}`, "2023-06-01"},
		{"responses", clientplex.Responses, "gateway-bridge", "", "https://gw.example/ap/models/v1/responses",
			`{"model":"reg-model","input":"ping","max_output_tokens":16}`, ""},
		{"chat with model flag", clientplex.OpenAIChat, "gateway", "flag-model", "https://gw.example/ap/models/v1/chat/completions",
			`{"model":"flag-model","max_tokens":1,"messages":[{"role":"user","content":"ping"}]}`, ""},
		{"genai", clientplex.GenAI, "gateway", "pub/gem", "https://gw.example/ap/models/v1beta/models/pub%2Fgem:generateContent",
			`{"contents":[{"role":"user","parts":[{"text":"ping"}]}],"generationConfig":{"maxOutputTokens":1}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, connect := clientVerifyProbeFixture(tc.protocol)
			reg.Mode = tc.mode
			req, err := clientVerifyProbe(reg, connect, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			if req.Method != http.MethodPost || req.URL.String() != tc.url {
				t.Errorf("got %s %s, want POST %s", req.Method, req.URL, tc.url)
			}
			if got := req.Header.Get("anthropic-version"); got != tc.version {
				t.Errorf("anthropic-version = %q, want %q", got, tc.version)
			}
			if req.Header.Get("Authorization") != "" {
				t.Error("the probe must not set Authorization")
			}
			raw, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.body), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("body = %s, want %s", raw, tc.body)
			}
		})
	}
}

func TestClientVerifyProbeRefusals(t *testing.T) {
	type edit func(*aiplex.ClientRegistration, *aiplex.AccessPointConnect)
	base := func(u string) edit {
		return func(_ *aiplex.ClientRegistration, c *aiplex.AccessPointConnect) { c.BaseURLs["openai"] = u }
	}
	for _, tc := range []struct {
		name string
		edit edit
		want string
	}{
		{"direct mode", func(r *aiplex.ClientRegistration, _ *aiplex.AccessPointConnect) { r.Mode = "direct" }, "mode"},
		{"no destination", func(r *aiplex.ClientRegistration, c *aiplex.AccessPointConnect) {
			r.DestinationRef, c.AccessPointID = "", ""
		}, "access point"},
		{"access point mismatch", func(_ *aiplex.ClientRegistration, c *aiplex.AccessPointConnect) { c.AccessPointID = "other" }, "access point"},
		{"unknown protocol", func(r *aiplex.ClientRegistration, _ *aiplex.AccessPointConnect) {
			r.Protocol = clientplex.VertexAnthropic
		}, clientplex.VertexAnthropic},
		{"missing base URL", func(_ *aiplex.ClientRegistration, c *aiplex.AccessPointConnect) { delete(c.BaseURLs, "openai") }, clientplex.OpenAIChat},
		{"http non-loopback", base("http://gw.example/v1"), "https"},
		{"other scheme on loopback", base("ftp://localhost/v1"), "https"},
		{"userinfo", base("https://user:hunter2@gw.example/v1"), "userinfo"},
		{"query", base("https://gw.example/v1?key=hunter2"), "query"},
		{"no host", base("/ap/models/v1"), "absolute"},
		{"no model", func(r *aiplex.ClientRegistration, _ *aiplex.AccessPointConnect) { r.ModelID = "" }, "--model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, connect := clientVerifyProbeFixture(clientplex.OpenAIChat)
			tc.edit(&reg, connect)
			req, err := clientVerifyProbe(reg, connect, "")
			if err == nil || req != nil {
				t.Fatalf("want a refusal, got request %v, error %v", req, err)
			}
			if !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("error = %q, want it to mention %q and no secret", err, tc.want)
			}
		})
	}
	reg, connect := clientVerifyProbeFixture(clientplex.OpenAIChat)
	connect.BaseURLs["openai"] = "http://127.0.0.1:8080/ap/models/v1"
	if _, err := clientVerifyProbe(reg, connect, ""); err != nil {
		t.Errorf("loopback http must be allowed: %v", err)
	}
}

func TestClientVerifyCredential(t *testing.T) {
	const api, secret = "https://api.example", "client-secret-token"
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("AIPLEX_TOKEN", "operator-token")
	t.Setenv("CLIENT_TOK", secret)
	t.Setenv("EMPTY_TOK", "")
	cfg := &cliconfig.Config{Contexts: map[string]*cliconfig.Context{
		"client": {Name: "client", URL: api + "/"},
		"other":  {Name: "other", URL: "https://elsewhere.example"},
		"bare":   {Name: "bare", URL: api},
	}}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	creds := &cliconfig.Credentials{Tokens: map[string]*cliconfig.TokenEntry{
		"client": {AccessToken: secret},
		"other":  {AccessToken: secret},
	}}
	if err := creds.Save(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, env, context, want, wantErr string
	}{
		{name: "env", env: "CLIENT_TOK", want: secret},
		{name: "context", context: "client", want: secret},
		{name: "empty env", env: "EMPTY_TOK", wantErr: "EMPTY_TOK"},
		{name: "neither", wantErr: "exactly one"},
		{name: "both", env: "CLIENT_TOK", context: "client", wantErr: "exactly one"},
		{name: "token as name", env: "eyJ0.client-secret-token.sig", wantErr: "name of an environment variable"},
		{name: "unknown context", context: "missing", wantErr: "not defined"},
		{name: "context with another URL", context: "other", wantErr: "another API URL"},
		{name: "context without token", context: "bare", wantErr: "no token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := clientVerifyCredential(tc.env, tc.context, api)
			if tc.wantErr == "" {
				if err != nil || got != tc.want {
					t.Fatalf("got %q, %v", got, err)
				}
				return
			}
			if err == nil || got != "" || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got %q, %v; want an error mentioning %q", got, err, tc.wantErr)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error holds the token: %v", err)
			}
		})
	}
}
