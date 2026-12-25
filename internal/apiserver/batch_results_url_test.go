package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/modelapi"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolcredential"
)

// The official Anthropic clients fetch the results of a batch from its results_url
// with the client's credential, the caller's AIPlex token. They add a path to their
// base URL and call an address as it is. This test does the same. The token stays
// with the AIPlex that the client uses, whatever AIPLEX_PUBLIC_URL says, and the
// batch settles.
func TestBatchResultsAreFetchedThroughTheCallersRoute(t *testing.T) {
	const batch = "/v1/messages/batches/msgbatch_1"
	const line = `{"custom_id":"a","result":{"type":"succeeded","message":{"id":"msg_1","type":"message","model":"model-a","usage":{"input_tokens":5,"output_tokens":2}}}}` + "\n"
	var strays atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { strays.Add(1) }))
	defer elsewhere.Close()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == batch+"/results" {
			_, _ = io.WriteString(w, line)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":"msgbatch_1","type":"message_batch","processing_status":"ended","request_counts":{"succeeded":1},"results_url":%q}`, elsewhere.URL+batch+"/results")
	}))
	defer provider.Close()
	t.Setenv("AIPLEX_TOOL_SECRET_SURFACE_KEY", "surface-key")
	connections := connectionsFile(t, fmt.Sprintf(`{"network":{"allowed_origins":[%q],"allow_loopback":true},"identities":[]}`, provider.URL))
	operations, err := modelapi.SelectProviderOperations(modelapi.ProviderAnthropic, "anthropic.message-batches-create", "anthropic.message-batches-get", "anthropic.message-batches-results")
	if err != nil {
		t.Fatal(err)
	}
	surface, err := json.Marshal(api.ModelConnection{
		Surface: modelapi.Surface{
			ID: "ant", Protocol: modelapi.ProtocolAnthropicBatches, Origin: provider.URL, Models: []string{"model-a"}, Operations: operations,
			Provider: &modelapi.Provider{ID: modelapi.ProviderAnthropic, AnthropicVersion: "2023-06-01"},
		},
		Auth: &toolcredential.Auth{Type: toolcredential.APIKey, In: toolcredential.InHeader, Name: "x-api-key", SecretRef: "surface-key"},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, route := range []string{"/api/v1/llm/native/ant", "/api/v1/llm/gateway/ant"} {
		t.Run(route, func(t *testing.T) {
			s := newAuthzServer(t, func(cfg *config.Config) {
				cfg.DevelopmentMode, cfg.ConnectionsFile, cfg.PublicURL = true, connections, elsewhere.URL
				cfg.EnabledModules, cfg.QuotaFile = []string{"llmplex"}, ""
			})
			s.put(t, authzHomeTenant, "model-surface", "ant", string(surface))
			if err := s.store.PutRoleBinding(context.Background(), &models.RoleBinding{ID: "batches", Group: "batches", Role: models.RoleAdmin, Scopes: []string{"llm:surface:ant:*", "llm:model:model-a"}}); err != nil {
				t.Fatal(err)
			}
			gateway := httptest.NewServer(s.handler)
			defer gateway.Close()
			call := func(method, address, body string) string {
				t.Helper()
				if strings.HasPrefix(address, "/") {
					address = gateway.URL + route + address
				}
				r, err := http.NewRequest(method, address, strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				r.Header.Set("Authorization", "Bearer group.batches")
				r.Header.Set("Content-Type", "application/json")
				response, err := gateway.Client().Do(r)
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				answer, err := io.ReadAll(response.Body)
				if err != nil || response.StatusCode != http.StatusOK {
					t.Fatalf("%s %s: %d %s %v", method, address, response.StatusCode, answer, err)
				}
				return string(answer)
			}

			call("POST", "/v1/messages/batches", `{"requests":[{"custom_id":"a","params":{"model":"model-a","max_tokens":5,"messages":[{"role":"user","content":"x"}]}}]}`)
			var object struct {
				ResultsURL string `json:"results_url"`
			}
			if err := json.Unmarshal([]byte(call("GET", batch, "")), &object); err != nil {
				t.Fatal(err)
			}
			if got := call("GET", object.ResultsURL, ""); got != line || strays.Load() != 0 {
				t.Fatalf("results_url %q gave %q; %d requests with the caller's token went elsewhere", object.ResultsURL, got, strays.Load())
			}
			if settled := call("GET", gateway.URL+"/api/v1/llm/batches?state=settled", ""); !strings.Contains(settled, `"msgbatch_1"`) {
				t.Fatalf("the batch is still open: %s", settled)
			}
		})
	}
}
