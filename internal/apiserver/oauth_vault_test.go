package apiserver

import (
	"testing"

	"github.com/vamsiramakrishnan/aiplex/internal/api"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestDelegatedOAuthPolicyRequiresSecretManager(t *testing.T) {
	t.Setenv("AIPLEX_DEV_MODE", "true")
	t.Setenv("HOST", "127.0.0.1")
	t.Setenv("AIPLEX_OAUTH_SESSION_LOCATION", "asia-south1")
	t.Setenv("AIPLEX_OAUTH_SESSION_KMS_KEY", "projects/keys-project/locations/asia-south1/keyRings/keys/cryptoKeys/session")
	cfg, err := config.Load(t.Context())
	if err != nil || cfg.OAuthSessionLocation != "asia-south1" || cfg.OAuthSessionKMSKey == "" {
		t.Fatalf("load OAuth session storage policy: %v", err)
	}
	for _, development := range []bool{true, false} {
		cfg.DevelopmentMode = development
		if broker, err := configureDelegatedOAuth(cfg, resources.NewMemoryStore(), nil, &api.ConnectedHandler{}); err == nil || broker != nil {
			t.Fatalf("configured storage policy allowed fallback without Secret Manager (dev=%t)", development)
		}
	}
}
