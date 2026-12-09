package cloudagents

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/vamsiramakrishnan/aiplex/pkg/contracts"
)

func requestContext() contracts.RequestContext {
	return contracts.RequestContext{Version: "v1", TenantID: "t", PrincipalID: "person", RequestID: "r", ResourceID: "connection"}
}
func baseConnection(provider Provider, endpoint string) Connection {
	return Connection{ID: "connection", TenantID: "t", Provider: provider, Endpoint: endpoint, IdentityRef: "identity", ResourceID: "external-resource", GovernanceMode: "invocation"}
}
func allow(context.Context, Action) error { return nil }
func TestNativeProviderRequestsAndStreaming(t *testing.T) {
	tests := []struct {
		provider        Provider
		operation, path string
		configure       func(*Connection, *Invocation)
	}{
		{GoogleRuntime, "stream-query", "/v1/projects/p/locations/us-central1/reasoningEngines/123:streamQuery", func(c *Connection, in *Invocation) {
			c.ResourceID = "projects/p/locations/us-central1/reasoningEngines/123"
		}},
		{BedrockAgent, "invoke", "/agents/agent1/agentAliases/alias1/sessions/session1/text", func(c *Connection, in *Invocation) {
			c.AgentID = "agent1"
			c.AliasID = "alias1"
			c.Region = "us-east-1"
			in.SessionID = "session1"
		}},
		{AgentCoreRuntime, "invoke", "/runtimes/arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/agent1/invocations", func(c *Connection, in *Invocation) {
			c.ResourceID = "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/agent1"
			c.Region = "us-east-1"
			in.SessionID = strings.Repeat("s", 33)
		}},
		{FoundryAgent, "agent-responses", "/api/projects/project1/agents/agent1/endpoint/protocols/openai/responses", func(c *Connection, in *Invocation) {
			c.Project = "project1"
			c.AgentID = "agent1"
			c.APIVersion = "2025-05-01"
		}},
		{CopilotStudio, "send-activity", "/v3/directline/conversations/conversation1/activities", func(c *Connection, in *Invocation) { in.SessionID = "conversation1" }},
	}
	for _, test := range tests {
		t.Run(string(test.provider), func(t *testing.T) {
			arrived := make(chan struct{})
			release := make(chan struct{})
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				expectedPath := test.path
				if test.provider == BedrockAgent {
					expectedPath = strings.ReplaceAll(expectedPath, "session1", scopedSession("t", "person", "connection", "session1"))
				}
				if r.URL.Path != expectedPath {
					t.Errorf("path %s", r.URL.Path)
				}
				if r.Header.Get("Authorization") != "Bearer token" && !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
					t.Error("missing credential")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(200)
				_, _ = w.Write([]byte("first\n"))
				w.(http.Flusher).Flush()
				close(arrived)
				<-release
				_, _ = w.Write([]byte("last\n"))
			}))
			defer server.Close()
			c := baseConnection(test.provider, server.URL)
			in := Invocation{Operation: test.operation, Payload: []byte(`{"native":true}`)}
			test.configure(&c, &in)
			sessions := NewMemorySessionStore()
			_ = sessions.Bind(context.Background(), "t", "person", "connection", "conversation1")
			var credentials Authenticator = BearerCredentials{Token: func(context.Context) (string, error) { return "token", nil }}
			if c.Provider == BedrockAgent {
				credentials = SigV4Credentials{Source: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
					return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
				}), Region: c.Region, Service: "bedrock"}
			}
			invoker, e := NewInvoker(c, AuthorizeFunc(allow), server.Client(), credentials, WithSessionStore(sessions))
			if e != nil {
				t.Fatal(e)
			}
			response, e := invoker.Invoke(context.Background(), requestContext(), in)
			if e != nil {
				close(release)
				t.Fatal(e)
			}
			defer response.Body.Close()
			<-arrived
			buf := make([]byte, 6)
			if _, e = io.ReadFull(response.Body, buf); e != nil || string(buf) != "first\n" {
				t.Fatalf("stream buffered/changed: %s %v", buf, e)
			}
			close(release)
		})
	}
}
func TestAuthorizationPrecedesCredentialAndNetwork(t *testing.T) {
	calls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
	defer server.Close()
	credentials := 0
	v, e := NewInvoker(baseConnection(CopilotStudio, server.URL), AuthorizeFunc(func(context.Context, Action) error { return errors.New("denied") }), server.Client(), BearerCredentials{Token: func(context.Context) (string, error) { credentials++; return "token", nil }}, WithSessionStore(NewMemorySessionStore()))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = v.Invoke(context.Background(), requestContext(), Invocation{Operation: "start-conversation"}); e == nil || credentials != 0 || calls != 0 {
		t.Fatalf("authorization bypass %v %d %d", e, credentials, calls)
	}
	request := requestContext()
	request.TenantID = "other"
	if _, e = v.Invoke(context.Background(), request, Invocation{Operation: "start-conversation"}); e == nil {
		t.Fatal("cross tenant accepted")
	}
}
func TestSigV4UsesOfficialSignerAndSessionCredentials(t *testing.T) {
	req, _ := http.NewRequest("POST", "https://bedrock-agentcore.us-east-1.amazonaws.com/runtimes/arn%3Aaws%3Abedrock-agentcore%3Aus-east-1%3A123456789012%3Aruntime%2Fagent/invocations", strings.NewReader(`{}`))
	credentials := SigV4Credentials{Source: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "TESTACCESS", SecretAccessKey: "test-secret", SessionToken: "test-session"}, nil
	}), Region: "us-east-1", Service: "bedrock-agentcore", Now: func() time.Time { return time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC) }}
	if e := credentials.Authenticate(context.Background(), req); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(req.Header.Get("Authorization"), "20261109/us-east-1/bedrock-agentcore/aws4_request") || req.Header.Get("X-Amz-Security-Token") != "test-session" {
		t.Fatal(req.Header)
	}
}
func TestMalformedNativeResourceRejected(t *testing.T) {
	c := baseConnection(AgentCoreRuntime, "https://service.example")
	c.Region = "us-east-1"
	c.ResourceID = "arn:aws:bedrock-agentcore:us-west-2:123456789012:runtime/a"
	if c.Validate() == nil {
		t.Fatal("cross-region runtime accepted")
	}
	c = baseConnection(CopilotStudio, "https://service.example/path")
	if c.Validate() == nil {
		t.Fatal("endpoint path accepted")
	}
}

func TestDirectLineConversationOwnershipAndAWSSessionIsolation(t *testing.T) {
	sessions := NewMemorySessionStore()
	if e := sessions.Bind(context.Background(), "t", "alice", "c", "conversation"); e != nil {
		t.Fatal(e)
	}
	if e := sessions.Check(context.Background(), "t", "bob", "c", "conversation"); e == nil {
		t.Fatal("other principal resumed conversation")
	}
	if e := sessions.Bind(context.Background(), "t", "bob", "c", "conversation"); e == nil {
		t.Fatal("conversation adopted by another principal")
	}
	if scopedSession("t", "alice", "c", "same") == scopedSession("t", "bob", "c", "same") {
		t.Fatal("AWS sessions cross principal")
	}
	if first, second := scopedSession("t", "alice", "c", "same"), scopedSession("t", "alice", "c", "same"); first != second {
		t.Fatal("AWS session loses continuity")
	}
}
func TestDirectLineStartBindsReturnedConversation(t *testing.T) {
	sessions := NewMemorySessionStore()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"conversationId":"newconversation","token":"native-token"}`))
	}))
	defer server.Close()
	v, e := NewInvoker(baseConnection(CopilotStudio, server.URL), AuthorizeFunc(allow), server.Client(), BearerCredentials{Token: func(context.Context) (string, error) { return "token", nil }}, WithSessionStore(sessions))
	if e != nil {
		t.Fatal(e)
	}
	response, e := v.Invoke(context.Background(), requestContext(), Invocation{Operation: "start-conversation"})
	if e != nil {
		t.Fatal(e)
	}
	data, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if !strings.Contains(string(data), "native-token") {
		t.Fatal("native response changed")
	}
	if e = sessions.Check(context.Background(), "t", "person", "connection", "newconversation"); e != nil {
		t.Fatal(e)
	}
}
func TestFoundryBoundAgentCannotSelectAnotherAgentOrModel(t *testing.T) {
	c := baseConnection(FoundryAgent, "https://foundry.example")
	c.Project = "p"
	c.APIVersion = "2025-05-01"
	c.AgentID = "approved"
	v, e := NewInvoker(c, AuthorizeFunc(allow), http.DefaultClient, BearerCredentials{Token: func(context.Context) (string, error) {
		t.Fatal("credential fetched for denied selector")
		return "", nil
	}})
	if e != nil {
		t.Fatal(e)
	}
	for _, in := range []Invocation{{Operation: "responses"}, {Operation: "agent-responses", Payload: []byte(`{"agent":"other"}`)}, {Operation: "agent-responses", Payload: []byte(`{"model":"other"}`)}} {
		if _, e = v.Invoke(context.Background(), requestContext(), in); e == nil {
			t.Fatal("Foundry selector override accepted")
		}
	}
}
func TestSigV4ConnectionBinding(t *testing.T) {
	c := baseConnection(AgentCoreRuntime, "https://bedrock-agentcore.us-east-1.amazonaws.com")
	c.Region = "us-east-1"
	c.ResourceID = "arn:aws:bedrock-agentcore:us-east-1:123456789012:runtime/agent"
	if _, e := NewInvoker(c, AuthorizeFunc(allow), http.DefaultClient, SigV4Credentials{Region: "us-west-2", Service: "bedrock-agentcore"}); e == nil {
		t.Fatal("cross-region signer accepted")
	}
}

func TestCopilotTokenEndpointAcquisition(t *testing.T) {
	calls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "GET" || r.URL.Path != "/published/token" {
			t.Error(r.URL)
		}
		_, _ = w.Write([]byte(`{"token":"short-lived","expires_in":1800}`))
	}))
	defer server.Close()
	credentials, e := NewCopilotTokenCredentials(server.URL+"/published/token", server.Client(), nil)
	if e != nil {
		t.Fatal(e)
	}
	req, _ := http.NewRequest("POST", "https://directline.botframework.com/v3/directline/conversations", nil)
	if e = credentials.Authenticate(context.Background(), req); e != nil {
		t.Fatal(e)
	}
	if calls != 1 || req.Header.Get("Authorization") != "Bearer short-lived" {
		t.Fatal("token acquisition failed")
	}
}

func TestCopilotTokenEndpointCannotMintFreshTokenForContinuation(t *testing.T) {
	calls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"token":"new-conversation-token"}`))
	}))
	defer server.Close()
	credentials, e := NewCopilotTokenCredentials(server.URL+"/token", server.Client(), nil)
	if e != nil {
		t.Fatal(e)
	}
	for _, method := range []string{"GET", "POST"} {
		req, _ := http.NewRequest(method, "https://directline.botframework.com/v3/directline/conversations/existing/activities", nil)
		if e = credentials.Authenticate(context.Background(), req); e == nil {
			t.Fatal("continuation accepted a newly generated token")
		}
	}
	if calls != 0 {
		t.Fatal("credential endpoint contacted for continuation")
	}
}

func TestGeminiEnterpriseValidationAndOperations(t *testing.T) {
	validResources := []string{
		"projects/my-proj/locations/global/engines/my-engine",
		"projects/my-proj/locations/us/collections/default_collection/engines/my-engine",
		"projects/my-proj/locations/global/collections/default_collection/engines/my-engine/assistants/default_assistant",
		"projects/my-proj/locations/eu/collections/col1/dataStores/ds1",
		"projects/my-proj/locations/global/engines/my-engine/servingConfigs/default_search",
	}
	for _, res := range validResources {
		c := baseConnection(GeminiEnterprise, "https://discoveryengine.googleapis.com")
		c.ResourceID = res
		c.BillingProject = "bill-proj-1"
		if err := c.Validate(); err != nil {
			t.Fatalf("valid resource %q rejected: %v", res, err)
		}
		if ref, err := c.GovernanceTargetRef(); err != nil || ref != res {
			t.Fatalf("GovernanceTargetRef(%q) = %q, %v", res, ref, err)
		}
	}

	// BillingProject allowed on GoogleRuntime and GeminiEnterprise only, and must match segment.
	googleWithBilling := baseConnection(GoogleRuntime, "https://us-central1-aiplatform.googleapis.com")
	googleWithBilling.ResourceID = "projects/p/locations/us-central1/reasoningEngines/e1"
	googleWithBilling.BillingProject = "bill-1"
	if err := googleWithBilling.Validate(); err != nil {
		t.Fatalf("GoogleRuntime with valid BillingProject rejected: %v", err)
	}

	geV2 := baseConnection(GeminiEnterprise, "https://discoveryengine.googleapis.com")
	geV2.ResourceID = "projects/p/locations/global/engines/eng"
	geV2.APIVersion = "v2"
	if err := geV2.Validate(); err != nil {
		t.Fatalf("GeminiEnterprise with configurable APIVersion v2 rejected: %v", err)
	}

	invalidConns := []func(*Connection){
		func(c *Connection) { c.ResourceID = "projects/p/locations/global/reasoningEngines/e" },
		func(c *Connection) { c.ResourceID = "projects/p/locations/global/engines/e/../bad" },
		func(c *Connection) { c.APIVersion = "1.0" },
		func(c *Connection) { c.APIVersion = "v1/../evil" },
		func(c *Connection) { c.BillingProject = "bad/project" },
		func(c *Connection) { c.BillingProject = "bad\nproject" },
		func(c *Connection) {
			c.Provider = CopilotStudio
			c.ResourceID = "bot1"
			c.BillingProject = "bill-1"
		},
	}
	for i, mutate := range invalidConns {
		c := baseConnection(GeminiEnterprise, "https://discoveryengine.googleapis.com")
		c.ResourceID = "projects/p/locations/global/engines/eng"
		mutate(&c)
		if err := c.Validate(); err == nil {
			t.Fatalf("case %d: invalid connection accepted: %+v", i, c)
		}
	}

	// Route matrix against loopback TLS server.
	var gotPath, gotBillingHeader, gotAuth string
	arrived := make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBillingHeader = r.Header.Get("X-Goog-User-Project")
		gotAuth = r.Header.Get("Authorization")
		if strings.HasSuffix(r.URL.Path, ":streamAssist") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			_, _ = w.Write([]byte("chunk1\n"))
			w.(http.Flusher).Flush()
			close(arrived)
			<-release
			_, _ = w.Write([]byte("chunk2\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()

	creds := BearerCredentials{Token: func(context.Context) (string, error) { return "ge-token", nil }}
	cases := []struct {
		name       string
		resourceID string
		apiVersion string
		billing    string
		op         string
		wantPath   string
		wantErr    bool
	}{
		{"assist default", "projects/p/locations/global/collections/default_collection/engines/eng1", "", "bill-proj", "assist", "/v1/projects/p/locations/global/collections/default_collection/engines/eng1/assistants/default_assistant:assist", false},
		{"assist explicit", "projects/p/locations/global/engines/eng1/assistants/custom", "v1alpha", "bill-proj", "assist", "/v1alpha/projects/p/locations/global/engines/eng1/assistants/custom:assist", false},
		{"assist rejects servingConfig", "projects/p/locations/global/engines/eng1/servingConfigs/default_search", "", "", "assist", "", true},
		{"assist rejects bare dataStore", "projects/p/locations/global/dataStores/ds1", "", "", "assist", "", true},
		{"search engine default", "projects/p/locations/global/engines/eng1", "v1beta", "bill-proj", "search", "/v1beta/projects/p/locations/global/engines/eng1/servingConfigs/default_search:search", false},
		{"answer dataStore default", "projects/p/locations/global/collections/col/dataStores/ds1", "", "", "answer", "/v1/projects/p/locations/global/collections/col/dataStores/ds1/servingConfigs/default_search:answer", false},
		{"converse explicit servingConfig", "projects/p/locations/global/engines/eng1/servingConfigs/sc2", "", "bill-proj", "converse", "/v1/projects/p/locations/global/engines/eng1/servingConfigs/sc2:converse", false},
		{"search rejects assistant", "projects/p/locations/global/engines/eng1/assistants/a1", "", "", "search", "", true},
		{"unsupported op", "projects/p/locations/global/engines/eng1", "", "", "query", "", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := baseConnection(GeminiEnterprise, server.URL)
			c.ResourceID = tc.resourceID
			c.APIVersion = tc.apiVersion
			c.BillingProject = tc.billing
			invoker, err := NewInvoker(c, AuthorizeFunc(allow), server.Client(), creds)
			if err != nil {
				t.Fatal(err)
			}
			gotPath, gotBillingHeader, gotAuth = "", "", ""
			resp, err := invoker.Invoke(context.Background(), requestContext(), Invocation{Operation: tc.op, Payload: []byte(`{"query":{"text":"hi"}}`)})
			if tc.wantErr {
				if err == nil {
					resp.Body.Close()
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
			if gotPath != tc.wantPath || gotBillingHeader != tc.billing || gotAuth != "Bearer ge-token" {
				t.Fatalf("got path=%q billing=%q auth=%q; want path=%q billing=%q", gotPath, gotBillingHeader, gotAuth, tc.wantPath, tc.billing)
			}
		})
	}

	// Streaming check for stream-assist + BillingProject on GoogleRuntime.
	t.Run("stream-assist", func(t *testing.T) {
		c := baseConnection(GeminiEnterprise, server.URL)
		c.ResourceID = "projects/p/locations/global/engines/eng1"
		c.BillingProject = "stream-bill"
		invoker, err := NewInvoker(c, AuthorizeFunc(allow), server.Client(), creds)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := invoker.Invoke(context.Background(), requestContext(), Invocation{Operation: "stream-assist", Payload: []byte(`{"query":{"text":"hi"}}`)})
		if err != nil {
			close(release)
			t.Fatal(err)
		}
		defer resp.Body.Close()
		<-arrived
		buf := make([]byte, 7)
		if _, err := io.ReadFull(resp.Body, buf); err != nil || string(buf) != "chunk1\n" {
			close(release)
			t.Fatalf("stream-assist buffered/changed: %q %v", buf, err)
		}
		close(release)
		rest, err := io.ReadAll(resp.Body)
		if err != nil || string(rest) != "chunk2\n" {
			t.Fatalf("stream-assist tail: %q %v", rest, err)
		}
		if gotPath != "/v1/projects/p/locations/global/engines/eng1/assistants/default_assistant:streamAssist" || gotBillingHeader != "stream-bill" {
			t.Fatalf("stream-assist path=%q billing=%q", gotPath, gotBillingHeader)
		}
	})

	t.Run("GoogleRuntime BillingProject", func(t *testing.T) {
		c := baseConnection(GoogleRuntime, server.URL)
		c.ResourceID = "projects/p/locations/us-central1/reasoningEngines/re1"
		c.BillingProject = "rt-bill"
		invoker, err := NewInvoker(c, AuthorizeFunc(allow), server.Client(), creds)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := invoker.Invoke(context.Background(), requestContext(), Invocation{Operation: "query", Payload: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if gotBillingHeader != "rt-bill" {
			t.Fatalf("GoogleRuntime X-Goog-User-Project = %q, want rt-bill", gotBillingHeader)
		}
	})
}

func TestConfigurableGoogleRuntimeAPIVersionSovereignARNAndPayloadBounds(t *testing.T) {
	var gotPath string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer server.Close()
	creds := BearerCredentials{Token: func(context.Context) (string, error) { return "tok", nil }}

	// 1. GoogleRuntime honors configured APIVersion (and rejects malformed versions).
	rt := baseConnection(GoogleRuntime, server.URL)
	rt.ResourceID = "projects/p/locations/us-central1/reasoningEngines/re-9"
	rt.APIVersion = "v1beta1"
	rt.MaxPayloadBytes = 64
	inv, err := NewInvoker(rt, AuthorizeFunc(allow), server.Client(), creds)
	if err != nil {
		t.Fatalf("NewInvoker GoogleRuntime v1beta1: %v", err)
	}
	resp, err := inv.Invoke(context.Background(), requestContext(), Invocation{Operation: "query", Payload: []byte(`{"q":1}`)})
	if err != nil {
		t.Fatalf("Invoke GoogleRuntime v1beta1: %v", err)
	}
	resp.Body.Close()
	if gotPath != "/v1beta1/projects/p/locations/us-central1/reasoningEngines/re-9:query" {
		t.Fatalf("got path %q, want /v1beta1/...", gotPath)
	}

	// MaxPayloadBytes blocks oversized payloads before dispatch.
	if _, err := inv.Invoke(context.Background(), requestContext(), Invocation{Operation: "query", Payload: []byte(`{"q":"` + strings.Repeat("x", 100) + `"}`)}); err == nil {
		t.Fatal("expected payload > MaxPayloadBytes to be rejected")
	}

	badVer := rt
	badVer.APIVersion = "v1/../evil"
	if badVer.Validate() == nil {
		t.Fatal("expected malformed GoogleRuntime APIVersion to fail validation")
	}

	// 2. GeminiEnterprise honors DefaultAssistant and DefaultServingConfig.
	ge := baseConnection(GeminiEnterprise, server.URL)
	ge.ResourceID = "projects/p/locations/global/engines/eng-custom"
	ge.APIVersion = "v1main"
	ge.DefaultAssistant = "corp_assistant"
	ge.DefaultServingConfig = "corp_search"
	geInv, err := NewInvoker(ge, AuthorizeFunc(allow), server.Client(), creds)
	if err != nil {
		t.Fatalf("NewInvoker GeminiEnterprise custom defaults: %v", err)
	}
	resp, err = geInv.Invoke(context.Background(), requestContext(), Invocation{Operation: "assist", Payload: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotPath != "/v1main/projects/p/locations/global/engines/eng-custom/assistants/corp_assistant:assist" {
		t.Fatalf("got assist path %q", gotPath)
	}
	resp, err = geInv.Invoke(context.Background(), requestContext(), Invocation{Operation: "search", Payload: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotPath != "/v1main/projects/p/locations/global/engines/eng-custom/servingConfigs/corp_search:search" {
		t.Fatalf("got search path %q", gotPath)
	}

	// 3. AWS AgentCore accepts AWS ISO / sovereign partition ARNs.
	ac := baseConnection(AgentCoreRuntime, "https://bedrock-agentcore.us-iso-east-1.c2s.ic.gov")
	ac.Region = "us-iso-east-1"
	ac.ResourceID = "arn:aws-iso:bedrock-agentcore:us-iso-east-1:123456789012:runtime/agent-iso"
	if err := ac.Validate(); err != nil {
		t.Fatalf("AWS ISO AgentCore runtime ARN rejected: %v", err)
	}
}
