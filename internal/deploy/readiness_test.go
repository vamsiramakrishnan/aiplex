package deploy_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/deploy"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

type tripwireTransport struct {
	mu       sync.Mutex
	requests int
	fn       func(*http.Request) (*http.Response, error)
}

func (t *tripwireTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.mu.Lock()
	t.requests++
	t.mu.Unlock()
	if t.fn != nil {
		return t.fn(r)
	}
	return nil, fmt.Errorf("unexpected network call: %s %s", r.Method, r.URL)
}

func (t *tripwireTransport) count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.requests
}

func installTripwireTransport(t *testing.T, fn func(*http.Request) (*http.Response, error)) *tripwireTransport {
	t.Helper()
	original := http.DefaultTransport
	tr := &tripwireTransport{fn: fn}
	http.DefaultTransport = tr
	t.Cleanup(func() { http.DefaultTransport = original })
	return tr
}

type noProberK8s struct {
	applied int
	failAt  int
	failErr error
}

func (k *noProberK8s) Apply(context.Context, deploy.Manifest) error {
	k.applied++
	if k.failAt > 0 && k.applied == k.failAt {
		return k.failErr
	}
	return nil
}

func (k *noProberK8s) Delete(context.Context, string, string, string, string) error { return nil }

type spyProberK8s struct {
	noProberK8s
	probeCalls int
	readiness  *models.InstanceReadiness
}

func (k *spyProberK8s) ProbeReadiness(_ context.Context, _ *models.Instance) *models.InstanceReadiness {
	k.probeCalls++
	return k.readiness
}

type failingScopesStore struct {
	*registry.MemoryStore
	failScopes bool
}

func (s *failingScopesStore) ModifyUserScopes(ctx context.Context, owner string, modify func([]string) ([]string, error)) error {
	if s.failScopes {
		return errors.New("scope store unavailable")
	}
	return s.MemoryStore.ModifyUserScopes(ctx, owner, modify)
}

func seedReadinessTemplates(t *testing.T, store *registry.MemoryStore) {
	t.Helper()
	ctx := context.Background()
	for _, tmpl := range []*models.Template{
		{ID: "mcp-tpl", Plane: models.PlaneMCPlex, Tools: []models.ToolInfo{{Name: "ping"}}},
		{ID: "a2a-tpl", Plane: models.PlaneA2APlex, TaskTypes: []string{"triage"}},
		{ID: "skills-tpl", Plane: models.PlaneSkillsPlex, Skills: []models.SkillInfo{{Name: "audit"}}},
		{ID: "llm-tpl", Plane: models.PlaneLLMPlex, Provider: "google", ModelID: "mock-gemini", Capabilities: []string{"text"}},
	} {
		if err := store.PutTemplate(ctx, tmpl); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNoOpK8sClientDeploySetsReadinessNotCheckedWithoutNetworkCalls(t *testing.T) {
	var _ deploy.ReadinessProber = deploy.NewNoOpK8sClient()

	tr := installTripwireTransport(t, nil)
	store := registry.NewMemoryStore()
	seedReadinessTemplates(t, store)

	engine := deploy.NewEngine(store, "test.local")
	for _, tc := range []struct {
		plane models.Plane
		tpl   string
	}{
		{models.PlaneMCPlex, "mcp-tpl"},
		{models.PlaneA2APlex, "a2a-tpl"},
		{models.PlaneSkillsPlex, "skills-tpl"},
	} {
		t.Run(string(tc.plane), func(t *testing.T) {
			inst, err := engine.Deploy(context.Background(), tc.plane, tc.tpl, nil, "owner@test", "")
			if err != nil {
				t.Fatalf("Deploy(%s): %v", tc.plane, err)
			}
			if inst.Status != models.StatusRunning {
				t.Fatalf("status = %q, want %q", inst.Status, models.StatusRunning)
			}
			if inst.Readiness == nil || inst.Readiness.State != models.ReadinessNotChecked {
				t.Fatalf("readiness = %+v, want state %q", inst.Readiness, models.ReadinessNotChecked)
			}
			if inst.Readiness.CheckedAt != nil {
				t.Fatalf("not_checked should omit CheckedAt, got %v", inst.Readiness.CheckedAt)
			}
			stored, err := store.GetInstance(context.Background(), inst.ID)
			if err != nil {
				t.Fatal(err)
			}
			if stored.Readiness == nil || stored.Readiness.State != models.ReadinessNotChecked {
				t.Fatalf("stored readiness = %+v, want state %q", stored.Readiness, models.ReadinessNotChecked)
			}
		})
	}
	if tr.count() != 0 {
		t.Fatalf("NoOpK8sClient performed %d network calls", tr.count())
	}
}

func TestUnknownAdapterWithoutReadinessProberSetsNotChecked(t *testing.T) {
	tr := installTripwireTransport(t, nil)
	store := registry.NewMemoryStore()
	seedReadinessTemplates(t, store)

	engine := deploy.NewEngineWithK8s(store, &noProberK8s{}, "test.local", "gateway")
	inst, err := engine.Deploy(context.Background(), models.PlaneMCPlex, "mcp-tpl", nil, "owner@test", "")
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	if inst.Status != models.StatusRunning {
		t.Fatalf("status = %q, want %q", inst.Status, models.StatusRunning)
	}
	if inst.Readiness == nil || inst.Readiness.State != models.ReadinessNotChecked {
		t.Fatalf("readiness = %+v, want state %q", inst.Readiness, models.ReadinessNotChecked)
	}
	if tr.count() != 0 {
		t.Fatalf("unexpected network calls: %d", tr.count())
	}
}

func TestLLMPlexDeployNeverProbesWorkloadReadiness(t *testing.T) {
	store := registry.NewMemoryStore()
	seedReadinessTemplates(t, store)

	spy := &spyProberK8s{
		readiness: &models.InstanceReadiness{State: models.ReadinessReady, Detail: "should not be called"},
	}
	engine := deploy.NewEngineWithK8s(store, spy, "test.local", "gateway")
	inst, err := engine.Deploy(context.Background(), models.PlaneLLMPlex, "llm-tpl", nil, "owner@test", "")
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	if inst.Status != models.StatusRunning {
		t.Fatalf("status = %q, want %q", inst.Status, models.StatusRunning)
	}
	if spy.probeCalls != 0 {
		t.Fatalf("LLMPlex deploy called ProbeReadiness %d times, want 0", spy.probeCalls)
	}
	if inst.Readiness == nil || inst.Readiness.State != models.ReadinessNotChecked {
		t.Fatalf("readiness = %+v, want state %q", inst.Readiness, models.ReadinessNotChecked)
	}

	// LiveK8sClient.ProbeReadiness must also refuse to probe LLMPlex without any HTTP call.
	var mu sync.Mutex
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	live := deploy.NewLiveK8sClientConfigured(deploy.WithAPIServer(srv.URL, srv.Client(), "tok", "default"))
	r := live.ProbeReadiness(context.Background(), &models.Instance{
		ID:        "llm-inst",
		Plane:     models.PlaneLLMPlex,
		Namespace: "llmplex",
	})
	if r == nil || r.State != models.ReadinessNotChecked {
		t.Fatalf("LiveK8sClient.ProbeReadiness(llmplex) = %+v, want %q", r, models.ReadinessNotChecked)
	}
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatalf("LiveK8sClient.ProbeReadiness(llmplex) made %d HTTP calls, want 0", hits)
	}
}

func TestLiveK8sClientDryRunSetsReadinessNotCheckedWithoutNetworkCalls(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "missing"))
	tr := installTripwireTransport(t, nil)

	var mu sync.Mutex
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	liveDry := deploy.NewLiveK8sClientConfigured(
		deploy.WithDryRun(true),
		deploy.WithAPIServer(srv.URL, srv.Client(), "tok", "mcplex"),
	)
	var _ deploy.ReadinessProber = liveDry

	store := registry.NewMemoryStore()
	seedReadinessTemplates(t, store)
	engine := deploy.NewEngineWithK8s(store, liveDry, "test.local", "gateway")
	inst, err := engine.Deploy(context.Background(), models.PlaneMCPlex, "mcp-tpl", nil, "owner@test", "")
	if err != nil {
		t.Fatalf("Deploy(dry-run): %v", err)
	}
	if inst.Status != models.StatusRunning {
		t.Fatalf("status = %q, want %q", inst.Status, models.StatusRunning)
	}
	if inst.Readiness == nil || inst.Readiness.State != models.ReadinessNotChecked {
		t.Fatalf("readiness = %+v, want state %q", inst.Readiness, models.ReadinessNotChecked)
	}
	mu.Lock()
	serverHits := hits
	mu.Unlock()
	if serverHits != 0 || tr.count() != 0 {
		t.Fatalf("dry-run made network calls: serverHits=%d defaultTransport=%d", serverHits, tr.count())
	}
}

func TestLiveK8sClientProbeReadinessAgainstFakeK8sAPI(t *testing.T) {
	type apiReply struct {
		status int
		body   string
		block  <-chan struct{}
	}

	var mu sync.Mutex
	reply := apiReply{status: http.StatusOK, body: `{}`}
	discoveryStatus := http.StatusOK
	lastGetPath := ""

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/apis/apps/v1" {
			mu.Lock()
			dStatus := discoveryStatus
			mu.Unlock()
			if dStatus != http.StatusOK {
				w.WriteHeader(dStatus)
				_, _ = io.WriteString(w, `{"kind":"Status","message":"discovery failed"}`)
				return
			}
			_, _ = io.WriteString(w, `{"resources":[{"name":"deployments","kind":"Deployment","namespaced":true}]}`)
			return
		}
		mu.Lock()
		lastGetPath = r.URL.Path
		cur := reply
		mu.Unlock()
		if cur.block != nil {
			select {
			case <-cur.block:
			case <-r.Context().Done():
				return
			}
		}
		w.WriteHeader(cur.status)
		_, _ = io.WriteString(w, cur.body)
	}))
	t.Cleanup(srv.Close)

	inst := &models.Instance{
		ID:        "mcp-123",
		Plane:     models.PlaneMCPlex,
		Namespace: "mcplex",
		Resources: []models.ResourceReference{
			{APIVersion: "v1", Kind: "Service", Name: "mcp-123", Namespace: "mcplex"},
			{APIVersion: "apps/v1", Kind: "Deployment", Name: "mcp-123-deploy", Namespace: "mcplex"},
		},
	}

	newClient := func() *deploy.LiveK8sClient {
		return deploy.NewLiveK8sClientConfigured(deploy.WithAPIServer(srv.URL, srv.Client(), "tok", "default"))
	}

	t.Run("ready when observed generation matches and readyReplicas meets desired", func(t *testing.T) {
		mu.Lock()
		reply = apiReply{
			status: http.StatusOK,
			body:   `{"metadata":{"generation":2},"spec":{"replicas":1},"status":{"readyReplicas":1,"observedGeneration":2}}`,
		}
		mu.Unlock()
		r := newClient().ProbeReadiness(context.Background(), inst)
		if r == nil || r.State != models.ReadinessReady {
			t.Fatalf("readiness = %+v, want %q", r, models.ReadinessReady)
		}
		if r.CheckedAt == nil {
			t.Fatal("expected CheckedAt to be populated")
		}
		mu.Lock()
		gotPath := lastGetPath
		mu.Unlock()
		if gotPath != "/apis/apps/v1/namespaces/mcplex/deployments/mcp-123-deploy" {
			t.Fatalf("probed unexpected path %q", gotPath)
		}
	})

	t.Run("ready when spec.replicas is nil (defaults to 1) and readyReplicas is 1", func(t *testing.T) {
		mu.Lock()
		reply = apiReply{
			status: http.StatusOK,
			body:   `{"metadata":{"generation":1},"spec":{},"status":{"readyReplicas":1,"observedGeneration":1}}`,
		}
		mu.Unlock()
		r := newClient().ProbeReadiness(context.Background(), inst)
		if r == nil || r.State != models.ReadinessReady {
			t.Fatalf("readiness = %+v, want %q", r, models.ReadinessReady)
		}
	})

	t.Run("ready when spec.replicas is 0 and generation observed", func(t *testing.T) {
		mu.Lock()
		reply = apiReply{
			status: http.StatusOK,
			body:   `{"metadata":{"generation":2},"spec":{"replicas":0},"status":{"readyReplicas":0,"observedGeneration":2}}`,
		}
		mu.Unlock()
		r := newClient().ProbeReadiness(context.Background(), inst)
		if r == nil || r.State != models.ReadinessReady {
			t.Fatalf("readiness = %+v, want %q", r, models.ReadinessReady)
		}
	})

	t.Run("not_ready when readyReplicas is 0", func(t *testing.T) {
		mu.Lock()
		reply = apiReply{
			status: http.StatusOK,
			body:   `{"metadata":{"generation":2},"spec":{"replicas":1},"status":{"readyReplicas":0,"observedGeneration":2}}`,
		}
		mu.Unlock()
		r := newClient().ProbeReadiness(context.Background(), inst)
		if r == nil || r.State != models.ReadinessNotReady || r.CheckedAt == nil {
			t.Fatalf("readiness = %+v, want %q with CheckedAt", r, models.ReadinessNotReady)
		}
	})

	t.Run("not_ready when observedGeneration lags generation", func(t *testing.T) {
		mu.Lock()
		reply = apiReply{
			status: http.StatusOK,
			body:   `{"metadata":{"generation":3},"spec":{"replicas":1},"status":{"readyReplicas":1,"observedGeneration":2}}`,
		}
		mu.Unlock()
		r := newClient().ProbeReadiness(context.Background(), inst)
		if r == nil || r.State != models.ReadinessNotReady || r.CheckedAt == nil {
			t.Fatalf("readiness = %+v, want %q with CheckedAt", r, models.ReadinessNotReady)
		}
	})

	for _, code := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(fmt.Sprintf("not_ready on HTTP %d", code), func(t *testing.T) {
			mu.Lock()
			reply = apiReply{status: code, body: `{"kind":"Status","message":"failed"}`}
			mu.Unlock()
			r := newClient().ProbeReadiness(context.Background(), inst)
			if r == nil || r.State != models.ReadinessNotReady || r.CheckedAt == nil {
				t.Fatalf("HTTP %d readiness = %+v, want %q with CheckedAt", code, r, models.ReadinessNotReady)
			}
		})
	}

	t.Run("not_ready on invalid JSON", func(t *testing.T) {
		mu.Lock()
		reply = apiReply{status: http.StatusOK, body: `{not-json`}
		mu.Unlock()
		r := newClient().ProbeReadiness(context.Background(), inst)
		if r == nil || r.State != models.ReadinessNotReady || r.CheckedAt == nil {
			t.Fatalf("invalid JSON readiness = %+v, want %q", r, models.ReadinessNotReady)
		}
	})

	t.Run("not_ready on API discovery failure", func(t *testing.T) {
		mu.Lock()
		discoveryStatus = http.StatusInternalServerError
		mu.Unlock()
		t.Cleanup(func() {
			mu.Lock()
			discoveryStatus = http.StatusOK
			mu.Unlock()
		})
		r := newClient().ProbeReadiness(context.Background(), inst)
		if r == nil || r.State != models.ReadinessNotReady || r.CheckedAt == nil {
			t.Fatalf("discovery 500 readiness = %+v, want %q", r, models.ReadinessNotReady)
		}
	})

	t.Run("not_ready on context canceled / timeout", func(t *testing.T) {
		ch := make(chan struct{})
		t.Cleanup(func() { close(ch) })
		mu.Lock()
		reply = apiReply{status: http.StatusOK, body: `{}`, block: ch}
		mu.Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		r := newClient().ProbeReadiness(ctx, inst)
		if r == nil || r.State != models.ReadinessNotReady || r.CheckedAt == nil {
			t.Fatalf("canceled readiness = %+v, want %q", r, models.ReadinessNotReady)
		}
	})
}

func TestLiveK8sClientEngineDeployEndToEndReadiness(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = &tripwireTransport{
		fn: func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Host, ".svc.cluster.local:8080") {
				return nil, errors.New("cluster-local discovery skipped in test")
			}
			return original.RoundTrip(r)
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1":
			_, _ = io.WriteString(w, `{"resources":[{"name":"serviceaccounts","kind":"ServiceAccount","namespaced":true},{"name":"services","kind":"Service","namespaced":true}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1":
			_, _ = io.WriteString(w, `{"resources":[{"name":"deployments","kind":"Deployment","namespaced":true}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/networking.k8s.io/v1":
			_, _ = io.WriteString(w, `{"resources":[{"name":"networkpolicies","kind":"NetworkPolicy","namespaced":true}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/gateway.networking.k8s.io/v1":
			_, _ = io.WriteString(w, `{"resources":[{"name":"httproutes","kind":"HTTPRoute","namespaced":true}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/apis/aigateway.envoyproxy.io/v1alpha1":
			_, _ = io.WriteString(w, `{"resources":[{"name":"mcproutes","kind":"MCPRoute","namespaced":true}]}`)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/apis/apps/v1/namespaces/mcplex/deployments/"):
			_, _ = io.WriteString(w, `{"metadata":{"generation":2},"spec":{"replicas":1},"status":{"readyReplicas":1,"observedGeneration":2}}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(srv.Close)

	store := registry.NewMemoryStore()
	seedReadinessTemplates(t, store)
	live := deploy.NewLiveK8sClientConfigured(deploy.WithAPIServer(srv.URL, srv.Client(), "tok", "mcplex"))
	engine := deploy.NewEngineWithK8s(store, live, "test.local", "gateway")

	inst, err := engine.Deploy(context.Background(), models.PlaneMCPlex, "mcp-tpl", nil, "owner@test", "")
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	if inst.Status != models.StatusRunning {
		t.Fatalf("status = %q, want %q", inst.Status, models.StatusRunning)
	}
	if inst.Readiness == nil || inst.Readiness.State != models.ReadinessReady || inst.Readiness.CheckedAt == nil {
		t.Fatalf("readiness = %+v, want %q with CheckedAt", inst.Readiness, models.ReadinessReady)
	}
}

func TestFailedDeploySetsReadinessNotReady(t *testing.T) {
	t.Run("k8s apply error", func(t *testing.T) {
		store := registry.NewMemoryStore()
		seedReadinessTemplates(t, store)
		k8s := &noProberK8s{failAt: 2, failErr: errors.New("apply failed")}
		engine := deploy.NewEngineWithK8s(store, k8s, "test.local", "gateway")

		_, err := engine.Deploy(context.Background(), models.PlaneMCPlex, "mcp-tpl", nil, "owner@test", "")
		var failed *deploy.FailedDeploymentError
		if !errors.As(err, &failed) {
			t.Fatalf("want FailedDeploymentError, got %T %v", err, err)
		}
		stored, getErr := store.GetInstance(context.Background(), failed.InstanceID)
		if getErr != nil {
			t.Fatal(getErr)
		}
		if stored.Status != models.StatusFailed {
			t.Fatalf("status = %q, want %q", stored.Status, models.StatusFailed)
		}
		if stored.Readiness == nil || stored.Readiness.State != models.ReadinessNotReady || stored.Readiness.CheckedAt == nil {
			t.Fatalf("readiness = %+v, want %q with CheckedAt", stored.Readiness, models.ReadinessNotReady)
		}
	})

	t.Run("owner grant failure after apply", func(t *testing.T) {
		store := &failingScopesStore{MemoryStore: registry.NewMemoryStore(), failScopes: true}
		seedReadinessTemplates(t, store.MemoryStore)
		spy := &spyProberK8s{
			readiness: &models.InstanceReadiness{State: models.ReadinessReady},
		}
		engine := deploy.NewEngineWithK8s(store, spy, "test.local", "gateway")

		_, err := engine.Deploy(context.Background(), models.PlaneMCPlex, "mcp-tpl", nil, "owner@test", "")
		var failed *deploy.FailedDeploymentError
		if !errors.As(err, &failed) {
			t.Fatalf("want FailedDeploymentError, got %T %v", err, err)
		}
		stored, getErr := store.GetInstance(context.Background(), failed.InstanceID)
		if getErr != nil {
			t.Fatal(getErr)
		}
		if stored.Status != models.StatusFailed {
			t.Fatalf("status = %q, want %q", stored.Status, models.StatusFailed)
		}
		if stored.Readiness == nil || stored.Readiness.State != models.ReadinessNotReady || stored.Readiness.CheckedAt == nil {
			t.Fatalf("readiness = %+v, want %q with CheckedAt", stored.Readiness, models.ReadinessNotReady)
		}
	})
}

func TestUndeployClearsStaleReadiness(t *testing.T) {
	store := registry.NewMemoryStore()
	seedReadinessTemplates(t, store)
	k8s := &spyProberK8s{
		readiness: &models.InstanceReadiness{
			State:  models.ReadinessReady,
			Detail: "deployment mcp-tpl has 1/1 ready replicas",
		},
	}
	engine := deploy.NewEngineWithK8s(store, k8s, "test.local", "gateway")
	inst, err := engine.Deploy(context.Background(), models.PlaneMCPlex, "mcp-tpl", nil, "owner@test", "")
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	if inst.Readiness == nil || inst.Readiness.State != models.ReadinessReady {
		t.Fatalf("initial readiness = %+v, want %q", inst.Readiness, models.ReadinessReady)
	}
	if err := engine.Undeploy(context.Background(), inst.ID, "owner@test"); err != nil {
		t.Fatalf("Undeploy: %v", err)
	}
	stored, err := store.GetInstance(context.Background(), inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != models.StatusTerminated {
		t.Fatalf("status = %q, want %q", stored.Status, models.StatusTerminated)
	}
	if stored.Readiness == nil || stored.Readiness.State != models.ReadinessNotReady || stored.Readiness.CheckedAt == nil {
		t.Fatalf("terminated readiness = %+v, want %q with CheckedAt", stored.Readiness, models.ReadinessNotReady)
	}
}
