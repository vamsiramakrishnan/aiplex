package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/usageledger"
	sdk "github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
)

// Exercise the SDK through the actual module mount. Supplying PathValue by hand
// hides differences between the module's Chi router and net/http handlers.
func TestClientSDKThroughMountedModule(t *testing.T) {
	ctx := context.Background()
	store := resources.NewMemoryStore()
	tenant := func(*http.Request) (string, error) { return "tenant", nil }
	clients := api.NewClientHandler(store, tenant, clientplex.ResolverFunc(func(_ context.Context, tenant, id string) (clientplex.Destination, error) {
		if tenant != "tenant" || id != "models" {
			return clientplex.Destination{}, errors.New("wrong destination namespace")
		}
		return clientplex.Destination{ID: id, Endpoint: "https://models.example/v1", Protocols: []string{clientplex.Responses}}, nil
	}))
	available := builtinModules(nil, nil, nil)
	extendConnectedModules(available, api.NewConnectedHandler(store, nil, tenant, nil, true), clients)
	router := chi.NewRouter()
	router.Route("/api/v1", available["clientplex"].mount)
	server := httptest.NewServer(router)
	defer server.Close()
	client := sdk.NewClient(server.URL)
	registration := sdk.ClientRegistration{ID: "developer", ProfileID: "codex", Mode: "gateway", Protocol: clientplex.Responses, PrincipalBinding: "principal:user", DestinationRef: "models", ModelID: "declared-model", AuthMode: "gateway-key", CredentialEnv: "MODEL_TOKEN", CredentialRef: "credentials/user"}
	created, err := client.PutClientRegistration(ctx, registration, 0)
	if err != nil || created.ID != registration.ID || created.Revision != 1 {
		t.Fatalf("SDK cannot create through mounted ClientPlex: %+v %v", created, err)
	}
	read, err := client.GetClientRegistration(ctx, registration.ID)
	if err != nil || read.Revision != created.Revision || read.ID != created.ID {
		t.Fatal("mounted read lost registration/revision", read, err)
	}
	plan, err := client.PlanClientConnection(ctx, registration.ID)
	if err != nil || plan.RegistrationID != registration.ID || len(plan.Artifacts) == 0 {
		t.Fatal("mounted plan does not resolve saved registration", plan, err)
	}
	registration.ModelID = "another-declared-model"
	updated, err := client.PutClientRegistration(ctx, registration, created.Revision)
	if err != nil || updated.Revision != 2 {
		t.Fatal("mounted update lost CAS", updated, err)
	}
	if _, err := client.PutClientRegistration(ctx, registration, created.Revision); err == nil {
		t.Fatal("mounted route accepted a stale SDK revision")
	}
	if err := client.DeleteClientRegistration(ctx, registration.ID, updated.Revision); err != nil {
		t.Fatal("mounted delete could not resolve registration", err)
	}
	if _, err := client.GetClientRegistration(ctx, registration.ID); err == nil {
		t.Fatal("deleted registration still readable")
	}
}

// sdkVerifyServer mounts ClientPlex with a usage ledger and an access point named "models",
// and counts every HTTP request it receives.
func sdkVerifyServer(t *testing.T) (*sdk.Client, *atomic.Int32) {
	t.Helper()
	store := resources.NewMemoryStore()
	tenant := func(*http.Request) (string, error) { return "tenant", nil }
	if _, err := store.Put(context.Background(), resources.Record{TenantID: "tenant", Kind: api.AccessPointKind, ID: "models", Spec: json.RawMessage(`{}`)}, 0); err != nil {
		t.Fatal(err)
	}
	clients := api.NewClientHandler(store, tenant, clientplex.ResolverFunc(func(_ context.Context, tenant, id string) (clientplex.Destination, error) {
		if tenant != "tenant" || id != "models" {
			return clientplex.Destination{}, errors.New("wrong destination namespace")
		}
		return clientplex.Destination{ID: id, Endpoint: "https://models.example/v1", Protocols: []string{clientplex.Responses}}, nil
	})).WithLedger(usageledger.NewMemoryStore())
	available := builtinModules(nil, nil, nil)
	extendConnectedModules(available, api.NewConnectedHandler(store, nil, tenant, nil, true), clients)
	router := chi.NewRouter()
	router.Route("/api/v1", available["clientplex"].mount)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		router.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return sdk.NewClient(server.URL), &hits
}

func TestSDKVerifyClientRegistrationRefusesUnknownRequest(t *testing.T) {
	ctx := context.Background()
	client, _ := sdkVerifyServer(t)
	created, err := client.PutClientRegistration(ctx, sdk.ClientRegistration{ID: "developer", ProfileID: "codex", Mode: "gateway", Protocol: clientplex.Responses, PrincipalBinding: "principal:user", DestinationRef: "models", ModelID: "declared-model", AuthMode: "gateway-key", CredentialEnv: "MODEL_TOKEN", CredentialRef: "credentials/user"}, 0)
	if err != nil {
		t.Fatal("cannot register client", err)
	}
	_, err = client.VerifyClientRegistration(ctx, created.ID, "req-never-sent", created.Revision)
	var apiErr *sdk.Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict {
		t.Fatalf("unknown request id: want 409 *sdk.Error, got %v", err)
	}
}

func TestSDKVerifyClientRegistrationRejectsBadInput(t *testing.T) {
	ctx := context.Background()
	client, hits := sdkVerifyServer(t)
	before := hits.Load()
	cases := []struct {
		name     string
		id       string
		request  string
		revision uint64
	}{
		{"empty request id", "developer", "", 1},
		{"zero revision", "developer", "req-1", 0},
		{"bad registration id", "Bad_ID", "req-1", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := client.VerifyClientRegistration(ctx, tc.id, tc.request, tc.revision)
			var inputErr *sdk.InputError
			if !errors.As(err, &inputErr) {
				t.Fatalf("want *sdk.InputError, got %v", err)
			}
		})
	}
	if got := hits.Load(); got != before {
		t.Fatalf("bad input sent %d HTTP request(s)", got-before)
	}
}
