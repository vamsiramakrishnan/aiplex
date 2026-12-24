package connections

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/vamsiramakrishnan/aiplex/pkg/toolauth"
)

type unreadableSecrets struct{ SecretReader }

func (unreadableSecrets) GetLatest(_ context.Context, id string) ([]byte, error) {
	return nil, fmt.Errorf("access secret %q: %w", id, status.Error(codes.PermissionDenied, "denied for resource 'projects/prod/secrets/"+id+"'"))
}

func TestUnreadableToolSecretNamesTheCause(t *testing.T) {
	_, err := ToolSecrets{Manager: unreadableSecrets{}}.Resolve(t.Context(), "acme", "google-client")
	if err == nil || !strings.Contains(err.Error(), "PermissionDenied") || strings.Contains(err.Error(), "projects/") {
		t.Fatal(err)
	}
	_, err = DevelopmentToolSecrets{}.Resolve(t.Context(), "acme", "google-client")
	if err == nil || !strings.Contains(err.Error(), "AIPLEX_TOOL_SECRET_GOOGLE_CLIENT") {
		t.Fatal(err)
	}
}

func TestSecretRegistrationPersistsRefreshGrantCapability(t *testing.T) {
	backend := &fakeSecrets{}
	store := SecretCredentials{Manager: backend}
	key := toolauth.CredentialKey{TenantID: "tenant", Issuer: "https://issuer.example", ProfileID: "profile"}
	if _, e := store.Put(context.Background(), key, toolauth.Credential{ClientID: "client", GrantTypes: []string{"authorization_code", "refresh_token"}}); e != nil {
		t.Fatal(e)
	}
	value, _, e := store.Get(context.Background(), key)
	if e != nil || len(value.GrantTypes) != 2 || value.GrantTypes[1] != "refresh_token" {
		t.Fatal(value, e)
	}
}
