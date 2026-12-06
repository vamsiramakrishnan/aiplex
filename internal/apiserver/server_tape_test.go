package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
)

func TestProductionRunActionsWithoutTapeFailTruthfully(t *testing.T) {
	t.Setenv("TAPE_URL", "")
	s := newAuthzServer(t)
	ctx := context.Background()
	if err := s.store.PutRoleBinding(ctx, &models.RoleBinding{
		ID: "tape-operator", Group: "tape-operator", Role: models.RoleDeployer,
		Scopes: []string{"aiplex:tenant:" + authzHomeTenant, "aiplex:runs:*"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"redrive", "reconcile", "cancel", "signal", "compensate", "compact"} {
		t.Run(action, func(t *testing.T) {
			runID := "without-tape-" + action
			if err := s.store.UpsertExecutionRun(ctx, &models.ExecutionRun{
				RunID: runID, TenantID: authzHomeTenant, Status: models.ExecutionRunTerminal,
			}); err != nil {
				t.Fatal(err)
			}
			response := s.do(t, http.MethodPost, "/api/v1/runs/"+runID+"/"+action, "group.tape-operator",
				`{"reason":"test","gate_name":"approval"}`)
			if response.Code != http.StatusServiceUnavailable {
				t.Errorf("%s without Tape returned %d, want 503: %s", action, response.Code, response.Body.String())
			}
			var apiError models.APIError
			if err := json.Unmarshal(response.Body.Bytes(), &apiError); err != nil || apiError.Code != "TAPE_UNAVAILABLE" {
				t.Errorf("want structured TAPE_UNAVAILABLE, got %s: %v", response.Body.String(), err)
			}
			run, err := s.store.GetExecutionRun(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if run.Compacted || run.CompactedAt != nil || run.Status != models.ExecutionRunTerminal {
				t.Errorf("unavailable Tape action changed the run projection: %+v", run)
			}
			audit, err := s.store.ListOperatorAudit(ctx, runID, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(audit) != 1 || audit[0].Status != "failed" || audit[0].Action != action {
				t.Errorf("unavailable Tape action must record failure: %+v", audit)
			}
		})
	}
	if response := s.do(t, http.MethodGet, "/api/v1/runs/without-tape-cancel", "group.tape-operator", ""); response.Code != http.StatusOK {
		t.Fatalf("run reads without Tape must remain available: %d %s", response.Code, response.Body.String())
	}
}

// Development mode has no Tape either, and refuses the same way: an action is
// never reported as accepted when nothing was sent.
func TestDevelopmentRunActionsWithoutTapeAreRefused(t *testing.T) {
	t.Setenv("TAPE_URL", "")
	s := newAuthzServer(t, func(cfg *config.Config) {
		cfg.DevelopmentMode = true
		cfg.Host = "127.0.0.1"
	})
	ctx := context.Background()
	const runID = "development-without-tape"
	if err := s.store.UpsertExecutionRun(ctx, &models.ExecutionRun{
		RunID: runID, TenantID: authzHomeTenant, Status: models.ExecutionRunTerminal,
	}); err != nil {
		t.Fatal(err)
	}
	response := s.do(t, http.MethodPost, "/api/v1/runs/"+runID+"/cancel", "", `{"reason":"test"}`)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("development without Tape returned %d, want 503: %s", response.Code, response.Body.String())
	}
	var apiError models.APIError
	if err := json.Unmarshal(response.Body.Bytes(), &apiError); err != nil || apiError.Code != "TAPE_UNAVAILABLE" {
		t.Fatalf("want structured TAPE_UNAVAILABLE, got %s: %v", response.Body.String(), err)
	}
	audit, err := s.store.ListOperatorAudit(ctx, runID, 10)
	if err != nil || len(audit) != 1 || audit[0].Status != "failed" {
		t.Fatalf("development action audit: %+v %v", audit, err)
	}
}

func TestMissingTapeCapabilityAgreesWithRunsHealth(t *testing.T) {
	t.Setenv("TAPE_URL", "")
	for _, development := range []bool{false, true} {
		name, token := "production", "runs-operator"
		if development {
			name, token = "development", ""
		}
		t.Run(name, func(t *testing.T) {
			s := newAuthzServer(t, func(cfg *config.Config) {
				cfg.DevelopmentMode = development
				cfg.Host = "127.0.0.1"
			})
			response := s.do(t, http.MethodGet, "/api/v1/runs/_health", token, "")
			var health map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &health); err != nil || response.Code != http.StatusOK || health["operator_actions_available"] != false {
				t.Fatalf("runs health must report unavailable actions: %d %s (%v)", response.Code, response.Body, err)
			}
			response = s.do(t, http.MethodGet, "/api/v1/modules/capabilities", token, "")
			var capabilities modules.CapabilityList
			if err := json.Unmarshal(response.Body.Bytes(), &capabilities); err != nil || response.Code != http.StatusOK {
				t.Fatalf("capability discovery: %d %s (%v)", response.Code, response.Body, err)
			}
			for _, capability := range capabilities.Capabilities {
				if capability.ID == "tape.actions" {
					if capability.State != "unavailable" || capability.Ready || capability.Configured || capability.Simulated || capability.ReasonCode != "tape_not_configured" {
						t.Fatalf("missing Tape must not be reported as ready or simulated: %+v", capability)
					}
					return
				}
			}
			t.Fatal("Tape capability missing from discovery")
		})
	}
}

// acceptingTapeAdmin answers success for every action without sending
// anything. Tests inject it to reach an operator action's success path; the
// server itself never uses one.
type acceptingTapeAdmin struct{}

func (acceptingTapeAdmin) Redrive(context.Context, string) error                { return nil }
func (acceptingTapeAdmin) Reconcile(context.Context, string) error              { return nil }
func (acceptingTapeAdmin) Cancel(context.Context, string, string) error         { return nil }
func (acceptingTapeAdmin) Signal(context.Context, string, string, string) error { return nil }
func (acceptingTapeAdmin) Compensate(context.Context, string) error             { return nil }
func (acceptingTapeAdmin) CompactRun(context.Context, string) (api.TapeCompactResult, error) {
	return api.TapeCompactResult{}, nil
}
