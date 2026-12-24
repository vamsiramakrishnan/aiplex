package connections

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/vamsiramakrishnan/aiplex/pkg/endpointpolicy"
)

const warmTokenEnv = "TEST_WARM_ASSERTION"

func warmRuntime(t *testing.T, network endpointpolicy.Config, identities ...Identity) *Runtime {
	t.Helper()
	for i := range identities {
		identities[i].TenantID = "t1"
	}
	r, err := New(Config{Network: network, Identities: identities}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// warm runs the warm-up and returns the lines it logged.
func warm(t *testing.T, r *Runtime) []string {
	t.Helper()
	var out bytes.Buffer
	previous := log.Logger
	log.Logger = zerolog.New(zerolog.SyncWriter(&out))
	defer func() { log.Logger = previous }()
	r.Warm(t.Context())
	return strings.Split(strings.TrimSpace(out.String()), "\n")
}

// googleCredentials points Google's client at a token endpoint of the test.
func googleCredentials(t *testing.T, tokenURL string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "credentials.json")
	content := fmt.Sprintf(`{"type":"authorized_user","client_id":"id","client_secret":"secret","refresh_token":"refresh","token_uri":%q}`, tokenURL)
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", file)
}

func azureIdentity(id, tokenURL string, origins ...string) Identity {
	return Identity{
		ID: id, Type: "azure-wif", AzureTenantID: "directory", AzureClientID: "client",
		SubjectTokenSource: "token_env", TokenEnv: warmTokenEnv, TokenURL: tokenURL, AllowedOrigins: origins,
	}
}

func TestWarm(t *testing.T) {
	for protocol, http2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2.0": true} {
		t.Run(protocol, func(t *testing.T) {
			var tokenRequests atomic.Int32
			tokens := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tokenRequests.Add(1)
				switch r.URL.Path {
				case "/google", "/azure":
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"access_token":"token%s","token_type":"Bearer","expires_in":3600}`, r.URL.Path)
				case "/aws":
					fmt.Fprint(w, `<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials><AccessKeyId>key</AccessKeyId><SecretAccessKey>secret</SecretAccessKey><SessionToken>session</SessionToken><Expiration>2999-01-01T00:00:00Z</Expiration></Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`)
				default:
					t.Errorf("token request to %s", r.URL.Path)
				}
			}))
			defer tokens.Close()

			var connections atomic.Int32
			requests := make(chan string, 8)
			model := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				requests <- fmt.Sprintf("%s %s%s credential=%q body=%q", r.Method, r.Host, r.RequestURI, r.Header.Get("Authorization"), body)
				w.WriteHeader(http.StatusNotFound)
			}))
			model.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					connections.Add(1)
				}
			}
			model.EnableHTTP2 = http2
			model.StartTLS()
			defer model.Close()

			// The token for this one comes with a user, and a connection needs none.
			perUser := httptest.NewTLSServer(model.Config.Handler)
			defer perUser.Close()

			t.Setenv(warmTokenEnv, "assertion")
			googleCredentials(t, tokens.URL+"/google")
			caller := azureIdentity("caller", tokens.URL+"/caller", perUser.URL)
			caller.SubjectTokenSource, caller.TokenEnv = "inbound_jwt", ""
			r := warmRuntime(t, endpointpolicy.Config{
				AllowedOrigins: []string{tokens.URL, model.URL, perUser.URL, "https://tools.example"},
				AllowLoopback:  true,
				TLSConfig:      model.Client().Transport.(*http.Transport).TLSClientConfig,
			},
				Identity{ID: "google", Type: "gcp-adc", AllowedOrigins: []string{model.URL, "https://not-approved.example"}},
				azureIdentity("azure", tokens.URL+"/azure", model.URL+"/"),
				Identity{
					ID: "aws", Type: "aws-sts-web-identity", AWSRoleARN: "arn:aws:iam::123456789012:role/model", AWSRegion: "us-east-1",
					SubjectTokenSource: "token_env", TokenEnv: warmTokenEnv, TokenURL: tokens.URL + "/aws", AllowedOrigins: []string{model.URL},
				},
				caller,
				Identity{ID: "delegated", Type: "delegated-oauth", OAuthProfileRef: "profile", AllowedOrigins: []string{perUser.URL}},
				Identity{ID: "environment", Type: "bearer-env", TokenEnv: warmTokenEnv, AllowedOrigins: []string{perUser.URL}},
				Identity{ID: "aws-chain", Type: "aws-default", AllowedOrigins: []string{perUser.URL}},
				Identity{ID: "projected", Type: "projected-token", Audience: "tools", SubjectTokenFile: filepath.Join(t.TempDir(), "token"), AllowedOrigins: []string{"https://tools.example"}},
			)

			lines := warm(t, r)
			if len(lines) != 1 || !strings.Contains(lines[0], `"identities":3,"tokens_ready":3,"origins":2,"connections_ready":2,`) {
				t.Errorf("log: %q", lines)
			}
			got := []string{<-requests, <-requests}
			var want []string
			for _, origin := range []string{model.URL, perUser.URL} {
				want = append(want, "HEAD "+strings.TrimPrefix(origin, "https://")+`/ credential="" body=""`)
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("requests %q, want %q", got, want)
			}

			for _, ref := range []string{"google", "azure"} {
				if token, err := r.Token(t.Context(), "t1", ref); err != nil || token != "token/"+ref {
					t.Errorf("%s: %q %v", ref, token, err)
				}
			}
			if credentials, _, err := r.AWSCredentials(t.Context(), "t1", "aws"); err != nil || credentials.SessionToken != "session" {
				t.Errorf("aws: %v", err)
			}
			if n := tokenRequests.Load(); n != 3 {
				t.Errorf("%d token requests, want one for each identity", n)
			}
			resp, err := r.Streaming.Post(model.URL+"/v1/messages", "application/json", strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if n := connections.Load(); n != 1 || resp.Proto != protocol {
				t.Errorf("%d connections with %s, want the call on the one that is open", n, resp.Proto)
			}
		})
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

const warmToken = `{"access_token":"token","token_type":"Bearer","expires_in":3600}`

func TestWarmStopsWaiting(t *testing.T) {
	t.Setenv(warmTokenEnv, "assertion")
	googleCredentials(t, "https://tokens.example/google")
	synctest.Test(t, func(t *testing.T) {
		r := warmRuntime(t, endpointpolicy.Config{AllowedOrigins: []string{"https://tokens.example", "https://model.example", "https://silent.example"}},
			Identity{ID: "google", Type: "gcp-adc", AllowedOrigins: []string{"https://silent.example"}},
			azureIdentity("azure", "https://tokens.example/azure", "https://model.example"),
		)
		release := make(chan struct{})
		r.HTTP = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/google" {
				<-release // Google's client passes no deadline on
			}
			return answer(warmToken), nil
		})}
		r.Streaming = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "silent.example" {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			return answer(""), nil
		})}
		lines := warm(t, r)
		close(release)
		slices.Sort(lines)
		want := []string{
			`{"level":"info","identities":2,"tokens_ready":1,"origins":2,"connections_ready":1,"elapsed_ms":5000,"message":"upstream warm-up finished"}`,
			`{"level":"warn","error":"context deadline exceeded","origin":"https://silent.example","message":"upstream warm-up got no connection"}`,
			`{"level":"warn","error":"context deadline exceeded","tenant":"t1","identity":"google","message":"upstream warm-up got no token"}`,
		}
		if !slices.Equal(lines, want) {
			t.Errorf("log: %q\nwant %q", lines, want)
		}
	})
}

func TestWarmIsBounded(t *testing.T) {
	t.Setenv(warmTokenEnv, "assertion")
	synctest.Test(t, func(t *testing.T) {
		network := endpointpolicy.Config{AllowedOrigins: []string{"https://tokens.example"}}
		var identities []Identity
		for i := range 40 {
			origins := []string{fmt.Sprintf("https://model-%d.example", i), fmt.Sprintf("https://files-%d.example", i)}
			network.AllowedOrigins = append(network.AllowedOrigins, origins...)
			identities = append(identities, azureIdentity(fmt.Sprintf("identity-%d", i), "https://tokens.example/azure", origins...))
		}
		r := warmRuntime(t, network, identities...)
		r.HTTP = &http.Client{Transport: roundTripper(func(*http.Request) (*http.Response, error) { return answer(warmToken), nil })}
		r.Streaming = &http.Client{Transport: roundTripper(func(*http.Request) (*http.Response, error) {
			<-time.After(time.Second)
			return answer(""), nil
		})}
		// Four seconds: 32 origins, eight at a time, one second each.
		want := `{"level":"info","identities":32,"tokens_ready":32,"origins":32,"connections_ready":32,"elapsed_ms":4000,"message":"upstream warm-up finished"}`
		if lines := warm(t, r); !slices.Equal(lines, []string{want}) {
			t.Errorf("log: %q\nwant %q", lines, want)
		}
	})
}

// Google's client keeps working on a token that nobody waits for any more. When the
// time is up, no further one is asked for.
func TestWarmStartsNothingLate(t *testing.T) {
	googleCredentials(t, "https://tokens.example/google")
	synctest.Test(t, func(t *testing.T) {
		identities := make([]Identity, 20)
		for i := range identities {
			identities[i] = Identity{ID: fmt.Sprintf("google-%d", i), Type: "gcp-adc", AllowedOrigins: []string{"https://not-approved.example"}}
		}
		r := warmRuntime(t, endpointpolicy.Config{AllowedOrigins: []string{"https://tokens.example"}}, identities...)
		var requests atomic.Int32
		release := make(chan struct{})
		r.HTTP = &http.Client{Transport: roundTripper(func(*http.Request) (*http.Response, error) {
			requests.Add(1)
			<-release
			return answer(warmToken), nil
		})}
		warm(t, r)
		synctest.Wait()
		close(release)
		if n := requests.Load(); n != 8 {
			t.Errorf("%d token requests, want the eight that run at the same time", n)
		}
	})
}

// A connections file without network.allowed_origins lets no call out.
func TestWarmWithoutNetwork(t *testing.T) {
	r := warmRuntime(t, endpointpolicy.Config{}, azureIdentity("azure", "", "https://model.example"))
	if lines := strings.Join(warm(t, r), ""); lines != "" {
		t.Errorf("log: %s", lines)
	}
}

func TestWarmLogsNoQuery(t *testing.T) {
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}))
	defer broken.Close()
	r := warmRuntime(t, endpointpolicy.Config{AllowedOrigins: []string{broken.URL}, AllowLoopback: true}, Identity{
		ID: "google", Type: "gcp-wif-sts", Audience: "query-audience", SubjectTokenSource: "gcp_metadata_id_token",
		AllowedOrigins: []string{broken.URL + "/?key=query-key"},
	})
	for metadata, want := range map[string]string{
		broken.URL:               "fetch gcp metadata id token: EOF",
		"http://bad\x7f.example": "invalid gcp metadata request",
	} {
		t.Setenv("AIPLEX_GCP_METADATA_URL", metadata)
		lines := strings.Join(warm(t, r), "\n")
		if !strings.Contains(lines, `"error":"`+want+`"`) || !strings.Contains(lines, `"identities":1,"tokens_ready":0,"origins":0,`) || strings.Contains(lines, "query-") {
			t.Errorf("log: %s", lines)
		}
	}
}
