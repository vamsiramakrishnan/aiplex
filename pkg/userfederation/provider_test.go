package userfederation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
)

func TestDuplicateIssuerAudienceRejected(t *testing.T) {
	ctx := context.Background()
	s := NewStore(resources.NewMemoryStore())
	if _, err := s.Put(ctx, "tenant-a", entraProvider(t, "corp", "claim"), 0); err != nil {
		t.Fatal(err)
	}
	// Same issuer+audience under a different ID and a different group source.
	_, err := s.Put(ctx, "tenant-a", entraProvider(t, "corp-copy", "membership-authority"), 0)
	var dup *DuplicateSourceError
	if !errors.As(err, &dup) || dup.ProviderID != "corp" || !errors.Is(err, ErrDuplicateSource) {
		t.Fatalf("duplicate = %v", err)
	}
	if _, err := s.Get(ctx, "tenant-a", "corp-copy"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rejected provider persisted: %v", err)
	}
	// Different audience on the same issuer is allowed.
	other, _ := NewProvider("corp-b", ProviderRequest{Preset: PresetEntraID, Inputs: map[string]string{"tenant_id": testTenant, "audience": "b", "groups_from": "claim"}})
	if _, err := s.Put(ctx, "tenant-a", other, 0); err != nil {
		t.Fatal(err)
	}
	// Re-putting the same provider (replace) is not a duplicate.
	cur, _ := s.Get(ctx, "tenant-a", "corp")
	cur.DisplayName = "Corporate"
	if _, err := s.Put(ctx, "tenant-a", cur, cur.Revision); err != nil {
		t.Fatal(err)
	}
	// Moving a provider onto another's issuer+audience is rejected and keeps the old source reserved.
	moved := other
	moved.Audience = testAudience
	cur, _ = s.Get(ctx, "tenant-a", "corp-b")
	if _, err := s.Put(ctx, "tenant-a", moved, cur.Revision); !errors.As(err, &dup) {
		t.Fatalf("move onto taken source = %v", err)
	}
	// Deleting releases the source.
	cur, _ = s.Get(ctx, "tenant-a", "corp")
	if err := s.Delete(ctx, "tenant-a", "corp", cur.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, "tenant-a", entraProvider(t, "corp-copy", "claim"), 0); err != nil {
		t.Fatalf("source not released: %v", err)
	}
}

func TestTenantIsolationAndRevisions(t *testing.T) {
	ctx := context.Background()
	s := NewStore(resources.NewMemoryStore())
	p := entraProvider(t, "corp", "claim")
	if _, err := s.Put(ctx, "tenant-a", p, 0); err != nil {
		t.Fatal(err)
	}
	// The same issuer+audience in another tenant is independent.
	if _, err := s.Put(ctx, "tenant-b", p, 0); err != nil {
		t.Fatalf("tenant-b: %v", err)
	}
	if _, err := s.Get(ctx, "tenant-c", "corp"); !errors.Is(err, ErrNotFound) {
		t.Fatal("tenant-c sees providers")
	}
	if list, _ := s.List(ctx, "tenant-c"); len(list) != 0 {
		t.Fatal("tenant-c lists providers")
	}
	if list, _ := s.Tenant("tenant-c").ByIssuer(ctx, p.Issuer); len(list) != 0 {
		t.Fatal("tenant-c finds providers by issuer")
	}
	if list, _ := s.Tenant("tenant-a").ByIssuer(ctx, p.Issuer); len(list) != 1 {
		t.Fatalf("tenant-a by issuer = %d", len(list))
	}
	// Create over existing and stale-revision writes conflict.
	if _, err := s.Put(ctx, "tenant-a", p, 0); err == nil {
		t.Fatal("create over existing accepted")
	}
	cur, _ := s.Get(ctx, "tenant-a", "corp")
	if _, err := s.Put(ctx, "tenant-a", cur, cur.Revision+7); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale revision = %v", err)
	}
	if err := s.Delete(ctx, "tenant-a", "corp", cur.Revision+7); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale delete = %v", err)
	}
	// Deleting in one tenant leaves the other.
	if err := s.Delete(ctx, "tenant-a", "corp", cur.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, "tenant-b", "corp"); err != nil {
		t.Fatal("tenant-b provider deleted with tenant-a's")
	}
}

func TestProviderPoolIDAndLoginConfig(t *testing.T) {
	// Empty PoolID preserves zero value and omits pool_id in JSON.
	plain, err := NewProvider("plain-ws", ProviderRequest{
		Preset: PresetGoogleWorkspace,
		Inputs: map[string]string{"hosted_domain": "example.com", "audience": "gclient", "groups_from": "membership-authority"},
	})
	if err != nil || plain.PoolID != "" || plain.Login != nil {
		t.Fatalf("plain provider = %+v %v", plain, err)
	}
	rawPlain, _ := json.Marshal(plain)
	if strings.Contains(string(rawPlain), `"pool_id"`) || strings.Contains(string(rawPlain), `"login"`) {
		t.Fatalf("empty pool_id/login serialized: %s", rawPlain)
	}

	// Valid PoolID and Google Workspace LoginConfig auto-normalization.
	wsReq := ProviderRequest{
		Preset: PresetGoogleWorkspace,
		Inputs: map[string]string{"hosted_domain": "example.com", "audience": "123.apps.googleusercontent.com", "groups_from": "membership-authority"},
		PoolID: "user-federation/corp_pool:prod-1",
		Login:  &LoginConfig{Enabled: true, PKCERequired: true},
	}
	ws, err := NewProvider("google-ws", wsReq)
	if err != nil {
		t.Fatalf("NewProvider google-ws: %v", err)
	}
	if ws.PoolID != "user-federation/corp_pool:prod-1" || ws.Login == nil {
		t.Fatalf("ws = %+v", ws)
	}
	if ws.Login.AuthorizationEndpoint != GoogleWorkspaceAuthorizationEndpoint ||
		ws.Login.TokenEndpoint != GoogleWorkspaceTokenEndpoint ||
		ws.Login.ClientID != "123.apps.googleusercontent.com" ||
		ws.Login.TokenUse != "id_token" ||
		!ws.Login.PKCERequired ||
		strings.Join(ws.Login.Scopes, ",") != "openid,email,profile" {
		t.Fatalf("normalized google login = %+v", ws.Login)
	}

	// Helper GoogleWorkspaceDefaultLogin produces identical defaults.
	defLogin := GoogleWorkspaceDefaultLogin("123.apps.googleusercontent.com")
	if defLogin.AuthorizationEndpoint != GoogleWorkspaceAuthorizationEndpoint ||
		defLogin.TokenEndpoint != GoogleWorkspaceTokenEndpoint ||
		defLogin.ClientID != "123.apps.googleusercontent.com" ||
		defLogin.TokenUse != "id_token" ||
		!defLogin.PKCERequired ||
		!defLogin.Enabled {
		t.Fatalf("GoogleWorkspaceDefaultLogin = %+v", defLogin)
	}

	// Store round-trip preserves PoolID and Login.
	store := NewStore(resources.NewMemoryStore())
	saved, err := store.Put(context.Background(), "tenant-a", ws, 0)
	if err != nil || saved.PoolID != ws.PoolID || saved.Login == nil || saved.Login.AuthorizationEndpoint != GoogleWorkspaceAuthorizationEndpoint {
		t.Fatalf("store round-trip = %+v %v", saved, err)
	}

	// Invalid PoolID values rejected.
	for _, badPool := range []string{
		"..",
		"a..b",
		"/leading-slash",
		"-leading-dash",
		"has space",
		"wild*card",
		strings.Repeat("a", 129),
	} {
		req := entraReq()
		req.PoolID = badPool
		if _, err := NewProvider("bad-pool", req); err == nil {
			t.Fatalf("bad pool_id %q accepted", badPool)
		}
	}

	// Valid non-Google LoginConfig (access_token + device endpoint).
	okLogin := entraReq()
	okLogin.Login = &LoginConfig{
		Enabled:                     true,
		AuthorizationEndpoint:       "https://login.microsoftonline.com/" + testTID + "/oauth2/v2.0/authorize",
		TokenEndpoint:               "https://login.microsoftonline.com/" + testTID + "/oauth2/v2.0/token",
		DeviceAuthorizationEndpoint: "https://login.microsoftonline.com/" + testTID + "/oauth2/v2.0/devicecode",
		ClientID:                    "api://aiplex",
		Scopes:                      []string{"openid", "profile"},
		TokenUse:                    "access_token",
		PKCERequired:                true,
	}
	if p, err := NewProvider("entra-login", okLogin); err != nil || p.Login.TokenUse != "access_token" {
		t.Fatalf("valid entra login rejected: %+v %v", p.Login, err)
	}

	// Invalid LoginConfig cases fail closed.
	badLogins := map[string]*LoginConfig{
		"http auth endpoint": {
			Enabled: true, AuthorizationEndpoint: "http://127.0.0.1:8080/auth", TokenEndpoint: "https://idp.example/token",
			ClientID: "c", Scopes: []string{"openid"}, TokenUse: "id_token", PKCERequired: true,
		},
		"http token endpoint": {
			Enabled: true, AuthorizationEndpoint: "https://idp.example/auth", TokenEndpoint: "http://idp.example/token",
			ClientID: "c", Scopes: []string{"openid"}, TokenUse: "id_token", PKCERequired: true,
		},
		"http device endpoint": {
			Enabled: true, AuthorizationEndpoint: "https://idp.example/auth", TokenEndpoint: "https://idp.example/token",
			DeviceAuthorizationEndpoint: "http://idp.example/device", ClientID: "c", Scopes: []string{"openid"}, PKCERequired: true,
		},
		"wildcard endpoint": {
			Enabled: true, AuthorizationEndpoint: "https://*.idp.example/auth", TokenEndpoint: "https://idp.example/token",
			ClientID: "c", Scopes: []string{"openid"}, PKCERequired: true,
		},
		"bad token_use": {
			Enabled: true, AuthorizationEndpoint: "https://idp.example/auth", TokenEndpoint: "https://idp.example/token",
			ClientID: "c", Scopes: []string{"openid"}, TokenUse: "refresh_token", PKCERequired: true,
		},
		"empty scopes": {
			Enabled: true, AuthorizationEndpoint: "https://idp.example/auth", TokenEndpoint: "https://idp.example/token",
			ClientID: "c", Scopes: []string{}, PKCERequired: true,
		},
		"dirty scope": {
			Enabled: true, AuthorizationEndpoint: "https://idp.example/auth", TokenEndpoint: "https://idp.example/token",
			ClientID: "c", Scopes: []string{"openid email"}, PKCERequired: true,
		},
		"duplicate scope": {
			Enabled: true, AuthorizationEndpoint: "https://idp.example/auth", TokenEndpoint: "https://idp.example/token",
			ClientID: "c", Scopes: []string{"openid", "openid"}, PKCERequired: true,
		},
		"missing client_id": {
			Enabled: true, AuthorizationEndpoint: "https://idp.example/auth", TokenEndpoint: "https://idp.example/token",
			Scopes: []string{"openid"}, PKCERequired: true,
		},
	}
	for name, lc := range badLogins {
		req := entraReq()
		req.Login = lc
		if _, err := NewProvider("bad-login", req); err == nil {
			t.Fatalf("%s: bad login config accepted", name)
		}
	}
}
