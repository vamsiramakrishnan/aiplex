package devstack

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/accesspolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
	"github.com/vamsiramakrishnan/aiplex/pkg/clientplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/routing"
	"github.com/vamsiramakrishnan/aiplex/pkg/skillsplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

func TestSeedRestartPreservesUserSettings(t *testing.T) {
	for _, tc := range []struct {
		name, path, current, defaults, want string
	}{
		{
			name:     "surface controls and model additions",
			path:     "/api/v1/llm/surfaces/local-models",
			current:  `{"surface":{"id":"local-models","origin":"http://127.0.0.1:10001","protocol":"openai-chat","provider":{"id":"openai-compatible","stream_usage":"off"},"models":["mock-gpt","extra"],"limits":{"max_body_bytes":12345}},"auth":{"type":"bearer","secret_ref":"operator-key"}}`,
			defaults: `{"surface":{"id":"local-models","origin":"http://127.0.0.1:20001","protocol":"openai-chat","provider":{"id":"openai-compatible","stream_usage":"inject"},"models":["mock-gpt"]},"auth":{"type":"none"}}`,
			want:     `{"surface":{"id":"local-models","origin":"http://127.0.0.1:20001","protocol":"openai-chat","provider":{"id":"openai-compatible","stream_usage":"off"},"models":["mock-gpt","extra"],"limits":{"max_body_bytes":12345}},"auth":{"type":"bearer","secret_ref":"operator-key"}}`,
		},
		{
			name:     "tool allowlist and authentication",
			path:     "/api/v1/mcp/connections/local-tools",
			current:  `{"id":"local-tools","resource_url":"http://127.0.0.1:10002","execution":{"endpoint":"http://127.0.0.1:10002","allowed_tools":["echo"]},"auth":{"type":"bearer","secret_ref":"operator-key"}}`,
			defaults: `{"id":"local-tools","resource_url":"http://127.0.0.1:20002","execution":{"endpoint":"http://127.0.0.1:20002","allowed_tools":["echo","add","reset_counter"]},"auth":{"type":"none"}}`,
			want:     `{"id":"local-tools","resource_url":"http://127.0.0.1:20002","execution":{"endpoint":"http://127.0.0.1:20002","allowed_tools":["echo"]},"auth":{"type":"bearer","secret_ref":"operator-key"}}`,
		},
		{
			name:     "agent identity selection",
			path:     "/api/v1/a2a/connections/local-agent",
			current:  `{"id":"local-agent","provider":"google-agent-runtime","endpoint":"http://127.0.0.1:10003","identity_ref":"operator-identity"}`,
			defaults: `{"id":"local-agent","provider":"google-agent-runtime","endpoint":"http://127.0.0.1:20003","identity_ref":"dev-agent-identity"}`,
			want:     `{"id":"local-agent","provider":"google-agent-runtime","endpoint":"http://127.0.0.1:20003","identity_ref":"operator-identity"}`,
		},
		{
			name:     "access point restrictions",
			path:     "/api/v1/access-points/local",
			current:  `{"id":"local","display_name":"Restricted local","caller_kinds":["user"],"subjects":{"principals":["alice"]},"models":[]}`,
			defaults: `{"id":"local","display_name":"Local development","caller_kinds":["user","agent","client"],"subjects":{},"models":[{"name":"mock-gpt","surface_ref":"local-models"}]}`,
		},
		{
			name:     "exact custom price",
			path:     "/api/v1/usage/prices/mock-gpt",
			current:  `{"id":"mock-gpt","meters":{"input_tokens":{"numerator":9007199254740993,"denominator":100}}}`,
			defaults: `{"id":"mock-gpt","meters":{"input_tokens":{"numerator":15,"denominator":100}}}`,
		},
		{
			name:     "home tenant metadata",
			path:     "/api/v1/tenants/development",
			current:  `{"id":"development","display_name":"Team Dev","description":"Custom tenant","status":"active","isolation_tier":"shared"}`,
			defaults: `{"id":"development","display_name":"Development","description":"Local default","status":"active","isolation_tier":"shared"}`,
		},
		{
			name:     "starter audit access policy",
			path:     "/api/v1/policies/dev-audit-destructive-tools",
			current:  `{"id":"dev-audit-destructive-tools","description":"Operator tightened","scope":{"kind":"tenant"},"planes":["tool"],"mode":"enforce","default_effect":"allow"}`,
			defaults: `{"id":"dev-audit-destructive-tools","description":"Audit-only starter","scope":{"kind":"tenant"},"planes":["tool"],"mode":"audit","default_effect":"allow"}`,
		},
		{
			name:     "starter daily budget",
			path:     "/api/v1/budgets/dev-team-daily",
			current:  `{"id":"dev-team-daily","display_name":"Custom cap","limit":{"unit":"cost","currency":"USD","amount":"99.00"}}`,
			defaults: `{"id":"dev-team-daily","display_name":"Dev team daily","limit":{"unit":"cost","currency":"USD","amount":"25.00"}}`,
		},
		{
			name:     "custom names are never rewired",
			path:     "/api/v1/llm/surfaces/my-models",
			current:  `{"surface":{"id":"my-models","origin":"http://127.0.0.1:10004","models":["mine"]}}`,
			defaults: `{"surface":{"id":"my-models","origin":"http://127.0.0.1:20004","models":["default"]}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			stored := json.RawMessage(tc.current)
			updates := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.Method {
				case http.MethodGet:
					w.Header().Set("ETag", `"7"`)
					_ = json.NewEncoder(w).Encode(map[string]any{"revision": 7, "spec": stored})
				case http.MethodPut:
					if r.Header.Get("If-Match") == "0" {
						w.WriteHeader(http.StatusConflict)
						return
					}
					if r.Header.Get("If-Match") != `"7"` {
						t.Errorf("update lost optimistic concurrency: %q", r.Header.Get("If-Match"))
						w.WriteHeader(http.StatusPreconditionFailed)
						return
					}
					stored, _ = io.ReadAll(r.Body)
					updates++
					w.WriteHeader(http.StatusNoContent)
				}
			}))
			defer srv.Close()
			api := API{URL: srv.URL, HTTP: srv.Client()}
			if err := api.Upsert(context.Background(), tc.path, json.RawMessage(tc.defaults)); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			want := tc.want
			if want == "" {
				want = tc.current
				if updates != 0 {
					t.Errorf("resource without launcher-owned fields received %d updates", updates)
				}
			}
			decode := func(raw []byte) any {
				var value any
				d := json.NewDecoder(strings.NewReader(string(raw)))
				d.UseNumber()
				if err := d.Decode(&value); err != nil {
					t.Fatal(err)
				}
				return value
			}
			if !reflect.DeepEqual(decode(stored), decode([]byte(want))) {
				t.Fatalf("restart replaced user configuration:\n got %s\nwant %s", stored, want)
			}
		})
	}
}

func TestSeedRestartRejectsIncompatibleModelSurface(t *testing.T) {
	for _, field := range []string{"provider", "protocol", "models"} {
		t.Run(field, func(t *testing.T) {
			current := map[string]any{"surface": map[string]any{
				"origin": "http://127.0.0.1:10001", "protocol": "openai-chat",
				"provider": map[string]any{"id": "openai-compatible"}, "models": []string{"mock-gpt"},
			}}
			surface := current["surface"].(map[string]any)
			switch field {
			case "provider":
				surface[field] = map[string]any{"id": "anthropic"}
			case "protocol":
				surface[field] = "anthropic-messages"
			case "models":
				surface[field] = []string{"custom-only"}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Header().Set("ETag", `"3"`)
					_ = json.NewEncoder(w).Encode(map[string]any{"spec": current})
					return
				}
				if r.Header.Get("If-Match") != "0" {
					t.Error("incompatible surface was overwritten")
				}
				w.WriteHeader(http.StatusConflict)
			}))
			defer srv.Close()
			defaults, _, err := SurfaceSpec(SeedSurface, "mock", "http://127.0.0.1:20001", MockModel)
			if err != nil {
				t.Fatal(err)
			}
			err = (API{URL: srv.URL, HTTP: srv.Client()}).Upsert(context.Background(), "/api/v1/llm/surfaces/"+SeedSurface, defaults)
			if err == nil || !strings.Contains(err.Error(), "incompatible") {
				t.Fatalf("expected incompatibility error, got %v", err)
			}
			for _, want := range []string{"stored surface.", "selected=", PersistedStatePath, "without --persist", "docs/local-development.md#persistent-restarts", "No changes written to this resource"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q lacks %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "127.0.0.1") {
				t.Errorf("error leaks endpoint: %v", err)
			}
		})
	}
}

type seedRecord struct {
	rev  uint64
	spec json.RawMessage
}

type fullSeedFakeAPI struct {
	mu            sync.Mutex
	quota         bool
	quotaTariff   bool
	resources     map[string]seedRecord
	skills        map[string]json.RawMessage
	sharedAgent   map[string]json.RawMessage
	memNamespaces map[string]json.RawMessage
	memEntries    map[string]json.RawMessage
	budgetCalls   int
}

func newFullSeedFakeAPI(quota, quotaTariff bool) *fullSeedFakeAPI {
	return &fullSeedFakeAPI{
		quota:         quota,
		quotaTariff:   quotaTariff,
		resources:     map[string]seedRecord{},
		skills:        map[string]json.RawMessage{},
		sharedAgent:   map[string]json.RawMessage{},
		memNamespaces: map[string]json.RawMessage{},
		memEntries:    map[string]json.RawMessage{},
	}
}

func (f *fullSeedFakeAPI) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/skills":
			f.handleCreateSkill(w, r, body)
		case strings.HasPrefix(r.URL.Path, "/api/v1/skills/"):
			f.handleGetMap(w, r, f.skills, strings.TrimPrefix(r.URL.Path, "/api/v1/skills/"))
		case r.URL.Path == "/api/v1/a2a/shared":
			f.handleCreateSharedAgent(w, r, body)
		case strings.HasPrefix(r.URL.Path, "/api/v1/a2a/shared/"):
			f.handleGetMap(w, r, f.sharedAgent, strings.TrimPrefix(r.URL.Path, "/api/v1/a2a/shared/"))
		case r.URL.Path == "/api/v1/memory/namespaces":
			f.handleMemoryNamespaceCreate(w, r, body)
		case strings.HasPrefix(r.URL.Path, "/api/v1/memory/namespaces/"):
			f.handleMemorySubpath(w, r, body)
		case strings.HasPrefix(r.URL.Path, "/api/v1/clients/registrations/"):
			f.handleClientRegistration(w, r, body)
		case strings.HasPrefix(r.URL.Path, "/api/v1/budgets/"):
			f.budgetCalls++
			if !f.quota {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"code":"QUOTAPLEX_REQUIRED"}`))
				return
			}
			f.handlePutResource(w, r, body, http.StatusConflict)
		case strings.HasPrefix(r.URL.Path, "/api/v1/tenants/"):
			f.handlePutResource(w, r, body, http.StatusPreconditionFailed)
		default:
			f.handlePutResource(w, r, body, http.StatusConflict)
		}
	})
}

func (f *fullSeedFakeAPI) handlePutResource(w http.ResponseWriter, r *http.Request, body []byte, createConflict int) {
	if r.Method == http.MethodGet {
		rec, ok := f.resources[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", `"`+strconv.FormatUint(rec.rev, 10)+`"`)
		_ = json.NewEncoder(w).Encode(map[string]any{"revision": rec.rev, "spec": rec.spec})
		return
	}
	if r.Method != http.MethodPut {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if err := f.validateResource(r.URL.Path, body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(err.Error()))
		return
	}
	ifMatch := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`)
	rec, exists := f.resources[r.URL.Path]
	if ifMatch == "" || ifMatch == "0" {
		if exists {
			w.WriteHeader(createConflict)
			return
		}
		f.resources[r.URL.Path] = seedRecord{rev: 1, spec: append(json.RawMessage(nil), body...)}
		w.Header().Set("ETag", `"1"`)
		w.WriteHeader(http.StatusOK)
		return
	}
	if !exists || strconv.FormatUint(rec.rev, 10) != ifMatch {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	rec.rev++
	rec.spec = append(json.RawMessage(nil), body...)
	f.resources[r.URL.Path] = rec
	w.Header().Set("ETag", `"`+strconv.FormatUint(rec.rev, 10)+`"`)
	w.WriteHeader(http.StatusOK)
}

func (f *fullSeedFakeAPI) validateResource(path string, body []byte) error {
	switch {
	case strings.HasPrefix(path, "/api/v1/tenants/"):
		var spec tenants.Spec
		if err := json.Unmarshal(body, &spec); err != nil {
			return err
		}
		return spec.Validate()
	case strings.HasPrefix(path, "/api/v1/policies/"):
		_, _, err := accesspolicy.CompileRawPolicy(body)
		return err
	case strings.HasPrefix(path, "/api/v1/budgets/"):
		b, err := budgets.Decode(strings.TrimPrefix(path, "/api/v1/budgets/"), body)
		if err != nil {
			return err
		}
		if b.EffectiveUnit() == budgets.UnitCost && !f.quotaTariff {
			return http.ErrNotSupported
		}
		for _, apID := range b.Members.AccessPoints {
			if _, ok := f.resources["/api/v1/access-points/"+apID]; !ok {
				return http.ErrNotSupported
			}
		}
		return nil
	case path == "/api/v1/access-points/"+SeedAccessPoint:
		var ap struct {
			Models []struct {
				Name     string            `json:"name"`
				Backends []routing.Backend `json:"backends"`
				Routing  *routing.Routing  `json:"routing"`
			} `json:"models"`
			Agents []struct {
				Name          string `json:"name"`
				ConnectionRef string `json:"connection_ref"`
			} `json:"agents"`
		}
		if err := json.Unmarshal(body, &ap); err != nil {
			return err
		}
		for _, m := range ap.Models {
			if len(m.Backends) > 0 {
				if err := routing.ValidateBackends(m.Backends); err != nil {
					return err
				}
				if err := m.Routing.Validate(len(m.Backends)); err != nil {
					return err
				}
			}
		}
		for _, a := range ap.Agents {
			if _, ok := f.resources["/api/v1/a2a/connections/"+a.ConnectionRef]; !ok {
				return http.ErrNotSupported
			}
		}
	}
	return nil
}

func (f *fullSeedFakeAPI) handleClientRegistration(w http.ResponseWriter, r *http.Request, body []byte) {
	if r.Method == http.MethodGet {
		rec, ok := f.resources[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", `"`+strconv.FormatUint(rec.rev, 10)+`"`)
		_ = json.NewEncoder(w).Encode(map[string]any{"revision": rec.rev, "spec": rec.spec})
		return
	}
	if r.Method != http.MethodPut {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	// Mirror internal/api/clients.go clientRevision: explicit "0" is rejected.
	rawIfMatch := r.Header.Get("If-Match")
	if rawIfMatch != "" {
		if rawIfMatch == "0" || rawIfMatch == `"0"` {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"INVALID_REVISION","message":"If-Match must contain a positive numeric revision"}`))
			return
		}
	}
	var reg clientplex.Registration
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&reg); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(err.Error()))
		return
	}
	if _, ok := f.resources["/api/v1/access-points/"+reg.DestinationRef]; !ok {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("destination access point missing"))
		return
	}
	if _, err := clientplex.BuildPlan(r.Context(), DevTenant, reg, clientplex.ResolverFunc(func(_ context.Context, _, ref string) (clientplex.Destination, error) {
		return clientplex.Destination{
			ID:           ref,
			Provider:     "aiplex",
			Endpoint:     "http://127.0.0.1:8080/ap/" + ref,
			Protocols:    []string{clientplex.OpenAIChat, clientplex.Responses, clientplex.Messages, clientplex.GenAI},
			Availability: "configured",
			ModelIDs:     []string{MockModel, MockModelHA, "mock-claude", "mock-responses", "mock-gemini"},
		}, nil
	})); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(err.Error()))
		return
	}
	if _, exists := f.resources[r.URL.Path]; exists && rawIfMatch == "" {
		w.WriteHeader(http.StatusConflict)
		return
	}
	f.resources[r.URL.Path] = seedRecord{rev: 1, spec: append(json.RawMessage(nil), body...)}
	w.Header().Set("ETag", `"1"`)
	w.WriteHeader(http.StatusCreated)
}

func (f *fullSeedFakeAPI) handleCreateSkill(w http.ResponseWriter, r *http.Request, body []byte) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID         string                 `json:"id"`
		Name       string                 `json:"name"`
		Files      []skillsplex.SkillFile `json:"files"`
		Visibility string                 `json:"visibility"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if !skillsplex.ValidSlug(req.ID) || (req.Name != "" && !skillsplex.ValidSlug(req.Name)) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("invalid skill slug"))
		return
	}
	if _, _, _, err := skillsplex.ValidateBundle(req.Files); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(err.Error()))
		return
	}
	if _, exists := f.skills[req.ID]; exists {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"ALREADY_EXISTS"}`))
		return
	}
	f.skills[req.ID] = append(json.RawMessage(nil), body...)
	w.WriteHeader(http.StatusCreated)
}

func (f *fullSeedFakeAPI) handleCreateSharedAgent(w http.ResponseWriter, r *http.Request, body []byte) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID   string              `json:"id"`
		Spec agentplex.AgentSpec `json:"spec"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if _, err := agentplex.ValidateAndNormalizeSpec(req.ID, req.Spec); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(err.Error()))
		return
	}
	for _, pin := range req.Spec.SkillRefs {
		if _, ok := f.skills[pin.SkillID]; !ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("referenced skill missing"))
			return
		}
	}
	if req.Spec.AccessPointID != "" {
		if _, ok := f.resources["/api/v1/access-points/"+req.Spec.AccessPointID]; !ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("referenced access point missing"))
			return
		}
	}
	if _, exists := f.sharedAgent[req.ID]; exists {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"ALREADY_EXISTS"}`))
		return
	}
	f.sharedAgent[req.ID] = append(json.RawMessage(nil), body...)
	w.WriteHeader(http.StatusCreated)
}

func (f *fullSeedFakeAPI) handleGetMap(w http.ResponseWriter, r *http.Request, m map[string]json.RawMessage, id string) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	raw, ok := m[id]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (f *fullSeedFakeAPI) handleMemoryNamespaceCreate(w http.ResponseWriter, r *http.Request, body []byte) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.ID == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if _, exists := f.memNamespaces[req.ID]; exists {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"CONFLICT"}`))
		return
	}
	f.memNamespaces[req.ID] = append(json.RawMessage(nil), body...)
	w.WriteHeader(http.StatusCreated)
}

func (f *fullSeedFakeAPI) handleMemorySubpath(w http.ResponseWriter, r *http.Request, body []byte) {
	rel := strings.TrimPrefix(r.URL.Path, "/api/v1/memory/namespaces/")
	if id, key, ok := strings.Cut(rel, "/entries/"); ok {
		if _, exists := f.memNamespaces[id]; !exists {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		entryKey := id + "/" + key
		switch r.Method {
		case http.MethodGet:
			raw, found := f.memEntries[entryKey]
			if !found {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
		case http.MethodPut:
			f.memEntries[entryKey] = append(json.RawMessage(nil), body...)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return
	}
	f.handleGetMap(w, r, f.memNamespaces, rel)
}

func TestFullPlexSeedAndIdempotentRestart(t *testing.T) {
	t.Run("quota tariff initial seed, policy check, and idempotent restart", func(t *testing.T) {
		fake := newFullSeedFakeAPI(true, true)
		srv := httptest.NewServer(fake.handler())
		defer srv.Close()

		stack := &Stack{
			APIURL:      srv.URL,
			IssuerURL:   "http://127.0.0.1:41000",
			ModelsURL:   "http://127.0.0.1:41001",
			ModelsBURL:  "http://127.0.0.1:41002",
			MCPURL:      "http://127.0.0.1:41003",
			KeyedMCPURL: "http://127.0.0.1:41004",
			AgentURL:    "http://127.0.0.1:41005",
			opts:        Options{Quota: true, QuotaTariff: true},
		}
		ctx := context.Background()
		seeded, err := stack.Seed(ctx, SeedOptions{})
		if err != nil {
			t.Fatalf("initial Seed failed: %v", err)
		}
		if seeded.Tenant != SeedTenant || seeded.Skill != SeedSkill || seeded.SharedAgent != SeedSharedAgent ||
			seeded.AccessPolicy != SeedAccessPolicy || seeded.Budget != SeedBudget || seeded.ClientRegistration != SeedClientRegistration ||
			seeded.AgentConnection != SeedAgentConnection || seeded.MemoryNamespace != SeedMemoryNamespace {
			t.Fatalf("unexpected Seeded summary: %+v", seeded)
		}
		if _, ok := fake.memEntries[SeedMemoryNamespace+"/welcome"]; !ok {
			t.Fatalf("expected seeded welcome entry in %s", SeedMemoryNamespace)
		}

		// Verify all 5 models (including mock-gpt-ha failover) on local AP and local-agent attachment.
		var ap struct {
			Models []struct {
				Name     string            `json:"name"`
				Backends []routing.Backend `json:"backends"`
				Routing  *routing.Routing  `json:"routing"`
			} `json:"models"`
			Agents []struct {
				Name          string `json:"name"`
				ConnectionRef string `json:"connection_ref"`
			} `json:"agents"`
		}
		if err := json.Unmarshal(fake.resources["/api/v1/access-points/"+SeedAccessPoint].spec, &ap); err != nil {
			t.Fatal(err)
		}
		if len(ap.Agents) != 1 || ap.Agents[0].Name != SeedAgentConnection || ap.Agents[0].ConnectionRef != SeedAgentConnection {
			t.Fatalf("local AP missing local-agent: %+v", ap.Agents)
		}
		var foundHA bool
		for _, m := range ap.Models {
			if m.Name == MockModelHA {
				foundHA = true
				if len(m.Backends) != 2 || m.Backends[0].SurfaceRef != SeedSurface || m.Backends[1].SurfaceRef != SeedSurfaceB ||
					m.Routing == nil || m.Routing.Strategy != routing.StrategyPriority {
					t.Fatalf("unexpected failover route for %s: %+v", MockModelHA, m)
				}
			}
		}
		if !foundHA {
			t.Fatalf("missing %s on local AP: %+v", MockModelHA, ap.Models)
		}

		// Verify starter audit policy compiles, audits destructive tools, and never blocks live calls.
		_, compiled, err := accesspolicy.CompileRawPolicy(fake.resources["/api/v1/policies/"+SeedAccessPolicy].spec)
		if err != nil {
			t.Fatalf("compile seeded policy: %v", err)
		}
		destr := true
		dec := accesspolicy.EvaluateCompiledStack(ctx, []*accesspolicy.CompiledPolicy{compiled}, accesspolicy.EvalInput{
			Plane: accesspolicy.PlaneTool,
			Tool:  accesspolicy.ToolFacts{ConnectionID: SeedConnection, Name: "reset_counter", Annotations: accesspolicy.Annotations{DestructiveHint: &destr}},
		})
		if !dec.Allowed || len(dec.AuditHits) != 1 {
			t.Fatalf("expected mode: audit to allow and record audit hit, got %+v", dec)
		}

		// Verify starter cost budget fields.
		bud, err := budgets.Decode(SeedBudget, fake.resources["/api/v1/budgets/"+SeedBudget].spec)
		if err != nil {
			t.Fatal(err)
		}
		if bud.EffectiveUnit() != budgets.UnitCost || bud.OnUnknownCost != budgets.OnUnknownCostAllowAndFlag ||
			!bud.IncludeToolCalls || !bud.IncludeAgentCalls {
			t.Fatalf("unexpected seeded cost budget: %+v", bud)
		}

		// Second Seed without Upsert must fail cleanly on conflict.
		if _, err := stack.Seed(ctx, SeedOptions{}); err == nil {
			t.Fatal("expected non-upsert repeat Seed to fail on existing resource")
		}

		// Simulate operator edits + rotated loopback ports across restart with Upsert: true.
		fake.mu.Lock()
		fake.resources["/api/v1/tenants/"+SeedTenant] = seedRecord{rev: 2, spec: json.RawMessage(`{"id":"development","display_name":"Custom Tenant","status":"active","isolation_tier":"shared"}`)}
		fake.resources["/api/v1/policies/"+SeedAccessPolicy] = seedRecord{rev: 2, spec: json.RawMessage(`{"id":"dev-audit-destructive-tools","description":"Custom audit","scope":{"kind":"tenant"},"planes":["tool"],"mode":"audit","default_effect":"allow","rules":[{"id":"custom","planes":["tool"],"effect":"deny","subjects":{"any":true},"targets":{"any":true}}]}`)}
		fake.resources["/api/v1/budgets/"+SeedBudget] = seedRecord{rev: 2, spec: json.RawMessage(`{"id":"dev-team-daily","display_name":"Custom Team Budget","limit":{"unit":"cost","currency":"USD","amount":"50.00"},"window":{"kind":"calendar","unit":"day","time_zone":"UTC"},"members":{"access_points":["local"]},"on_unknown_cost":"allow_and_flag"}`)}
		fake.resources["/api/v1/clients/registrations/"+SeedClientRegistration] = seedRecord{rev: 2, spec: json.RawMessage(`{"id":"dev-cli","profile_id":"claude-code","mode":"gateway","protocol":"anthropic-messages","destination_ref":"local","principal_binding":"developer","model_id":"mock-claude","allowed_models":["mock-claude"],"auth_mode":"gateway-key","credential_env":"CUSTOM_TOKEN","credential_ref":"aiplex-access-token"}`)}
		fake.skills[SeedSkill] = json.RawMessage(`{"id":"dev-repo-audit","notes":"operator edited skill"}`)
		fake.sharedAgent[SeedSharedAgent] = json.RawMessage(`{"id":"dev-local-assistant","notes":"operator edited agent"}`)
		fake.mu.Unlock()

		stack.ModelsURL = "http://127.0.0.1:42001"
		stack.ModelsBURL = "http://127.0.0.1:42002"
		stack.MCPURL = "http://127.0.0.1:42003"
		stack.KeyedMCPURL = "http://127.0.0.1:42004"
		stack.AgentURL = "http://127.0.0.1:42005"

		if _, err := stack.Seed(ctx, SeedOptions{Upsert: true}); err != nil {
			t.Fatalf("Upsert Seed on restart failed: %v", err)
		}
		if _, err := stack.Seed(ctx, SeedOptions{Upsert: true}); err != nil {
			t.Fatalf("second idempotent Upsert Seed failed: %v", err)
		}

		// Verify rotated URLs updated while operator edits stayed intact.
		if !strings.Contains(string(fake.resources["/api/v1/llm/surfaces/"+SeedSurface].spec), "42001") {
			t.Fatalf("primary surface endpoint not refreshed: %s", fake.resources["/api/v1/llm/surfaces/"+SeedSurface].spec)
		}
		if !strings.Contains(string(fake.resources["/api/v1/llm/surfaces/"+SeedSurfaceB].spec), "42002") {
			t.Fatalf("secondary surface endpoint not refreshed: %s", fake.resources["/api/v1/llm/surfaces/"+SeedSurfaceB].spec)
		}
		if !strings.Contains(string(fake.resources["/api/v1/a2a/connections/"+SeedAgentConnection].spec), "42005") {
			t.Fatalf("agent endpoint not refreshed: %s", fake.resources["/api/v1/a2a/connections/"+SeedAgentConnection].spec)
		}
		if !strings.Contains(string(fake.resources["/api/v1/tenants/"+SeedTenant].spec), "Custom Tenant") {
			t.Fatalf("tenant edits overwritten: %s", fake.resources["/api/v1/tenants/"+SeedTenant].spec)
		}
		if !strings.Contains(string(fake.resources["/api/v1/policies/"+SeedAccessPolicy].spec), "Custom audit") {
			t.Fatalf("policy edits overwritten: %s", fake.resources["/api/v1/policies/"+SeedAccessPolicy].spec)
		}
		if !strings.Contains(string(fake.resources["/api/v1/budgets/"+SeedBudget].spec), "50.00") {
			t.Fatalf("budget edits overwritten: %s", fake.resources["/api/v1/budgets/"+SeedBudget].spec)
		}
		if !strings.Contains(string(fake.resources["/api/v1/clients/registrations/"+SeedClientRegistration].spec), "CUSTOM_TOKEN") {
			t.Fatalf("client edits overwritten: %s", fake.resources["/api/v1/clients/registrations/"+SeedClientRegistration].spec)
		}
		if !strings.Contains(string(fake.skills[SeedSkill]), "operator edited skill") {
			t.Fatalf("skill edits overwritten: %s", fake.skills[SeedSkill])
		}
		if !strings.Contains(string(fake.sharedAgent[SeedSharedAgent]), "operator edited agent") {
			t.Fatalf("shared agent edits overwritten: %s", fake.sharedAgent[SeedSharedAgent])
		}
	})

	t.Run("quota without tariff seeds requests budget", func(t *testing.T) {
		fake := newFullSeedFakeAPI(true, false)
		srv := httptest.NewServer(fake.handler())
		defer srv.Close()
		stack := &Stack{
			APIURL: srv.URL, IssuerURL: "http://127.0.0.1:41010", ModelsURL: "http://127.0.0.1:41011",
			ModelsBURL: "http://127.0.0.1:41012", MCPURL: "http://127.0.0.1:41013", KeyedMCPURL: "http://127.0.0.1:41014", AgentURL: "http://127.0.0.1:41015",
			opts: Options{Quota: true, QuotaTariff: false},
		}
		seeded, err := stack.Seed(context.Background(), SeedOptions{})
		if err != nil {
			t.Fatalf("Seed failed: %v", err)
		}
		if seeded.Budget != SeedBudget {
			t.Fatalf("expected seeded budget %q, got %q", SeedBudget, seeded.Budget)
		}
		bud, err := budgets.Decode(SeedBudget, fake.resources["/api/v1/budgets/"+SeedBudget].spec)
		if err != nil || bud.EffectiveUnit() != budgets.UnitRequests {
			t.Fatalf("expected valid requests budget, got %+v err=%v", bud, err)
		}
	})

	t.Run("non-quota mode skips budget seeding", func(t *testing.T) {
		fake := newFullSeedFakeAPI(false, false)
		srv := httptest.NewServer(fake.handler())
		defer srv.Close()
		stack := &Stack{
			APIURL: srv.URL, IssuerURL: "http://127.0.0.1:41020", ModelsURL: "http://127.0.0.1:41021",
			ModelsBURL: "http://127.0.0.1:41022", MCPURL: "http://127.0.0.1:41023", KeyedMCPURL: "http://127.0.0.1:41024", AgentURL: "http://127.0.0.1:41025",
		}
		seeded, err := stack.Seed(context.Background(), SeedOptions{})
		if err != nil {
			t.Fatalf("Seed failed: %v", err)
		}
		if seeded.Budget != "" || fake.budgetCalls != 0 {
			t.Fatalf("expected no budget calls in non-quota mode, got budget=%q calls=%d", seeded.Budget, fake.budgetCalls)
		}
	})
}
