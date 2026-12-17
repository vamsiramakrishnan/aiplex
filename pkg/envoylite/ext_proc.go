package envoylite

import (
	"fmt"
	"net"
)

const (
	ResponseBuffer      = "buffer"
	ResponseUninspected = "passthrough_uninspected"
)

// ExternalProcessing configures the standard Envoy gRPC ext_proc protocol.
// The service is deployed separately and is responsible for understanding the
// model/tool wire format and refusing unsupported or incomplete inspection.
// All requests are fully buffered; there is deliberately no fail-open, partial
// body, observation-only, or processor-controlled mode override option.
type ExternalProcessing struct {
	Upstream     string `json:"upstream"`
	TimeoutMS    int    `json:"timeout_ms,omitempty"`
	MaxBodyBytes int    `json:"max_body_bytes,omitempty"`
	// ResponseMode is buffer (default) or passthrough_uninspected.
	ResponseMode string `json:"response_mode,omitempty"`
}

func (c ExternalProcessing) normalized(req Request) (ExternalProcessing, error) {
	if req.Mode == ModeEnvoyGateway {
		return c, fmt.Errorf("external_processing needs standalone or docker-compose mode; an Envoy Gateway extension policy must be configured separately")
	}
	if !req.RequireAccessPoint {
		return c, fmt.Errorf("external_processing requires require_access_point so operator APIs and unrelated payloads are not sent to the inspector")
	}
	if req.AuthzMode == "none" {
		return c, fmt.Errorf("external_processing requires ext_authz before paid or sensitive content inspection")
	}
	host, _, tls, err := parseHostPort(c.Upstream)
	if err != nil {
		return c, fmt.Errorf("invalid external_processing.upstream: %w", err)
	}
	if !tls && host != "localhost" && !net.ParseIP(host).IsLoopback() {
		return c, fmt.Errorf("external_processing.upstream requires HTTPS except on loopback")
	}
	if c.TimeoutMS == 0 {
		c.TimeoutMS = 2000
	}
	if c.TimeoutMS < 1 || c.TimeoutMS > 30000 {
		return c, fmt.Errorf("external_processing.timeout_ms must be 1..30000")
	}
	if c.MaxBodyBytes == 0 {
		c.MaxBodyBytes = 8 << 20
	}
	if c.MaxBodyBytes < 1024 || c.MaxBodyBytes > 64<<20 {
		return c, fmt.Errorf("external_processing.max_body_bytes must be 1024..67108864")
	}
	if c.ResponseMode == "" {
		c.ResponseMode = ResponseBuffer
	}
	if c.ResponseMode != ResponseBuffer && c.ResponseMode != ResponseUninspected {
		return c, fmt.Errorf("external_processing.response_mode must be buffer or passthrough_uninspected")
	}
	return c, nil
}
