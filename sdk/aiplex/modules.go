package aiplex

import (
	"context"
	"net/http"

	"github.com/vamsiramakrishnan/aiplex/pkg/modules"
)

// ModuleDescriptor is the versioned, language-neutral discovery contract.
type ModuleDescriptor = modules.Descriptor

// ListModules returns the server's enabled modules, including extensions this
// version of the SDK does not know. Discovery failure never implies enabled.
func (c *Client) ListModules(ctx context.Context) ([]ModuleDescriptor, error) {
	var out []ModuleDescriptor
	if err := c.do(ctx, http.MethodGet, "/api/v1/modules", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetModule finds an enabled module using discovery, without constructing a URL
// from an untrusted module name.
func (c *Client) GetModule(ctx context.Context, name string) (*ModuleDescriptor, error) {
	if name == "" {
		return nil, inputErr("module name is required")
	}
	all, err := c.ListModules(ctx)
	if err != nil {
		return nil, err
	}
	for _, descriptor := range all {
		if descriptor.Name == name {
			return &descriptor, nil
		}
	}
	return nil, &Error{Code: "MODULE_NOT_ENABLED", Message: "module is not enabled: " + name, StatusCode: http.StatusNotFound}
}

// CapabilityAvailability is explanatory readiness metadata, not authorization.
type CapabilityAvailability = modules.CapabilityAvailability

// CapabilityList contains availability for enabled and disabled capabilities.
type CapabilityList = modules.CapabilityList

// ListCapabilities reports independent enablement, configuration and readiness.
// Discovery errors and contradictory metadata never imply that an action works.
func (c *Client) ListCapabilities(ctx context.Context) (*CapabilityList, error) {
	var out CapabilityList
	if err := c.do(ctx, http.MethodGet, "/api/v1/modules/capabilities", nil, &out); err != nil {
		return nil, err
	}
	if out.Capabilities == nil {
		return nil, &Error{Code: "decode_error", Message: "capabilities must be an array"}
	}
	for _, capability := range out.Capabilities {
		normalized := capability.Normalize()
		if capability.ID == "" || capability.Module == "" || capability.State != normalized.State || capability.Ready != normalized.Ready || capability.Simulated != normalized.Simulated {
			return nil, &Error{Code: "decode_error", Message: "contradictory capability availability"}
		}
	}
	return &out, nil
}
