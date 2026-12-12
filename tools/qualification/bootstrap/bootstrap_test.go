//go:build qualification

// Package bootstrap exercises the documented Kubernetes operator handoff on
// loopback. Run go test -tags=qualification ./tools/qualification/bootstrap.
package bootstrap

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/testutil/wait"
	"github.com/vamsiramakrishnan/aiplex/sdk/aiplex"
	"gopkg.in/yaml.v3"
)

const (
	root      = "../../.."
	issuer    = "https://login.example.com"
	bootstrap = "aiplex-bootstrap-admin"
)

func TestPortableAdminHandoff(t *testing.T) {
	tmp := t.TempDir()
	build := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-o", filepath.Join(tmp, "aiplex-api"), "./cmd/aiplex-api")
	build.Dir = root
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build API: %v\n%s", err, out)
	}
	pack := exec.CommandContext(t.Context(), "bash", root+"/tools/render-chart.sh", "--package", tmp)
	if out, err := pack.CombinedOutput(); err != nil {
		t.Fatalf("package: %v\n%s", err, out)
	}
	charts, err := filepath.Glob(filepath.Join(tmp, "aiplex-*.tgz"))
	if err != nil || len(charts) != 1 {
		t.Fatalf("expected one packaged chart: %v", err)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	jwks, err := json.Marshal(map[string]any{"keys": []any{map[string]string{
		"kid": "local", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256",
		"x": encode(key.X.FillBytes(make([]byte, 32))), "y": encode(key.Y.FillBytes(make([]byte, 32))),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	keys := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwks)
	}))
	defer keys.Close()
	token := func(sub, group, aud string) string {
		now := time.Now().Unix()
		tok := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.MapClaims{
			"iss": issuer, "sub": sub, "aud": aud, "iat": now, "exp": now + 180,
			"email": sub + "@example.com", "groups": []string{group},
		})
		tok.Header["kid"] = "local"
		v, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	original := token("alice", "aiplex-operators", "aiplex-api")
	ordinary := token("bob", "aiplex-users", "aiplex-api")
	successor := token("carol", "platform", "aiplex-api")
	wrongAudience := token("alice", "aiplex-operators", "other")
	install := render(t, tmp, charts[0], keys.URL, true)
	retire := render(t, tmp, charts[0], keys.URL, false)

	for _, phase := range []string{"install", "remove-chart-value-and-revoke", "restart"} {
		if !t.Run(phase, func(t *testing.T) {
			env := retire
			if phase == "install" {
				env = install
			}
			url := startAPI(t, tmp, env)
			owner := aiplex.NewClient(url, aiplex.WithToken(original))
			next := aiplex.NewClient(url, aiplex.WithToken(successor))
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			switch phase {
			case "install":
				checkRole(t, ctx, owner, true)
				checkRole(t, ctx, next, false)
				checkRole(t, ctx, aiplex.NewClient(url, aiplex.WithToken(ordinary)), false)
				_, err := aiplex.NewClient(url, aiplex.WithToken(wrongAudience)).GetIdentity(ctx)
				expectStatus(t, err, 401)
				_, err = owner.CreateRoleBinding(ctx, aiplex.RoleBindingInput{Group: "platform", Role: "admin", Provider: issuer, PoolID: "aiplex-users"})
				if err != nil {
					t.Fatal(err)
				}
			case "remove-chart-value-and-revoke":
				// Removing the mount stops seeding. The persisted grant still
				// exists until the replacement admin deletes its exact revision.
				checkRole(t, ctx, owner, true)
				binding, err := next.GetRoleBinding(ctx, bootstrap)
				if err != nil {
					t.Fatal(err)
				}
				if err = next.DeleteRoleBinding(ctx, bootstrap, binding.Revision); err != nil {
					t.Fatal(err)
				}
				checkRole(t, ctx, owner, false)
			case "restart":
				checkRole(t, ctx, owner, false)
				_, err := next.GetRoleBinding(ctx, bootstrap)
				expectStatus(t, err, 404)
			}
			checkRole(t, ctx, next, true)
		}) {
			return
		}
	}
}

func expectStatus(t *testing.T, err error, want int) {
	t.Helper()
	var apiErr *aiplex.Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != want {
		t.Fatalf("expected HTTP %d, got %v", want, err)
	}
}

func checkRole(t *testing.T, ctx context.Context, c *aiplex.Client, admin bool) {
	t.Helper()
	who, err := c.GetIdentity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if who.TenantID != "engineering" || slices.Contains(who.Roles, "admin") != admin {
		t.Fatalf("expected admin=%v in engineering, got tenant=%q roles=%v", admin, who.TenantID, who.Roles)
	}
	_, err = c.ListRoleBindings(ctx, "")
	if !admin {
		expectStatus(t, err, 403)
	} else if err != nil {
		t.Fatal(err)
	}
}

// Use the first values file exactly as printed in the quickstart. Replace
// only the upstream keyset and the database with disposable local fixtures.
func render(t *testing.T, tmp, chart, keys string, seed bool) map[string]string {
	t.Helper()
	guide, err := os.ReadFile(root + "/docs/kubernetes.md")
	if err != nil {
		t.Fatal(err)
	}
	_, block, ok := bytes.Cut(guide, []byte("```yaml\n"))
	values, _, closed := bytes.Cut(block, []byte("\n```"))
	if !ok || !closed {
		t.Fatal("missing team.yaml example in Kubernetes guide")
	}
	args := []string{"template", "aiplex", chart, "-n", "aiplex-system", "-f", "-", "--kube-version", "1.32.0",
		"--set", "api.env.JWT_JWKS_URL=" + keys + "/keys",
		"--set", "api.replicas=1,api.availability.enabled=false,api.storage.backend=sqlite,api.storage.databaseUrlSecret.name=",
		"--set-string", "api.storage.sqlitePath=" + filepath.Join(tmp, "state.db")}
	if !seed {
		args = append(args, "--set-string", "api.bootstrapAdminGroup=")
	}
	cmd := exec.CommandContext(t.Context(), "helm", args...)
	cmd.Stdin = bytes.NewReader(values)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var roles string
	var mounted, projected bool
	env := map[string]string{}
	dec := yaml.NewDecoder(bytes.NewReader(out))
	for {
		var doc struct {
			Kind     string
			Metadata struct{ Name string }
			Data     map[string]string
			Spec     struct {
				Template struct {
					Spec struct {
						Volumes []struct {
							Name      string
							ConfigMap struct{ Name string } `yaml:"configMap"`
						}
						Containers []struct {
							Name   string
							Env    []struct{ Name, Value string }
							Mounts []struct {
								Name     string
								Path     string `yaml:"mountPath"`
								ReadOnly bool   `yaml:"readOnly"`
							} `yaml:"volumeMounts"`
						}
					}
				}
			}
		}
		if err := dec.Decode(&doc); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if doc.Kind == "ConfigMap" && doc.Metadata.Name == "aiplex-bootstrap" {
			roles = doc.Data["roles.json"]
		}
		pod := doc.Spec.Template.Spec
		for _, volume := range pod.Volumes {
			if volume.Name == "aiplex-bootstrap" {
				projected = volume.ConfigMap.Name == "aiplex-bootstrap"
			}
		}
		for _, c := range pod.Containers {
			if c.Name == "aiplex-api" {
				for _, m := range c.Mounts {
					if m.Name == "aiplex-bootstrap" {
						mounted = m.Path == "/etc/aiplex/bootstrap" && m.ReadOnly
					}
				}
				for _, kv := range c.Env {
					env[kv.Name] = kv.Value
				}
			}
		}
	}
	path, declared := env["AIPLEX_ROLE_BINDINGS_FILE"]
	if declared != seed || mounted != seed || projected != seed || (roles != "") != seed {
		t.Fatal("bootstrap role projection does not match chart setting")
	}
	if seed {
		if path != "/etc/aiplex/bootstrap/roles.json" {
			t.Fatal("expected bootstrap mount")
		}
		env["AIPLEX_ROLE_BINDINGS_FILE"] = filepath.Join(tmp, "roles.json")
		if err := os.WriteFile(env["AIPLEX_ROLE_BINDINGS_FILE"], []byte(roles), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return env
}

func startAPI(t *testing.T, tmp string, env map[string]string) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join(tmp, "aiplex-api"))
	env["HOST"], env["PORT"], env["HOME"] = host, port, tmp
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	var logs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("API shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Error("API failed to stop")
		}
		if t.Failed() {
			t.Log(logs.String())
		}
	})
	url := "http://" + addr
	client := http.Client{Timeout: time.Second}
	wait.Until(t, 10*time.Second, "API readiness", func() bool {
		select {
		case err := <-done:
			t.Fatalf("API exited before ready: %v", err)
		default:
		}
		resp, err := client.Get(url + "/readyz")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == 200
	})
	return url
}
