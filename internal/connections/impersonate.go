package connections

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func (r *Runtime) gcpSAImpersonationToken(ctx context.Context, tenant, ref string, id Identity) (string, error) {
	now := time.Now().UTC()
	scopes := append([]string(nil), id.Scopes...)
	if len(scopes) == 0 {
		scopes = []string{defaultGCPScope}
	}

	var baseToken string
	var err error
	if id.TokenEnv != "" {
		baseToken = os.Getenv(id.TokenEnv)
		if baseToken == "" {
			return "", fmt.Errorf("operator base credential unavailable")
		}
	} else {
		baseToken, err = r.gcpADCToken(ctx, tenant, ref, []string{defaultGCPScope})
		if err != nil {
			return "", err
		}
	}

	key := tokenCacheKey(append([]string{tenant, ref, id.ServiceAccountEmail, sha256Hex(baseToken)}, scopes...)...)
	if r.impersonatedTokens != nil {
		if tok, ok := r.impersonatedTokens.get(key, now); ok {
			return tok, nil
		}
	}

	iamURL := id.IAMCredentialsURL
	if iamURL == "" {
		iamURL = defaultIAMCredentialsURL
	}
	token, exp, err := generateIAMAccessToken(ctx, r.httpClient(), iamURL, baseToken, id.ServiceAccountEmail, id.Delegates, scopes)
	if err != nil {
		return "", err
	}
	if r.impersonatedTokens != nil {
		r.impersonatedTokens.put(key, token, exp, exp, now)
	}
	return token, nil
}

func generateIAMAccessToken(ctx context.Context, client *http.Client, iamCredentialsURL, baseToken, serviceAccountEmail string, delegates, scopes []string) (string, time.Time, error) {
	if serviceAccountEmail == "" {
		return "", time.Time{}, fmt.Errorf("service account email required for impersonation")
	}
	if len(scopes) == 0 {
		scopes = []string{defaultGCPScope}
	}
	endpoint := strings.TrimRight(iamCredentialsURL, "/") + "/v1/projects/-/serviceAccounts/" + url.PathEscape(serviceAccountEmail) + ":generateAccessToken"

	reqBody := struct {
		Delegates []string `json:"delegates,omitempty"`
		Scope     []string `json:"scope"`
		Lifetime  string   `json:"lifetime"`
	}{
		Delegates: delegates,
		Scope:     scopes,
		Lifetime:  "3600s",
	}
	encoded, err := json.Marshal(reqBody)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("encode IAM impersonation request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("invalid IAM impersonation request")
	}
	req.Header.Set("Authorization", "Bearer "+baseToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("IAM generateAccessToken request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", time.Time{}, fmt.Errorf("IAM generateAccessToken returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseBytes+1))
	if err != nil || len(body) > maxTokenResponseBytes {
		return "", time.Time{}, fmt.Errorf("IAM generateAccessToken response invalid or too large")
	}
	var doc struct {
		AccessToken string `json:"accessToken"`
		ExpireTime  string `json:"expireTime"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", time.Time{}, fmt.Errorf("invalid IAM generateAccessToken response")
	}
	if doc.AccessToken == "" || doc.ExpireTime == "" {
		return "", time.Time{}, fmt.Errorf("IAM generateAccessToken response missing token or expireTime")
	}
	exp, err := time.Parse(time.RFC3339Nano, doc.ExpireTime)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("invalid IAM generateAccessToken expireTime")
	}
	exp = exp.UTC()
	if !exp.After(time.Now().UTC()) {
		return "", time.Time{}, fmt.Errorf("impersonated token is already expired")
	}
	return doc.AccessToken, exp, nil
}
