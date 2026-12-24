package api

import (
	"encoding/json"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/connections"
)

// Quota attempts, governance bindings and deployment plans are pinned to a
// digest of the operator's configuration. An upgrade that changed one for an
// unchanged connections file would orphan them, so these are the digests that
// version 2.2.0 computes for this file.
func TestConnectionsFileKeepsItsDigests(t *testing.T) {
	var cfg connections.Config
	if err := json.Unmarshal([]byte(`{
		"network": {
			"allowed_origins": ["https://models.example.com", "https://governance.example.com"],
			"allow_private_cidrs": ["10.0.0.0/8"],
			"timeout": 60000000000
		},
		"identities": [{
			"id": "workload", "tenant_id": "team", "type": "gcp-adc",
			"allowed_origins": ["https://models.example.com", "https://governance.example.com"]
		}],
		"token_cache": {"max_entries": 512, "refresh_lead": 30000000000},
		"governance_providers": [{
			"id": "registry", "tenant_id": "team", "type": "google-agent-registry",
			"endpoint": "https://governance.example.com", "identity_ref": "workload",
			"options": {"project": "example", "location": "global"}
		}],
		"deployment_providers": [{
			"config": {
				"id": "anvil", "executable": "/opt/anvil/anvil", "executable_sha256": "00", "expected_build_digest": "sha256:00",
				"bundles": [], "bindings": [], "timeout": 45000000000, "allow_execute": false
			},
			"readiness": [{
				"tenant_id": "team", "binding_id": "create", "identity_ref": "workload",
				"url": "https://governance.example.com/state", "target_ref": "network-1",
				"resource_field": "name", "ready_field": "state", "ready_value": "READY", "ttl": 60000000000
			}]
		}]
	}`), &cfg); err != nil {
		t.Fatal(err)
	}
	runtime, err := connections.New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg = runtime.Config
	quota := func(configuration any) string {
		digest, err := quotaDigest(configuration)
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}
	_, governance, err := runtime.GovernanceClient(cfg.GovernanceProviders[0])
	if err != nil {
		t.Fatal(err)
	}
	for name, digest := range map[string]struct{ got, want string }{
		"model surface":       {quota(quotaModelConfiguration{Network: cfg.Network}), "0282267c4593a0e9ff036697e096399ee9f7381608867aa733a57011030f4e10"},
		"tool connection":     {quota(quotaToolConfiguration{Network: cfg.Network}), "0384ee78ff249b69ba6c7da7a28e32b3299a02faf6cb5a9435de3cf2104c2f6e"},
		"agent connection":    {quota(quotaAgentConfiguration{Network: cfg.Network}), "e2832ba8ff74e32c69f9c9406fd4f6fd3e6367bd5859884935577e8de53f09d3"},
		"governance provider": {governance, "148d2b8468af39165e88a551a19f4ccfdef59e6113ade540b2ff081aaafe6110"},
		"deployment manifest": {deploymentDigest(cfg.DeploymentProviders), "9ae0fc36eed76aafd7f1fb969ebf8309bb967afa927c70219295440e5a0395cf"},
		"readiness contract":  {deploymentDigest(cfg.DeploymentProviders[0].Readiness[0]), "645def1238bc7ef2419e8d998cf5cd304b64803f1b3d78746d1a5673a495ed7c"},
	} {
		if digest.got != digest.want {
			t.Errorf("%s: %s, want %s", name, digest.got, digest.want)
		}
	}
}
