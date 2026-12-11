package apiserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
	"github.com/vamsiramakrishnan/aiplex/pkg/budgets"
)

func TestConfigFailClosedOnPartialBigQueryAndInvalidSurveyJSON(t *testing.T) {
	t.Run("partial_bigquery_rejected", func(t *testing.T) {
		t.Setenv("AIPLEX_BIGQUERY_PROJECT", "proj-1")
		t.Setenv("AIPLEX_BIGQUERY_DATASET", "")
		t.Setenv("AIPLEX_BIGQUERY_TABLE", "")
		if _, err := config.Load(context.Background()); err == nil {
			t.Fatal("expected config.Load to reject partial BigQuery configuration")
		}
	})

	t.Run("invalid_survey_json_rejected", func(t *testing.T) {
		t.Setenv("AIPLEX_TOPUP_SURVEY_QUESTIONS_JSON", `[{"unknown":true}]`)
		if _, err := config.Load(context.Background()); err == nil {
			t.Fatal("expected config.Load to reject invalid top-up survey JSON")
		}
	})

	t.Run("bootstrap_accepts_finops_viewer", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "bindings.json")
		if err := os.WriteFile(path, []byte(`{"role_bindings":[{"id":"finops-bind","group":"finops-team","role":"finops_viewer","provider":"p","pool_id":"pool"}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		st := registry.NewMemoryStore()
		if err := bootstrapRoleBindings(context.Background(), st, path); err != nil {
			t.Fatalf("bootstrapRoleBindings failed for finops_viewer: %v", err)
		}
	})
}

func TestServerSelfServiceTopUpBulkAndFinOpsViewerEndToEnd(t *testing.T) {
	s := newAuthzServer(t, func(cfg *config.Config) {
		cfg.DevelopmentMode = false
		cfg.PublicURL = "https://aiplex.example.com"
		cfg.TopUpApproverGroups = []string{"managers"}
	})
	if err := s.store.PutRoleBinding(context.Background(), &models.RoleBinding{
		ID:       "finops-viewers",
		Group:    "finops-team",
		Role:     models.RoleFinOpsViewer,
		Provider: authzIssuer,
		PoolID:   "people",
	}); err != nil {
		t.Fatal(err)
	}

	groupSrc := auth.MembershipSource(authzIssuer, "people")
	budgetBody := `{
		"id":"eng-pool",
		"display_name":"Eng 1P Pool",
		"partition":"per_principal",
		"limit":{"unit":"requests","amount":"10"},
		"window":{"kind":"calendar","unit":"day","time_zone":"UTC"},
		"members":{"groups":[{"source":"` + groupSrc + `","id":"everyone"}]}
	}`
	putReq := authzRequest(http.MethodPut, "/api/v1/budgets/eng-pool", string(callerAdmin), budgetBody)
	putReq.Header.Set("If-Match", `"0"`)
	putRec := httptest.NewRecorder()
	s.handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusCreated && putRec.Code != http.StatusOK {
		t.Fatalf("create budget failed: %d %s", putRec.Code, putRec.Body.String())
	}

	meReq := authzRequest(http.MethodGet, "/api/v1/me/budgets", string(callerNoRole), "")
	meRec := httptest.NewRecorder()
	s.handler.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/me/budgets failed: %d %s", meRec.Code, meRec.Body.String())
	}
	if !strings.Contains(meRec.Body.String(), `"eng-pool"`) {
		t.Fatalf("expected eng-pool in /me/budgets response: %s", meRec.Body.String())
	}

	topUpCreateReq := authzRequest(http.MethodPost, "/api/v1/me/top-up-requests", string(callerNoRole), `{
		"budget_id":"eng-pool",
		"requested_amount":"5",
		"justification":"Release branch surge testing"
	}`)
	topUpCreateRec := httptest.NewRecorder()
	s.handler.ServeHTTP(topUpCreateRec, topUpCreateReq)
	if topUpCreateRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/me/top-up-requests failed: %d %s", topUpCreateRec.Code, topUpCreateRec.Body.String())
	}
	var created budgets.TopUpRequest
	if err := json.Unmarshal(topUpCreateRec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	approveReq := authzRequest(http.MethodPost, "/api/v1/top-up-requests/"+created.ID+"/decide", "group.managers", `{
		"decision":"approve",
		"approved_amount":"5",
		"note":"Approved for release window"
	}`)
	approveRec := httptest.NewRecorder()
	s.handler.ServeHTTP(approveRec, approveReq)
	if approveRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/top-up-requests/{id}/decide failed: %d %s", approveRec.Code, approveRec.Body.String())
	}

	bulkReq := authzRequest(http.MethodPost, "/api/v1/budgets/eng-pool/adjustments:bulk", string(callerAdmin), `{
		"idempotency_key":"sync-001",
		"mode":"top_up",
		"unit":"requests",
		"items":[{"principal_id":"alice","amount":"3"}]
	}`)
	bulkRec := httptest.NewRecorder()
	s.handler.ServeHTTP(bulkRec, bulkReq)
	if bulkRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/budgets/eng-pool/adjustments:bulk failed: %d %s", bulkRec.Code, bulkRec.Body.String())
	}

	prodReq := authzRequest(http.MethodPost, "/api/v1/usage/productivity", string(callerNoRole), `{
		"model_id":"gemini-2.5-pro",
		"workflow_loop":"inner_loop",
		"tool_calls_accepted":4
	}`)
	prodRec := httptest.NewRecorder()
	s.handler.ServeHTTP(prodRec, prodReq)
	if prodRec.Code != http.StatusAccepted && prodRec.Code != http.StatusCreated && prodRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/usage/productivity failed: %d %s", prodRec.Code, prodRec.Body.String())
	}

	finOpsToken := "group.finops-team"
	exportReq := authzRequest(http.MethodGet, "/api/v1/usage/export?format=csv", finOpsToken, "")
	exportRec := httptest.NewRecorder()
	s.handler.ServeHTTP(exportRec, exportReq)
	if exportRec.Code != http.StatusOK {
		t.Fatalf("finops_viewer export failed: %d %s", exportRec.Code, exportRec.Body.String())
	}
	if strings.Contains(exportRec.Body.String(), "subject-no-role") {
		t.Fatalf("finops_viewer export leaked unmasked principal_id: %s", exportRec.Body.String())
	}

	oracleReq := authzRequest(http.MethodGet, "/api/v1/usage/export?format=csv&principal_id=subject-no-role", finOpsToken, "")
	oracleRec := httptest.NewRecorder()
	s.handler.ServeHTTP(oracleRec, oracleReq)
	if oracleRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 anti-oracle refusal for finops_viewer, got %d %s", oracleRec.Code, oracleRec.Body.String())
	}

	seatsReq := authzRequest(http.MethodGet, "/api/v1/usage/licensed-seats", finOpsToken, "")
	seatsRec := httptest.NewRecorder()
	s.handler.ServeHTTP(seatsRec, seatsReq)
	if seatsRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for finops_viewer on licensed-seats, got %d %s", seatsRec.Code, seatsRec.Body.String())
	}

	viewerExportReq := authzRequest(http.MethodGet, "/api/v1/usage/export?format=csv", string(callerViewer), "")
	viewerExportRec := httptest.NewRecorder()
	s.handler.ServeHTTP(viewerExportRec, viewerExportReq)
	if viewerExportRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for plain viewer on /usage/export, got %d %s", viewerExportRec.Code, viewerExportRec.Body.String())
	}
}

func TestServerBigQueryTeeSinkFlushesOnClose(t *testing.T) {
	var mu sync.Mutex
	var insertedBodies []string
	bqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read failed", http.StatusBadRequest)
			return
		}
		mu.Lock()
		insertedBodies = append(insertedBodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer bqSrv.Close()

	cfg, err := config.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cfg.DevelopmentMode = true
	cfg.BigQueryProject = "proj-test"
	cfg.BigQueryDataset = "ds_test"
	cfg.BigQueryTable = "usage_tbl"
	cfg.BigQueryEndpoint = bqSrv.URL
	cfg.BigQueryFlushInterval = 50 * time.Millisecond
	cfg.BigQueryBatchSize = 10

	srv, err := newServer(context.Background(), cfg, serverOptions{
		store: registry.NewMemoryStore(),
	})
	if err != nil {
		t.Fatalf("newServer failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/usage/productivity", strings.NewReader(`{
		"model_id":"gemini-2.5-flash-lite",
		"workflow_loop":"inner_loop",
		"tool_calls_accepted":2
	}`))
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted && rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		srv.close()
		t.Fatalf("productivity ingest failed: %d %s", rec.Code, rec.Body.String())
	}
	srv.close()

	mu.Lock()
	defer mu.Unlock()
	if len(insertedBodies) == 0 || !strings.Contains(strings.Join(insertedBodies, "\n"), `"gemini-2.5-flash-lite"`) {
		t.Fatalf("expected BigQuery sink flush on close to deliver productivity row, got %v", insertedBodies)
	}
}

func TestServerAllows16MiBBulkUploadsWhileKeepingControlLimit(t *testing.T) {
	s := newAuthzServer(t, func(cfg *config.Config) {
		cfg.DevelopmentMode = false
		cfg.PublicURL = "https://aiplex.example.com"
	})

	groupSrc := auth.MembershipSource(authzIssuer, "people")
	budgetBody := `{
		"id":"b1",
		"display_name":"Bulk Body Limit Budget",
		"partition":"per_principal",
		"limit":{"unit":"requests","amount":"10"},
		"window":{"kind":"calendar","unit":"day","time_zone":"UTC"},
		"members":{"groups":[{"source":"` + groupSrc + `","id":"everyone"}]}
	}`
	putReq := authzRequest(http.MethodPut, "/api/v1/budgets/b1", string(callerAdmin), budgetBody)
	putReq.Header.Set("If-Match", `"0"`)
	putRec := httptest.NewRecorder()
	s.handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusCreated && putRec.Code != http.StatusOK {
		t.Fatalf("create budget b1 failed: %d %s", putRec.Code, putRec.Body.String())
	}

	const count = 18000
	const pad = "0123456789abcdef0123456789abcdef0123456789abcdef"

	var adjBuf strings.Builder
	adjBuf.WriteString(`{"idempotency_key":"bulk-over-1m","mode":"top_up","unit":"requests","dry_run":true,"items":[`)
	for i := range count {
		if i > 0 {
			adjBuf.WriteByte(',')
		}
		adjBuf.WriteString(`{"principal_id":"user-`)
		adjBuf.WriteString(strconv.Itoa(i))
		adjBuf.WriteString(`-`)
		adjBuf.WriteString(pad)
		adjBuf.WriteString(`@example.com","amount":"2"}`)
	}
	adjBuf.WriteString(`]}`)
	if adjBuf.Len() <= 1500000 {
		t.Fatalf("expected bulk adjustment body > 1.5MB, got %d", adjBuf.Len())
	}

	adjReq := authzRequest(http.MethodPost, "/api/v1/budgets/b1/adjustments:bulk", string(callerAdmin), adjBuf.String())
	adjRec := httptest.NewRecorder()
	s.handler.ServeHTTP(adjRec, adjReq)
	if adjRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/budgets/b1/adjustments:bulk (>1.5MB) = %d %s", adjRec.Code, adjRec.Body.String())
	}

	var seatBuf strings.Builder
	seatBuf.WriteString(`{"seats":[`)
	for i := range count {
		if i > 0 {
			seatBuf.WriteByte(',')
		}
		seatBuf.WriteString(`{"principal_id":"seat-`)
		seatBuf.WriteString(strconv.Itoa(i))
		seatBuf.WriteString(`-`)
		seatBuf.WriteString(pad)
		seatBuf.WriteString(`@example.com","active":true}`)
	}
	seatBuf.WriteString(`]}`)
	if seatBuf.Len() <= 1500000 {
		t.Fatalf("expected licensed-seats body > 1.5MB, got %d", seatBuf.Len())
	}

	seatsReq := authzRequest(http.MethodPut, "/api/v1/usage/licensed-seats", string(callerAdmin), seatBuf.String())
	seatsRec := httptest.NewRecorder()
	s.handler.ServeHTTP(seatsRec, seatsReq)
	if seatsRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/usage/licensed-seats (>1.5MB) = %d %s", seatsRec.Code, seatsRec.Body.String())
	}

	oversizedControl := `{"id":"oversized-ap","display_name":"` + strings.Repeat("a", 1500000) + `"}`
	apCtrlReq := authzRequest(http.MethodPut, "/api/v1/access-points/oversized-ap", string(callerAdmin), oversizedControl)
	apCtrlReq.Header.Set("If-Match", `"0"`)
	apCtrlRec := httptest.NewRecorder()
	s.handler.ServeHTTP(apCtrlRec, apCtrlReq)
	if apCtrlRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 on oversized /api/v1/access-points/oversized-ap PUT, got %d %s", apCtrlRec.Code, apCtrlRec.Body.String())
	}

	seatOversized := `{"principal_id":"seat-1","display_name":"` + strings.Repeat("a", 1500000) + `","active":true}`
	seatCtrlReq := authzRequest(http.MethodPut, "/api/v1/usage/licensed-seats/seat-1", string(callerAdmin), seatOversized)
	seatCtrlReq.Header.Set("If-Match", `"0"`)
	seatCtrlRec := httptest.NewRecorder()
	s.handler.ServeHTTP(seatCtrlRec, seatCtrlReq)
	if seatCtrlRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 on oversized /api/v1/usage/licensed-seats/seat-1 PUT, got %d %s", seatCtrlRec.Code, seatCtrlRec.Body.String())
	}
}
