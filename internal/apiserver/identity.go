package apiserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/auth"
	"github.com/vamsiramakrishnan/aiplex/internal/config"
	"github.com/vamsiramakrishnan/aiplex/pkg/agentidentity"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/governance/entra"
)

type identitySourceSpec struct {
	NativeEntraAgentID      *entra.IdentityConfig `json:"native_entra_agent_id,omitempty"`
	NativeAgentIdentity     *agentidentity.Config `json:"native_agent_identity,omitempty"`
	Issuer                  string                `json:"issuer"`
	Audience                string                `json:"audience"`
	JWKSURL                 string                `json:"jwks_url,omitempty"`
	IntrospectURL           string                `json:"introspect_url,omitempty"`
	IntrospectClientAuthEnv string                `json:"introspect_client_auth_env,omitempty"`
	PoolID                  string                `json:"pool_id"`
	IsWorkforce             bool                  `json:"is_workforce"`
}
type identitySourceFile struct {
	Sources []identitySourceSpec `json:"sources"`
}

func identityValidator(store auth.IdentityStore, cfg *config.Config) (*auth.WIFValidator, error) {
	if err := cfg.ValidateIngressEnforcement(); err != nil {
		return nil, err
	}
	// Development mode may run without any identity source (control-plane
	// routes are then served anonymously on loopback). When an operator does
	// configure a source in development mode — `aiplex dev` configures a
	// loopback issuer — it is verified exactly as in production, so routes
	// that require a verified caller (access points, usage attribution) work.
	if cfg.DevelopmentMode && cfg.JWTIssuer == "" && cfg.IdentityProvidersFile == "" && !cfg.IAPEnabled {
		return auth.NewWIFValidator(store, auth.WIFConfig{HomeTenant: homeTenantFromConfig(cfg.TenantID, cfg.DevelopmentMode)}), nil
	}
	sources := []identitySourceSpec{}
	if cfg.IdentityProvidersFile != "" {
		file, err := os.Open(cfg.IdentityProvidersFile)
		if err != nil {
			return nil, err
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
		if err != nil {
			return nil, err
		}
		if len(data) > 1<<20 {
			return nil, fmt.Errorf("identity provider config exceeds 1MiB")
		}
		var document identitySourceFile
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&document); err != nil {
			return nil, err
		}
		if err = decoder.Decode(new(any)); err != io.EOF {
			return nil, fmt.Errorf("trailing identity configuration")
		}
		sources = document.Sources
	} else if cfg.JWTIssuer != "" || !cfg.IAPEnabled {
		pool := cfg.WIFPool
		if cfg.IdentityWorkforce {
			pool = cfg.WorkforcePoolID
		}
		sources = append(sources, identitySourceSpec{Issuer: cfg.JWTIssuer, Audience: cfg.JWTAudience, JWKSURL: cfg.JWTJWKSURL, PoolID: pool, IsWorkforce: cfg.IdentityWorkforce})
	}
	if cfg.IAPEnabled {
		aud := strings.TrimSpace(cfg.IAPAudience)
		if aud == "" {
			return nil, fmt.Errorf("AIPLEX_IAP_ENABLED requires AIPLEX_IAP_AUDIENCE")
		}
		iapPool := cfg.WorkforcePoolID
		if iapPool == "" {
			iapPool = "google-iap"
		}
		sources = append(sources, identitySourceSpec{
			Issuer:      "https://cloud.google.com/iap",
			Audience:    aud,
			JWKSURL:     "https://www.gstatic.com/iap/verify/public_key-jwk",
			PoolID:      iapPool,
			IsWorkforce: true,
		})
	}
	if len(sources) == 0 {
		return nil, fmt.Errorf("configure at least one verified identity source")
	}
	trusted := make([]auth.IdentitySource, 0, len(sources))
	for _, s := range sources {
		var verifier auth.TokenVerifier
		var err error
		if s.NativeAgentIdentity != nil && s.NativeEntraAgentID != nil {
			return nil, fmt.Errorf("identity source must select one native provider")
		}
		if s.IntrospectURL != "" && (s.JWKSURL != "" || s.NativeEntraAgentID != nil || s.NativeAgentIdentity != nil) {
			return nil, fmt.Errorf("introspect_url cannot be combined with jwks_url or native providers")
		}
		if s.IntrospectClientAuthEnv != "" && s.IntrospectURL == "" {
			return nil, fmt.Errorf("introspect_client_auth_env requires introspect_url")
		}
		if s.NativeEntraAgentID != nil {
			native := s.NativeEntraAgentID
			if s.PoolID != native.TenantID || (s.Issuer != "https://login.microsoftonline.com/"+native.TenantID+"/v2.0" && s.Issuer != "https://sts.windows.net/"+native.TenantID+"/") {
				return nil, fmt.Errorf("native Entra source must pin its tenant issuer and tenant pool")
			}
			keys := s.JWKSURL
			if keys == "" {
				keys = "https://login.microsoftonline.com/" + native.TenantID + "/discovery/v2.0/keys"
			}
			jwks, jwksErr := auth.NewJWKSVerifier(auth.JWKSConfig{Issuer: s.Issuer, Audience: s.Audience, JWKSURL: keys})
			if jwksErr != nil {
				return nil, jwksErr
			}
			verifier, err = entra.NewIdentityVerifier(*native, jwks)
		} else if s.NativeAgentIdentity != nil {
			native := s.NativeAgentIdentity
			if s.IsWorkforce || s.Issuer != native.Issuer || s.Audience != native.Audience || s.PoolID != native.TrustDomain {
				return nil, fmt.Errorf("native agent source must bind workload issuer/audience/trust domain exactly")
			}
			if native.BindingMode == agentidentity.RequiredBinding && (cfg.ClientCAFile == "" || cfg.TLSCertFile == "" || cfg.TLSKeyFile == "") {
				return nil, fmt.Errorf("bound Agent Identity requires direct TLS and client CA configuration")
			}
			verifier, err = auth.NewNativeAgentVerifier(*native, auth.JWKSConfig{})
		} else if s.IntrospectURL != "" {
			clientAuth := ""
			if s.IntrospectClientAuthEnv != "" {
				clientAuth = os.Getenv(s.IntrospectClientAuthEnv)
				if clientAuth == "" {
					return nil, fmt.Errorf("STS introspection credential env %s is empty", s.IntrospectClientAuthEnv)
				}
			}
			introspectClient, pErr := introspectHTTPClient(s.IntrospectURL, cfg.DevelopmentMode)
			if pErr != nil {
				return nil, pErr
			}
			verifier, err = auth.NewSTSIntrospectVerifier(auth.STSIntrospectConfig{
				EndpointURL:      s.IntrospectURL,
				Audience:         s.Audience,
				Issuer:           s.Issuer,
				PoolID:           s.PoolID,
				ClientAuthHeader: clientAuth,
				HTTPClient:       introspectClient,
				AllowLoopback:    cfg.DevelopmentMode,
			})
		} else {
			verifier, err = auth.NewJWKSVerifier(auth.JWKSConfig{Issuer: s.Issuer, Audience: s.Audience, JWKSURL: s.JWKSURL})
		}
		if err != nil {
			return nil, err
		}
		trusted = append(trusted, auth.IdentitySource{Issuer: s.Issuer, Audience: s.Audience, Verifier: verifier, PoolID: s.PoolID, IsWorkforce: s.IsWorkforce})
	}
	v, err := auth.NewWIFValidatorFromSources(store, trusted)
	if err != nil {
		return nil, err
	}
	if len(cfg.IAPAccessLevels) > 0 {
		v.SetRequiredIAPAccessLevels(cfg.IAPAccessLevels)
	}
	if cfg.IAPRequired {
		v = auth.NewWIFValidator(store, auth.WIFConfig{
			Sources: trusted, RequiredIAPAudience: cfg.IAPAudience,
			RequiredIAPAccessLevels: cfg.IAPAccessLevels,
		})
	}
	v.SetHomeTenant(homeTenantFromConfig(cfg.TenantID, cfg.DevelopmentMode))
	return v, nil
}

func homeTenantFromConfig(tenantID string, developmentMode bool) string {
	if tenantID != "" {
		return tenantID
	}
	if developmentMode {
		return "development"
	}
	return ""
}

func introspectHTTPClient(rawURL string, allowLoopback bool) (*http.Client, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || strings.Contains(u.Host, "%") {
		return nil, fmt.Errorf("invalid introspect_url")
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	origin := u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
	return endpointpolicy.NewClient(endpointpolicy.Config{
		AllowedOrigins: []string{origin},
		AllowLoopback:  allowLoopback,
		Timeout:        5 * time.Second,
	})
}
