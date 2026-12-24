package connections

import (
	"bytes"
	"encoding/json"

	"github.com/vamsiramakrishnan/aiplex/pkg/deployment"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
)

// These types decode themselves so that every duration of the connections file
// follows the one rule of endpointpolicy.FileDuration. Their encoding, which is
// part of stored digests, and the checks of their values stay as they are.

func (c *TokenCacheConfig) UnmarshalJSON(data []byte) error {
	type plain TokenCacheConfig
	type tokenCache struct {
		*plain
		RefreshLead json.RawMessage `json:"refresh_lead"`
	}
	file := tokenCache{plain: (*plain)(c)}
	if err := decodeStrict(data, &file); err != nil {
		return err
	}
	var err error
	c.RefreshLead, err = endpointpolicy.FileDuration("token_cache.refresh_lead", file.RefreshLead)
	return err
}

func (p *DeploymentProvider) UnmarshalJSON(data []byte) error {
	type plain DeploymentProvider
	type config struct {
		*deployment.Config
		Timeout json.RawMessage `json:"timeout"`
	}
	type deploymentProvider struct {
		*plain
		Config config `json:"config"`
	}
	file := deploymentProvider{plain: (*plain)(p), Config: config{Config: &p.Config}}
	if err := decodeStrict(data, &file); err != nil {
		return err
	}
	var err error
	p.Config.Timeout, err = endpointpolicy.FileDuration("deployment_providers.config.timeout", file.Config.Timeout)
	return err
}

func (r *DeploymentReadiness) UnmarshalJSON(data []byte) error {
	type plain DeploymentReadiness
	type readiness struct {
		*plain
		TTL json.RawMessage `json:"ttl"`
	}
	file := readiness{plain: (*plain)(r)}
	if err := decodeStrict(data, &file); err != nil {
		return err
	}
	var err error
	r.TTL, err = endpointpolicy.FileDuration("deployment_providers.readiness.ttl", file.TTL)
	return err
}

// The strict decoder of the whole file does not reach into a type that decodes
// itself, so each of them refuses unknown keys here.
func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
