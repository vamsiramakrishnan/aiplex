package connections

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/tenants"
)

const projectedToken = "projected-token"

var (
	projectedAudience     = regexp.MustCompile("^[!-~]+$")
	serviceAccountSubject = regexp.MustCompile("^system:serviceaccount:[a-z0-9-]+:[a-z0-9.-]+$")
	errProjectedToken     = errors.New("projected service account token unavailable or invalid")
)

// Compare configured paths without reading the mount during startup. A
// projection may rotate, and /var/run commonly aliases /run on Linux.
func tokenFileKey(filename string) string {
	clean := filepath.Clean(filename)
	if strings.HasPrefix(clean, "/var/run/") {
		return strings.TrimPrefix(clean, "/var")
	}
	return clean
}

func validateProjectedIdentity(id Identity, policy *endpointpolicy.Policy) error {
	if !tenants.ValidID(id.TenantID) || len(id.Audience) > 1024 || !projectedAudience.MatchString(id.Audience) || strings.Contains(id.Audience, "*") {
		return fmt.Errorf("projected-token requires one tenant and a dedicated audience")
	}
	if len(id.AllowedOrigins) != 1 {
		return fmt.Errorf("projected-token requires one HTTPS origin")
	}
	origin := id.AllowedOrigins[0]
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || origin != "https://"+u.Host || strings.ContainsAny(origin, "*?#") ||
		validateAdapterEndpointURL(origin, policy, false) != nil {
		return fmt.Errorf("projected-token requires an approved HTTPS origin without a path")
	}
	file := id.SubjectTokenFile
	if !filepath.IsAbs(file) || filepath.Clean(file) != file || filepath.Dir(file) == file ||
		strings.ContainsAny(file, "\x00\r\n") || tokenFileKey(file) == "/run/secrets/kubernetes.io/serviceaccount/token" {
		return fmt.Errorf("projected-token requires an absolute path to a dedicated subject_token_file")
	}
	allowed := Identity{
		Type: projectedToken, TenantID: id.TenantID, ID: id.ID, Audience: id.Audience,
		AllowedOrigins: id.AllowedOrigins, SubjectTokenFile: file,
	}
	if id.SubjectTokenSource == "token_file" {
		allowed.SubjectTokenSource = "token_file"
	}
	if !reflect.DeepEqual(id, allowed) {
		return fmt.Errorf("projected-token cannot use other credential adapter fields")
	}
	return nil
}

// ToolToken is the only reader of a projected token. Runtime.Token deliberately
// rejects this type so a model, agent or hook cannot reuse the workload identity.
func (r *Runtime) ToolToken(ctx context.Context, tenant, ref, endpoint string) (string, error) {
	id, err := r.Identity(tenant, ref)
	if err != nil {
		return "", err
	}
	if id.Type != projectedToken {
		return r.bearerToken(ctx, id)
	}
	if err = r.CheckDestination(tenant, ref, endpoint); err != nil {
		return "", err
	}
	if ctx == nil {
		return "", errProjectedToken
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	return readProjectedToken(id.SubjectTokenFile, id.Audience, r.now())
}

// Kubelet swaps a symlink inside the projection directory on rotation. Reopen
// the file for every dispatch and confine symlink resolution to that volume.
func readProjectedToken(filename, audience string, now time.Time) (string, error) {
	f, err := os.OpenInRoot(filepath.Dir(filename), filepath.Base(filename))
	if err != nil {
		return "", errProjectedToken
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxTokenResponseBytes {
		return "", errProjectedToken
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxTokenResponseBytes+1))
	if err != nil || len(raw) > maxTokenResponseBytes {
		return "", errProjectedToken
	}
	token := strings.TrimSuffix(string(raw), "\n")
	if strings.ContainsAny(token, "\r\n") {
		return "", errProjectedToken
	}
	// These are outbound sanity checks on a trusted operator mount. No caller
	// identity is derived here. The MCP server must authenticate the JWT.
	var claims jwt.RegisteredClaims
	parsed, _, err := jwt.NewParser(jwt.WithStrictDecoding()).ParseUnverified(token, &claims)
	if err != nil || (parsed.Method.Alg() != "RS256" && parsed.Method.Alg() != "ES256") || len(parsed.Signature) == 0 ||
		len(claims.Audience) != 1 || claims.Audience[0] != audience || claims.Issuer == "" ||
		!serviceAccountSubject.MatchString(claims.Subject) || claims.ExpiresAt == nil ||
		!claims.ExpiresAt.After(now) || claims.NotBefore != nil && claims.NotBefore.After(now) {
		return "", errProjectedToken
	}
	return token, nil
}
