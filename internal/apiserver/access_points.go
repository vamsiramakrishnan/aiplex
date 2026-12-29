package apiserver

import (
	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/internal/registry"
)

// accessPointOptions binds access-point endpoints to operator configuration:
// the skill registry, the authorization server advertised in RFC 9728
// metadata (the verified token issuer, else the Hydra public URL) and the
// browser origins accepted on MCP endpoints, and the circuit breaker of the
// models with one backend.
func accessPointOptions(cfg *config.Config, skills registry.SkillsPlexStore) api.AccessPointOptions {
	options := api.AccessPointOptions{Skills: skills, AllowedOrigins: cfg.AllowedOrigins, UpstreamBreaker: api.UpstreamBreakerOptions{
		Failures: cfg.UpstreamBreakerFailures, Cooldown: cfg.UpstreamBreakerCooldown, MaxCooldown: cfg.UpstreamBreakerMaxCooldown,
	}}
	if agents, ok := skills.(registry.AgentStore); ok {
		options.Agents = agents
	}
	switch {
	case cfg.JWTIssuer != "":
		options.AuthorizationServers = []string{cfg.JWTIssuer}
	case cfg.HydraPublicURL != "":
		options.AuthorizationServers = []string{cfg.HydraPublicURL}
	}
	return options
}
