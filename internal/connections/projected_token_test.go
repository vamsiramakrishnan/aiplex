package connections

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
)

const projectionOrigin = "https://tools.example"

func projectionConfig(t *testing.T) Config {
	t.Helper()
	return Config{
		Network: endpointpolicy.Config{AllowedOrigins: []string{projectionOrigin, "https://other.example"}},
		Identities: []Identity{{
			Type: "projected-token", ID: "anvil", TenantID: "tenant", Audience: "anvil-payments",
			AllowedOrigins: []string{projectionOrigin}, SubjectTokenFile: filepath.Join(t.TempDir(), "token"),
		}},
	}
}

func TestProjectedIdentityConstraints(t *testing.T) {
	for name, edit := range map[string]func(*Identity){
		"missing audience":     func(i *Identity) { i.Audience = "" },
		"wildcard audience":    func(i *Identity) { i.Audience = "*" },
		"wildcard tenant":      func(i *Identity) { i.TenantID = "*" },
		"no origins":           func(i *Identity) { i.AllowedOrigins = nil },
		"two origins":          func(i *Identity) { i.AllowedOrigins = []string{projectionOrigin, "https://other.example"} },
		"http":                 func(i *Identity) { i.AllowedOrigins = []string{"http://localhost"} },
		"wildcard":             func(i *Identity) { i.AllowedOrigins = []string{"https://*.example"} },
		"origin with path":     func(i *Identity) { i.AllowedOrigins = []string{projectionOrigin + "/"} },
		"relative filename":    func(i *Identity) { i.SubjectTokenFile = "token" },
		"default token":        func(i *Identity) { i.SubjectTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token" },
		"default token alias":  func(i *Identity) { i.SubjectTokenFile = "/run/secrets/kubernetes.io/serviceaccount/token" },
		"unclean path":         func(i *Identity) { i.SubjectTokenFile = "/var/tmp/../token" },
		"static bearer":        func(i *Identity) { i.TokenEnv = "SOME_TOKEN" },
		"caller token":         func(i *Identity) { i.SubjectTokenSource = "inbound_jwt" },
		"conflicting exchange": func(i *Identity) { i.TokenURL = "https://other.example" },
	} {
		t.Run(name, func(t *testing.T) {
			id := projectionConfig(t).Identities[0]
			edit(&id)
			if id.Validate() == nil {
				t.Fatal("accepted invalid identity")
			}
		})
	}
	cfg := projectionConfig(t)
	other := cfg.Identities[0]
	other.TenantID = "other"
	cfg.Identities = append(cfg.Identities, other)
	if _, err := New(cfg, nil); err == nil {
		t.Fatal("accepted shared projection")
	}
	cfg.Identities = cfg.Identities[:1]
	for _, origins := range [][]string{nil, {"https://other.example"}} {
		cfg.Network.AllowedOrigins = origins
		if _, err := New(cfg, nil); err == nil {
			t.Fatal("accepted unapproved origin")
		}
	}
}

func TestProjectedFileCannotAlsoBeUsedForFederation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX Kubernetes secret mounts")
	}
	cfg := projectionConfig(t)
	projected := cfg.Identities[0]
	projected.SubjectTokenFile = "/var/run/secrets/aiplex/anvil/token"
	wif := Identity{ID: "sts", TenantID: projected.TenantID, Type: "gcp-wif-sts",
		Audience: "federation", SubjectTokenSource: "token_file", SubjectTokenFile: projected.SubjectTokenFile}
	for _, file := range []string{projected.SubjectTokenFile, "/var/run/secrets/aiplex/./anvil/token", "/run/secrets/aiplex/anvil/token"} {
		wif.SubjectTokenFile = file
		for _, pair := range [][]Identity{{projected, wif}, {wif, projected}} {
			cfg.Identities = pair
			if _, err := New(cfg, nil); err == nil {
				t.Fatal("shared a workload projection with federation")
			}
		}
	}
	wif.SubjectTokenFile = "/var/run/secrets/aiplex/federation/token"
	second := wif
	second.ID = "other"
	cfg.Identities = []Identity{projected, wif, second}
	if _, err := New(cfg, nil); err != nil {
		t.Fatal("independent STS adapters may still share their own file", err)
	}
}

// The application only inspects the outbound token. The destination verifies
// its signature. These syntactic fixtures cannot authenticate anywhere.
func projectedFixture(t *testing.T, overrides map[string]any) string {
	t.Helper()
	body := map[string]any{
		"iss": "https://cluster.example", "sub": "system:serviceaccount:aiplex-system:aiplex-api",
		"exp": 2000, "nbf": 500, "aud": []string{"anvil-payments"},
	}
	for k, v := range overrides {
		body[k] = v
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	return b64([]byte(`{"alg":"RS256"}`)) + "." + b64(raw) + "." + b64([]byte("placeholder"))
}

func TestProjectedTokenRotationAndIsolation(t *testing.T) {
	cfg := projectionConfig(t)
	rt, err := New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	rt.Now = func() time.Time { return time.Unix(1000, 0) }
	ctx := t.Context()
	const endpoint = projectionOrigin + "/mcp"
	filename := cfg.Identities[0].SubjectTokenFile
	for _, version := range []string{"a", "b"} {
		token := projectedFixture(t, map[string]any{"jti": version})
		if err := os.WriteFile(filename, []byte(token), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := rt.ToolToken(ctx, "tenant", "anvil", endpoint); err != nil || got != token {
			t.Fatal("projection did not follow rotation", err)
		}
	}
	if got, err := rt.Token(ctx, "tenant", "anvil"); got != "" || err == nil {
		t.Fatal("generic credential consumer received projection")
	}
	for _, endpoint := range []string{"https://other.example/mcp", projectionOrigin + "/call", projectionOrigin + "/mcp?x", projectionOrigin + "/mcp/", projectionOrigin + "/a/../mcp"} {
		if got, err := rt.ToolToken(ctx, "tenant", "anvil", endpoint); got != "" || err == nil {
			t.Fatal("wrong destination received projection")
		}
	}
	if got, err := rt.ToolToken(ctx, "other", "anvil", endpoint); got != "" || err == nil {
		t.Fatal("cross-tenant projection")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := rt.ToolToken(cancelled, "tenant", "anvil", endpoint); got != "" || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled dispatch read projection")
	}
	if err := os.Remove(filename); err != nil {
		t.Fatal(err)
	}
	if got, err := rt.ToolToken(ctx, "tenant", "anvil", endpoint); got != "" || err != errProjectedToken {
		t.Fatal("retained prior credential after missing projection")
	}
}

func TestProjectedTokenRefusesInvalidCredentials(t *testing.T) {
	const audience = "anvil-payments"
	now := time.Unix(1000, 0)
	filename := filepath.Join(t.TempDir(), "token")
	for name, raw := range map[string]string{
		"missing": "", "opaque": "do-not-disclose", "oversize": strings.Repeat("!", maxTokenResponseBytes+1),
		"other audience":  projectedFixture(t, map[string]any{"aud": []string{"cluster"}}),
		"second audience": projectedFixture(t, map[string]any{"aud": []string{audience, "cluster"}}),
		"expired":         projectedFixture(t, map[string]any{"exp": 1000}),
		"timeless":        projectedFixture(t, map[string]any{"exp": nil}),
		"not yet valid":   projectedFixture(t, map[string]any{"nbf": 1001}),
		"HMAC":            strings.Replace(projectedFixture(t, nil), base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`)), base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256"}`)), 1),
		"wrong subject":   projectedFixture(t, map[string]any{"sub": "user"}),
		"header break":    projectedFixture(t, nil) + "\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(filename, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			if got, err := readProjectedToken(filename, audience, now); got != "" || err != errProjectedToken {
				t.Fatal("error should be opaque")
			}
		})
	}
}

func TestProjectedTokenFollowsOnlyInVolumeSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("kubelet POSIX projection layout")
	}
	mount := t.TempDir()
	token := filepath.Join(mount, "token")
	if err := os.Symlink("..data/token", token); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"..first", "..second", "..escape"} {
		dir := filepath.Join(mount, version)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		value := projectedFixture(t, map[string]any{"jti": version})
		if err := os.WriteFile(filepath.Join(dir, "token"), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		target := version
		if version == "..escape" {
			target = dir
		} // absolute target must not be followed
		if err := os.Symlink(target, filepath.Join(mount, "..new")); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(mount, "..new"), filepath.Join(mount, "..data")); err != nil {
			t.Fatal(err)
		}
		got, err := readProjectedToken(token, "anvil-payments", time.Unix(1000, 0))
		if version == "..escape" {
			if got != "" || err != errProjectedToken {
				t.Fatal("followed an absolute link")
			}
		} else if err != nil || got != value {
			t.Fatal("did not follow the latest projection", err)
		}
	}
}
