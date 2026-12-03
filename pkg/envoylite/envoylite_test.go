package envoylite

import (
	"strings"
	"testing"
)

func TestRenderModes(t *testing.T) {
	b, err := Render(Request{
		Name:           "edge-prod",
		Mode:           ModeDockerSidecar,
		AIPlexUpstream: "http://aiplex-api:8080",
		AuthzMode:      "aiplex-authz",
		AuthzUpstream:  "http://aiplex-authz:9191",
		EnableIAP:      true,
		IAPAudience:    "/projects/123/global/backendServices/456",
		EnableOTLP:     true,
		AccessPointID:  "eng",
	})
	if err != nil {
		t.Fatalf("render docker sidecar: %v", err)
	}
	if len(b.Artifacts) != 2 {
		t.Fatalf("expected 2 artifacts, got %d", len(b.Artifacts))
	}
	envoy := b.Artifacts[0].Content
	for _, want := range []string{
		"failure_mode_allow: false",
		"X-Accel-Buffering",
		"X-Goog-Iap-Jwt-Assertion",
		"/projects/123/global/backendServices/456",
		"x-jwt-sub",
		"timeout: 0s",
	} {
		if !strings.Contains(envoy, want) {
			t.Fatalf("envoy.yaml missing %q", want)
		}
	}

	gw, err := Render(Request{
		Name:           "edge-k8s",
		Mode:           ModeEnvoyGateway,
		AIPlexUpstream: "http://aiplex-api:8080",
		AuthzMode:      "aiplex-api",
	})
	if err != nil {
		t.Fatalf("render envoy gateway: %v", err)
	}
	if len(gw.Artifacts) != 2 || !strings.Contains(gw.Artifacts[1].Content, "/internal/envoy/authorize") {
		t.Fatalf("unexpected gateway artifact: %+v", gw.Artifacts)
	}

	if _, err := Render(Request{EnableIAP: true}); err == nil {
		t.Fatalf("expected error when enable_iap=true without iap_audience")
	}
}
