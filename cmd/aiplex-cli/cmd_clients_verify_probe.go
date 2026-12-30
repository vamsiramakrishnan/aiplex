package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/vamsiramakrishnan/aiplex/pkg/cliconfig"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

var clientVerifyEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// clientVerifyProbe builds the one small model request `clients verify` sends
// for a registration. It sends nothing and sets no Authorization header.
func clientVerifyProbe(reg aiplex.ClientRegistration, c *aiplex.AccessPointConnect, model string) (*http.Request, error) {
	if reg.Mode != "gateway" && reg.Mode != "gateway-bridge" {
		return nil, fmt.Errorf("client verification supports modes gateway and gateway-bridge, not %q", reg.Mode)
	}
	if reg.DestinationRef == "" || c == nil || c.AccessPointID != reg.DestinationRef {
		return nil, fmt.Errorf("no connection details for the registration's access point %q", reg.DestinationRef)
	}
	if model == "" {
		model = reg.ModelID
	}
	family, path, body, err := clientVerifyWire(reg.Protocol, model)
	if err != nil {
		return nil, err
	}
	base := c.BaseURLs[family]
	if base == "" {
		return nil, fmt.Errorf("access point %q has no %s base URL for protocol %s", reg.DestinationRef, family, reg.Protocol)
	}
	if model == "" {
		return nil, fmt.Errorf("the registration names no model; pass --model")
	}
	// The URL is not echoed: it may carry credentials.
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("the %s base URL must be an absolute URL without userinfo, query or fragment", family)
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopbackURL(base)) {
		return nil, fmt.Errorf("refusing to send a credential to the %s base URL: it must be https, or http on a loopback host", family)
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(base, "/")+path, bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("build the %s request: invalid URL", reg.Protocol)
	}
	req.Header.Set("Content-Type", "application/json")
	if reg.Protocol == clientplex.Messages {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	return req, nil
}

// clientVerifyWire maps a protocol to its base URL family, request path and body.
func clientVerifyWire(protocol, model string) (family, path string, body map[string]any, err error) {
	messages := []any{map[string]any{"role": "user", "content": "ping"}}
	switch protocol {
	case clientplex.Messages:
		return "anthropic", "/v1/messages", map[string]any{"model": model, "max_tokens": 1, "messages": messages}, nil
	case clientplex.Responses:
		return "openai", "/responses", map[string]any{"model": model, "input": "ping", "max_output_tokens": 16}, nil
	case clientplex.OpenAIChat:
		return "openai", "/chat/completions", map[string]any{"model": model, "max_tokens": 1, "messages": messages}, nil
	case clientplex.GenAI:
		return "genai", "/v1beta/models/" + url.PathEscape(model) + ":generateContent", map[string]any{
			"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "ping"}}}},
			"generationConfig": map[string]any{"maxOutputTokens": 1},
		}, nil
	}
	return "", "", nil, fmt.Errorf("client verification does not support protocol %q", protocol)
}

// clientVerifyCredential returns the client's token from the one source the
// operator names. There is no fallback, and nothing the registration names
// (credential_env, token_helper) is read or run.
func clientVerifyCredential(envName, contextName, apiURL string) (string, error) {
	if (envName == "") == (contextName == "") {
		return "", usageError("pass exactly one of --credential-env or --credential-context")
	}
	if envName != "" {
		// An invalid name is not echoed: it may be a token passed by mistake.
		if !clientVerifyEnvName.MatchString(envName) {
			return "", usageError("--credential-env takes the name of an environment variable, not its value")
		}
		value := os.Getenv(envName)
		if value == "" {
			return "", usageError(fmt.Sprintf("environment variable %s is empty or not set", envName))
		}
		return value, nil
	}
	cfg, err := cliconfig.Load()
	if err != nil {
		return "", usageError("cannot read CLI settings", "Run aiplex config check.")
	}
	ctx := cfg.Contexts[contextName]
	if ctx == nil {
		return "", usageError(fmt.Sprintf("context %q is not defined", contextName))
	}
	// A stored token is only sent to the deployment it was issued for.
	if !matchesContextURL(ctx, apiURL) {
		return "", usageError(fmt.Sprintf("context %q is for another API URL than the one in use", contextName))
	}
	creds, err := cliconfig.LoadCredentials()
	if err != nil {
		return "", usageError("cannot read stored credentials", "Run aiplex config check.")
	}
	entry := creds.GetToken(contextName)
	if entry == nil || entry.AccessToken == "" {
		return "", usageError(fmt.Sprintf("no token stored for context %q", contextName))
	}
	return entry.AccessToken, nil
}
