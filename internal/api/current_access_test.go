package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/models"
	"github.com/vamsiramakrishnan/aiplex/pkg/execution"
	"github.com/vamsiramakrishnan/aiplex/pkg/quotaplex"
)

func TestAccessPointGroupsRejectModifiedOrExpiredEvidence(t *testing.T) {
	for _, expired := range []bool{false, true} {
		name := "modified public groups"
		if expired {
			name = "expired directory view"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			identity := apUser("alice", "admins")
			identity.VerifiedEvidence = &models.IdentityEvidence{
				Issuer: identity.Provider, PoolID: identity.PoolID, Subject: identity.Subject,
				IssuedAt: now.Add(-time.Minute), ExpiresAt: now.Add(time.Hour), LifetimeValid: true,
				GroupsPresent: true, GroupsValid: true, Groups: []string{"employees"},
			}
			if expired {
				identity.VerifiedEvidence.Groups = []string{"admins"}
				identity.VerifiedEvidence.GroupsObservedAt = now.Add(-time.Hour)
				identity.VerifiedEvidence.GroupsExpiresAt = now.Add(-time.Minute)
			}
			point := AccessPoint{CallerKinds: []string{CallerUser}, Subjects: AccessPointSubjects{Groups: []quotaplex.GroupRef{{Source: auth.MembershipSource(identity.Provider, identity.PoolID), ID: "admins"}}}}
			if point.admits(identity, accessPointCaller{Kind: CallerUser}) {
				t.Fatal("access point admitted a group view that no longer matches verified evidence")
			}
		})
	}
}

func TestCurrentAccessRejectsTenantRebinding(t *testing.T) {
	identity := apUser("alice")
	initial := &models.ResolvedAccess{Identity: *identity, Scopes: []string{"aiplex:tenant:one", "llm:model:chat", "mcp:tools:search"}}
	refreshed := &models.ResolvedAccess{Identity: *identity, Scopes: []string{"aiplex:tenant:two", "llm:model:chat", "mcp:tools:search"}}
	handler := &ConnectedHandler{
		Tenant: func(r *http.Request) (string, error) {
			tenant, _, err := TenantFromContext(r.Context())
			return tenant, err
		},
		ResolveAccess: func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) { return refreshed, nil },
	}
	r := httptest.NewRequest(http.MethodPost, "/ap/work/v1/chat/completions", nil)
	ctx := context.WithValue(r.Context(), keyWIFIdentity, identity)
	ctx = context.WithValue(ctx, keyWIFAccess, initial)
	r = r.WithContext(ctx)
	if err := handler.authorizeAllCurrent(r.Context(), r, "llm:model:chat"); err == nil {
		t.Fatal("model dispatch kept executing in the old tenant after a trusted grant rebind")
	}
	if _, err := handler.currentScopes(r.Context(), r); err == nil {
		t.Fatal("tool dispatch kept executing in the old tenant after a trusted grant rebind")
	}
}

func TestExecutionAccessFencesCapturedAuthority(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*models.ResolvedAccess)
		err    error
		status int
		code   string
	}{
		{name: "unchanged"},
		{name: "added authority", change: func(a *models.ResolvedAccess) {
			a.Scopes = append(a.Scopes, "mcp:tools:search")
			a.Roles = append(a.Roles, models.RoleAdmin)
		}},
		{name: "removed model scope", change: func(a *models.ResolvedAccess) { a.Scopes = a.Scopes[:1] }, status: 403, code: "AUTHORIZATION_CHANGED"},
		{name: "narrower wildcard still covers requested model", change: func(a *models.ResolvedAccess) { a.Scopes[1] = "llm:model:chat" }, status: 403, code: "AUTHORIZATION_CHANGED"},
		{name: "removed role", change: func(a *models.ResolvedAccess) { a.Roles = nil }, status: 403, code: "AUTHORIZATION_CHANGED"},
		{name: "different principal", change: func(a *models.ResolvedAccess) { a.Identity.PrincipalID = "other-principal" }, status: 403, code: "AUTHORIZATION_CHANGED"},
		{name: "different actor", change: func(a *models.ResolvedAccess) { a.Identity.ActorID = "other-actor" }, status: 403, code: "AUTHORIZATION_CHANGED"},
		{name: "different tenant", change: func(a *models.ResolvedAccess) { a.Scopes[0] = "aiplex:tenant:other" }, status: 403, code: "AUTHORIZATION_CHANGED"},
		{name: "malformed tenant", change: func(a *models.ResolvedAccess) { a.Scopes[0] = "aiplex:tenant:" }, status: 403, code: "AUTHORIZATION_CHANGED"},
		{name: "authority unavailable", err: errors.New("private datastore detail"), status: 503, code: "AUTHORIZATION_UNAVAILABLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity := apUser("alice")
			initial := &models.ResolvedAccess{Identity: *identity, Scopes: []string{"aiplex:tenant:one", "llm:model:*"}, Roles: []models.IAMRole{models.RoleViewer}}
			fresh := &models.ResolvedAccess{Identity: *identity, Scopes: append([]string(nil), initial.Scopes...), Roles: append([]models.IAMRole(nil), initial.Roles...)}
			if tc.change != nil {
				tc.change(fresh)
			}
			policy, err := auth.NewTenantPolicy("home", "")
			if err != nil {
				t.Fatal(err)
			}
			ctx := WithTenantPolicy(context.Background(), policy)
			ctx = context.WithValue(ctx, keyWIFIdentity, identity)
			ctx = context.WithValue(ctx, keyWIFAccess, initial)
			r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
			resolutions := 0
			h := &ConnectedHandler{
				Tenant: func(r *http.Request) (string, error) {
					binding, err := TenantBindingFromContext(r.Context())
					return binding.ID, err
				},
				ResolveAccess: func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) {
					resolutions++
					return fresh, tc.err
				},
			}
			err = h.recheckExecutionAccess(ctx, r)
			if resolutions != 1 {
				t.Fatalf("resolved %d authority snapshots; want one coherent view", resolutions)
			}
			if tc.status == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var failure *execution.StatusError
			if !errors.As(err, &failure) || failure.Status != tc.status || failure.Code != tc.code {
				t.Fatalf("got %v; want %d %s", err, tc.status, tc.code)
			}
			if tc.err != nil && err.Error() == tc.err.Error() {
				t.Fatal("authority backend error leaked")
			}
		})
	}
}

func TestExecutionAccessCompatibilityIsExplicit(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	if err := (&ConnectedHandler{}).recheckExecutionAccess(r.Context(), r); err != nil {
		t.Fatalf("embedded handler without resolver changed behavior: %v", err)
	}
	for _, tc := range []struct {
		name               string
		handlerDev, ctxDev bool
		identity           bool
		wantAllowed        bool
	}{
		{name: "production"},
		{name: "handler flag only", handlerDev: true},
		{name: "context flag only", ctxDev: true},
		{name: "anonymous local developer", handlerDev: true, ctxDev: true, wantAllowed: true},
		{name: "authenticated developer missing access", handlerDev: true, ctxDev: true, identity: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.WithValue(r.Context(), keyDevelopment, tc.ctxDev)
			if tc.identity {
				ctx = context.WithValue(ctx, keyWIFIdentity, apUser("alice"))
			}
			h := &ConnectedHandler{Development: tc.handlerDev, ResolveAccess: func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) {
				t.Fatal("missing ingress authority cannot be refreshed")
				return nil, nil
			}}
			err := h.recheckExecutionAccess(ctx, r.WithContext(ctx))
			if (err == nil) != tc.wantAllowed {
				t.Fatalf("allowed=%v err=%v; want allowed=%v", err == nil, err, tc.wantAllowed)
			}
		})
	}
}

func TestExecutionAccessRejectsExpiredManualGrantCredentialWithoutQuota(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name                string
		expiry, certificate time.Time
		wantAllowed         bool
	}{
		{name: "valid credential without groups", expiry: now.Add(time.Hour), wantAllowed: true},
		{name: "expired credential", expiry: now.Add(-time.Minute)},
		{name: "missing credential expiry"},
		{name: "expired certificate", expiry: now.Add(time.Hour), certificate: now.Add(-time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity := apUser("alice")
			identity.VerifiedEvidence = &models.IdentityEvidence{Issuer: identity.Provider, PoolID: identity.PoolID, Subject: identity.Subject, ExpiresAt: tc.expiry, CredentialExpiresAt: tc.certificate}
			access := &models.ResolvedAccess{Identity: *identity, Scopes: []string{"llm:model:chat"}, ManualScopes: []string{"llm:model:chat"}}
			r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			ctx := context.WithValue(r.Context(), keyWIFIdentity, identity)
			ctx = context.WithValue(ctx, keyWIFAccess, access)
			r = r.WithContext(ctx)
			h := &ConnectedHandler{ResolveAccess: func(context.Context, *models.WIFIdentity) (*models.ResolvedAccess, error) { return access, nil }}
			for _, check := range []struct {
				name  string
				check func() error
			}{
				{"execution fence", func() error { return h.recheckExecutionAccess(ctx, r) }},
				{"current resource grant", func() error { return h.authorizeAllCurrent(ctx, r, "llm:model:chat") }},
			} {
				err := check.check()
				if tc.wantAllowed {
					if err != nil {
						t.Fatalf("%s: %v", check.name, err)
					}
					continue
				}
				var failure *execution.StatusError
				if !errors.As(err, &failure) || failure.Status != 403 || failure.Code != "AUTHORIZATION_CHANGED" {
					t.Errorf("%s retained expired manual authority: %v", check.name, err)
				}
			}
			// A custom resolver is not needed to enforce captured lifetime.
			h.ResolveAccess = nil
			if err := h.recheckExecutionAccess(ctx, r); (err == nil) != tc.wantAllowed {
				t.Errorf("captured lifetime bypassed without a resolver: %v", err)
			}
		})
	}
}
