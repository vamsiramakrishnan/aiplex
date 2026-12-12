package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/vamsiramakrishnan/aiplex/internal/connections"
	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
	"github.com/vamsiramakrishnan/aiplex/pkg/resources"
	"github.com/vamsiramakrishnan/aiplex/pkg/toolexec"
)

// Rotate between initialize and the notification. One managed operation can
// span two service-account tokens for the same Kubernetes workload.
func TestProjectedTokenRotationDuringIsolatedToolCall(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issue := func(id string) string {
		t.Helper()
		tok, err := jwt.NewWithClaims(jwt.SigningMethodES256, jwt.RegisteredClaims{
			Issuer: "https://issuer.example", Subject: "system:serviceaccount:aiplex-system:aiplex-api",
			Audience: jwt.ClaimStrings{"anvil"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute)), ID: id,
		}).SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	first, second := issue("a"), issue("b")
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	var n atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stage := n.Add(1)
		want := second
		if stage == 1 {
			want = first
		}
		if r.Header.Get("Authorization") != "Bearer "+want || r.URL.Path != "/mcp" {
			t.Errorf("unexpected workload identity or path at stage %d", stage)
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch stage {
		case 1:
			var init struct {
				ID string `json:"id"`
			}
			if json.NewDecoder(r.Body).Decode(&init) != nil || init.ID == "" {
				t.Error("missing initialize")
				return
			}
			if err := os.WriteFile(file, []byte(second), 0600); err != nil {
				t.Error(err)
				return
			}
			w.Header().Set("Mcp-Session-Id", "fixture")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"fixture","version":"1"}}}`, init.ID)
		case 2:
			w.WriteHeader(202)
		case 3:
			_, _ = io.WriteString(w, managedToolResponse)
		case 4:
			w.WriteHeader(204)
		default:
			t.Error("unexpected request")
		}
	}))
	defer upstream.Close()
	pool := x509.NewCertPool()
	pool.AddCert(upstream.Certificate())
	rt, err := connections.New(connections.Config{
		Network:    endpointpolicy.Config{AllowedOrigins: []string{upstream.URL}, AllowLoopback: true, TLSConfig: &tls.Config{RootCAs: pool}},
		Identities: []connections.Identity{{ID: "host", TenantID: "tenant", Type: "projected-token", Audience: "anvil", SubjectTokenFile: file, AllowedOrigins: []string{upstream.URL}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	store := resources.NewMemoryStore()
	h := NewConnectedHandler(store, rt, func(*http.Request) (string, error) { return "tenant", nil }, nil, true)
	conn := managedToolConnection(upstream.URL + "/mcp")
	conn.Execution.Mode, conn.Execution.ProtocolVersion, conn.Execution.CredentialMode = toolexec.IsolatedSession, "2025-06-18", toolexec.OperatorBearer
	spec, err := json.Marshal(conn)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.validate(t.Context(), "tenant", "tool-connection", conn.ID, spec); err != nil {
		t.Fatal(err)
	}
	cohesionRecord(t, store, "tool-connection", conn.ID, conn)
	r := trustedConnectedRequest("/api/v1/mcp/connections/surface/invoke", managedToolBody, []string{"mcp:tools:search"})
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer caller-token")
	w := httptest.NewRecorder()
	h.NativeTool(w, r)
	if w.Code != 200 || w.Body.String() != managedToolResponse || n.Load() != 4 {
		t.Fatalf("isolated dispatch status=%d stages=%d", w.Code, n.Load())
	}
}

func TestAggregateRejectsReservedMemoryToolConnection(t *testing.T) {
	if err := accessPointConnectionNamespaced(memoryMCPNamespace); err == nil {
		t.Fatal("built-in memory tools shadow connections in this namespace")
	}
	if err := accessPointConnectionNamespaced("payments"); err != nil {
		t.Fatal(err)
	}
}
