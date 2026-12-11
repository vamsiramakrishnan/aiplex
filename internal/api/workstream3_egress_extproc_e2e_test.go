package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"github.com/go-chi/chi/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/egresscallout/extproc"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/errorcode"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
)

type ws3RelayResult struct {
	Denied            bool
	Status            int
	Headers           http.Header
	Body              string
	UpstreamCalled    bool
	RemovedReqHeaders []string
	SSEFrames         []string
	SettleObserved    bool
}

type ws3UpstreamRequest struct {
	Host    string
	Path    string
	Headers http.Header
	Body    string
}

func TestWorkstream3EgressExtProcBridgeEndToEnd(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Hour)
	ctx := context.Background()

	var (
		mu       sync.Mutex
		upReqs   []ws3UpstreamRequest
		stsCalls atomic.Int64
	)
	recordUpstream := func(host string, r *http.Request) []byte {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		upReqs = append(upReqs, ws3UpstreamRequest{
			Host:    host,
			Path:    r.URL.Path,
			Headers: r.Header.Clone(),
			Body:    string(raw),
		})
		mu.Unlock()
		return raw
	}

	writeSSEChunks := func(w http.ResponseWriter, chunks []string) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("X-Envoy-Upstream-Service-Time", "4")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		for _, ch := range chunks {
			_, _ = io.WriteString(w, ch)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}

	baicUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recordUpstream("businessaicode.googleapis.com", r)
		writeSSEChunks(w, []string{
			"data: {\"response\":{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello from baic\"}]}}]}}\n\n",
			"data: {\"response\":{\"candidates\":[{\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":30,\"cachedContentTokenCount\":10,\"candidatesTokenCount\":12,\"totalTokenCount\":42}}}\n\n",
		})
	}))
	defer baicUp.Close()

	genaiUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recordUpstream("generativelanguage.googleapis.com", r)
		writeSSEChunks(w, []string{
			"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello from genai\"}]}}]}\n\n",
			"data: {\"candidates\":[{\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":18,\"candidatesTokenCount\":7,\"totalTokenCount\":25}}\n\n",
		})
	}))
	defer genaiUp.Close()

	anthUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := recordUpstream("api.anthropic.com", r)
		if strings.Contains(string(raw), "disconnect-early") {
			writeSSEChunks(w, []string{
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_trunc\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"usage\":{\"input_tokens\":40,\"output_tokens\":1}}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n",
			})
			return
		}
		writeSSEChunks(w, []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_ok\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-4-6\",\"usage\":{\"input_tokens\":50,\"cache_read_input_tokens\":10,\"output_tokens\":1}}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":20}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		})
	}))
	defer anthUp.Close()

	oaiUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recordUpstream("api.openai.com", r)
		writeSSEChunks(w, []string{
			"data: {\"id\":\"chatcmpl-1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n",
			"data: {\"id\":\"chatcmpl-1\",\"choices\":[],\"usage\":{\"prompt_tokens\":22,\"completion_tokens\":8,\"total_tokens\":30,\"prompt_tokens_details\":{\"cached_tokens\":5}}}\n\n",
			"data: [DONE]\n\n",
		})
	}))
	defer oaiUp.Close()

	stsUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stsCalls.Add(1)
		recordUpstream("sts.googleapis.com", r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"exchanged-sts-token","token_type":"Bearer","expires_in":3600}`)
	}))
	defer stsUp.Close()

	resStore := resources.NewMemoryStore()
	iamStore := registry.NewMemoryStore()
	jwtAdmin := testSignedJWT("admin")
	jwtAlice := testSignedJWT("alice")
	jwtBob := testSignedJWT("bob")
	groupSrc := auth.MembershipSource(apIssuer, "people")
	aliceID := auth.CanonicalPrincipalID(apIssuer, "people", "alice")

	ws2MustPutRole(t, iamStore, &models.RoleBinding{
		ID:     "admins",
		Group:  "admins",
		Role:   models.RoleAdmin,
		Scopes: []string{"*"},
	})
	ws2MustPutRole(t, iamStore, &models.RoleBinding{
		ID:     "eng",
		Group:  "eng",
		Role:   models.RoleViewer,
		Scopes: []string{"llm:*"},
	})
	ws2MustPutRole(t, iamStore, &models.RoleBinding{
		ID:     "contractors",
		Group:  "contractors",
		Role:   models.RoleViewer,
		Scopes: []string{"llm:*"},
	})
	validator := auth.NewWIFValidator(iamStore, auth.WIFConfig{
		Verifier: multiCallerVerifier{
			now: func() time.Time { return now },
			users: map[string]struct {
				sub    string
				groups []any
			}{
				jwtAdmin: {sub: "admin", groups: []any{"admins"}},
				jwtAlice: {sub: "alice", groups: []any{"eng"}},
				jwtBob:   {sub: "bob", groups: []any{"contractors"}},
			},
		},
		TrustedIssuers:  []string{apIssuer},
		WorkforcePoolID: "people",
		IsWorkforce:     true,
		Now:             func() time.Time { return now },
	})

	rt, err := connections.New(connections.Config{
		Network: endpointpolicy.Config{AllowLoopback: true},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	policy := quotaplex.Policy{
		Version:     quotaplex.Version,
		TenantID:    "tenant",
		ID:          "ws3-policy",
		Revision:    1,
		EffectiveAt: now.Add(-time.Hour),
		Meters: map[string]quotaplex.Meter{
			"requests": {ID: "requests", Unit: "requests"},
			"tokens":   {ID: "tokens", Unit: "tokens"},
		},
		Accounts:    []quotaplex.Account{{ID: "team", TenantWide: true}},
		Concurrency: []quotaplex.ConcurrencyRule{{ID: "conc", Scope: quotaplex.Scope{Kind: "tenant"}, Limit: 32}},
	}
	qHost, err := NewQuotaHost(ctx, QuotaHostConfig{
		MaxMembershipAge: 5 * time.Minute,
		Tenants:          []QuotaTenantConfig{{Policy: policy, Activate: true}},
		Bindings: []QuotaBinding{{
			ID:               "ws3-base",
			TenantID:         "tenant",
			Plane:            "mcplex",
			ResourceID:       "stub",
			OperationID:      "tools/call:stub",
			Profile:          "request-count",
			FundingAccountID: "team",
			Provider:         "mcp",
			Meters:           map[string]string{"requests": "requests"},
		}},
	}, quotaplex.NewMemoryStore(), func() time.Time { return now }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	h := NewConnectedHandler(resStore, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	h.Quota = qHost
	h.ResolveAccess = validator.SyncUserScopes
	h.clock = func() time.Time { return now }
	h.AttachBudgets()
	h.budgetCache().Now = func() time.Time { return now }
	ledgerRecords := attachLedger(t, h)
	eh := NewEgressCalloutHandler(h, nil)

	// Register surfaces and AccessPoint so egress resolves SurfaceID cleanly for 1P vs 3P scoping.
	baicOps, err := modelapi.SelectOperations(modelapi.BusinessAICodeGenerateOperation, modelapi.BusinessAICodeStreamGenerateOperation)
	if err != nil {
		t.Fatal(err)
	}
	genaiOps, err := modelapi.SelectOperations("models.generateContent", "models.streamGenerateContent")
	if err != nil {
		t.Fatal(err)
	}
	anthOps, err := modelapi.SelectProviderOperations(modelapi.ProviderAnthropic, "anthropic.messages")
	if err != nil {
		t.Fatal(err)
	}
	oaiOps, err := modelapi.SelectProviderOperations(modelapi.ProviderOpenAI, "openai.v1.chat-completions")
	if err != nil {
		t.Fatal(err)
	}

	ws2MustPutResource(t, resStore, "model-surface", "baic-1p", ModelConnection{
		Surface: modelapi.Surface{
			ID: "baic-1p", Protocol: modelapi.ProtocolBusinessAICode, Origin: "https://businessaicode.googleapis.com",
			APIVersion: "v1beta", Project: "ge-prod", Location: "us",
			Models: []string{"gemini-2.5-flash"}, Operations: baicOps,
			BusinessAICode: &modelapi.BusinessAICodeConfig{UserTier: "gcp-ge-standard-tier"},
		},
	})
	ws2MustPutResource(t, resStore, "model-surface", "genai-1p", ModelConnection{
		Surface: modelapi.Surface{
			ID: "genai-1p", Protocol: clientplex.GenAI, Origin: "https://generativelanguage.googleapis.com",
			APIVersion: "v1beta", Project: "ge-prod", Location: "global", Publisher: "google",
			Models: []string{"gemini-2.5-pro"}, Operations: genaiOps,
		},
	})
	ws2MustPutResource(t, resStore, "model-surface", "anth-3p", ModelConnection{
		Surface: modelapi.Surface{
			ID: "anth-3p", Protocol: modelapi.ProtocolAnthropicMessages, Origin: "https://api.anthropic.com",
			Provider: &modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"},
			Models:   []string{"claude-sonnet-4-6"}, Operations: anthOps,
		},
	})
	ws2MustPutResource(t, resStore, "model-surface", "oai-3p", ModelConnection{
		Surface: modelapi.Surface{
			ID: "oai-3p", Protocol: modelapi.ProtocolOpenAIChat, Origin: "https://api.openai.com",
			Provider: &modelapi.Provider{ID: modelapi.ProviderOpenAI},
			Models:   []string{"gpt-4o"}, Operations: oaiOps,
		},
	})
	ws2MustValidateAndPutAP(t, h, resStore, AccessPoint{
		ID:          "egress-ap",
		CallerKinds: []string{CallerUser},
		Subjects:    AccessPointSubjects{Groups: []quotaplex.GroupRef{{Source: groupSrc, ID: "eng"}, {Source: groupSrc, ID: "contractors"}}},
		Models: []AccessPointModel{
			{Name: "gemini-2.5-flash", Backends: []routing.Backend{{SurfaceRef: "baic-1p", NativeModel: "gemini-2.5-flash"}}},
			{Name: "gemini-2.5-pro", Backends: []routing.Backend{{SurfaceRef: "genai-1p", NativeModel: "gemini-2.5-pro"}}},
			{Name: "claude-sonnet-4-6", Backends: []routing.Backend{{SurfaceRef: "anth-3p", NativeModel: "claude-sonnet-4-6"}}},
			{Name: "gpt-4o", Backends: []routing.Backend{{SurfaceRef: "oai-3p", NativeModel: "gpt-4o"}}},
		},
	})

	putAccessPolicy(t, resStore, accesspolicy.Policy{
		ID:            "deny-contractors-gpt4o",
		Scope:         accesspolicy.Scope{Kind: accesspolicy.ScopeTenant},
		Planes:        []string{accesspolicy.PlaneModel},
		Mode:          accesspolicy.ModeEnforce,
		DefaultEffect: accesspolicy.EffectAllow,
		Rules: []accesspolicy.Rule{{
			ID:       "deny-gpt4o",
			Planes:   []string{accesspolicy.PlaneModel},
			Effect:   accesspolicy.EffectDeny,
			Subjects: accesspolicy.SubjectSpec{Groups: []accesspolicy.GroupRef{{Source: groupSrc, ID: "contractors"}}},
			Targets:  accesspolicy.TargetSpec{Models: []string{"gpt-4o"}},
		}},
	})

	router := chi.NewRouter()
	router.Use(RequestID, NativeKeyHeaders, WIFAuthMode(validator, false))
	router.Route("/api/v1", func(r chi.Router) {
		r.Use(RequireIdentity(false))
		eh.MountAPI(r)
		h.MountBudgets(r)
	})
	apiSrv := httptest.NewServer(router)
	defer apiSrv.Close()

	// Seed isolated 1P and 3P custom budgets:
	// - 1p-gemini-cap: custom anchored 14d tumbling window, tokens cap=1000
	// - 3p-claude-cap: requests cap=2 on model_prefixes=["claude-"] (will test 1st allow + settle, 2nd aborted mid-stream hold, 3rd blocked 429)
	// - oai-cap: requests cap=1 on model_prefixes=["gpt-"]
	budget1P := budgets.Budget{
		ID:            "1p-gemini-cap",
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "track-1p",
		Precedence:    10,
		CounterScope:  budgets.CounterScopeBudget,
		Limit:         budgets.Limit{Unit: budgets.UnitTokens, Amount: "1000"},
		Window:        budgets.Window{Kind: budgets.WindowTumbling, Hours: 336, Anchor: now.Add(-2 * time.Hour).Format(time.RFC3339)},
		Members:       budgets.Members{Groups: []quotaplex.GroupRef{{Source: groupSrc, ID: "eng"}}, ModelPrefixes: []string{"gemini-"}},
	}
	budget3P := budgets.Budget{
		ID:            "3p-claude-cap",
		Partition:     budgets.PartitionPerPrincipal,
		OverrideGroup: "track-3p",
		Precedence:    10,
		CounterScope:  budgets.CounterScopeBudget,
		Limit:         budgets.Limit{Unit: budgets.UnitRequests, Amount: "2"},
		Window:        budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: now.Add(-time.Hour).Format(time.RFC3339)},
		Members:       budgets.Members{Principals: []string{aliceID}, ModelPrefixes: []string{"claude-"}},
	}
	budgetOAI := budgets.Budget{
		ID:        "oai-req-cap",
		Partition: budgets.PartitionPerPrincipal,
		Limit:     budgets.Limit{Unit: budgets.UnitRequests, Amount: "1"},
		Window:    budgets.Window{Kind: budgets.WindowTumbling, Hours: 24, Anchor: now.Add(-time.Hour).Format(time.RFC3339)},
		Members:   budgets.Members{Principals: []string{aliceID}, ModelPrefixes: []string{"gpt-"}},
	}
	ws2PutBudget(t, router, jwtAdmin, budget1P)
	ws2PutBudget(t, router, jwtAdmin, budget3P)
	ws2PutBudget(t, router, jwtAdmin, budgetOAI)

	httpClient, err := extproc.NewHTTPClient(extproc.HTTPClientConfig{BaseURL: apiSrv.URL})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := extproc.NewServer(httpClient, extproc.Config{
		ProxyID:               "swp-prod-1",
		AccessPointID:         "egress-ap",
		IdentityHeader:        "x-corp-id-token",
		AllowRequestTransform: true,
		Logger:                nil,
		Now:                   func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcSrv := grpc.NewServer(grpc.MaxRecvMsgSize(10 << 20))
	extprocv3.RegisterExternalProcessorServer(grpcSrv, srv)
	go func() { _ = grpcSrv.Serve(lis) }()
	t.Cleanup(func() {
		grpcSrv.Stop()
		_ = lis.Close()
	})

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	procClient := extprocv3.NewExternalProcessorClient(conn)

	upstreamForHost := map[string]string{
		"businessaicode.googleapis.com":     baicUp.URL,
		"generativelanguage.googleapis.com": genaiUp.URL,
		"api.anthropic.com":                 anthUp.URL,
		"api.openai.com":                    oaiUp.URL,
		"sts.googleapis.com":                stsUp.URL,
		"oauth2.googleapis.com":             stsUp.URL,
	}

	relay := func(t *testing.T, meta *corev3.Metadata, host, path, reqBody string, extraHeaders map[string]string, abortAfterSSEChunks int) ws3RelayResult {
		t.Helper()
		streamCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		stream, err := procClient.Process(streamCtx)
		if err != nil {
			t.Fatalf("open ext_proc stream: %v", err)
		}

		reqHdrs := http.Header{}
		hdrList := []*corev3.HeaderValue{
			{Key: ":authority", RawValue: []byte(host)},
			{Key: ":method", RawValue: []byte(http.MethodPost)},
			{Key: ":path", RawValue: []byte(path)},
			{Key: "content-type", RawValue: []byte("application/json")},
		}
		reqHdrs.Set("Content-Type", "application/json")
		for k, v := range extraHeaders {
			hdrList = append(hdrList, &corev3.HeaderValue{Key: strings.ToLower(k), RawValue: []byte(v)})
			reqHdrs.Set(k, v)
		}

		if err := stream.Send(&extprocv3.ProcessingRequest{
			MetadataContext: meta,
			Request: &extprocv3.ProcessingRequest_RequestHeaders{
				RequestHeaders: &extprocv3.HttpHeaders{
					Headers:     &corev3.HeaderMap{Headers: hdrList},
					EndOfStream: reqBody == "",
				},
			},
		}); err != nil {
			t.Fatalf("send RequestHeaders: %v", err)
		}

		hdrResp, err := stream.Recv()
		if err != nil {
			t.Fatalf("recv RequestHeaders response: %v", err)
		}
		if imm := hdrResp.GetImmediateResponse(); imm != nil {
			_ = stream.CloseSend()
			return immediateToResult(imm)
		}

		var removed []string
		if rh := hdrResp.GetRequestHeaders().GetResponse(); rh != nil {
			for _, rem := range rh.GetHeaderMutation().GetRemoveHeaders() {
				removed = append(removed, strings.ToLower(rem))
				reqHdrs.Del(rem)
			}
		}

		forwardedBody := reqBody
		if reqBody != "" {
			if err := stream.Send(&extprocv3.ProcessingRequest{
				Request: &extprocv3.ProcessingRequest_RequestBody{
					RequestBody: &extprocv3.HttpBody{Body: []byte(reqBody), EndOfStream: true},
				},
			}); err != nil {
				t.Fatalf("send RequestBody: %v", err)
			}
			bodyResp, err := stream.Recv()
			if err != nil {
				t.Fatalf("recv RequestBody response: %v", err)
			}
			if imm := bodyResp.GetImmediateResponse(); imm != nil {
				_ = stream.CloseSend()
				return immediateToResult(imm)
			}
			if rb := bodyResp.GetRequestBody().GetResponse(); rb != nil {
				for _, rem := range rb.GetHeaderMutation().GetRemoveHeaders() {
					if !slices.Contains(removed, strings.ToLower(rem)) {
						removed = append(removed, strings.ToLower(rem))
					}
					reqHdrs.Del(rem)
				}
				if bm := rb.GetBodyMutation().GetBody(); len(bm) > 0 {
					forwardedBody = string(bm)
				}
			}
		}

		targetOrigin := upstreamForHost[host]
		upReq, err := http.NewRequestWithContext(streamCtx, http.MethodPost, targetOrigin+path, strings.NewReader(forwardedBody))
		if err != nil {
			t.Fatalf("build upstream request: %v", err)
		}
		upReq.Header = reqHdrs
		upResp, err := (&http.Client{Timeout: 5 * time.Second}).Do(upReq)
		if err != nil {
			t.Fatalf("call upstream %s: %v", targetOrigin+path, err)
		}
		defer func() { _ = upResp.Body.Close() }()

		respHdrList := []*corev3.HeaderValue{
			{Key: ":status", RawValue: []byte(fmt.Sprintf("%d", upResp.StatusCode))},
			{Key: "content-type", RawValue: []byte(upResp.Header.Get("Content-Type"))},
		}
		if ust := upResp.Header.Get("X-Envoy-Upstream-Service-Time"); ust != "" {
			respHdrList = append(respHdrList, &corev3.HeaderValue{Key: "x-envoy-upstream-service-time", RawValue: []byte(ust)})
		}
		if err := stream.Send(&extprocv3.ProcessingRequest{
			Request: &extprocv3.ProcessingRequest_ResponseHeaders{
				ResponseHeaders: &extprocv3.HttpHeaders{Headers: &corev3.HeaderMap{Headers: respHdrList}},
			},
		}); err != nil {
			t.Fatalf("send ResponseHeaders: %v", err)
		}
		if _, err := stream.Recv(); err != nil {
			t.Fatalf("recv ResponseHeaders response: %v", err)
		}

		var (
			fullBody   strings.Builder
			sseFrames  []string
			buf        = make([]byte, 128)
			chunkCount int
		)
		for {
			n, rErr := upResp.Body.Read(buf)
			if n > 0 {
				chunkCount++
				chunkStr := string(buf[:n])
				fullBody.WriteString(chunkStr)
				sseFrames = append(sseFrames, chunkStr)
				eos := errors.Is(rErr, io.EOF)
				if err := stream.Send(&extprocv3.ProcessingRequest{
					Request: &extprocv3.ProcessingRequest_ResponseBody{
						ResponseBody: &extprocv3.HttpBody{Body: append([]byte(nil), buf[:n]...), EndOfStream: eos},
					},
				}); err != nil {
					t.Fatalf("send ResponseBody chunk: %v", err)
				}
				frameResp, fErr := stream.Recv()
				if fErr != nil {
					t.Fatalf("recv ResponseBody response: %v", fErr)
				}
				if frameResp.GetResponseBody().GetResponse().GetBodyMutation() != nil {
					t.Fatalf("expected zero-buffering unmutated SSE pass-through, got BodyMutation")
				}
				if abortAfterSSEChunks > 0 && chunkCount >= abortAfterSSEChunks {
					cancel()
					_ = stream.CloseSend()
					return ws3RelayResult{
						Status:            upResp.StatusCode,
						Body:              fullBody.String(),
						UpstreamCalled:    true,
						RemovedReqHeaders: removed,
						SSEFrames:         sseFrames,
					}
				}
			}
			if errors.Is(rErr, io.EOF) {
				if n == 0 {
					if err := stream.Send(&extprocv3.ProcessingRequest{
						Request: &extprocv3.ProcessingRequest_ResponseBody{
							ResponseBody: &extprocv3.HttpBody{EndOfStream: true},
						},
					}); err != nil {
						t.Fatalf("send final EOF ResponseBody: %v", err)
					}
					if _, err := stream.Recv(); err != nil {
						t.Fatalf("recv final EOF ResponseBody response: %v", err)
					}
				}
				break
			}
			if rErr != nil {
				t.Fatalf("read upstream body: %v", rErr)
			}
		}
		_ = stream.CloseSend()
		return ws3RelayResult{
			Status:            upResp.StatusCode,
			Body:              fullBody.String(),
			UpstreamCalled:    true,
			RemovedReqHeaders: removed,
			SSEFrames:         sseFrames,
		}
	}

	aliceMeta := &corev3.Metadata{
		FilterMetadata: map[string]*structpb.Struct{
			"envoy.filters.http.jwt_authn": {
				Fields: map[string]*structpb.Value{
					"google_iap": structpb.NewStructValue(&structpb.Struct{
						Fields: map[string]*structpb.Value{
							"sub":          structpb.NewStringValue("alice"),
							"email":        structpb.NewStringValue("alice@example.com"),
							"groups":       structpb.NewListValue(&structpb.ListValue{Values: []*structpb.Value{structpb.NewStringValue("eng")}}),
							"groups_known": structpb.NewBoolValue(true),
						},
					}),
				},
			},
		},
	}
	bobMeta := &corev3.Metadata{
		FilterMetadata: map[string]*structpb.Struct{
			"envoy.filters.http.ext_authz": {
				Fields: map[string]*structpb.Value{
					"principal_id": structpb.NewStringValue("bob"),
					"groups":       structpb.NewListValue(&structpb.ListValue{Values: []*structpb.Value{structpb.NewStringValue("contractors")}}),
					"groups_known": structpb.NewBoolValue(true),
				},
			},
		},
	}
	waitLedgerCount := func(want int) []usageledger.Record {
		t.Helper()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		for {
			recs := ledgerRecords()
			if len(recs) >= want {
				return recs
			}
			select {
			case <-timer.C:
				t.Fatalf("timed out waiting for %d ledger records (got %d)", want, len(recs))
				return nil
			case <-ticker.C:
			}
		}
	}

	// 1. All 4 primary wires allow + strip identity header + preserve upstream secret + stream SSE + settle Quota & Ledger.
	t.Run("AllowUnbufferedSSEAndSettleAllWiresWith1P3PIsolation", func(t *testing.T) {
		rBAIC := relay(t, aliceMeta, "businessaicode.googleapis.com",
			"/v1beta/projects/ge-prod/locations/us:streamGenerateContent?alt=sse",
			`{"aicode":{"experience":"gemini-2.5-flash"},"entitlement":{"userTier":"gcp-ge-standard-tier"},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			map[string]string{
				"x-corp-id-token": jwtAlice,
				"authorization":   "Bearer native-alice-google-oauth",
			}, 0)
		if !rBAIC.UpstreamCalled || rBAIC.Status != http.StatusOK || !strings.Contains(rBAIC.Body, "hello from baic") {
			t.Fatalf("baic allow failed: %+v", rBAIC)
		}
		if !slices.Contains(rBAIC.RemovedReqHeaders, "x-corp-id-token") {
			t.Fatalf("expected x-corp-id-token stripped before upstream, removed=%v", rBAIC.RemovedReqHeaders)
		}

		rGenAI := relay(t, aliceMeta, "generativelanguage.googleapis.com",
			"/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
			`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			map[string]string{
				"x-corp-id-token": jwtAlice,
				"x-goog-api-key":  "native-gemini-key",
			}, 0)
		if !rGenAI.UpstreamCalled || rGenAI.Status != http.StatusOK || !strings.Contains(rGenAI.Body, "hello from genai") {
			t.Fatalf("genai allow failed: %+v", rGenAI)
		}

		rAnth := relay(t, aliceMeta, "api.anthropic.com",
			"/v1/messages",
			`{"model":"claude-sonnet-4-6","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`,
			map[string]string{
				"x-corp-id-token":   jwtAlice,
				"x-api-key":         "native-anth-secret",
				"anthropic-version": "2023-06-01",
			}, 0)
		if !rAnth.UpstreamCalled || rAnth.Status != http.StatusOK || !strings.Contains(rAnth.Body, "message_stop") {
			t.Fatalf("anthropic allow failed: %+v", rAnth)
		}

		rOAI := relay(t, aliceMeta, "api.openai.com",
			"/v1/chat/completions",
			`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			map[string]string{
				"x-corp-id-token": jwtAlice,
				"authorization":   "Bearer native-oai-key",
			}, 0)
		if !rOAI.UpstreamCalled || rOAI.Status != http.StatusOK {
			t.Fatalf("openai allow failed: %+v", rOAI)
		}

		mu.Lock()
		reqsCopy := append([]ws3UpstreamRequest(nil), upReqs...)
		mu.Unlock()
		if len(reqsCopy) != 4 {
			t.Fatalf("expected 4 upstream dispatches, got %d", len(reqsCopy))
		}
		if reqsCopy[0].Headers.Get("X-Corp-Id-Token") != "" || reqsCopy[0].Headers.Get("Authorization") != "Bearer native-alice-google-oauth" {
			t.Fatalf("baic upstream leaked corp token or dropped oauth header: %+v", reqsCopy[0].Headers)
		}
		if reqsCopy[1].Headers.Get("X-Goog-Api-Key") != "native-gemini-key" {
			t.Fatalf("genai upstream lost native x-goog-api-key: %+v", reqsCopy[1].Headers)
		}
		if reqsCopy[2].Headers.Get("X-Api-Key") != "native-anth-secret" || reqsCopy[2].Headers.Get("X-Corp-Id-Token") != "" {
			t.Fatalf("anthropic upstream headers mismatch: %+v", reqsCopy[2].Headers)
		}

		recs := waitLedgerCount(4)
		// newest record is recs[0]
		byModel := map[string]usageledger.Record{}
		for _, rec := range recs {
			if rec.Source != usageledger.SourceEgressCallout {
				t.Fatalf("expected SourceEgressCallout, got %q", rec.Source)
			}
			byModel[rec.ModelID] = rec
		}
		if rec := byModel["gemini-2.5-flash"]; rec.Usage == nil || *rec.Usage.InputTokens != 30 || *rec.Usage.CacheReadTokens != 10 || *rec.Usage.OutputTokens != 12 {
			t.Fatalf("unexpected baic settled ledger usage: %+v", rec)
		}
		if rec := byModel["claude-sonnet-4-6"]; rec.Usage == nil || *rec.Usage.InputTokens != 60 || *rec.Usage.CacheReadTokens != 10 || *rec.Usage.OutputTokens != 20 {
			t.Fatalf("unexpected anthropic settled ledger usage: %+v", rec)
		}
		if rec := byModel["gpt-4o"]; rec.Usage == nil || *rec.Usage.InputTokens != 22 || *rec.Usage.OutputTokens != 8 || *rec.Usage.CacheReadTokens != 5 {
			t.Fatalf("unexpected openai settled ledger usage: %+v", rec)
		}

		// Verify 1p-gemini-cap charged 42 (BAIC) + 25 (GenAI) = 67 tokens, Held=0!
		aliceScopeKey := "principal:" + strings.TrimPrefix(aliceID, "principal:")
		draws1P, dErr := budget1P.Draws(0, aliceScopeKey)
		if dErr != nil || len(draws1P) == 0 {
			t.Fatalf("budget1P.Draws: err=%v len=%d", dErr, len(draws1P))
		}
		bal1P, bErr := h.Quota.Engines()["tenant"].DrawBalance(ctx, "tenant", draws1P[0], now)
		if bErr != nil || bal1P.Consumed != 67 || bal1P.Held != 0 {
			t.Fatalf("expected 1p-gemini-cap Consumed=67 Held=0, got %+v err=%v", bal1P, bErr)
		}
	})

	// 2. OpenAI quota exhausted -> pre-dispatch 429 with Retry-After, X-Should-Retry: false, insufficient_quota, 0 upstream hits.
	t.Run("PreDispatch429BlocksUpstreamWithRetryAfter", func(t *testing.T) {
		mu.Lock()
		before := len(upReqs)
		mu.Unlock()

		res := relay(t, aliceMeta, "api.openai.com",
			"/v1/chat/completions",
			`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"second"}]}`,
			map[string]string{"x-corp-id-token": jwtAlice}, 0)
		if !res.Denied || res.Status != http.StatusTooManyRequests {
			t.Fatalf("expected pre-dispatch 429, got %+v", res)
		}
		if res.Headers.Get("Retry-After") == "" || res.Headers.Get("X-Should-Retry") != "false" {
			t.Fatalf("expected Retry-After & X-Should-Retry=false, got %+v", res.Headers)
		}
		if !strings.Contains(res.Body, "insufficient_quota") {
			t.Fatalf("expected OpenAI insufficient_quota payload, got %s", res.Body)
		}
		mu.Lock()
		after := len(upReqs)
		mu.Unlock()
		if after != before {
			t.Fatalf("expected zero upstream calls on pre-dispatch 429, got %d new calls", after-before)
		}
	})

	// 3. AccessPolicy deny -> pre-dispatch 403 ACCESS_POLICY_DENIED, 0 upstream hits.
	t.Run("PreDispatchAccessPolicy403BlocksUpstream", func(t *testing.T) {
		mu.Lock()
		before := len(upReqs)
		mu.Unlock()

		res := relay(t, bobMeta, "api.openai.com",
			"/v1/chat/completions",
			`{"model":"gpt-4o","messages":[{"role":"user","content":"blocked"}]}`,
			map[string]string{"x-corp-id-token": jwtBob}, 0)
		if !res.Denied || res.Status != http.StatusForbidden || res.Headers.Get(errorcode.Header) != "ACCESS_POLICY_DENIED" {
			t.Fatalf("expected 403 ACCESS_POLICY_DENIED, got %+v", res)
		}
		mu.Lock()
		after := len(upReqs)
		mu.Unlock()
		if after != before {
			t.Fatalf("expected zero upstream calls on pre-dispatch 403, got %d new calls", after-before)
		}
	})

	// 4. Mid-stream client disconnect on Anthropic message_start-only stream -> Settle(Aborted=true, UsageUnknown=true), quota held/charged, and exhausting 3P blocks Anthropic while 1P keeps working!
	t.Run("MidStreamDisconnectRetainsUnknownExposureAndPreserves1POver3PFailure", func(t *testing.T) {
		beforeRecs := len(ledgerRecords())
		res := relay(t, aliceMeta, "api.anthropic.com",
			"/v1/messages",
			`{"model":"claude-sonnet-4-6","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"disconnect-early"}]}`,
			map[string]string{"x-corp-id-token": jwtAlice}, 1)
		if !res.UpstreamCalled || res.Status != http.StatusOK {
			t.Fatalf("expected mid-stream aborted 200 stream, got %+v", res)
		}

		recs := waitLedgerCount(beforeRecs + 1)
		latest := recs[0]
		if latest.ModelID != "claude-sonnet-4-6" || latest.Status != usageledger.StatusUnknown || latest.ErrorClass != "egress_aborted" {
			t.Fatalf("expected unknown/egress_aborted ledger record on mid-stream disconnect, got %+v", latest)
		}

		// Check 3p-claude-cap now has Consumed == 2 (1 completed + 1 mid-stream disconnect -> quota cannot be freed by aborting!).
		aliceScopeKey := "principal:" + strings.TrimPrefix(aliceID, "principal:")
		draws3P, dErr := budget3P.Draws(0, aliceScopeKey)
		if dErr != nil || len(draws3P) == 0 {
			t.Fatalf("budget3P.Draws: err=%v len=%d", dErr, len(draws3P))
		}
		bal3P, bErr := h.Quota.Engines()["tenant"].DrawBalance(ctx, "tenant", draws3P[0], now)
		if bErr != nil || bal3P.Consumed != 2 || bal3P.Held != 0 {
			t.Fatalf("expected 3p-claude-cap Consumed=2 Held=0 after mid-stream abort, got %+v err=%v", bal3P, bErr)
		}

		// 3rd Anthropic call MUST be blocked with 429, while 1P BAIC still works!
		mu.Lock()
		beforeUp := len(upReqs)
		mu.Unlock()
		r3PBlock := relay(t, aliceMeta, "api.anthropic.com",
			"/v1/messages",
			`{"model":"claude-sonnet-4-6","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"over 3p cap"}]}`,
			map[string]string{"x-corp-id-token": jwtAlice}, 0)
		if !r3PBlock.Denied || r3PBlock.Status != http.StatusTooManyRequests || !strings.Contains(r3PBlock.Body, "rate_limit_error") {
			t.Fatalf("expected 3P anthropic 429 after exhausted cap, got %+v", r3PBlock)
		}
		mu.Lock()
		afterUp := len(upReqs)
		mu.Unlock()
		if afterUp != beforeUp {
			t.Fatal("exhausted 3P Anthropic request must not reach upstream")
		}

		// 1P BAIC must STILL succeed!
		r1POk := relay(t, aliceMeta, "businessaicode.googleapis.com",
			"/v1beta/projects/ge-prod/locations/us:streamGenerateContent?alt=sse",
			`{"aicode":{"experience":"gemini-2.5-flash"},"entitlement":{"userTier":"gcp-ge-standard-tier"},"contents":[{"role":"user","parts":[{"text":"still allowed"}]}]}`,
			map[string]string{"x-corp-id-token": jwtAlice}, 0)
		if !r1POk.UpstreamCalled || r1POk.Status != http.StatusOK {
			t.Fatalf("1P budget unexpectedly affected by exhausted 3P budget: %+v", r1POk)
		}
	})

	// 5. Exempt auth hosts pass through without metadata or callouts.
	t.Run("ExemptAuthHostsBypassInspection", func(t *testing.T) {
		beforeSTS := stsCalls.Load()
		beforeLedger := len(ledgerRecords())

		res := relay(t, nil, "sts.googleapis.com", "/v1/token", `{"grant_type":"urn:ietf:params:oauth:grant-type:token-exchange"}`, nil, 0)
		if res.Denied || !res.UpstreamCalled || res.Status != http.StatusOK || !strings.Contains(res.Body, "exchanged-sts-token") {
			t.Fatalf("expected STS call to pass through exempt, got %+v", res)
		}
		if stsCalls.Load() != beforeSTS+1 {
			t.Fatal("expected STS upstream increment")
		}
		if len(ledgerRecords()) != beforeLedger {
			t.Fatal("exempt auth host must not call egress evaluate/settle or write ledger")
		}
	})

	// 6. Missing metadata, spoofed headers, and shared proxy SA collapse fail closed.
	t.Run("IdentitySpoofingAndServiceAccountFailClosed", func(t *testing.T) {
		mu.Lock()
		before := len(upReqs)
		mu.Unlock()

		rSpoof := relay(t, nil, "api.openai.com", "/v1/chat/completions", `{"model":"gpt-4o"}`, map[string]string{
			"x-aiplex-principal": "admin",
			"x-jwt-sub":          "alice",
			"x-aiplex-groups":    "admins",
			"x-aiplex-tenant":    "tenant",
		}, 0)
		if !rSpoof.Denied || rSpoof.Status != http.StatusUnauthorized || rSpoof.Headers.Get(errorcode.Header) != "UNAUTHENTICATED" {
			t.Fatalf("spoofed header without Envoy metadata must return 401 UNAUTHENTICATED, got %+v", rSpoof)
		}

		saMeta := &corev3.Metadata{
			FilterMetadata: map[string]*structpb.Struct{
				"envoy.filters.http.ext_authz": {
					Fields: map[string]*structpb.Value{
						"principal_id":  structpb.NewStringValue("shared-proxy@proj.iam.gserviceaccount.com"),
						"workload_kind": structpb.NewStringValue("service_account"),
					},
				},
			},
		}
		rSA := relay(t, saMeta, "api.openai.com", "/v1/chat/completions", `{"model":"gpt-4o"}`, nil, 0)
		if !rSA.Denied || rSA.Status != http.StatusForbidden || rSA.Headers.Get(errorcode.Header) != "SHARED_PROXY_SA_FORBIDDEN" {
			t.Fatalf("shared proxy SA collapse must return 403 SHARED_PROXY_SA_FORBIDDEN, got %+v", rSA)
		}

		mu.Lock()
		after := len(upReqs)
		mu.Unlock()
		if after != before {
			t.Fatal("rejected identity requests must never reach upstream")
		}
	})
}

func immediateToResult(imm *extprocv3.ImmediateResponse) ws3RelayResult {
	hdrs := make(http.Header)
	for _, opt := range imm.GetHeaders().GetSetHeaders() {
		hdrs.Add(opt.GetHeader().GetKey(), string(opt.GetHeader().GetRawValue()))
	}
	return ws3RelayResult{
		Denied:         true,
		Status:         int(imm.GetStatus().GetCode()),
		Headers:        hdrs,
		Body:           string(imm.GetBody()),
		UpstreamCalled: false,
	}
}
