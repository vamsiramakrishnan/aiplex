package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vamsiramakrishnan/aiplex/internal/cliconfig"
)

// The recorded expiry decides when the CLI refreshes a token, so it is the
// token's own exp when the token is a JWT, then the sign-in's expires_in, and
// only then the 24-hour assumption.
func TestTokenExpiryPrefersTheTokensOwnLifetime(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name      string
		token     string
		expiresIn int
		want      time.Time
	}{
		{"JWT exp wins over expires_in", doctorJWT(now.Add(time.Hour)), 7200, now.Add(time.Hour)},
		{"expires_in for an opaque token", "opaque", 900, now.Add(15 * time.Minute)},
		{"nothing stated", "opaque", 0, now.Add(24 * time.Hour)},
	}
	for _, tc := range cases {
		if got := tokenExpiry(tc.token, tc.expiresIn, now); !got.Equal(tc.want) {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}
}

// A refresh in the middle of a command prints nothing, so -o json stays
// parseable; it keeps the stored refresh token when the token endpoint does
// not rotate it, and records the new token's own expiry.
func TestRefreshIsQuietKeepsTheRefreshTokenAndRecordsTheNewExpiry(t *testing.T) {
	newExp := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	refreshed := doctorJWT(newExp)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oauth2/token":
			if r.FormValue("refresh_token") != doctorRefreshToken {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"` + refreshed + `","token_type":"bearer","expires_in":7200}`))
		case "/api/v1/iam/whoami":
			if r.Header.Get("Authorization") != "Bearer "+refreshed {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":"UNAUTHENTICATED","message":"no"}`))
				return
			}
			_, _ = w.Write([]byte(`{"identity":{"principal_id":"p","email":"dev@localhost","subject":"dev"},"roles":["admin"],"scopes":[],"group_scopes":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	expired := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	doctorStoredHome(t, server.URL, storedCreds(`,"refresh_token":"`+doctorRefreshToken+`","expires_at":"`+expired+`"`))
	saved := output
	t.Cleanup(func() { output = saved })

	root := newRootCmd()
	root.SetArgs([]string{"whoami", "--server", "-o", "json"})
	root.SetErr(&strings.Builder{})
	var printed strings.Builder
	root.SetOut(&printed)
	stdout, err := captureStdout(t, root.Execute)
	if err != nil {
		t.Fatalf("whoami: %v\n%s%s", err, stdout, printed.String())
	}
	all := stdout + printed.String()
	if strings.Contains(all, "Credentials stored") {
		t.Errorf("a refresh printed to standard output:\n%s", all)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(all)), &v); err != nil {
		t.Errorf("-o json output does not parse: %v\n%s", err, all)
	}

	creds, err := cliconfig.LoadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	entry := creds.GetToken("c")
	if entry == nil || entry.AccessToken != refreshed {
		t.Fatalf("the refreshed token was not stored: %+v", entry)
	}
	if entry.RefreshToken != doctorRefreshToken {
		t.Errorf("the refresh token was dropped: got %q", entry.RefreshToken)
	}
	if entry.ExpiresAt != newExp.Format(time.RFC3339) {
		t.Errorf("recorded expiry %q, want the token's own %q", entry.ExpiresAt, newExp.Format(time.RFC3339))
	}
}
