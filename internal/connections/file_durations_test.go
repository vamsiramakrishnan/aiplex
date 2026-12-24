package connections

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestFileDurationsOutsideTheNetworkObject(t *testing.T) {
	// The three durations in the order refresh_lead, config.timeout, ttl.
	decode := func(refreshLead, timeout, ttl string) (Config, error) {
		var cfg Config
		err := json.Unmarshal(fmt.Appendf(nil, `{
			"network": {"allowed_origins": ["https://example.com"]},
			"token_cache": {"max_entries": 7, "refresh_lead": %s},
			"deployment_providers": [{
				"config": {"id": "anvil", "max_output_bytes": 9, "timeout": %s},
				"environment_refs": ["REGION"],
				"readiness": [{"binding_id": "create", "ttl": %s}]
			}]
		}`, refreshLead, timeout, ttl), &cfg)
		return cfg, err
	}
	for name, values := range map[string][3]string{
		"text":        {`"30s"`, `"45s"`, `"1m"`},
		"nanoseconds": {`30000000000`, `45000000000`, `60000000000`},
	} {
		cfg, err := decode(values[0], values[1], values[2])
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if cfg.TokenCache != (TokenCacheConfig{MaxEntries: 7, RefreshLead: 30 * time.Second}) {
			t.Errorf("%s: token cache %+v", name, cfg.TokenCache)
		}
		p := cfg.DeploymentProviders[0]
		if p.Config.ID != "anvil" || p.Config.MaxOutputBytes != 9 || p.Config.Timeout != 45*time.Second || len(p.EnvironmentRefs) != 1 {
			t.Errorf("%s: provider %+v", name, p)
		}
		if len(p.Readiness) != 1 || p.Readiness[0] != (DeploymentReadiness{BindingID: "create", TTL: time.Minute}) {
			t.Errorf("%s: readiness %+v", name, p.Readiness)
		}
	}
	for key, values := range map[string][3]string{
		"token_cache.refresh_lead":            {`"30"`, `0`, `0`},
		"deployment_providers.config.timeout": {`0`, `true`, `0`},
		"deployment_providers.readiness.ttl":  {`0`, `0`, `1.5`},
	} {
		if _, err := decode(values[0], values[1], values[2]); err == nil || !strings.Contains(err.Error(), key+" is not a duration") {
			t.Errorf("%s: %v", key, err)
		}
	}
	// A type that decodes itself still refuses a misspelt key.
	for _, file := range []string{
		`{"token_cache": {"refresh_leed": "30s"}}`,
		`{"deployment_providers": [{"enviroment_refs": []}]}`,
		`{"deployment_providers": [{"config": {"time_out": "45s"}}]}`,
		`{"deployment_providers": [{"readiness": [{"tll": "1m"}]}]}`,
	} {
		if err := json.Unmarshal([]byte(file), new(Config)); err == nil || !strings.Contains(err.Error(), "unknown field") {
			t.Errorf("%s: %v", file, err)
		}
	}
}
