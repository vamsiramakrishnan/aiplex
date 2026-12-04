package sqlstore

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

func assertConfigurationContract(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	for _, tc := range []struct {
		kind, id string
		value    any
	}{
		{registry.ConfigAgent, "contract-agent", models.Agent{ClientID: "contract-agent", ClientSecret: "write-only"}},
		{registry.ConfigRoute, "contract-route", models.LLMRouteConfig{ModelID: "contract-route"}},
		{registry.ConfigProvider, "contract-provider", models.ProviderConfig{Provider: "contract-provider"}},
		{registry.ConfigRoleBinding, "contract-binding", models.RoleBinding{ID: "contract-binding"}},
	} {
		raw, _ := json.Marshal(tc.value)
		before, err := s.ConfigurationGeneration(ctx)
		if err != nil {
			t.Fatal(err)
		}
		first, err := s.PutConfiguration(ctx, registry.ConfigurationRecord{Kind: tc.kind, ID: tc.id, Spec: raw}, 0, before)
		if err != nil || first.Revision != 1 {
			t.Fatal(first, err)
		}
		if tc.kind == registry.ConfigAgent {
			var agent models.Agent
			json.Unmarshal(first.Spec, &agent)
			if agent.ClientSecret != "" || agent.Revision != 1 || agent.ResourceVersion != 1 {
				t.Fatalf("agent normalization drift: %+v", agent)
			}
		}
		if _, err = s.PutConfiguration(ctx, first, first.Revision, before); !errors.Is(err, registry.ErrConfigurationConflict) {
			t.Fatal("stale global generation accepted", err)
		}
		if _, err = s.PutConfiguration(ctx, first, 0, -1); !errors.Is(err, registry.ErrConfigurationConflict) {
			t.Fatal("create replaced live object", err)
		}
		if err = s.DeleteConfiguration(ctx, tc.kind, tc.id, first.Revision, -1); err != nil {
			t.Fatal(err)
		}
		recreated, err := s.PutConfiguration(ctx, first, 0, -1)
		if err != nil || recreated.Revision <= first.Revision {
			t.Fatal(recreated, err)
		}
		if _, err = s.PutConfiguration(ctx, first, first.Revision, -1); !errors.Is(err, registry.ErrConfigurationConflict) {
			t.Fatal("stale incarnation accepted", err)
		}
		if _, err = s.PutConfiguration(ctx, first, -1, -1); err == nil {
			t.Fatal("public API accepted unconditional revision")
		}
		if _, err = s.PutConfiguration(ctx, first, recreated.Revision, -2); err == nil {
			t.Fatal("invalid generation accepted")
		}
		wrong := first
		wrong.ID = "wrong-id"
		if _, err = s.PutConfiguration(ctx, wrong, 0, -1); err == nil {
			t.Fatal("payload identity mismatch accepted")
		}
	}
}

func TestSQLiteConfigurationContract(t *testing.T) { assertConfigurationContract(t, contractStore(t)) }

func TestSQLiteConfigurationOverflowAndLegacyCreateOnly(t *testing.T) {
	s := contractStore(t)
	ctx := context.Background()
	raw := `{"provider":"legacy"}`
	if _, err := s.db.Exec(`INSERT INTO legacy_entities(kind,id,group_key,payload_json,updated_at_ns) VALUES ('provider_config','legacy','',?,0)`, raw); err != nil {
		t.Fatal(err)
	}
	legacy, err := s.GetConfiguration(ctx, registry.ConfigProvider, "legacy")
	if err != nil || legacy.Revision != 1 {
		t.Fatal(legacy, err)
	}
	if _, err = s.PutConfiguration(ctx, legacy, 0, -1); !errors.Is(err, registry.ErrConfigurationConflict) {
		t.Fatal("create overwrote unversioned live object", err)
	}
	if _, err = s.PutConfiguration(ctx, legacy, 1, -1); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE configuration_head SET generation=?`, int64(math.MaxInt64)); err != nil {
		t.Fatal(err)
	}
	if err = s.ModifyUserScopes(ctx, "principal", func([]string) ([]string, error) { return []string{"scope"}, nil }); !errors.Is(err, registry.ErrConfigurationConflict) {
		t.Fatal("overflow mutation accepted", err)
	}
	if _, err = s.GetUserScopes(ctx, "principal"); err != nil && !errors.Is(err, registry.ErrNotFound) {
		t.Fatal(err)
	}
}
