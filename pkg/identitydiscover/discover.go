// Package identitydiscover performs SSRF-guarded OIDC discovery
// (/.well-known/openid-configuration) to auto-fill WIF/Workforce identity
// provider parameters and generates reviewable IaC snippets (Terraform, gcloud,
// AWS CLI, Azure CLI) for zero-secret identity setup.
package identitydiscover

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
)

const maxDiscoveryBytes = 256 << 10

// Result summarizes an issuer's verified OIDC discovery metadata.
type Result struct {
	Issuer                  string   `json:"issuer"`
	JWKSURI                 string   `json:"jwks_uri"`
	AuthorizationEndpoint   string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint           string   `json:"token_endpoint,omitempty"`
	IntrospectionEndpoint   string   `json:"introspection_endpoint,omitempty"`
	SigningAlgorithms       []string `json:"id_token_signing_alg_values_supported,omitempty"`
	ClaimsSupported         []string `json:"claims_supported,omitempty"`
	SuggestedPreset         string   `json:"suggested_preset"`
	SuggestedKind           string   `json:"suggested_kind"` // "user" | "agent"
	Notes                   []string `json:"notes,omitempty"`
}

// Discover fetches <issuer>/.well-known/openid-configuration using endpointpolicy
// SSRF protection (HTTPS only unless allowDevLoopback is true).
func Discover(ctx context.Context, issuerURL string, allowDevLoopback bool) (Result, error) {
	issuerURL = strings.TrimRight(strings.TrimSpace(issuerURL), "/")
	u, err := url.Parse(issuerURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && (!allowDevLoopback || u.Scheme != "http")) || u.User != nil {
		return Result{}, fmt.Errorf("issuer must be a valid https URL without embedded credentials")
	}
	// Built-in well-known fast path for Google Cloud IAP (which publishes a fixed ES256 JWK URL, not standard OIDC discovery).
	if issuerURL == "https://cloud.google.com/iap" {
		return Result{
			Issuer:            "https://cloud.google.com/iap",
			JWKSURI:           "https://www.gstatic.com/iap/verify/public_key-jwk",
			SigningAlgorithms: []string{"ES256"},
			ClaimsSupported:   []string{"iss", "sub", "aud", "email", "hd", "google.access_levels"},
			SuggestedPreset:   "google-iap",
			SuggestedKind:     "user",
			Notes:             []string{"Google Cloud IAP signs X-Goog-Iap-Jwt-Assertion with ES256 using Google's dedicated IAP JWK set."},
		}, nil
	}

	target := issuerURL + "/.well-known/openid-configuration"
	polCfg := endpointpolicy.Config{
		AllowedOrigins: []string{u.Scheme + "://" + u.Host},
		AllowLoopback:  allowDevLoopback,
	}
	pol, err := endpointpolicy.New(polCfg)
	if err != nil {
		return Result{}, err
	}
	if err := pol.ValidateURL(target); err != nil {
		return Result{}, fmt.Errorf("discovery URL blocked by endpoint policy: %w", err)
	}
	client, err := endpointpolicy.NewClient(polCfg)
	if err != nil {
		return Result{}, err
	}
	client.Timeout = 10 * time.Second

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return Result{}, fmt.Errorf("fetch OIDC discovery: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("OIDC discovery returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDiscoveryBytes+1))
	if err != nil {
		return Result{}, err
	}
	if len(body) > maxDiscoveryBytes {
		return Result{}, fmt.Errorf("OIDC discovery document exceeds size bound")
	}

	var doc struct {
		Issuer                string   `json:"issuer"`
		JWKSURI               string   `json:"jwks_uri"`
		AuthorizationEndpoint string   `json:"authorization_endpoint"`
		TokenEndpoint         string   `json:"token_endpoint"`
		IntrospectionEndpoint string   `json:"introspection_endpoint"`
		SigningAlgorithms     []string `json:"id_token_signing_alg_values_supported"`
		ClaimsSupported       []string `json:"claims_supported"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return Result{}, fmt.Errorf("decode OIDC discovery: %w", err)
	}
	if strings.TrimRight(doc.Issuer, "/") != issuerURL {
		return Result{}, fmt.Errorf("discovery issuer %q does not match requested issuer %q", doc.Issuer, issuerURL)
	}
	if doc.JWKSURI == "" {
		return Result{}, fmt.Errorf("discovery document missing jwks_uri")
	}

	preset, kind := SuggestPreset(doc.Issuer)
	res := Result{
		Issuer:                doc.Issuer,
		JWKSURI:               doc.JWKSURI,
		AuthorizationEndpoint: doc.AuthorizationEndpoint,
		TokenEndpoint:         doc.TokenEndpoint,
		IntrospectionEndpoint: doc.IntrospectionEndpoint,
		SigningAlgorithms:     doc.SigningAlgorithms,
		ClaimsSupported:       doc.ClaimsSupported,
		SuggestedPreset:       preset,
		SuggestedKind:         kind,
	}
	if len(res.SigningAlgorithms) == 0 {
		res.Notes = append(res.Notes, "Discovery omitted signing algorithms; AIPlex verifies RS256, ES256, and ES384.")
	}
	return res, nil
}

// SuggestPreset infers the closest AIPlex user or agent federation preset from an issuer URL.
func SuggestPreset(issuer string) (preset, kind string) {
	low := strings.ToLower(strings.TrimRight(issuer, "/"))
	switch {
	case low == "https://cloud.google.com/iap":
		return "google-iap", "user"
	case low == "https://accounts.google.com":
		return "google-workspace", "user"
	case strings.Contains(low, "login.microsoftonline.com") || strings.Contains(low, "sts.windows.net"):
		return "entra-id", "user"
	case strings.Contains(low, "okta.com") || strings.Contains(low, "oktapreview.com"):
		return "okta", "user"
	case low == "https://token.actions.githubusercontent.com":
		return "github-actions", "agent"
	case strings.Contains(low, "oidc.eks.") && strings.Contains(low, "amazonaws.com"):
		return "aws-eks-irsa", "agent"
	case strings.Contains(low, "iam.googleapis.com") && strings.Contains(low, "workforcepools"):
		return "google-workforce-pool", "user"
	case strings.Contains(low, "system.id.goog"):
		return "gcp-agent-identity", "agent"
	default:
		return "oidc", "user"
	}
}

// IaCArtifact represents a generated IaC or CLI setup snippet.
type IaCArtifact struct {
	Path    string `json:"path"`
	Format  string `json:"format"`
	Content string `json:"content"`
}

// RenderWIFSetupIaC generates reviewable Terraform HCL and CLI setup scripts
// for IAP or multi-cloud WIF onboarding without embedding secrets.
func RenderWIFSetupIaC(preset, audience, projectOrAccount, poolID string) []IaCArtifact {
	switch preset {
	case "google-iap":
		tf := fmt.Sprintf(`# Google Cloud IAP Backend Service Protection for AIPlex
resource "google_iap_web_backend_service_iam_member" "aiplex_access" {
  project             = %q
  web_backend_service = "aiplex-api-backend"
  role                = "roles/iap.httpsResourceAccessor"
  member              = "domain:example.com" # narrow to your Workspace domain or group
}
`, orDefault(projectOrAccount, "my-gcp-project"))
		helm := fmt.Sprintf(`# Helm values snippet enabling IAP on GKE Gateway + AIPlex API
gateway:
  iap:
    enabled: true
    audience: %q
api:
  env:
    AIPLEX_IAP_ENABLED: "true"
    AIPLEX_IAP_AUDIENCE: %q
`, orDefault(audience, "/projects/123456789/global/backendServices/987654321"), orDefault(audience, "/projects/123456789/global/backendServices/987654321"))
		return []IaCArtifact{
			{Path: "iap.tf", Format: "hcl", Content: tf},
			{Path: "values-iap.yaml", Format: "yaml", Content: helm},
		}
	case "aws-sts-web-identity", "aws-eks-irsa":
		cli := fmt.Sprintf(`# AWS IAM Trust Policy for AIPlex Workload Identity Federation
aws iam create-role \
  --role-name aiplex-bedrock-caller \
  --assume-role-policy-document '{
    "Version": "2012-10-17",
    "Statement": [{
      "Effect": "Allow",
      "Principal": {"Federated": "arn:aws:iam::%s:oidc-provider/accounts.google.com"},
      "Action": "sts:AssumeRoleWithWebIdentity",
      "Condition": {"StringEquals": {"accounts.google.com:aud": "%s"}}
    }]
  }'
`, orDefault(projectOrAccount, "123456789012"), orDefault(audience, "https://aiplex.example.com"))
		return []IaCArtifact{{Path: "aws-wif-setup.sh", Format: "shell", Content: cli}}
	case "entra-id", "azure-managed-identity":
		cli := fmt.Sprintf(`# Microsoft Entra Federated Identity Credential for AIPlex
az ad app federated-credential create \
  --id "<APP_OBJECT_ID>" \
  --parameters '{
    "name": "aiplex-wif-%s",
    "issuer": "https://accounts.google.com",
    "subject": "<AIPLEX_WORKLOAD_SUBJECT>",
    "audiences": ["%s"]
  }'
`, orDefault(poolID, "prod"), orDefault(audience, "api://AzureADTokenExchange"))
		return []IaCArtifact{{Path: "azure-fic-setup.sh", Format: "shell", Content: cli}}
	default:
		gcloud := fmt.Sprintf(`# Google Cloud Workload Identity Federation Pool & Provider
gcloud iam workload-identity-pools create %s \
  --project=%s --location=global --display-name="AIPlex Workloads"

# Configure AIPlex outbound WIF with projected K8s token_file or gcp_metadata_id_token:
# subject_token_source: "token_file"
# subject_token_file: "/var/run/secrets/tokens/aiplex-oidc"
`, orDefault(poolID, "aiplex-pool"), orDefault(projectOrAccount, "my-gcp-project"))
		return []IaCArtifact{{Path: "gcp-wif-setup.sh", Format: "shell", Content: gcloud}}
	}
}

func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}
