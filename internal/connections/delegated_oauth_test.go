package connections

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/secrets"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/identityplex"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type testOAuthSecretResolver map[string]string

func (s testOAuthSecretResolver) Resolve(_ context.Context, tenant, ref string) (string, error) {
	v, ok := s[tenant+"/"+ref]
	if !ok {
		return "", errors.New("secret not found")
	}
	return v, nil
}

type versionedFakeSecretStore struct {
	mu           sync.Mutex
	versions     map[string][]secretRecordVersion
	destroyed    map[string]bool
	getErr       error
	putErr       error
	destroyErr   error
	destroyCalls int
}

type secretRecordVersion struct {
	name    string
	data    []byte
	created time.Time
}

func newVersionedFakeSecretStore() *versionedFakeSecretStore {
	return &versionedFakeSecretStore{
		versions:  make(map[string][]secretRecordVersion),
		destroyed: make(map[string]bool),
	}
}

func (s *versionedFakeSecretStore) GetLatestVersion(_ context.Context, secretID string) ([]byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getErr != nil {
		return nil, "", s.getErr
	}
	// Like Secret Manager, "latest" is the newest version even when it is
	// destroyed.
	list := s.versions[secretID]
	if len(list) == 0 {
		return nil, "", status.Error(codes.NotFound, "not found")
	}
	v := list[len(list)-1]
	if s.destroyed[v.name] {
		return nil, "", status.Error(codes.FailedPrecondition, "destroyed")
	}
	return append([]byte(nil), v.data...), v.name, nil
}

func (s *versionedFakeSecretStore) GetVersion(_ context.Context, name string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getErr != nil {
		return nil, s.getErr
	}
	for _, v := range s.versions[secrets.SecretIDOf(name)] {
		if v.name == name && !s.destroyed[name] {
			return append([]byte(nil), v.data...), nil
		}
	}
	return nil, status.Error(codes.FailedPrecondition, "destroyed")
}

func (s *versionedFakeSecretStore) DescribeVersion(_ context.Context, secretID, name string) (secrets.StoredVersion, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.versions[secretID]
	if len(list) == 0 {
		return secrets.StoredVersion{}, status.Error(codes.NotFound, "not found")
	}
	if name == "" {
		name = list[len(list)-1].name
	}
	out := secrets.StoredVersion{Name: name, Retired: s.destroyed[name]}
	for _, v := range list {
		if v.name == name {
			out.Created = v.created
		}
	}
	return out, nil
}

func (s *versionedFakeSecretStore) AppendVersion(ctx context.Context, secretID string, data []byte) (secrets.StoredVersion, error) {
	name, err := s.PutVersion(ctx, secretID, data)
	return secrets.StoredVersion{Name: name}, err
}

func (*versionedFakeSecretStore) RequiredStorage() string { return "" }

func (*versionedFakeSecretStore) OwnsVersion(name string) bool {
	return strings.HasPrefix(name, "projects/test-proj/") && secrets.SecretIDOf(name) != ""
}

func (s *versionedFakeSecretStore) PutVersion(_ context.Context, secretID string, data []byte) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.putErr != nil {
		return "", s.putErr
	}
	n := len(s.versions[secretID]) + 1
	verName := fmt.Sprintf("projects/test-proj/secrets/%s/versions/%d", secretID, n)
	s.versions[secretID] = append(s.versions[secretID], secretRecordVersion{
		name:    verName,
		data:    append([]byte(nil), data...),
		created: new(SecretManagerSessionStore).now(),
	})
	return verName, nil
}

func (s *versionedFakeSecretStore) DestroyVersion(_ context.Context, versionName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.destroyCalls++
	if s.destroyErr != nil {
		return s.destroyErr
	}
	s.destroyed[versionName] = true
	return nil
}

func TestIdentityValidateDelegatedOAuth(t *testing.T) {
	valid := Identity{
		ID:              "user-oauth",
		TenantID:        "tenant-a",
		Type:            "delegated-oauth",
		OAuthProfileRef: "google-workspace.prod_1",
		AllowedOrigins:  []string{"https://www.googleapis.com"},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid delegated-oauth identity rejected: %v", err)
	}
	raw, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"oauth_profile_ref":"google-workspace.prod_1"`) {
		t.Fatalf("json missing oauth_profile_ref tag: %s", raw)
	}
	var decoded Identity
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.OAuthProfileRef != valid.OAuthProfileRef {
		t.Fatalf("json round-trip failed: %+v err=%v", decoded, err)
	}

	invalidCases := []struct {
		name string
		id   Identity
	}{
		{
			name: "missing oauth_profile_ref",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth"},
		},
		{
			name: "missing id",
			id:   Identity{TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "google-ws"},
		},
		{
			name: "missing tenant",
			id:   Identity{ID: "i1", Type: "delegated-oauth", OAuthProfileRef: "google-ws"},
		},
		{
			name: "uppercase oauth_profile_ref",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "Google-WS"},
		},
		{
			name: "path traversal oauth_profile_ref",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "../other"},
		},
		{
			name: "double dot oauth_profile_ref",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "a..b"},
		},
		{
			name: "slash oauth_profile_ref",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "tenant/prof"},
		},
		{
			name: "space oauth_profile_ref",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "google ws"},
		},
		{
			name: "control char oauth_profile_ref",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "google\nws"},
		},
		{
			name: "overlong oauth_profile_ref",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: strings.Repeat("a", 129)},
		},
		{
			name: "oauth_profile_ref on bearer-env",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "bearer-env", TokenEnv: "TOK", OAuthProfileRef: "google-ws"},
		},
		{
			name: "delegated-oauth with token_env",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "google-ws", TokenEnv: "TOK"},
		},
		{
			name: "delegated-oauth with service_account_email",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "google-ws", ServiceAccountEmail: "sa@proj.iam.gserviceaccount.com"},
		},
		{
			name: "delegated-oauth with token_url",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "google-ws", TokenURL: "https://oauth2.googleapis.com/token"},
		},
		{
			name: "delegated-oauth with subject_token_source",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "google-ws", SubjectTokenSource: "inbound_jwt"},
		},
		{
			name: "delegated-oauth with aws_role_arn",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "google-ws", AWSRoleARN: "arn:aws:iam::123:role/r"},
		},
		{
			name: "delegated-oauth with azure_tenant_id",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "google-ws", AzureTenantID: "tid"},
		},
		{
			name: "delegated-oauth with token_lifetime",
			id:   Identity{ID: "i1", TenantID: "t1", Type: "delegated-oauth", OAuthProfileRef: "google-ws", TokenLifetime: "1800s"},
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.id.Validate(); err == nil {
				t.Fatalf("%s: expected Validate() to fail", tc.name)
			}
			if _, err := New(Config{Identities: []Identity{tc.id}}, nil); err == nil {
				t.Fatalf("%s: expected New() to reject invalid identity", tc.name)
			}
		})
	}
}

func TestDelegatedPrincipalContextCarrier(t *testing.T) {
	//nolint:staticcheck // SA1012: intentionally verifying nil context handling
	if tenant, pid, ok := DelegatedPrincipalFromContext(nil); ok || tenant != "" || pid != "" {
		t.Fatalf("nil context returned principal: %q %q %v", tenant, pid, ok)
	}
	if tenant, pid, ok := DelegatedPrincipalFromContext(context.Background()); ok || tenant != "" || pid != "" {
		t.Fatalf("empty context returned principal: %q %q %v", tenant, pid, ok)
	}

	ctx := WithDelegatedPrincipal(context.Background(), "tenant-a", "principal-alice")
	tenant, pid, ok := DelegatedPrincipalFromContext(ctx)
	if !ok || tenant != "tenant-a" || pid != "principal-alice" {
		t.Fatalf("unexpected principal from context: %q %q %v", tenant, pid, ok)
	}

	// Works completely without raw bearer or SubjectToken (e.g. AIPLEX_IAP_REQUIRED=true).
	if _, hasBearer := SubjectTokenFromContext(ctx); hasBearer {
		t.Fatal("unexpected SubjectToken present on delegated principal context")
	}

	// Invalid / empty parts fail closed and clear any prior binding.
	for _, bad := range []struct{ tenant, pid string }{
		{"", "principal-alice"},
		{"tenant-a", ""},
		{" tenant-a", "principal-alice"},
		{"tenant-a", "principal-alice\n"},
		{"tenant\x00a", "principal-alice"},
		{strings.Repeat("t", 513), "principal-alice"},
	} {
		cleared := WithDelegatedPrincipal(ctx, bad.tenant, bad.pid)
		if gt, gp, gok := DelegatedPrincipalFromContext(cleared); gok || gt != "" || gp != "" {
			t.Fatalf("invalid principal (%q,%q) not rejected/cleared: %q %q %v", bad.tenant, bad.pid, gt, gp, gok)
		}
	}
}

type oauthTestFixture struct {
	server         *httptest.Server
	clockMu        sync.Mutex
	now            time.Time
	store          *versionedFakeSecretStore
	sessionStore   *SecretManagerSessionStore
	broker         *identityplex.OAuthBroker
	profiles       map[string]identityplex.OAuthProfile
	runtime        *Runtime
	tokenCalls     atomic.Int32
	refreshCalls   atomic.Int32
	failRefresh401 atomic.Bool
	gateMu         sync.Mutex
	refreshEntered chan struct{}
	releaseRefresh chan struct{}
	accessSecret   string
	refreshSecret  string
	idSecret       string
	clientSecret   string
}

func newOAuthTestFixture(t *testing.T) *oauthTestFixture {
	t.Helper()
	f := &oauthTestFixture{
		now:           time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		store:         newVersionedFakeSecretStore(),
		accessSecret:  "tok-access-secret-1",
		refreshSecret: "tok-refresh-secret-1",
		idSecret:      "tok-id-secret-1",
		clientSecret:  "oauth-client-secret-xyz",
	}
	f.sessionStore = newSessionStore(f.store, resources.NewMemoryStore())

	var mu sync.Mutex
	var expectedChallenge string

	f.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			f.tokenCalls.Add(1)
			verifier := r.PostForm.Get("code_verifier")
			sum := sha256.Sum256([]byte(verifier))
			gotChal := base64.RawURLEncoding.EncodeToString(sum[:])
			mu.Lock()
			wantChal := expectedChallenge
			mu.Unlock()
			if verifier == "" || gotChal != wantChal || r.PostForm.Get("client_secret") != f.clientSecret {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"access_token":%q,"refresh_token":%q,"id_token":%q,"token_type":"Bearer","expires_in":300,"scope":"https://www.googleapis.com/auth/drive.readonly"}`,
				f.accessSecret, f.refreshSecret, f.idSecret)
		case "refresh_token":
			n := f.refreshCalls.Add(1)
			if f.failRefresh401.Load() {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			f.gateMu.Lock()
			entered, release := f.refreshEntered, f.releaseRefresh
			f.gateMu.Unlock()
			if entered != nil && release != nil {
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			wantRefresh := f.refreshSecret
			if n > 1 {
				wantRefresh = fmt.Sprintf("tok-refresh-rotated-%d", n-1)
			}
			if r.PostForm.Get("refresh_token") != wantRefresh || r.PostForm.Get("client_secret") != f.clientSecret {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"access_token":"tok-refreshed-%d","refresh_token":"tok-refresh-rotated-%d","token_type":"Bearer","expires_in":600}`, n, n)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(f.server.Close)

	clockFn := func() time.Time {
		f.clockMu.Lock()
		defer f.clockMu.Unlock()
		return f.now
	}
	f.sessionStore.Now = clockFn

	broker, err := identityplex.NewOAuthBroker(identityplex.OAuthBrokerConfig{
		HTTP: f.server.Client(),
		Secrets: testOAuthSecretResolver{
			"tenant-a/ws-client-secret": f.clientSecret,
			"tenant-b/ws-client-secret": f.clientSecret,
		},
		Sessions: f.sessionStore,
		Clock:    clockFn,
	})
	if err != nil {
		t.Fatalf("NewOAuthBroker: %v", err)
	}
	f.broker = broker

	profA := identityplex.OAuthProfile{
		ID:                    "google-ws",
		DisplayName:           "Google Workspace Drive",
		Preset:                identityplex.OAuthPresetGoogleWorkspace,
		Issuer:                f.server.URL,
		AuthorizationEndpoint: f.server.URL + "/auth",
		TokenEndpoint:         f.server.URL + "/token",
		ClientID:              "client-a",
		ClientSecretRef:       "ws-client-secret",
		Scopes:                []string{"https://www.googleapis.com/auth/drive.readonly"},
		RedirectURIs:          []string{"http://127.0.0.1:9000/cb"},
		PKCERequired:          true,
		HostedDomain:          "example.com",
		AccessTypeOffline:     true,
	}
	profB := profA
	profB.ClientID = "client-b"
	f.profiles = map[string]identityplex.OAuthProfile{
		"tenant-a/google-ws": profA,
		"tenant-b/google-ws": profB,
	}

	rt, err := New(Config{
		Network: endpointpolicy.Config{
			AllowedOrigins: []string{"https://www.googleapis.com"},
		},
		Identities: []Identity{
			{
				ID:              "drive-user",
				TenantID:        "tenant-a",
				Type:            "delegated-oauth",
				OAuthProfileRef: "google-ws",
				AllowedOrigins:  []string{"https://www.googleapis.com"},
			},
			{
				ID:              "drive-user",
				TenantID:        "tenant-b",
				Type:            "delegated-oauth",
				OAuthProfileRef: "google-ws",
				AllowedOrigins:  []string{"https://www.googleapis.com"},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("connections.New: %v", err)
	}
	rt.OAuthBroker = broker
	rt.OAuthProfiles = func(_ context.Context, tenant, profileRef string) (identityplex.OAuthProfile, error) {
		p, ok := f.profiles[tenant+"/"+profileRef]
		if !ok {
			return identityplex.OAuthProfile{}, errors.New("oauth profile not found")
		}
		return p, nil
	}
	f.runtime = rt

	f.authorize(t, "tenant-a", "principal-alice", "google-ws", &mu, &expectedChallenge)
	return f
}

func (f *oauthTestFixture) authorize(t *testing.T, tenant, principalID, profileRef string, mu *sync.Mutex, expectedChallenge *string) {
	t.Helper()
	prof := f.profiles[tenant+"/"+profileRef]
	start, err := f.broker.StartAuthorization(context.Background(), tenant, principalID, prof, "http://127.0.0.1:9000/cb")
	if err != nil {
		t.Fatalf("StartAuthorization: %v", err)
	}
	u, err := url.Parse(start.AuthorizationURL)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	*expectedChallenge = u.Query().Get("code_challenge")
	mu.Unlock()
	statusRes, err := f.broker.CompleteAuthorization(context.Background(), tenant, principalID, prof, "code-1", start.State)
	if err != nil || !statusRes.Connected {
		t.Fatalf("CompleteAuthorization: %+v err=%v", statusRes, err)
	}
}

func (f *oauthTestFixture) advance(d time.Duration) {
	f.clockMu.Lock()
	f.now = f.now.Add(d)
	f.clockMu.Unlock()
}

func TestDelegatedOAuthTokenAcquisitionAndDiscoveryError(t *testing.T) {
	f := newOAuthTestFixture(t)

	// 1. Successful acquisition with verified principal in context and NO bearer/SubjectToken (IAP mode).
	aliceCtx := WithDelegatedPrincipal(context.Background(), "tenant-a", "principal-alice")
	tok, err := f.runtime.Token(aliceCtx, "tenant-a", "drive-user")
	if err != nil || tok != f.accessSecret {
		t.Fatalf("Token(alice) = %q, %v", tok, err)
	}
	if err := f.runtime.CheckDestination("tenant-a", "drive-user", "https://www.googleapis.com/drive/v3/files"); err != nil {
		t.Fatalf("CheckDestination approved origin failed: %v", err)
	}
	if err := f.runtime.CheckDestination("tenant-a", "drive-user", "https://evil.example/files"); err == nil {
		t.Fatal("CheckDestination allowed unapproved origin")
	}

	// 2. Principal without a grant fails closed with ErrDelegatedOAuthRequired + public discovery metadata.
	bobCtx := WithDelegatedPrincipal(context.Background(), "tenant-a", "principal-bob")
	_, err = f.runtime.Token(bobCtx, "tenant-a", "drive-user")
	if !errors.Is(err, ErrDelegatedOAuthRequired) || !errors.Is(err, identityplex.ErrDelegatedOAuthRequired) {
		t.Fatalf("expected ErrDelegatedOAuthRequired for bob without grant, got %v", err)
	}
	var oauthErr *DelegatedOAuthRequiredError
	if !errors.As(err, &oauthErr) {
		t.Fatalf("expected *DelegatedOAuthRequiredError, got %T", err)
	}
	if oauthErr.TenantID != "tenant-a" ||
		oauthErr.IdentityRef != "drive-user" ||
		oauthErr.OAuthProfileRef != "google-ws" ||
		oauthErr.Issuer != f.server.URL ||
		oauthErr.AuthorizationEndpoint != f.server.URL+"/auth" ||
		oauthErr.TokenEndpoint != f.server.URL+"/token" ||
		oauthErr.ClientID != "client-a" ||
		!oauthErr.PKCERequired ||
		oauthErr.HostedDomain != "example.com" ||
		oauthErr.LoginMethod == nil ||
		oauthErr.LoginMethod.Shape != identityplex.ShapeDelegatedOAuth ||
		oauthErr.LoginMethod.TokenUse != "access_token" {
		t.Fatalf("unexpected discovery metadata in error: %+v", oauthErr)
	}
	// Ensure ClientSecretRef and secrets never leak into error/String/JSON output.
	rendered := fmt.Sprintf("%s | %v | %#v", err.Error(), oauthErr, oauthErr)
	marshaled, _ := json.Marshal(oauthErr)
	for _, forbidden := range []string{"ws-client-secret", f.clientSecret, f.accessSecret, f.refreshSecret, f.idSecret} {
		if strings.Contains(rendered, forbidden) || strings.Contains(string(marshaled), forbidden) {
			t.Fatalf("sensitive string %q leaked in DelegatedOAuthRequiredError output: %s / %s", forbidden, rendered, marshaled)
		}
	}

	// 3. No verified principal in context fails closed with ErrDelegatedOAuthRequired
	// even if SubjectToken alone was attached without WithDelegatedPrincipal.
	profileLookups := 0
	origProfiles := f.runtime.OAuthProfiles
	f.runtime.OAuthProfiles = func(ctx context.Context, tenant, profileRef string) (identityplex.OAuthProfile, error) {
		profileLookups++
		return origProfiles(ctx, tenant, profileRef)
	}
	for name, badCtx := range map[string]context.Context{
		"nil ctx":            nil,
		"empty ctx":          context.Background(),
		"subject token only": WithSubjectToken(context.Background(), SubjectToken{PrincipalID: "principal-alice", Token: testCompactJWT("alice"), ExpiresAt: time.Now().Add(time.Hour)}),
		"cleared principal":  WithDelegatedPrincipal(aliceCtx, "", "principal-alice"),
	} {
		_, noPrincipalErr := f.runtime.Token(badCtx, "tenant-a", "drive-user")
		if !errors.Is(noPrincipalErr, ErrDelegatedOAuthRequired) {
			t.Fatalf("%s: expected ErrDelegatedOAuthRequired, got %v", name, noPrincipalErr)
		}
		var noPrincipalTyped *DelegatedOAuthRequiredError
		if !errors.As(noPrincipalErr, &noPrincipalTyped) || noPrincipalTyped.OAuthProfileRef != "google-ws" {
			t.Fatalf("%s: missing OAuthProfileRef in typed error: %+v", name, noPrincipalTyped)
		}
	}
	if profileLookups != 0 {
		t.Fatalf("OAuthProfiles should not be called without verified principal (called %d times)", profileLookups)
	}
	f.runtime.OAuthProfiles = origProfiles
}

func TestDelegatedOAuthCrossTenantIsolationAndFailClosed(t *testing.T) {
	f := newOAuthTestFixture(t)

	// Cross-tenant context mismatch: tenant-b principal cannot acquire tenant-a identity token.
	tenantBCtx := WithDelegatedPrincipal(context.Background(), "tenant-b", "principal-alice")
	if tok, err := f.runtime.Token(tenantBCtx, "tenant-a", "drive-user"); err == nil || tok != "" || errors.Is(err, ErrDelegatedOAuthRequired) {
		t.Fatalf("cross-tenant principal accepted or disguised as missing OAuth: tok=%q err=%v", tok, err)
	}

	// Same principal ID in tenant-b cannot see tenant-a's stored OAuth session.
	if tok, err := f.runtime.Token(tenantBCtx, "tenant-b", "drive-user"); !errors.Is(err, ErrDelegatedOAuthRequired) || tok != "" {
		t.Fatalf("tenant-b accessed tenant-a OAuth session: tok=%q err=%v", tok, err)
	}

	// Mismatched profile ID returned by OAuthProfiles fails closed.
	origProfiles := f.runtime.OAuthProfiles
	f.runtime.OAuthProfiles = func(context.Context, string, string) (identityplex.OAuthProfile, error) {
		p := f.profiles["tenant-a/google-ws"]
		p.ID = "other-profile"
		return p, nil
	}
	aliceCtx := WithDelegatedPrincipal(context.Background(), "tenant-a", "principal-alice")
	if tok, err := f.runtime.Token(aliceCtx, "tenant-a", "drive-user"); err == nil || tok != "" {
		t.Fatalf("profile mismatch accepted: tok=%q err=%v", tok, err)
	}
	f.runtime.OAuthProfiles = origProfiles

	// Nil broker / nil profiles / nil runtime fail closed without panic.
	var nilRT *Runtime
	if _, err := nilRT.Token(aliceCtx, "tenant-a", "drive-user"); err == nil {
		t.Fatal("nil runtime succeeded")
	}
	noBroker := &Runtime{
		Config:        f.runtime.Config,
		OAuthProfiles: f.runtime.OAuthProfiles,
	}
	if _, err := noBroker.Token(aliceCtx, "tenant-a", "drive-user"); err == nil {
		t.Fatal("nil OAuthBroker succeeded")
	}
	noProfiles := &Runtime{
		Config:      f.runtime.Config,
		OAuthBroker: f.broker,
	}
	if _, err := noProfiles.Token(aliceCtx, "tenant-a", "drive-user"); err == nil {
		t.Fatal("nil OAuthProfiles succeeded")
	}
}

func TestDelegatedOAuthExpiredRefreshSingleflightAndRevocation(t *testing.T) {
	f := newOAuthTestFixture(t)
	aliceCtx := WithDelegatedPrincipal(context.Background(), "tenant-a", "principal-alice")

	// Advance clock past access token expiry (expires_in=300s) so refresh is triggered.
	f.advance(290 * time.Second)

	refreshEntered := make(chan struct{}, 1)
	releaseRefresh := make(chan struct{})
	f.gateMu.Lock()
	f.refreshEntered = refreshEntered
	f.releaseRefresh = releaseRefresh
	f.gateMu.Unlock()

	const workers = 12
	var started sync.WaitGroup
	started.Add(workers)
	var wg sync.WaitGroup
	tokens := make([]string, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			started.Done()
			tokens[idx], errs[idx] = f.runtime.Token(aliceCtx, "tenant-a", "drive-user")
		}(i)
	}
	started.Wait()
	<-refreshEntered
	close(releaseRefresh)
	wg.Wait()

	f.gateMu.Lock()
	f.refreshEntered = nil
	f.releaseRefresh = nil
	f.gateMu.Unlock()

	if f.refreshCalls.Load() != 1 {
		t.Fatalf("expected 1 singleflight refresh call, got %d", f.refreshCalls.Load())
	}
	for i := 0; i < workers; i++ {
		if errs[i] != nil || tokens[i] != "tok-refreshed-1" {
			t.Fatalf("worker %d: tok=%q err=%v", i, tokens[i], errs[i])
		}
	}

	// Next call before refresh lead reuses refreshed session without hitting token endpoint.
	tok, err := f.runtime.Token(aliceCtx, "tenant-a", "drive-user")
	if err != nil || tok != "tok-refreshed-1" || f.refreshCalls.Load() != 1 {
		t.Fatalf("cached refreshed token mismatch: tok=%q err=%v refreshes=%d", tok, err, f.refreshCalls.Load())
	}

	// Force next expiry + invalid_grant: must delete stale session and fail with ErrDelegatedOAuthRequired.
	f.failRefresh401.Store(true)
	f.advance(600 * time.Second)
	_, err = f.runtime.Token(aliceCtx, "tenant-a", "drive-user")
	if !errors.Is(err, ErrDelegatedOAuthRequired) {
		t.Fatalf("expected ErrDelegatedOAuthRequired on invalid_grant refresh, got %v", err)
	}
	// Prior secret version must be destroyed and latest version is a tombstone (session not found).
	raw, err := f.sessionStore.Get(context.Background(), "tenant-a", identityplex.SessionStoreKey("tenant-a", "principal-alice", "google-ws"))
	if !errors.Is(err, identityplex.ErrSessionNotFound) || len(raw) != 0 {
		t.Fatalf("expected deleted tombstone after invalid_grant, got len=%d err=%v", len(raw), err)
	}
	if f.store.destroyCalls == 0 {
		t.Fatal("expected DestroyVersion to be called on session deletion")
	}
}

func TestSecretManagerSessionStoreIsolationRedactionAndFailureHandling(t *testing.T) {
	ctx := context.Background()
	fake := newVersionedFakeSecretStore()
	store := newSessionStore(fake, resources.NewMemoryStore())

	// Secret redaction on store and envelope String/GoString.
	env := delegatedOAuthSessionEnvelope{
		Version:  "v1",
		TenantID: "tenant-a",
		Key:      "k1",
		Sealed:   []byte(`{"access_token":"super-secret-token"}`),
	}
	if strings.Contains(fmt.Sprintf("%v %#v %v %#v", *store, *store, env, env), "super-secret-token") {
		t.Fatal("secret material leaked in String/GoString")
	}

	// Prefix matches Terraform SecretIDPrefix requirement.
	sid := delegatedOAuthSecretID("tenant-a", "k1")
	if !strings.HasPrefix(sid, SecretIDPrefix+"oauth-session-") {
		t.Fatalf("unexpected secret ID prefix: %q", sid)
	}

	// Put and Get round-trip + cross-tenant isolation.
	if err := store.Put(ctx, "tenant-a", "k1", []byte("sealed-bytes-v1")); err != nil {
		t.Fatalf("Put v1: %v", err)
	}
	if err := store.Put(ctx, "tenant-a", "k1", []byte("sealed-bytes-v2")); err != nil {
		t.Fatalf("Put v2: %v", err)
	}
	got, err := store.Get(ctx, "tenant-a", "k1")
	if err != nil || string(got) != "sealed-bytes-v2" {
		t.Fatalf("Get = %q, %v", got, err)
	}
	if _, err := store.Get(ctx, "tenant-b", "k1"); !errors.Is(err, identityplex.ErrSessionNotFound) {
		t.Fatalf("cross-tenant Get = %v", err)
	}

	// Delete writes tombstone and destroys active version so v1 never resurrects.
	if err := store.Delete(ctx, "tenant-a", "k1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := store.Get(ctx, "tenant-a", "k1"); !errors.Is(err, identityplex.ErrSessionNotFound) {
		t.Fatalf("Get after Delete = %v", err)
	}
	// Re-writing after Delete restores usability.
	if err := store.Put(ctx, "tenant-a", "k1", []byte("sealed-bytes-v3")); err != nil {
		t.Fatalf("Put v3 after Delete: %v", err)
	}
	if got, err := store.Get(ctx, "tenant-a", "k1"); err != nil || string(got) != "sealed-bytes-v3" {
		t.Fatalf("Get after re-Put = %q, %v", got, err)
	}

	// Backend outages (PermissionDenied / Unavailable) fail closed without masquerading as ErrSessionNotFound.
	fake.getErr = status.Error(codes.PermissionDenied, "iam denied")
	if _, err := store.Get(ctx, "tenant-a", "k1"); err == nil || errors.Is(err, identityplex.ErrSessionNotFound) || strings.Contains(err.Error(), "iam denied") {
		t.Fatalf("backend error mishandled: %v", err)
	}
	fake.getErr = nil

	// Typed nil *secrets.Manager fails closed safely.
	var typedNil *secrets.Manager
	nilStore := newSessionStore(typedNil, resources.NewMemoryStore())
	if _, err := nilStore.Get(ctx, "tenant-a", "k1"); err == nil {
		t.Fatal("typed-nil SecretManagerSessionStore Get succeeded")
	}

	// NewDelegatedOAuthSessionStore enforces Secret Manager outside dev mode.
	if _, err := NewDelegatedOAuthSessionStore(nil, resources.NewMemoryStore(), false); err == nil {
		t.Fatal("expected NewDelegatedOAuthSessionStore(nil, false) to fail closed")
	}
	if devStore, err := NewDelegatedOAuthSessionStore(nil, resources.NewMemoryStore(), true); err != nil || devStore == nil {
		t.Fatalf("NewDelegatedOAuthSessionStore(nil, true) = %v, %v", devStore, err)
	}
}
