package envoylite

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	bootstrapv3 "github.com/envoyproxy/go-control-plane/envoy/config/bootstrap/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/access_loggers/stream/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/cors/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_authz/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/ext_proc/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/jwt_authn/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/router/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	_ "github.com/envoyproxy/go-control-plane/envoy/extensions/upstreams/http/v3"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/known/anypb"
	"gopkg.in/yaml.v3"
)

// configVariant is one distinct shape the generator can produce. The list is
// enumerated from the branches in Render: every mode, authorization mode,
// identity option, route restriction, browser policy, inspection response
// mode, egress identity source, upstream override and listener TLS option.
type configVariant struct {
	name string
	req  Request
}

const variantIAPAudience = "/projects/123/global/backendServices/456"

func configVariants() []configVariant {
	ingress := []configVariant{
		{"ingress-standalone-defaults", Request{}},
		{"ingress-standalone-authz-api", Request{AuthzMode: "aiplex-api"}},
		{"ingress-standalone-authz-none", Request{AuthzMode: "none"}},
		{"ingress-standalone-https-dns-upstreams", Request{AIPlexUpstream: "https://api.example.com", AuthzUpstream: "https://authz.example.com:8443"}},
		{"ingress-standalone-https-ip-upstreams", Request{AIPlexUpstream: "https://10.0.0.7:8443", AuthzMode: "aiplex-api"}},
		{"ingress-standalone-iap", Request{EnableIAP: true, IAPAudience: variantIAPAudience}},
		{"ingress-standalone-iap-authz-none", Request{AuthzMode: "none", EnableIAP: true, IAPAudience: variantIAPAudience}},
		{"ingress-standalone-access-point", Request{AccessPointID: "engineering"}},
		{"ingress-standalone-require-access-point", Request{RequireAccessPoint: true, AccessPointID: "engineering"}},
		{"ingress-standalone-require-any-access-point", Request{RequireAccessPoint: true, AuthzMode: "aiplex-api"}},
		{"ingress-standalone-egress-callout", Request{AllowEgressCallout: true}},
		{"ingress-standalone-require-ap-egress-callout", Request{RequireAccessPoint: true, AllowEgressCallout: true, AccessPointID: "engineering"}},
		{"ingress-standalone-browser-origins", Request{BrowserOrigins: []string{"https://antigravity.google", "http://localhost:3000"}, AllowEgressCallout: true}},
		{"ingress-standalone-browser-origins-iap-require-ap", Request{
			BrowserOrigins: []string{"https://console.example.com"}, EnableIAP: true, IAPAudience: variantIAPAudience,
			RequireAccessPoint: true, AccessPointID: "engineering", AllowEgressCallout: true,
		}},
		{"ingress-standalone-ext-proc-buffer", Request{
			AuthzMode: "aiplex-api", RequireAccessPoint: true, AccessPointID: "engineering",
			ExternalProcessing: &ExternalProcessing{Upstream: "https://inspector.example:8443"},
		}},
		{"ingress-standalone-ext-proc-passthrough-iap-browser", Request{
			AuthzMode: "aiplex-authz", RequireAccessPoint: true, EnableIAP: true, IAPAudience: variantIAPAudience,
			BrowserOrigins: []string{"https://console.example.com"},
			ExternalProcessing: &ExternalProcessing{
				Upstream: "http://127.0.0.1:9002", TimeoutMS: 1500, MaxBodyBytes: 1 << 20, ResponseMode: ResponseUninspected,
			},
		}},
		{"ingress-compose", Request{Mode: ModeDockerSidecar, EnableIAP: true, IAPAudience: variantIAPAudience, EnableOTLP: true, AccessPointID: "eng"}},
		{"ingress-compose-authz-api-require-ap", Request{Mode: ModeDockerSidecar, AuthzMode: "aiplex-api", RequireAccessPoint: true}},
		{"ingress-envoy-gateway-authz", Request{Name: "edge-gateway", Mode: ModeEnvoyGateway}},
		{"ingress-envoy-gateway-api", Request{Name: "edge-gateway", Mode: ModeEnvoyGateway, AuthzMode: "aiplex-api", ListenPort: 8443}},
	}
	egress := []configVariant{
		{"egress-standalone-defaults", Request{EgressProxy: &EgressProxy{ExtProcUpstream: "https://egress-extproc.internal:9443"}}},
		{"egress-standalone-identity-header", Request{EgressProxy: &EgressProxy{
			ExtProcUpstream: "http://127.0.0.1:9090", IdentityHeader: "X-Aiplex-Workload-Id",
			MetadataNamespaces: []string{"envoy.filters.http.ext_authz", "aiplex.custom"},
		}}},
		{"egress-standalone-overrides", Request{EgressProxy: &EgressProxy{
			ExtProcUpstream: "http://127.0.0.1:9090",
			UpstreamOverrides: map[string]string{
				"api.openai.com":     "http://127.0.0.1:18080",
				"sts.googleapis.com": "https://mock-sts.internal:8443",
				"api.anthropic.com":  "https://10.1.2.3:8443",
			},
		}}},
		{"egress-standalone-iap", Request{EnableIAP: true, IAPAudience: variantIAPAudience, EgressProxy: &EgressProxy{
			ExtProcUpstream: "https://egress-extproc.internal:9443", StreamIdleTimeoutSeconds: 900, MaxRequestBodyBytes: 4 << 20,
		}}},
		{"egress-standalone-trusted-identity", Request{EgressProxy: &EgressProxy{
			ExtProcUpstream: "https://processor.example:9443", ExtAuthzUpstream: "https://identity.example:8443",
			GovernedHosts: []string{"businessaicode.googleapis.com", "businessaicode.us-central1.rep.googleapis.com"},
		}}},
		{"egress-standalone-downstream-mtls", Request{EgressProxy: &EgressProxy{
			ExtProcUpstream: "https://processor.example:9443", DownstreamMTLS: true,
		}}},
		{"egress-compose-iap", Request{Mode: ModeDockerSidecar, EnableIAP: true, IAPAudience: variantIAPAudience, EnableOTLP: true, AccessPointID: "eng",
			EgressProxy: &EgressProxy{ExtProcUpstream: "http://127.0.0.1:9090", TimeoutMS: 2500}}},
	}
	return append(ingress, egress...)
}

// TestEveryVariantIsAValidTypedEnvoyBootstrap decodes each generated
// bootstrap with Envoy's generated protobuf schema. Unknown fields, unresolved
// Any types, protoc-gen-validate constraint violations (including inside
// typed Any configs, which Bootstrap.ValidateAll does not descend into) and
// deprecated fields all fail.
func TestEveryVariantIsAValidTypedEnvoyBootstrap(t *testing.T) {
	seen := map[string]bool{}
	for _, v := range configVariants() {
		t.Run(v.name, func(t *testing.T) {
			bundle, err := Render(v.req)
			if err != nil {
				t.Fatalf("render: %v", err)
			}
			if bundle.Artifacts[0].Path != "envoy.yaml" {
				t.Fatalf("first artifact = %s", bundle.Artifacts[0].Path)
			}
			content := bundle.Artifacts[0].Content
			if seen[content] {
				t.Fatal("variant renders the same bootstrap as another variant; it covers no new branch")
			}
			seen[content] = true
			mustDecodeTypedBootstrap(t, content)
		})
	}
}

func mustDecodeTypedBootstrap(t *testing.T, content string) *bootstrapv3.Bootstrap {
	t.Helper()
	bootstrap, err := decodeTypedBootstrap(content)
	if err != nil {
		t.Fatalf("%v\n%s", err, content)
	}
	return bootstrap
}

func decodeTypedBootstrap(content string) (*bootstrapv3.Bootstrap, error) {
	var tree any
	if err := yaml.Unmarshal([]byte(content), &tree); err != nil {
		return nil, fmt.Errorf("invalid YAML: %w", err)
	}
	raw, err := json.Marshal(tree)
	if err != nil {
		return nil, fmt.Errorf("YAML is not representable as JSON: %w", err)
	}
	bootstrap := &bootstrapv3.Bootstrap{}
	// DiscardUnknown stays false: an unknown or misspelled field fails here.
	if err := (protojson.UnmarshalOptions{}).Unmarshal(raw, bootstrap); err != nil {
		return nil, fmt.Errorf("invalid Envoy bootstrap: %w", err)
	}
	if err := checkTypedMessage(bootstrap.ProtoReflect(), "bootstrap"); err != nil {
		return nil, err
	}
	return bootstrap, nil
}

// checkTypedMessage runs protoc-gen-validate rules on m, refuses deprecated
// fields and enum values, and repeats both for every message nested in it,
// unpacking google.protobuf.Any values through the global type registry.
func checkTypedMessage(m protoreflect.Message, path string) error {
	if validator, ok := m.Interface().(interface{ ValidateAll() error }); ok {
		if err := validator.ValidateAll(); err != nil {
			return fmt.Errorf("%s (%s): %w", path, m.Descriptor().FullName(), err)
		}
	}
	var walkErr error
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		fieldPath := path + "." + string(fd.Name())
		if opts, ok := fd.Options().(*descriptorpb.FieldOptions); ok && opts.GetDeprecated() {
			walkErr = fmt.Errorf("%s uses deprecated field %s", fieldPath, fd.FullName())
			return false
		}
		check := func(item protoreflect.Value, itemPath string) error {
			switch fd.Kind() {
			case protoreflect.EnumKind:
				ev := fd.Enum().Values().ByNumber(item.Enum())
				if ev == nil {
					return fmt.Errorf("%s has unknown enum value %d", itemPath, item.Enum())
				}
				if opts, ok := ev.Options().(*descriptorpb.EnumValueOptions); ok && opts.GetDeprecated() {
					return fmt.Errorf("%s uses deprecated enum value %s", itemPath, ev.FullName())
				}
			case protoreflect.MessageKind, protoreflect.GroupKind:
				return checkNestedMessage(item.Message(), itemPath)
			}
			return nil
		}
		switch {
		case fd.IsList():
			list := v.List()
			for i := 0; i < list.Len() && walkErr == nil; i++ {
				walkErr = check(list.Get(i), fmt.Sprintf("%s[%d]", fieldPath, i))
			}
		case fd.IsMap():
			v.Map().Range(func(k protoreflect.MapKey, item protoreflect.Value) bool {
				if fd.MapValue().Kind() == protoreflect.MessageKind {
					walkErr = checkNestedMessage(item.Message(), fmt.Sprintf("%s[%s]", fieldPath, k.String()))
				}
				return walkErr == nil
			})
		default:
			walkErr = check(v, fieldPath)
		}
		return walkErr == nil
	})
	return walkErr
}

func checkNestedMessage(m protoreflect.Message, path string) error {
	if m.Descriptor().FullName() != "google.protobuf.Any" {
		return checkTypedMessage(m, path)
	}
	anyMsg, ok := m.Interface().(*anypb.Any)
	if !ok {
		return fmt.Errorf("%s: unexpected Any implementation %T", path, m.Interface())
	}
	inner, err := anyMsg.UnmarshalNew()
	if err != nil {
		return fmt.Errorf("%s: unresolved typed config %s: %w", path, anyMsg.GetTypeUrl(), err)
	}
	return checkTypedMessage(inner.ProtoReflect(), path+"<"+string(proto.MessageName(inner))+">")
}

func TestTypedValidationRejectsSchemaErrors(t *testing.T) {
	bundle, err := Render(Request{})
	if err != nil {
		t.Fatal(err)
	}
	valid := bundle.Artifacts[0].Content
	cases := map[string]string{
		"unknown field":         strings.Replace(valid, "stat_prefix:", "stat_prefixx:", 1),
		"unresolved typed Any":  strings.Replace(valid, "filters.http.router.v3.Router", "filters.http.router.v3.Nope", 1),
		"nested PGV constraint": strings.Replace(valid, "timeout: 2s", "timeout: -2s", 1),
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			if content == valid {
				t.Fatal("mutation did not apply; update the test")
			}
			if _, err := decodeTypedBootstrap(content); err == nil {
				t.Fatal("invalid bootstrap passed typed validation")
			}
		})
	}
}
